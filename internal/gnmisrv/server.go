// Package gnmisrv implements a small gNMI server that proxies a fixed set of
// OpenConfig leaves to the RouterOS REST API of the device named in the
// request's Prefix.Target. The caller's gNMI username and password are passed
// to the device, so the device decides what the caller may do.
package gnmisrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

const gnmiVersion = "0.10.0"

type Server struct {
	pb.UnimplementedGNMIServer
	fleet *routeros.Fleet
}

func New(f *routeros.Fleet) *Server { return &Server{fleet: f} }

// Capabilities does not touch a device, so it needs no credentials.
func (s *Server) Capabilities(context.Context, *pb.CapabilityRequest) (*pb.CapabilityResponse, error) {
	return &pb.CapabilityResponse{
		SupportedModels: []*pb.ModelData{
			{Name: "openconfig-system", Organization: "OpenConfig working group"},
		},
		SupportedEncodings: []pb.Encoding{pb.Encoding_JSON_IETF, pb.Encoding_JSON, pb.Encoding_PROTO},
		GNMIVersion:        gnmiVersion,
	}, nil
}

// client builds the device client from the request's target and credentials.
func (s *Server) client(ctx context.Context, prefix *pb.Path) (*routeros.Client, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	user, pass := first(md, "username"), first(md, "password")
	if user == "" {
		return nil, status.Error(codes.Unauthenticated, "username and password metadata are required")
	}
	if prefix.GetTarget() == "" {
		return nil, status.Error(codes.InvalidArgument, "prefix.target (a device host name) is required")
	}
	c, err := s.fleet.Client(prefix.GetTarget(), user, pass)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return c, nil
}

func (s *Server) Get(ctx context.Context, req *pb.GetRequest) (*pb.GetResponse, error) {
	ros, err := s.client(ctx, req.GetPrefix())
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixNano()
	resp := &pb.GetResponse{}
	for _, full := range fullPaths(req.GetPrefix(), req.GetPath()) {
		l, ok := lookup(full)
		if !ok {
			return nil, status.Errorf(codes.NotFound, "path %s is not supported", pathString(full))
		}
		val, err := read(ctx, ros, l)
		if err != nil {
			return nil, rosStatus(err)
		}
		tv, err := typed(val, req.GetEncoding())
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		resp.Notification = append(resp.Notification, &pb.Notification{
			Timestamp: now,
			Prefix:    req.GetPrefix(),
			Update:    []*pb.Update{{Path: pathRelativeTo(req.GetPrefix(), full), Val: tv}},
		})
	}
	return resp, nil
}

// Set validates every operation first, then applies them. RouterOS has no
// transaction across REST calls, so a failure partway through is not rolled back.
func (s *Server) Set(ctx context.Context, req *pb.SetRequest) (*pb.SetResponse, error) {
	ros, err := s.client(ctx, req.GetPrefix())
	if err != nil {
		return nil, err
	}
	type op struct {
		l   leaf
		val string
		res *pb.UpdateResult
	}
	var ops []op
	add := func(p *pb.Path, tv *pb.TypedValue, kind pb.UpdateResult_Operation) error {
		l, ok := lookup(fullPath(req.GetPrefix(), p))
		if !ok {
			return status.Errorf(codes.NotFound, "path %s is not supported", pathString(fullPath(req.GetPrefix(), p)))
		}
		if !l.writable {
			return status.Errorf(codes.InvalidArgument, "path %s is read-only", l.ocPath)
		}
		v, err := scalar(tv)
		if err != nil {
			return status.Error(codes.InvalidArgument, err.Error())
		}
		ops = append(ops, op{l, v, &pb.UpdateResult{Path: p, Op: kind}})
		return nil
	}
	if len(req.GetDelete()) > 0 {
		return nil, status.Error(codes.Unimplemented, "delete is not supported")
	}
	for _, u := range req.GetReplace() {
		if err := add(u.GetPath(), u.GetVal(), pb.UpdateResult_REPLACE); err != nil {
			return nil, err
		}
	}
	for _, u := range req.GetUpdate() {
		if err := add(u.GetPath(), u.GetVal(), pb.UpdateResult_UPDATE); err != nil {
			return nil, err
		}
	}
	resp := &pb.SetResponse{Prefix: req.GetPrefix(), Timestamp: time.Now().UnixNano()}
	for _, o := range ops {
		if err := ros.Set(ctx, o.l.resource, map[string]any{o.l.field: o.val}); err != nil {
			return nil, rosStatus(err)
		}
		resp.Response = append(resp.Response, o.res)
	}
	return resp, nil
}

func read(ctx context.Context, ros *routeros.Client, l leaf) (string, error) {
	obj, err := ros.Get(ctx, l.resource)
	if err != nil {
		return "", err
	}
	v, ok := obj[l.field]
	if !ok {
		return "", fmt.Errorf("routeros %s has no field %q", l.resource, l.field)
	}
	return fmt.Sprint(v), nil
}

// rosStatus maps a device or network error to a gRPC status.
func rosStatus(err error) error {
	var he *routeros.HTTPError
	var dns *net.DNSError
	switch {
	case errors.As(err, &he):
		switch he.Status {
		case http.StatusUnauthorized:
			return status.Error(codes.Unauthenticated, "the device rejected the credentials")
		case http.StatusForbidden:
			return status.Error(codes.PermissionDenied, he.Error())
		case http.StatusInternalServerError:
			// RouterOS reports a missing policy as 500, not 403: "not allowed (9)"
			// at login (no api policy) and "not enough permissions (9)" for a write.
			if strings.Contains(he.Body, "not allowed") || strings.Contains(he.Body, "not enough permissions") {
				return status.Error(codes.PermissionDenied, he.Error())
			}
		}
		return status.Error(codes.Unavailable, he.Error())
	case errors.Is(err, routeros.ErrNotAllowed):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &dns) && dns.IsNotFound:
		return status.Error(codes.NotFound, "unknown target: "+err.Error())
	}
	return status.Error(codes.Unavailable, err.Error())
}

func typed(v string, enc pb.Encoding) (*pb.TypedValue, error) {
	switch enc {
	case pb.Encoding_JSON, pb.Encoding_JSON_IETF:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if enc == pb.Encoding_JSON {
			return &pb.TypedValue{Value: &pb.TypedValue_JsonVal{JsonVal: b}}, nil
		}
		return &pb.TypedValue{Value: &pb.TypedValue_JsonIetfVal{JsonIetfVal: b}}, nil
	default:
		return &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: v}}, nil
	}
}

func scalar(tv *pb.TypedValue) (string, error) {
	switch v := tv.GetValue().(type) {
	case *pb.TypedValue_StringVal:
		return v.StringVal, nil
	case *pb.TypedValue_JsonVal:
		return jsonString(v.JsonVal)
	case *pb.TypedValue_JsonIetfVal:
		return jsonString(v.JsonIetfVal)
	default:
		return "", fmt.Errorf("unsupported value type %T", v)
	}
}

func jsonString(b []byte) (string, error) {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("value must be a JSON string: %w", err)
	}
	return s, nil
}

func fullPath(prefix, p *pb.Path) *pb.Path {
	return &pb.Path{Elem: append(append([]*pb.PathElem{}, prefix.GetElem()...), p.GetElem()...)}
}

func fullPaths(prefix *pb.Path, ps []*pb.Path) []*pb.Path {
	out := make([]*pb.Path, 0, len(ps))
	for _, p := range ps {
		out = append(out, fullPath(prefix, p))
	}
	return out
}

func pathRelativeTo(prefix, full *pb.Path) *pb.Path {
	return &pb.Path{Elem: full.GetElem()[len(prefix.GetElem()):]}
}

func first(md metadata.MD, k string) string {
	if v := md.Get(k); len(v) > 0 {
		return v[0]
	}
	return ""
}
