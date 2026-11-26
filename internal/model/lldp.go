package model

import "strings"

// tNeighbor is /ip/neighbor, which holds what RouterOS learned by MNDP, LLDP
// and CDP. OpenConfig has only an LLDP model, so every neighbour appears
// under /lldp whichever protocol found it.
var tNeighbor = &Table{Resource: "ip/neighbor"}

var tNeighborAddr = &Table{Resource: "ip/neighbor", Expand: func(r Row) []Row {
	var out []Row
	for _, f := range []string{"address4", "address6"} {
		if a, _ := r[f].(string); a != "" {
			c := copyRow(r)
			c["mgmt"] = a
			out = append(out, c)
		}
	}
	return out
}}

// nbrInterface is the local port. RouterOS can list the port and the bridge
// it belongs to; the first entry is the one the frame arrived on.
func nbrInterface(r Row) (string, bool) {
	s, _ := r["interface"].(string)
	l := splitComma(s)
	if len(l) == 0 {
		return "", false
	}
	return l[0], true
}

func nbrDescription(r Row) (any, bool) {
	if s, _ := r["system-description"].(string); s != "" {
		return s, true
	}
	var parts []string
	for _, f := range []string{"platform", "board", "version"} {
		if s, _ := r[f].(string); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " "), len(parts) > 0
}

func (m *Model) addLLDP() {
	keys := keyFns{
		"interface.name": nbrInterface,
		"neighbor.id":    keyField("mac-address"),
	}
	const n = "/lldp/interfaces/interface[name]/neighbors/neighbor[id]/state/"
	m.add(n+"id", tNeighbor, keys, String, str("mac-address"))
	m.add(n+"system-name", tNeighbor, keys, String, str("identity"))
	m.add(n+"system-description", tNeighbor, keys, String, nbrDescription)
	m.add(n+"chassis-id", tNeighbor, keys, String, str("mac-address"))
	m.add(n+"chassis-id-type", tNeighbor, keys, String, constant("MAC_ADDRESS"))
	m.add(n+"port-id", tNeighbor, keys, String, str("interface-name"))
	m.add(n+"port-id-type", tNeighbor, keys, String, func(r Row) (any, bool) {
		_, ok := r["interface-name"].(string)
		return "INTERFACE_NAME", ok
	})
	m.add(n+"age", tNeighbor, keys, Uint64, func(r Row) (any, bool) {
		s, _ := r["age"].(string)
		d, err := parseDuration(s)
		return uint64(d.Seconds()), err == nil
	})
	m.add("/lldp/interfaces/interface[name]/state/name", tNeighbor, keyFns{"interface.name": nbrInterface}, String,
		func(r Row) (any, bool) { v, ok := nbrInterface(r); return v, ok })

	ak := keyFns{
		"interface.name":       nbrInterface,
		"neighbor.id":          keyField("mac-address"),
		"mgmt-address.address": keyField("mgmt"),
	}
	m.add("/lldp/interfaces/interface[name]/neighbors/neighbor[id]/mgmt-addresses/mgmt-address[address]/state/address",
		tNeighborAddr, ak, String, str("mgmt"))
}
