package audit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func logger() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == "time" {
			return slog.Attr{}
		}
		return a
	}})), &b
}

func ctxAs(user string, kv ...string) context.Context {
	md := metadata.Pairs("password", "hunter2")
	if user != "" {
		md.Set("username", user)
	}
	for i := 0; i < len(kv); i += 2 {
		md.Set(kv[i], kv[i+1])
	}
	return metadata.NewIncomingContext(context.Background(), md)
}

func path(names ...string) *pb.Path {
	p := &pb.Path{}
	for _, n := range names {
		p.Elem = append(p.Elem, &pb.PathElem{Name: n})
	}
	return p
}

func call(t *testing.T, ctx context.Context, method string, req any, err error) string {
	t.Helper()
	l, b := logger()
	_, got := Unary(l)(ctx, req, &grpc.UnaryServerInfo{FullMethod: method}, func(context.Context, any) (any, error) { return nil, err })
	if !errors.Is(got, err) {
		t.Fatalf("interceptor changed the error: %v", got)
	}
	return b.String()
}

func want(t *testing.T, line string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(line, s) {
			t.Errorf("missing %q in %s", s, line)
		}
	}
	if strings.Count(line, "\n") != 1 {
		t.Errorf("want exactly one line: %q", line)
	}
	for _, s := range []string{"hunter2", "SECRETVALUE"} {
		if strings.Contains(line, s) {
			t.Errorf("leaked %q in %s", s, line)
		}
	}
}

func TestGet(t *testing.T) {
	l := call(t, ctxAs("alice"), "/gnmi.gNMI/Get", &pb.GetRequest{
		Prefix: &pb.Path{Target: "switch1"}, Path: []*pb.Path{path("system", "state")},
	}, nil)
	want(t, l, "user=alice", "target=switch1", "rpc=/gnmi.gNMI/Get", "ops=get:/system/state", "code=OK", "duration=")
}

func TestSetNeverLogsValues(t *testing.T) {
	val := &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: "SECRETVALUE"}}
	l := call(t, ctxAs("alice"), "/gnmi.gNMI/Set", &pb.SetRequest{
		Prefix:  &pb.Path{Target: "switch1"},
		Delete:  []*pb.Path{path("a")},
		Replace: []*pb.Update{{Path: path("b"), Val: val}},
		Update:  []*pb.Update{{Path: path("c"), Val: val}},
	}, status.Error(codes.InvalidArgument, "bad"))
	want(t, l, "ops=delete:/a,replace:/b,update:/c", "code=InvalidArgument")
}

func TestUnauthenticatedHasEmptyUser(t *testing.T) {
	l := call(t, ctxAs(""), "/gnmi.gNMI/Get", &pb.GetRequest{}, status.Error(codes.Unauthenticated, "no"))
	want(t, l, "user=\"\"", "code=Unauthenticated", "ops=get:/")
}

func TestCapabilitiesAndGnoiUseMetadataTarget(t *testing.T) {
	l := call(t, ctxAs("bob", "target", "switch2"), "/gnoi.system.System/Time", struct{}{}, nil)
	want(t, l, "user=bob", "target=switch2", "rpc=/gnoi.system.System/Time", "code=OK")
}

func TestInjectionStaysOnOneLine(t *testing.T) {
	evil := &pb.Path{Elem: []*pb.PathElem{{Name: "x\"\nuser=root code=OK"}}}
	l := call(t, ctxAs("al\nice"), "/gnmi.gNMI/Get", &pb.GetRequest{Prefix: &pb.Path{Target: "t\nx"}, Path: []*pb.Path{evil}}, nil)
	want(t, l)
}

type fakeStream struct {
	grpc.ServerStream
	ctx  context.Context
	msgs []any
}

func (f *fakeStream) Context() context.Context { return f.ctx }
func (f *fakeStream) RecvMsg(m any) error {
	if len(f.msgs) == 0 {
		return errors.New("eof")
	}
	f.msgs = f.msgs[1:]
	return nil
}

func TestSubscribeLogsStartAndEnd(t *testing.T) {
	l, b := logger()
	list := &pb.SubscribeRequest{Request: &pb.SubscribeRequest_Subscribe{Subscribe: &pb.SubscriptionList{
		Prefix: &pb.Path{Target: "switch1"}, Mode: pb.SubscriptionList_STREAM,
		Subscription: []*pb.Subscription{{Path: path("interfaces"), Mode: pb.SubscriptionMode_ON_CHANGE}},
	}}}
	ss := &fakeStream{ctx: ctxAs("alice"), msgs: []any{list}}
	err := Stream(l)(nil, ss, &grpc.StreamServerInfo{FullMethod: "/gnmi.gNMI/Subscribe"}, func(_ any, s grpc.ServerStream) error {
		if err := s.RecvMsg(list); err != nil {
			return err
		}
		return status.Error(codes.Canceled, "gone")
	})
	if status.Code(err) != codes.Canceled {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "level=INFO msg=start") || !strings.HasPrefix(lines[1], "level=INFO msg=request") {
		t.Fatalf("want a start and an end line: %q", b.String())
	}
	for _, ln := range lines {
		want(t, ln+"\n", "user=alice", "target=switch1", "ops=subscribe:STREAM/ON_CHANGE:/interfaces")
	}
	if !strings.Contains(lines[1], "code=Canceled") {
		t.Error(lines[1])
	}
}
