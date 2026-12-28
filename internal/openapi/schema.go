package openapi

import (
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
	"unsafe"
)

// maxBodyDepth is the manifest's limit on the depth of a body, and maxOpen
// the most references converted inside each other.
const (
	maxBodyDepth = 10
	maxOpen      = 64
	maxSize      = 1 << 62
)

// notes are the marks a conversion leaves for the reviewer, in the order
// noteWords lists them.
type notes uint16

const (
	noteShortened notes = 1 << iota
	noteCut
	notePattern
	noteDeprecated
	noteCredential
	noteSizeSet
	noteSizeText
	noteFileGuess
	noteFileUnsure
	noteFileLeft
	noteForm
	noteHeader
)

var noteWords = []string{"name-shortened", "description-cut", "pattern-dropped", "deprecated", "credential-parameter-dropped",
	"file-size-set", "file-size-from-text", "file-guessed", "file-unsure", "file-left-out", "form-simplified", "header-not-sent"}

// noteSentences word each note for the reviewer in the manifest, but for
// the two that name an argument or a header (noteSentence).
var noteSentences = map[string]string{
	"name-shortened":               "The name was shortened.",
	"description-cut":              "The description was cut.",
	"pattern-dropped":              "A pattern of the file was dropped.",
	"deprecated":                   "The file marks it deprecated.",
	"credential-parameter-dropped": "A parameter that carries the credential was dropped.",
	"file-size-set":                "The OpenAPI file gives no size limit, so Straza set 100 MB.",
	"file-size-from-text":          "The size limit was read from a description.",
	"file-unsure":                  "A field may take a file, but this tool sends it as text.",
	"file-left-out":                "The API also takes a file with this call, but this tool sends none.",
	"form-simplified":              "A list or an object of the form became one value.",
}

// list answers the words of the notes n holds, or nil for none.
func (n notes) list() []string {
	var out []string
	for i, w := range noteWords {
		if n&(1<<i) != 0 {
			out = append(out, w)
		}
	}
	return out
}

// converted is a schema with its references inlined and the rewrites of
// the manifest done, or the reason it cannot be.
type converted struct {
	v any
	// size is about the bytes the schema takes in a manifest with every
	// reference unfolded, counted without unfolding, so a reference bomb
	// is seen before it is written.
	size  int64
	notes notes
	fail  string
	// capped holds when fail came from too many open references, which
	// depends on where the schema sits, so it is not remembered.
	capped bool
	// readOnly holds for a schema the file marks readOnly, and dropped
	// names the properties that left the schema for it.
	readOnly bool
	dropped  []string
	// encoding and media are the contentEncoding, in lower case, and the
	// contentMediaType of the schema or of a list's items, which the manifest
	// does not take, and marks holds when a schema in it marks a file.
	encoding, media string
	marks           bool
	// guessed names the arguments below it that were guessed to take a file.
	guessed []string
	// own is the entries of the maps and lists this conversion made, which
	// the memo keeps once it stores the conversion.
	own int64
}

// refKey names the conversion of one reference at one body depth. The
// depth is part of it, because the conversion stops below the depth the
// manifest takes, and so is the mode, which says what in it is a file.
type refKey struct {
	ref   string
	depth int
	mode  fileMode
}

// annotations are the keywords dropped without loss: they describe a value
// and do not constrain it.
var annotations = map[string]bool{"discriminator": true, "id": true, "enumDescriptions": true, "enumDeprecated": true,
	"annotations": true, "example": true, "examples": true, "readOnly": true, "writeOnly": true,
	"deprecated": true, "externalDocs": true, "xml": true, "$comment": true, "$schema": true,
	"$id": true, "$anchor": true, "$defs": true}

// schemaKey names the conversion of one mapping of the file at one body
// depth. The mapping is named by its address, which the key holds alive,
// so a mapping that references or aliases reach many times converts once.
type schemaKey struct {
	m     unsafe.Pointer
	depth int
	mode  fileMode
}

// schema converts the schema v at the body depth depth, where the body is 1
// and each step into properties, items or additionalProperties adds one.
// It inlines references, merges allOf, turns nullable and an anyOf or a
// oneOf of one schema and null into a type with null, drops annotations
// and pattern, drops each readOnly property with its name in required, and
// keeps every other keyword for the manifest to judge. Below the deepest
// level the manifest takes it writes an empty schema, which the manifest
// refuses with its own words. Each call counts against the work limit.
// The conversion of a mapping is remembered for its depth, and the maps it
// made are charged to the budget when it is stored, for good: a store that
// does not fit stops Read.
func (r *reader) schema(v any, depth int) converted {
	if r.spend(1); r.over() {
		return converted{fail: reasonBudget}
	}
	if depth > maxBodyDepth {
		return converted{v: map[string]any{}, size: 2}
	}
	s, ok := v.(map[string]any)
	if !ok {
		return converted{v: v, size: r.rawSize(v)}
	}
	key := schemaKey{reflect.ValueOf(s).UnsafePointer(), depth, r.mode}
	if c, ok := r.seen[key]; ok {
		return c
	}
	c := r.mapping(s, depth)
	if !c.capped && c.fail != reasonBudget {
		if !r.keep(memoBytes + entryBytes*c.own) {
			return converted{fail: reasonBudget}
		}
		r.seen[key] = c
	}
	return c
}

// mapping converts the schema mapping s at the body depth depth, as schema
// says, and counts each key it reads and each entry it copies.
func (r *reader) mapping(s map[string]any, depth int) converted {
	out := make(map[string]any, len(s))
	c := converted{v: out}
	var parts []converted
	nullable := false
	r.spend(len(s))
	for _, k := range sortedKeys(s) {
		val := s[k]
		var p converted
		switch {
		case k == "$ref" && isString(val):
			p = r.ref(val.(string), depth)
		case k == "allOf" && val != nil:
			list, isList := val.([]any)
			if !isList {
				out[k] = val
				continue
			}
			for _, m := range list {
				if p = r.schema(m, depth); p.fail != "" {
					return p
				}
				parts = append(parts, p)
			}
			continue
		case k == "anyOf" || k == "oneOf":
			p = r.alternative(val, depth)
		case k == "not":
			return converted{fail: reasonCombine}
		case k == "nullable" || k == "x-nullable":
			nullable = nullable || val == true
			continue
		case k == "pattern":
			c.notes |= notePattern
			continue
		case k == "readOnly":
			c.readOnly = val == true
			continue
		case k == "contentEncoding":
			c.encoding = strings.ToLower(text(val))
			continue
		case k == "contentMediaType":
			c.media = text(val)
			continue
		case annotations[k] || strings.HasPrefix(k, "x-"):
			continue
		case k == "properties" && mapOf(val) != nil:
			props := mapOf(val)
			po := make(map[string]any, len(props))
			r.spend(len(props))
			for _, name := range sortedKeys(props) {
				q := r.schema(props[name], depth+1)
				if r.mode == formFiles && depth == 1 && (q.fail == reasonSelf || q.fail == reasonCombine) {
					q = r.fieldAsText(props[name])
				}
				if q.fail != "" {
					return q
				}
				if q.readOnly {
					c.dropped = append(c.dropped, name)
					continue
				}
				own := q.own
				q = r.file(name, q, depth)
				c.own += q.own - own // the entries of the mark
				po[name] = q.v
				r.textWork(name)
				c.add(q, jsonLen(name)+4)
			}
			out[k] = po
			c.own += int64(len(po))
			c.size = sat(c.size, int64(len(k))+4)
			continue
		case k == "items" && mapOf(val) != nil:
			q := r.schema(val, depth+1)
			if q.fail != "" {
				return q
			}
			out[k] = q.v
			c.encoding, c.media = q.encoding, q.media
			c.add(q, int64(len(k))+4)
			continue
		case k == "additionalProperties" && mapOf(val) != nil:
			q := r.extra(val, depth+1)
			if q.fail != "" {
				return q
			}
			out[k] = q.v
			c.add(q, int64(len(k))+4)
			continue
		case (k == "description" || k == "title") && isString(val):
			limit := 1024
			if k == "title" {
				limit = 256
			}
			t := val.(string)
			r.textWork(t)
			if k == "description" {
				t = lineFeeds(t)
			}
			t, cut := cutText(t, limit)
			if cut {
				c.notes |= noteCut
			}
			out[k] = t
			c.size = sat(c.size, jsonLen(t)+int64(len(k))+6)
			continue
		default:
			out[k] = val
			r.textWork(k)
			c.size = sat(c.size, sat(jsonLen(k)+4, r.rawSize(val)))
			continue
		}
		if p.fail != "" {
			return p
		}
		parts = append(parts, p)
	}
	exclusiveBounds(out)
	c.own += int64(len(out))
	if len(parts) > 0 {
		c = r.merge(c, parts)
	}
	if c.fail == "" && len(c.dropped) > 0 && mapOf(c.v) != nil {
		if c.v = r.withoutRequired(mapOf(c.v), c.dropped, &c.own); r.over() {
			return converted{fail: reasonBudget}
		}
	}
	if nullable && c.fail == "" {
		c = r.withNull(c)
	}
	return c
}

// withoutRequired answers s without the names in required that left its
// properties as readOnly, in a new mapping when one leaves, because s may
// be shared. It counts each name it reads and each entry it copies, and
// adds the entries it made to own. The caller stops on over.
func (r *reader) withoutRequired(s map[string]any, dropped []string, own *int64) map[string]any {
	props := mapOf(s["properties"])
	required := listOf(s["required"])
	if r.spend(len(dropped) + len(required)); r.over() {
		return s
	}
	gone := make(map[string]bool, len(dropped))
	for _, name := range dropped {
		gone[name] = true
	}
	var keep []any
	for _, e := range required {
		if name, _ := e.(string); !gone[name] || props[name] != nil {
			keep = append(keep, e)
		}
	}
	if len(keep) == len(listOf(s["required"])) {
		return s
	}
	r.spend(len(s))
	out := make(map[string]any, len(s))
	for k, v := range s {
		out[k] = v
	}
	delete(out, "required")
	if keep != nil {
		out["required"] = keep
	}
	*own += int64(len(out) + len(keep))
	return out
}

// lineFeeds answers a description with each carriage return, alone or
// before a line feed, written as a line feed, which the text rule takes.
func lineFeeds(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// add counts the schema q and the bytes of its key into c.
func (c *converted) add(q converted, key int64) {
	c.size = sat(c.size, sat(q.size, key))
	c.notes |= q.notes
	c.marks = c.marks || q.marks
	c.guessed = joinNames(c.guessed, q.guessed...)
}

// extra converts the schema v of additionalProperties, below which no mark
// may stand, because the manifest would not name the argument.
func (r *reader) extra(v any, depth int) converted {
	defer func(mode fileMode) { r.mode = mode }(r.mode)
	if r.mode == jsonFiles {
		r.mode = looseFiles
	}
	q := r.schema(v, depth)
	if q.fail != "" {
		return q
	}
	return r.file("", q, depth)
}

// fieldAsText answers a stand-in for the field v of a form whose schema no
// tool can describe, because a form sends such a field as JSON text anyway.
func (r *reader) fieldAsText(v any) converted {
	s, why := r.deref(v)
	if why != "" {
		return converted{fail: why}
	}
	out := map[string]any{"type": "object"}
	c := converted{v: out, own: 2, size: 24}
	if desc := text(s["description"]); desc != "" {
		r.textWork(desc)
		t, cut := cutText(lineFeeds(desc), 1024)
		if cut {
			c.notes |= noteCut
		}
		out["description"], c.size = t, sat(c.size, jsonLen(t)+20)
	}
	return c
}

// exclusiveBounds rewrites the OpenAPI 3.0 form exclusiveMinimum: true
// beside minimum into the number form the manifest takes, and drops
// exclusiveMinimum: false, and the same for the maximum.
func exclusiveBounds(s map[string]any) {
	for k, bound := range map[string]string{"exclusiveMinimum": "minimum", "exclusiveMaximum": "maximum"} {
		b, isBool := s[k].(bool)
		if !isBool {
			continue
		}
		delete(s, k)
		if m, ok := s[bound]; ok && b {
			s[k] = m
			delete(s, bound)
		}
	}
}

// ref converts the schema the reference names once for each depth, so a
// schema that many places name costs its own size once. A reference met
// again inside its own conversion is a body that refers to itself.
func (r *reader) ref(ref string, depth int) converted {
	key := refKey{ref, depth, r.mode}
	if c, ok := r.memo[key]; ok {
		return c
	}
	if r.open[ref] {
		return converted{fail: reasonSelf}
	}
	if len(r.open) >= maxOpen {
		return converted{fail: reasonCombine, capped: true}
	}
	target, why := r.lookup(ref)
	if why != "" {
		if !r.keep(memoBytes) {
			return converted{fail: reasonBudget}
		}
		r.memo[key] = converted{fail: why}
		return r.memo[key]
	}
	r.open[ref] = true
	c := r.schema(target, depth)
	delete(r.open, ref)
	if !c.capped && c.fail != reasonBudget {
		// The conversion's maps are kept and charged by schema, so the
		// entry here costs only itself.
		if !r.keep(memoBytes) {
			return converted{fail: reasonBudget}
		}
		r.memo[key] = c
	}
	return c
}

// alternative converts an anyOf or a oneOf: one schema, or one schema and
// null, which becomes the schema with null in its type. Every other list
// is one a tool cannot describe.
func (r *reader) alternative(v any, depth int) converted {
	var rest []any
	null := false
	r.spend(len(listOf(v)))
	for _, m := range listOf(v) {
		if t := mapOf(m)["type"]; t == "null" || reflect.DeepEqual(t, []any{"null"}) {
			null = true
		} else {
			rest = append(rest, m)
		}
	}
	if len(rest) != 1 {
		return converted{fail: reasonCombine}
	}
	c := r.schema(rest[0], depth)
	if c.fail != "" || !null {
		return c
	}
	return r.withNull(c)
}

// withNull answers the schema of c that also takes null: null joins its
// type and its enum. A schema without a type takes null already. A const
// cannot take a second value, so such a schema is one a tool cannot
// describe. It copies c's mapping, because that may be shared, and counts
// each entry it copies.
func (r *reader) withNull(c converted) converted {
	s, ok := c.v.(map[string]any)
	if _, isConst := s["const"]; !ok || isConst {
		return converted{fail: reasonCombine}
	}
	r.spend(len(s))
	out := make(map[string]any, len(s)+1)
	for k, v := range s {
		out[k] = v
	}
	c.own += int64(len(out))
	switch t := s["type"].(type) {
	case string:
		if t != "null" {
			out["type"] = []any{t, "null"}
		}
	case []any:
		r.spend(2 * len(t))
		if !slices.Contains(t, any("null")) {
			out["type"] = append(slices.Clone(t), "null")
		}
	}
	if e, ok := s["enum"].([]any); ok {
		r.spend(2 * len(e))
		if !slices.Contains(e, nil) {
			c.own += int64(len(e))
			out["enum"] = append(slices.Clone(e), nil)
		}
	}
	c.v, c.size = out, sat(c.size, 8)
	return c
}

// rawSize answers about the bytes v takes in JSON, each text at the length
// JSON writes it. It counts each value and each key it measures, so a
// value that aliases share many times costs work each time, and answers
// maxSize at once when the work passes its limit.
func (r *reader) rawSize(v any) int64 {
	if r.spend(1); r.over() {
		return maxSize
	}
	switch x := v.(type) {
	case map[string]any:
		n := int64(2)
		for k, e := range x {
			r.textWork(k)
			if n = sat(n, sat(jsonLen(k)+4, r.rawSize(e))); n == maxSize {
				return n
			}
		}
		return n
	case []any:
		n := int64(2)
		for _, e := range x {
			if n = sat(n, r.rawSize(e)+2); n == maxSize {
				return n
			}
		}
		return n
	case string:
		r.textWork(x)
		return jsonLen(x) + 2
	case nil:
		return 4
	}
	return int64(len(text(v))) + 1
}

// jsonLen answers the bytes encoding/json writes for the text s without
// its quotes: <, > and & as six, as the route writes its answer, a quote,
// a backslash, a line feed, a carriage return and a tab as two, any other
// control character, U+2028, U+2029 and each byte that is not UTF-8 as
// six.
func jsonLen(s string) int64 {
	n := int64(0)
	for i := 0; i < len(s); {
		c := s[i]
		if c >= utf8.RuneSelf {
			r, w := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && w == 1 || r == '\u2028' || r == '\u2029' {
				n += 6
			} else {
				n += int64(w)
			}
			i += w
			continue
		}
		switch {
		case c == '"' || c == '\\' || c == '\n' || c == '\r' || c == '\t':
			n += 2
		case c == '<' || c == '>' || c == '&' || c < 0x20:
			n += 6
		default:
			n++
		}
		i++
	}
	return n
}

// sat adds two sizes and stops at maxSize.
func sat(a, b int64) int64 {
	if a > maxSize-b {
		return maxSize
	}
	return a + b
}

func isString(v any) bool { _, ok := v.(string); return ok }

// cutText answers s cut to at most limit characters at the last sentence
// end within them, or at the last space when no sentence ends there, and
// whether it cut.
func cutText(s string, limit int) (string, bool) {
	if utf8.RuneCountInString(s) <= limit {
		return s, false
	}
	end := 0
	for i := 0; i < limit; i++ {
		_, w := utf8.DecodeRuneInString(s[end:])
		end += w
	}
	head := s[:end]
	space := func(i int) bool { return i >= len(s) || strings.IndexByte(" \t\n", s[i]) >= 0 }
	for i := len(head) - 1; i > 0; i-- {
		if strings.IndexByte(".!?", head[i]) >= 0 && space(i+1) {
			return head[:i+1], true
		}
	}
	if i := strings.LastIndexAny(head, " \t\n"); i > 0 {
		return strings.TrimRight(head[:i], " \t\n"), true
	}
	return head, true
}
