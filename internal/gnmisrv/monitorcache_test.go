package gnmisrv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"

	"github.com/n4tash4/mikrotik-gNMI/internal/model"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func testCache(ttl time.Duration) (*monitorCache, *clock) {
	clk := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	c := newMonitorCache(ttl)
	c.now = clk.now
	return c, clk
}

func counted(n *atomic.Int32, rows ...model.Row) func() ([]model.Row, error) {
	return func() ([]model.Row, error) { n.Add(1); return rows, nil }
}

func TestMonitorCacheHitAndExpiry(t *testing.T) {
	c, clk := testCache(30 * time.Second)
	var calls atomic.Int32
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := c.do(ctx, "k", counted(&calls, model.Row{"a": "1"})); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls within TTL = %d, want 1", calls.Load())
	}
	clk.add(29 * time.Second)
	c.do(ctx, "k", counted(&calls))
	if calls.Load() != 1 {
		t.Fatalf("calls at 29s = %d, want 1", calls.Load())
	}
	clk.add(2 * time.Second)
	c.do(ctx, "k", counted(&calls))
	if calls.Load() != 2 {
		t.Fatalf("calls after TTL = %d, want 2", calls.Load())
	}
}

func TestMonitorCacheErrorsAreNotKept(t *testing.T) {
	c, _ := testCache(time.Minute)
	boom := errors.New("boom")
	if _, err := c.do(context.Background(), "k", func() ([]model.Row, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	var calls atomic.Int32
	c.do(context.Background(), "k", counted(&calls))
	if calls.Load() != 1 {
		t.Fatal("an error was served from the cache")
	}
}

func TestMonitorCacheReturnsCopies(t *testing.T) {
	c, _ := testCache(time.Minute)
	var calls atomic.Int32
	rows, _ := c.do(context.Background(), "k", counted(&calls, model.Row{"a": "1"}))
	rows[0]["a"] = "changed"
	again, _ := c.do(context.Background(), "k", counted(&calls))
	if again[0]["a"] != "1" {
		t.Errorf("a caller changed the cached row: %v", again)
	}
}

func TestMonitorKeyIncludesCredentials(t *testing.T) {
	args := map[string]any{"numbers": "*1", "once": ""}
	base := monitorKey("sw", "alice", "pw", "interface/bridge/monitor", args)
	for name, k := range map[string]string{
		"password": monitorKey("sw", "alice", "other", "interface/bridge/monitor", args),
		"user":     monitorKey("sw", "bob", "pw", "interface/bridge/monitor", args),
		"target":   monitorKey("sw2", "alice", "pw", "interface/bridge/monitor", args),
		"command":  monitorKey("sw", "alice", "pw", "interface/bridge/port/monitor", args),
		"args":     monitorKey("sw", "alice", "pw", "interface/bridge/monitor", map[string]any{"numbers": "*2", "once": ""}),
	} {
		if k == base {
			t.Errorf("a different %s gives the same key", name)
		}
	}
	if monitorKey("sw", "alice", "pw", "interface/bridge/monitor", map[string]any{"once": "", "numbers": "*1"}) != base {
		t.Error("argument order changes the key")
	}
	if want := "pw"; strings.Contains(base, want) {
		t.Error("the key holds the password")
	}
}

func TestMonitorCacheEvictsOldestAtTheCap(t *testing.T) {
	c, _ := testCache(time.Hour)
	var calls atomic.Int32
	ctx := context.Background()
	for i := 0; i < monitorCacheMax+1; i++ {
		c.do(ctx, fmt.Sprint("k", i), counted(&calls))
	}
	if len(c.items) != monitorCacheMax {
		t.Fatalf("items = %d, want %d", len(c.items), monitorCacheMax)
	}
	before := calls.Load()
	c.do(ctx, fmt.Sprint("k", monitorCacheMax), counted(&calls)) // newest is kept
	if calls.Load() != before {
		t.Error("the newest entry was dropped")
	}
	c.do(ctx, "k0", counted(&calls)) // oldest was dropped
	if calls.Load() != before+1 {
		t.Error("the oldest entry was kept")
	}
}

func TestMonitorCacheSharesConcurrentCalls(t *testing.T) {
	c, _ := testCache(time.Minute)
	var calls atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, err := c.do(context.Background(), "k", func() ([]model.Row, error) {
				calls.Add(1)
				<-release
				return []model.Row{{"a": "1"}}, nil
			})
			if err != nil || len(rows) != 1 {
				t.Errorf("rows=%v err=%v", rows, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("upstream calls = %d, want 1", calls.Load())
	}
}

func TestMonitorCacheWaiterStopsWhenItsContextEnds(t *testing.T) {
	c, _ := testCache(time.Minute)
	release := make(chan struct{})
	started := make(chan struct{})
	go c.do(context.Background(), "k", func() ([]model.Row, error) { close(started); <-release; return nil, nil })
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.do(ctx, "k", func() ([]model.Row, error) { return nil, nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	close(release)
}

var bridgeMonitor = []any{map[string]any{"bridge-id": "0x8000.00:00:5E:00:53:01", "root-bridge-id": "0x1000.00:00:5E:00:53:99",
	"root-path-cost": "2000", "root-port": "ether1", "state": "enabled"}}

func stpDevice(e env) {
	e.dev.set("interface/bridge", []any{map[string]any{".id": "*A", "name": "br-a", "protocol-mode": "rstp", "priority": "0x8000"}})
	e.dev.set("interface/bridge/port", []any{map[string]any{".id": "*1", "interface": "ether1", "bridge": "br-a", "port-id": "0x80.1", "role": "root-port", "forwarding": "true", "learning": "true"}})
	e.dev.set("monitor:interface/bridge/monitor", bridgeMonitor)
}

func stpPath() *pb.Path { return p("stp", "rstp", "state", "root-cost") }

func TestGetCachesMonitorPerCaller(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	stpDevice(e)
	for i := 0; i < 3; i++ {
		if _, err := get(e, as("alice", "pw"), "switch1", stpPath()); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.dev.monitors); n != 1 {
		t.Fatalf("monitor calls for one caller = %d, want 1: %v", n, e.dev.monitors)
	}
	if want := `alice interface/bridge/monitor {"numbers":"*A","once":""}`; e.dev.monitors[0] != want {
		t.Errorf("monitor call = %q, want %q", e.dev.monitors[0], want)
	}
	if _, err := get(e, as("bob", "pw"), "switch1", stpPath()); err != nil {
		t.Fatal(err)
	}
	if n := len(e.dev.monitors); n != 2 {
		t.Errorf("a second caller shared the first caller's answer: %d calls", n)
	}
}

func TestMonitorTTLZeroTurnsTheCacheOff(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	e.server.MonitorTTL = 0
	stpDevice(e)
	for i := 0; i < 2; i++ {
		get(e, as("alice", "pw"), "switch1", stpPath())
	}
	if n := len(e.dev.monitors); n != 2 {
		t.Errorf("monitor calls = %d, want 2", n)
	}
}

func TestStreamSampleReadsMonitorOncePerTTL(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	e.server.MinSampleInterval = 10 * time.Millisecond
	e.server.MonitorTTL = 300 * time.Millisecond
	stpDevice(e)
	ctx, cancel := context.WithTimeout(as("alice", "pw"), 2*time.Second)
	defer cancel()
	st := subscribe(t, e, ctx, &pb.SubscriptionList{
		Prefix: &pb.Path{Target: "switch1"}, Mode: pb.SubscriptionList_STREAM, Encoding: pb.Encoding_JSON_IETF,
		Subscription: []*pb.Subscription{{Path: stpPath(), Mode: pb.SubscriptionMode_SAMPLE, SampleInterval: uint64(20 * time.Millisecond)}},
	})
	ch := feed(st)
	start := time.Now()
	samples := 0
	for time.Since(start) < time.Second {
		select {
		case r := <-ch:
			if r != nil && r.GetUpdate() != nil && len(r.GetUpdate().Update) > 0 {
				samples++
			}
		case <-time.After(time.Until(start.Add(time.Second))):
		}
	}
	cancel()
	e.dev.mu.Lock()
	calls := len(e.dev.monitors)
	e.dev.mu.Unlock()
	if samples < 10 {
		t.Fatalf("only %d samples; the test does not exercise the cache", samples)
	}
	// 1s of samples with a 300ms TTL: at most ceil(1000/300)+1 calls.
	if calls < 1 || calls > 5 {
		t.Errorf("%d samples made %d monitor calls, want 1 to 5", samples, calls)
	}
}
