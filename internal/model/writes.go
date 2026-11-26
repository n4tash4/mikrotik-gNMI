package model

import (
	"fmt"
	"net/netip"
	"strings"
)

// Guards for writes (see README, "Safety guards"). The agent reaches a device
// at its target address, and the device sees the agent at a source address.
// A change that removes either one cuts the agent off, so it is refused while
// planning, before anything is sent.

// refuseIfProtected refuses a change when test is true for an address the
// agent must keep. what names the change in the error.
func (v *view) refuseIfProtected(what string, test func(netip.Addr) bool) error {
	addrs, err := v.c.protected()
	if err != nil {
		return fmt.Errorf("%s: %v", what, err)
	}
	for _, a := range addrs {
		if test(a) {
			return fmt.Errorf("%s: refused, it would cut the agent's path to the device (%s)", what, a)
		}
	}
	return nil
}

// refuseAddress refuses a change of an interface address p (ip/len) when the
// address is a protected one, or when its subnet holds one: the connected route
// of that subnet can be how the device reaches the agent or is reached.
func (v *view) refuseAddress(what string, prefixes ...netip.Prefix) error {
	return v.refuseIfProtected(what, func(a netip.Addr) bool {
		for _, p := range prefixes {
			if p.Addr() == a || p.Masked().Contains(a) {
				return true
			}
		}
		return false
	})
}

// interfaceNames lists the interfaces of the view, including VLAN interfaces
// created earlier in the same Set.
func (v *view) interfaceNames() (map[string]Row, error) {
	out := map[string]Row{}
	rows, err := v.rows("interface")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[str2(r, "name")] = r
	}
	vlans, err := v.rows("interface/vlan")
	if err != nil {
		return nil, err
	}
	for _, r := range vlans {
		if _, ok := out[str2(r, "name")]; !ok {
			out[str2(r, "name")] = Row{"name": r["name"], "type": "vlan"}
		}
	}
	return out, nil
}

// addressOf parses the address part of an "ip/len" field.
func addressOf(field string) (netip.Addr, bool) {
	ip, _, _ := strings.Cut(field, "/")
	a, err := netip.ParseAddr(ip)
	return a.Unmap(), err == nil
}

// prefixOf parses an "ip/len" field, keeping the host address.
func prefixOf(field string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(field); err == nil {
		return p, true
	}
	a, ok := addressOf(field)
	return netip.PrefixFrom(a, a.BitLen()), ok
}

// bareValue drops the module prefix of an identity value
// ("openconfig-local-routing:DROP" is "DROP"). An IPv6 address is not one.
func bareValue(s string) string {
	if _, err := netip.ParseAddr(s); err == nil {
		return s
	}
	return stripModule(s)
}
