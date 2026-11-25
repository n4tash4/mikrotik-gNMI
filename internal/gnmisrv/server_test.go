package gnmisrv

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

func start(t *testing.T) (pb.GNMIClient, *string) {
	t.Helper()
	name := "router-a"
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "api" || p != "pw" || (r.URL.Path != "/rest/system/identity" && r.URL.Path != "/rest/system/identity/set") {
			http.Error(w, "bad", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/rest/system/identity/set" {
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			name = b["name"]
		}
		if r.Method == http.MethodPatch || (r.Method == http.MethodPost && r.URL.Path != "/rest/system/identity/set") {
			http.Error(w, "bad method", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": name})
	}))
	t.Cleanup(fake.Close)

	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer(BasicAuth("u", "p")...)
	pb.RegisterGNMIServer(gs, New(routeros.New(fake.URL+"/rest", "api", "pw", false)))
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return pb.NewGNMIClient(conn), &name
}

func authed() context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "username", "u", "password", "p")
}

func hostPath() *pb.Path {
	return &pb.Path{Elem: []*pb.PathElem{{Name: "system"}, {Name: "config"}, {Name: "hostname"}}}
}

func TestGetSetRoundTrip(t *testing.T) {
	c, name := start(t)
	got, err := c.Get(authed(), &pb.GetRequest{Encoding: pb.Encoding_PROTO, Path: []*pb.Path{hostPath()}})
	if err != nil {
		t.Fatal(err)
	}
	if v := got.Notification[0].Update[0].Val.GetStringVal(); v != "router-a" {
		t.Fatalf("got %q", v)
	}
	_, err = c.Set(authed(), &pb.SetRequest{Update: []*pb.Update{
		{Path: hostPath(), Val: &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: "router-b"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if *name != "router-b" {
		t.Fatalf("router name %q", *name)
	}
}

func TestRejects(t *testing.T) {
	c, _ := start(t)
	if _, err := c.Capabilities(context.Background(), &pb.CapabilityRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no creds: %v", err)
	}
	ro := &pb.Path{Elem: []*pb.PathElem{{Name: "system"}, {Name: "state"}, {Name: "hostname"}}}
	_, err := c.Set(authed(), &pb.SetRequest{Update: []*pb.Update{
		{Path: ro, Val: &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: "x"}}}}})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("read-only set: %v", err)
	}
	_, err = c.Get(authed(), &pb.GetRequest{Path: []*pb.Path{{Elem: []*pb.PathElem{{Name: "nope"}}}}})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unknown path: %v", err)
	}
}
