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
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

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

type env struct {
	client pb.GNMIClient
	name   *string // the fake device's identity
}

func start(t *testing.T, allow string) env {
	t.Helper()
	name := "router-a"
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
		case u == "ro" && r.Method == http.MethodPost:
			http.Error(w, `{"detail":"not enough permissions (9)"}`, http.StatusInternalServerError)
			return
		case u == "noapi":
			http.Error(w, `{"detail":"std failure: not allowed (9)"}`, http.StatusInternalServerError)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/rest/system/identity":
		case r.Method == http.MethodPost && r.URL.Path == "/rest/system/identity/set":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			name = b["name"]
		default:
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": name})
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
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterGNMIServer(gs, New(fleet))
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return env{pb.NewGNMIClient(conn), &name}
}

func as(user, pass string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "username", user, "password", pass)
}

func p(elems ...string) *pb.Path {
	out := &pb.Path{}
	for _, e := range elems {
		out.Elem = append(out.Elem, &pb.PathElem{Name: e})
	}
	return out
}

func host(target string) *pb.Path { return &pb.Path{Target: target} }

func hostname() *pb.Path { return p("system", "config", "hostname") }

func strVal(v string) *pb.TypedValue {
	return &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: v}}
}

func setHostname(target, v string) *pb.SetRequest {
	return &pb.SetRequest{Prefix: host(target), Update: []*pb.Update{{Path: hostname(), Val: strVal(v)}}}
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

func TestGetSetRoundTripPassesCredentialsThrough(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	got, err := get(e, as("alice", "pw"), "switch1", hostname())
	if err != nil {
		t.Fatal(err)
	}
	if v := got.Notification[0].Update[0].Val.GetStringVal(); v != "router-a" {
		t.Fatalf("got %q", v)
	}
	if got.Notification[0].Prefix.GetTarget() != "switch1" {
		t.Fatalf("target not echoed: %v", got.Notification[0].Prefix)
	}
	if _, err := e.client.Set(as("alice", "pw"), setHostname("switch1", "router-b")); err != nil {
		t.Fatal(err)
	}
	if *e.name != "router-b" {
		t.Fatalf("device name %q", *e.name)
	}
}

func TestAuthFailures(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	_, err := get(e, context.Background(), "switch1", hostname())
	wantCode(t, err, codes.Unauthenticated) // no credentials at all
	_, err = get(e, as("alice", "wrong"), "switch1", hostname())
	wantCode(t, err, codes.Unauthenticated) // device says 401
	_, err = get(e, as("nope", "pw"), "switch1", hostname())
	wantCode(t, err, codes.PermissionDenied) // device says 403
	_, err = e.client.Set(as("ro", "pw"), setHostname("switch1", "x"))
	wantCode(t, err, codes.PermissionDenied) // device says 500 "not allowed"
	_, err = get(e, as("noapi", "pw"), "switch1", hostname())
	wantCode(t, err, codes.PermissionDenied) // user lacks the api policy
	if *e.name != "router-a" {
		t.Fatalf("a rejected Set changed the device: %q", *e.name)
	}
}

func TestTargetValidation(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	ctx := as("alice", "pw")
	for _, bad := range []string{"", "switch1.other.example", "switch1.", "../x", "a b", "-x", "switch1/evil", "switch1:80", "switch1@evil"} {
		_, err := get(e, ctx, bad, hostname())
		wantCode(t, err, codes.InvalidArgument)
	}
	_, err := get(e, ctx, "nosuch", hostname())
	wantCode(t, err, codes.NotFound)
}

func TestAllowList(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	ctx := as("alice", "pw")
	_, err := get(e, ctx, "far", hostname())
	wantCode(t, err, codes.PermissionDenied) // resolves outside the allow list
	_, err = get(e, ctx, "mixed", hostname())
	wantCode(t, err, codes.PermissionDenied) // one bad address is enough to refuse
	e2 := start(t, "192.0.2.0/24")
	_, err = get(e2, ctx, "switch1", hostname())
	wantCode(t, err, codes.PermissionDenied) // 127.0.0.1 is not in this list
}

func TestCertificateNameIsVerified(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	// other.lab.test resolves to the same server, whose certificate is only for switch1.lab.test.
	_, err := get(e, as("alice", "pw"), "other", hostname())
	wantCode(t, err, codes.Unavailable)
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("expected a certificate error, got %v", err)
	}
}

func TestPathErrors(t *testing.T) {
	e := start(t, "127.0.0.0/8")
	ctx := as("alice", "pw")
	_, err := e.client.Set(ctx, &pb.SetRequest{Prefix: host("switch1"), Update: []*pb.Update{
		{Path: p("system", "state", "hostname"), Val: strVal("x")}}})
	wantCode(t, err, codes.InvalidArgument)
	_, err = get(e, ctx, "switch1", p("nope"))
	wantCode(t, err, codes.NotFound)
}
