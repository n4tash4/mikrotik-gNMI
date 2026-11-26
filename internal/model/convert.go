package model

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
)

// TypedValue encodes the update for the requested encoding. JSON_IETF follows
// RFC 7951: 64-bit integers and decimal64 are strings, and an identityref
// carries its module. PROTO uses double_val for decimal64 and ieeefloat32.
func (u Update) TypedValue(enc pb.Encoding) (*pb.TypedValue, error) {
	val, module := u.Val, u.Identity
	if id, ok := val.(Identity); ok {
		val, module = id.Name, id.Module
	}
	switch enc {
	case pb.Encoding_JSON, pb.Encoding_JSON_IETF:
		v := val
		if enc == pb.Encoding_JSON_IETF {
			switch n := val.(type) {
			case uint64:
				if u.Kind == Uint64 {
					v = strconv.FormatUint(n, 10)
				}
			case int64:
				v = strconv.FormatInt(n, 10)
			case float64:
				if u.Kind == Decimal {
					v = strconv.FormatFloat(n, 'f', -1, 64)
				}
			case string:
				if module != "" {
					v = module + ":" + n
				}
			case []string:
				if module != "" {
					q := make([]string, len(n))
					for i, e := range n {
						q[i] = module + ":" + e
					}
					v = q
				}
			}
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if enc == pb.Encoding_JSON {
			return &pb.TypedValue{Value: &pb.TypedValue_JsonVal{JsonVal: b}}, nil
		}
		return &pb.TypedValue{Value: &pb.TypedValue_JsonIetfVal{JsonIetfVal: b}}, nil
	}
	switch v := val.(type) {
	case string:
		return &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: v}}, nil
	case bool:
		return &pb.TypedValue{Value: &pb.TypedValue_BoolVal{BoolVal: v}}, nil
	case uint64:
		return &pb.TypedValue{Value: &pb.TypedValue_UintVal{UintVal: v}}, nil
	case int64:
		return &pb.TypedValue{Value: &pb.TypedValue_IntVal{IntVal: v}}, nil
	case float64:
		return &pb.TypedValue{Value: &pb.TypedValue_DoubleVal{DoubleVal: v}}, nil
	case []string:
		ll := &pb.ScalarArray{}
		for _, e := range v {
			ll.Element = append(ll.Element, &pb.TypedValue{Value: &pb.TypedValue_StringVal{StringVal: e}})
		}
		return &pb.TypedValue{Value: &pb.TypedValue_LeaflistVal{LeaflistVal: ll}}, nil
	}
	return nil, fmt.Errorf("unsupported value %T", val)
}

// decode reads a client's value as the leaf's kind.
func decode(k Kind, tv *pb.TypedValue) (any, error) {
	if k == LeafList {
		return decodeList(tv)
	}
	switch v := tv.GetValue().(type) {
	case *pb.TypedValue_StringVal:
		return fromString(k, v.StringVal)
	case *pb.TypedValue_BoolVal:
		if k == Bool {
			return v.BoolVal, nil
		}
	case *pb.TypedValue_UintVal:
		return fromUint(k, v.UintVal)
	case *pb.TypedValue_IntVal:
		if v.IntVal < 0 {
			return nil, fmt.Errorf("a negative number is not valid here")
		}
		return fromUint(k, uint64(v.IntVal))
	case *pb.TypedValue_JsonVal:
		return fromJSON(k, v.JsonVal)
	case *pb.TypedValue_JsonIetfVal:
		return fromJSON(k, v.JsonIetfVal)
	}
	return nil, fmt.Errorf("unsupported value type %T for this leaf", tv.GetValue())
}

// decodeList accepts a leaflist_val of strings, a JSON array of strings, or a
// single string for a one-element list.
func decodeList(tv *pb.TypedValue) (any, error) {
	switch v := tv.GetValue().(type) {
	case *pb.TypedValue_LeaflistVal:
		var out []string
		for _, e := range v.LeaflistVal.GetElement() {
			s, ok := e.GetValue().(*pb.TypedValue_StringVal)
			if !ok {
				return nil, fmt.Errorf("leaf-list elements must be strings")
			}
			out = append(out, s.StringVal)
		}
		return out, nil
	case *pb.TypedValue_StringVal:
		return []string{v.StringVal}, nil
	case *pb.TypedValue_JsonVal, *pb.TypedValue_JsonIetfVal:
		b := tv.GetJsonVal()
		if b == nil {
			b = tv.GetJsonIetfVal()
		}
		var list []string
		if err := json.Unmarshal(b, &list); err == nil {
			return list, nil
		}
		var one string
		if err := json.Unmarshal(b, &one); err == nil {
			return []string{one}, nil
		}
		return nil, fmt.Errorf("value must be a JSON array of strings")
	}
	return nil, fmt.Errorf("unsupported value type %T for a leaf-list", tv.GetValue())
}

func fromJSON(k Kind, b []byte) (any, error) {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("invalid JSON value: %w", err)
	}
	switch v := raw.(type) {
	case string:
		return fromString(k, v)
	case bool:
		if k == Bool {
			return v, nil
		}
	case float64:
		if v < 0 || v != math.Trunc(v) {
			return nil, fmt.Errorf("%v is not a valid unsigned integer", v)
		}
		return fromUint(k, uint64(v))
	}
	return nil, fmt.Errorf("JSON value %s does not fit this leaf", b)
}

func fromString(k Kind, s string) (any, error) {
	switch k {
	case String:
		return s, nil
	case Bool:
		switch strings.ToLower(s) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	case Uint32, Uint64:
		n, err := strconv.ParseUint(s, 10, 64)
		if err == nil {
			return fromUint(k, n)
		}
	}
	return nil, fmt.Errorf("%q is not a valid value for this leaf", s)
}

func fromUint(k Kind, n uint64) (any, error) {
	switch k {
	case Uint32:
		if n > math.MaxUint32 {
			return nil, fmt.Errorf("%d is out of range", n)
		}
		return n, nil
	case Uint64:
		return n, nil
	}
	return nil, fmt.Errorf("a number is not valid for this leaf")
}

// Getters over a RouterOS record. REST returns every value as a string and
// leaves out counters that are zero.

func str(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		s, ok := r[field].(string)
		if !ok || s == "" {
			return nil, false
		}
		return s, true
	}
}

func rosBool(r Row, field string) (bool, bool) {
	s, ok := r[field].(string)
	if !ok {
		return false, false
	}
	return s == "true" || s == "yes", true
}

func boolField(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		b, ok := rosBool(r, field)
		return b, ok
	}
}

func notBool(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		b, _ := rosBool(r, field)
		return !b, true
	}
}

func uintField(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		s, ok := r[field].(string)
		if !ok {
			return nil, false
		}
		n, err := strconv.ParseUint(s, 10, 64)
		return n, err == nil
	}
}

// counter is a uint64 that reads as 0 when the router leaves it out.
func counter(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		s, ok := r[field].(string)
		if !ok {
			return uint64(0), true
		}
		n, err := strconv.ParseUint(s, 10, 64)
		return n, err == nil
	}
}

func constant(v any) func(Row) (any, bool) { return func(Row) (any, bool) { return v, true } }

func keyField(field string) func(Row) (string, bool) {
	return func(r Row) (string, bool) {
		s, ok := r[field].(string)
		return s, ok && s != ""
	}
}

func keyConst(v string) func(Row) (string, bool) { return func(Row) (string, bool) { return v, true } }

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// decimalField reads a decimal number such as "49" or "28.3".
func decimalField(field string) func(Row) (any, bool) {
	return func(r Row) (any, bool) {
		s, ok := r[field].(string)
		if !ok {
			return nil, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	}
}

func optCounter(field string) func(Row) (any, bool) { return uintField(field) }

var durPart = regexp.MustCompile(`(\d+)(ms|us|ns|w|d|h|m|s)`)

// parseDuration reads a RouterOS duration such as "1w3d15h12m29s" or "1ms230us".
func parseDuration(s string) (time.Duration, error) {
	parts := durPart.FindAllStringSubmatch(s, -1)
	if len(parts) == 0 {
		return 0, fmt.Errorf("cannot read duration %q", s)
	}
	unit := map[string]time.Duration{"w": 7 * 24 * time.Hour, "d": 24 * time.Hour, "h": time.Hour, "m": time.Minute,
		"s": time.Second, "ms": time.Millisecond, "us": time.Microsecond, "ns": time.Nanosecond}
	var d time.Duration
	for _, p := range parts {
		n, _ := strconv.Atoi(p[1])
		d += time.Duration(n) * unit[p[2]]
	}
	return d, nil
}

// ParseDuration is parseDuration for other packages.
func ParseDuration(s string) (time.Duration, error) { return parseDuration(s) }

func splitComma(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
