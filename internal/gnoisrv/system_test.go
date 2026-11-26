package gnoisrv

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/openconfig/gnoi/system"
	"github.com/openconfig/gnoi/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

type call struct {
	cmd  string
	args map[string]any
}

type fake struct {
	replies map[string][]routeros.Row
	err     error
	calls   []call
	target  string
}

func (f *fake) Command(_ context.Context, cmd string, args map[string]any) ([]routeros.Row, error) {
	f.calls = append(f.calls, call{cmd, args})
	if f.err != nil {
		return nil, f.err
	}
	return f.replies[cmd], nil
}

func (f *fake) Rows(_ context.Context, res string) ([]routeros.Row, error) {
	return f.replies[res], nil
}

// Reply shapes copied from RouterOS 7.25 over REST, with documentation addresses.
func newFake() *fake {
	return &fake{replies: map[string][]routeros.Row{
		"ping": {
			{"avg-rtt": "580us", "host": "192.0.2.1", "max-rtt": "580us", "min-rtt": "580us", "packet-loss": "0", "received": "1", "sent": "1", "seq": "0", "size": "56", "time": "580us", "ttl": "64"},
			{"host": "192.0.2.1", "packet-loss": "50", "received": "1", "sent": "2", "seq": "1", "status": "timeout"},
			{"avg-rtt": "1ms", "host": "192.0.2.1", "max-rtt": "1ms420us", "min-rtt": "580us", "packet-loss": "33", "received": "2", "sent": "3", "seq": "2", "size": "56", "time": "1ms420us", "ttl": "64"},
		},
		"tool/traceroute": {
			{".section": "0", "address": "192.0.2.1", "last": "0.5", "loss": "0", "sent": "1", "status": ""},
			{".section": "0", "address": "", "last": "0", "loss": "0", "sent": "1", "status": ""},
			{".section": "1", "address": "192.0.2.1", "last": "0.5", "loss": "0", "sent": "1", "status": ""},
			{".section": "1", "address": "", "last": "timeout", "loss": "100", "sent": "1", "status": ""},
			{".section": "1", "address": "198.51.100.7", "last": "12.3", "loss": "0", "sent": "1", "status": ""},
			{".section": "1", "address": "", "last": "0", "loss": "0", "sent": "1", "status": ""},
		},
		"system/clock": {{"date": "2026-11-26", "time": "13:14:37", "gmt-offset": "+01:00"}},
	}}
}

func start(t *testing.T, f *fake) system.SystemClient {
	t.Helper()
	srv := &Server{Dial: func(target, user, pass string) (Device, error) {
		if pass != "pw" {
			return nil, errors.New("bad")
		}
		f.target = target
		return f, nil
	}}
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	system.RegisterSystemServer(gs, srv)
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return system.NewSystemClient(conn)
}

func ctx() context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "username", "alice", "password", "pw", "target", "sw1")
}

func TestPing(t *testing.T) {
	f := newFake()
	c := start(t, f)
	st, err := c.Ping(ctx(), &system.PingRequest{Destination: "192.0.2.1", Count: 3, Size: 100, Interval: int64(200 * time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	var got []*system.PingResponse
	for {
		r, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 3 {
		t.Fatalf("want 2 replies and a summary, got %v", got)
	}
	if got[0].Time != int64(580*time.Microsecond) || got[1].Sequence != 2 || got[1].Ttl != 64 {
		t.Errorf("replies %v", got[:2])
	}
	sum := got[2]
	if sum.Sent != 3 || sum.Received != 2 || sum.MaxTime != int64(time.Millisecond+420*time.Microsecond) || sum.MinTime != int64(580*time.Microsecond) {
		t.Errorf("summary %v", sum)
	}
	a := f.calls[0].args
	if f.target != "sw1" || a["address"] != "192.0.2.1" || a["count"] != "3" || a["size"] != "128" || a["interval"] != "200ms" {
		t.Errorf("call %v target %s", a, f.target)
	}
}

func TestPingRefusals(t *testing.T) {
	c := start(t, newFake())
	for name, r := range map[string]*system.PingRequest{
		"no destination": {},
		"continuous":     {Destination: "192.0.2.1", Count: -1},
		"too many":       {Destination: "192.0.2.1", Count: 1000},
		"flood":          {Destination: "192.0.2.1", Interval: int64(time.Millisecond)},
		"family":         {Destination: "192.0.2.1", L3Protocol: types.L3Protocol_IPV6},
		"injection":      {Destination: "192.0.2.1 count=9999"},
	} {
		st, err := c.Ping(ctx(), r)
		if err == nil {
			_, err = st.Recv()
		}
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	noTarget := metadata.AppendToOutgoingContext(context.Background(), "username", "alice", "password", "pw")
	st, _ := c.Ping(noTarget, &system.PingRequest{Destination: "192.0.2.1"})
	if _, err := st.Recv(); status.Code(err) != codes.InvalidArgument {
		t.Errorf("missing target: %v", err)
	}
	st, _ = c.Ping(context.Background(), &system.PingRequest{Destination: "192.0.2.1"})
	if _, err := st.Recv(); status.Code(err) != codes.Unauthenticated {
		t.Errorf("no credentials: %v", err)
	}
}

func TestTraceroute(t *testing.T) {
	c := start(t, newFake())
	st, err := c.Traceroute(ctx(), &system.TracerouteRequest{Destination: "198.51.100.7", MaxTtl: 5})
	if err != nil {
		t.Fatal(err)
	}
	var got []*system.TracerouteResponse
	for {
		r, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 4 {
		t.Fatalf("want a header and 3 hops from the last section, got %v", got)
	}
	if got[0].Hops != 5 || got[1].Hop != 1 || got[1].Address != "192.0.2.1" || got[1].Rtt != int64(500*time.Microsecond) {
		t.Errorf("%v %v", got[0], got[1])
	}
	if got[2].Hop != 2 || got[2].State != system.TracerouteResponse_NONE {
		t.Errorf("timeout hop %v", got[2])
	}
	if got[3].Hop != 3 || got[3].Address != "198.51.100.7" || got[3].Rtt != int64(12.3*float64(time.Millisecond)) {
		t.Errorf("last hop %v", got[3])
	}
	st, _ = c.Traceroute(ctx(), &system.TracerouteRequest{Destination: "198.51.100.7", L4Protocol: system.TracerouteRequest_TCP})
	if _, err := st.Recv(); status.Code(err) != codes.InvalidArgument {
		t.Errorf("TCP: %v", err)
	}
}

func TestTime(t *testing.T) {
	c := start(t, newFake())
	r, err := c.Time(ctx(), &system.TimeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 11, 26, 12, 14, 37, 0, time.UTC)
	if r.Time != uint64(want.UnixNano()) {
		t.Fatalf("time %v, want %v", time.Unix(0, int64(r.Time)).UTC(), want)
	}
}

func TestReboot(t *testing.T) {
	f := newFake()
	c := start(t, f)
	for _, r := range []*system.RebootRequest{
		{Method: system.RebootMethod_WARM},
		{Method: system.RebootMethod_COLD, Delay: uint64(time.Minute)},
		{Method: system.RebootMethod_UNKNOWN},
	} {
		if _, err := c.Reboot(ctx(), r); status.Code(err) != codes.Unimplemented {
			t.Errorf("%v: %v", r, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatal("a refused reboot reached the device")
	}
	if _, err := c.Reboot(ctx(), &system.RebootRequest{Method: system.RebootMethod_COLD}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || f.calls[0].cmd != "system/reboot" {
		t.Fatalf("calls %v", f.calls)
	}
	f.err = errors.New("connection reset")
	if _, err := c.Reboot(ctx(), &system.RebootRequest{Method: system.RebootMethod_COLD}); status.Code(err) != codes.Unknown {
		t.Errorf("a dropped connection is not a confirmed reboot: %v", err)
	}
}
