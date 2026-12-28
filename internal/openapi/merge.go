package openapi

import (
	"cmp"
	"reflect"
)

// merge merges the schema's own keywords with the schemas of its allOf and
// its reference into one schema. The first title and description stay,
// the schema's own first. The required lists join, and the properties
// join when each one that two members name is the same in both. Any other
// keyword that two members give different values is a combination one
// tool cannot describe. The schema is readOnly when one member is. Each
// entry the merge copies counts against the work limit. The properties
// and the required names of later members join the first ones in place,
// once those are copied, so a merge takes time in proportion to its
// members and not to their square.
func (r *reader) merge(own converted, parts []converted) converted {
	if len(mapOf(own.v)) == 0 && len(parts) == 1 {
		p := parts[0]
		p.notes |= own.notes
		p.guessed = joinNames(own.guessed, p.guessed...)
		p.readOnly = p.readOnly || own.readOnly
		p.own = own.own
		p.encoding, p.media = cmp.Or(own.encoding, p.encoding), cmp.Or(own.media, p.media)
		return p
	}
	out := map[string]any{}
	c := converted{v: out}
	var props map[string]any // the joined properties, once a second member names some
	var names union          // the joined required names, once a second member names some
	for _, m := range append([]converted{own}, parts...) {
		c.add(m, 0)
		c.readOnly = c.readOnly || m.readOnly
		c.dropped = append(c.dropped, m.dropped...)
		c.encoding, c.media = cmp.Or(c.encoding, m.encoding), cmp.Or(c.media, m.media)
		mm, ok := m.v.(map[string]any)
		if !ok {
			return converted{fail: reasonCombine}
		}
		for _, k := range sortedKeys(mm) {
			r.work++
			val := mm[k]
			old, has := out[k]
			switch {
			case !has:
				out[k] = val
			case k == "description" || k == "title":
			case k == "required":
				out[k] = names.join(r, old, val)
			case k == "properties":
				if props == nil {
					if props = r.copyProps(old); props == nil {
						return converted{fail: reasonCombine}
					}
					out[k] = props
				}
				if why := r.addProps(props, val); why != "" {
					return converted{fail: why}
				}
			default:
				if why := r.same(old, val); why != "" {
					return converted{fail: why}
				}
			}
		}
		if r.work > r.workLimit {
			return converted{fail: reasonBudget}
		}
	}
	c.own = own.own + int64(len(out)+len(props)+len(names.list))
	return c
}

// copyProps answers a new properties mapping that holds a, or nil when a
// is no mapping, and counts the entries it copies.
func (r *reader) copyProps(a any) map[string]any {
	am := mapOf(a)
	if am == nil {
		return nil
	}
	out := make(map[string]any, len(am))
	for k, v := range am {
		out[k] = v
	}
	r.work += int64(len(am))
	return out
}

// addProps adds the properties b to props, and answers why not when b is
// no mapping or names a property that props holds differently.
func (r *reader) addProps(props map[string]any, b any) string {
	bm := mapOf(b)
	if bm == nil {
		return reasonCombine
	}
	for _, k := range sortedKeys(bm) {
		r.work++
		if old, has := props[k]; has {
			if why := r.same(old, bm[k]); why != "" {
				return why
			}
			continue
		}
		props[k] = bm[k]
	}
	return ""
}

// union is the required names a merge joins: the list and the set of the
// texts in it, built when a second member names some.
type union struct {
	list []any
	set  map[string]bool
}

// join answers the list a with the entries of b it lacks, a being the first
// member's list or the one join answered before. A text is looked up in
// the set, so two lists join in time in proportion to their length. An
// entry that is not a text is kept as it is, for the manifest to refuse.
func (u *union) join(r *reader, a, b any) []any {
	if u.set == nil {
		n := len(listOf(a)) + len(listOf(b))
		u.set, u.list = make(map[string]bool, n), make([]any, 0, n)
		u.add(r, a)
	}
	u.add(r, b)
	return u.list
}

// add appends each entry of the list v that the union lacks, and counts
// each entry against the work limit.
func (u *union) add(r *reader, v any) {
	for _, e := range listOf(v) {
		r.work++
		if s, ok := e.(string); ok {
			if u.set[s] {
				continue
			}
			u.set[s] = true
		}
		u.list = append(u.list, e)
	}
}

// same answers "" when a and b are equal, and otherwise why the merge
// fails: they differ, or comparing them passed the file's budget.
func (r *reader) same(a, b any) string {
	if r.equal(a, b) {
		return ""
	}
	if r.work > r.workLimit {
		return reasonBudget
	}
	return reasonCombine
}

// equal compares two converted values, counting each value it visits
// against the work limit, because two unfolded references can be far
// larger than the file. A shared mapping is equal to itself without a
// visit.
func (r *reader) equal(a, b any) bool {
	if r.work++; r.work > r.workLimit {
		return false
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		if reflect.ValueOf(x).UnsafePointer() == reflect.ValueOf(y).UnsafePointer() {
			return true
		}
		for _, k := range sortedKeys(x) {
			if yv, ok := y[k]; !ok || !r.equal(x[k], yv) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !r.equal(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	switch b.(type) {
	case map[string]any, []any:
		return false
	}
	return a == b
}
