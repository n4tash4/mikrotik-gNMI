package model

import (
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const (
	niTypes     = "openconfig-network-instance-types"
	policyTypes = "openconfig-policy-types"
	bgpTypes    = "openconfig-bgp-types"
	localRoute  = "openconfig-local-routing"
)

// niName maps a RouterOS VRF or routing table to a network-instance name.
// "main" is the default instance.
func niName(s string) string {
	if s == "" || s == "main" {
		return "default"
	}
	return s
}

// niNeeds are the resources the instance list reads: VRFs, and bridges with
// their ports.
var niNeeds = []string{"ip/vrf", "interface/bridge", "interface/bridge/port"}

var tVRF = &Table{Needs: niNeeds, Load: func(f Fetch) ([]Row, error) {
	vrfs, err := f("ip/vrf")
	if err != nil {
		return nil, err
	}
	out := []Row{{"ni": "default", "type": "DEFAULT_INSTANCE"}}
	for _, v := range vrfs {
		name, _ := v["name"].(string)
		if name == "" || name == "main" {
			continue
		}
		r := Row{"ni": name, "type": "L3VRF", "comment": v["comment"], "interfaces": v["interfaces"]}
		out = append(out, r)
	}
	bridges, err := instanceBridges(f)
	if err != nil {
		return nil, err
	}
	for _, b := range bridges {
		out = append(out, Row{"ni": b["name"], "type": "L2VSI", "comment": b["comment"]})
	}
	return out, nil
}}

var tVRFIf = &Table{Needs: niNeeds, Load: func(f Fetch) ([]Row, error) {
	rows, err := tVRF.Load(f)
	if err != nil {
		return nil, err
	}
	ports, err := f("interface/bridge/port")
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		if r["type"] == "L2VSI" {
			for _, p := range ports {
				if str2(p, "bridge") == r["ni"] && str2(p, "interface") != "" {
					out = append(out, Row{"ni": r["ni"], "if": p["interface"]})
				}
			}
			continue
		}
		s, _ := r["interfaces"].(string)
		for _, i := range splitComma(s) {
			if i != "all" {
				out = append(out, Row{"ni": r["ni"], "if": i})
			}
		}
	}
	return out, nil
}}

// routeRows reads IPv4 and IPv6 routes, marking each with its family.
func routeRows(f Fetch) ([]Row, error) {
	var out []Row
	for _, fam := range []string{"ip", "ipv6"} {
		rows, err := f(fam + "/route")
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			c := copyRow(r)
			c["family"] = fam
			c["ni"] = niName(str2(r, "routing-table"))
			out = append(out, c)
		}
	}
	return out, nil
}

func str2(r Row, f string) string { s, _ := r[f].(string); return s }

// gateways splits a route's gateway into (address, interface) pairs.
// "192.0.2.1%vlan10" gives both; "ether1" gives only an interface.
func gateways(r Row) [][2]string {
	gw := str2(r, "immediate-gw")
	if gw == "" {
		gw = str2(r, "gateway")
	}
	var out [][2]string
	for _, g := range splitComma(gw) {
		addr, ifc, _ := strings.Cut(g, "%")
		if _, err := netip.ParseAddr(addr); err != nil {
			ifc, addr = addr, ""
		}
		out = append(out, [2]string{addr, ifc})
	}
	return out
}

func routeID(r Row) (uint64, bool) {
	id := strings.TrimPrefix(str2(r, ".id"), "*")
	n, err := strconv.ParseUint(id, 16, 64)
	if err != nil {
		return 0, false
	}
	if r["family"] == "ipv6" {
		n |= 1 << 48 // IPv4 and IPv6 route ids are separate in RouterOS
	}
	return n, true
}

// tStatic has one row per static route; a prefix with several static routes
// has several next-hops.
var tStatic = &Table{Needs: []string{"ip/route", "ipv6/route"}, Load: func(f Fetch) ([]Row, error) {
	rows, err := routeRows(f)
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		if s, _ := rosBool(r, "static"); !s {
			continue
		}
		if d, _ := rosBool(r, "dynamic"); d {
			continue
		}
		r["proto"] = "STATIC"
		r["nh-index"] = routeIndex(r)
		if _, rest, ok := parseMarker(str2(r, "comment")); ok {
			if rest == "" {
				delete(r, "comment")
			} else {
				r["comment"] = rest
			}
		}
		gws := gateways(r)
		_, blackhole := r["blackhole"]
		switch {
		case blackhole:
			r["nh"] = Identity{localRoute, "DROP"}
		case len(gws) > 0 && gws[0][0] != "":
			r["nh"] = gws[0][0]
			r["nh-if"] = gws[0][1]
		case len(gws) > 0:
			r["nh"] = Identity{localRoute, "LOCAL_LINK"}
			r["nh-if"] = gws[0][1]
		}
		out = append(out, r)
	}
	return out, nil
}}

func originProtocol(r Row) (any, bool) {
	for flag, id := range map[string]string{"bgp": "BGP", "static": "STATIC", "connect": "DIRECTLY_CONNECTED", "ospf": "OSPF", "rip": "RIP"} {
		if b, _ := rosBool(r, flag); b {
			return Identity{policyTypes, id}, true
		}
	}
	return nil, false
}

// tAFT has the active routes. Each route gets a next-hop group with the same
// id, holding one next hop per gateway.
var tAFT = &Table{Needs: []string{"ip/route", "ipv6/route"}, Load: func(f Fetch) ([]Row, error) {
	rows, err := routeRows(f)
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		if a, _ := rosBool(r, "active"); !a {
			continue
		}
		if _, ok := routeID(r); ok {
			out = append(out, r)
		}
	}
	return out, nil
}}

var tAFTHop = &Table{Needs: []string{"ip/route", "ipv6/route"}, Load: func(f Fetch) ([]Row, error) {
	rows, err := tAFT.Load(f)
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		id, _ := routeID(r)
		for i, g := range gateways(r) {
			out = append(out, Row{"ni": r["ni"], "nhg": id, "nh": id<<8 | uint64(i), "addr": g[0], "if": g[1]})
		}
	}
	return out, nil
}}

// tBGP joins BGP connections (configured peers) and sessions (live state).
// A peer with a session is listed by the session's remote address; a
// connection with a single remote address and no session is IDLE.
var tBGP = &Table{Needs: []string{"routing/bgp/connection", "routing/bgp/session"}, Load: func(f Fetch) ([]Row, error) {
	conns, err := f("routing/bgp/connection")
	if err != nil {
		return nil, err
	}
	sess, err := f("routing/bgp/session")
	if err != nil {
		return nil, err
	}
	byName := map[string]Row{}
	for _, c := range conns {
		byName[str2(c, "name")] = c
	}
	seen := map[string]bool{}
	var out []Row
	for _, s := range sess {
		addr := strings.TrimSuffix(str2(s, "remote.address"), "/32")
		if addr == "" || seen[addr] {
			continue
		}
		seen[addr] = true
		name := str2(s, "name")
		conn := byName[name]
		if conn == nil {
			if i := strings.LastIndex(name, "-"); i > 0 {
				conn = byName[name[:i]]
			}
		}
		r := Row{"addr": addr, "peer-as": s["remote.as"], "local-as": s["local.as"], "local-addr": s["local.address"],
			"router-id": s["local.id"], "prefixes": s["prefix-count"], "afi-safi": afiSafi(s), "uptime": s["uptime"], "ni": "default", "enabled": "true"}
		if e, _ := rosBool(s, "established"); e {
			r["state"] = "ESTABLISHED"
		} else {
			r["state"] = "ACTIVE"
		}
		if conn != nil {
			r["description"] = conn["comment"]
			r["ni"] = niName(str2(conn, "routing-table"))
			if in, _ := rosBool(conn, "inactive"); in {
				r["enabled"] = "false"
			}
		}
		out = append(out, r)
	}
	for _, c := range conns {
		addr := strings.TrimSuffix(str2(c, "remote.address"), "/32")
		if _, err := netip.ParseAddr(addr); err != nil || seen[addr] {
			continue
		}
		seen[addr] = true
		enabled := "true"
		if in, _ := rosBool(c, "inactive"); in {
			enabled = "false"
		}
		if d, _ := rosBool(c, "disabled"); d {
			enabled = "false"
		}
		out = append(out, Row{"addr": addr, "peer-as": c["remote.as"], "local-as": c["as"], "state": "IDLE",
			"description": c["comment"], "ni": niName(str2(c, "routing-table")), "enabled": enabled})
	}
	return out, nil
}}

// afiSafi names the one address family a session carries. A session's family
// is what both ends announce. Only exactly "ip" and exactly "ipv6" map to an
// OpenConfig name; anything else (both families, vpnv4, l2vpn, nothing
// announced) gets no name, because a wrong one is worse than none.
func afiSafi(s Row) string {
	remote := map[string]bool{}
	for _, a := range splitComma(str2(s, "remote.afi")) {
		remote[a] = true
	}
	var both []string
	for _, a := range splitComma(str2(s, "local.afi")) {
		if remote[a] {
			both = append(both, a)
		}
	}
	if len(both) != 1 {
		return ""
	}
	switch both[0] {
	case "ip":
		return "IPV4_UNICAST"
	case "ipv6":
		return "IPV6_UNICAST"
	}
	return ""
}

// tBGPAFI has the sessions that have an address family name.
var tBGPAFI = &Table{Needs: tBGP.Needs, Load: func(f Fetch) ([]Row, error) {
	rows, err := tBGP.Load(f)
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		if str2(r, "afi-safi") != "" {
			out = append(out, r)
		}
	}
	return out, nil
}}

// tBGPGlobal has one row per network instance with BGP peers.
var tBGPGlobal = &Table{Needs: tBGP.Needs, Load: func(f Fetch) ([]Row, error) {
	rows, err := tBGP.Load(f)
	if err != nil {
		return nil, err
	}
	by := map[string]Row{}
	var out []Row
	for _, r := range rows {
		ni := str2(r, "ni")
		g := by[ni]
		if g == nil {
			g = Row{"ni": ni}
			by[ni] = g
			out = append(out, g)
		}
		if g["as"] == nil && r["local-as"] != nil {
			g["as"] = r["local-as"]
		}
		if g["router-id"] == nil && r["router-id"] != nil {
			g["router-id"] = r["router-id"]
		}
	}
	return out, nil
}}

// tProtocols lists STATIC and BGP in each instance that uses them.
var tProtocols = &Table{Needs: []string{"ip/route", "ipv6/route", "routing/bgp/connection", "routing/bgp/session"}, Load: func(f Fetch) ([]Row, error) {
	seen := map[string]bool{}
	var out []Row
	addp := func(ni, p string) {
		if !seen[ni+"/"+p] {
			seen[ni+"/"+p] = true
			out = append(out, Row{"ni": ni, "proto": p})
		}
	}
	st, err := tStatic.Load(f)
	if err != nil {
		return nil, err
	}
	for _, r := range st {
		addp(str2(r, "ni"), "STATIC")
	}
	b, err := tBGP.Load(f)
	if err != nil {
		return nil, err
	}
	for _, r := range b {
		addp(str2(r, "ni"), "BGP")
	}
	return out, nil
}}

func (m *Model) addNetworkInstances() {
	niKey := keyFns{"network-instance.name": keyField("ni")}
	const ni = "/network-instances/network-instance[name]"
	m.both(ni, "name", tVRF, niKey, String, str("ni"))
	m.both(ni, "type", tVRF, niKey, String, str("type"), withIdentity(niTypes))
	m.both(ni, "description", tVRF, niKey, String, str("comment"))
	ifKey := keyFns{"network-instance.name": keyField("ni"), "interface.id": keyField("if")}
	m.both(ni+"/interfaces/interface[id]", "id", tVRFIf, ifKey, String, str("if"))
	m.both(ni+"/interfaces/interface[id]", "interface", tVRFIf, ifKey, String, str("if"))

	protoKey := func(extra keyFns) keyFns {
		k := keyFns{
			"network-instance.name": keyField("ni"),
			"protocol.identifier":   keyField("proto"),
			"protocol.name":         keyField("proto"),
		}
		for n, f := range extra {
			k[n] = f
		}
		return k
	}
	const proto = ni + "/protocols/protocol[identifier,name]"
	pk := protoKey(nil)
	m.both(proto, "identifier", tProtocols, pk, String, str("proto"), withIdentity(policyTypes))
	m.both(proto, "name", tProtocols, pk, String, str("proto"))
	m.both(proto, "enabled", tProtocols, pk, Bool, constant(true))

	// Static routes.
	sk := protoKey(keyFns{"static.prefix": keyField("dst-address"), "next-hop.index": keyField("nh-index")})
	const static = proto + "/static-routes/static[prefix]"
	m.both(static, "prefix", tStatic, sk, String, str("dst-address"))
	m.both(static, "description", tStatic, sk, String, str("comment"), planned(planRouteDescription))
	const nh = static + "/next-hops/next-hop[index]"
	m.both(nh, "index", tStatic, sk, String, str("nh-index"), planned(planHop("index")))
	m.both(nh, "next-hop", tStatic, sk, String, func(r Row) (any, bool) { v, ok := r["nh"]; return v, ok }, planned(planHop("next-hop")))
	m.both(nh, "preference", tStatic, sk, Uint32, uintField("distance"), planned(planHop("preference")))
	m.both(nh+"/interface-ref", "interface", tStatic, sk, String, str("nh-if"), planned(planHop("interface")))
	m.addEntry(nh, sk, delNextHop)
	m.addEntry(static, sk, delStatic)
	// BGP, read-only.
	gk := protoKey(nil)
	const bgp = proto + "/bgp"
	m.add(bgp+"/global/state/as", tBGPGlobal, withBGP(gk), Uint32, uintField("as"))
	m.add(bgp+"/global/state/router-id", tBGPGlobal, withBGP(gk), String, str("router-id"))
	nk := withBGP(protoKey(keyFns{"neighbor.neighbor-address": keyField("addr")}))
	const nb = bgp + "/neighbors/neighbor[neighbor-address]"
	m.add(nb+"/state/neighbor-address", tBGP, nk, String, str("addr"))
	m.add(nb+"/state/peer-as", tBGP, nk, Uint32, uintField("peer-as"))
	m.add(nb+"/state/peer-type", tBGP, nk, String, func(r Row) (any, bool) {
		p, l := str2(r, "peer-as"), str2(r, "local-as")
		if p == "" || l == "" {
			return nil, false
		}
		if p == l {
			return "INTERNAL", true
		}
		return "EXTERNAL", true
	})
	m.add(nb+"/state/description", tBGP, nk, String, str("description"))
	m.add(nb+"/state/enabled", tBGP, nk, Bool, boolField("enabled"))
	m.add(nb+"/state/session-state", tBGP, nk, String, str("state"))
	m.add(nb+"/state/last-established", tBGP, nk, Uint64, func(r Row) (any, bool) {
		if r["state"] != "ESTABLISHED" {
			return nil, false
		}
		d, err := parseDuration(str2(r, "uptime"))
		if err != nil {
			return nil, false
		}
		return uint64(m.Now().Add(-d).Truncate(time.Second).UnixNano()), true
	})
	m.add(nb+"/transport/state/local-address", tBGP, nk, String, str("local-addr"))
	ak := withBGP(protoKey(keyFns{"neighbor.neighbor-address": keyField("addr"), "afi-safi.afi-safi-name": keyField("afi-safi")}))
	const af = nb + "/afi-safis/afi-safi[afi-safi-name]/state"
	m.add(af+"/afi-safi-name", tBGPAFI, ak, String, str("afi-safi"), withIdentity(bgpTypes))
	m.add(af+"/prefixes/received", tBGPAFI, ak, Uint32, func(r Row) (any, bool) {
		if r["state"] != "ESTABLISHED" {
			return nil, false
		}
		return uintField("prefixes")(r)
	})

	// Forwarding table: active routes, simplified to one next-hop group per route.
	for _, fam := range []struct{ family, list, entry string }{{"ip", "ipv4-unicast", "ipv4-entry"}, {"ipv6", "ipv6-unicast", "ipv6-entry"}} {
		fam := fam
		t := &Table{Needs: tAFT.Needs, Load: func(f Fetch) ([]Row, error) {
			rows, err := tAFT.Load(f)
			if err != nil {
				return nil, err
			}
			var out []Row
			for _, r := range rows {
				if r["family"] == fam.family {
					out = append(out, r)
				}
			}
			return out, nil
		}}
		ek := keyFns{"network-instance.name": keyField("ni"), fam.entry + ".prefix": keyField("dst-address")}
		e := ni + "/afts/" + fam.list + "/" + fam.entry + "[prefix]/state/"
		m.add(e+"prefix", t, ek, String, str("dst-address"))
		m.add(e+"origin-protocol", t, ek, String, originProtocol)
		m.add(e+"next-hop-group", t, ek, Uint64, func(r Row) (any, bool) { id, ok := routeID(r); return id, ok })
	}
	gkey := keyFns{"network-instance.name": keyField("ni"), "next-hop-group.id": uintKey("nhg"), "next-hop.index": uintKey("nh")}
	const g = ni + "/afts/next-hop-groups/next-hop-group[id]"
	m.add(g+"/state/id", tAFTHop, gkey, Uint64, func(r Row) (any, bool) { return r["nhg"], true })
	m.add(g+"/next-hops/next-hop[index]/state/index", tAFTHop, gkey, Uint64, func(r Row) (any, bool) { return r["nh"], true })
	hk := keyFns{"network-instance.name": keyField("ni"), "next-hop.index": uintKey("nh")}
	const h = ni + "/afts/next-hops/next-hop[index]"
	m.add(h+"/state/index", tAFTHop, hk, Uint64, func(r Row) (any, bool) { return r["nh"], true })
	m.add(h+"/state/ip-address", tAFTHop, hk, String, str("addr"))
	m.add(h+"/interface-ref/state/interface", tAFTHop, hk, String, str("if"))
}

// withBGP pins the protocol keys to BGP.
func withBGP(k keyFns) keyFns {
	out := keyFns{}
	for n, f := range k {
		out[n] = f
	}
	out["protocol.identifier"] = keyConst("BGP")
	out["protocol.name"] = keyConst("BGP")
	return out
}

func uintKey(field string) func(Row) (string, bool) {
	return func(r Row) (string, bool) {
		n, ok := r[field].(uint64)
		return strconv.FormatUint(n, 10), ok
	}
}
