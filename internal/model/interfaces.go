package model

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	tIface = &Table{Resource: "interface"}
	tAddr4 = &Table{Resource: "ip/address"}
	tAddr6 = &Table{Resource: "ipv6/address"}
	tARP   = &Table{Resource: "ip/arp"}
	tND    = &Table{Resource: "ipv6/neighbor"}
	tBond  = &Table{Resource: "interface/bonding"}
	tSlave = &Table{Resource: "interface/bonding", Expand: bondMembers}
	tVLAN  = &Table{Resource: "interface/vlan"}

	// tIfaceTimes is tIface joined with the clock, so that the times RouterOS
	// prints in local time can be turned into absolute ones. Without a clock
	// row the "link-change" field is left out.
	tIfaceTimes = &Table{Needs: []string{"interface", "system/clock"}, Load: func(f Fetch) ([]Row, error) {
		rows, err := f("interface")
		if err != nil {
			return nil, err
		}
		clock, err := f("system/clock")
		if err != nil {
			return nil, err
		}
		var out []Row
		for _, r := range rows {
			c := copyRow(r)
			var latest time.Time
			for _, field := range []string{"last-link-up-time", "last-link-down-time"} {
				if t, ok := deviceTime(clock, str2(r, field)); ok && t.After(latest) {
					latest = t
				}
			}
			if !latest.IsZero() {
				c["link-change"] = uint64(latest.UnixNano())
			}
			out = append(out, c)
		}
		return out, nil
	}}
)

// deviceTime reads a RouterOS date and time such as "2026-11-26 18:28:23".
// RouterOS prints it in the device's local time, so it needs the offset from
// system/clock ("+02:00"). It reports false when either is missing or odd.
func deviceTime(clock []Row, s string) (time.Time, bool) {
	if len(clock) == 0 || s == "" {
		return time.Time{}, false
	}
	off := str2(clock[0], "gmt-offset")
	if len(off) != 6 || (off[0] != '+' && off[0] != '-') || off[3] != ':' {
		return time.Time{}, false
	}
	h, err1 := strconv.Atoi(off[1:3])
	m, err2 := strconv.Atoi(off[4:6])
	if err1 != nil || err2 != nil {
		return time.Time{}, false
	}
	secs := h*3600 + m*60
	if off[0] == '-' {
		secs = -secs
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.FixedZone("", secs))
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// bondMembers gives one row per member port of a bond.
func bondMembers(r Row) []Row {
	s, _ := r["slaves"].(string)
	var out []Row
	for _, p := range splitComma(s) {
		out = append(out, Row{"name": p, "bond": r["name"]})
	}
	return out
}

func lagType(r Row) (any, bool) {
	mode, _ := r["mode"].(string)
	if mode == "" {
		return nil, false
	}
	if mode == "802.3ad" {
		return "LACP", true
	}
	return "STATIC", true
}

// ianaType maps a RouterOS interface type to an iana-if-type identity.
var ianaType = map[string]string{
	"ether":     "ethernetCsmacd",
	"bridge":    "bridge",
	"vlan":      "l2vlan",
	"bonding":   "ieee8023adLag",
	"bond":      "ieee8023adLag",
	"loopback":  "softwareLoopback",
	"wifi":      "ieee80211",
	"wlan":      "ieee80211",
	"cap":       "ieee80211",
	"veth":      "propVirtual",
	"vrrp":      "propVirtual",
	"vxlan":     "propVirtual",
	"lte":       "wwanPP",
	"ovpn-out":  "ppp",
	"ovpn-in":   "ppp",
	"l2tp-out":  "ppp",
	"l2tp-in":   "ppp",
	"sstp-out":  "ppp",
	"sstp-in":   "ppp",
	"pptp-out":  "ppp",
	"pptp-in":   "ppp",
	"gre":       "tunnel",
	"gre6":      "tunnel",
	"ipip":      "tunnel",
	"eoip":      "tunnel",
	"wireguard": "tunnel",
	"ppp-out":   "ppp",
	"ppp-in":    "ppp",
	"pppoe-out": "pppoe",
	"pppoe-in":  "pppoe",
}

func ifType(r Row) (any, bool) {
	t, _ := r["type"].(string)
	if t == "" {
		return nil, false
	}
	if v, ok := ianaType[t]; ok {
		return v, true
	}
	return "other", true
}

func mtuValue(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		for _, f := range []string{field, "mtu"} {
			if s, ok := r[f].(string); ok {
				n, err := strconv.ParseUint(s, 10, 64)
				return n, err == nil
			}
		}
		return nil, false
	}
}

func upDown(up func(Row) bool) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		if up(r) {
			return "UP", true
		}
		return "DOWN", true
	}
}

func disabled(r Row) bool { b, _ := rosBool(r, "disabled"); return b }

func setMTU(v any) (map[string]any, error) {
	n := v.(uint64)
	if n < 68 || n > 65535 {
		return nil, fmt.Errorf("the MTU must be between 68 and 65535")
	}
	return map[string]any{"mtu": strconv.FormatUint(n, 10)}, nil
}

func setEnabled(v any) (map[string]any, error) {
	return map[string]any{"disabled": yesNo(!v.(bool))}, nil
}

// addrPart reads one half of an "address/prefix" field.
func addrPart(field string, prefixLen bool) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		s, _ := r[field].(string)
		a, p, ok := strings.Cut(s, "/")
		if !ok || a == "" {
			return nil, false
		}
		if !prefixLen {
			return a, true
		}
		n, err := strconv.ParseUint(p, 10, 32)
		return n, err == nil
	}
}

func addrKey(field string) func(Row) (string, bool) {
	return func(r Row) (string, bool) {
		s, _ := r[field].(string)
		a, _, ok := strings.Cut(s, "/")
		return a, ok && a != ""
	}
}

// staticOnly hides a value for dynamic records: they are not configuration.
func staticOnly(get func(Row) (any, bool)) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		if d, _ := rosBool(r, "dynamic"); d {
			return nil, false
		}
		return get(r)
	}
}

func origin(r Row) (any, bool) {
	if d, _ := rosBool(r, "dynamic"); d {
		return "DYNAMIC", true
	}
	return "STATIC", true
}

func (m *Model) addInterfaces() {
	ifKeys := map[string]func(Row) (string, bool){"name": keyField("name")}
	const base = "/interfaces/interface[name]"

	for _, c := range []string{"config", "state"} {
		var wName, wType []opt
		if c == "config" {
			wName = []opt{planned(planVLAN("name"))}
			wType = []opt{planned(planVLAN("type"))}
		}
		m.add(base+"/"+c+"/name", tIface, ifKeys, String, str("name"), wName...)
		m.add(base+"/"+c+"/type", tIface, ifKeys, String, ifType, append(wType, withIdentity("iana-if-type"))...)
		m.add(base+"/"+c+"/description", tIface, ifKeys, String, str("comment"), writable(setString("comment")))
		m.add(base+"/"+c+"/enabled", tIface, ifKeys, Bool, notBool("disabled"), writable(setEnabled))
	}
	m.add(base+"/config/mtu", tIface, ifKeys, Uint32, uintField("mtu"), writable(setMTU))
	m.add(base+"/state/mtu", tIface, ifKeys, Uint32, mtuValue("actual-mtu"))
	// RouterOS counts only link-downs, and OpenConfig counts every change to or
	// from UP. Every down follows an up, so changes = 2*downs, plus one for the
	// up that is still in effect.
	m.add(base+"/state/counters/interface-transitions", tIfaceTimes, ifKeys, Uint64, func(r Row) (any, bool) {
		s, ok := r["link-downs"].(string)
		if !ok {
			return nil, false
		}
		downs, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return nil, false
		}
		n := 2 * downs
		if running, _ := rosBool(r, "running"); running && !disabled(r) {
			n++
		}
		return n, true
	})
	m.add(base+"/state/last-change", tIfaceTimes, ifKeys, Uint64, func(r Row) (any, bool) {
		n, ok := r["link-change"].(uint64)
		return n, ok
	})
	m.add(base+"/state/admin-status", tIface, ifKeys, String, upDown(func(r Row) bool { return !disabled(r) }))
	m.add(base+"/state/oper-status", tIface, ifKeys, String, upDown(func(r Row) bool {
		running, _ := rosBool(r, "running")
		return running && !disabled(r)
	}))
	for leaf, field := range map[string]string{
		"in-octets": "rx-byte", "out-octets": "tx-byte",
		"in-pkts": "rx-packet", "out-pkts": "tx-packet",
		"in-errors": "rx-error", "out-errors": "tx-error",
		"in-discards": "rx-drop", "out-discards": "tx-drop",
	} {
		m.add(base+"/state/counters/"+leaf, tIface, ifKeys, Uint64, counter(field))
	}
	m.add(base+"/ethernet/state/mac-address", tIface, ifKeys, String, func(r Row) (any, bool) {
		if t, _ := r["type"].(string); t != "ether" {
			return nil, false
		}
		return str("mac-address")(r)
	})

	// Bonds (read-only): the LAG and its members.
	for _, c := range []string{"config", "state"} {
		m.add(base+"/aggregation/"+c+"/lag-type", tBond, ifKeys, String, lagType)
		m.add(base+"/aggregation/"+c+"/min-links", tBond, ifKeys, Uint32, uintField("min-links"))
		m.add(base+"/ethernet/"+c+"/aggregate-id", tSlave, ifKeys, String, str("bond"))
	}
	m.add(base+"/aggregation/state/member", tBond, ifKeys, LeafList, func(r Row) (any, bool) {
		s, _ := r["slaves"].(string)
		l := splitComma(s)
		return l, len(l) > 0
	})

	// VLAN interfaces (read-only). A RouterOS VLAN interface is a routed VLAN.
	// parent-interface is not in OpenConfig: it names the interface the VLAN is on.
	for _, c := range []string{"config", "state"} {
		var wVLAN, wParent []opt
		if c == "config" {
			wVLAN = []opt{planned(planVLAN("vlan"))}
			wParent = []opt{planned(planVLAN("parent"))}
		}
		m.add(base+"/routed-vlan/"+c+"/vlan", tVLAN, ifKeys, Uint32, uintField("vlan-id"), wVLAN...)
		m.add(base+"/routed-vlan/"+c+"/parent-interface", tVLAN, ifKeys, String, str("interface"), wParent...)
	}
	m.addEntry(base, ifKeys, delInterface)

	// RouterOS has no sub-interfaces here; every address and neighbour sits on index 0.
	sub := func(ipField string) map[string]func(Row) (string, bool) {
		return map[string]func(Row) (string, bool){
			"name":  keyField("interface"),
			"index": keyConst("0"),
			"ip":    addrKey(ipField),
		}
	}
	for _, v := range []struct {
		proto string
		table *Table
		fam   ipFamily
	}{{"ipv4", tAddr4, fam4}, {"ipv6", tAddr6, fam6}} {
		keys := sub("address")
		root := base + "/subinterfaces/subinterface[index]/" + v.proto + "/addresses/address[ip]"
		for _, c := range []string{"config", "state"} {
			get := func(prefixLen bool) func(Row) (any, bool) {
				if c == "state" {
					return addrPart("address", prefixLen)
				}
				return staticOnly(addrPart("address", prefixLen))
			}
			var wIP, wLen []opt
			if c == "config" {
				wIP = []opt{planned(v.fam.planAddr("ip"))}
				wLen = []opt{planned(v.fam.planAddr("len"))}
			}
			m.add(root+"/"+c+"/ip", v.table, keys, String, get(false), wIP...)
			m.add(root+"/"+c+"/prefix-length", v.table, keys, Uint32, get(true), wLen...)
		}
		m.addEntry(root, keys, v.fam.delAddr)
	}
	for _, v := range []struct {
		proto string
		table *Table
	}{{"ipv4", tARP}, {"ipv6", tND}} {
		keys := sub("address")
		keys["ip"] = keyField("address")
		root := base + "/subinterfaces/subinterface[index]/" + v.proto + "/neighbors/neighbor[ip]/state"
		m.add(root+"/ip", v.table, keys, String, str("address"))
		m.add(root+"/link-layer-address", v.table, keys, String, str("mac-address"))
		m.add(root+"/origin", v.table, keys, String, origin)
	}
}
