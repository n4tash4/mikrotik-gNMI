package model

import (
	"regexp"
	"strings"
)

const platformTypes = "openconfig-platform-types"

var tHealth = &Table{Needs: []string{"system/health"}, Load: loadHealth}

var (
	fanSpeed = regexp.MustCompile(`^(fan\d*)-speed$`)
	psuState = regexp.MustCompile(`^(psu\d*)-state$`)
	psuValue = regexp.MustCompile(`^(psu\d*)-(voltage|current)$`)
)

// loadHealth turns /system/health sensors into components:
//
//	*-temperature (C)   SENSOR with state/temperature/instant
//	fanN-speed (RPM)    FAN with fan/state/speed
//	psuN-state          POWER_SUPPLY with state/oper-status
//	psuN-voltage/current  the same POWER_SUPPLY's output-voltage/output-current
//	voltage (V)         POWER_SUPPLY "power-input" with input-voltage
//
// Other sensors (PoE, fan-state) have no OpenConfig leaf and are left out.
func loadHealth(f Fetch) ([]Row, error) {
	rows, err := f("system/health")
	if err != nil {
		return nil, err
	}
	byName := map[string]Row{}
	var order []string
	get := func(name, typ string) Row {
		if r, ok := byName[name]; ok {
			return r
		}
		r := Row{"name": name, "type": typ}
		byName[name] = r
		order = append(order, name)
		return r
	}
	for _, h := range rows {
		name, _ := h["name"].(string)
		unit, _ := h["type"].(string)
		val, _ := h["value"].(string)
		switch {
		case unit == "C" && strings.Contains(name, "temperature"):
			get(name, "SENSOR")["temperature"] = val
		case fanSpeed.MatchString(name):
			get(fanSpeed.FindStringSubmatch(name)[1], "FAN")["speed"] = val
		case psuState.MatchString(name):
			st := "INACTIVE"
			if val == "ok" {
				st = "ACTIVE"
			}
			get(psuState.FindStringSubmatch(name)[1], "POWER_SUPPLY")["oper-status"] = st
		case psuValue.MatchString(name):
			m := psuValue.FindStringSubmatch(name)
			get(m[1], "POWER_SUPPLY")["output-"+m[2]] = val
		case name == "voltage" && unit == "V":
			get("power-input", "POWER_SUPPLY")["input-voltage"] = val
		}
	}
	out := make([]Row, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out, nil
}

func (m *Model) addPlatform() {
	chassis := keyFns{"name": keyConst("chassis")}
	const c = "/components/component[name]/state/"
	m.add(c+"name", tResource, chassis, String, constant("chassis"))
	m.add(c+"type", tResource, chassis, String, constant("CHASSIS"), withIdentity(platformTypes))
	m.add(c+"description", tResource, chassis, String, str("board-name"))
	m.add(c+"model-name", tResource, chassis, String, str("board-name"))
	m.add(c+"mfg-name", tResource, chassis, String, str("platform"))
	m.add(c+"software-version", tResource, chassis, String, firstWord("version"))
	m.add(c+"part-no", tBoard, chassis, String, str("model"))
	m.add(c+"serial-no", tBoard, chassis, String, str("serial-number"))
	m.add(c+"firmware-version", tBoard, chassis, String, str("current-firmware"))

	h := keyFns{"name": keyField("name")}
	m.add(c+"name", tHealth, h, String, str("name"))
	m.add(c+"type", tHealth, h, String, str("type"), withIdentity(platformTypes))
	m.add(c+"parent", tHealth, h, String, constant("chassis"))
	m.add(c+"oper-status", tHealth, h, String, str("oper-status"), withIdentity(platformTypes))
	m.add(c+"temperature/instant", tHealth, h, Decimal, decimalField("temperature"))
	m.add("/components/component[name]/fan/state/speed", tHealth, h, Uint32, uintField("speed"))
	const psu = "/components/component[name]/power-supply/state/"
	m.add(psu+"input-voltage", tHealth, h, Float, decimalField("input-voltage"))
	m.add(psu+"output-voltage", tHealth, h, Float, decimalField("output-voltage"))
	m.add(psu+"output-current", tHealth, h, Float, decimalField("output-current"))
}
