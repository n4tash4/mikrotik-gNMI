package gnmisrv

import (
	"context"
	"errors"
	"io"
	"reflect"
	"sort"
	"strings"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/n4tash4/mikrotik-gNMI/internal/model"
)

const defaultSampleInterval = 10 * time.Second

type subscription struct {
	paths     []*pb.Path
	every     time.Duration
	next      time.Time
	onChange  bool
	track     bool // send only what changed since the last sample
	heartbeat time.Duration
	hbNext    time.Time
	last      map[string]model.Update
}

// due reports whether the subscription must be sampled at now, and whether
// that sample is a heartbeat that resends every value.
func (sc *subscription) due(now time.Time) (sample, beat bool) {
	beat = sc.heartbeat > 0 && !sc.hbNext.After(now)
	return beat || !sc.next.After(now), beat
}

// changed compares a sample with the previous one. It returns the updates to
// send and the paths that were present before and are gone now.
func (sc *subscription) changed(ups []model.Update, resend bool) (out []model.Update, gone []*pb.Path) {
	cur := make(map[string]model.Update, len(ups))
	for _, u := range ups {
		k := model.PathString(u.Path)
		cur[k] = u
		old, had := sc.last[k]
		if resend || !had || old.Kind != u.Kind || old.Identity != u.Identity || !reflect.DeepEqual(old.Val, u.Val) {
			out = append(out, u)
		}
	}
	var keys []string
	for k := range sc.last {
		if _, ok := cur[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		gone = append(gone, sc.last[k].Path)
	}
	sc.last = cur
	return out, gone
}

// noEntry reports the error Get returns when a keyed path matches nothing. A
// tracked subscription reads that as an empty set, so an entry that appears
// later is sent as an update and one that vanishes as a delete.
func noEntry(err error) bool {
	return status.Code(err) == codes.NotFound && strings.HasPrefix(status.Convert(err).Message(), "no entry matches")
}

// Subscribe supports ONCE, POLL and STREAM. A stream samples each path on its
// sample_interval. RouterOS REST cannot push changes, so ON_CHANGE samples
// every OnChangeInterval and sends the leaves that differ from the last
// sample, and the paths that disappeared as deletes.
func (s *Server) Subscribe(stream pb.GNMI_SubscribeServer) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	msg, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	list := msg.GetSubscribe()
	if list == nil {
		return status.Error(codes.InvalidArgument, "the first message must be a SubscriptionList")
	}
	if err := checkEncoding(list.GetEncoding()); err != nil {
		return err
	}
	if len(list.GetSubscription()) == 0 {
		return status.Error(codes.InvalidArgument, "the SubscriptionList has no subscriptions")
	}
	ros, err := s.client(ctx, list.GetPrefix())
	if err != nil {
		return err
	}
	subs := make([]*subscription, 0, len(list.GetSubscription()))
	for _, sub := range list.GetSubscription() {
		sc := &subscription{paths: []*pb.Path{fullPath(list.GetPrefix(), sub.GetPath())}}
		if list.GetMode() == pb.SubscriptionList_STREAM {
			sc.onChange = sub.GetMode() == pb.SubscriptionMode_ON_CHANGE
			sc.track = sc.onChange || sub.GetSuppressRedundant()
			sc.heartbeat = time.Duration(sub.GetHeartbeatInterval())
			if sc.heartbeat != 0 && sc.heartbeat < s.MinSampleInterval {
				return status.Errorf(codes.InvalidArgument, "heartbeat_interval %s is below the minimum of %s", sc.heartbeat, s.MinSampleInterval)
			}
			if sc.onChange {
				sc.every = s.OnChangeInterval
			} else {
				sc.every = time.Duration(sub.GetSampleInterval())
				if sc.every == 0 {
					sc.every = defaultSampleInterval
				}
				if sc.every < s.MinSampleInterval {
					return status.Errorf(codes.InvalidArgument, "sample_interval %s is below the minimum of %s", sc.every, s.MinSampleInterval)
				}
			}
		} else if sub.GetMode() == pb.SubscriptionMode_ON_CHANGE {
			return status.Error(codes.InvalidArgument, "ON_CHANGE needs a STREAM subscription")
		}
		subs = append(subs, sc)
	}
	send := func(due []*subscription) error {
		var paths []*pb.Path
		for _, sc := range due {
			paths = append(paths, sc.paths...)
		}
		n, err := s.notification(ctx, ros, list.GetPrefix(), paths, pb.GetRequest_ALL, list.GetEncoding())
		if err != nil {
			return err
		}
		return stream.Send(&pb.SubscribeResponse{Response: &pb.SubscribeResponse_Update{Update: n}})
	}
	sync := func() error {
		return stream.Send(&pb.SubscribeResponse{Response: &pb.SubscribeResponse_SyncResponse{SyncResponse: true}})
	}
	// emit samples one stream subscription and sends what the client needs:
	// everything for a plain SAMPLE, or the difference for a tracked one.
	// first and heartbeat samples send every value. silent only records the
	// sample, for updates_only.
	emit := func(sc *subscription, first, beat, silent bool) error {
		if silent && !sc.track {
			return nil
		}
		ups, err := s.sample(ctx, ros, sc.paths, pb.GetRequest_ALL)
		if err != nil && sc.track && noEntry(err) {
			ups, err = nil, nil
		}
		if err != nil {
			return err
		}
		var gone []*pb.Path
		if sc.track {
			ups, gone = sc.changed(ups, first || beat)
		}
		if silent || len(ups) == 0 && len(gone) == 0 && sc.track {
			return nil
		}
		n, err := pack(list.GetPrefix(), ups, gone, list.GetEncoding())
		if err != nil {
			return err
		}
		return stream.Send(&pb.SubscribeResponse{Response: &pb.SubscribeResponse_Update{Update: n}})
	}
	switch list.GetMode() {
	case pb.SubscriptionList_ONCE:
		if !list.GetUpdatesOnly() {
			if err := send(subs); err != nil {
				return err
			}
		}
		return sync()

	case pb.SubscriptionList_POLL:
		for {
			m, err := stream.Recv()
			if errors.Is(err, io.EOF) || status.Code(err) == codes.Canceled {
				return nil
			}
			if err != nil {
				return err
			}
			if m.GetPoll() == nil {
				return status.Error(codes.InvalidArgument, "a POLL subscription accepts only poll messages")
			}
			if err := send(subs); err != nil {
				return err
			}
			if err := sync(); err != nil {
				return err
			}
		}

	case pb.SubscriptionList_STREAM:
		for _, sc := range subs {
			if err := emit(sc, true, false, list.GetUpdatesOnly()); err != nil {
				return err
			}
		}
		if err := sync(); err != nil {
			return err
		}
		// The client sends nothing more; a read error means it went away.
		go func() {
			for {
				if _, err := stream.Recv(); err != nil {
					cancel()
					return
				}
			}
		}()
		start := time.Now()
		for _, sc := range subs {
			sc.next = start.Add(sc.every)
			sc.hbNext = start.Add(sc.heartbeat)
		}
		for {
			earliest := subs[0].next
			for _, sc := range subs {
				if sc.next.Before(earliest) {
					earliest = sc.next
				}
				if sc.heartbeat > 0 && sc.hbNext.Before(earliest) {
					earliest = sc.hbNext
				}
			}
			timer := time.NewTimer(time.Until(earliest))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			now := time.Now()
			for _, sc := range subs {
				sample, beat := sc.due(now)
				if !sample {
					continue
				}
				for !sc.next.After(now) {
					sc.next = sc.next.Add(sc.every)
				}
				if beat {
					sc.hbNext = now.Add(sc.heartbeat)
				}
				if err := emit(sc, false, beat, false); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
			}
		}
	}
	return status.Errorf(codes.InvalidArgument, "unknown subscription mode %s", list.GetMode())
}
