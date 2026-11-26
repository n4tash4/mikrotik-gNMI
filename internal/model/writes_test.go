package model

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
)

// Tests for the write paths of FEAT-004: server lists, addresses, VLAN
// interfaces and static routes. Documentation addresses only.

func op(p string, v any) SetOp {
	switch x := v.(type) {
	case string:
		return SetOp{path(p), sval(x)}
	case uint64:
		return SetOp{path(p), uval(x)}
	case bool:
		return SetOp{path(p), bval(x)}
	}
	panic("bad value")
}

func setOps(dev *fakeDevice, ops ...SetOp) error {
	return New().Set(context.Background(), dev, nil, ops)
}

func delPaths(dev *fakeDevice, paths ...string) error {
	var ps = make([]*pbPath, 0, len(paths))
	for _, p := range paths {
		ps = append(ps, path(p))
	}
	return New().Set(context.Background(), dev, ps, nil)
}

func mustAddr(s string) []netip.Addr { return []netip.Addr{netip.MustParseAddr(s)} }

// refused checks that a Set was refused with want and wrote nothing.
func refused(t *testing.T, name string, dev *fakeDevice, err error, want codes.Code) {
	t.Helper()
	if code(err) != want {
		t.Errorf("%s: code %v (%v), want %v", name, code(err), err, want)
	}
	if dev.writes() != 0 {
		t.Errorf("%s: changed the device even though the Set was refused: %+v %+v %+v %+v", name, dev.patches, dev.sets, dev.creates, dev.removes)
	}
}

func TestBuilderCommitsOnceAndNeedsEveryField(t *testing.T) {
	const a = "/interfaces/interface[name=ether1]/subinterfaces/subinterface[index=0]/ipv4/addresses/address[ip=192.0.2.99]/config/"
	dev := fullFixture()
	if err := setOps(dev, op(a+"ip", "192.0.2.99"), op(a+"prefix-length", uint64(24))); err != nil {
		t.Fatal(err)
	}
	if len(dev.creates) != 1 || dev.creates[0].resource != "ip/address" ||
		dev.creates[0].fields["address"] != "192.0.2.99/24" || dev.creates[0].fields["interface"] != "ether1" {
		t.Errorf("creates %+v", dev.creates)
	}
	dev = fullFixture()
	refused(t, "only ip", dev, setOps(dev, op(a+"ip", "192.0.2.99")), codes.InvalidArgument)
}

func TestAddressWrites(t *testing.T) {
	const v4 = "/interfaces/interface[name=%s]/subinterfaces/subinterface[index=%s]/ipv4/addresses/address[ip=%s]"
	const v6 = "/interfaces/interface[name=%s]/subinterfaces/subinterface[index=%s]/ipv6/addresses/address[ip=%s]"
	at := func(f, ifc, idx, ip string) string { return sprintf(f, ifc, idx, ip) }
	t.Run("create v6", func(t *testing.T) {
		dev := fullFixture()
		p := at(v6, "ether1", "0", "2001:db8:1::5")
		if err := setOps(dev, op(p+"/config/ip", "2001:db8:1::5"), op(p+"/config/prefix-length", uint64(64))); err != nil {
			t.Fatal(err)
		}
		if len(dev.creates) != 1 || dev.creates[0].resource != "ipv6/address" || dev.creates[0].fields["address"] != "2001:db8:1::5/64" {
			t.Errorf("%+v", dev.creates)
		}
	})
	t.Run("same address and length is a no-op", func(t *testing.T) {
		dev := fullFixture()
		p := at(v4, "vlan10", "0", "192.0.2.10")
		if err := setOps(dev, op(p+"/config/ip", "192.0.2.10"), op(p+"/config/prefix-length", uint64(24))); err != nil || dev.writes() != 0 {
			t.Errorf("%v, %d writes", err, dev.writes())
		}
	})
	t.Run("change the length", func(t *testing.T) {
		dev := fullFixture()
		p := at(v4, "vlan10", "0", "192.0.2.10")
		if err := setOps(dev, op(p+"/config/prefix-length", uint64(25))); err != nil {
			t.Fatal(err)
		}
		if len(dev.patches) != 1 || dev.patches[0].id != "*1" || dev.patches[0].fields["address"] != "192.0.2.10/25" || dev.writes() != 1 {
			t.Errorf("%+v", dev.patches)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		for name, c := range map[string]struct {
			ops   func(string) []SetOp
			ifc   string
			ip    string
			idx   string
			addrs []netip.Addr
			err   error
		}{
			"missing length":    {func(p string) []SetOp { return []SetOp{op(p+"/config/ip", "192.0.2.50")} }, "ether1", "192.0.2.50", "0", nil, nil},
			"unknown interface": {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ghost", "192.0.2.50", "0", nil, nil},
			"subinterface 1":    {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ether1", "192.0.2.50", "1", nil, nil},
			"dynamic address":   {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ether1", "198.51.100.1", "0", nil, nil},
			"length 0":          {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(0))} }, "ether1", "192.0.2.50", "0", nil, nil},
			"length 33":         {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(33))} }, "ether1", "192.0.2.50", "0", nil, nil},
			"ip differs":        {func(p string) []SetOp { return []SetOp{op(p+"/config/ip", "192.0.2.51")} }, "ether1", "192.0.2.50", "0", nil, nil},
			"v6 in v4 list":     {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ether1", "2001:db8::9", "0", nil, nil},
			"target address":    {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ether1", "192.0.2.50", "0", mustAddr("192.0.2.50"), nil},
			"source address": {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ether1", "192.0.2.50", "0",
				[]netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.50")}, nil},
			// The agent at 192.0.2.200 reaches the device through the connected
			// subnet of 192.0.2.10/24 on vlan10, though the target name resolves
			// to an address elsewhere.
			"new address in the agent's subnet": {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ether1", "192.0.2.50", "0",
				[]netip.Addr{netip.MustParseAddr("203.0.113.5"), netip.MustParseAddr("192.0.2.200")}, nil},
			"widen to cover the agent": {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(16))} }, "vlan10", "192.0.2.10", "0", mustAddr("192.0.3.1"), nil},
			"change target length":     {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(25))} }, "vlan10", "192.0.2.10", "0", mustAddr("192.0.2.10"), nil},
			"lookup fails":             {func(p string) []SetOp { return []SetOp{op(p+"/config/prefix-length", uint64(24))} }, "ether1", "192.0.2.50", "0", nil, errors.New("no dns")},
		} {
			dev := fullFixture()
			dev.addrs, dev.addrsErr = c.addrs, c.err
			p := at(v4, c.ifc, c.idx, c.ip)
			ops := c.ops(p + "")
			err := setOps(dev, append([]SetOp{op("/system/config/hostname", "ok")}, ops...)...)
			refused(t, name, dev, err, codes.InvalidArgument)
		}
	})
	t.Run("lookup failure only blocks guarded changes", func(t *testing.T) {
		dev := fullFixture()
		dev.addrsErr = errors.New("no dns")
		if err := setOps(dev, op("/system/config/hostname", "sw9")); err != nil {
			t.Errorf("an unguarded Set must not need the lookup: %v", err)
		}
	})
	t.Run("delete", func(t *testing.T) {
		dev := fullFixture()
		if err := delPaths(dev, at(v4, "vlan10", "0", "192.0.2.10"), at(v4, "vlan10", "0", "192.0.2.77"), at(v6, "bridge1", "0", "2001:db8::1")); err != nil {
			t.Fatal(err)
		}
		if len(dev.removes) != 2 || dev.removes[0].resource != "ip/address" || dev.removes[1].resource != "ipv6/address" {
			t.Errorf("%+v", dev.removes)
		}
		dev = fullFixture()
		refused(t, "dynamic", dev, delPaths(dev, at(v4, "ether1", "0", "198.51.100.1")), codes.InvalidArgument)
		dev = fullFixture()
		dev.addrs = mustAddr("192.0.2.10")
		refused(t, "target", dev, delPaths(dev, at(v4, "vlan10", "0", "192.0.2.10")), codes.InvalidArgument)
		dev = fullFixture()
		dev.addrs = []netip.Addr{netip.MustParseAddr("203.0.113.5"), netip.MustParseAddr("192.0.2.200")}
		refused(t, "subnet holds the agent", dev, delPaths(dev, at(v4, "vlan10", "0", "192.0.2.10")), codes.InvalidArgument)
		dev = fullFixture()
		dev.addrs = []netip.Addr{netip.MustParseAddr("203.0.113.5"), netip.MustParseAddr("2001:db8::99")}
		refused(t, "v6 subnet holds the agent", dev, delPaths(dev, at(v6, "bridge1", "0", "2001:db8::1")), codes.InvalidArgument)
		dev = fullFixture()
		dev.addrs = mustAddr("203.0.113.5")
		if err := delPaths(dev, at(v4, "vlan10", "0", "192.0.2.10")); err != nil || len(dev.removes) != 1 {
			t.Errorf("an address away from the agent's path can go: %v", err)
		}
	})
	t.Run("delete then create the same address", func(t *testing.T) {
		dev := fullFixture()
		p := at(v4, "vlan10", "0", "192.0.2.10")
		err := New().Set(context.Background(), dev, []*pbPath{path(p)}, []SetOp{op(p+"/config/ip", "192.0.2.10"), op(p+"/config/prefix-length", uint64(28))})
		if err != nil || len(dev.removes) != 1 || len(dev.creates) != 1 || dev.creates[0].fields["address"] != "192.0.2.10/28" {
			t.Errorf("%v %+v %+v", err, dev.removes, dev.creates)
		}
	})
}

const ifBase = "/interfaces/interface[name=%s]"

func vlanOps(name, typ string, id uint64, parent string) []SetOp {
	b := sprintf(ifBase, name)
	var ops []SetOp
	if name != "" {
		ops = append(ops, op(b+"/config/name", name))
	}
	if typ != "" {
		ops = append(ops, op(b+"/config/type", typ))
	}
	if id != 0 {
		ops = append(ops, op(b+"/routed-vlan/config/vlan", id))
	}
	if parent != "" {
		ops = append(ops, op(b+"/routed-vlan/config/parent-interface", parent))
	}
	return ops
}

func TestVLANInterfaceWrites(t *testing.T) {
	dev := fullFixture()
	if err := setOps(dev, vlanOps("vlan20", "iana-if-type:l2vlan", 20, "bridge1")...); err != nil {
		t.Fatal(err)
	}
	if len(dev.creates) != 1 || dev.creates[0].resource != "interface/vlan" ||
		dev.creates[0].fields["name"] != "vlan20" || dev.creates[0].fields["vlan-id"] != "20" || dev.creates[0].fields["interface"] != "bridge1" {
		t.Errorf("%+v", dev.creates)
	}
	// An address on the new VLAN, listed before the VLAN in the same Set.
	dev = fullFixture()
	a := sprintf(ifBase, "vlan20") + "/subinterfaces/subinterface[index=0]/ipv4/addresses/address[ip=192.0.2.90]/config/prefix-length"
	ops := append([]SetOp{op(a, uint64(24))}, vlanOps("vlan20", "l2vlan", 20, "bridge1")...)
	if err := setOps(dev, ops...); err != nil || len(dev.creates) != 2 || dev.creates[0].resource != "interface/vlan" {
		t.Errorf("%v %+v", err, dev.creates)
	}
	// Repeating an existing VLAN interface is a no-op.
	dev = fullFixture()
	if err := setOps(dev, vlanOps("vlan10", "l2vlan", 10, "bridge1")...); err != nil || dev.writes() != 0 {
		t.Errorf("%v %d", err, dev.writes())
	}
	for name, c := range map[string][]SetOp{
		"missing parent":    vlanOps("vlan20", "l2vlan", 20, ""),
		"missing type":      vlanOps("vlan20", "", 20, "bridge1"),
		"missing id":        vlanOps("vlan20", "l2vlan", 0, "bridge1"),
		"wrong type":        vlanOps("vlan20", "ethernetCsmacd", 20, "bridge1"),
		"unknown parent":    vlanOps("vlan20", "l2vlan", 20, "ghost"),
		"id 4095":           vlanOps("vlan20", "l2vlan", 4095, "bridge1"),
		"id 0 is missing":   vlanOps("vlan20", "l2vlan", 0, "bridge1"),
		"own parent":        vlanOps("vlan20", "l2vlan", 20, "vlan20"),
		"other id":          vlanOps("vlan10", "l2vlan", 11, "bridge1"),
		"other parent":      vlanOps("vlan10", "l2vlan", 10, "ether1"),
		"existing non-VLAN": vlanOps("ether1", "l2vlan", 10, "bridge1"),
		"ether1 as l2vlan":  vlanOps("ether1", "l2vlan", 0, ""),
		"name differs":      {op(sprintf(ifBase, "vlan20")+"/config/name", "other")},
	} {
		dev := fullFixture()
		refused(t, name, dev, setOps(dev, c...), codes.InvalidArgument)
	}
}

func TestVLANInterfaceDelete(t *testing.T) {
	dev := fullFixture()
	if err := delPaths(dev, sprintf(ifBase, "vlan10"), sprintf(ifBase, "ghost")); err != nil {
		t.Fatal(err)
	}
	if len(dev.removes) != 1 || dev.removes[0].resource != "interface/vlan" || dev.removes[0].id != "*C" {
		t.Errorf("%+v", dev.removes)
	}
	dev = fullFixture()
	refused(t, "not a VLAN", dev, delPaths(dev, sprintf(ifBase, "ether1")), codes.InvalidArgument)
	dev = fullFixture()
	dev.addrs = mustAddr("192.0.2.10") // vlan10 holds 192.0.2.10
	refused(t, "holds the target", dev, delPaths(dev, sprintf(ifBase, "vlan10")), codes.InvalidArgument)
	dev = fullFixture()
	dev.addrs = []netip.Addr{netip.MustParseAddr("203.0.113.5"), netip.MustParseAddr("192.0.2.200")}
	refused(t, "subnet holds the agent", dev, delPaths(dev, sprintf(ifBase, "vlan10")), codes.InvalidArgument)
	dev = fullFixture()
	dev.addrs = mustAddr("198.51.100.200")
	if err := delPaths(dev, sprintf(ifBase, "vlan10")); err != nil || len(dev.removes) != 1 {
		t.Errorf("an unrelated VLAN can go: %v", err)
	}
}

func TestServerLists(t *testing.T) {
	const ntp = "/system/ntp/servers/server[address=%s]"
	const dns = "/system/dns/servers/server[address=%s]"
	dev := fullFixture()
	err := setOps(dev,
		op(sprintf(ntp, "pool.invalid")+"/config/address", "pool.invalid"),
		op(sprintf(ntp, "192.0.2.123")+"/config/address", "192.0.2.123"), // already there
		op(sprintf(ntp, "192.0.2.124")+"/config/address", "192.0.2.124"),
		op(sprintf(dns, "192.0.2.56")+"/config/address", "192.0.2.56"),
		op(sprintf(dns, "2001:db8::53")+"/config/address", "2001:db8::53"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.sets) != 2 {
		t.Fatalf("two edits of one list must make one POST: %+v", dev.sets)
	}
	if dev.sets[0].resource != "system/ntp/client" || dev.sets[0].fields["servers"] != "ntp1.example.com,192.0.2.123,pool.invalid,192.0.2.124" {
		t.Errorf("ntp %+v", dev.sets[0])
	}
	if dev.sets[1].resource != "ip/dns" || dev.sets[1].fields["servers"] != "192.0.2.53,192.0.2.56,2001:db8::53" {
		t.Errorf("dns %+v", dev.sets[1])
	}
	if _, ok := dev.sets[1].fields["dynamic-servers"]; ok {
		t.Error("dynamic-servers must be left alone")
	}

	dev = fullFixture()
	if err := setOps(dev, op(sprintf(ntp, "192.0.2.123")+"/config/address", "192.0.2.123")); err != nil || dev.writes() != 0 {
		t.Errorf("duplicate: %v %d", err, dev.writes())
	}

	dev = fullFixture()
	err = delPaths(dev, sprintf(ntp, "192.0.2.123"), sprintf(ntp, "198.51.100.77"), sprintf(dns, "192.0.2.53"))
	if err != nil || len(dev.sets) != 2 || dev.sets[0].fields["servers"] != "ntp1.example.com" || dev.sets[1].fields["servers"] != "" {
		t.Errorf("%v %+v", err, dev.sets)
	}

	dev = fullFixture()
	refused(t, "dynamic dns", dev, delPaths(dev, sprintf(dns, "192.0.2.54")), codes.InvalidArgument)
	dev = fullFixture()
	if err := delPaths(dev, sprintf(dns, "192.0.2.99")); err != nil || dev.writes() != 0 {
		t.Errorf("delete of a missing server: %v %d", err, dev.writes())
	}
	dev = fullFixture()
	refused(t, "dns host name", dev, setOps(dev, op(sprintf(dns, "dns.example.com")+"/config/address", "dns.example.com")), codes.InvalidArgument)
	dev = fullFixture()
	refused(t, "key differs", dev, setOps(dev, op(sprintf(dns, "192.0.2.57")+"/config/address", "192.0.2.58")), codes.InvalidArgument)
	dev = fullFixture()
	refused(t, "ntp with a space", dev, setOps(dev, op(sprintf(ntp, "a b")+"/config/address", "a b")), codes.InvalidArgument)
}

const staticBase = "/network-instances/network-instance[name=%s]/protocols/protocol[identifier=STATIC][name=STATIC]/static-routes/static[prefix=%s]"

func nhPath(ni, prefix, idx string) string {
	return sprintf(staticBase, ni, prefix) + "/next-hops/next-hop[index=" + idx + "]"
}

func TestStaticRouteCreate(t *testing.T) {
	p := nhPath("default", "192.0.2.64/32", "a")
	dev := fullFixture()
	err := setOps(dev,
		op(p+"/config/index", "a"), op(p+"/config/next-hop", "192.0.2.1"), op(p+"/config/preference", uint64(50)),
		op(p+"/interface-ref/config/interface", "vlan10"),
		op(sprintf(staticBase, "default", "192.0.2.64/32")+"/config/description", "test route"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.creates) != 1 || dev.creates[0].resource != "ip/route" {
		t.Fatalf("%+v", dev.creates)
	}
	f := dev.creates[0].fields
	if f["dst-address"] != "192.0.2.64/32" || f["gateway"] != "192.0.2.1%vlan10" || f["distance"] != "50" || f["comment"] != "[nh=a] test route" {
		t.Errorf("%+v", f)
	}
	if _, ok := f["routing-table"]; ok {
		t.Error("main table is the default and is not sent")
	}

	// IPv6 and DROP, in a VRF.
	dev = fullFixture()
	p6 := nhPath("mgmt", "2001:db8:5::/48", "drop-1")
	if err := setOps(dev, op(p6+"/config/next-hop", "openconfig-local-routing:DROP")); err != nil {
		t.Fatal(err)
	}
	f = dev.creates[0].fields
	if dev.creates[0].resource != "ipv6/route" || f["blackhole"] != "yes" || f["routing-table"] != "mgmt" || f["comment"] != "[nh=drop-1]" {
		t.Errorf("%+v", dev.creates[0])
	}
	if _, ok := f["gateway"]; ok {
		t.Error("a blackhole has no gateway")
	}

	// IPv6 next hop: the colons are not a module prefix.
	dev = fullFixture()
	if err := setOps(dev, op(nhPath("default", "2001:db8:64::/128", "v6")+"/config/next-hop", "2001:db8::1")); err != nil || dev.creates[0].fields["gateway"] != "2001:db8::1" {
		t.Errorf("%v %+v", err, dev.creates)
	}

	// Interface only.
	dev = fullFixture()
	if err := setOps(dev, op(nhPath("default", "192.0.2.65/32", "x")+"/interface-ref/config/interface", "ether1")); err != nil || dev.creates[0].fields["gateway"] != "ether1" {
		t.Errorf("%v %+v", err, dev.creates)
	}
}

func TestStaticRouteExistingAndRefusals(t *testing.T) {
	// The fixture has an unmarked blackhole route with id *80000002 on 100.64.0.0/10.
	same := nhPath("default", "100.64.0.0/10", "80000002")
	dev := fullFixture()
	if err := setOps(dev, op(same+"/config/next-hop", "DROP"), op(same+"/config/preference", uint64(250))); err != nil || dev.writes() != 0 {
		t.Errorf("same values: %v %d", err, dev.writes())
	}
	dev = fullFixture()
	refused(t, "collides with an unmarked id", dev, setOps(dev, op(same+"/config/next-hop", "192.0.2.1")), codes.InvalidArgument)

	for name, ops := range map[string][]SetOp{
		"bad index":        {op(nhPath("default", "192.0.2.64/32", "a b")+"/config/next-hop", "192.0.2.1")},
		"index too long":   {op(nhPath("default", "192.0.2.64/32", strings.Repeat("x", 33))+"/config/next-hop", "192.0.2.1")},
		"unknown VRF":      {op(nhPath("ghost", "192.0.2.64/32", "a")+"/config/next-hop", "192.0.2.1")},
		"bridge instance":  {op(nhPath("bridge1", "192.0.2.64/32", "a")+"/config/next-hop", "192.0.2.1")},
		"v6 hop for v4":    {op(nhPath("default", "192.0.2.64/32", "a")+"/config/next-hop", "2001:db8::1")},
		"host bits":        {op(nhPath("default", "192.0.2.64/24", "a")+"/config/next-hop", "192.0.2.1")},
		"no next hop":      {op(nhPath("default", "192.0.2.64/32", "a")+"/config/preference", uint64(5))},
		"unknown iface":    {op(nhPath("default", "192.0.2.64/32", "a")+"/interface-ref/config/interface", "ghost")},
		"drop with iface":  {op(nhPath("default", "192.0.2.64/32", "a")+"/config/next-hop", "DROP"), op(nhPath("default", "192.0.2.64/32", "a")+"/interface-ref/config/interface", "ether1")},
		"preference 0":     {op(nhPath("default", "192.0.2.64/32", "a")+"/config/preference", uint64(0))},
		"index differs":    {op(nhPath("default", "192.0.2.64/32", "a")+"/config/index", "b")},
		"description only": {op(sprintf(staticBase, "default", "192.0.2.66/32")+"/config/description", "x")},
		"wrong protocol":   {op("/network-instances/network-instance[name=default]/protocols/protocol[identifier=STATIC][name=other]/static-routes/static[prefix=192.0.2.64/32]/next-hops/next-hop[index=a]/config/next-hop", "192.0.2.1")},
	} {
		dev := fullFixture()
		refused(t, name, dev, setOps(dev, ops...), codes.InvalidArgument)
	}
}

func TestStaticRouteGuard(t *testing.T) {
	dev := fullFixture()
	dev.addrs = mustAddr("192.0.2.10")
	for name, prefix := range map[string]string{"default route": "0.0.0.0/0", "covering": "192.0.2.0/24", "host": "192.0.2.10/32"} {
		dev := fullFixture()
		dev.addrs = mustAddr("192.0.2.10")
		p := nhPath("default", prefix, "a")
		refused(t, name, dev, setOps(dev, op(p+"/config/next-hop", "192.0.2.1")), codes.InvalidArgument)
	}
	// A route elsewhere is fine, and a VRF table is not guarded.
	if err := setOps(dev, op(nhPath("default", "192.0.2.64/32", "a")+"/config/next-hop", "192.0.2.1")); err != nil {
		t.Errorf("a route to a test range must be allowed: %v", err)
	}
	dev = fullFixture()
	dev.addrs = mustAddr("192.0.2.10")
	if err := setOps(dev, op(nhPath("mgmt", "0.0.0.0/0", "a")+"/config/next-hop", "192.0.2.1")); err != nil {
		t.Errorf("a VRF default route does not carry the agent's traffic: %v", err)
	}
	dev = fullFixture()
	dev.addrs = mustAddr("100.64.0.5")
	refused(t, "delete next hop", dev, delPaths(dev, nhPath("default", "100.64.0.0/10", "80000002")), codes.InvalidArgument)
	dev = fullFixture()
	dev.addrs = mustAddr("100.64.0.5")
	refused(t, "delete prefix", dev, delPaths(dev, sprintf(staticBase, "default", "100.64.0.0/10")), codes.InvalidArgument)
	dev = fullFixture()
	dev.addrsErr = errors.New("no dns")
	refused(t, "lookup fails", dev, setOps(dev, op(nhPath("default", "192.0.2.64/32", "a")+"/config/next-hop", "192.0.2.1")), codes.InvalidArgument)
}

func markedRoutes() *fakeDevice {
	return withRows(fullFixture(), "ip/route",
		Row{".id": "*A1", "dst-address": "192.0.2.64/32", "gateway": "192.0.2.1", "distance": "1", "static": "true", "dynamic": "false", "routing-table": "main", "comment": "[nh=a] uplink"},
		Row{".id": "*A2", "dst-address": "192.0.2.64/32", "gateway": "192.0.2.2", "distance": "5", "static": "true", "dynamic": "false", "routing-table": "main", "comment": "[nh=b]"},
		Row{".id": "*A3", "dst-address": "192.0.2.64/32", "gateway": "192.0.2.3", "static": "true", "dynamic": "false", "routing-table": "main", "comment": "spare [nh=c]"},
		Row{".id": "*A4", "dst-address": "192.0.2.80/32", "gateway": "192.0.2.3", "static": "true", "dynamic": "false", "routing-table": "main"})
}

func TestStaticRouteMarkerAndDelete(t *testing.T) {
	dev := markedRoutes()
	got := get(t, dev, 0, sprintf(staticBase, "default", "192.0.2.64/32"))
	base := sprintf(staticBase, "default", "192.0.2.64/32")
	for k, want := range map[string]any{
		base + "/next-hops/next-hop[index=a]/config/next-hop":   "192.0.2.1",
		base + "/next-hops/next-hop[index=b]/config/preference": uint64(5),
		base + "/next-hops/next-hop[index=A3]/config/next-hop":  "192.0.2.3", // marker not at the start: the id is the index
	} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	if got[base+"/config/description"] == nil {
		t.Error("a description should be read")
	}
	for k := range got {
		if strings.Contains(k, "[nh=") {
			t.Errorf("the marker must not show: %s", k)
		}
	}
	for k, v := range got {
		if strings.HasSuffix(k, "/next-hop[index=a]/config/index") && v != "a" {
			t.Errorf("index %v", v)
		}
	}

	// Setting the description keeps the markers and leaves an unmarked comment's index alone.
	if err := setOps(dev, op(base+"/config/description", "new text")); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"*A1": "[nh=a] new text", "*A2": "[nh=b] new text", "*A3": "new text"}
	if len(dev.patches) != 3 {
		t.Fatalf("%+v", dev.patches)
	}
	for _, p := range dev.patches {
		if p.fields["comment"] != want[p.id] {
			t.Errorf("%s: %v", p.id, p.fields)
		}
	}

	// Delete one next hop, then a whole prefix; a missing one is fine.
	dev2 := markedRoutes()
	if err := delPaths(dev2, nhPath("default", "192.0.2.64/32", "b"), nhPath("default", "192.0.2.64/32", "zz"), nhPath("mgmt", "192.0.2.64/32", "b")); err != nil ||
		len(dev2.removes) != 1 || dev2.removes[0].id != "*A2" {
		t.Errorf("%v %+v", err, dev2.removes)
	}
	dev3 := markedRoutes()
	if err := delPaths(dev3, sprintf(staticBase, "default", "192.0.2.64/32"), sprintf(staticBase, "default", "192.0.2.99/32")); err != nil || len(dev3.removes) != 3 {
		t.Errorf("%v %+v", err, dev3.removes)
	}
}

func TestStaticRouteDescriptionCannotFakeAMarker(t *testing.T) {
	dev := fullFixture() // 100.64.0.0/10 has an unmarked route with a comment
	refused(t, "marker in description", dev,
		setOps(dev, op(sprintf(staticBase, "default", "100.64.0.0/10")+"/config/description", "[nh=x] sneaky")), codes.InvalidArgument)
}

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

type pbPath = pb.Path
