// Package gnmisrv implements a small gNMI server that proxies a fixed set of
// OpenConfig leaves to the RouterOS REST API.
package gnmisrv

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

const gnmiVersion = "0.10.0"

type Server struct {
	pb.UnimplementedGNMIServer
	ros *routeros.Client
}

func New(ros *routeros.Client) *Server { return &Server{ros: ros} }

func (s *Server) Capabilities(context.Context, *pb.CapabilityRequest) (*pb.CapabilityResponse, error) {
	return &pb.CapabilityResponse{
		SupportedModels: []*pb.ModelData{
			{Name: "openconfig-system", Organization: "OpenConfig working group"},
		},
		SupportedEncodings: []pb.Encoding{pb.Encoding_JSON_IETF, pb.Encoding_JSON, pb.Encoding_PROTO},
		GNMIVersion:        gnmiVersion,
	}, nil
}

func (s *Server) Get(ctx context.Context, req *pb.GetRequest) (*pb.GetResponse, error) {
	now := time.Now().UnixNano()
	resp := &pb.GetResponse{}
	for _, full := range fullPaths(req.GetPrefix(), req.GetPath()) {
		l, ok := lookup(full)
		if !ok {
			return nil, status.Errorf(codes.NotFound, "path %s is not supported", pathString(full))
		}
		val, err := s.read(ctx, l)
		if err != nil {
			return nil, status.Error(codes.Unavailable, err.Error())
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
		if err := s.ros.Set(ctx, o.l.resource, map[string]any{o.l.field: o.val}); err != nil {
			return nil, status.Error(codes.Unavailable, err.Error())
		}
		resp.Response = append(resp.Response, o.res)
	}
	return resp, nil
}

func (s *Server) read(ctx context.Context, l leaf) (string, error) {
	obj, err := s.ros.Get(ctx, l.resource)
	if err != nil {
		return "", err
	}
	v, ok := obj[l.field]
	if !ok {
		return "", fmt.Errorf("routeros %s has no field %q", l.resource, l.field)
	}
	return fmt.Sprint(v), nil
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

// BasicAuth returns unary and stream interceptors that require the gNMI
// "username" and "password" metadata keys to match.
func BasicAuth(user, pass string) []grpc.ServerOption {
	check := func(ctx context.Context) error {
		md, _ := metadata.FromIncomingContext(ctx)
		u, p := first(md, "username"), first(md, "password")
		okU := subtle.ConstantTimeCompare([]byte(u), []byte(user))
		okP := subtle.ConstantTimeCompare([]byte(p), []byte(pass))
		if okU&okP != 1 {
			return status.Error(codes.Unauthenticated, "invalid credentials")
		}
		return nil
	}
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			if err := check(ctx); err != nil {
				return nil, err
			}
			return h(ctx, req)
		}),
		grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
			if err := check(ss.Context()); err != nil {
				return err
			}
			return h(srv, ss)
		}),
	}
}

func first(md metadata.MD, k string) string {
	if v := md.Get(k); len(v) > 0 {
		return v[0]
	}
	return ""
}
