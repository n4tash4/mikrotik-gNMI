package model

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// Static route writes. OpenConfig keys a next hop by a client-chosen index,
// RouterOS numbers routes itself. The index is kept in the route's comment as
// a leading marker "[nh=<index>]", followed by the description if there is one.
// A route without the marker shows its RouterOS id as the index.

var indexRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// parseMarker reads a leading "[nh=<index>]" from a route comment.
func parseMarker(comment string) (idx, rest string, ok bool) {
	if !strings.HasPrefix(comment, "[nh=") {
		return "", "", false
	}
	end := strings.Index(comment, "]")
	if end < 0 || !indexRE.MatchString(comment[4:end]) {
		return "", "", false
	}
	return comment[4:end], strings.TrimSpace(comment[end+1:]), true
}

func marker(idx string) string { return "[nh=" + idx + "]" }

// routeScope is what a static route path names.
type routeScope struct {
	ni, table string
	prefix    netip.Prefix
	res       string
}

func staticScope(k Keys) (routeScope, error) {
	var s routeScope
	if stripModule(k["protocol.identifier"]) != "STATIC" || k["protocol.name"] != "STATIC" {
		return s, fmt.Errorf("static routes live under protocol STATIC with name STATIC")
	}
	s.ni = k["network-instance.name"]
	s.table = "main"
	if s.ni != "default" {
		s.table = s.ni
	}
	p, err := netip.ParsePrefix(k["static.prefix"])
	if err != nil || p.Addr().Zone() != "" {
		return s, fmt.Errorf("%q is not a prefix", k["static.prefix"])
	}
	if p != p.Masked() {
		return s, fmt.Errorf("%q has host bits set; use %s", p, p.Masked())
	}
	s.prefix = p
	s.res = "ip/route"
	if p.Addr().Is6() {
		s.res = "ipv6/route"
	}
	return s, nil
}

// checkTable requires a VRF other than the default to exist.
func (s routeScope) checkTable(v *view) error {
	if s.table == "main" {
		return nil
	}
	vrfs, err := v.rows("ip/vrf")
	if err != nil {
		return err
	}
	for _, r := range vrfs {
		if str2(r, "name") == s.table {
			return nil
		}
	}
	return fmt.Errorf("the network instance %q is not a VRF of this device", s.ni)
}

// routeIndex is the next-hop index a route has: its marker, or its id.
func routeIndex(r Row) string {
	if idx, _, ok := parseMarker(str2(r, "comment")); ok {
		return idx
	}
	return strings.TrimPrefix(str2(r, ".id"), "*")
}

// routes returns the static routes of the scope's prefix in the view.
func (s routeScope) routes(v *view) ([]Row, error) {
	rows, err := v.rows(s.res)
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		pending := strings.HasPrefix(str2(r, ".id"), pendingPrefix)
		if st, _ := rosBool(r, "static"); !st && !pending {
			continue
		}
		if d, _ := rosBool(r, "dynamic"); d {
			continue
		}
		if niName(str2(r, "routing-table")) != niName(s.table) {
			continue
		}
		if p, err := netip.ParsePrefix(str2(r, "dst-address")); err != nil || p != s.prefix {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// guardRoute refuses a change of a route that holds a protected address.
func (s routeScope) guardRoute(v *view, what string) error {
	if s.table != "main" {
		return nil
	}
	return v.refuseIfProtected(what, func(a netip.Addr) bool { return s.prefix.Contains(a) })
}

func (s routeScope) what(idx string) string {
	if idx == "" {
		return fmt.Sprintf("static routes for %s", s.prefix)
	}
	return fmt.Sprintf("static route %s [%s]", s.prefix, idx)
}

// hopOf reads the next hop of an existing route: "DROP", an address or "".
func hopOf(r Row) (nh, ifc string) {
	if b, present := r["blackhole"]; present && b != "false" && b != "no" {
		return "DROP", ""
	}
	gw := splitComma(str2(r, "gateway"))
	if len(gw) == 0 {
		return "", ""
	}
	addr, ifc, _ := strings.Cut(gw[0], "%")
	if a, err := netip.ParseAddr(addr); err == nil {
		return a.String(), ifc
	}
	return "", addr
}

func planHop(field string) func(*view, Keys, any) error {
	return func(v *view, k Keys, val any) error {
		sc, err := staticScope(k)
		if err != nil {
			return err
		}
		idx := k["next-hop.index"]
		if !indexRE.MatchString(idx) {
			return fmt.Errorf("the index %q must be 1 to 32 letters, digits, '-' or '_'", idx)
		}
		fields := v.build("route:"+sc.res+":"+sc.table+":"+sc.prefix.String()+":"+idx,
			func(fl map[string]any) error { return commitHop(v, sc, idx, fl) })
		switch field {
		case "index":
			if val.(string) != idx {
				return fmt.Errorf("the index leaf must equal the list key")
			}
		case "next-hop":
			s := bareValue(val.(string))
			if s == "DROP" {
				fields["next-hop"] = "DROP"
				break
			}
			a, err := netip.ParseAddr(s)
			if err != nil || a.Zone() != "" || a.Is4In6() || a.Is4() != sc.prefix.Addr().Is4() {
				return fmt.Errorf("%q is not DROP or an address of the same family as %s", s, sc.prefix)
			}
			fields["next-hop"] = a.String()
		case "preference":
			n := val.(uint64)
			if n < 1 || n > 255 {
				return fmt.Errorf("the preference must be between 1 and 255")
			}
			fields["preference"] = n
		case "interface":
			if err := checkIfName(val.(string)); err != nil {
				return err
			}
			fields["interface"] = val.(string)
		}
		return nil
	}
}

func commitHop(v *view, sc routeScope, idx string, fl map[string]any) error {
	what := sc.what(idx)
	if err := sc.checkTable(v); err != nil {
		return fmt.Errorf("%s: %v", what, err)
	}
	routes, err := sc.routes(v)
	if err != nil {
		return err
	}
	nh, hasNH := fl["next-hop"].(string)
	ifc, hasIf := fl["interface"].(string)
	pref, hasPref := fl["preference"].(uint64)
	for _, r := range routes {
		if routeIndex(r) != idx {
			continue
		}
		enh, eif := hopOf(r)
		epref := uint64(1)
		if n, err := strconv.ParseUint(str2(r, "distance"), 10, 64); err == nil {
			epref = n
		}
		if (hasNH && nh != enh) || (hasIf && ifc != eif) || (hasPref && pref != epref) {
			return fmt.Errorf("%s exists with other values: delete it and create it again", what)
		}
		return nil
	}
	if !hasNH && !hasIf {
		return fmt.Errorf("%s: a new next hop needs next-hop or interface-ref", what)
	}
	if nh == "DROP" && hasIf {
		return fmt.Errorf("%s: a DROP next hop has no interface", what)
	}
	if hasIf {
		names, err := v.interfaceNames()
		if err != nil {
			return err
		}
		if _, ok := names[ifc]; !ok {
			return fmt.Errorf("%s: the interface %q does not exist", what, ifc)
		}
	}
	if err := sc.guardRoute(v, what); err != nil {
		return err
	}
	f := map[string]any{"dst-address": sc.prefix.String(), "comment": marker(idx)}
	if sc.table != "main" {
		f["routing-table"] = sc.table
	}
	switch {
	case nh == "DROP":
		f["blackhole"] = "yes"
	case hasNH && hasIf:
		f["gateway"] = nh + "%" + ifc
	case hasNH:
		f["gateway"] = nh
	default:
		f["gateway"] = ifc
	}
	if hasPref {
		f["distance"] = strconv.FormatUint(pref, 10)
	}
	return v.create(sc.res, f)
}

// planRouteDescription sets the description of every static route of a prefix.
// It runs after the creates of the same Set, so it also covers new routes.
func planRouteDescription(v *view, k Keys, val any) error {
	sc, err := staticScope(k)
	if err != nil {
		return err
	}
	fields := v.buildAt(buildLate, "routedesc:"+sc.res+":"+sc.table+":"+sc.prefix.String(), func(fl map[string]any) error {
		desc := fl["desc"].(string)
		routes, err := sc.routes(v)
		if err != nil {
			return err
		}
		if len(routes) == 0 {
			return fmt.Errorf("%s: there is no static route to describe", sc.what(""))
		}
		for _, r := range routes {
			comment := desc
			if idx, _, ok := parseMarker(str2(r, "comment")); ok {
				comment = strings.TrimSpace(marker(idx) + " " + desc)
			} else if strings.HasPrefix(desc, "[nh=") {
				return fmt.Errorf("a description must not start with the index marker \"[nh=\"")
			}
			if comment != str2(r, "comment") {
				v.patch(sc.res, str2(r, ".id"), map[string]any{"comment": comment})
			}
		}
		return nil
	})
	fields["desc"] = val.(string)
	return nil
}

func delNextHop(v *view, k Keys) error {
	sc, err := staticScope(k)
	if err != nil {
		return err
	}
	idx := k["next-hop.index"]
	routes, err := sc.routes(v)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if routeIndex(r) == idx {
			if err := sc.guardRoute(v, sc.what(idx)); err != nil {
				return err
			}
			return v.remove(sc.res, str2(r, ".id"))
		}
	}
	return nil
}

func delStatic(v *view, k Keys) error {
	sc, err := staticScope(k)
	if err != nil {
		return err
	}
	routes, err := sc.routes(v)
	if err != nil || len(routes) == 0 {
		return err
	}
	if err := sc.guardRoute(v, sc.what("")); err != nil {
		return err
	}
	for _, r := range routes {
		if err := v.remove(sc.res, str2(r, ".id")); err != nil {
			return err
		}
	}
	return nil
}
