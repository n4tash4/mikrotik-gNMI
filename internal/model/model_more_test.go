package model

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
)

// fullFixture adds the resources used by the platform, ethernet, LLDP,
// network-instance, logging and DNS leaves. Field shapes are copied from
// RouterOS 7.25 REST replies; addresses and MACs are documentation values.
func fullFixture() *fakeDevice {
	d := fixture()
	add := map[string][]Row{
		"system/resource/cpu": {
			{".id": "*0", "cpu": "cpu0", "load": "9", "irq": "0", "disk": "0"},
			{".id": "*1", "cpu": "cpu1", "load": "5", "irq": "1", "disk": "0"},
		},
		"system/health": {
			{".id": "*11", "name": "cpu-temperature", "type": "C", "value": "49"},
			{".id": "*33", "name": "switch-temperature", "type": "C", "value": "57.5"},
			{".id": "*36", "name": "fan-state", "type": "", "value": "ok"},
			{".id": "*1B59", "name": "fan1-speed", "type": "RPM", "value": "2280"},
			{".id": "*10", "name": "poe-out-consumption", "type": "W", "value": "37.8"},
			{".id": "*1CE9", "name": "psu1-state", "type": "", "value": "ok"},
			{".id": "*1CEA", "name": "psu2-state", "type": "", "value": "fail"},
			{".id": "*20", "name": "voltage", "type": "V", "value": "24.1"},
		},
		"disk": {
			{".id": "*1", "slot": "usb1", "type": "device"},
			{".id": "*2", "slot": "usb1-part1", "mount-point": "storage", "mounted": "true", "mount-read-only": "false", "size": "30784093696", "free": "27516477440"},
		},
		"interface/ethernet": {
			{".id": "*1", "name": "ether1", "auto-negotiation": "true", "rx-packet": "1000", "rx-broadcast": "100", "rx-multicast": "50",
				"tx-packet": "500", "tx-broadcast": "5", "tx-multicast": "5", "rx-fcs-error": "7", "rx-fragment": "3", "rx-jabber": "0",
				"rx-too-long": "1", "rx-too-short": "2", "rx-pause": "0", "tx-pause": "0"},
			{".id": "*2", "name": "ether2", "auto-negotiation": "false", "speed": "100M-baseT-half"},
			{".id": "*5", "name": "sfp1", "auto-negotiation": "false", "speed": "2.5G-baseX", "rx-unicast": "78", "rx-broadcast": "4", "rx-multicast": "9"},
		},
		"interface/bonding": {
			{".id": "*1C", "name": "bond1", "mode": "802.3ad", "min-links": "1", "slaves": "ether1,ether2"},
			{".id": "*1D", "name": "bond2", "mode": "balance-xor", "min-links": "2", "slaves": "sfp1"},
		},
		"interface/vlan": {{".id": "*C", "name": "vlan10", "vlan-id": "10", "interface": "bridge1"}},
		"ip/neighbor": {
			{".id": "*6F", "address": "192.0.2.11", "address4": "192.0.2.11", "age": "28s", "board": "CRS310-8G+2S+", "discovered-by": "mndp",
				"identity": "sw2", "interface": "ether1,bridge1", "interface-name": "ether5", "mac-address": "00:00:5E:00:53:B1",
				"platform": "MikroTik", "version": "7.25.1"},
			{".id": "*70", "address6": "2001:db8::11", "identity": "sw3", "interface": "vlan10", "interface-name": "sfp-sfpplus1",
				"mac-address": "00:00:5E:00:53:B2", "system-description": "Linux 6.1", "age": "1m2s"},
		},
		"ip/vrf": {
			{".id": "*0", "builtin": "true", "name": "main", "interfaces": "all"},
			{".id": "*1", "name": "mgmt", "interfaces": "ether2,vlan10", "comment": "out of band"},
		},
		"ip/route": {
			{".id": "*80000003", "active": "true", "dhcp": "true", "distance": "1", "dst-address": "0.0.0.0/0", "dynamic": "true",
				"gateway": "198.51.100.1", "immediate-gw": "198.51.100.1%ether1", "routing-table": "main"},
			{".id": "*20191000", "active": "true", "bgp": "true", "distance": "200", "dst-address": "10.192.0.0/10", "dynamic": "true",
				"gateway": "192.0.2.14", "immediate-gw": "192.0.2.14%vlan10", "routing-table": "main"},
			{".id": "*201871F0", "active": "true", "connect": "true", "distance": "0", "dst-address": "192.0.2.0/24", "dynamic": "true",
				"gateway": "vlan10", "immediate-gw": "vlan10", "routing-table": "main"},
			{".id": "*20194020", "bgp": "true", "distance": "200", "dst-address": "100.64.0.0/10", "dynamic": "true", "gateway": "192.0.2.47", "routing-table": "main"},
			{".id": "*80000002", "blackhole": "", "comment": "never leak", "distance": "250", "dst-address": "100.64.0.0/10", "dynamic": "false", "static": "true", "routing-table": "main"},
			{".id": "*80000004", "active": "true", "distance": "1", "dst-address": "203.0.113.0/24", "dynamic": "false", "static": "true",
				"gateway": "192.0.2.1", "immediate-gw": "192.0.2.1%vlan10", "routing-table": "mgmt"},
		},
		"ipv6/route": {
			{".id": "*20187000", "active": "true", "connect": "true", "distance": "0", "dst-address": "2001:db8::/64", "dynamic": "true",
				"gateway": "bridge1", "immediate-gw": "bridge1", "routing-table": "main"},
		},
		"routing/bgp/connection": {
			{".id": "*2", "as": "65001", "comment": "spoke one", "name": "to-sw1", "remote.address": "192.0.2.45", "remote.as": "65001", "routing-table": "main"},
			{".id": "*3", "as": "65001", "comment": "spoke two", "name": "to-sw2", "remote.address": "192.0.2.46", "remote.as": "65002", "routing-table": "main", "inactive": "false"},
			{".id": "*4", "as": "65001", "name": "listen", "remote.address": "192.0.2.0/24", "remote.as": "65001", "routing-table": "main"},
		},
		"routing/bgp/session": {
			{".id": "*2800001", "established": "true", "local.address": "192.0.2.1", "local.as": "65001", "local.id": "192.0.2.1",
				"name": "to-sw1-1", "local.afi": "ip", "remote.afi": "ip", "prefix-count": "11", "remote.address": "192.0.2.45", "remote.as": "65001", "uptime": "6h56m27s520ms"},
		},
		"system/logging/action": {
			{".id": "*0", "name": "memory", "target": "memory"},
			{".id": "*3", "name": "remote", "target": "remote", "remote": "192.0.2.3", "remote-port": "5514", "src-address": "0.0.0.0"},
			{".id": "*4", "name": "unused", "target": "remote", "remote": "192.0.2.4", "remote-port": "514"},
		},
		"system/logging": {
			{".id": "*0", "topics": "info", "action": "memory", "disabled": "false"},
			{".id": "*1", "topics": "info", "action": "remote", "disabled": "false"},
			{".id": "*2", "topics": "debug", "action": "unused", "disabled": "true"},
		},
		"ip/dns/static": {
			{".id": "*1", "name": "nas.example.com", "type": "A", "address": "192.0.2.20"},
			{".id": "*2", "name": "nas.example.com", "type": "A", "address": "192.0.2.21"},
			{".id": "*3", "name": "nas.example.com", "type": "AAAA", "address": "2001:db8::20"},
			{".id": "*4", "name": "files.example.com", "type": "CNAME", "cname": "nas.example.com"},
			{".id": "*5", "name": "old.example.com", "type": "A", "address": "192.0.2.30", "disabled": "true"},
			{".id": "*6", "name": "example.net", "type": "FWD", "forward-to": "192.0.2.53"},
		},
	}
	for k, v := range add {
		d.data[k] = v
	}
	d.data["system/resource"][0]["total-hdd-space"] = "134217728"
	d.data["system/resource"][0]["free-hdd-space"] = "103317504"
	d.data["system/ntp/client"] = []Row{{"enabled": "true", "servers": "ntp1.example.com,192.0.2.123", "status": "synchronized",
		"synced-server": "ntp1.example.com", "synced-stratum": "2", "system-offset": "-0.156"}}
	return d
}

func expect(t *testing.T, got map[string]any, want map[string]any) {
	t.Helper()
	for k, v := range want {
		g, ok := got[k]
		if !ok {
			t.Errorf("missing %s", k)
			continue
		}
		if gl, ok := g.([]string); ok {
			if strings.Join(gl, ",") != strings.Join(v.([]string), ",") {
				t.Errorf("%s = %v, want %v", k, g, v)
			}
			continue
		}
		if g != v {
			t.Errorf("%s = %v (%T), want %v (%T)", k, g, g, v, v)
		}
	}
}

func absent(t *testing.T, got map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := got[k]; ok {
			t.Errorf("%s should be absent, got %v", k, got[k])
		}
	}
}

func TestSystemExtras(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/system")
	expect(t, got, map[string]any{
		"/system/memory/state/free":                                                      uint64(284155904),
		"/system/memory/state/used":                                                      uint64(536870912 - 284155904),
		"/system/state/up-time":                                                          uint64((7*24+3*24+15)*time.Hour + 12*time.Minute + 29*time.Second),
		"/system/cpus/cpu[index=0]/state/total/instant":                                  uint64(9),
		"/system/cpus/cpu[index=1]/state/hardware-interrupt/instant":                     uint64(1),
		"/system/cpus/cpu[index=ALL]/state/total/instant":                                uint64(12),
		"/system/mount-points/mount-point[name=flash]/state/size":                        uint64(134),
		"/system/mount-points/mount-point[name=flash]/state/utilized":                    uint64(30),
		"/system/mount-points/mount-point[name=storage]/state/available":                 uint64(27516),
		"/system/mount-points/mount-point[name=storage]/state/read-only":                 false,
		"/system/ntp/servers/server[address=ntp1.example.com]/state/stratum":             uint64(2),
		"/system/ntp/servers/server[address=ntp1.example.com]/state/offset":              int64(-156000),
		"/system/logging/remote-servers/remote-server[host=192.0.2.3]/state/remote-port": uint64(5514),
	})
	absent(t, got,
		"/system/ntp/servers/server[address=192.0.2.123]/state/stratum",
		"/system/logging/remote-servers/remote-server[host=192.0.2.4]/state/host",
		"/system/logging/remote-servers/remote-server[host=192.0.2.3]/state/source-address",
	)
}

func TestHealthComponents(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/components")
	c := "/components/component[name=%s]/"
	f := func(n, rest string) string { return strings.Replace(c, "%s", n, 1) + rest }
	expect(t, got, map[string]any{
		f("cpu-temperature", "state/temperature/instant"):    float64(49),
		f("switch-temperature", "state/temperature/instant"): 57.5,
		f("cpu-temperature", "state/type"):                   "SENSOR",
		f("fan1", "fan/state/speed"):                         uint64(2280),
		f("fan1", "state/type"):                              "FAN",
		f("psu1", "state/oper-status"):                       "ACTIVE",
		f("psu2", "state/oper-status"):                       "INACTIVE",
		f("power-input", "power-supply/state/input-voltage"): 24.1,
		f("chassis", "state/model-name"):                     "hAP ax S",
	})
	absent(t, got, f("poe-out-consumption", "state/name"), f("fan-state", "state/name"))
}

func TestEthernetCountersAndSpeed(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/interfaces/interface")
	i := func(n, rest string) string { return "/interfaces/interface[name=" + n + "]/" + rest }
	expect(t, got, map[string]any{
		i("ether1", "state/counters/in-unicast-pkts"):             uint64(850),
		i("ether1", "state/counters/out-unicast-pkts"):            uint64(490),
		i("ether1", "state/counters/in-broadcast-pkts"):           uint64(100),
		i("ether1", "state/counters/in-fcs-errors"):               uint64(7),
		i("ether1", "ethernet/state/counters/in-crc-errors"):      uint64(7),
		i("ether1", "ethernet/state/counters/in-fragment-frames"): uint64(3),
		i("ether1", "ethernet/state/counters/in-oversize-frames"): uint64(1),
		i("ether1", "ethernet/state/auto-negotiate"):              true,
		i("ether2", "ethernet/config/port-speed"):                 "SPEED_100MB",
		i("ether2", "ethernet/state/duplex-mode"):                 "HALF",
		i("sfp1", "ethernet/state/port-speed"):                    "SPEED_2500MB",
		i("sfp1", "ethernet/state/duplex-mode"):                   "FULL",
		i("sfp1", "state/counters/in-unicast-pkts"):               uint64(78),
	})
	absent(t, got,
		i("ether1", "ethernet/state/port-speed"),           // auto-negotiation on: no fixed speed
		i("sfp1", "ethernet/state/counters/in-crc-errors"), // the chip does not report it
		i("ether2", "state/counters/in-unicast-pkts"),      // not enough counters to derive it
	)
}

func TestLAGAndVLAN(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/interfaces")
	i := func(n, rest string) string { return "/interfaces/interface[name=" + n + "]/" + rest }
	expect(t, got, map[string]any{
		i("bond1", "aggregation/state/lag-type"):   "LACP",
		i("bond2", "aggregation/state/lag-type"):   "STATIC",
		i("bond2", "aggregation/state/min-links"):  uint64(2),
		i("bond1", "aggregation/state/member"):     []string{"ether1", "ether2"},
		i("ether2", "ethernet/state/aggregate-id"): "bond1",
		i("sfp1", "ethernet/config/aggregate-id"):  "bond2",
		i("vlan10", "routed-vlan/state/vlan"):      uint64(10),
	})
	err := New().Set(context.Background(), fullFixture(), nil, []SetOp{{path("/interfaces/interface[name=bond1]/aggregation/config/min-links"), uval(2)}})
	if code(err) != codes.InvalidArgument {
		t.Errorf("LAG config should be read-only: %v", err)
	}
}

func TestLLDPNeighbours(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/lldp")
	n := func(ifc, mac, rest string) string {
		return "/lldp/interfaces/interface[name=" + ifc + "]/neighbors/neighbor[id=" + mac + "]/" + rest
	}
	expect(t, got, map[string]any{
		n("ether1", "00:00:5E:00:53:B1", "state/system-name"):                                               "sw2",
		n("ether1", "00:00:5E:00:53:B1", "state/port-id"):                                                   "ether5",
		n("ether1", "00:00:5E:00:53:B1", "state/system-description"):                                        "MikroTik CRS310-8G+2S+ 7.25.1",
		n("ether1", "00:00:5E:00:53:B1", "state/age"):                                                       uint64(28),
		n("vlan10", "00:00:5E:00:53:B2", "state/system-description"):                                        "Linux 6.1",
		n("vlan10", "00:00:5E:00:53:B2", "state/age"):                                                       uint64(62),
		n("ether1", "00:00:5E:00:53:B1", "mgmt-addresses/mgmt-address[address=192.0.2.11]/state/address"):   "192.0.2.11",
		n("vlan10", "00:00:5E:00:53:B2", "mgmt-addresses/mgmt-address[address=2001:db8::11]/state/address"): "2001:db8::11",
	})
	absent(t, got, n("bridge1", "00:00:5E:00:53:B1", "state/system-name"))
}

func TestNetworkInstances(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/network-instances")
	hop := strconv.FormatUint(0x20191000<<8, 10) // route *20191000, first gateway
	ni := func(n, rest string) string { return "/network-instances/network-instance[name=" + n + "]/" + rest }
	bgp := ni("default", "protocols/protocol[identifier=BGP][name=BGP]/bgp/")
	nb := bgp + "neighbors/neighbor[neighbor-address=%s]/"
	at := func(a, rest string) string { return strings.Replace(nb, "%s", a, 1) + rest }
	st := ni("default", "protocols/protocol[identifier=STATIC][name=STATIC]/static-routes/static[prefix=100.64.0.0/10]/")
	expect(t, got, map[string]any{
		ni("default", "state/type"):                                   "DEFAULT_INSTANCE",
		ni("mgmt", "state/type"):                                      "L3VRF",
		ni("mgmt", "state/description"):                               "out of band",
		ni("mgmt", "interfaces/interface[id=vlan10]/state/interface"): "vlan10",
		bgp + "global/state/as":                                       uint64(65001),
		bgp + "global/state/router-id":                                "192.0.2.1",
		at("192.0.2.45", "state/session-state"):                       "ESTABLISHED",
		at("192.0.2.45", "state/peer-type"):                           "INTERNAL",
		at("192.0.2.45", "state/description"):                         "spoke one",
		at("192.0.2.45", "afi-safis/afi-safi[afi-safi-name=IPV4_UNICAST]/state/prefixes/received"): uint64(11),
		at("192.0.2.46", "state/session-state"):                                                    "IDLE",
		at("192.0.2.46", "state/peer-type"):                                                        "EXTERNAL",
		st + "state/prefix":                                                                        "100.64.0.0/10",
		st + "next-hops/next-hop[index=80000002]/state/next-hop":                                   Identity{localRoute, "DROP"},
		st + "next-hops/next-hop[index=80000002]/state/preference":                                 uint64(250),
		ni("mgmt", "protocols/protocol[identifier=STATIC][name=STATIC]/static-routes/static[prefix=203.0.113.0/24]/next-hops/next-hop[index=80000004]/interface-ref/state/interface"): "vlan10",
		ni("default", "afts/ipv4-unicast/ipv4-entry[prefix=10.192.0.0/10]/state/origin-protocol"):                                                                                     Identity{policyTypes, "BGP"},
		ni("default", "afts/ipv4-unicast/ipv4-entry[prefix=10.192.0.0/10]/state/next-hop-group"):                                                                                      uint64(0x20191000),
		ni("default", "afts/next-hops/next-hop[index="+hop+"]/state/ip-address"):                                                                                                      "192.0.2.14",
		ni("default", "afts/next-hops/next-hop[index="+hop+"]/interface-ref/state/interface"):                                                                                         "vlan10",
		ni("default", "afts/ipv6-unicast/ipv6-entry[prefix=2001:db8::/64]/state/origin-protocol"):                                                                                     Identity{policyTypes, "DIRECTLY_CONNECTED"},
	})
	absent(t, got,
		at("192.0.2.0/24", "state/session-state"), // a listen range is not a neighbour
		at("192.0.2.46", "afi-safis/afi-safi[afi-safi-name=IPV4_UNICAST]/state/prefixes/received"),
		ni("default", "afts/ipv4-unicast/ipv4-entry[prefix=100.64.0.0/10]/state/prefix"), // inactive routes are not forwarded
	)
}

func TestDNSHostEntriesRead(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/system/dns/host-entries")
	h := "/system/dns/host-entries/host-entry[hostname=nas.example.com]/state/"
	expect(t, got, map[string]any{
		h + "ipv4-address": []string{"192.0.2.20", "192.0.2.21"},
		h + "ipv6-address": []string{"2001:db8::20"},
		h + "alias":        []string{"files.example.com"},
	})
	absent(t, got, "/system/dns/host-entries/host-entry[hostname=old.example.com]/state/hostname",
		"/system/dns/host-entries/host-entry[hostname=example.net]/state/hostname")
}

func llval(v ...string) *pb.TypedValue {
	ll := &pb.ScalarArray{}
	for _, s := range v {
		ll.Element = append(ll.Element, sval(s))
	}
	return &pb.TypedValue{Value: &pb.TypedValue_LeaflistVal{LeaflistVal: ll}}
}

func TestDNSHostEntriesWrite(t *testing.T) {
	he := "/system/dns/host-entries/host-entry[hostname=%s]/config/"
	at := func(h, leaf string) *pb.Path { return path(strings.Replace(he, "%s", h, 1) + leaf) }

	// Replace the A records: keep .20, drop .21, add .22.
	dev := fullFixture()
	err := New().Set(context.Background(), dev, nil, []SetOp{{at("nas.example.com", "ipv4-address"), llval("192.0.2.20", "192.0.2.22")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.removes) != 1 || dev.removes[0].id != "*2" || len(dev.creates) != 1 ||
		dev.creates[0].fields["address"] != "192.0.2.22" || dev.creates[0].fields["type"] != "A" {
		t.Fatalf("removes %v creates %v", dev.removes, dev.creates)
	}

	// A new host entry is created from scratch, with a JSON array value.
	dev = fullFixture()
	err = New().Set(context.Background(), dev, nil, []SetOp{
		{at("new.example.com", "ipv6-address"), &pb.TypedValue{Value: &pb.TypedValue_JsonIetfVal{JsonIetfVal: []byte(`["2001:db8::5"]`)}}},
		{at("new.example.com", "alias"), llval("www.example.com")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.creates) != 2 || dev.creates[1].fields["cname"] != "new.example.com" || dev.creates[1].fields["name"] != "www.example.com" {
		t.Fatalf("creates %v", dev.creates)
	}

	// Deleting the entry removes its A, AAAA and alias records, and nothing else.
	dev = fullFixture()
	err = New().Set(context.Background(), dev, []*pb.Path{path("/system/dns/host-entries/host-entry[hostname=nas.example.com]")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range dev.removes {
		ids = append(ids, r.id)
	}
	if strings.Join(ids, ",") != "*1,*2,*3,*4" || len(dev.creates) != 0 {
		t.Fatalf("removed %v", ids)
	}

	// Delete then re-add in one request: the planner sees its own deletes.
	dev = fullFixture()
	err = New().Set(context.Background(), dev, []*pb.Path{path("/system/dns/host-entries/host-entry[hostname=nas.example.com]")},
		[]SetOp{{at("nas.example.com", "ipv4-address"), llval("192.0.2.20")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.removes) != 4 || len(dev.creates) != 1 {
		t.Fatalf("removes %v creates %v", dev.removes, dev.creates)
	}

	// Deleting a host that does not exist is accepted and does nothing.
	dev = fullFixture()
	if err := New().Set(context.Background(), dev, []*pb.Path{path("/system/dns/host-entries/host-entry[hostname=ghost.example.com]")}, nil); err != nil || dev.writes() != 0 {
		t.Fatalf("%v, %d writes", err, dev.writes())
	}

	// Deleting one leaf-list.
	dev = fullFixture()
	if err := New().Set(context.Background(), dev, []*pb.Path{at("nas.example.com", "alias")}, nil); err != nil || len(dev.removes) != 1 || dev.removes[0].id != "*4" {
		t.Fatalf("%v removes %v", err, dev.removes)
	}

	// Bad values change nothing.
	for name, op := range map[string]SetOp{
		"v6 in v4 list": {at("nas.example.com", "ipv4-address"), llval("2001:db8::1")},
		"not an ip":     {at("nas.example.com", "ipv4-address"), llval("nas")},
		"duplicate":     {at("nas.example.com", "ipv4-address"), llval("192.0.2.1", "192.0.2.1")},
		"bad alias":     {at("nas.example.com", "alias"), llval("has space")},
		"key mismatch":  {at("nas.example.com", "hostname"), sval("other.example.com")},
		"state leaf":    {path("/system/dns/host-entries/host-entry[hostname=nas.example.com]/state/alias"), llval("x.example.com")},
	} {
		dev = fullFixture()
		err := New().Set(context.Background(), dev, nil, []SetOp{{at("nas.example.com", "ipv4-address"), llval("192.0.2.9")}, op})
		if code(err) != codes.InvalidArgument || dev.writes() != 0 {
			t.Errorf("%s: %v, %d writes", name, err, dev.writes())
		}
	}
}

func TestDeleteRules(t *testing.T) {
	m := New()
	for name, c := range map[string]struct {
		p    string
		want codes.Code
	}{
		"read-only leaf": {"/interfaces/interface[name=ether1]/config/mtu", codes.InvalidArgument},
		"container":      {"/interfaces", codes.InvalidArgument},
		"wildcard entry": {"/system/dns/host-entries/host-entry[hostname=*]", codes.InvalidArgument},
		"missing key":    {"/system/dns/host-entries/host-entry", codes.InvalidArgument},
		"unknown path":   {"/nope", codes.NotFound},
	} {
		dev := fullFixture()
		err := m.Set(context.Background(), dev, []*pb.Path{path(c.p)}, nil)
		if code(err) != c.want || dev.writes() != 0 {
			t.Errorf("%s: %v (want %v), %d writes", name, err, c.want, dev.writes())
		}
	}
}

func TestNewEncodings(t *testing.T) {
	dec := Update{Val: 57.5, Kind: Decimal}
	if tv, _ := dec.TypedValue(pb.Encoding_JSON_IETF); string(tv.GetJsonIetfVal()) != `"57.5"` {
		t.Errorf("decimal64 is a string in RFC 7951: %s", tv.GetJsonIetfVal())
	}
	if tv, _ := dec.TypedValue(pb.Encoding_PROTO); tv.GetDoubleVal() != 57.5 {
		t.Error("PROTO decimal")
	}
	i := Update{Val: int64(-156000), Kind: Int64}
	if tv, _ := i.TypedValue(pb.Encoding_JSON_IETF); string(tv.GetJsonIetfVal()) != `"-156000"` {
		t.Errorf("int64: %s", tv.GetJsonIetfVal())
	}
	ll := Update{Val: []string{"a", "b"}, Kind: LeafList}
	if tv, _ := ll.TypedValue(pb.Encoding_JSON_IETF); string(tv.GetJsonIetfVal()) != `["a","b"]` {
		t.Errorf("leaf-list: %s", tv.GetJsonIetfVal())
	}
	if tv, _ := ll.TypedValue(pb.Encoding_PROTO); len(tv.GetLeaflistVal().GetElement()) != 2 {
		t.Error("PROTO leaf-list")
	}
	id := Update{Val: Identity{localRoute, "DROP"}, Kind: String}
	if tv, _ := id.TypedValue(pb.Encoding_JSON_IETF); string(tv.GetJsonIetfVal()) != `"openconfig-local-routing:DROP"` {
		t.Errorf("per-row identity: %s", tv.GetJsonIetfVal())
	}
	if tv, _ := id.TypedValue(pb.Encoding_PROTO); tv.GetStringVal() != "DROP" {
		t.Error("PROTO identity")
	}
}

func TestMissingResourceReadsAsEmpty(t *testing.T) {
	dev := fixture() // no health, bonding, BGP, DNS static, ...
	all := get(t, dev, pb.GetRequest_ALL)
	if len(all) < 60 {
		t.Errorf("a device without some packages should still answer a root Get, got %d leaves", len(all))
	}
	if _, err := New().Get(context.Background(), dev, []*pb.Path{path("/components/component[name=fan1]")}, pb.GetRequest_ALL); code(err) != codes.NotFound {
		t.Errorf("asking for a sensor the device lacks: %v", err)
	}
}

func TestParseDurationUnits(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"580us": 580 * time.Microsecond, "1ms230us": time.Millisecond + 230*time.Microsecond,
		"6h56m27s520ms": 6*time.Hour + 56*time.Minute + 27*time.Second + 520*time.Millisecond, "1m2s": 62 * time.Second,
	} {
		if d, err := parseDuration(in); err != nil || d != want {
			t.Errorf("%s: %v %v", in, d, err)
		}
	}
}

// withRows replaces one resource of a fixture device.
func withRows(d *fakeDevice, res string, rows ...Row) *fakeDevice {
	d.data[res] = rows
	return d
}

func TestLinkFlaps(t *testing.T) {
	d := fullFixture()
	withRows(d, "system/clock", Row{"date": "2026-11-26", "time": "20:00:00", "gmt-offset": "+02:00"})
	withRows(d, "interface",
		Row{".id": "*1", "name": "ether1", "type": "ether", "running": "true", "disabled": "false", "link-downs": "2",
			"last-link-up-time": "2026-11-26 18:00:00", "last-link-down-time": "2026-11-26 17:00:00"},
		Row{".id": "*2", "name": "ether2", "type": "ether", "running": "false", "disabled": "true", "link-downs": "1",
			"last-link-down-time": "2026-11-26 17:30:00"},
		Row{".id": "*3", "name": "ether3", "type": "ether", "running": "false", "disabled": "false", "link-downs": "0"},
		Row{".id": "*4", "name": "bridge1", "type": "bridge", "running": "true", "disabled": "false"},
	)
	paths := []string{"/interfaces/interface/state/last-change", "/interfaces/interface/state/counters/interface-transitions"}
	i := func(n, leaf string) string { return "/interfaces/interface[name=" + n + "]/state/" + leaf }
	utc := func(h, m int) uint64 { return uint64(time.Date(2026, 11, 26, h, m, 0, 0, time.UTC).UnixNano()) }
	got := get(t, d, pb.GetRequest_ALL, paths...)
	expect(t, got, map[string]any{
		i("ether1", "last-change"):                    utc(16, 0), // the later of up 18:00 and down 17:00, minus +02:00
		i("ether2", "last-change"):                    utc(15, 30),
		i("ether1", "counters/interface-transitions"): uint64(5), // 2 downs, the 2 ups before them, 1 up in effect
		i("ether2", "counters/interface-transitions"): uint64(2), // a down and the up before it
		i("ether3", "counters/interface-transitions"): uint64(0), // never up
	})
	absent(t, got, i("ether3", "last-change"), i("bridge1", "last-change"), i("bridge1", "counters/interface-transitions"))

	// Without a clock the local times cannot be made absolute; the counter does not need it.
	delete(d.data, "system/clock")
	got = get(t, d, pb.GetRequest_ALL, paths...)
	absent(t, got, i("ether1", "last-change"), i("ether2", "last-change"))
	expect(t, got, map[string]any{i("ether1", "counters/interface-transitions"): uint64(5)})
}

func TestInterfaceTypes(t *testing.T) {
	var rows []Row
	want := map[string]any{}
	for ros, iana := range map[string]string{
		"ether": "ethernetCsmacd", "bridge": "bridge", "vlan": "l2vlan", "bond": "ieee8023adLag", "bonding": "ieee8023adLag",
		"loopback": "softwareLoopback", "wifi": "ieee80211", "cap": "ieee80211", "veth": "propVirtual",
		"wireguard": "tunnel", "ovpn-out": "ppp", "lte": "wwanPP", "vpls": "other", "traffic-gen": "other",
	} {
		rows = append(rows, Row{"name": "if-" + ros, "type": ros})
		want["/interfaces/interface[name=if-"+ros+"]/state/type"] = iana
	}
	got := get(t, withRows(fullFixture(), "interface", rows...), pb.GetRequest_ALL, "/interfaces/interface/state/type")
	expect(t, got, want)
}

func TestDynamicAddressIsStateOnly(t *testing.T) {
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/interfaces/interface/subinterfaces/subinterface/ipv4/addresses")
	a := func(ifc, ip, leaf string) string {
		return "/interfaces/interface[name=" + ifc + "]/subinterfaces/subinterface[index=0]/ipv4/addresses/address[ip=" + ip + "]/" + leaf
	}
	expect(t, got, map[string]any{
		a("vlan10", "192.0.2.10", "config/ip"):             "192.0.2.10",
		a("vlan10", "192.0.2.10", "config/prefix-length"):  uint64(24),
		a("ether1", "198.51.100.1", "state/ip"):            "198.51.100.1",
		a("ether1", "198.51.100.1", "state/prefix-length"): uint64(30),
	})
	absent(t, got, a("ether1", "198.51.100.1", "config/ip"), a("ether1", "198.51.100.1", "config/prefix-length"))
	_, err := New().Get(context.Background(), fullFixture(), []*pb.Path{path("/interfaces/interface[name=ether1]/subinterfaces")}, pb.GetRequest_CONFIG)
	if code(err) != codes.NotFound {
		t.Errorf("a dynamic address is not configuration: %v", err)
	}
}

func TestBGPAddressFamily(t *testing.T) {
	sess := func(addr, local, remote string) Row {
		r := Row{"established": "true", "local.address": "192.0.2.1", "local.as": "65001", "local.id": "192.0.2.1",
			"name": "s-" + addr, "prefix-count": "7", "remote.address": addr, "remote.as": "65001", "uptime": "1h"}
		if local != "-" {
			r["local.afi"] = local
		}
		if remote != "-" {
			r["remote.afi"] = remote
		}
		return r
	}
	d := withRows(fullFixture(), "routing/bgp/session",
		sess("192.0.2.10", "ip", "ip"),
		sess("2001:db8::10", "ipv6", "ipv6"),
		sess("192.0.2.11", "ip,ipv6", "ip,ipv6"),
		sess("192.0.2.12", "vpnv4", "vpnv4"),
		sess("192.0.2.13", "-", "-"),
		sess("192.0.2.14", "ip,ipv6", "ip"),
		sess("192.0.2.15", "ip", "ipv6"),
	)
	got := get(t, d, pb.GetRequest_ALL, "/network-instances/network-instance[name=default]/protocols/protocol[identifier=BGP][name=BGP]/bgp/neighbors")
	af := func(addr, fam, leaf string) string {
		return "/network-instances/network-instance[name=default]/protocols/protocol[identifier=BGP][name=BGP]/bgp/neighbors/neighbor[neighbor-address=" +
			addr + "]/afi-safis/afi-safi[afi-safi-name=" + fam + "]/state/" + leaf
	}
	expect(t, got, map[string]any{
		af("192.0.2.10", "IPV4_UNICAST", "afi-safi-name"):       "IPV4_UNICAST",
		af("192.0.2.10", "IPV4_UNICAST", "prefixes/received"):   uint64(7),
		af("2001:db8::10", "IPV6_UNICAST", "afi-safi-name"):     "IPV6_UNICAST",
		af("2001:db8::10", "IPV6_UNICAST", "prefixes/received"): uint64(7),
		af("192.0.2.14", "IPV4_UNICAST", "afi-safi-name"):       "IPV4_UNICAST", // the common family is ip
	})
	for _, a := range []string{"192.0.2.11", "192.0.2.12", "192.0.2.13", "192.0.2.15"} {
		for _, fam := range []string{"IPV4_UNICAST", "IPV6_UNICAST"} {
			absent(t, got, af(a, fam, "afi-safi-name"), af(a, fam, "prefixes/received"))
		}
	}
	absent(t, got, af("192.0.2.10", "IPV6_UNICAST", "afi-safi-name"))
	// The neighbour itself is still listed.
	expect(t, got, map[string]any{"/network-instances/network-instance[name=default]/protocols/protocol[identifier=BGP][name=BGP]/bgp/neighbors/neighbor[neighbor-address=192.0.2.11]/state/session-state": "ESTABLISHED"})
}

func TestCertificates(t *testing.T) {
	d := withRows(fullFixture(), "certificate",
		Row{".id": "*1", "name": "web", "common-name": "www.example.com", "subject-alt-name": "DNS:www.example.com,IP:192.0.2.5",
			"issuer": "CN=Example CA", "invalid-before": "2026-11-01 00:00:00", "invalid-after": "2026-12-01 12:00:00",
			"fingerprint": "00aa", "trusted": "true", "private-key": "true", "key-type": "rsa", "key-size": "2048", "authority": "false", "key-usage": "digital-signature,tls-server"},
		Row{".id": "*2", "name": "old", "common-name": "old.example.com", "invalid-before": "2020-01-01 00:00:00",
			"invalid-after": "2026-11-26 14:00:00", "trusted": "false", "private-key": "false", "key-type": "ec", "key-size": "secp384r1", "authority": "true"},
		Row{".id": "*4", "name": "imported-ca", "authority": "false", "key-usage": "digital-signature,key-cert-sign,crl-sign"},
		Row{".id": "*3", "name": "undated", "common-name": "x.example.com", "expired": "true"},
	)
	withRows(d, "system/clock", Row{"date": "2026-11-26", "time": "13:14:37", "gmt-offset": "+02:00"})
	got := get(t, d, pb.GetRequest_ALL, "/certificates")
	c := func(n, leaf string) string { return "/certificates/certificate[name=" + n + "]/state/" + leaf }
	utc := func(y int, mo time.Month, d, h int) uint64 {
		return uint64(time.Date(y, mo, d, h, 0, 0, 0, time.UTC).UnixNano())
	}
	// Model.Now is 2026-11-26T13:14:37Z.
	expect(t, got, map[string]any{
		c("web", "name"):              "web",
		c("web", "common-name"):       "www.example.com",
		c("web", "subject-alt-names"): []string{"DNS:www.example.com", "IP:192.0.2.5"},
		c("web", "issuer"):            "CN=Example CA",
		c("web", "not-before"):        utc(2026, 10, 31, 22),
		c("web", "not-after"):         utc(2026, 12, 1, 10),
		c("web", "days-remaining"):    int64(4), // 4 days 20h45m
		c("web", "expired"):           false,
		c("web", "trusted"):           true,
		c("web", "private-key"):       true,
		c("web", "key-size"):          "2048",
		c("web", "ca"):                false,
		c("old", "not-after"):         utc(2026, 11, 26, 12),
		c("old", "days-remaining"):    int64(-1), // expired 1h14m ago
		c("old", "expired"):           true,
		c("old", "private-key"):       false,
		c("old", "key-size"):          "secp384r1",
		c("imported-ca", "ca"):        true,
		c("old", "ca"):                true,
		c("undated", "expired"):       true,
	})
	absent(t, got, c("web", "private-key-data"), c("undated", "not-after"), c("undated", "days-remaining"), c("old", "issuer"))
	for k := range got {
		if strings.Contains(k, "/certificates/") && !strings.Contains(k, "/state/") {
			t.Errorf("only state leaves: %s", k)
		}
	}
	if err := New().Set(context.Background(), d, nil, []SetOp{{path(c("web", "trusted")), bval(false)}}); code(err) != codes.InvalidArgument {
		t.Errorf("certificates are read-only: %v", err)
	}
}

func TestModulesIncludeCertificates(t *testing.T) {
	found := false
	for _, m := range Modules() {
		found = found || m == CertificateModule
	}
	if !found || Organization(CertificateModule) == Organization("openconfig-system") {
		t.Error("the certificate module must be listed with its own organization")
	}
}
