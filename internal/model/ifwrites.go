package model

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

// Address and VLAN interface writes. An address has two leaves (ip and
// prefix-length) and a VLAN interface four (name, type, vlan, parent), each
// arriving as its own update, so both are collected with view.build and
// created once by finish.

// ipFamily describes the two address resources.
type ipFamily struct {
	proto, res string
	bits       int
}

var (
	fam4 = ipFamily{"ipv4", "ip/address", 32}
	fam6 = ipFamily{"ipv6", "ipv6/address", 128}
)

func (f ipFamily) parse(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Is4In6() || (f.bits == 32) != a.Is4() || a.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("%q is not an %s address", s, f.proto)
	}
	return a, nil
}

// addrKeys checks the list keys shared by the address leaves and the entry delete.
func (f ipFamily) addrKeys(k Keys) (ifc string, a netip.Addr, err error) {
	if k.Get("index") != "0" {
		return "", a, fmt.Errorf("RouterOS has no sub-interfaces: the subinterface index must be 0")
	}
	a, err = f.parse(k.Get("ip"))
	return k.Get("name"), a, err
}

// planAddr plans one leaf of an address: field is "ip" or "len".
func (f ipFamily) planAddr(field string) func(*view, Keys, any) error {
	return func(v *view, k Keys, val any) error {
		ifc, a, err := f.addrKeys(k)
		if err != nil {
			return err
		}
		fields := v.build("addr:"+f.proto+":"+ifc+":"+a.String(), func(fl map[string]any) error { return f.commitAddr(v, ifc, a, fl) })
		switch field {
		case "ip":
			got, err := f.parse(val.(string))
			if err != nil {
				return err
			}
			if got != a {
				return fmt.Errorf("the ip leaf must equal the list key")
			}
			fields["ip"] = true
		case "len":
			n := val.(uint64)
			if n < 1 || n > uint64(f.bits) {
				return fmt.Errorf("the prefix length must be between 1 and %d", f.bits)
			}
			fields["len"] = n
		}
		return nil
	}
}

func (f ipFamily) commitAddr(v *view, ifc string, a netip.Addr, fl map[string]any) error {
	what := fmt.Sprintf("address %s on %s", a, ifc)
	names, err := v.interfaceNames()
	if err != nil {
		return err
	}
	if _, ok := names[ifc]; !ok {
		return fmt.Errorf("%s: the interface does not exist", what)
	}
	cur, err := f.find(v, ifc, a)
	if err != nil {
		return err
	}
	n, hasLen := fl["len"].(uint64)
	if cur != nil {
		if d, _ := rosBool(cur, "dynamic"); d {
			return fmt.Errorf("%s is dynamic and cannot be changed", what)
		}
		_, plen, _ := strings.Cut(str2(cur, "address"), "/")
		if !hasLen || plen == strconv.FormatUint(n, 10) {
			return nil
		}
		old, _ := prefixOf(str2(cur, "address"))
		if err := v.refuseAddress(what, old, netip.PrefixFrom(a, int(n))); err != nil {
			return err
		}
		v.patch(f.res, str2(cur, ".id"), map[string]any{"address": fmt.Sprintf("%s/%d", a, n)})
		return nil
	}
	if !hasLen {
		return fmt.Errorf("%s: a new address needs the prefix-length leaf", what)
	}
	if err := v.refuseAddress(what, netip.PrefixFrom(a, int(n))); err != nil {
		return err
	}
	return v.create(f.res, map[string]any{"address": fmt.Sprintf("%s/%d", a, n), "interface": ifc})
}

// find returns the record of address a on interface ifc, or nil.
func (f ipFamily) find(v *view, ifc string, a netip.Addr) (Row, error) {
	rows, err := v.rows(f.res)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if got, ok := addressOf(str2(r, "address")); ok && got == a && str2(r, "interface") == ifc {
			return r, nil
		}
	}
	return nil, nil
}

// delAddr deletes an address. A missing one is not an error.
func (f ipFamily) delAddr(v *view, k Keys) error {
	if k.Get("index") != "0" {
		return nil // there is no such sub-interface, so no address on it
	}
	ifc, a, err := f.addrKeys(k)
	if err != nil {
		return err
	}
	cur, err := f.find(v, ifc, a)
	if err != nil || cur == nil {
		return err
	}
	what := fmt.Sprintf("address %s on %s", a, ifc)
	if d, _ := rosBool(cur, "dynamic"); d {
		return fmt.Errorf("%s is dynamic and cannot be deleted", what)
	}
	p, ok := prefixOf(str2(cur, "address"))
	if !ok {
		p = netip.PrefixFrom(a, a.BitLen())
	}
	if err := v.refuseAddress(what, p); err != nil {
		return err
	}
	return v.remove(f.res, str2(cur, ".id"))
}

func isL2VLAN(s string) bool { return stripModule(s) == "l2vlan" }

func checkIfName(s string) error {
	if s == "" || strings.ContainsAny(s, " \t\"/\\,") {
		return fmt.Errorf("%q is not a valid interface name", s)
	}
	return nil
}

// planVLAN plans one of the four leaves of a VLAN interface.
func planVLAN(field string) func(*view, Keys, any) error {
	return func(v *view, k Keys, val any) error {
		name := k.Get("name")
		if err := checkIfName(name); err != nil {
			return err
		}
		fields := v.buildAt(buildEarly, "vlan:"+name, func(fl map[string]any) error { return commitVLAN(v, name, fl) })
		switch field {
		case "name":
			if val.(string) != name {
				return fmt.Errorf("the name leaf must equal the list key")
			}
			fields["name"] = true
		default: // type, vlan, parent
			fields[field] = val
		}
		return nil
	}
}

func commitVLAN(v *view, name string, fl map[string]any) error {
	names, err := v.interfaceNames()
	if err != nil {
		return err
	}
	cur, exists := names[name]
	if exists {
		return checkExistingVLAN(v, name, cur, fl)
	}
	var missing []string
	for _, f := range []string{"name", "type", "vlan", "parent"} {
		if _, ok := fl[f]; !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("a new VLAN interface needs config/name, config/type, routed-vlan/config/vlan and routed-vlan/config/parent-interface; missing: %s", strings.Join(missing, ", "))
	}
	if t := fl["type"].(string); !isL2VLAN(t) {
		return fmt.Errorf("type %q is not supported for a new interface: only l2vlan can be created", t)
	}
	id := fl["vlan"].(uint64)
	if id < 1 || id > 4094 {
		return fmt.Errorf("the VLAN id must be between 1 and 4094")
	}
	parent := fl["parent"].(string)
	if parent == name {
		return fmt.Errorf("a VLAN interface cannot be its own parent")
	}
	if _, ok := names[parent]; !ok {
		return fmt.Errorf("the parent interface %q does not exist", parent)
	}
	return v.create("interface/vlan", map[string]any{"name": name, "vlan-id": strconv.FormatUint(id, 10), "interface": parent})
}

// checkExistingVLAN accepts a Set that repeats what the interface already is
// and refuses any other change.
func checkExistingVLAN(v *view, name string, cur Row, fl map[string]any) error {
	isVLAN := str2(cur, "type") == "vlan"
	if t, ok := fl["type"].(string); ok {
		if want, _ := ifType(cur); stripModule(t) != want {
			return fmt.Errorf("interface %s exists with another type", name)
		}
	}
	_, hasVLAN := fl["vlan"]
	_, hasParent := fl["parent"]
	if !hasVLAN && !hasParent {
		return nil
	}
	if !isVLAN {
		return fmt.Errorf("interface %s exists and is not a VLAN interface", name)
	}
	rows, err := v.rows("interface/vlan")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if str2(r, "name") != name {
			continue
		}
		if hasVLAN && strconv.FormatUint(fl["vlan"].(uint64), 10) != str2(r, "vlan-id") {
			return fmt.Errorf("interface %s exists with another VLAN id: delete it and create it again", name)
		}
		if hasParent && fl["parent"].(string) != str2(r, "interface") {
			return fmt.Errorf("interface %s exists with another parent: delete it and create it again", name)
		}
	}
	return nil
}

// delInterface deletes a VLAN interface. Any other type is refused.
func delInterface(v *view, k Keys) error {
	name := k.Get("name")
	names, err := v.interfaceNames()
	if err != nil {
		return err
	}
	cur, ok := names[name]
	if !ok {
		return nil
	}
	if str2(cur, "type") != "vlan" {
		return fmt.Errorf("only VLAN interfaces can be deleted, %s is not one", name)
	}
	var held []netip.Prefix
	for _, res := range []string{fam4.res, fam6.res} {
		rows, err := v.rows(res)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if p, ok := prefixOf(str2(r, "address")); ok && str2(r, "interface") == name {
				held = append(held, p)
			}
		}
	}
	if err := v.refuseAddress("interface "+name, held...); err != nil {
		return err
	}
	rows, err := v.rows("interface/vlan")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if str2(r, "name") == name {
			if err := v.remove("interface/vlan", str2(r, ".id")); err != nil {
				return err
			}
		}
	}
	return nil
}
