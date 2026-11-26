package model

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	tIdentity = &Table{Resource: "system/identity", Single: true}
	tResource = &Table{Resource: "system/resource", Single: true}
	tClock    = &Table{Resource: "system/clock", Single: true}
	tBoard    = &Table{Resource: "system/routerboard", Single: true}
	tNTP      = &Table{Resource: "system/ntp/client", Single: true}
	tNTPSrv   = &Table{Resource: "system/ntp/client", Expand: splitList("address", "servers")}
	tDNSSrv   = &Table{Resource: "ip/dns", Expand: splitList("address", "servers", "dynamic-servers")}
	tUser     = &Table{Resource: "user"}
)

var noKeys = map[string]func(Row) (string, bool){}

// splitList turns the comma-separated fields of one record into one record per entry.
func splitList(out string, fields ...string) func(Row) []Row {
	return func(r Row) []Row {
		var rows []Row
		for _, f := range fields {
			s, _ := r[f].(string)
			for _, v := range strings.Split(s, ",") {
				if v = strings.TrimSpace(v); v != "" {
					rows = append(rows, Row{out: v})
				}
			}
		}
		return rows
	}
}

var uptimePart = regexp.MustCompile(`(\d+)([wdhms])`)

// parseUptime reads a RouterOS duration such as "1w3d15h12m29s".
func parseUptime(s string) (time.Duration, error) {
	parts := uptimePart.FindAllStringSubmatch(s, -1)
	if len(parts) == 0 {
		return 0, fmt.Errorf("cannot read uptime %q", s)
	}
	unit := map[string]time.Duration{"w": 7 * 24 * time.Hour, "d": 24 * time.Hour, "h": time.Hour, "m": time.Minute, "s": time.Second}
	var d time.Duration
	for _, p := range parts {
		n, _ := strconv.Atoi(p[1])
		d += time.Duration(n) * unit[p[2]]
	}
	return d, nil
}

func firstWord(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		s, _ := r[field].(string)
		f := strings.Fields(s)
		if len(f) == 0 {
			return nil, false
		}
		return f[0], true
	}
}

func setString(field string) func(any) (map[string]any, error) {
	return func(v any) (map[string]any, error) {
		s, _ := v.(string)
		if s == "" {
			return nil, fmt.Errorf("the value must not be empty")
		}
		return map[string]any{field: s}, nil
	}
}

func setBoolYesNo(field string) func(any) (map[string]any, error) {
	return func(v any) (map[string]any, error) {
		return map[string]any{field: yesNo(v.(bool))}, nil
	}
}

func (m *Model) addSystem() {
	m.add("/system/config/hostname", tIdentity, noKeys, String, str("name"), writable(setString("name")))
	m.add("/system/state/hostname", tIdentity, noKeys, String, str("name"))

	m.add("/system/state/software-version", tResource, noKeys, String, firstWord("version"))
	m.add("/system/state/boot-time", tResource, noKeys, Uint64, func(r Row) (any, bool) {
		s, _ := r["uptime"].(string)
		d, err := parseUptime(s)
		if err != nil {
			return nil, false
		}
		return uint64(m.Now().Add(-d).Truncate(time.Second).UnixNano()), true
	})
	m.add("/system/state/current-datetime", tClock, noKeys, String, func(r Row) (any, bool) {
		d, _ := r["date"].(string)
		t, _ := r["time"].(string)
		off, _ := r["gmt-offset"].(string)
		if d == "" || t == "" {
			return nil, false
		}
		if off == "" {
			off = "Z"
		}
		return d + "T" + t + off, true
	})

	m.add("/system/clock/config/timezone-name", tClock, noKeys, String, str("time-zone-name"), writable(setString("time-zone-name")))
	m.add("/system/clock/state/timezone-name", tClock, noKeys, String, str("time-zone-name"))

	m.add("/system/memory/state/physical", tResource, noKeys, Uint64, uintField("total-memory"))

	cpu := map[string]func(Row) (string, bool){"index": keyConst("ALL")}
	m.add("/system/cpus/cpu[index]/state/index", tResource, cpu, String, constant("ALL"))
	m.add("/system/cpus/cpu[index]/state/total/instant", tResource, cpu, Uint32, uintField("cpu-load"))

	m.add("/system/ntp/config/enabled", tNTP, noKeys, Bool, boolField("enabled"), writable(setBoolYesNo("enabled")))
	m.add("/system/ntp/state/enabled", tNTP, noKeys, Bool, boolField("enabled"))
	ntp := map[string]func(Row) (string, bool){"address": keyField("address")}
	m.add("/system/ntp/servers/server[address]/config/address", tNTPSrv, ntp, String, str("address"))
	m.add("/system/ntp/servers/server[address]/state/address", tNTPSrv, ntp, String, str("address"))

	dns := map[string]func(Row) (string, bool){"address": keyField("address")}
	m.add("/system/dns/servers/server[address]/config/address", tDNSSrv, dns, String, str("address"))
	m.add("/system/dns/servers/server[address]/state/address", tDNSSrv, dns, String, str("address"))
	m.add("/system/dns/servers/server[address]/state/port", tDNSSrv, dns, Uint32, constant(uint64(53)))

	users := map[string]func(Row) (string, bool){"username": keyField("name")}
	for _, c := range []string{"config", "state"} {
		m.add("/system/aaa/authentication/users/user[username]/"+c+"/username", tUser, users, String, str("name"))
		m.add("/system/aaa/authentication/users/user[username]/"+c+"/role", tUser, users, String, str("group"))
	}

	chassis := map[string]func(Row) (string, bool){"name": keyConst("chassis")}
	m.add("/components/component[name]/state/name", tResource, chassis, String, constant("chassis"))
	m.add("/components/component[name]/state/type", tResource, chassis, String, constant("CHASSIS"), withIdentity("openconfig-platform-types"))
	m.add("/components/component[name]/state/description", tResource, chassis, String, str("board-name"))
	m.add("/components/component[name]/state/mfg-name", tResource, chassis, String, str("platform"))
	m.add("/components/component[name]/state/software-version", tResource, chassis, String, firstWord("version"))
	m.add("/components/component[name]/state/part-no", tBoard, chassis, String, str("model"))
	m.add("/components/component[name]/state/serial-no", tBoard, chassis, String, str("serial-number"))
}
