package model

import "strings"

// tEther is /interface/ethernet: physical ports only. The counters it has
// depend on the switch chip, so a counter is reported only when the port's
// record has it.
var tEther = &Table{Resource: "interface/ethernet"}

const ifEthernet = "openconfig-if-ethernet"

// portSpeed maps the speed part of a RouterOS rate ("1G-baseT-full",
// "2.5G-baseX", "10G-baseSR-LR") to an openconfig-if-ethernet ETHERNET_SPEED.
func portSpeed(rate string) (string, bool) {
	speed, _, _ := strings.Cut(rate, "-")
	m := map[string]string{
		"10M": "SPEED_10MB", "100M": "SPEED_100MB", "1G": "SPEED_1GB", "2.5G": "SPEED_2500MB",
		"5G": "SPEED_5GB", "10G": "SPEED_10GB", "25G": "SPEED_25GB", "40G": "SPEED_40GB",
		"50G": "SPEED_50GB", "100G": "SPEED_100GB", "200G": "SPEED_200GB", "400G": "SPEED_400GB",
	}
	v, ok := m[speed]
	return v, ok
}

// fixedRate is the configured rate, which RouterOS reports only when
// auto-negotiation is off.
func fixedRate(r Row) (string, bool) {
	if an, _ := rosBool(r, "auto-negotiation"); an {
		return "", false
	}
	s, ok := r["speed"].(string)
	return s, ok && s != ""
}

func unicast(dir string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		if v, ok := uintField(dir + "-unicast")(r); ok {
			return v, true
		}
		total, ok1 := uintField(dir + "-packet")(r)
		bc, ok2 := uintField(dir + "-broadcast")(r)
		mc, ok3 := uintField(dir + "-multicast")(r)
		if !ok1 || !ok2 || !ok3 {
			return nil, false
		}
		t, b, m := total.(uint64), bc.(uint64), mc.(uint64)
		if b+m > t {
			return nil, false
		}
		return t - b - m, true
	}
}

func (m *Model) addEthernet() {
	keys := keyFns{"name": keyField("name")}
	const base = "/interfaces/interface[name]"
	for _, c := range []string{"config", "state"} {
		eth := base + "/ethernet/" + c + "/"
		m.add(eth+"auto-negotiate", tEther, keys, Bool, boolField("auto-negotiation"))
		m.add(eth+"port-speed", tEther, keys, String, func(r Row) (any, bool) {
			rate, ok := fixedRate(r)
			if !ok {
				return nil, false
			}
			v, ok := portSpeed(rate)
			return v, ok
		}, withIdentity(ifEthernet))
		m.add(eth+"duplex-mode", tEther, keys, String, func(r Row) (any, bool) {
			rate, ok := fixedRate(r)
			if !ok {
				return nil, false
			}
			if strings.HasSuffix(rate, "-half") {
				return "HALF", true
			}
			return "FULL", true
		})
	}

	ctr := base + "/state/counters/"
	m.add(ctr+"in-unicast-pkts", tEther, keys, Uint64, unicast("rx"))
	m.add(ctr+"out-unicast-pkts", tEther, keys, Uint64, unicast("tx"))
	for leaf, field := range map[string]string{
		"in-broadcast-pkts": "rx-broadcast", "out-broadcast-pkts": "tx-broadcast",
		"in-multicast-pkts": "rx-multicast", "out-multicast-pkts": "tx-multicast",
		"in-fcs-errors": "rx-fcs-error",
	} {
		m.add(ctr+leaf, tEther, keys, Uint64, optCounter(field))
	}

	ec := base + "/ethernet/state/counters/"
	for leaf, field := range map[string]string{
		"in-crc-errors":        "rx-fcs-error",
		"in-fragment-frames":   "rx-fragment",
		"in-jabber-frames":     "rx-jabber",
		"in-oversize-frames":   "rx-too-long",
		"in-undersize-frames":  "rx-too-short",
		"in-mac-pause-frames":  "rx-pause",
		"out-mac-pause-frames": "tx-pause",
	} {
		m.add(ec+leaf, tEther, keys, Uint64, optCounter(field))
	}
}
