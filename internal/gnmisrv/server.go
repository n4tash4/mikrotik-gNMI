// Package gnmisrv implements a gNMI server that answers from the RouterOS REST
// API of the device named in each request's Prefix.Target. The caller's gNMI
// username and password are passed to the device, so the device decides what
// the caller may do. The OpenConfig mapping lives in package model.
package gnmisrv

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/n4tash4/mikrotik-gNMI/internal/model"
	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

const gnmiVersion = "0.10.0"

type Server struct {
	pb.UnimplementedGNMIServer
	fleet *routeros.Fleet
	model *model.Model
	// MinSampleInterval is the shortest sample_interval a stream may ask for.
	// Each sample is a set of REST calls to the device.
	MinSampleInterval time.Duration
	// OnChangeInterval is how often an ON_CHANGE subscription samples the
	// device. RouterOS REST cannot push changes, so the agent compares samples.
	OnChangeInterval time.Duration
	// MonitorTTL is how long a monitor answer (spanning tree state) is reused
	// for the same caller and device. Zero turns the cache off. Set it before
	// the first request.
	MonitorTTL time.Duration

	monitorOnce  sync.Once
	monitorCache *monitorCache
}

func New(f *routeros.Fleet) *Server {
	return &Server{fleet: f, model: model.New(), MinSampleInterval: 5 * time.Second, OnChangeInterval: 10 * time.Second, MonitorTTL: 30 * time.Second}
}

// Capabilities does not touch a device, so it needs no credentials.
func (s *Server) Capabilities(context.Context, *pb.CapabilityRequest) (*pb.CapabilityResponse, error) {
	var models []*pb.ModelData
	for _, name := range model.Modules() {
		models = append(models, &pb.ModelData{Name: name, Organization: model.Organization(name)})
	}
	return &pb.CapabilityResponse{
		SupportedModels:    models,
		SupportedEncodings: []pb.Encoding{pb.Encoding_JSON_IETF, pb.Encoding_JSON, pb.Encoding_PROTO},
		GNMIVersion:        gnmiVersion,
	}, nil
}

// client builds the device client from the request's target and credentials.
// Fleet returns the devices the server answers for.
func (s *Server) Fleet() *routeros.Fleet { return s.fleet }

func (s *Server) client(ctx context.Context, prefix *pb.Path) (model.Device, error) {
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
	s.monitorOnce.Do(func() { s.monitorCache = newMonitorCache(s.MonitorTTL) })
	return &cachedDevice{Device: c, cache: s.monitorCache, target: prefix.GetTarget(), user: user, pass: pass}, nil
}

func checkEncoding(e pb.Encoding) error {
	switch e {
	case pb.Encoding_JSON, pb.Encoding_JSON_IETF, pb.Encoding_PROTO:
		return nil
	}
	return status.Errorf(codes.InvalidArgument, "encoding %s is not supported; use JSON, JSON_IETF or PROTO", e)
}

func (s *Server) Get(ctx context.Context, req *pb.GetRequest) (*pb.GetResponse, error) {
	if err := checkEncoding(req.GetEncoding()); err != nil {
		return nil, err
	}
	ros, err := s.client(ctx, req.GetPrefix())
	if err != nil {
		return nil, err
	}
	paths := fullPaths(req.GetPrefix(), req.GetPath())
	n, err := s.notification(ctx, ros, req.GetPrefix(), paths, req.GetType(), req.GetEncoding())
	if err != nil {
		return nil, err
	}
	return &pb.GetResponse{Notification: []*pb.Notification{n}}, nil
}

// notification reads paths from the device and packs the values.
func (s *Server) notification(ctx context.Context, ros model.Device, prefix *pb.Path, paths []*pb.Path, typ pb.GetRequest_DataType, enc pb.Encoding) (*pb.Notification, error) {
	ups, err := s.sample(ctx, ros, paths, typ)
	if err != nil {
		return nil, err
	}
	return pack(prefix, ups, nil, enc)
}

// sample reads the values at paths from the device.
func (s *Server) sample(ctx context.Context, ros model.Device, paths []*pb.Path, typ pb.GetRequest_DataType) ([]model.Update, error) {
	ups, err := s.model.Get(ctx, ros, paths, typ)
	if err != nil {
		return nil, toStatus(err)
	}
	return ups, nil
}

// pack builds a notification from values and deleted paths.
func pack(prefix *pb.Path, ups []model.Update, deletes []*pb.Path, enc pb.Encoding) (*pb.Notification, error) {
	n := &pb.Notification{
		Timestamp: time.Now().UnixNano(),
		Prefix:    &pb.Path{Target: prefix.GetTarget(), Origin: prefix.GetOrigin()},
		Delete:    deletes,
	}
	for _, u := range ups {
		tv, err := u.TypedValue(enc)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		n.Update = append(n.Update, &pb.Update{Path: u.Path, Val: tv})
	}
	return n, nil
}

// Set validates every operation before it changes anything. Deletes run
// first, then replaces, then updates. A replace is handled as an update: leaves
// the request leaves out are not removed. RouterOS has no transaction across
// REST calls, so a failure while applying is not rolled back.
func (s *Server) Set(ctx context.Context, req *pb.SetRequest) (*pb.SetResponse, error) {
	ros, err := s.client(ctx, req.GetPrefix())
	if err != nil {
		return nil, err
	}
	var ops []model.SetOp
	var deletes []*pb.Path
	resp := &pb.SetResponse{Prefix: req.GetPrefix(), Timestamp: time.Now().UnixNano()}
	for _, d := range req.GetDelete() {
		deletes = append(deletes, fullPath(req.GetPrefix(), d))
		resp.Response = append(resp.Response, &pb.UpdateResult{Path: d, Op: pb.UpdateResult_DELETE})
	}
	add := func(us []*pb.Update, kind pb.UpdateResult_Operation) {
		for _, u := range us {
			ops = append(ops, model.SetOp{Path: fullPath(req.GetPrefix(), u.GetPath()), Val: u.GetVal()})
			resp.Response = append(resp.Response, &pb.UpdateResult{Path: u.GetPath(), Op: kind})
		}
	}
	add(req.GetReplace(), pb.UpdateResult_REPLACE)
	add(req.GetUpdate(), pb.UpdateResult_UPDATE)
	if err := s.model.Set(ctx, ros, deletes, ops); err != nil {
		return nil, toStatus(err)
	}
	return resp, nil
}

// toStatus leaves gRPC errors alone and maps device and network errors.
func toStatus(err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	return rosStatus(err)
}

// ErrorStatus maps a device or network error to a gRPC status.
func ErrorStatus(err error) error { return rosStatus(err) }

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
		case http.StatusBadRequest:
			// The device refused a value, for example an address it cannot parse.
			return status.Error(codes.InvalidArgument, he.Error())
		case http.StatusNotFound:
			return status.Error(codes.NotFound, he.Error())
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
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	return status.Error(codes.Unavailable, err.Error())
}

func fullPath(prefix, p *pb.Path) *pb.Path {
	return &pb.Path{Elem: append(append([]*pb.PathElem{}, prefix.GetElem()...), p.GetElem()...)}
}

// fullPaths joins the prefix to each path. With no paths the prefix itself is the path.
func fullPaths(prefix *pb.Path, ps []*pb.Path) []*pb.Path {
	if len(ps) == 0 {
		return []*pb.Path{fullPath(prefix, &pb.Path{})}
	}
	out := make([]*pb.Path, 0, len(ps))
	for _, p := range ps {
		out = append(out, fullPath(prefix, p))
	}
	return out
}

func first(md metadata.MD, k string) string {
	if v := md.Get(k); len(v) > 0 {
		return v[0]
	}
	return ""
}
