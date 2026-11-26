package model

import (
	"context"
	"fmt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"strconv"
	"strings"
	"testing"

	pb "github.com/openconfig/gnmi/proto/gnmi"
)

// Two bridges: "br-a" filters, "br-b" does not. "br-c" is named like a VRF.
func bridgeFixture() *fakeDevice {
	d := fullFixture()
	withRows(d, "ip/vrf", Row{".id": "*1", "name": "br-c", "interfaces": "ether9"})
	withRows(d, "interface",
		Row{".id": "*1", "name": "ether1", "type": "ether"},
		Row{".id": "*2", "name": "ether2", "type": "ether"},
		Row{".id": "*3", "name": "ether3", "type": "ether"},
		Row{".id": "*4", "name": "ether4", "type": "ether"},
		Row{".id": "*5", "name": "ether5", "type": "ether"},
		Row{".id": "*6", "name": "bond1", "type": "bond"},
		Row{".id": "*7", "name": "ether6", "type": "ether"},
		Row{".id": "*8", "name": "wifi1", "type": "wifi"},
		Row{".id": "*9", "name": "br-a", "type": "bridge"},
	)
	withRows(d, "interface/bridge",
		Row{".id": "*A", "name": "br-a", "vlan-filtering": "true", "protocol-mode": "rstp", "priority": "0x8000", "max-message-age": "20s",
			"forward-delay": "15s", "transmit-hold-count": "6", "comment": "main"},
		Row{".id": "*B", "name": "br-b", "vlan-filtering": "false", "protocol-mode": "rstp", "priority": "0x9000"},
		Row{".id": "*C", "name": "br-c", "vlan-filtering": "true", "protocol-mode": "none"},
		Row{".id": "*D", "name": "default", "vlan-filtering": "true", "protocol-mode": "mstp"},
	)
	withRows(d, "interface/bridge/port",
		Row{".id": "*1", "interface": "ether1", "bridge": "br-a", "pvid": "1", "frame-types": "admit-only-vlan-tagged"},
		Row{".id": "*2", "interface": "ether2", "bridge": "br-a", "pvid": "20", "frame-types": "admit-only-untagged-and-priority-tagged"},
		Row{".id": "*3", "interface": "ether3", "bridge": "br-a", "pvid": "30", "frame-types": "admit-all"},
		Row{".id": "*4", "interface": "bond1", "bridge": "br-a", "pvid": "1", "frame-types": "admit-all"},
		Row{".id": "*5", "interface": "ether4", "bridge": "br-b", "pvid": "5", "frame-types": "admit-all"},
		Row{".id": "*6", "interface": "ether5", "bridge": "br-a", "pvid": "99", "frame-types": "admit-all"},
		Row{".id": "*7", "interface": "wifi1", "bridge": "br-a", "pvid": "20"},
		Row{".id": "*8", "interface": "ether6", "bridge": "br-c", "pvid": "1"},
	)
	withRows(d, "interface/bridge/vlan",
		Row{".id": "*1", "bridge": "br-a", "vlan-ids": "20-22,30", "tagged": "br-a,ether1,bond1", "untagged": "ether2", "current-tagged": "br-a,ether1", "current-untagged": "ether2"},
		Row{".id": "*2", "bridge": "br-a", "vlan-ids": "99", "tagged": "ether1", "untagged": "ether5,ether3"},
		Row{".id": "*3", "bridge": "br-a", "vlan-ids": "40", "tagged": "ether1", "disabled": "true"},
		Row{".id": "*4", "bridge": "br-b", "vlan-ids": "5", "untagged": "ether4"},
		Row{".id": "*5", "bridge": "br-c", "vlan-ids": "7", "tagged": "ether6"},
	)
	return d
}

func TestBridgeInstances(t *testing.T) {
	got := get(t, bridgeFixture(), pb.GetRequest_ALL, "/network-instances/network-instance")
	expect(t, got, map[string]any{
		"/network-instances/network-instance[name=br-a]/state/type":                                      "L2VSI",
		"/network-instances/network-instance[name=br-a]/state/description":                               "main",
		"/network-instances/network-instance[name=br-b]/state/type":                                      "L2VSI",
		"/network-instances/network-instance[name=br-c]/state/type":                                      "L3VRF",
		"/network-instances/network-instance[name=br-a]/interfaces/interface[id=ether1]/state/interface": "ether1",
		"/network-instances/network-instance[name=br-b]/interfaces/interface[id=ether4]/state/interface": "ether4",
	})
	absent(t, got,
		"/network-instances/network-instance[name=default]/state/type_L2VSI",
		"/network-instances/network-instance[name=br-c]/interfaces/interface[id=ether6]/state/interface",
	)
	if got["/network-instances/network-instance[name=default]/state/type"] != "DEFAULT_INSTANCE" {
		t.Errorf("a bridge named default must not replace the default instance")
	}
}

func TestBridgeVLANs(t *testing.T) {
	got := get(t, bridgeFixture(), pb.GetRequest_ALL, "/network-instances")
	v := func(ni string, id int, rest string) string {
		return "/network-instances/network-instance[name=" + ni + "]/vlans/vlan[vlan-id=" + itoa(id) + "]/" + rest
	}
	for _, id := range []int{20, 21, 22, 30, 99} {
		expect(t, got, map[string]any{v("br-a", id, "state/vlan-id"): uint64(id), v("br-a", id, "state/status"): "ACTIVE"})
	}
	expect(t, got, map[string]any{
		v("br-a", 21, "members/member[interface=ether1]/state/interface"): "ether1",
		v("br-a", 21, "members/member[interface=br-a]/state/interface"):   "br-a",
		v("br-a", 21, "members/member[interface=ether2]/state/interface"): "ether2",
		v("br-a", 99, "members/member[interface=ether5]/state/interface"): "ether5",
	})
	absent(t, got,
		v("br-a", 23, "state/vlan-id"),
		v("br-a", 40, "state/vlan-id"), // disabled entry
		v("br-a", 21, "members/member[interface=ether5]/state/interface"),
		v("br-b", 5, "state/vlan-id"), // not filtering
		v("br-c", 7, "state/vlan-id"), // a VRF owns the name
	)
}

func TestSwitchedVLAN(t *testing.T) {
	got := get(t, bridgeFixture(), pb.GetRequest_ALL, "/interfaces")
	e := func(n, leaf string) string {
		return "/interfaces/interface[name=" + n + "]/ethernet/switched-vlan/state/" + leaf
	}
	a := func(n, leaf string) string {
		return "/interfaces/interface[name=" + n + "]/aggregation/switched-vlan/state/" + leaf
	}
	expect(t, got, map[string]any{
		// tagged-only frames: trunk without a native vlan (not untagged on pvid 1)
		e("ether1", "interface-mode"): "TRUNK",
		e("ether1", "trunk-vlans"):    []string{"20..22", "30", "99"},
		// untagged on its pvid, no tagged membership: access
		e("ether2", "interface-mode"): "ACCESS",
		e("ether2", "access-vlan"):    uint64(20),
		// untagged membership on pvid and admit-all: still access
		e("ether3", "interface-mode"): "ACCESS",
		e("ether3", "access-vlan"):    uint64(30),
		e("ether5", "interface-mode"): "ACCESS",
		e("ether5", "access-vlan"):    uint64(99),
		// a bond is an aggregation port; tagged membership makes it a trunk, native = pvid on admit-all
		a("bond1", "interface-mode"): "TRUNK",
		a("bond1", "native-vlan"):    uint64(1),
		a("bond1", "trunk-vlans"):    []string{"20..22", "30"},
	})
	absent(t, got,
		e("ether1", "native-vlan"), e("ether1", "access-vlan"), e("ether2", "trunk-vlans"),
		e("ether4", "interface-mode"), // br-b does not filter
		e("ether6", "interface-mode"), // br-c is a VRF name
		"/interfaces/interface[name=wifi1]/ethernet/switched-vlan/state/interface-mode",
	)
}

func TestTrunkNativeVLANWhenUntaggedOnPVID(t *testing.T) {
	d := bridgeFixture()
	withRows(d, "interface/bridge/vlan",
		Row{".id": "*1", "bridge": "br-a", "vlan-ids": "1", "untagged": "ether1"},
		Row{".id": "*2", "bridge": "br-a", "vlan-ids": "10-12", "tagged": "ether1"})
	got := get(t, d, pb.GetRequest_STATE, "/interfaces/interface[name=ether1]/ethernet/switched-vlan")
	expect(t, got, map[string]any{
		"/interfaces/interface[name=ether1]/ethernet/switched-vlan/state/interface-mode": "TRUNK",
		"/interfaces/interface[name=ether1]/ethernet/switched-vlan/state/native-vlan":    uint64(1),
		"/interfaces/interface[name=ether1]/ethernet/switched-vlan/state/trunk-vlans":    []string{"10..12"},
	})
}

func TestNoBridgesMeansNoVLANs(t *testing.T) {
	_, err := New().Get(context.Background(), fullFixture(), []*pb.Path{path("/network-instances/network-instance[name=default]/vlans")}, pb.GetRequest_ALL)
	if status.Code(err) != codes.NotFound {
		t.Errorf("err = %v, want NotFound", err)
	}
	got := get(t, fullFixture(), pb.GetRequest_ALL, "/network-instances/network-instance/vlans")
	if len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestVLANRangesAndIDs(t *testing.T) {
	if got := vlanIDs("1-3,7,0,4094-4096,x,9-8"); strings.Join(strings.Fields(strings.Trim(strings.ReplaceAll(sprint(got), " ", ","), "[]")), "") != "1,2,3,7,4094" {
		t.Errorf("vlanIDs = %v", got)
	}
	if got := vlanRanges(map[int]bool{1: true, 2: true, 3: true, 5: true, 7: true, 8: true}); strings.Join(got, ",") != "1..3,5,7..8" {
		t.Errorf("vlanRanges = %v", got)
	}
}

func rstpPort(name, bridge, id, role string, extra Row) Row {
	r := Row{".id": "*" + id, "interface": bridge + "-" + name, "bridge": bridge, "port-id": "0x80." + id, "priority": "0x80",
		"role": role, "status": "in-bridge", "forwarding": "true", "learning": "true", "actual-path-cost": "20000",
		"designated-bridge-id": "0x8000.00:00:5E:00:53:01", "designated-cost": "2000", "designated-port-id": "0x80.6",
		"forward-transitions": "3", "tx-bpdu": "10", "rx-bpdu": "20"}
	r["interface"] = name
	for k, v := range extra {
		r[k] = v
	}
	return r
}

func stpFixture(extraBridge bool) *fakeDevice {
	d := fullFixture()
	bridges := []Row{
		{".id": "*A", "name": "br-a", "protocol-mode": "rstp", "priority": "0x8000", "max-message-age": "20s", "forward-delay": "15s", "transmit-hold-count": "6"},
		{".id": "*M", "name": "br-m", "protocol-mode": "mstp"},
		{".id": "*N", "name": "br-n", "protocol-mode": "none"},
		{".id": "*X", "name": "br-x", "protocol-mode": "rstp", "disabled": "true"},
	}
	if extraBridge {
		bridges = append(bridges, Row{".id": "*B", "name": "br-b", "protocol-mode": "rstp"})
	}
	withRows(d, "interface/bridge", bridges...)
	withRows(d, "interface/bridge/port",
		rstpPort("ether1", "br-a", "1", "root-port", nil),
		rstpPort("ether2", "br-a", "2", "designated-port", nil),
		rstpPort("ether3", "br-a", "3", "alternate-port", Row{"forwarding": "false", "learning": "false"}),
		rstpPort("ether4", "br-a", "4", "backup-port", Row{"forwarding": "false", "learning": "true"}),
		rstpPort("ether5", "br-a", "5", "", Row{"status": "disabled", "disabled": "true", "forwarding": "false", "learning": "false"}),
		rstpPort("ether6", "br-a", "7", "", Row{"status": "inactive", "actual-path-cost": ""}),
		rstpPort("ether7", "br-m", "1", "designated-port", nil),
		rstpPort("ether8", "br-x", "1", "designated-port", nil),
	)
	d.data["interface/bridge/monitor *A"] = []Row{{"bridge-id": "0x8000.00:00:5E:00:53:01", "root-bridge-id": "0x1000.00:00:5E:00:53:99",
		"root-path-cost": "2000", "root-port": "ether1", "state": "enabled"}}
	return d
}

func TestRSTPOneBridge(t *testing.T) {
	d := stpFixture(false)
	got := get(t, d, pb.GetRequest_ALL, "/stp")
	p := func(n, leaf string) string { return "/stp/rstp/interfaces/interface[name=" + n + "]/state/" + leaf }
	expect(t, got, map[string]any{
		"/stp/global/state/enabled-protocol":       []string{"RSTP", "MSTP"},
		"/stp/rstp/state/bridge-priority":          uint64(0x8000),
		"/stp/rstp/state/max-age":                  uint64(20),
		"/stp/rstp/state/forwarding-delay":         uint64(15),
		"/stp/rstp/state/hold-count":               uint64(6),
		"/stp/rstp/state/bridge-address":           "00:00:5E:00:53:01",
		"/stp/rstp/state/designated-root-priority": uint64(0x1000),
		"/stp/rstp/state/designated-root-address":  "00:00:5E:00:53:99",
		"/stp/rstp/state/root-cost":                uint64(2000),
		"/stp/rstp/state/root-port":                uint64(1),
		p("ether1", "name"):                        "ether1",
		p("ether1", "role"):                        "ROOT",
		p("ether1", "port-state"):                  "FORWARDING",
		p("ether1", "cost"):                        uint64(20000),
		p("ether1", "port-priority"):               uint64(128),
		p("ether1", "port-num"):                    uint64(1),
		p("ether1", "designated-bridge-priority"):  uint64(0x8000),
		p("ether1", "designated-bridge-address"):   "00:00:5E:00:53:01",
		p("ether1", "designated-cost"):             uint64(2000),
		p("ether1", "designated-port-priority"):    uint64(128),
		p("ether1", "designated-port-num"):         uint64(6),
		p("ether1", "forward-transisitions"):       uint64(3),
		p("ether1", "counters/bpdu-sent"):          uint64(10),
		p("ether1", "counters/bpdu-received"):      uint64(20),
		p("ether2", "role"):                        "DESIGNATED",
		p("ether3", "role"):                        "ALTERNATE",
		p("ether3", "port-state"):                  "BLOCKING",
		p("ether4", "role"):                        "BACKUP",
		p("ether4", "port-state"):                  "LEARNING",
		p("ether5", "port-state"):                  "DISABLED",
		p("ether6", "port-state"):                  "DISABLED",
	})
	absent(t, got, p("ether5", "role"), p("ether6", "cost"), p("ether7", "name"), p("ether8", "name"))
	if n := d.commands["interface/bridge/monitor *A"]; n != 1 {
		t.Errorf("monitor calls = %d, want 1", n)
	}
	if len(d.commands) != 1 {
		t.Errorf("commands = %v", d.commands)
	}
}

func TestRSTPSeveralBridgesOmitBridgeLevel(t *testing.T) {
	d := stpFixture(true)
	got := get(t, d, pb.GetRequest_ALL, "/stp")
	expect(t, got, map[string]any{"/stp/rstp/interfaces/interface[name=ether1]/state/role": "ROOT"})
	for k := range got {
		if strings.HasPrefix(k, "/stp/rstp/state/") {
			t.Errorf("bridge-level leaf %s with two RSTP bridges", k)
		}
	}
	if len(d.commands) != 0 {
		t.Errorf("monitor called with two RSTP bridges: %v", d.commands)
	}
}

func TestSTPOnlyMSTPAndNone(t *testing.T) {
	d := fullFixture()
	withRows(d, "interface/bridge", Row{".id": "*M", "name": "br-m", "protocol-mode": "mstp"}, Row{".id": "*N", "name": "br-n", "protocol-mode": "none"})
	withRows(d, "interface/bridge/port", rstpPort("ether7", "br-m", "1", "designated-port", nil))
	got := get(t, d, pb.GetRequest_ALL, "/stp")
	expect(t, got, map[string]any{"/stp/global/state/enabled-protocol": []string{"MSTP"}})
	if len(got) != 1 {
		t.Errorf("got %v", got)
	}
}

func TestSTPMonitorMissingStillGivesPorts(t *testing.T) {
	d := stpFixture(false)
	delete(d.data, "interface/bridge/monitor *A") // fake answers 404
	got := get(t, d, pb.GetRequest_ALL, "/stp")
	expect(t, got, map[string]any{"/stp/rstp/state/bridge-priority": uint64(0x8000), "/stp/rstp/interfaces/interface[name=ether1]/state/role": "ROOT"})
	absent(t, got, "/stp/rstp/state/root-cost", "/stp/rstp/state/designated-root-address")
}

func TestMonitorResourceRoundTrip(t *testing.T) {
	cmd, args, ok := monitorCall(monitorResource("interface/bridge/port", "*1,*2"))
	if !ok || cmd != "interface/bridge/port/monitor" || args["numbers"] != "*1,*2" || args["once"] != "" {
		t.Errorf("got %q %v %v", cmd, args, ok)
	}
	if _, _, ok := monitorCall("interface/bridge"); ok {
		t.Error("plain resource read as monitor")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func sprint(v any) string { return fmt.Sprint(v) }
