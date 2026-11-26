package model

import (
	"strconv"
	"strings"
)

const stpTypes = "openconfig-spanning-tree-types"

var stpNeeds = []string{"interface/bridge", "interface/bridge/port"}

// stpBridges are the enabled bridges that run RSTP, and the protocols named
// by every enabled bridge's protocol-mode.
func stpBridges(f Fetch) (rstp []Row, protocols []string, err error) {
	bridges, err := f("interface/bridge")
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, b := range bridges {
		if off, _ := rosBool(b, "disabled"); off {
			continue
		}
		switch mode := str2(b, "protocol-mode"); mode {
		case "rstp":
			rstp = append(rstp, b)
			if !seen["RSTP"] {
				seen["RSTP"] = true
				protocols = append(protocols, "RSTP")
			}
		case "mstp":
			if !seen["MSTP"] {
				seen["MSTP"] = true
				protocols = append(protocols, "MSTP")
			}
		}
	}
	return rstp, protocols, nil
}

var tSTPGlobal = &Table{Needs: stpNeeds, Load: func(f Fetch) ([]Row, error) {
	_, protocols, err := stpBridges(f)
	if err != nil || len(protocols) == 0 {
		return nil, err
	}
	return []Row{{"protocols": protocols}}, nil
}}

// bridgeID splits "0x8000.AA:BB:CC:DD:EE:FF" into priority and address.
func bridgeID(s string) (uint64, string, bool) {
	prio, addr, ok := strings.Cut(s, ".")
	n, err := strconv.ParseUint(strings.TrimPrefix(prio, "0x"), 16, 32)
	return n, addr, ok && err == nil && addr != ""
}

// portID splits "0x80.2" into priority (hex) and port number (decimal).
func portID(s string) (uint64, uint64, bool) {
	prio, num, ok := strings.Cut(s, ".")
	p, err1 := strconv.ParseUint(strings.TrimPrefix(prio, "0x"), 16, 32)
	n, err2 := strconv.ParseUint(num, 10, 32)
	return p, n, ok && err1 == nil && err2 == nil
}

func hexField(s string) (uint64, bool) {
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 32)
	return n, err == nil
}

func secondsField(s string) (uint64, bool) {
	n, err := strconv.ParseUint(strings.TrimSuffix(s, "s"), 10, 32)
	return n, err == nil
}

// tSTPBridge has one row when exactly one enabled bridge runs RSTP. OpenConfig
// has one RSTP tree for the device, so with several bridges the bridge-level
// leaves would be a guess.
var tSTPBridge = &Table{Needs: stpNeeds, Load: func(f Fetch) ([]Row, error) {
	rstp, _, err := stpBridges(f)
	if err != nil || len(rstp) != 1 {
		return nil, err
	}
	b := rstp[0]
	r := Row{}
	if n, ok := hexField(str2(b, "priority")); ok {
		r["priority"] = n
	}
	if n, ok := secondsField(str2(b, "max-message-age")); ok {
		r["max-age"] = n
	}
	if n, ok := secondsField(str2(b, "forward-delay")); ok {
		r["forward-delay"] = n
	}
	if n, err := strconv.ParseUint(str2(b, "transmit-hold-count"), 10, 32); err == nil {
		r["hold-count"] = n
	}
	id := str2(b, ".id")
	if id == "" {
		return []Row{r}, nil
	}
	mon, err := f(monitorResource("interface/bridge", id))
	if err != nil {
		return nil, err
	}
	if len(mon) == 1 {
		if _, addr, ok := bridgeID(str2(mon[0], "bridge-id")); ok {
			r["address"] = addr
		}
		if p, addr, ok := bridgeID(str2(mon[0], "root-bridge-id")); ok {
			r["root-priority"], r["root-address"] = p, addr
		}
		if n, err := strconv.ParseUint(str2(mon[0], "root-path-cost"), 10, 32); err == nil {
			r["root-cost"] = n
		}
		if root := str2(mon[0], "root-port"); root != "" && root != "none" {
			ports, err := f("interface/bridge/port")
			if err != nil {
				return nil, err
			}
			for _, p := range ports {
				if str2(p, "interface") == root && str2(p, "bridge") == str2(b, "name") {
					if _, n, ok := portID(str2(p, "port-id")); ok {
						r["root-port"] = n
					}
				}
			}
		}
	}
	return []Row{r}, nil
}}

var stpRoles = map[string]string{"root-port": "ROOT", "designated-port": "DESIGNATED", "alternate-port": "ALTERNATE", "backup-port": "BACKUP"}

// tSTPPort has the ports of enabled RSTP bridges. The port list of RouterOS
// already carries the state the monitor prints.
var tSTPPort = &Table{Needs: stpNeeds, Load: func(f Fetch) ([]Row, error) {
	rstp, _, err := stpBridges(f)
	if err != nil {
		return nil, err
	}
	on := map[string]bool{}
	for _, b := range rstp {
		on[str2(b, "name")] = true
	}
	ports, err := f("interface/bridge/port")
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, p := range ports {
		name := str2(p, "interface")
		if name == "" || !on[str2(p, "bridge")] {
			continue
		}
		r := Row{"name": name}
		cost := str2(p, "actual-path-cost")
		if cost == "" {
			cost = str2(p, "path-cost")
		}
		if n, err := strconv.ParseUint(cost, 10, 32); err == nil {
			r["cost"] = n
		}
		if n, ok := hexField(str2(p, "priority")); ok {
			r["priority"] = n
		}
		if _, n, ok := portID(str2(p, "port-id")); ok {
			r["num"] = n
		}
		if role, ok := stpRoles[str2(p, "role")]; ok {
			r["role"] = role
		}
		status := str2(p, "status")
		fwd, _ := rosBool(p, "forwarding")
		learn, _ := rosBool(p, "learning")
		if off, _ := rosBool(p, "disabled"); off {
			status = "disabled"
		}
		switch {
		case status == "disabled" || status == "inactive":
			r["state"] = "DISABLED"
		case fwd:
			r["state"] = "FORWARDING"
		case learn:
			r["state"] = "LEARNING"
		default:
			r["state"] = "BLOCKING"
		}
		if p, addr, ok := bridgeID(str2(p, "designated-bridge-id")); ok {
			r["dbridge-priority"], r["dbridge-address"] = p, addr
		}
		if n, err := strconv.ParseUint(str2(p, "designated-cost"), 10, 32); err == nil {
			r["dcost"] = n
		}
		if prio, n, ok := portID(str2(p, "designated-port-id")); ok {
			r["dport-priority"], r["dport-num"] = prio, n
		}
		for field, dst := range map[string]string{"forward-transitions": "fwd-transitions", "tx-bpdu": "bpdu-sent", "rx-bpdu": "bpdu-received"} {
			if n, err := strconv.ParseUint(str2(p, field), 10, 64); err == nil {
				r[dst] = n
			}
		}
		out = append(out, r)
	}
	return out, nil
}}

func (m *Model) addSTP() {
	none := keyFns{}
	m.add("/stp/global/state/enabled-protocol", tSTPGlobal, none, LeafList, func(r Row) (any, bool) {
		l, ok := r["protocols"].([]string)
		return l, ok
	}, withIdentity(stpTypes))

	const br = "/stp/rstp/state/"
	for leaf, f := range map[string]struct {
		field string
		kind  Kind
	}{
		"bridge-priority": {"priority", Uint32}, "max-age": {"max-age", Uint32}, "forwarding-delay": {"forward-delay", Uint32},
		"hold-count": {"hold-count", Uint32}, "bridge-address": {"address", String},
		"designated-root-priority": {"root-priority", Uint32}, "designated-root-address": {"root-address", String},
		"root-port": {"root-port", Uint32}, "root-cost": {"root-cost", Uint32},
	} {
		get := uintValue(f.field)
		if f.kind == String {
			get = str(f.field)
		}
		m.add(br+leaf, tSTPBridge, none, f.kind, get)
	}

	pk := keyFns{"interface.name": keyField("name")}
	const port = "/stp/rstp/interfaces/interface[name]/state/"
	m.add(port+"name", tSTPPort, pk, String, str("name"))
	for leaf, f := range map[string]struct {
		field string
		kind  Kind
	}{
		"cost": {"cost", Uint32}, "port-priority": {"priority", Uint32}, "port-num": {"num", Uint32},
		"designated-cost": {"dcost", Uint32}, "designated-bridge-priority": {"dbridge-priority", Uint32},
		"designated-port-priority": {"dport-priority", Uint32}, "designated-port-num": {"dport-num", Uint32},
		"forward-transisitions": {"fwd-transitions", Uint64}, "counters/bpdu-sent": {"bpdu-sent", Uint64},
		"counters/bpdu-received": {"bpdu-received", Uint64},
	} {
		m.add(port+leaf, tSTPPort, pk, f.kind, uintValue(f.field))
	}
	m.add(port+"designated-bridge-address", tSTPPort, pk, String, str("dbridge-address"))
	m.add(port+"role", tSTPPort, pk, String, str("role"), withIdentity(stpTypes))
	m.add(port+"port-state", tSTPPort, pk, String, str("state"), withIdentity(stpTypes))
}
