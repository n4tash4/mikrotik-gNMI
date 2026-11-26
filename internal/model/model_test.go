package model

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

type call struct {
	resource, id string
	fields       map[string]any
}

type fakeDevice struct {
	mu      sync.Mutex
	data    map[string][]Row
	patches []call
	sets    []call
	creates []call
	removes []call
	fetches map[string]int
	fail    map[string]error
	// commands counts Command calls by "<command> <numbers>"; their rows come
	// from data under the same key.
	commands map[string]int
	// addrs are the addresses the guard protects; addrsErr makes the lookup fail.
	addrs    []netip.Addr
	addrsErr error
}

func (f *fakeDevice) Addrs(context.Context) ([]netip.Addr, error) { return f.addrs, f.addrsErr }

func (f *fakeDevice) Command(_ context.Context, command string, args map[string]any) ([]Row, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.commands == nil {
		f.commands = map[string]int{}
	}
	key := fmt.Sprintf("%s %v", command, args["numbers"])
	f.commands[key]++
	rows, ok := f.data[key]
	if !ok {
		return nil, &routeros.HTTPError{Method: "POST", Resource: command, Status: 404, Body: "not found"}
	}
	return rows, nil
}

func (f *fakeDevice) Rows(_ context.Context, res string) ([]Row, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fetches == nil {
		f.fetches = map[string]int{}
	}
	f.fetches[res]++
	if f.fail != nil {
		if err, ok := f.fail[res]; ok {
			return nil, err
		}
	}
	rows, ok := f.data[res]
	if !ok {
		return nil, &routeros.HTTPError{Method: "GET", Resource: res, Status: 400, Body: `{"detail":"no such command or directory"}`}
	}
	return rows, nil
}

func (f *fakeDevice) Create(_ context.Context, res string, fields map[string]any) (Row, error) {
	f.creates = append(f.creates, call{res, "", fields})
	return Row{".id": "*NEW"}, nil
}

func (f *fakeDevice) Remove(_ context.Context, res, id string) error {
	f.removes = append(f.removes, call{res, id, nil})
	return nil
}

func (f *fakeDevice) writes() int {
	return len(f.patches) + len(f.sets) + len(f.creates) + len(f.removes)
}

func (f *fakeDevice) SetSingleton(_ context.Context, res string, fields map[string]any) error {
	f.sets = append(f.sets, call{res, "", fields})
	return nil
}

func (f *fakeDevice) PatchItem(_ context.Context, res, id string, fields map[string]any) error {
	f.patches = append(f.patches, call{res, id, fields})
	return nil
}

// Documentation addresses (RFC 5737, RFC 3849) and MACs only: this repo is public.
func fixture() *fakeDevice {
	return &fakeDevice{data: map[string][]Row{
		"interface": {
			{".id": "*1", "name": "ether1", "type": "ether", "mtu": "1500", "actual-mtu": "1500", "running": "true", "disabled": "false",
				"mac-address": "00:00:5E:00:53:01", "rx-byte": "6031920555", "tx-byte": "570128536", "rx-packet": "15936318", "tx-packet": "2708610",
				"rx-drop": "3", "rx-error": "1", "tx-drop": "0", "tx-error": "0"},
			{".id": "*2", "name": "ether2", "type": "ether", "mtu": "1500", "actual-mtu": "1500", "running": "false", "disabled": "true",
				"mac-address": "00:00:5E:00:53:02", "rx-byte": "0", "tx-byte": "0", "rx-packet": "0", "tx-packet": "0"},
			{".id": "*3", "name": "bridge1", "type": "bridge", "mtu": "1500", "actual-mtu": "1500", "running": "true", "disabled": "false", "comment": "lan bridge",
				"rx-byte": "10", "tx-byte": "20", "rx-packet": "1", "tx-packet": "2"},
			{".id": "*4", "name": "vlan10", "type": "vlan", "mtu": "1500", "actual-mtu": "1496", "running": "true", "disabled": "false"},
		},
		"ip/address": {
			{".id": "*1", "address": "192.0.2.10/24", "interface": "vlan10", "disabled": "false"},
			{".id": "*2", "address": "198.51.100.1/30", "interface": "ether1", "disabled": "false", "dynamic": "true"},
		},
		"ipv6/address": {
			{".id": "*1", "address": "2001:db8::1/64", "interface": "bridge1"},
		},
		"ip/arp": {
			{".id": "*1", "address": "192.0.2.1", "mac-address": "00:00:5E:00:53:A1", "interface": "vlan10", "dynamic": "true", "status": "reachable"},
			{".id": "*2", "address": "192.0.2.77", "interface": "vlan10", "status": "incomplete"},
		},
		"ipv6/neighbor": {
			{".id": "*1", "address": "2001:db8::2", "mac-address": "00:00:5E:00:53:A2", "interface": "bridge1", "status": "reachable"},
		},
		"system/identity": {{"name": "sw1"}},
		"system/resource": {{"board-name": "hAP ax S", "platform": "MikroTik", "version": "7.25.1 (stable)", "uptime": "1w3d15h12m29s",
			"cpu-load": "12", "total-memory": "536870912", "free-memory": "284155904"}},
		"system/clock":       {{"date": "2026-11-26", "time": "13:14:37", "gmt-offset": "+00:00", "time-zone-name": "Europe/London"}},
		"system/routerboard": {{"model": "TESTMODEL", "serial-number": "SN0001"}},
		"system/ntp/client":  {{"enabled": "true", "servers": "ntp1.example.com, 192.0.2.123"}},
		"ip/dns":             {{"servers": "192.0.2.53", "dynamic-servers": "192.0.2.54,192.0.2.55"}},
		"user": {
			{".id": "*1", "name": "admin", "group": "full"},
			{".id": "*2", "name": "reader", "group": "read"},
		},
	}}
}

func path(s string) *pb.Path {
	p := &pb.Path{}
	for _, seg := range splitPath(s) {
		if seg == "" {
			continue
		}
		e := &pb.PathElem{Name: seg}
		if i := strings.Index(seg, "["); i >= 0 {
			e.Name = seg[:i]
			e.Key = map[string]string{}
			for _, kv := range strings.Split(strings.Trim(seg[i:], "[]"), "][") {
				k, v, _ := strings.Cut(kv, "=")
				e.Key[k] = v
			}
		}
		p.Elem = append(p.Elem, e)
	}
	return p
}

func get(t *testing.T, dev Device, typ pb.GetRequest_DataType, paths ...string) map[string]any {
	t.Helper()
	var ps []*pb.Path
	for _, p := range paths {
		ps = append(ps, path(p))
	}
	m := New()
	m.Now = func() time.Time { return time.Date(2026, 11, 26, 13, 14, 37, 0, time.UTC) }
	ups, err := m.Get(context.Background(), dev, ps, typ)
	if err != nil {
		t.Fatalf("Get %v: %v", paths, err)
	}
	out := map[string]any{}
	for _, u := range ups {
		out[PathString(u.Path)] = u.Val
	}
	return out
}

func code(err error) codes.Code { return status.Code(err) }

func TestInterfaceStateAndCounters(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface[name=ether1]/state")
	want := map[string]any{
		"/interfaces/interface[name=ether1]/state/name":                  "ether1",
		"/interfaces/interface[name=ether1]/state/type":                  "ethernetCsmacd",
		"/interfaces/interface[name=ether1]/state/enabled":               true,
		"/interfaces/interface[name=ether1]/state/admin-status":          "UP",
		"/interfaces/interface[name=ether1]/state/oper-status":           "UP",
		"/interfaces/interface[name=ether1]/state/mtu":                   uint64(1500),
		"/interfaces/interface[name=ether1]/state/counters/in-octets":    uint64(6031920555),
		"/interfaces/interface[name=ether1]/state/counters/out-octets":   uint64(570128536),
		"/interfaces/interface[name=ether1]/state/counters/in-pkts":      uint64(15936318),
		"/interfaces/interface[name=ether1]/state/counters/out-pkts":     uint64(2708610),
		"/interfaces/interface[name=ether1]/state/counters/in-discards":  uint64(3),
		"/interfaces/interface[name=ether1]/state/counters/in-errors":    uint64(1),
		"/interfaces/interface[name=ether1]/state/counters/out-discards": uint64(0),
		"/interfaces/interface[name=ether1]/state/counters/out-errors":   uint64(0),
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v (%T), want %v", k, got[k], got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d leaves, want %d: %v", len(got), len(want), got)
	}
}

func TestMissingCountersReadAsZeroAndDisabledIsDown(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface[name=ether2]/state")
	if got["/interfaces/interface[name=ether2]/state/counters/in-errors"] != uint64(0) {
		t.Error("a counter the router leaves out should read as 0")
	}
	if got["/interfaces/interface[name=ether2]/state/oper-status"] != "DOWN" || got["/interfaces/interface[name=ether2]/state/admin-status"] != "DOWN" {
		t.Errorf("disabled interface: %v", got)
	}
	if got["/interfaces/interface[name=ether2]/state/enabled"] != false {
		t.Error("enabled should be false")
	}
}

func TestStateMTUPrefersActualMTU(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface[name=vlan10]/state/mtu", "/interfaces/interface[name=vlan10]/config/mtu")
	if got["/interfaces/interface[name=vlan10]/state/mtu"] != uint64(1496) || got["/interfaces/interface[name=vlan10]/config/mtu"] != uint64(1500) {
		t.Fatal(got)
	}
}

func TestWildcardOverAllInterfaces(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface/state/oper-status")
	if len(got) != 4 || got["/interfaces/interface[name=bridge1]/state/oper-status"] != "UP" {
		t.Fatal(got)
	}
	got = get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface[name=*]/state/oper-status")
	if len(got) != 4 {
		t.Fatal("a key of * should match every entry", got)
	}
}

func TestDataTypeSelectsConfigOrState(t *testing.T) {
	cfg := get(t, fixture(), pb.GetRequest_CONFIG, "/interfaces/interface[name=bridge1]")
	for k := range cfg {
		if !strings.Contains(k, "/config/") {
			t.Errorf("CONFIG returned %s", k)
		}
	}
	if cfg["/interfaces/interface[name=bridge1]/config/description"] != "lan bridge" {
		t.Error(cfg)
	}
	st := get(t, fixture(), pb.GetRequest_STATE, "/interfaces/interface[name=bridge1]")
	for k := range st {
		if strings.Contains(k, "/config/") {
			t.Errorf("STATE returned %s", k)
		}
	}
}

func TestEthernetMACOnlyOnEthernet(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface/ethernet/state/mac-address")
	if len(got) != 2 || got["/interfaces/interface[name=ether1]/ethernet/state/mac-address"] != "00:00:5E:00:53:01" {
		t.Fatal(got)
	}
}

func TestAddressesAndNeighbours(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface[name=vlan10]/subinterfaces")
	pre := "/interfaces/interface[name=vlan10]/subinterfaces/subinterface[index=0]/ipv4"
	if got[pre+"/addresses/address[ip=192.0.2.10]/state/prefix-length"] != uint64(24) {
		t.Error(got)
	}
	if got[pre+"/neighbors/neighbor[ip=192.0.2.1]/state/link-layer-address"] != "00:00:5E:00:53:A1" ||
		got[pre+"/neighbors/neighbor[ip=192.0.2.1]/state/origin"] != "DYNAMIC" {
		t.Error(got)
	}
	if _, ok := got[pre+"/neighbors/neighbor[ip=192.0.2.77]/state/link-layer-address"]; ok {
		t.Error("an incomplete ARP entry has no MAC to report")
	}
	if got[pre+"/neighbors/neighbor[ip=192.0.2.77]/state/ip"] != "192.0.2.77" {
		t.Error("the incomplete entry itself should still be listed")
	}
	v6 := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface[name=bridge1]/subinterfaces/subinterface[index=0]/ipv6/addresses")
	if v6["/interfaces/interface[name=bridge1]/subinterfaces/subinterface[index=0]/ipv6/addresses/address[ip=2001:db8::1]/state/prefix-length"] != uint64(64) {
		t.Error(v6)
	}
	other := get(t, fixture(), pb.GetRequest_ALL, "/interfaces/interface[name=ether1]/subinterfaces/subinterface/ipv4/addresses/address/state/ip")
	if len(other) != 1 {
		t.Errorf("the address on another interface must not leak in: %v", other)
	}
}

func TestSystem(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/system")
	checks := map[string]any{
		"/system/state/hostname":                                             "sw1",
		"/system/state/software-version":                                     "7.25.1",
		"/system/state/current-datetime":                                     "2026-11-26T13:14:37+00:00",
		"/system/memory/state/physical":                                      uint64(536870912),
		"/system/cpus/cpu[index=ALL]/state/total/instant":                    uint64(12),
		"/system/clock/state/timezone-name":                                  "Europe/London",
		"/system/ntp/state/enabled":                                          true,
		"/system/ntp/servers/server[address=ntp1.example.com]/state/address": "ntp1.example.com",
		"/system/ntp/servers/server[address=192.0.2.123]/state/address":      "192.0.2.123",
		"/system/dns/servers/server[address=192.0.2.54]/state/address":       "192.0.2.54",
		"/system/dns/servers/server[address=192.0.2.53]/state/port":          uint64(53),
		"/system/aaa/authentication/users/user[username=reader]/state/role":  "read",
	}
	for k, v := range checks {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	// 2026-11-26T13:14:37Z minus 1w3d15h12m29s
	boot := time.Date(2026, 11, 26, 13, 14, 37, 0, time.UTC).Add(-(7*24+3*24+15)*time.Hour - 12*time.Minute - 29*time.Second)
	if got["/system/state/boot-time"] != uint64(boot.UnixNano()) {
		t.Errorf("boot-time = %v, want %d", got["/system/state/boot-time"], boot.UnixNano())
	}
}

func TestComponent(t *testing.T) {
	got := get(t, fixture(), pb.GetRequest_ALL, "/components/component[name=chassis]/state")
	p := "/components/component[name=chassis]/state/"
	if got[p+"part-no"] != "TESTMODEL" || got[p+"serial-no"] != "SN0001" || got[p+"mfg-name"] != "MikroTik" || got[p+"description"] != "hAP ax S" {
		t.Fatal(got)
	}
}

func TestRootAndModulePrefixAndFetchOnce(t *testing.T) {
	dev := fixture()
	all := get(t, dev, pb.GetRequest_ALL)
	if len(all) < 60 {
		t.Errorf("root returned only %d leaves", len(all))
	}
	for res, n := range dev.fetches {
		if n != 1 {
			t.Errorf("%s fetched %d times for one Get", res, n)
		}
	}
	p := path("/interfaces/interface[name=vlan10]/subinterfaces/subinterface/openconfig-if-ip:ipv4/addresses")
	if _, err := New().Get(context.Background(), fixture(), []*pb.Path{p}, pb.GetRequest_ALL); err != nil {
		t.Errorf("a module-qualified element should match: %v", err)
	}
}

func TestGetErrors(t *testing.T) {
	m := New()
	_, err := m.Get(context.Background(), fixture(), []*pb.Path{path("/nope")}, pb.GetRequest_ALL)
	if code(err) != codes.NotFound {
		t.Errorf("unknown path: %v", err)
	}
	_, err = m.Get(context.Background(), fixture(), []*pb.Path{path("/interfaces/interface[name=ghost]/state")}, pb.GetRequest_ALL)
	if code(err) != codes.NotFound {
		t.Errorf("unknown entry: %v", err)
	}
	_, err = m.Get(context.Background(), fixture(), []*pb.Path{path("/interfaces/interface[bogus=x]/state")}, pb.GetRequest_ALL)
	if code(err) != codes.NotFound {
		t.Errorf("wrong key name: %v", err)
	}
	_, err = m.Get(context.Background(), &fakeDevice{data: map[string][]Row{}, fail: map[string]error{"system/identity": status.Error(codes.Unavailable, "down")}}, []*pb.Path{path("/system/state/hostname")}, pb.GetRequest_ALL)
	if code(err) != codes.Unavailable {
		t.Errorf("a device error should pass through: %v", err)
	}
}

func sval(s string) *pb.TypedValue {
	return &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: s}}
}
func bval(b bool) *pb.TypedValue { return &pb.TypedValue{Value: &pb.TypedValue_BoolVal{BoolVal: b}} }
func uval(n uint64) *pb.TypedValue {
	return &pb.TypedValue{Value: &pb.TypedValue_UintVal{UintVal: n}}
}

func TestSetCombinesWritesToOneRecord(t *testing.T) {
	dev := fixture()
	err := New().Set(context.Background(), dev, nil, []SetOp{
		{path("/interfaces/interface[name=ether1]/config/description"), sval("uplink")},
		{path("/interfaces/interface[name=ether1]/config/enabled"), bval(false)},
		{path("/interfaces/interface[name=ether1]/config/mtu"), uval(9000)},
		{path("/interfaces/interface[name=bridge1]/config/enabled"), bval(true)},
		{path("/system/config/hostname"), sval("sw2")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.patches) != 2 || len(dev.sets) != 1 {
		t.Fatalf("patches=%v sets=%v", dev.patches, dev.sets)
	}
	p := dev.patches[0]
	if p.resource != "interface" || p.id != "*1" || p.fields["comment"] != "uplink" || p.fields["disabled"] != "yes" || p.fields["mtu"] != "9000" {
		t.Errorf("patch %v", p)
	}
	if dev.patches[1].id != "*3" || dev.patches[1].fields["disabled"] != "no" {
		t.Errorf("patch %v", dev.patches[1])
	}
	if dev.sets[0].resource != "system/identity" || dev.sets[0].fields["name"] != "sw2" {
		t.Errorf("set %v", dev.sets[0])
	}
}

func TestSetChangesNothingWhenAnyOperationIsInvalid(t *testing.T) {
	good := SetOp{path("/interfaces/interface[name=ether1]/config/description"), sval("x")}
	cases := map[string]struct {
		op   SetOp
		want codes.Code
	}{
		"read-only leaf":    {SetOp{path("/interfaces/interface[name=ether1]/state/mtu"), uval(1500)}, codes.InvalidArgument},
		"unknown path":      {SetOp{path("/nope/config/x"), sval("x")}, codes.NotFound},
		"missing key":       {SetOp{path("/interfaces/interface/config/description"), sval("x")}, codes.InvalidArgument},
		"wildcard key":      {SetOp{path("/interfaces/interface[name=*]/config/description"), sval("x")}, codes.InvalidArgument},
		"unknown entry":     {SetOp{path("/interfaces/interface[name=ghost]/config/description"), sval("x")}, codes.NotFound},
		"wrong value type":  {SetOp{path("/interfaces/interface[name=ether1]/config/enabled"), sval("maybe")}, codes.InvalidArgument},
		"mtu out of range":  {SetOp{path("/interfaces/interface[name=ether1]/config/mtu"), uval(10)}, codes.InvalidArgument},
		"empty hostname":    {SetOp{path("/system/config/hostname"), sval("")}, codes.InvalidArgument},
		"container as leaf": {SetOp{path("/interfaces/interface[name=ether1]/config"), sval("x")}, codes.NotFound},
	}
	for name, c := range cases {
		dev := fixture()
		err := New().Set(context.Background(), dev, nil, []SetOp{good, c.op})
		if code(err) != c.want {
			t.Errorf("%s: code %v (%v), want %v", name, code(err), err, c.want)
		}
		if dev.writes() != 0 {
			t.Errorf("%s: changed the device even though the Set was refused", name)
		}
	}
}

func TestDecodeAcceptsJSONAndStrings(t *testing.T) {
	for _, tv := range []*pb.TypedValue{
		{Value: &pb.TypedValue_JsonVal{JsonVal: []byte("true")}},
		{Value: &pb.TypedValue_JsonIetfVal{JsonIetfVal: []byte("true")}},
		sval("true"), bval(true),
	} {
		if v, err := decode(Bool, tv); err != nil || v != true {
			t.Errorf("%v: %v %v", tv, v, err)
		}
	}
	for _, tv := range []*pb.TypedValue{
		{Value: &pb.TypedValue_JsonVal{JsonVal: []byte("1500")}},
		{Value: &pb.TypedValue_JsonIetfVal{JsonIetfVal: []byte(`"1500"`)}},
		{Value: &pb.TypedValue_IntVal{IntVal: 1500}}, uval(1500), sval("1500"),
	} {
		if v, err := decode(Uint32, tv); err != nil || v != uint64(1500) {
			t.Errorf("%v: %v %v", tv, v, err)
		}
	}
	if _, err := decode(Uint32, uval(1<<40)); err == nil {
		t.Error("a 32-bit leaf accepted a 40-bit value")
	}
	if _, err := decode(Uint32, &pb.TypedValue{Value: &pb.TypedValue_IntVal{IntVal: -1}}); err == nil {
		t.Error("a negative number was accepted")
	}
}

func TestTypedValueEncodings(t *testing.T) {
	big := Update{Val: uint64(6031920555), Kind: Uint64}
	if tv, _ := big.TypedValue(pb.Encoding_JSON_IETF); string(tv.GetJsonIetfVal()) != `"6031920555"` {
		t.Errorf("RFC 7951 wants a 64-bit integer as a string, got %s", tv.GetJsonIetfVal())
	}
	if tv, _ := big.TypedValue(pb.Encoding_JSON); string(tv.GetJsonVal()) != `6031920555` {
		t.Errorf("plain JSON number: %s", tv.GetJsonVal())
	}
	if tv, _ := big.TypedValue(pb.Encoding_PROTO); tv.GetUintVal() != 6031920555 {
		t.Error("PROTO uint")
	}
	small := Update{Val: uint64(1500), Kind: Uint32}
	if tv, _ := small.TypedValue(pb.Encoding_JSON_IETF); string(tv.GetJsonIetfVal()) != `1500` {
		t.Errorf("a 32-bit integer stays a number: %s", tv.GetJsonIetfVal())
	}
	id := Update{Val: "ethernetCsmacd", Kind: String, Identity: "iana-if-type"}
	if tv, _ := id.TypedValue(pb.Encoding_JSON_IETF); string(tv.GetJsonIetfVal()) != `"iana-if-type:ethernetCsmacd"` {
		t.Errorf("identityref: %s", tv.GetJsonIetfVal())
	}
	if tv, _ := id.TypedValue(pb.Encoding_PROTO); tv.GetStringVal() != "ethernetCsmacd" {
		t.Error("PROTO identityref is the bare name")
	}
}

func TestParseUptime(t *testing.T) {
	d, err := parseUptime("1w3d15h12m29s")
	if err != nil || d != (7*24+3*24+15)*time.Hour+12*time.Minute+29*time.Second {
		t.Fatal(d, err)
	}
	if d, _ := parseUptime("45s"); d != 45*time.Second {
		t.Fatal(d)
	}
	if _, err := parseUptime("soon"); err == nil {
		t.Fatal("expected an error")
	}
}

// splitPath splits on "/" outside brackets, so keys may hold prefixes.
func splitPath(s string) []string {
	var out []string
	depth, start := 0, 0
	s = strings.Trim(s, "/")
	for i, c := range s {
		switch c {
		case '[':
			depth++
		case ']':
			depth--
		case '/':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}
