package model

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// instanceBridges lists the bridges that are network instances. A bridge named
// "default", or like a VRF, is left out: the VRF or the default instance keeps
// the name.
func instanceBridges(f Fetch) ([]Row, error) {
	vrfs, err := f("ip/vrf")
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{"default": true}
	for _, v := range vrfs {
		taken[str2(v, "name")] = true
	}
	bridges, err := f("interface/bridge")
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, b := range bridges {
		if name := str2(b, "name"); name != "" && !taken[name] {
			out = append(out, b)
		}
	}
	return out, nil
}

// vlanIDs expands "20-22,30" to single ids. Entries outside 1 to 4094 and
// entries that do not parse are dropped.
func vlanIDs(s string) []int {
	var out []int
	for _, part := range splitComma(s) {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		for id := max(a, 1); id <= min(b, 4094); id++ {
			out = append(out, id)
		}
	}
	return out
}

// vlanRanges writes sorted ids as "N" and "N..M" strings.
func vlanRanges(ids map[int]bool) []string {
	sorted := make([]int, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Ints(sorted)
	var out []string
	for i := 0; i < len(sorted); {
		j := i
		for j+1 < len(sorted) && sorted[j+1] == sorted[j]+1 {
			j++
		}
		if j == i {
			out = append(out, strconv.Itoa(sorted[i]))
		} else {
			out = append(out, fmt.Sprintf("%d..%d", sorted[i], sorted[j]))
		}
		i = j + 1
	}
	return out
}

// filteringBridges are the instance bridges that filter on VLANs. Without
// vlan-filtering RouterOS ignores VLAN tags when it forwards.
func filteringBridges(f Fetch) (map[string]bool, error) {
	bridges, err := instanceBridges(f)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, b := range bridges {
		if on, _ := rosBool(b, "vlan-filtering"); on {
			out[str2(b, "name")] = true
		}
	}
	return out, nil
}

var vlanNeeds = []string{"ip/vrf", "interface/bridge", "interface/bridge/vlan"}

// vlanEntries has the enabled VLAN table entries of filtering bridges.
func vlanEntries(f Fetch) ([]Row, error) {
	filtering, err := filteringBridges(f)
	if err != nil {
		return nil, err
	}
	rows, err := f("interface/bridge/vlan")
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		if off, _ := rosBool(r, "disabled"); !off && filtering[str2(r, "bridge")] {
			out = append(out, r)
		}
	}
	return out, nil
}

// memberFields are the entry fields that name ports. Dynamic membership shows
// in the current-* fields.
var memberFields = []string{"tagged", "untagged", "current-tagged", "current-untagged"}

// tVlanList has one row per VLAN id of each filtering bridge.
var tVlanList = &Table{Needs: vlanNeeds, Load: func(f Fetch) ([]Row, error) {
	entries, err := vlanEntries(f)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Row
	for _, e := range entries {
		for _, id := range vlanIDs(str2(e, "vlan-ids")) {
			k := str2(e, "bridge") + "/" + strconv.Itoa(id)
			if !seen[k] {
				seen[k] = true
				out = append(out, Row{"ni": e["bridge"], "vid": uint64(id), "status": "ACTIVE"})
			}
		}
	}
	return out, nil
}}

// tVlanMember has one row per port in each VLAN, tagged or not.
var tVlanMember = &Table{Needs: vlanNeeds, Load: func(f Fetch) ([]Row, error) {
	entries, err := vlanEntries(f)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Row
	for _, e := range entries {
		for _, id := range vlanIDs(str2(e, "vlan-ids")) {
			for _, field := range memberFields {
				for _, port := range splitComma(str2(e, field)) {
					k := fmt.Sprintf("%s/%d/%s", e["bridge"], id, port)
					if !seen[k] {
						seen[k] = true
						out = append(out, Row{"ni": e["bridge"], "vid": uint64(id), "if": port})
					}
				}
			}
		}
	}
	return out, nil
}}

// switchedPorts has one row per bridge port in a filtering bridge, with the
// OpenConfig VLAN mode of D14: tagged membership or tagged-only frames make a
// trunk, anything else an access port on its pvid. Only Ethernet ports and
// bonds are listed, the two interface types that have a switched-vlan tree.
func switchedPorts(f Fetch, ifTypes ...string) ([]Row, error) {
	filtering, err := filteringBridges(f)
	if err != nil {
		return nil, err
	}
	entries, err := vlanEntries(f)
	if err != nil {
		return nil, err
	}
	ports, err := f("interface/bridge/port")
	if err != nil {
		return nil, err
	}
	ifaces, err := f("interface")
	if err != nil {
		return nil, err
	}
	types := map[string]string{}
	for _, i := range ifaces {
		types[str2(i, "name")] = str2(i, "type")
	}
	var out []Row
	for _, p := range ports {
		name, bridge := str2(p, "interface"), str2(p, "bridge")
		if !filtering[bridge] || !slices.Contains(ifTypes, types[name]) {
			continue
		}
		tagged, untagged := map[int]bool{}, map[int]bool{}
		for _, e := range entries {
			if str2(e, "bridge") != bridge {
				continue
			}
			for _, field := range memberFields {
				set := tagged
				if strings.HasSuffix(field, "untagged") {
					set = untagged
				}
				for _, port := range splitComma(str2(e, field)) {
					if port == name {
						for _, id := range vlanIDs(str2(e, "vlan-ids")) {
							set[id] = true
						}
					}
				}
			}
		}
		pvid, hasPVID := 0, false
		if n, err := strconv.Atoi(str2(p, "pvid")); err == nil && n >= 1 && n <= 4094 {
			pvid, hasPVID = n, true
		}
		taggedOnly := str2(p, "frame-types") == "admit-only-vlan-tagged"
		r := Row{"if": name}
		if len(tagged) > 0 || taggedOnly {
			r["mode"] = "TRUNK"
			if hasPVID && (untagged[pvid] || !taggedOnly) {
				r["native"] = uint64(pvid)
			}
			if len(tagged) > 0 {
				r["trunk"] = vlanRanges(tagged)
			}
		} else {
			r["mode"] = "ACCESS"
			if hasPVID {
				r["access"] = uint64(pvid)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

var switchedNeeds = []string{"ip/vrf", "interface/bridge", "interface/bridge/vlan", "interface/bridge/port", "interface"}

var (
	tSwitchedEth = &Table{Needs: switchedNeeds, Load: func(f Fetch) ([]Row, error) { return switchedPorts(f, "ether") }}
	tSwitchedAgg = &Table{Needs: switchedNeeds, Load: func(f Fetch) ([]Row, error) { return switchedPorts(f, "bond", "bonding") }}
)

func uintValue(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) { n, ok := r[field].(uint64); return n, ok }
}

func (m *Model) addVLANs() {
	// Bridge VLANs: read-only.
	vk := keyFns{"network-instance.name": keyField("ni"), "vlan.vlan-id": uintKey("vid"), "member.interface": keyField("if")}
	const vlan = "/network-instances/network-instance[name]/vlans/vlan[vlan-id]"
	m.add(vlan+"/state/vlan-id", tVlanList, vk, Uint32, uintValue("vid"))
	m.add(vlan+"/state/status", tVlanList, vk, String, str("status"))
	m.add(vlan+"/members/member[interface]/state/interface", tVlanMember, vk, String, str("if"))

	// Per-port VLAN mode: read-only.
	sk := keyFns{"interface.name": keyField("if")}
	for _, t := range []struct {
		container string
		table     *Table
	}{{"ethernet", tSwitchedEth}, {"aggregation", tSwitchedAgg}} {
		base := "/interfaces/interface[name]/" + t.container + "/switched-vlan/state/"
		m.add(base+"interface-mode", t.table, sk, String, str("mode"))
		m.add(base+"native-vlan", t.table, sk, Uint32, uintValue("native"))
		m.add(base+"access-vlan", t.table, sk, Uint32, uintValue("access"))
		m.add(base+"trunk-vlans", t.table, sk, LeafList, func(r Row) (any, bool) {
			l, ok := r["trunk"].([]string)
			return l, ok && len(l) > 0
		})
	}
}
