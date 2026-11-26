// Package model maps OpenConfig paths onto RouterOS REST resources.
//
// Each exposed leaf is a template such as /interfaces/interface[name]/state/mtu
// bound to a Table (a REST resource) and a function that reads the value from
// one RouterOS record. A request path selects every leaf under it. List keys in
// the request filter the records; keys left out select all of them.
package model

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
)

type Row = routeros.Row

// Device is the part of a RouterOS client the model needs.
type Device interface {
	Rows(ctx context.Context, resource string) ([]Row, error)
	SetSingleton(ctx context.Context, resource string, fields map[string]any) error
	PatchItem(ctx context.Context, resource, id string, fields map[string]any) error
}

// Kind is the type of a leaf value.
type Kind int

const (
	String Kind = iota
	Bool
	Uint32
	Uint64
)

// Table is one REST resource.
type Table struct {
	Resource string
	// Single marks a resource that returns one object, not a list. It is
	// updated with POST <resource>/set. Records of any other table are
	// updated with PATCH <resource>/<.id>.
	Single bool
	// Expand turns one fetched record into several, for a value that holds a
	// comma-separated list. Expanded rows cannot be written.
	Expand func(Row) []Row
}

type elem struct {
	name string
	key  string // name of the list key, or "" when the element is not a list
}

type leaf struct {
	elems    []elem
	table    *Table
	kind     Kind
	identity string // module prefix for an identityref value in JSON_IETF
	config   bool
	get      func(Row) (any, bool)
	keys     map[string]func(Row) (string, bool)
	set      func(any) (map[string]any, error) // nil means read-only
}

// Update is one leaf value at a concrete path.
type Update struct {
	Path     *pb.Path
	Val      any // string, bool, uint64
	Kind     Kind
	Identity string
}

// Model holds every exposed leaf.
type Model struct {
	leaves []*leaf
	// Now is the clock used for values derived from uptime.
	Now func() time.Time
}

func New() *Model {
	m := &Model{Now: time.Now}
	m.addSystem()
	m.addInterfaces()
	return m
}

// Modules lists the OpenConfig models the exposed leaves belong to.
func Modules() []string {
	return []string{
		"openconfig-system", "openconfig-interfaces", "openconfig-if-ethernet",
		"openconfig-if-ip", "openconfig-platform",
	}
}

func parsePath(p string) []elem {
	var out []elem
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if i := strings.Index(seg, "["); i >= 0 {
			out = append(out, elem{name: seg[:i], key: strings.TrimSuffix(seg[i+1:], "]")})
		} else {
			out = append(out, elem{name: seg})
		}
	}
	return out
}

func (m *Model) add(path string, t *Table, keys map[string]func(Row) (string, bool), k Kind, get func(Row) (any, bool), opts ...func(*leaf)) {
	l := &leaf{elems: parsePath(path), table: t, kind: k, get: get, keys: keys}
	for _, e := range l.elems {
		if e.name == "config" {
			l.config = true
		}
		if e.key != "" && keys[e.key] == nil {
			panic("model: no key function for " + e.key + " in " + path)
		}
	}
	for _, o := range opts {
		o(l)
	}
	m.leaves = append(m.leaves, l)
}

func withIdentity(module string) func(*leaf) { return func(l *leaf) { l.identity = module } }

func writable(set func(any) (map[string]any, error)) func(*leaf) {
	return func(l *leaf) { l.set = set }
}

func stripModule(name string) string {
	if i := strings.Index(name, ":"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// match reports whether req selects l, and returns the key filters it implies.
func match(l *leaf, req *pb.Path) (filters map[string]string, ok bool) {
	if len(req.GetElem()) > len(l.elems) {
		return nil, false
	}
	filters = map[string]string{}
	for i, re := range req.GetElem() {
		te := l.elems[i]
		if n := stripModule(re.GetName()); n != "*" && n != te.name {
			return nil, false
		}
		for k, v := range re.GetKey() {
			if k != te.key {
				return nil, false
			}
			if v != "*" {
				filters[k] = v
			}
		}
	}
	return filters, true
}

func typeAllows(l *leaf, t pb.GetRequest_DataType) bool {
	switch t {
	case pb.GetRequest_CONFIG:
		return l.config
	case pb.GetRequest_STATE, pb.GetRequest_OPERATIONAL:
		return !l.config
	}
	return true
}

// rowCache keeps the rows fetched for each resource during one call.
type rowCache map[string][]Row

func (c rowCache) rows(ctx context.Context, dev Device, t *Table) ([]Row, error) {
	raw, ok := c[t.Resource]
	if !ok {
		var err error
		if raw, err = dev.Rows(ctx, t.Resource); err != nil {
			return nil, err
		}
		c[t.Resource] = raw
	}
	if t.Expand == nil {
		return raw, nil
	}
	var out []Row
	for _, r := range raw {
		out = append(out, t.Expand(r)...)
	}
	return out, nil
}

func concretePath(l *leaf, row Row) (*pb.Path, bool) {
	p := &pb.Path{}
	for _, e := range l.elems {
		pe := &pb.PathElem{Name: e.name}
		if e.key != "" {
			v, ok := l.keys[e.key](row)
			if !ok {
				return nil, false
			}
			pe.Key = map[string]string{e.key: v}
		}
		p.Elem = append(p.Elem, pe)
	}
	return p, true
}

func rowMatches(l *leaf, row Row, filters map[string]string) bool {
	for k, want := range filters {
		if got, ok := l.keys[k](row); !ok || got != want {
			return false
		}
	}
	return true
}

// PathString renders a path as /a/b[k=v]/c.
func PathString(p *pb.Path) string {
	var b strings.Builder
	for _, e := range p.GetElem() {
		b.WriteString("/" + e.GetName())
		keys := make([]string, 0, len(e.GetKey()))
		for k := range e.GetKey() {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString("[" + k + "=" + e.GetKey()[k] + "]")
		}
	}
	if b.Len() == 0 {
		return "/"
	}
	return b.String()
}

// Get returns every leaf value selected by paths. An empty path selects everything.
func (m *Model) Get(ctx context.Context, dev Device, paths []*pb.Path, typ pb.GetRequest_DataType) ([]Update, error) {
	if len(paths) == 0 {
		paths = []*pb.Path{{}}
	}
	cache := rowCache{}
	seen := map[string]bool{}
	var out []Update
	for _, req := range paths {
		matched, filtered, produced := false, false, false
		for _, l := range m.leaves {
			filters, ok := match(l, req)
			if !ok {
				continue
			}
			matched = true
			filtered = filtered || len(filters) > 0
			if !typeAllows(l, typ) {
				continue
			}
			rows, err := cache.rows(ctx, dev, l.table)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if !rowMatches(l, row, filters) {
					continue
				}
				v, ok := l.get(row)
				if !ok {
					continue
				}
				p, ok := concretePath(l, row)
				if !ok {
					continue
				}
				produced = true
				if s := PathString(p); !seen[s] {
					seen[s] = true
					out = append(out, Update{Path: p, Val: v, Kind: l.kind, Identity: l.identity})
				}
			}
		}
		if !matched {
			return nil, status.Errorf(codes.NotFound, "path %s is not supported", PathString(req))
		}
		if filtered && !produced {
			return nil, status.Errorf(codes.NotFound, "no entry matches %s", PathString(req))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return PathString(out[i].Path) < PathString(out[j].Path) })
	return out, nil
}

// SetOp is one update or replace of a leaf.
type SetOp struct {
	Path *pb.Path
	Val  *pb.TypedValue
}

type patch struct {
	table  *Table
	id     string
	fields map[string]any
}

// Set checks every operation, then applies them. RouterOS has no transaction
// across REST calls, so a failure partway through is not rolled back. Writes
// to the same record are combined into one call.
func (m *Model) Set(ctx context.Context, dev Device, ops []SetOp) error {
	cache := rowCache{}
	var order []string
	patches := map[string]*patch{}
	for _, op := range ops {
		l, filters, err := m.resolveLeaf(op.Path)
		if err != nil {
			return err
		}
		if l.set == nil {
			return status.Errorf(codes.InvalidArgument, "path %s is read-only", PathString(op.Path))
		}
		v, err := decode(l.kind, op.Val)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%s: %v", PathString(op.Path), err)
		}
		fields, err := l.set(v)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%s: %v", PathString(op.Path), err)
		}
		rows, err := cache.rows(ctx, dev, l.table)
		if err != nil {
			return err
		}
		var target Row
		for _, r := range rows {
			if rowMatches(l, r, filters) {
				target = r
				break
			}
		}
		if target == nil {
			return status.Errorf(codes.NotFound, "no entry matches %s", PathString(op.Path))
		}
		id := ""
		if !l.table.Single {
			id, _ = target[".id"].(string)
			if id == "" {
				return status.Errorf(codes.Internal, "record for %s has no .id", PathString(op.Path))
			}
		}
		key := l.table.Resource + "\x00" + id
		p := patches[key]
		if p == nil {
			p = &patch{table: l.table, id: id, fields: map[string]any{}}
			patches[key] = p
			order = append(order, key)
		}
		for k, f := range fields {
			p.fields[k] = f
		}
	}
	for _, key := range order {
		p := patches[key]
		var err error
		if p.table.Single {
			err = dev.SetSingleton(ctx, p.table.Resource, p.fields)
		} else {
			err = dev.PatchItem(ctx, p.table.Resource, p.id, p.fields)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// resolveLeaf finds the one leaf an update path names. Every list element
// must carry its key.
func (m *Model) resolveLeaf(p *pb.Path) (*leaf, map[string]string, error) {
	for _, l := range m.leaves {
		if len(l.elems) != len(p.GetElem()) {
			continue
		}
		filters, ok := match(l, p)
		if !ok {
			continue
		}
		for _, e := range l.elems {
			if e.key != "" {
				if _, ok := filters[e.key]; !ok {
					return nil, nil, status.Errorf(codes.InvalidArgument, "%s: the key %q is required", PathString(p), e.key)
				}
			}
		}
		for _, pe := range p.GetElem() {
			if stripModule(pe.GetName()) == "*" {
				return nil, nil, status.Errorf(codes.InvalidArgument, "%s: wildcards are not allowed in a Set", PathString(p))
			}
		}
		return l, filters, nil
	}
	return nil, nil, status.Errorf(codes.NotFound, "path %s is not supported", PathString(p))
}

func (u Update) String() string { return fmt.Sprintf("%s = %v", PathString(u.Path), u.Val) }
