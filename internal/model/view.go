package model

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

type actionKind int

const (
	actPatch actionKind = iota
	actSingle
	actCreate
	actRemove
)

type action struct {
	kind     actionKind
	resource string
	id       string
	fields   map[string]any
}

// view is the device's records as they will be once the planned actions run.
// Planners read and change the view; nothing reaches the device until apply.
type view struct {
	c       *cache
	rowsBy  map[string][]Row
	actions []*action
	nextTmp int

	builders []*builder
}

// Order in which finish runs builders: what others refer to (new interfaces)
// first, then ordinary records, then edits that cover records made earlier.
const (
	buildEarly = iota
	buildNormal
	buildLate
)

// builder collects the leaves of one record that arrive as separate updates.
type builder struct {
	key    string
	prio   int
	fields map[string]any
	commit func(fields map[string]any) error
}

func newView(c *cache) *view { return &view{c: c, rowsBy: map[string][]Row{}} }

const pendingPrefix = "pending:"

// rows returns the planned records of a resource. Callers must not modify them.
func (v *view) rows(res string) ([]Row, error) {
	if r, ok := v.rowsBy[res]; ok {
		return r, nil
	}
	raw, err := v.c.fetch(res)
	if err != nil {
		return nil, err
	}
	cp := make([]Row, len(raw))
	for i, r := range raw {
		cp[i] = copyRow(r)
	}
	v.rowsBy[res] = cp
	return cp, nil
}

func copyRow(r Row) Row {
	out := make(Row, len(r))
	for k, val := range r {
		out[k] = val
	}
	return out
}

func (v *view) create(res string, fields map[string]any) error {
	rows, err := v.rows(res)
	if err != nil {
		return err
	}
	v.nextTmp++
	id := fmt.Sprintf("%s%d", pendingPrefix, v.nextTmp)
	row := Row{".id": id}
	for k, val := range fields {
		row[k] = val
	}
	v.rowsBy[res] = append(rows, row)
	v.actions = append(v.actions, &action{kind: actCreate, resource: res, id: id, fields: copyFields(fields)})
	return nil
}

func (v *view) remove(res, id string) error {
	rows, err := v.rows(res)
	if err != nil {
		return err
	}
	kept := rows[:0:0]
	for _, r := range rows {
		if r[".id"] != id {
			kept = append(kept, r)
		}
	}
	v.rowsBy[res] = kept
	if strings.HasPrefix(id, pendingPrefix) {
		v.drop(res, id)
		return nil
	}
	v.drop(res, id) // a patch of a record that is now removed is pointless
	v.actions = append(v.actions, &action{kind: actRemove, resource: res, id: id})
	return nil
}

func (v *view) drop(res, id string) {
	kept := v.actions[:0]
	for _, a := range v.actions {
		if a.resource == res && a.id == id && a.kind != actRemove {
			continue
		}
		kept = append(kept, a)
	}
	v.actions = kept
}

func (v *view) patch(res, id string, fields map[string]any) {
	for _, r := range v.rowsBy[res] {
		if r[".id"] == id {
			for k, val := range fields {
				r[k] = val
			}
		}
	}
	for _, a := range v.actions {
		if a.resource == res && a.id == id && (a.kind == actPatch || a.kind == actCreate) {
			for k, val := range fields {
				a.fields[k] = val
			}
			return
		}
	}
	v.actions = append(v.actions, &action{kind: actPatch, resource: res, id: id, fields: copyFields(fields)})
}

func (v *view) setSingle(res string, row Row, fields map[string]any) {
	for k, val := range fields {
		row[k] = val
	}
	for _, a := range v.actions {
		if a.resource == res && a.kind == actSingle {
			for k, val := range fields {
				a.fields[k] = val
			}
			return
		}
	}
	v.actions = append(v.actions, &action{kind: actSingle, resource: res, fields: copyFields(fields)})
}

func copyFields(f map[string]any) map[string]any {
	out := make(map[string]any, len(f))
	for k, v := range f {
		out[k] = v
	}
	return out
}

func (v *view) apply(ctx context.Context, dev Device) error {
	for _, a := range v.actions {
		var err error
		switch a.kind {
		case actPatch:
			err = dev.PatchItem(ctx, a.resource, a.id, a.fields)
		case actSingle:
			err = dev.SetSingleton(ctx, a.resource, a.fields)
		case actCreate:
			_, err = dev.Create(ctx, a.resource, a.fields)
		case actRemove:
			err = dev.Remove(ctx, a.resource, a.id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// build returns the field map shared by every leaf update that names the same
// record key. commit runs once, from finish, after all updates are planned.
// A later call with the same key reuses the first commit.
func (v *view) build(key string, commit func(fields map[string]any) error) map[string]any {
	return v.buildAt(buildNormal, key, commit)
}

func (v *view) buildAt(prio int, key string, commit func(fields map[string]any) error) map[string]any {
	for _, b := range v.builders {
		if b.key == key {
			return b.fields
		}
	}
	b := &builder{key: key, prio: prio, fields: map[string]any{}, commit: commit}
	v.builders = append(v.builders, b)
	return b.fields
}

// finish runs every builder's commit. Deletes were planned before updates, so
// a delete and a create of the same record in one Set arrive in that order.
func (v *view) finish() error {
	sort.SliceStable(v.builders, func(i, j int) bool { return v.builders[i].prio < v.builders[j].prio })
	for _, b := range v.builders {
		if err := b.commit(b.fields); err != nil {
			return err
		}
	}
	v.builders = nil
	return nil
}
