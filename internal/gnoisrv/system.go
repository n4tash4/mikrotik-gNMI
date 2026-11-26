// Package gnoisrv implements the gNOI System service on top of RouterOS REST.
//
// gNOI requests carry no target, so the device is named in the gRPC metadata
// key "target", next to "username" and "password". The same rules apply as for
// gNMI: the name gets the configured domain, must resolve inside the allow list,
// and the caller's own credentials are used on the device.
package gnoisrv

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/openconfig/gnoi/system"
	"github.com/openconfig/gnoi/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/n4tash4/mikrotik-gNMI/internal/model"
	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

// Device is the part of a RouterOS client the service needs.
type Device interface {
	Command(ctx context.Context, command string, args map[string]any) ([]routeros.Row, error)
	Rows(ctx context.Context, resource string) ([]routeros.Row, error)
}

type Server struct {
	system.UnimplementedSystemServer
	// Dial returns the device for a target and credentials.
	Dial func(target, user, pass string) (Device, error)
	// ErrStatus maps device errors to gRPC status errors.
	ErrStatus func(error) error
}

const (
	defaultCount = 5
	maxCount     = 100
	maxHops      = 64
)

func first(md metadata.MD, k string) string {
	if v := md.Get(k); len(v) > 0 {
		return v[0]
	}
	return ""
}

func (s *Server) device(ctx context.Context) (Device, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	user, pass, target := first(md, "username"), first(md, "password"), first(md, "target")
	if user == "" {
		return nil, status.Error(codes.Unauthenticated, "username and password metadata are required")
	}
	if target == "" {
		return nil, status.Error(codes.InvalidArgument, `the "target" metadata key (a device host name) is required`)
	}
	d, err := s.Dial(target, user, pass)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return d, nil
}

func (s *Server) fail(err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	if s.ErrStatus != nil {
		return s.ErrStatus(err)
	}
	return status.Error(codes.Unavailable, err.Error())
}

func vrf(ni string) string {
	if ni == "" || ni == "default" {
		return ""
	}
	return ni
}

func checkDestination(d string, l3 types.L3Protocol) error {
	if d == "" {
		return status.Error(codes.InvalidArgument, "destination is required")
	}
	if strings.ContainsAny(d, " \t\"\\") {
		return status.Error(codes.InvalidArgument, "destination is not a host name or address")
	}
	if a, err := netip.ParseAddr(d); err == nil {
		if (l3 == types.L3Protocol_IPV4 && !a.Is4()) || (l3 == types.L3Protocol_IPV6 && a.Is4()) {
			return status.Error(codes.InvalidArgument, "destination does not match l3protocol")
		}
	}
	return nil
}

func dur(s string) int64 {
	d, err := model.ParseDuration(s)
	if err != nil {
		return 0
	}
	return int64(d)
}

func atoi(s string) int32 {
	n, _ := strconv.Atoi(s)
	return int32(n)
}

// Ping runs /ping on the device. RouterOS answers when every packet is done,
// so the replies stream back together at the end, followed by the summary.
func (s *Server) Ping(req *system.PingRequest, stream system.System_PingServer) error {
	if err := checkDestination(req.GetDestination(), req.GetL3Protocol()); err != nil {
		return err
	}
	count := req.GetCount()
	switch {
	case count == 0:
		count = defaultCount
	case count < 0:
		return status.Error(codes.InvalidArgument, "continuous ping (count -1) is not supported")
	case count > maxCount:
		return status.Errorf(codes.InvalidArgument, "count must be at most %d", maxCount)
	}
	interval := time.Duration(req.GetInterval())
	if interval == 0 {
		interval = time.Second
	}
	if interval < 10*time.Millisecond {
		return status.Error(codes.InvalidArgument, "interval must be at least 10ms")
	}
	args := map[string]any{
		"address":  req.GetDestination(),
		"count":    strconv.Itoa(int(count)),
		"interval": fmt.Sprintf("%dms", interval.Milliseconds()),
	}
	if req.GetSource() != "" {
		args["src-address"] = req.GetSource()
	}
	if v := vrf(req.GetNetworkInstance()); v != "" {
		args["vrf"] = v
	}
	if req.GetSize() > 0 {
		// RouterOS counts the IP and ICMP headers; gNOI counts the payload only.
		hdr := int32(28)
		if a, err := netip.ParseAddr(req.GetDestination()); err == nil && a.Is6() {
			hdr = 48
		}
		args["size"] = strconv.Itoa(int(req.GetSize() + hdr))
	}
	if req.GetDoNotFragment() {
		args["do-not-fragment"] = "yes"
	}
	dev, err := s.device(stream.Context())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(stream.Context(), time.Duration(count)*interval+10*time.Second)
	defer cancel()
	rows, err := dev.Command(ctx, "ping", args)
	if err != nil {
		return s.fail(err)
	}
	var last routeros.Row
	var rtts []int64
	for _, r := range rows {
		last = r
		if r["status"] != nil && r["status"] != "" {
			continue
		}
		t, _ := r["time"].(string)
		if t == "" {
			continue
		}
		rtt := dur(t)
		rtts = append(rtts, rtt)
		resp := &system.PingResponse{
			Source:   fmt.Sprint(r["host"]),
			Time:     rtt,
			Sequence: atoi(fmt.Sprint(r["seq"])),
			Ttl:      atoi(fmt.Sprint(r["ttl"])),
		}
		if size := atoi(fmt.Sprint(r["size"])); size > 0 {
			resp.Bytes = size
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	if last == nil {
		return status.Error(codes.Unknown, "the device returned no ping results")
	}
	sum := &system.PingResponse{
		Source:   req.GetDestination(),
		Sent:     atoi(fmt.Sprint(last["sent"])),
		Received: atoi(fmt.Sprint(last["received"])),
	}
	if len(rtts) > 0 {
		sum.MinTime = dur(fmt.Sprint(last["min-rtt"]))
		sum.AvgTime = dur(fmt.Sprint(last["avg-rtt"]))
		sum.MaxTime = dur(fmt.Sprint(last["max-rtt"]))
		sum.StdDev = stddev(rtts)
	}
	return stream.Send(sum)
}

func stddev(v []int64) int64 {
	if len(v) < 2 {
		return 0
	}
	var mean float64
	for _, x := range v {
		mean += float64(x)
	}
	mean /= float64(len(v))
	var s float64
	for _, x := range v {
		s += (float64(x) - mean) * (float64(x) - mean)
	}
	return int64(math.Sqrt(s / float64(len(v))))
}

// Traceroute runs /tool/traceroute with one probe per hop. RouterOS returns
// the hop table as it grows, in numbered sections; the last section is the
// final table.
func (s *Server) Traceroute(req *system.TracerouteRequest, stream system.System_TracerouteServer) error {
	if err := checkDestination(req.GetDestination(), req.GetL3Protocol()); err != nil {
		return err
	}
	if req.GetInitialTtl() > 1 {
		return status.Error(codes.InvalidArgument, "initial_ttl other than 1 is not supported")
	}
	hops := req.GetMaxTtl()
	if hops == 0 {
		hops = 30
	}
	if hops < 0 || hops > maxHops {
		return status.Errorf(codes.InvalidArgument, "max_ttl must be between 1 and %d", maxHops)
	}
	args := map[string]any{"address": req.GetDestination(), "count": "1", "max-hops": strconv.Itoa(int(hops))}
	switch req.GetL4Protocol() {
	case system.TracerouteRequest_ICMP:
		args["protocol"] = "icmp"
	case system.TracerouteRequest_UDP:
		args["protocol"] = "udp"
	default:
		return status.Error(codes.InvalidArgument, "TCP probes are not supported; use ICMP or UDP")
	}
	if req.GetWait() > 0 {
		args["timeout"] = fmt.Sprintf("%dms", time.Duration(req.GetWait()).Milliseconds())
	}
	if req.GetSource() != "" {
		args["src-address"] = req.GetSource()
	}
	if v := vrf(req.GetNetworkInstance()); v != "" {
		args["vrf"] = v
	}
	if req.GetDoNotFragment() {
		return status.Error(codes.InvalidArgument, "do_not_fragment is not supported for traceroute")
	}
	dev, err := s.device(stream.Context())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(stream.Context(), time.Duration(hops)*4*time.Second+10*time.Second)
	defer cancel()
	rows, err := dev.Command(ctx, "tool/traceroute", args)
	if err != nil {
		return s.fail(err)
	}
	final := finalSection(rows)
	if err := stream.Send(&system.TracerouteResponse{
		DestinationName: req.GetDestination(), DestinationAddress: req.GetDestination(), Hops: hops,
	}); err != nil {
		return err
	}
	for i, r := range final {
		addr, _ := r["address"].(string)
		resp := &system.TracerouteResponse{Hop: int32(i + 1), Address: addr}
		switch {
		case r["last"] == "timeout" || (addr == "" && r["loss"] == "100"):
			resp.State = system.TracerouteResponse_NONE
		case addr == "":
			continue // not probed yet
		default:
			ms, err := strconv.ParseFloat(fmt.Sprint(r["last"]), 64)
			if err == nil {
				resp.Rtt = int64(ms * float64(time.Millisecond))
			}
			if st, _ := r["status"].(string); st != "" {
				resp.State = traceState(st)
			}
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

func finalSection(rows []routeros.Row) []routeros.Row {
	best := ""
	for _, r := range rows {
		if s, _ := r[".section"].(string); s != "" && (best == "" || atoi(s) > atoi(best)) {
			best = s
		}
	}
	var out []routeros.Row
	for _, r := range rows {
		if s, _ := r[".section"].(string); s == best {
			out = append(out, r)
		}
	}
	return out
}

func traceState(s string) system.TracerouteResponse_State {
	switch {
	case strings.Contains(s, "host-unreachable"):
		return system.TracerouteResponse_HOST_UNREACHABLE
	case strings.Contains(s, "net-unreachable"), strings.Contains(s, "network-unreachable"):
		return system.TracerouteResponse_NETWORK_UNREACHABLE
	case strings.Contains(s, "prohibited"):
		return system.TracerouteResponse_PROHIBITED
	}
	return system.TracerouteResponse_UNKNOWN
}

// Time reads the device clock.
func (s *Server) Time(ctx context.Context, _ *system.TimeRequest) (*system.TimeResponse, error) {
	dev, err := s.device(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := dev.Rows(ctx, "system/clock")
	if err != nil {
		return nil, s.fail(err)
	}
	if len(rows) == 0 {
		return nil, status.Error(codes.Unknown, "the device returned no clock")
	}
	t, err := parseClock(rows[0])
	if err != nil {
		return nil, status.Error(codes.Unknown, err.Error())
	}
	return &system.TimeResponse{Time: uint64(t.UnixNano())}, nil
}

func parseClock(r routeros.Row) (time.Time, error) {
	d, _ := r["date"].(string)
	tm, _ := r["time"].(string)
	off, _ := r["gmt-offset"].(string)
	if off == "" {
		off = "+00:00"
	}
	return time.Parse("2006-01-02T15:04:05-07:00", d+"T"+tm+off)
}

// Reboot restarts the device at once with /system/reboot. Only an immediate
// COLD reboot of the whole device exists in RouterOS.
func (s *Server) Reboot(ctx context.Context, req *system.RebootRequest) (*system.RebootResponse, error) {
	if req.GetMethod() != system.RebootMethod_COLD {
		return nil, status.Errorf(codes.Unimplemented, "reboot method %s is not supported; use COLD", req.GetMethod())
	}
	if req.GetDelay() > 0 {
		return nil, status.Error(codes.Unimplemented, "a delayed reboot is not supported")
	}
	if len(req.GetSubcomponents()) > 0 {
		return nil, status.Error(codes.Unimplemented, "rebooting a subcomponent is not supported")
	}
	dev, err := s.device(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := dev.Command(ctx, "system/reboot", nil); err != nil {
		var he *routeros.HTTPError
		if errors.As(err, &he) {
			return nil, s.fail(err)
		}
		// The device may drop the connection as it goes down.
		return nil, status.Errorf(codes.Unknown, "the reboot request was sent but not confirmed: %v", err)
	}
	return &system.RebootResponse{}, nil
}
