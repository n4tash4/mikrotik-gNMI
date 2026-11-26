package gnmisrv

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/n4tash4/mikrotik-gNMI/internal/model"
	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

// testPKI returns a CA pool and a server certificate valid for names.
func testPKI(t *testing.T, names ...string) (*x509.CertPool, tls.Certificate) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	caCert, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, caCert, &key.PublicKey, caKey)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return pool, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// Documentation addresses and MACs only: this repo is public.
var fixtures = map[string]any{
	"system/identity": map[string]any{"name": "router-a"},
	"interface": []any{
		map[string]any{".id": "*1", "name": "ether1", "type": "ether", "mtu": "1500", "actual-mtu": "1500", "running": "true", "disabled": "false",
			"mac-address": "00:00:5E:00:53:01", "rx-byte": "6031920555", "tx-byte": "42", "rx-packet": "7", "tx-packet": "8"},
		map[string]any{".id": "*2", "name": "ether2", "type": "ether", "mtu": "1500", "running": "false", "disabled": "true"},
	},
	"ip/address": []any{map[string]any{".id": "*1", "address": "192.0.2.10/24", "interface": "ether1"}},
}

type device struct {
	mu       sync.Mutex
	rawPaths []string
	writes   []string       // "METHOD /path body"
	rows     map[string]any // replaces fixtures for a resource while set
	monitors []string       // "user path body" for each POST to a .../monitor command
}

func (d *device) set(res string, v any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rows == nil {
		d.rows = map[string]any{}
	}
	d.rows[res] = v
}

type env struct {
	client pb.GNMIClient
	dev    *device
	server *Server
}

func start(t *testing.T, allow string) env {
	t.Helper()
	dev := &device{}
	pool, cert := testPKI(t, "switch1.lab.test")
	fake := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		switch {
		case !ok || p != "pw":
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		case u == "nope":
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		case u == "noapi":
			http.Error(w, `{"detail":"std failure: not allowed (9)"}`, http.StatusInternalServerError)
			return
		case u == "ro" && r.Method != http.MethodGet:
			http.Error(w, `{"detail":"not enough permissions (9)"}`, http.StatusInternalServerError)
			return
		}
		dev.mu.Lock()
		defer dev.mu.Unlock()
		res := strings.TrimPrefix(r.URL.Path, "/rest/")
		dev.rawPaths = append(dev.rawPaths, r.URL.EscapedPath())
		if r.Method == http.MethodPost && strings.HasSuffix(res, "/monitor") {
			b, _ := io.ReadAll(r.Body)
			dev.monitors = append(dev.monitors, u+" "+res+" "+strings.TrimSpace(string(b)))
			v, ok := fixtures["monitor:"+res]
			if o, has := dev.rows["monitor:"+res]; has {
				v, ok = o, true
			}
			if !ok {
				http.Error(w, "no such command or directory", http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(v)
			return
		}
		if r.Method != http.MethodGet {
			b, _ := io.ReadAll(r.Body)
			dev.writes = append(dev.writes, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(b)))
			w.Write([]byte("{}"))
			return
		}
		v, ok := fixtures[res]
		if o, has := dev.rows[res]; has {
			v, ok = o, true
		}
		if !ok {
			http.Error(w, "no such command or directory", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	fake.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	fake.StartTLS()
	t.Cleanup(fake.Close)
	port := func() string { u, _ := url.Parse(fake.URL); return u.Port() }()

	fleet := &routeros.Fleet{
		Domain: "lab.test", Port: port, Roots: pool,
		Allow: []netip.Prefix{netip.MustParsePrefix(allow)},
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "switch1.lab.test", "other.lab.test":
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			case "far.lab.test":
				return []netip.Addr{netip.MustParseAddr("203.0.113.9")}, nil
			case "mixed.lab.test":
				return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("203.0.113.9")}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		},
	}
	srv := New(fleet)
	srv.MinSampleInterval = 20 * time.Millisecond
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterGNMIServer(gs, srv)
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return env{pb.NewGNMIClient(conn), dev, srv}
}

func as(user, pass string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "username", user, "password", pass)
}

func p(elems ...string) *pb.Path {
	out := &pb.Path{}
	for _, e := range elems {
		pe := &pb.PathElem{Name: e}
		if i := strings.Index(e, "["); i >= 0 {
			k, v, _ := strings.Cut(strings.TrimSuffix(e[i+1:], "]"), "=")
			pe = &pb.PathElem{Name: e[:i], Key: map[string]string{k: v}}
		}
		out.Elem = append(out.Elem, pe)
	}
	return out
}

func host(target string) *pb.Path { return &pb.Path{Target: target} }

func hostname() *pb.Path { return p("system", "config", "hostname") }

func sval(v string) *pb.TypedValue {
	return &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: v}}
}

func get(e env, ctx context.Context, target string, path *pb.Path) (*pb.GetResponse, error) {
	return e.client.Get(ctx, &pb.GetRequest{Prefix: host(target), Encoding: pb.Encoding_PROTO, Path: []*pb.Path{path}})
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if got := status.Code(err); got != want {
		t.Fatalf("code = %v (%v), want %v", got, err, want)
	}
}

func TestGetAndSetPassCredentialsThrough(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	got, err := get(e, as("alice", "pw"), "switch1", hostname())
	if err != nil {
		t.Fatal(err)
	}
	n := got.Notification[0]
	if n.Prefix.GetTarget() != "switch1" || n.Update[0].Val.GetStringVal() != "router-a" {
		t.Fatalf("got %v", n)
	}
	if _, err := e.client.Set(as("alice", "pw"), &pb.SetRequest{Prefix: host("switch1"), Update: []*pb.Update{{Path: hostname(), Val: sval("router-b")}}}); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.writes) != 1 || e.dev.writes[0] != `POST /rest/system/identity/set {"name":"router-b"}` {
		t.Fatalf("writes %v", e.dev.writes)
	}
}

func TestGetInterfaceContainerInEachEncoding(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	for _, enc := range []pb.Encoding{pb.Encoding_PROTO, pb.Encoding_JSON, pb.Encoding_JSON_IETF} {
		resp, err := e.client.Get(as("alice", "pw"), &pb.GetRequest{Prefix: host("switch1"), Encoding: enc, Type: pb.GetRequest_STATE,
			Path: []*pb.Path{p("interfaces", "interface[name=ether1]", "state")}})
		if err != nil {
			t.Fatalf("%v: %v", enc, err)
		}
		vals := map[string]*pb.TypedValue{}
		for _, u := range resp.Notification[0].Update {
			vals[u.Path.Elem[len(u.Path.Elem)-1].Name] = u.Val
		}
		if len(vals) < 10 {
			t.Fatalf("%v: only %d leaves", enc, len(vals))
		}
		switch enc {
		case pb.Encoding_PROTO:
			if vals["in-octets"].GetUintVal() != 6031920555 || vals["oper-status"].GetStringVal() != "UP" {
				t.Errorf("%v: %v", enc, vals)
			}
		case pb.Encoding_JSON_IETF:
			if string(vals["in-octets"].GetJsonIetfVal()) != `"6031920555"` || string(vals["type"].GetJsonIetfVal()) != `"iana-if-type:ethernetCsmacd"` {
				t.Errorf("%v: %s %s", enc, vals["in-octets"].GetJsonIetfVal(), vals["type"].GetJsonIetfVal())
			}
		case pb.Encoding_JSON:
			if string(vals["in-octets"].GetJsonVal()) != `6031920555` {
				t.Errorf("%v: %s", enc, vals["in-octets"].GetJsonVal())
			}
		}
	}
	_, err := e.client.Get(as("alice", "pw"), &pb.GetRequest{Prefix: host("switch1"), Encoding: pb.Encoding_ASCII, Path: []*pb.Path{hostname()}})
	wantCode(t, err, codes.InvalidArgument)
}

func TestSetInterfaceUsesPatchOnTheRecordID(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	_, err := e.client.Set(as("alice", "pw"), &pb.SetRequest{Prefix: host("switch1"), Update: []*pb.Update{
		{Path: p("interfaces", "interface[name=ether2]", "config", "description"), Val: sval("spare")},
		{Path: p("interfaces", "interface[name=ether2]", "config", "enabled"), Val: &pb.TypedValue{Value: &pb.TypedValue_BoolVal{BoolVal: true}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.writes) != 1 || e.dev.writes[0] != `PATCH /rest/interface/*2 {"comment":"spare","disabled":"no"}` {
		t.Fatalf("writes %v", e.dev.writes)
	}
}

func TestRecordIDIsNotPercentEncoded(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	// The fake device records r.URL.Path, which is decoded, so check the raw form too.
	c, err := e.server.fleet.Client("switch1", "alice", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PatchItem(context.Background(), "interface", "*C0", map[string]any{"comment": "x"}); err != nil {
		t.Fatal(err)
	}
	if got := e.dev.rawPaths[len(e.dev.rawPaths)-1]; got != "/rest/interface/*C0" {
		t.Fatalf("request path %q: RouterOS rejects a percent-encoded *", got)
	}
	if err := c.PatchItem(context.Background(), "interface", "../x", nil); err == nil {
		t.Fatal("an id that is not *HEX must be refused")
	}
}

func TestAuthFailures(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	_, err := get(e, context.Background(), "switch1", hostname())
	wantCode(t, err, codes.Unauthenticated)
	_, err = get(e, as("alice", "wrong"), "switch1", hostname())
	wantCode(t, err, codes.Unauthenticated)
	_, err = get(e, as("nope", "pw"), "switch1", hostname())
	wantCode(t, err, codes.PermissionDenied)
	_, err = get(e, as("noapi", "pw"), "switch1", hostname())
	wantCode(t, err, codes.PermissionDenied)
	_, err = e.client.Set(as("ro", "pw"), &pb.SetRequest{Prefix: host("switch1"), Update: []*pb.Update{{Path: hostname(), Val: sval("x")}}})
	wantCode(t, err, codes.PermissionDenied)
}

func TestTargetValidationAndAllowList(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	ctx := as("alice", "pw")
	for _, bad := range []string{"", "switch1.other.example", "../x", "a b", "-x", "switch1/evil", "switch1:80", "switch1@evil"} {
		_, err := get(e, ctx, bad, hostname())
		wantCode(t, err, codes.InvalidArgument)
	}
	_, err := get(e, ctx, "nosuch", hostname())
	wantCode(t, err, codes.NotFound)
	_, err = get(e, ctx, "far", hostname())
	wantCode(t, err, codes.PermissionDenied)
	_, err = get(e, ctx, "mixed", hostname())
	wantCode(t, err, codes.PermissionDenied)
	_, err = get(e, ctx, "other", hostname())
	if status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("a certificate for another name must be refused: %v", err)
	}
	e2 := start(t, "192.0.2.0/24")
	_, err = get(e2, ctx, "switch1", hostname())
	wantCode(t, err, codes.PermissionDenied)
}

func TestPathErrorsAndRefusedSetLeavesDeviceAlone(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	ctx := as("alice", "pw")
	_, err := get(e, ctx, "switch1", p("nope"))
	wantCode(t, err, codes.NotFound)
	_, err = e.client.Set(ctx, &pb.SetRequest{Prefix: host("switch1"), Update: []*pb.Update{
		{Path: hostname(), Val: sval("changed")},
		{Path: p("interfaces", "interface[name=ether1]", "state", "mtu"), Val: sval("1")},
	}})
	wantCode(t, err, codes.InvalidArgument)
	_, err = e.client.Set(ctx, &pb.SetRequest{Prefix: host("switch1"), Delete: []*pb.Path{hostname()}})
	wantCode(t, err, codes.InvalidArgument)
	if len(e.dev.writes) != 0 {
		t.Fatalf("a refused Set wrote to the device: %v", e.dev.writes)
	}
}

func TestCapabilitiesListModels(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	c, err := e.client.Capabilities(context.Background(), &pb.CapabilityRequest{})
	if err != nil || len(c.SupportedModels) < 4 {
		t.Fatalf("%v %v", c, err)
	}
}

func subscribe(t *testing.T, e env, ctx context.Context, list *pb.SubscriptionList) pb.GNMI_SubscribeClient {
	t.Helper()
	st, err := e.client.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Send(&pb.SubscribeRequest{Request: &pb.SubscribeRequest_Subscribe{Subscribe: list}}); err != nil {
		t.Fatal(err)
	}
	return st
}

func ifaceSub(mode pb.SubscriptionMode, every time.Duration) *pb.Subscription {
	return &pb.Subscription{Path: p("interfaces", "interface[name=ether1]", "state", "oper-status"), Mode: mode, SampleInterval: uint64(every)}
}

func TestSubscribeOnce(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	st := subscribe(t, e, as("alice", "pw"), &pb.SubscriptionList{Prefix: host("switch1"), Mode: pb.SubscriptionList_ONCE, Encoding: pb.Encoding_PROTO,
		Subscription: []*pb.Subscription{{Path: p("interfaces", "interface[name=ether1]", "state", "oper-status")}}})
	r, err := st.Recv()
	if err != nil || r.GetUpdate().GetUpdate()[0].Val.GetStringVal() != "UP" {
		t.Fatalf("%v %v", r, err)
	}
	r, err = st.Recv()
	if err != nil || !r.GetSyncResponse() {
		t.Fatalf("want sync_response: %v %v", r, err)
	}
	if _, err := st.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("ONCE should end the stream: %v", err)
	}
}

func TestSubscribePoll(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	st := subscribe(t, e, as("alice", "pw"), &pb.SubscriptionList{Prefix: host("switch1"), Mode: pb.SubscriptionList_POLL, Encoding: pb.Encoding_PROTO,
		Subscription: []*pb.Subscription{{Path: p("system", "state", "hostname")}}})
	for i := 0; i < 2; i++ {
		if err := st.Send(&pb.SubscribeRequest{Request: &pb.SubscribeRequest_Poll{Poll: &pb.Poll{}}}); err != nil {
			t.Fatal(err)
		}
		r, err := st.Recv()
		if err != nil || r.GetUpdate().GetUpdate()[0].Val.GetStringVal() != "router-a" {
			t.Fatalf("poll %d: %v %v", i, r, err)
		}
		if r, err = st.Recv(); err != nil || !r.GetSyncResponse() {
			t.Fatalf("poll %d sync: %v %v", i, r, err)
		}
	}
}

func TestSubscribeStreamSamples(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	ctx, cancel := context.WithCancel(as("alice", "pw"))
	defer cancel()
	st := subscribe(t, e, ctx, &pb.SubscriptionList{Prefix: host("switch1"), Mode: pb.SubscriptionList_STREAM, Encoding: pb.Encoding_PROTO,
		Subscription: []*pb.Subscription{ifaceSub(pb.SubscriptionMode_SAMPLE, 30*time.Millisecond)}})
	var updates int
	var synced bool
	for updates < 4 {
		r, err := st.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if r.GetSyncResponse() {
			if updates != 1 {
				t.Fatalf("sync_response came after %d updates, want the initial one first", updates)
			}
			synced = true
			continue
		}
		updates++
	}
	if !synced {
		t.Fatal("no sync_response")
	}
	cancel()
}

func TestSubscribeRefusals(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	ctx := as("alice", "pw")
	cases := map[string]*pb.SubscriptionList{
		"on change once": {Prefix: host("switch1"), Mode: pb.SubscriptionList_ONCE, Subscription: []*pb.Subscription{ifaceSub(pb.SubscriptionMode_ON_CHANGE, 0)}},
		"on change poll": {Prefix: host("switch1"), Mode: pb.SubscriptionList_POLL, Subscription: []*pb.Subscription{ifaceSub(pb.SubscriptionMode_ON_CHANGE, 0)}},
		"heartbeat too fast": {Prefix: host("switch1"), Mode: pb.SubscriptionList_STREAM, Subscription: []*pb.Subscription{
			{Path: p("system", "state", "hostname"), Mode: pb.SubscriptionMode_ON_CHANGE, HeartbeatInterval: uint64(time.Millisecond)}}},
		"too fast":  {Prefix: host("switch1"), Mode: pb.SubscriptionList_STREAM, Subscription: []*pb.Subscription{ifaceSub(pb.SubscriptionMode_SAMPLE, time.Millisecond)}},
		"empty":     {Prefix: host("switch1"), Mode: pb.SubscriptionList_ONCE},
		"no target": {Mode: pb.SubscriptionList_ONCE, Subscription: []*pb.Subscription{ifaceSub(pb.SubscriptionMode_SAMPLE, 0)}},
	}
	for name, list := range cases {
		st := subscribe(t, e, ctx, list)
		_, err := st.Recv()
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	st := subscribe(t, e, context.Background(), &pb.SubscriptionList{Prefix: host("switch1"), Mode: pb.SubscriptionList_ONCE, Subscription: []*pb.Subscription{ifaceSub(pb.SubscriptionMode_SAMPLE, 0)}})
	_, err := st.Recv()
	wantCode(t, err, codes.Unauthenticated)
}

// feed reads a stream in the background so tests can wait with a timeout.
func feed(st pb.GNMI_SubscribeClient) chan *pb.SubscribeResponse {
	ch := make(chan *pb.SubscribeResponse, 64)
	go func() {
		defer close(ch)
		for {
			r, err := st.Recv()
			if err != nil {
				return
			}
			ch <- r
		}
	}()
	return ch
}

func next(t *testing.T, ch chan *pb.SubscribeResponse) *pb.SubscribeResponse {
	t.Helper()
	select {
	case r, ok := <-ch:
		if !ok {
			t.Fatal("stream ended")
		}
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("no message")
	}
	return nil
}

func quiet(t *testing.T, ch chan *pb.SubscribeResponse, d time.Duration) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("unexpected message: %v", r)
	case <-time.After(d):
	}
}

func ifaceRows(running string, names ...string) []any {
	out := []any{}
	for _, n := range names {
		out = append(out, map[string]any{".id": "*1", "name": n, "type": "ether", "running": running, "disabled": "false"})
	}
	return out
}

func statusSub(name string, sub *pb.Subscription) *pb.SubscriptionList {
	sub.Path = p("interfaces", "interface[name="+name+"]", "state", "oper-status")
	return &pb.SubscriptionList{Prefix: host("switch1"), Mode: pb.SubscriptionList_STREAM, Encoding: pb.Encoding_PROTO, Subscription: []*pb.Subscription{sub}}
}

func TestSubscribeOnChange(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	e.server.OnChangeInterval = 30 * time.Millisecond
	e.dev.set("interface", ifaceRows("true", "ether1"))
	ctx, cancel := context.WithCancel(as("alice", "pw"))
	defer cancel()
	ch := feed(subscribe(t, e, ctx, statusSub("ether1", &pb.Subscription{Mode: pb.SubscriptionMode_ON_CHANGE})))
	if u := next(t, ch).GetUpdate().GetUpdate(); len(u) != 1 || u[0].Val.GetStringVal() != "UP" {
		t.Fatalf("initial: %v", u)
	}
	if !next(t, ch).GetSyncResponse() {
		t.Fatal("want sync_response after the initial values")
	}
	quiet(t, ch, 200*time.Millisecond)

	e.dev.set("interface", ifaceRows("false", "ether1"))
	if u := next(t, ch).GetUpdate().GetUpdate(); len(u) != 1 || u[0].Val.GetStringVal() != "DOWN" {
		t.Fatalf("change: %v", u)
	}
	quiet(t, ch, 200*time.Millisecond)

	e.dev.set("interface", ifaceRows("false"))
	n := next(t, ch).GetUpdate()
	if len(n.GetUpdate()) != 0 || len(n.GetDelete()) != 1 || model.PathString(n.GetDelete()[0]) != "/interfaces/interface[name=ether1]/state/oper-status" {
		t.Fatalf("delete: %v", n)
	}
	quiet(t, ch, 200*time.Millisecond)

	e.dev.set("interface", ifaceRows("true", "ether1"))
	if u := next(t, ch).GetUpdate().GetUpdate(); len(u) != 1 || u[0].Val.GetStringVal() != "UP" {
		t.Fatalf("reappear: %v", u)
	}
}

func TestSubscribeOnChangeEntryMissingAtStart(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	e.server.OnChangeInterval = 30 * time.Millisecond
	e.dev.set("interface", ifaceRows("true", "ether1"))
	ctx, cancel := context.WithCancel(as("alice", "pw"))
	defer cancel()
	ch := feed(subscribe(t, e, ctx, statusSub("ether9", &pb.Subscription{Mode: pb.SubscriptionMode_ON_CHANGE})))
	if r := next(t, ch); r.GetUpdate() != nil || !r.GetSyncResponse() {
		t.Fatalf("want only sync_response: %v", r)
	}
	e.dev.set("interface", ifaceRows("true", "ether1", "ether9"))
	if u := next(t, ch).GetUpdate().GetUpdate(); len(u) != 1 {
		t.Fatalf("appear: %v", u)
	}
}

func TestSubscribeOnChangeUpdatesOnly(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	e.server.OnChangeInterval = 30 * time.Millisecond
	e.dev.set("interface", ifaceRows("true", "ether1"))
	ctx, cancel := context.WithCancel(as("alice", "pw"))
	defer cancel()
	list := statusSub("ether1", &pb.Subscription{Mode: pb.SubscriptionMode_ON_CHANGE})
	list.UpdatesOnly = true
	ch := feed(subscribe(t, e, ctx, list))
	if !next(t, ch).GetSyncResponse() {
		t.Fatal("want sync_response first")
	}
	quiet(t, ch, 200*time.Millisecond)
	e.dev.set("interface", ifaceRows("false", "ether1"))
	if u := next(t, ch).GetUpdate().GetUpdate(); len(u) != 1 || u[0].Val.GetStringVal() != "DOWN" {
		t.Fatalf("change: %v", u)
	}
}

func TestSubscribeHeartbeatResendsUnchanged(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	e.server.OnChangeInterval = 30 * time.Millisecond
	e.server.MinSampleInterval = 20 * time.Millisecond
	e.dev.set("interface", ifaceRows("true", "ether1"))
	ctx, cancel := context.WithCancel(as("alice", "pw"))
	defer cancel()
	ch := feed(subscribe(t, e, ctx, statusSub("ether1", &pb.Subscription{Mode: pb.SubscriptionMode_ON_CHANGE, HeartbeatInterval: uint64(150 * time.Millisecond)})))
	next(t, ch)
	next(t, ch)
	start := time.Now()
	r := next(t, ch)
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Fatalf("heartbeat after %s, before its interval", d)
	}
	if u := r.GetUpdate().GetUpdate(); len(u) != 1 || u[0].Val.GetStringVal() != "UP" {
		t.Fatalf("heartbeat: %v", r)
	}
}

func TestSubscribeSuppressRedundantOnSample(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	e.dev.set("interface", ifaceRows("true", "ether1"))
	ctx, cancel := context.WithCancel(as("alice", "pw"))
	defer cancel()
	ch := feed(subscribe(t, e, ctx, statusSub("ether1", &pb.Subscription{Mode: pb.SubscriptionMode_SAMPLE, SampleInterval: uint64(30 * time.Millisecond), SuppressRedundant: true})))
	next(t, ch)
	next(t, ch)
	quiet(t, ch, 250*time.Millisecond)
	e.dev.set("interface", ifaceRows("false", "ether1"))
	if u := next(t, ch).GetUpdate().GetUpdate(); len(u) != 1 || u[0].Val.GetStringVal() != "DOWN" {
		t.Fatalf("change: %v", u)
	}
}
