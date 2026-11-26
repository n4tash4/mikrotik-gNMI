// Package model maps OpenConfig paths onto RouterOS REST resources.
//
// Each exposed leaf is a template such as /interfaces/interface[name]/state/mtu
// bound to a Table and a function that reads the value from one row of it. A
// request path selects every leaf under it. List keys in the request filter the
// rows; keys left out select all of them.
//
// Writes are planned against an in-memory copy of the device's records first.
// Nothing is sent until every operation in a Set request has been checked.
package model

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"sync"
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
	Create(ctx context.Context, resource string, fields map[string]any) (Row, error)
	Remove(ctx context.Context, resource, id string) error
	// Command runs a console command such as "interface/bridge/monitor".
	Command(ctx context.Context, command string, args map[string]any) ([]Row, error)
	// Addrs lists the addresses a Set must not cut off: the ones the device is
	// reached at and the one it sees the agent at. It fails when it cannot tell.
	Addrs(ctx context.Context) ([]netip.Addr, error)
}

// Kind is the YANG type of a leaf value.
type Kind int

const (
	String   Kind = iota
	Bool          // boolean
	Uint32        // uint8, uint16, uint32
	Uint64        // uint64, counter64, timeticks64
	Int64         // int64
	Decimal       // decimal64
	Float         // ieeefloat32
	LeafList      // leaf-list of strings
)

// Fetch returns the raw rows of a REST resource, once per request.
type Fetch func(resource string) ([]Row, error)

// Table is where a leaf's rows come from.
type Table struct {
	// Resource is the REST resource. Without Load, its rows are the table rows.
	Resource string
	// Single marks a resource that returns one object, not a list. It is
	// updated with POST <resource>/set; records of other tables are updated
	// with PATCH <resource>/<.id>.
	Single bool
	// Expand turns one record into several, for a value holding a list.
	Expand func(Row) []Row
	// Load builds the rows from one or more resources, for joins and
	// synthetic rows. Needs lists the resources Load reads, so they can be
	// fetched in parallel first. Rows from Load or Expand cannot be written
	// with a plain field setter.
	Load  func(Fetch) ([]Row, error)
	Needs []string
}

func (t *Table) resources() []string {
	if t.Load != nil {
		return t.Needs
	}
	return []string{t.Resource}
}

type elem struct {
	name string
	keys []string
}

// keyFns maps a list key to the function that reads it from a row. A key can
// be named "elem.key" when the same key name is used at two levels.
type keyFns map[string]func(Row) (string, bool)

type leaf struct {
	elems    []elem
	table    *Table
	kind     Kind
	identity string // module prefix for an identityref value in JSON_IETF
	config   bool
	get      func(Row) (any, bool)
	keys     keyFns
	set      func(any) (map[string]any, error) // plain field write
	plan     func(*view, Keys, any) error      // write that needs the device's records
	del      func(*view, Keys) error           // delete of this leaf
}

// Keys holds the list keys of a concrete path, by "elem.key".
type Keys map[string]string

// Get returns a key by its short name.
func (k Keys) Get(name string) string {
	for q, v := range k {
		if q == name || strings.HasSuffix(q, "."+name) {
			return v
		}
	}
	return ""
}

// entry is a list entry that can be deleted as a whole.
type entry struct {
	elems []elem
	keys  keyFns
	del   func(*view, Keys) error
}

// Update is one leaf value at a concrete path.
type Update struct {
	Path     *pb.Path
	Val      any // string, bool, uint64, int64, float64, []string or Identity
	Kind     Kind
	Identity string
}

// Identity is an identityref value whose module differs from row to row.
type Identity struct{ Module, Name string }

// Model holds every exposed leaf.
type Model struct {
	leaves  []*leaf
	entries []*entry
	// Now is the clock used for values derived from uptimes.
	Now func() time.Time
	// Parallel is how many REST calls a Get may have open at once.
	Parallel int
}

func New() *Model {
	m := &Model{Now: time.Now, Parallel: 6}
	m.addSystem()
	m.addPlatform()
	m.addInterfaces()
	m.addEthernet()
	m.addLLDP()
	m.addNetworkInstances()
	m.addDNSHosts()
	m.addCertificates()
	m.addVLANs()
	m.addSTP()
	return m
}

// Modules lists the OpenConfig models the exposed leaves belong to.
func Modules() []string {
	return []string{
		"openconfig-system", "openconfig-platform", "openconfig-platform-fan", "openconfig-platform-psu",
		"openconfig-interfaces", "openconfig-if-ethernet", "openconfig-if-ip", "openconfig-if-aggregate",
		"openconfig-vlan", "openconfig-lldp", "openconfig-network-instance", "openconfig-bgp",
		"openconfig-aft", "openconfig-local-routing", "openconfig-spanning-tree", CertificateModule,
	}
}

func parsePath(p string) []elem {
	var out []elem
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if i := strings.Index(seg, "["); i >= 0 {
			out = append(out, elem{name: seg[:i], keys: strings.Split(strings.TrimSuffix(seg[i+1:], "]"), ",")})
		} else {
			out = append(out, elem{name: seg})
		}
	}
	return out
}

func (k keyFns) fn(e elem, key string) func(Row) (string, bool) {
	if f := k[e.name+"."+key]; f != nil {
		return f
	}
	return k[key]
}

func checkKeys(path string, elems []elem, keys keyFns) {
	for _, e := range elems {
		for _, k := range e.keys {
			if keys.fn(e, k) == nil {
				panic("model: no key function for " + k + " in " + path)
			}
		}
	}
}

type opt func(*leaf)

func withIdentity(module string) opt { return func(l *leaf) { l.identity = module } }

func writable(set func(any) (map[string]any, error)) opt { return func(l *leaf) { l.set = set } }

func planned(p func(*view, Keys, any) error) opt { return func(l *leaf) { l.plan = p } }

func deletable(d func(*view, Keys) error) opt { return func(l *leaf) { l.del = d } }

func (m *Model) add(path string, t *Table, keys keyFns, k Kind, get func(Row) (any, bool), opts ...opt) {
	l := &leaf{elems: parsePath(path), table: t, kind: k, get: get, keys: keys}
	for _, e := range l.elems {
		if e.name == "config" {
			l.config = true
		}
	}
	checkKeys(path, l.elems, keys)
	for _, o := range opts {
		o(l)
	}
	if l.set != nil && (t.Load != nil || t.Expand != nil) {
		panic("model: a plain setter needs a table of device records: " + path)
	}
	m.leaves = append(m.leaves, l)
}

// both adds the same leaf under config and state.
func (m *Model) both(prefix, name string, t *Table, keys keyFns, k Kind, get func(Row) (any, bool), opts ...opt) {
	m.add(prefix+"/config/"+name, t, keys, k, get, opts...)
	var ro []opt
	for _, o := range opts {
		probe := &leaf{}
		o(probe)
		if probe.identity != "" {
			ro = append(ro, o)
		}
	}
	m.add(prefix+"/state/"+name, t, keys, k, get, ro...)
}

func (m *Model) addEntry(path string, keys keyFns, del func(*view, Keys) error) {
	e := &entry{elems: parsePath(path), keys: keys, del: del}
	checkKeys(path, e.elems, keys)
	m.entries = append(m.entries, e)
}

func stripModule(name string) string {
	if i := strings.Index(name, ":"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// match reports whether req selects a path made of elems, and returns the key
// filters it implies, by "elem.key".
func match(elems []elem, req *pb.Path) (Keys, bool) {
	if len(req.GetElem()) > len(elems) {
		return nil, false
	}
	filters := Keys{}
	for i, re := range req.GetElem() {
		te := elems[i]
		if n := stripModule(re.GetName()); n != "*" && n != te.name {
			return nil, false
		}
		for k, v := range re.GetKey() {
			found := false
			for _, tk := range te.keys {
				if tk == k {
					found = true
				}
			}
			if !found {
				return nil, false
			}
			if v != "*" {
				filters[te.name+"."+k] = v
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

// cache holds the rows fetched during one call. Resources a device does not
// have read as empty.
type cache struct {
	ctx    context.Context
	dev    Device
	mu     sync.Mutex
	raw    map[string][]Row
	loaded map[*Table][]Row

	guardOnce sync.Once
	guarded   []netip.Addr
	guardErr  error
}

// protected returns the addresses a change must not cut, asked once per Set.
// An error means the guard cannot be checked, and the change is refused.
func (c *cache) protected() ([]netip.Addr, error) {
	c.guardOnce.Do(func() {
		addrs, err := c.dev.Addrs(c.ctx)
		if err != nil {
			c.guardErr = fmt.Errorf("cannot tell which addresses must stay reachable, so the change is refused: %v", err)
			return
		}
		for _, a := range addrs {
			c.guarded = append(c.guarded, a.Unmap())
		}
	})
	return c.guarded, c.guardErr
}

func newCache(ctx context.Context, dev Device) *cache {
	return &cache{ctx: ctx, dev: dev, raw: map[string][]Row{}, loaded: map[*Table][]Row{}}
}

func (c *cache) fetch(res string) ([]Row, error) {
	c.mu.Lock()
	rows, ok := c.raw[res]
	c.mu.Unlock()
	if ok {
		return rows, nil
	}
	var err error
	if cmd, args, ok := monitorCall(res); ok {
		rows, err = c.dev.Command(c.ctx, cmd, args)
	} else {
		rows, err = c.dev.Rows(c.ctx, res)
	}
	if err != nil {
		if !routeros.IsMissing(err) {
			return nil, err
		}
		rows = nil
	}
	c.mu.Lock()
	c.raw[res] = rows
	c.mu.Unlock()
	return rows, nil
}

// monitorResource names a monitor call for Fetch: the REST command
// "<resource>/monitor" with the records "numbers" (record ids, comma separated).
func monitorResource(resource, numbers string) string {
	return "monitor:" + resource + ":" + numbers
}

// monitorCall splits a name made by monitorResource into the command and its
// arguments. "once" makes the monitor answer once and stop.
func monitorCall(res string) (string, map[string]any, bool) {
	rest, ok := strings.CutPrefix(res, "monitor:")
	if !ok {
		return "", nil, false
	}
	i := strings.LastIndex(rest, ":")
	if i < 0 {
		return "", nil, false
	}
	return rest[:i] + "/monitor", map[string]any{"numbers": rest[i+1:], "once": ""}, true
}

// prefetch reads resources in parallel, at most n at once.
func (c *cache) prefetch(resources []string, n int) error {
	if n < 1 {
		n = 1
	}
	sem := make(chan struct{}, n)
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	for _, r := range resources {
		wg.Add(1)
		sem <- struct{}{}
		go func(r string) {
			defer wg.Done()
			defer func() { <-sem }()
			if _, err := c.fetch(r); err != nil {
				once.Do(func() { first = err })
			}
		}(r)
	}
	wg.Wait()
	return first
}

func (c *cache) rows(t *Table) ([]Row, error) {
	if t.Load != nil {
		if r, ok := c.loaded[t]; ok {
			return r, nil
		}
		rows, err := t.Load(c.fetch)
		if err != nil {
			return nil, err
		}
		c.loaded[t] = rows
		return rows, nil
	}
	raw, err := c.fetch(t.Resource)
	if err != nil {
		return nil, err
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

func concretePath(elems []elem, keys keyFns, row Row) (*pb.Path, bool) {
	p := &pb.Path{}
	for _, e := range elems {
		pe := &pb.PathElem{Name: e.name}
		if len(e.keys) > 0 {
			pe.Key = map[string]string{}
			for _, k := range e.keys {
				v, ok := keys.fn(e, k)(row)
				if !ok {
					return nil, false
				}
				pe.Key[k] = v
			}
		}
		p.Elem = append(p.Elem, pe)
	}
	return p, true
}

func rowMatches(elems []elem, keys keyFns, row Row, filters Keys) bool {
	for q, want := range filters {
		name, k, _ := strings.Cut(q, ".")
		var f func(Row) (string, bool)
		for _, e := range elems {
			if e.name == name {
				f = keys.fn(e, k)
			}
		}
		if f == nil {
			return false
		}
		if got, ok := f(row); !ok || got != want {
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
	type sel struct {
		l       *leaf
		filters Keys
	}
	var sels [][]sel
	need := map[string]bool{}
	var order []string
	for _, req := range paths {
		var s []sel
		for _, l := range m.leaves {
			filters, ok := match(l.elems, req)
			if !ok {
				continue
			}
			s = append(s, sel{l, filters})
			if !typeAllows(l, typ) {
				continue
			}
			for _, r := range l.table.resources() {
				if !need[r] {
					need[r] = true
					order = append(order, r)
				}
			}
		}
		if len(s) == 0 {
			return nil, status.Errorf(codes.NotFound, "path %s is not supported", PathString(req))
		}
		sels = append(sels, s)
	}
	c := newCache(ctx, dev)
	if err := c.prefetch(order, m.Parallel); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Update
	for i, s := range sels {
		filtered, produced := false, false
		for _, x := range s {
			filtered = filtered || len(x.filters) > 0
			if !typeAllows(x.l, typ) {
				continue
			}
			rows, err := c.rows(x.l.table)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if !rowMatches(x.l.elems, x.l.keys, row, x.filters) {
					continue
				}
				v, ok := x.l.get(row)
				if !ok {
					continue
				}
				p, ok := concretePath(x.l.elems, x.l.keys, row)
				if !ok {
					continue
				}
				produced = true
				if ps := PathString(p); !seen[ps] {
					seen[ps] = true
					out = append(out, Update{Path: p, Val: v, Kind: x.l.kind, Identity: x.l.identity})
				}
			}
		}
		if filtered && !produced {
			return nil, status.Errorf(codes.NotFound, "no entry matches %s", PathString(paths[i]))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return PathString(out[i].Path) < PathString(out[j].Path) })
	return out, nil
}

// SetOp is one update or replace of a leaf. Replace is handled as update.
type SetOp struct {
	Path *pb.Path
	Val  *pb.TypedValue
}

// Set checks every delete and update, then applies them: deletes first, as
// gNMI requires. RouterOS has no transaction across REST calls, so a failure
// while applying is not rolled back.
func (m *Model) Set(ctx context.Context, dev Device, deletes []*pb.Path, ops []SetOp) error {
	v := newView(newCache(ctx, dev))
	for _, p := range deletes {
		if err := m.planDelete(v, p); err != nil {
			return err
		}
	}
	for _, op := range ops {
		if err := m.planUpdate(v, op); err != nil {
			return err
		}
	}
	if err := v.finish(); err != nil {
		if _, ok := status.FromError(err); ok {
			return err
		}
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return v.apply(ctx, dev)
}

func (m *Model) planUpdate(v *view, op SetOp) error {
	l, keys, err := m.resolveLeaf(op.Path)
	if err != nil {
		return err
	}
	if l.set == nil && l.plan == nil {
		return status.Errorf(codes.InvalidArgument, "path %s is read-only", PathString(op.Path))
	}
	val, err := decode(l.kind, op.Val)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "%s: %v", PathString(op.Path), err)
	}
	if l.plan != nil {
		if err := l.plan(v, keys, val); err != nil {
			return asInvalid(op.Path, err)
		}
		return nil
	}
	fields, err := l.set(val)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "%s: %v", PathString(op.Path), err)
	}
	rows, err := v.rows(l.table.Resource)
	if err != nil {
		return err
	}
	var target Row
	for _, r := range rows {
		if rowMatches(l.elems, l.keys, r, keys) {
			target = r
			break
		}
	}
	if target == nil {
		return status.Errorf(codes.NotFound, "no entry matches %s", PathString(op.Path))
	}
	if l.table.Single {
		v.setSingle(l.table.Resource, target, fields)
		return nil
	}
	id, _ := target[".id"].(string)
	if id == "" {
		return status.Errorf(codes.Internal, "record for %s has no .id", PathString(op.Path))
	}
	v.patch(l.table.Resource, id, fields)
	return nil
}

func (m *Model) planDelete(v *view, p *pb.Path) error {
	if hasWildcard(p) {
		return status.Errorf(codes.InvalidArgument, "%s: wildcards are not allowed in a Set", PathString(p))
	}
	for _, e := range m.entries {
		if len(e.elems) != len(p.GetElem()) {
			continue
		}
		keys, ok := match(e.elems, p)
		if !ok {
			continue
		}
		if err := requireKeys(p, e.elems, keys); err != nil {
			return err
		}
		return asInvalid(p, e.del(v, keys))
	}
	l, keys, err := m.resolveLeaf(p)
	if status.Code(err) == codes.NotFound {
		for _, l := range m.leaves {
			if _, ok := match(l.elems, p); ok {
				return status.Errorf(codes.InvalidArgument, "deleting %s is not supported", PathString(p))
			}
		}
	}
	if err != nil {
		return err
	}
	if l.del == nil {
		return status.Errorf(codes.InvalidArgument, "deleting %s is not supported", PathString(p))
	}
	return asInvalid(p, l.del(v, keys))
}

func asInvalid(p *pb.Path, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	return status.Errorf(codes.InvalidArgument, "%s: %v", PathString(p), err)
}

func hasWildcard(p *pb.Path) bool {
	for _, pe := range p.GetElem() {
		if stripModule(pe.GetName()) == "*" {
			return true
		}
		for _, v := range pe.GetKey() {
			if v == "*" {
				return true
			}
		}
	}
	return false
}

func requireKeys(p *pb.Path, elems []elem, keys Keys) error {
	for _, e := range elems {
		for _, k := range e.keys {
			if _, ok := keys[e.name+"."+k]; !ok {
				return status.Errorf(codes.InvalidArgument, "%s: the key %q is required", PathString(p), k)
			}
		}
	}
	return nil
}

// resolveLeaf finds the one leaf a Set path names. Every list key is required.
func (m *Model) resolveLeaf(p *pb.Path) (*leaf, Keys, error) {
	if hasWildcard(p) {
		return nil, nil, status.Errorf(codes.InvalidArgument, "%s: wildcards are not allowed in a Set", PathString(p))
	}
	for _, l := range m.leaves {
		if len(l.elems) != len(p.GetElem()) {
			continue
		}
		keys, ok := match(l.elems, p)
		if !ok {
			continue
		}
		if err := requireKeys(p, l.elems, keys); err != nil {
			return nil, nil, err
		}
		return l, keys, nil
	}
	return nil, nil, status.Errorf(codes.NotFound, "path %s is not supported", PathString(p))
}

func (u Update) String() string { return fmt.Sprintf("%s = %v", PathString(u.Path), u.Val) }
