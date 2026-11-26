package model

import (
	"math"
	"time"
)

// CertificateModule is a custom tree, not an OpenConfig model: OpenConfig has
// no certificate inventory.
const CertificateModule = "mikrotik-certificate-inventory"

// Organization names who defines a module in Capabilities.
func Organization(module string) string {
	if module == CertificateModule {
		return "mikrotik-gNMI"
	}
	return "OpenConfig working group"
}

// tCert has one row per certificate. RouterOS prints validity dates in local
// time, so the clock is needed to make them absolute.
var tCert = &Table{Needs: []string{"certificate", "system/clock"}, Load: func(f Fetch) ([]Row, error) {
	rows, err := f("certificate")
	if err != nil {
		return nil, err
	}
	clock, err := f("system/clock")
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		c := copyRow(r)
		if t, ok := deviceTime(clock, str2(r, "invalid-before")); ok {
			c["not-before"] = uint64(t.UnixNano())
		}
		if t, ok := deviceTime(clock, str2(r, "invalid-after")); ok {
			c["not-after"] = uint64(t.UnixNano())
		}
		out = append(out, c)
	}
	return out, nil
}}

func (m *Model) addCertificates() {
	keys := keyFns{"certificate.name": keyField("name")}
	const c = "/certificates/certificate[name]/state/"
	m.add(c+"name", tCert, keys, String, str("name"))
	m.add(c+"common-name", tCert, keys, String, str("common-name"))
	m.add(c+"subject-alt-names", tCert, keys, LeafList, func(r Row) (any, bool) {
		l := splitComma(str2(r, "subject-alt-name"))
		return l, len(l) > 0
	})
	m.add(c+"issuer", tCert, keys, String, str("issuer"))
	m.add(c+"not-before", tCert, keys, Uint64, func(r Row) (any, bool) { n, ok := r["not-before"].(uint64); return n, ok })
	m.add(c+"not-after", tCert, keys, Uint64, func(r Row) (any, bool) { n, ok := r["not-after"].(uint64); return n, ok })
	m.add(c+"days-remaining", tCert, keys, Int64, func(r Row) (any, bool) {
		n, ok := r["not-after"].(uint64)
		if !ok {
			return nil, false
		}
		left := time.Unix(0, int64(n)).Sub(m.Now())
		return int64(math.Floor(left.Hours() / 24)), true
	})
	m.add(c+"expired", tCert, keys, Bool, func(r Row) (any, bool) {
		if n, ok := r["not-after"].(uint64); ok {
			return !time.Unix(0, int64(n)).After(m.Now()), true
		}
		return rosBool(r, "expired")
	})
	m.add(c+"fingerprint", tCert, keys, String, str("fingerprint"))
	m.add(c+"trusted", tCert, keys, Bool, boolField("trusted"))
	// A flag only: the key itself is never read or exposed.
	m.add(c+"private-key", tCert, keys, Bool, boolField("private-key"))
	m.add(c+"key-type", tCert, keys, String, str("key-type"))
	m.add(c+"key-size", tCert, keys, String, str("key-size")) // "2048", or a curve such as "secp384r1"
	// RouterOS sets "authority" only for CAs it can sign with, and leaves it
	// false on imported intermediates, so the key usage counts as well.
	m.add(c+"ca", tCert, keys, Bool, func(r Row) (any, bool) {
		if a, _ := rosBool(r, "authority"); a {
			return true, true
		}
		for _, u := range splitComma(str2(r, "key-usage")) {
			if u == "key-cert-sign" {
				return true, true
			}
		}
		_, ok := r["authority"]
		return false, ok || r["key-usage"] != nil
	})
}
