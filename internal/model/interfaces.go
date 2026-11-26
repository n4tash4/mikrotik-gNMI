package model

import (
	"fmt"
	"strconv"
	"strings"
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
)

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
	"loopback":  "softwareLoopback",
	"wifi":      "ieee80211",
	"wlan":      "ieee80211",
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
		m.add(base+"/"+c+"/name", tIface, ifKeys, String, str("name"))
		m.add(base+"/"+c+"/type", tIface, ifKeys, String, ifType, withIdentity("iana-if-type"))
		m.add(base+"/"+c+"/description", tIface, ifKeys, String, str("comment"), writable(setString("comment")))
		m.add(base+"/"+c+"/enabled", tIface, ifKeys, Bool, notBool("disabled"), writable(setEnabled))
	}
	m.add(base+"/config/mtu", tIface, ifKeys, Uint32, uintField("mtu"), writable(setMTU))
	m.add(base+"/state/mtu", tIface, ifKeys, Uint32, mtuValue("actual-mtu"))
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
	for _, c := range []string{"config", "state"} {
		m.add(base+"/routed-vlan/"+c+"/vlan", tVLAN, ifKeys, Uint32, uintField("vlan-id"))
	}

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
	}{{"ipv4", tAddr4}, {"ipv6", tAddr6}} {
		keys := sub("address")
		root := base + "/subinterfaces/subinterface[index]/" + v.proto + "/addresses/address[ip]"
		for _, c := range []string{"config", "state"} {
			m.add(root+"/"+c+"/ip", v.table, keys, String, addrPart("address", false))
			m.add(root+"/"+c+"/prefix-length", v.table, keys, Uint32, addrPart("address", true))
		}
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
