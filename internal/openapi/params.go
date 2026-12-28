package openapi

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/strazahq/straza/internal/manager"
)

// argumentRe is the manifest's rule for a parameter key.
var argumentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

// paramMeta are the fields of a Swagger 2 parameter that are not its schema.
var paramMeta = map[string]bool{"name": true, "in": true, "required": true, "allowEmptyValue": true, "collectionFormat": true, "schema": true}

// paramSet is the parameters of an operation sorted out: all of them
// dereferenced in order and where each sits by place and name, those that
// become arguments, the Swagger 2 body and form fields, whether one
// carried the credential, the names of the path parameters, and why the
// operation stays out when one cannot be read or is a cookie.
type paramSet struct {
	list  []map[string]any
	at    map[string]int
	args  []map[string]any
	body  map[string]any
	form  []map[string]any
	cred  bool
	paths []string
	why   string
}

// derefParams dereferences the parameters v and puts each into list after
// those given, an entry with the place and name of one there replacing
// it. It counts each entry, and answers why when one cannot be read.
func (r *reader) derefParams(v any, list []map[string]any, at map[string]int) ([]map[string]any, map[string]int, string) {
	entries := listOf(v)
	r.spend(len(entries))
	if at == nil {
		at = make(map[string]int, len(entries))
	}
	for _, e := range entries {
		p, why := r.deref(e)
		if why != "" {
			return nil, nil, why
		}
		id := text(p["in"]) + " " + text(p["name"])
		if i, ok := at[id]; ok {
			list[i] = p
			continue
		}
		at[id] = len(list)
		list = append(list, p)
	}
	return list, at, ""
}

// sortParams sorts out the dereferenced parameters list, or keeps why it
// could not be read, and counts each entry.
func (r *reader) sortParams(list []map[string]any, at map[string]int, why string) paramSet {
	s := paramSet{list: list, at: at, why: why}
	r.spend(len(list))
	for _, p := range list {
		in, name := text(p["in"]), text(p["name"])
		if in == "path" {
			s.paths = append(s.paths, name)
		}
		switch {
		case r.carriesCredential(p, in, name):
			s.cred = true
		case in == "cookie":
			if s.why == "" {
				s.why = reasonCookie
			}
		case in == "header" && (strings.EqualFold(name, "Content-Type") || strings.EqualFold(name, "Content-Length")):
		case in == "body":
			s.body = p
		case in == "formData":
			s.form = append(s.form, p)
		default:
			s.args = append(s.args, p)
		}
	}
	return s
}

// params converts the parameters of the path item and of the operation,
// the operation's own winning by name and place. It drops a Content-Type
// and a Content-Length header, which the body sets, and each parameter that
// carries the credential, and it keeps a Swagger 2 body and form fields for body. An
// operation without parameters of its own takes the item's as they were
// sorted out once; one with them copies the item's, counted, and adds its
// own.
func (r *reader) params(dr *draft, op map[string]any, item *pathItem, slashes map[string]bool) string {
	set := item.params
	if own := op["parameters"]; len(listOf(own)) > 0 && set.why == "" {
		r.spend(len(set.list))
		at := make(map[string]int, len(set.at))
		for k, i := range set.at {
			at[k] = i
		}
		list, at, why := r.derefParams(own, slices.Clone(set.list), at)
		set = r.sortParams(list, at, why)
	}
	if set.why != "" {
		return set.why
	}
	if set.cred {
		dr.notes |= noteCredential
	}
	dr.bodyParam, dr.form = set.body, set.form
	if len(set.args) > maxParams {
		return r.tooMany(dr, len(set.args))
	}
	// A path parameter's key is its place in the path, so the other keys
	// keep clear of it.
	if r.spend(len(set.paths)); r.over() {
		return reasonBudget
	}
	taken := make(map[string]bool, len(set.paths))
	for _, name := range set.paths {
		taken[name] = true
	}
	out := map[string]manager.RestParam{}
	for _, p := range set.args {
		if why := r.param(dr, out, taken, p, slashes[text(p["name"])]); why != "" {
			return why
		}
	}
	if len(out) > 0 {
		dr.Rest.Params = out
	}
	return ""
}

// maxParams is the manifest's limit on the parameters of one tool.
const maxParams = 64

// tooMany answers why an operation of n parameters stays out: the
// manifest's refusal of the tool it would be, which manager.CheckRestTool
// words, before any parameter is converted. The check builds and reads a
// stand-in for each of the n, which costs far more than a scan, so each
// counts as 16 elements of work.
func (r *reader) tooMany(dr *draft, n int) string {
	r.spend(16 * n)
	t := dr.Rest
	t.Name, _ = r.name(dr.full, t.Request.Method, t.Request.Path)
	t.Params = make(map[string]manager.RestParam, n)
	for i := range n {
		t.Params["p"+strconv.Itoa(i)] = manager.RestParam{In: "query", Type: "string"}
	}
	return fmt.Sprintf(reasonRefused, manager.CheckRestTool(r.server, t))
}

// carriesCredential reports whether a parameter carries the credential: an
// Authorization header, the parameter of an apiKey scheme, or a token the
// description says is for authentication, which a reviewer confirms.
func (r *reader) carriesCredential(p map[string]any, in, name string) bool {
	low := strings.ToLower(name)
	key := name
	if in == "header" {
		key = low
	}
	switch {
	case in == "header" && (low == "authorization" || low == "proxy-authorization"), r.apiKeys[in+" "+key]:
		return true
	case (in == "query" || in == "header" || in == "formData") && (low == "token" || low == "access_token"):
		r.textWork(text(p["description"]))
		return authWord.MatchString(text(p["description"]))
	}
	return false
}

// authWord matches a description that says a token is for authentication:
// the word authentication or authorization, or auth as a whole word,
// without regard to case.
var authWord = regexp.MustCompile(`(?i)\b(auth|authentication|authorization)\b`)

// param converts one path, query or header parameter into out. A list in
// the query is sent repeated or joined by commas as the file's style says,
// and an object in the query with the deepObject style becomes one
// parameter for each member, sent as name[member]. A shape the manifest
// cannot hold keeps its type, so the manifest refuses it in its words.
func (r *reader) param(dr *draft, out map[string]manager.RestParam, taken map[string]bool, p map[string]any, slashes bool) string {
	in, name, style := text(p["in"]), text(p["name"]), text(p["style"])
	r.textWork(name)
	schema := p["schema"]
	if r.swagger {
		r.spend(len(p))
		schema = swaggerSchema(p)
	} else if schema == nil {
		content := mapOf(p["content"])
		r.spend(len(content))
		if keys := sortedKeys(content); len(keys) > 0 {
			schema = mapOf(content[keys[0]])["schema"]
		}
	}
	c := r.schema(schema, 1)
	switch c.fail {
	case "":
	case reasonSelf, reasonCombine:
		return reasonParam
	default:
		return c.fail
	}
	s := mapOf(c.v)
	r.textWork(text(p["description"]))
	desc := dr.cut(strings.TrimSpace(text(p["description"])), 512)
	cost := sat(c.size, r.paramCost(name, desc, s, in, style))
	if r.over() || sat(r.used, sat(dr.size, cost)) > r.budget {
		return reasonBudget
	}
	dr.size = sat(dr.size, cost)
	dr.notes |= c.notes
	rp := manager.RestParam{In: in, Required: p["required"] == true || in == "path", Slashes: slashes && in == "path"}
	rp.Description = desc
	switch typ := scalarType(s["type"]); {
	case typ == "array" && in == "query":
		rp.List = r.listStyle(p, style)
		if style == "deepObject" {
			name += "[]"
		}
		r.listOf1(&rp, mapOf(s["items"]))
		dr.addParam(out, taken, name, rp)
	case typ == "object" && in == "query" && style == "deepObject":
		props, req := mapOf(s["properties"]), listOf(s["required"])
		// Each member becomes a parameter of the tool, so the manifest's
		// limit holds before any is converted. It also bounds the keys
		// argKey tries for members whose names derive one key.
		if n := len(out) + len(props); n > maxParams {
			return r.tooMany(dr, n)
		}
		if r.spend(len(props) + len(req)); r.over() {
			return reasonBudget
		}
		required := make(map[string]bool, len(req))
		for _, e := range req {
			if name, ok := e.(string); ok {
				required[name] = true
			}
		}
		for _, m := range sortedKeys(props) {
			ms := mapOf(props[m])
			mp := manager.RestParam{In: "query", Required: rp.Required && required[m]}
			r.textWork(text(ms["description"]))
			mp.Description = dr.cut(strings.TrimSpace(text(ms["description"])), 512)
			wire := name + "[" + m + "]"
			if mp.Type, mp.Enum = scalarType(ms["type"]), r.enumOf(ms["enum"]); mp.Type == "array" {
				mp.List, wire = "repeat", wire+"[]"
				r.listOf1(&mp, mapOf(ms["items"]))
			}
			dr.addParam(out, taken, wire, mp)
		}
	default:
		rp.Type, rp.Enum = typ, r.enumOf(s["enum"])
		dr.addParam(out, taken, name, rp)
	}
	return ""
}

// listOf1 makes p a list of the scalar items, or keeps it the type array
// when the items are no scalar or the list style is one the manifest
// cannot send.
func (r *reader) listOf1(p *manager.RestParam, items map[string]any) {
	p.Type, p.Enum = scalarType(items["type"]), r.enumOf(items["enum"])
	if !slices.Contains([]string{"string", "integer", "number", "boolean"}, p.Type) || p.List == "" {
		p.Type, p.List, p.Enum = "array", "", nil
	}
}

// cut answers the description s with its line breaks as line feeds, cut to
// limit characters, and notes a cut.
func (dr *draft) cut(s string, limit int) string {
	s, cut := cutText(lineFeeds(s), limit)
	if cut {
		dr.notes |= noteCut
	}
	return s
}

// listStyle answers how a list in the query is sent: repeat, comma, or ""
// for a style the manifest cannot send.
func (r *reader) listStyle(p map[string]any, style string) string {
	if r.swagger {
		switch text(p["collectionFormat"]) {
		case "multi":
			return "repeat"
		case "", "csv":
			return "comma"
		}
		return ""
	}
	switch style {
	case "", "form":
		if p["explode"] == false {
			return "comma"
		}
		return "repeat"
	case "deepObject":
		return "repeat"
	}
	return ""
}

// paramCost answers about the bytes in JSON of what the parameter name
// with the converted schema s becomes, from the file's values and before
// any is built: one parameter, or one for each member of an object sent
// as a deepObject, each with its wire name twice, its description and its
// enum.
// Each member and each entry of an enum it measures counts as work, and
// it stops at the first member that passes the budget on its own.
func (r *reader) paramCost(name, desc string, s map[string]any, in, style string) int64 {
	enums := func(s map[string]any) int64 { return sat(r.rawSize(s["enum"]), r.rawSize(mapOf(s["items"])["enum"])) }
	wire := jsonLen(name) + 4
	if in == "query" && style == "deepObject" && scalarType(s["type"]) == "object" {
		n := int64(0)
		for m, v := range mapOf(s["properties"]) {
			ms := mapOf(v)
			r.textWork(m)
			if n = sat(n, sat(paramJSON+2*(wire+jsonLen(m))+jsonLen(text(ms["description"])), enums(ms))); n > r.budget || r.over() {
				return maxSize
			}
		}
		return n
	}
	return sat(paramJSON+2*wire+jsonLen(desc), enums(s))
}

// enumOf answers an enum without null, which a parameter cannot send, or
// nil, and counts each entry it copies.
func (r *reader) enumOf(v any) []any {
	r.spend(len(listOf(v)))
	return enumOf(v)
}

// addParam adds p under the wire name as its key, or under a key derived
// from it with the wire name as name when the name is no valid key or is
// taken. A path parameter keeps its name, which is its place.
func (dr *draft) addParam(out map[string]manager.RestParam, taken map[string]bool, wire string, p manager.RestParam) {
	if p.In == "path" {
		out[wire] = p
		return
	}
	key := wire
	if !argumentRe.MatchString(key) || key == "body" || taken[key] {
		key, p.Name = argKey(wire, taken), wire
	}
	taken[key] = true
	out[key] = p
}

// argKey derives a parameter key from a wire name: every run of characters
// a key cannot hold becomes one underscore, a trailing one is dropped, and
// a key taken or named body gets _2, _3 and so on.
func argKey(wire string, taken map[string]bool) string {
	var b strings.Builder
	run := false
	for _, c := range wire {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-' {
			b.WriteRune(c)
			run = false
		} else if !run {
			b.WriteByte('_')
			run = true
		}
	}
	k := b.String()
	if run && len(k) > 1 {
		k = k[:len(k)-1]
	}
	if k == "" || !argumentRe.MatchString(k[:1]) {
		k = "_" + k
	}
	k = cutBytes(k, 64)
	base := k
	for n := 2; k == "body" || taken[k]; n++ {
		suffix := "_" + strconv.Itoa(n)
		k = cutBytes(base, 64-len(suffix)) + suffix
	}
	return k
}

// maxTypes is the most entries a type list holds and is a type. JSON
// Schema names seven types, and a longer list, which an alias can share
// with every parameter for free, is read as no type before it is walked.
const maxTypes = 8

// scalarType answers a schema's type: the one name, or the one name beside
// null in a list, or "", also for a list of more than maxTypes.
func scalarType(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if len(listOf(v)) > maxTypes {
		return ""
	}
	var names []string
	for _, t := range listOf(v) {
		if s := text(t); s != "null" {
			names = append(names, s)
		}
	}
	if len(names) == 1 {
		return names[0]
	}
	return ""
}

// enumOf answers an enum without null, which a parameter cannot send, or
// nil.
func enumOf(v any) []any {
	var out []any
	for _, e := range listOf(v) {
		if e != nil {
			out = append(out, e)
		}
	}
	return out
}

// swaggerSchema answers the schema a Swagger 2 parameter writes on itself.
func swaggerSchema(p map[string]any) map[string]any {
	s := make(map[string]any, len(p))
	for k, v := range p {
		if !paramMeta[k] {
			s[k] = v
		}
	}
	return s
}
