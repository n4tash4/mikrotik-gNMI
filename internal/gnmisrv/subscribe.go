package gnmisrv

import (
	"context"
	"errors"
	"io"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const defaultSampleInterval = 10 * time.Second

type subscription struct {
	paths []*pb.Path
	every time.Duration
	next  time.Time
}

// Subscribe supports ONCE, POLL and STREAM. A stream samples each path on its
// sample_interval, and ON_CHANGE is refused, because RouterOS REST cannot push
// changes.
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
			switch sub.GetMode() {
			case pb.SubscriptionMode_ON_CHANGE:
				return status.Error(codes.InvalidArgument, "ON_CHANGE is not supported; use SAMPLE")
			case pb.SubscriptionMode_SAMPLE, pb.SubscriptionMode_TARGET_DEFINED:
			}
			sc.every = time.Duration(sub.GetSampleInterval())
			if sc.every == 0 {
				sc.every = defaultSampleInterval
			}
			if sc.every < s.MinSampleInterval {
				return status.Errorf(codes.InvalidArgument, "sample_interval %s is below the minimum of %s", sc.every, s.MinSampleInterval)
			}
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
		if !list.GetUpdatesOnly() {
			if err := send(subs); err != nil {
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
		}
		for {
			earliest := subs[0].next
			for _, sc := range subs[1:] {
				if sc.next.Before(earliest) {
					earliest = sc.next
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
			var due []*subscription
			for _, sc := range subs {
				if !sc.next.After(now) {
					due = append(due, sc)
					for !sc.next.After(now) {
						sc.next = sc.next.Add(sc.every)
					}
				}
			}
			if err := send(due); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
	}
	return status.Errorf(codes.InvalidArgument, "unknown subscription mode %s", list.GetMode())
}
