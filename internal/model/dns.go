package model

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// Static DNS. OpenConfig has one host-entry per hostname with lists of
// addresses and aliases. RouterOS has one record per address:
//
//	ipv4-address  A records     name=<hostname> address=<ip>
//	ipv6-address  AAAA records  name=<hostname> address=<ip>
//	alias         CNAME records name=<alias>    cname=<hostname>
//
// Disabled, regexp and other record types are left alone. Writing a leaf-list
// makes the records match it exactly: missing ones are added, extra ones
// removed.
const dnsRes = "ip/dns/static"

var tDNSHosts = &Table{Needs: []string{dnsRes}, Load: func(f Fetch) ([]Row, error) {
	rows, err := f(dnsRes)
	if err != nil {
		return nil, err
	}
	return groupHosts(rows), nil
}}

func dnsType(r Row) string {
	t, _ := r["type"].(string)
	if t == "" {
		return "A" // RouterOS leaves type out for A records on older versions
	}
	return t
}

func managed(r Row) bool {
	if d, _ := rosBool(r, "disabled"); d {
		return false
	}
	if d, _ := rosBool(r, "dynamic"); d {
		return false
	}
	_, re := r["regexp"]
	return !re
}

func groupHosts(rows []Row) []Row {
	by := map[string]Row{}
	var order []string
	host := func(h string) Row {
		if r, ok := by[h]; ok {
			return r
		}
		r := Row{"hostname": h}
		by[h] = r
		order = append(order, h)
		return r
	}
	add := func(r Row, k, v string) {
		l, _ := r[k].([]string)
		r[k] = append(l, v)
	}
	for _, r := range rows {
		if !managed(r) {
			continue
		}
		name, _ := r["name"].(string)
		switch dnsType(r) {
		case "A":
			add(host(name), "ipv4", str2(r, "address"))
		case "AAAA":
			add(host(name), "ipv6", str2(r, "address"))
		case "CNAME":
			if target := str2(r, "cname"); target != "" {
				add(host(target), "alias", name)
			}
		}
	}
	out := make([]Row, 0, len(order))
	for _, h := range order {
		if h != "" {
			out = append(out, by[h])
		}
	}
	return out
}

func listField(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		l, _ := r[field].([]string)
		return l, len(l) > 0
	}
}

// dnsRecords picks the managed records that a leaf-list of hostname covers.
func dnsRecords(rows []Row, kind, hostname string) []Row {
	var out []Row
	for _, r := range rows {
		if !managed(r) {
			continue
		}
		switch {
		case kind == "alias" && dnsType(r) == "CNAME" && str2(r, "cname") == hostname:
			out = append(out, r)
		case kind == "ipv4" && dnsType(r) == "A" && str2(r, "name") == hostname:
			out = append(out, r)
		case kind == "ipv6" && dnsType(r) == "AAAA" && str2(r, "name") == hostname:
			out = append(out, r)
		}
	}
	return out
}

func checkHostname(h string) error {
	if h == "" || strings.ContainsAny(h, " \t/\\\"") {
		return fmt.Errorf("%q is not a valid host name", h)
	}
	return nil
}

// setRecords makes the records of one kind for hostname match want.
func setRecords(v *view, kind, hostname string, want []string) error {
	if err := checkHostname(hostname); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, w := range want {
		switch kind {
		case "ipv4", "ipv6":
			a, err := netip.ParseAddr(w)
			if err != nil || (kind == "ipv4") != a.Is4() {
				return fmt.Errorf("%q is not an %s address", w, map[string]string{"ipv4": "IPv4", "ipv6": "IPv6"}[kind])
			}
		case "alias":
			if err := checkHostname(w); err != nil {
				return err
			}
		}
		if seen[w] {
			return fmt.Errorf("%q is listed twice", w)
		}
		seen[w] = true
	}
	rows, err := v.rows(dnsRes)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, r := range dnsRecords(rows, kind, hostname) {
		val := str2(r, "address")
		if kind == "alias" {
			val = str2(r, "name")
		}
		if seen[val] && !have[val] {
			have[val] = true
			continue
		}
		if err := v.remove(dnsRes, str2(r, ".id")); err != nil {
			return err
		}
	}
	sorted := append([]string(nil), want...)
	sort.Strings(sorted)
	for _, w := range sorted {
		if have[w] {
			continue
		}
		var fields map[string]any
		switch kind {
		case "ipv4":
			fields = map[string]any{"name": hostname, "type": "A", "address": w}
		case "ipv6":
			fields = map[string]any{"name": hostname, "type": "AAAA", "address": w}
		case "alias":
			fields = map[string]any{"name": w, "type": "CNAME", "cname": hostname}
		}
		if err := v.create(dnsRes, fields); err != nil {
			return err
		}
	}
	return nil
}

func (m *Model) addDNSHosts() {
	keys := keyFns{"hostname": keyField("hostname")}
	const he = "/system/dns/host-entries/host-entry[hostname]"
	m.add(he+"/config/hostname", tDNSHosts, keys, String, str("hostname"), planned(func(v *view, k Keys, val any) error {
		if val.(string) != k.Get("hostname") {
			return fmt.Errorf("the hostname leaf must equal the list key")
		}
		return nil
	}))
	m.add(he+"/state/hostname", tDNSHosts, keys, String, str("hostname"))
	for leaf, kind := range map[string]string{"ipv4-address": "ipv4", "ipv6-address": "ipv6", "alias": "alias"} {
		kind := kind
		m.add(he+"/config/"+leaf, tDNSHosts, keys, LeafList, listField(kind),
			planned(func(v *view, k Keys, val any) error { return setRecords(v, kind, k.Get("hostname"), val.([]string)) }),
			deletable(func(v *view, k Keys) error { return setRecords(v, kind, k.Get("hostname"), nil) }))
		m.add(he+"/state/"+leaf, tDNSHosts, keys, LeafList, listField(kind))
	}
	m.addEntry(he, keys, func(v *view, k Keys) error {
		for _, kind := range []string{"ipv4", "ipv6", "alias"} {
			if err := setRecords(v, kind, k.Get("hostname"), nil); err != nil {
				return err
			}
		}
		return nil
	})
}
