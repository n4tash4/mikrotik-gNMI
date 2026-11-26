package model

import (
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

var (
	tIdentity = &Table{Resource: "system/identity", Single: true}
	tResource = &Table{Resource: "system/resource", Single: true}
	tCPU      = &Table{Resource: "system/resource/cpu"}
	tClock    = &Table{Resource: "system/clock", Single: true}
	tBoard    = &Table{Resource: "system/routerboard", Single: true}
	tNTP      = &Table{Resource: "system/ntp/client", Single: true}
	tNTPSrv   = &Table{Resource: "system/ntp/client", Expand: ntpServers}
	tDNSSrv   = &Table{Resource: "ip/dns", Expand: splitList("address", "servers", "dynamic-servers")}
	tUser     = &Table{Resource: "user"}
	tMounts   = &Table{Needs: []string{"system/resource", "disk"}, Load: loadMounts}
	tLogDest  = &Table{Needs: []string{"system/logging/action", "system/logging"}, Load: loadLogDest}
)

var noKeys = keyFns{}

// splitList turns the comma-separated fields of one record into one record per entry.
func splitList(out string, fields ...string) func(Row) []Row {
	return func(r Row) []Row {
		var rows []Row
		for _, f := range fields {
			s, _ := r[f].(string)
			for _, v := range splitComma(s) {
				rows = append(rows, Row{out: v})
			}
		}
		return rows
	}
}

// ntpServers gives one row per configured server. The server the clock is
// synchronised to also carries its stratum and the clock offset.
func ntpServers(r Row) []Row {
	s, _ := r["servers"].(string)
	synced, _ := r["synced-server"].(string)
	var rows []Row
	for _, v := range splitComma(s) {
		row := Row{"address": v}
		if v == synced && r["status"] == "synchronized" {
			row["stratum"] = r["synced-stratum"]
			row["offset"] = r["system-offset"]
		}
		rows = append(rows, row)
	}
	return rows
}

// parseUptime reads a RouterOS duration such as "1w3d15h12m29s".
func parseUptime(s string) (time.Duration, error) { return parseDuration(s) }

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

func sub(a, b string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		x, err1 := strconv.ParseUint(fmt.Sprint(r[a]), 10, 64)
		y, err2 := strconv.ParseUint(fmt.Sprint(r[b]), 10, 64)
		if err1 != nil || err2 != nil || y > x {
			return nil, false
		}
		return x - y, true
	}
}

// loadMounts gives the system flash and every mounted disk. Sizes are in
// megabytes (10^6 bytes), as openconfig-system defines them.
func loadMounts(f Fetch) ([]Row, error) {
	var out []Row
	res, err := f("system/resource")
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		out = append(out, Row{"name": "flash", "size": r["total-hdd-space"], "free": r["free-hdd-space"], "read-only": "false"})
	}
	disks, err := f("disk")
	if err != nil {
		return nil, err
	}
	for _, d := range disks {
		mp, _ := d["mount-point"].(string)
		if mp == "" || d["mounted"] != "true" {
			continue
		}
		out = append(out, Row{"name": mp, "size": d["size"], "free": d["free"], "read-only": d["mount-read-only"]})
	}
	return out, nil
}

func megabytes(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		n, err := strconv.ParseUint(fmt.Sprint(r[field]), 10, 64)
		if err != nil {
			return nil, false
		}
		return n / 1_000_000, true
	}
}

func usedMegabytes(r Row) (any, bool) {
	size, err1 := strconv.ParseUint(fmt.Sprint(r["size"]), 10, 64)
	free, err2 := strconv.ParseUint(fmt.Sprint(r["free"]), 10, 64)
	if err1 != nil || err2 != nil || free > size {
		return nil, false
	}
	return (size - free) / 1_000_000, true
}

// loadLogDest gives one row per remote syslog server that at least one enabled
// logging rule sends to.
func loadLogDest(f Fetch) ([]Row, error) {
	actions, err := f("system/logging/action")
	if err != nil {
		return nil, err
	}
	rules, err := f("system/logging")
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, r := range rules {
		if d, _ := rosBool(r, "disabled"); !d {
			if a, ok := r["action"].(string); ok {
				used[a] = true
			}
		}
	}
	var out []Row
	for _, a := range actions {
		host, _ := a["remote"].(string)
		name, _ := a["name"].(string)
		if a["target"] != "remote" || host == "" || host == "0.0.0.0" || !used[name] {
			continue
		}
		row := Row{"host": host, "port": a["remote-port"]}
		if src, _ := a["src-address"].(string); src != "" && src != "0.0.0.0" {
			row["source"] = src
		}
		out = append(out, row)
	}
	return out, nil
}

// serverList edits the comma-separated server list of a singleton: NTP
// servers or DNS servers. check validates an address that is added.
type serverList struct {
	res, field, what string
	dynamic          string // field with servers the device learned; they cannot be deleted
	check            func(string) error
}

func checkNTPServer(s string) error {
	if _, err := netip.ParseAddr(s); err == nil {
		return nil
	}
	if strings.ContainsAny(s, ", ") {
		return fmt.Errorf("%q is not a valid NTP server", s)
	}
	return checkHostname(s)
}

func checkDNSServer(s string) error {
	if _, err := netip.ParseAddr(s); err != nil {
		return fmt.Errorf("%q is not an IP address", s)
	}
	return nil
}

func (l serverList) row(v *view) (Row, error) {
	rows, err := v.rows(l.res)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("the device has no %s", l.what)
	}
	return rows[0], nil
}

func (l serverList) add(v *view, k Keys, val any) error {
	addr := k.Get("address")
	if s, _ := val.(string); s != addr {
		return fmt.Errorf("the address leaf must equal the list key")
	}
	if err := l.check(addr); err != nil {
		return err
	}
	row, err := l.row(v)
	if err != nil {
		return err
	}
	have := splitComma(str2(row, l.field))
	for _, h := range have {
		if h == addr {
			return nil
		}
	}
	v.setSingle(l.res, row, map[string]any{l.field: strings.Join(append(have, addr), ",")})
	return nil
}

func (l serverList) remove(v *view, k Keys) error {
	addr := k.Get("address")
	rows, err := v.rows(l.res)
	if err != nil || len(rows) == 0 {
		return err // nothing configured, so nothing to delete
	}
	row := rows[0]
	var kept []string
	found := false
	for _, h := range splitComma(str2(row, l.field)) {
		if h == addr {
			found = true
			continue
		}
		kept = append(kept, h)
	}
	if !found {
		for _, d := range splitComma(str2(row, l.dynamic)) {
			if l.dynamic != "" && d == addr {
				return fmt.Errorf("%s is a dynamic server learned by the device and cannot be deleted", addr)
			}
		}
		return nil
	}
	v.setSingle(l.res, row, map[string]any{l.field: strings.Join(kept, ",")})
	return nil
}

func (m *Model) addSystem() {
	m.add("/system/config/hostname", tIdentity, noKeys, String, str("name"), writable(setString("name")))
	m.add("/system/state/hostname", tIdentity, noKeys, String, str("name"))

	m.add("/system/state/software-version", tResource, noKeys, String, firstWord("version"))
	uptime := func(r Row) (time.Duration, bool) {
		s, _ := r["uptime"].(string)
		d, err := parseUptime(s)
		return d, err == nil
	}
	m.add("/system/state/boot-time", tResource, noKeys, Uint64, func(r Row) (any, bool) {
		d, ok := uptime(r)
		if !ok {
			return nil, false
		}
		return uint64(m.Now().Add(-d).Truncate(time.Second).UnixNano()), true
	})
	m.add("/system/state/up-time", tResource, noKeys, Uint64, func(r Row) (any, bool) {
		d, ok := uptime(r)
		return uint64(d), ok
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
	m.add("/system/memory/state/free", tResource, noKeys, Uint64, uintField("free-memory"))
	m.add("/system/memory/state/used", tResource, noKeys, Uint64, sub("total-memory", "free-memory"))

	all := keyFns{"index": keyConst("ALL")}
	m.add("/system/cpus/cpu[index]/state/index", tResource, all, String, constant("ALL"))
	m.add("/system/cpus/cpu[index]/state/total/instant", tResource, all, Uint32, uintField("cpu-load"))
	core := keyFns{"index": func(r Row) (string, bool) {
		s, _ := r["cpu"].(string)
		n := strings.TrimPrefix(s, "cpu")
		_, err := strconv.ParseUint(n, 10, 32)
		return n, err == nil && n != ""
	}}
	m.add("/system/cpus/cpu[index]/state/index", tCPU, core, Uint32, func(r Row) (any, bool) {
		k, ok := core["index"](r)
		n, _ := strconv.ParseUint(k, 10, 32)
		return n, ok
	})
	m.add("/system/cpus/cpu[index]/state/total/instant", tCPU, core, Uint32, uintField("load"))
	m.add("/system/cpus/cpu[index]/state/hardware-interrupt/instant", tCPU, core, Uint32, uintField("irq"))

	mounts := keyFns{"name": keyField("name")}
	const mp = "/system/mount-points/mount-point[name]/state/"
	m.add(mp+"name", tMounts, mounts, String, str("name"))
	m.add(mp+"size", tMounts, mounts, Uint64, megabytes("size"))
	m.add(mp+"available", tMounts, mounts, Uint64, megabytes("free"))
	m.add(mp+"utilized", tMounts, mounts, Uint64, usedMegabytes)
	m.add(mp+"read-only", tMounts, mounts, Bool, boolField("read-only"))

	m.add("/system/ntp/config/enabled", tNTP, noKeys, Bool, boolField("enabled"), writable(setBoolYesNo("enabled")))
	m.add("/system/ntp/state/enabled", tNTP, noKeys, Bool, boolField("enabled"))
	ntp := keyFns{"address": keyField("address")}
	ntpList := serverList{res: "system/ntp/client", field: "servers", what: "NTP client", check: checkNTPServer}
	m.both("/system/ntp/servers/server[address]", "address", tNTPSrv, ntp, String, str("address"), planned(ntpList.add))
	m.addEntry("/system/ntp/servers/server[address]", ntp, ntpList.remove)
	m.add("/system/ntp/servers/server[address]/state/stratum", tNTPSrv, ntp, Uint32, uintField("stratum"))
	m.add("/system/ntp/servers/server[address]/state/offset", tNTPSrv, ntp, Int64, func(r Row) (any, bool) {
		s, ok := r["offset"].(string)
		if !ok {
			return nil, false
		}
		ms, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, false
		}
		return int64(math.Round(ms * 1e6)), true // RouterOS reports milliseconds; OpenConfig wants nanoseconds
	})

	dns := keyFns{"address": keyField("address")}
	dnsList := serverList{res: "ip/dns", field: "servers", what: "DNS settings", dynamic: "dynamic-servers", check: checkDNSServer}
	m.both("/system/dns/servers/server[address]", "address", tDNSSrv, dns, String, str("address"), planned(dnsList.add))
	m.addEntry("/system/dns/servers/server[address]", dns, dnsList.remove)
	m.add("/system/dns/servers/server[address]/state/port", tDNSSrv, dns, Uint32, constant(uint64(53)))

	users := keyFns{"username": keyField("name")}
	m.both("/system/aaa/authentication/users/user[username]", "username", tUser, users, String, str("name"))
	m.both("/system/aaa/authentication/users/user[username]", "role", tUser, users, String, str("group"))

	logs := keyFns{"host": keyField("host")}
	const rs = "/system/logging/remote-servers/remote-server[host]"
	m.both(rs, "host", tLogDest, logs, String, str("host"))
	m.both(rs, "remote-port", tLogDest, logs, Uint32, uintField("port"))
	m.both(rs, "source-address", tLogDest, logs, String, str("source"))
}
