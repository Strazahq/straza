package manager

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"
)

// params checks the parameters of a tool against the places its path names,
// which count only when pathOK holds.
func (c *restCheck) params(t *RestTool, tool string, places map[string]bool, pathOK bool) {
	if n := len(t.Params); n > maxRestParams {
		c.fail("the tool %s has %d parameters, and the limit is 64. Keep the parameters an agent needs and leave out the rest", tool, n)
	}
	keys := make([]string, 0, len(t.Params))
	for k := range t.Params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	wire := map[string]string{}
	for _, k := range keys {
		p, pk := t.Params[k], shownName(k, argumentRe)
		switch {
		case k == "body":
			c.fail("the parameter body of the tool %s takes the name of the body argument. Rename the key, and set name: body when the API calls the parameter body", tool)
		case !argumentRe.MatchString(k):
			c.fail("the parameter %s of the tool %s has a key that is not a valid argument name. Write up to 64 letters, digits, underscores or hyphens that start with a letter or underscore, and set name to the name on the wire when it differs", pk, tool)
		}
		if p.In != "path" && p.In != "query" && p.In != "header" {
			c.fail("the parameter %s of the tool %s has in %s. Write path, query or header", pk, tool, quoteCut(p.In))
		}
		c.wireName(p, k, pk, tool, wire)
		words := typeWords(p.Type)
		if words == "" {
			c.fail("the parameter %s of the tool %s has the type %s. Write string, integer, number or boolean", pk, tool, quoteCut(p.Type))
		}
		if p.List != "" {
			if p.List != "repeat" && p.List != "comma" {
				c.fail("the parameter %s of the tool %s has list %s. Write repeat to send the name once for each entry, or comma to join the entries with commas", pk, tool, quoteCut(p.List))
			} else if p.In != "query" {
				c.fail("the parameter %s of the tool %s sets list, and only a query parameter can be a list. Remove list, or move the parameter to the query", pk, tool)
			}
		}
		if p.Slashes {
			if whole, named := places[k]; p.In != "path" || p.Type != "string" || p.List != "" {
				c.fail("the parameter %s of the tool %s sets slashes, which only a path parameter of type string without list may set. Remove slashes", pk, tool)
			} else if named && !whole {
				c.fail("the parameter %s of the tool %s sets slashes, and its place {%[1]s} shares a path segment with other text. Give the place a segment of its own, or remove slashes", pk, tool)
			}
		}
		if p.In == "path" && p.Fixed == nil && !p.Required {
			c.fail("the parameter %s of the tool %s is in: path without required: true, and a path cannot leave a place empty. Add required: true, or set fixed", pk, tool)
		}
		if n := utf8.RuneCountInString(p.Description); n > 512 {
			c.fail("the parameter %s of the tool %s has a description of %d characters, and the limit is 512. Shorten it", pk, tool, n)
		} else if f := textFault(p.Description, false); f != "" {
			c.fail("the parameter %s of the tool %s has a description that %s. Remove it", pk, tool, f)
		}
		c.values(p, pk, tool, words)
		if _, placed := places[k]; pathOK && p.In == "path" && !placed {
			c.fail("the parameter %s of the tool %s is in: path, and request.path has no place {%[1]s} for it. Add the place to the path, or move the parameter to the query", pk, tool)
		}
	}
	if !pathOK {
		return
	}
	names := make([]string, 0, len(places))
	for name := range places {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if p, ok := t.Params[name]; !ok || p.In != "path" {
			c.fail("the tool %s has the place {%s} in request.path, and no path parameter of that key fills it. Add the parameter under params with in: path, or remove the place", tool, name)
		}
	}
	c.fixedSegments(t, tool)
}

// fixedSegments refuses a segment of the path whose places fixed values
// fill to . or .., with each %2e of its own text read as a dot. A fixed
// value counts as it is, because the platform encodes every character of
// it but a letter, a digit and -._~.
func (c *restCheck) fixedSegments(t *RestTool, tool string) {
	for _, seg := range strings.Split(t.Request.Path[1:], "/") {
		filled, rest, ok := "", seg, strings.Contains(seg, "{")
		for ok && rest != "" && len(filled) <= 2 {
			open := strings.IndexByte(rest, '{')
			if open < 0 {
				filled += dotDecoder.Replace(rest)
				break
			}
			end := strings.IndexByte(rest, '}')
			var v string
			v, ok = t.Params[rest[open+1:end]].Fixed.(string)
			filled += dotDecoder.Replace(rest[:open]) + v
			rest = rest[end+1:]
		}
		if ok && (filled == "." || filled == "..") {
			c.fail("the tool %s has a request.path whose segment %s becomes %s with its fixed values, which a client or a proxy would resolve away. Change the path or the fixed value", tool, plainShown(seg), filled)
		}
	}
}

// dotDecoder writes each %2e of a path as the dot a client reads it as.
var dotDecoder = strings.NewReplacer("%2e", ".", "%2E", ".")

// dotSegment reports whether a segment without a place reads as . or ..
// once its %2e are decoded. Such a segment is at most six bytes long.
func dotSegment(seg string) bool {
	if len(seg) > 6 || strings.Contains(seg, "{") {
		return false
	}
	d := dotDecoder.Replace(seg)
	return d == "." || d == ".."
}

// pathFault answers the first character of a path without places that a
// URL path cannot carry as it is, or "" when it holds none.
func pathFault(p string) string {
	for j := 0; j < len(p); {
		switch ch := p[j]; {
		case ch == '%' && j+2 < len(p) && isHex(p[j+1]) && isHex(p[j+2]):
			j += 3
		case ch == '/' || ch != '%' && ch < utf8.RuneSelf && pathChar(ch):
			j++
		default:
			r, _ := utf8.DecodeRuneInString(p[j:])
			return string(r)
		}
	}
	return ""
}

// wireName checks the name parameter k sends on the wire, the key when it
// sets no name, and records it in wire, which maps a place and a name to
// the first key that sends it.
func (c *restCheck) wireName(p RestParam, k, pk, tool string, wire map[string]string) {
	eff := k
	if p.Name != "" {
		eff = p.Name
		switch {
		case p.In == "path":
			c.fail("the parameter %s of the tool %s sets name, and a path parameter has no name on the wire. Remove name, or rename the key and its place", pk, tool)
		case p.In == "query" && !queryNameRe.MatchString(p.Name):
			c.fail("the parameter %s of the tool %s has the query name %s, which a query cannot carry as it is. Write 1 to 128 printable ASCII characters without space, &, = and #", pk, tool, quoteCut(p.Name))
			return
		}
	}
	id := p.In + " " + eff
	if p.In == "query" && eff == "_method" {
		c.fail("the parameter %s of the tool %s is sent as _method, which some web frameworks read as the request's real method, so the tool would run under another method than the one a person reviewed. Remove it", pk, tool)
	}
	if p.In == "header" {
		low := strings.ToLower(eff)
		switch {
		case len(eff) > 64 || !httpTokenRe.MatchString(eff):
			c.fail("the parameter %s of the tool %s has the header name %s, which is not a header name. Write 1 to 64 letters, digits or the characters !#$%%&'*+-.^_`|~", pk, tool, quoteCut(eff))
			return
		case overrideHeaders[low]:
			c.fail("the parameter %s of the tool %s sends the header %s, which makes an API run the request under another method than the tool says, so a read could delete. Remove the parameter", pk, tool, eff)
		case refusedHeaders[low]:
			c.fail("the parameter %s of the tool %s sends the header %s, which carries a credential or frames the request, so only Straza sets it. Remove the parameter", pk, tool, eff)
		case low == c.inject:
			c.fail("the parameter %s of the tool %s sends the header %s, which carries the server's credential under credential.inject.name. Remove the parameter, or send the secret under another name", pk, tool, eff)
		}
		id = "header " + low
	}
	if p.In != "query" && p.In != "header" {
		return
	}
	if first, ok := wire[id]; ok {
		c.fail("the parameter %s of the tool %s sends the same %s name %s as the parameter %s. Keep one of them", pk, tool, p.In, eff, shownName(first, argumentRe))
		return
	}
	wire[id] = k
}

// values checks the enum and the fixed value of p, whose type words are
// words, or "" for a type it does not know.
func (c *restCheck) values(p RestParam, pk, tool, words string) {
	if p.fixedNone {
		c.fail("the parameter %s of the tool %s sets fixed with no value, so the parameter would not be fixed and an agent could set it. Write the value, or remove fixed", pk, tool)
	}
	if p.Enum != nil {
		if len(p.Enum) == 0 {
			c.fail("the parameter %s of the tool %s has an empty enum. List the values the parameter may take, or remove enum", pk, tool)
		}
		for _, v := range p.Enum {
			if c.dated(v, "enum", pk, tool) {
				break
			}
			if f, typed := valueFault(v, p.Type, 256, "256"); !typed {
				c.fail("the parameter %s of the tool %s has an enum value that is not %s. List values of the parameter's type", pk, tool, words)
				break
			} else if f != "" {
				c.fail("the parameter %s of the tool %s has an enum value %s", pk, tool, f)
				break
			}
			if c.carried(p, v, "enum", pk, tool) {
				break
			}
		}
	}
	if p.Fixed == nil {
		return
	}
	if p.Required {
		c.fail("the parameter %s of the tool %s sets fixed beside required, and a fixed parameter leaves the tool's input. Remove required", pk, tool)
	}
	if p.Enum != nil {
		c.fail("the parameter %s of the tool %s sets fixed beside enum, and a fixed parameter leaves the tool's input. Remove enum", pk, tool)
	}
	fixed := []any{p.Fixed}
	if p.List != "" {
		list, ok := p.Fixed.([]any)
		if !ok || len(list) == 0 {
			c.fail("the parameter %s of the tool %s is a list, and its fixed value is not a list of one or more values. Write fixed as a list, such as [a, b]", pk, tool)
			return
		}
		fixed = list
	}
	for _, v := range fixed {
		if c.dated(v, "fixed", pk, tool) {
			return
		}
		if f, typed := valueFault(v, p.Type, 1024, "1,024"); !typed {
			c.fail("the parameter %s of the tool %s has a fixed value that is not %s. Write a value of the parameter's type", pk, tool, words)
			return
		} else if f != "" {
			c.fail("the parameter %s of the tool %s has a fixed value %s", pk, tool, f)
			return
		}
		if c.carried(p, v, "fixed", pk, tool) {
			return
		}
	}
}

// valueFault reports whether v is a value of the parameter type typ, and
// for a string words what is wrong with it, or "": more than limit
// characters, which limitWords writes, or a character the text rule
// refuses on one line. A type the rules do not know takes every value.
func valueFault(v any, typ string, limit int, limitWords string) (string, bool) {
	if typeWords(typ) == "" {
		return "", true
	}
	if !valueOf(v, typ) {
		return "", false
	}
	s, _ := v.(string)
	if n := utf8.RuneCountInString(s); n > limit {
		return fmt.Sprintf("of %d characters, and the limit is %s. Shorten it", n, limitWords), true
	}
	if f := textFault(s, true); f != "" {
		return "that " + f + ". Remove it", true
	}
	return "", true
}

// typeWords answers how a refusal names a value of the parameter type typ,
// or "" for a type the rules do not know.
func typeWords(typ string) string {
	return map[string]string{"string": "a string", "integer": "an integer", "number": "a number", "boolean": "true or false"}[typ]
}

// keywordValue answers how a refusal names the value the body keyword k
// takes, and whether v is such a value.
func keywordValue(k string, v any) (string, bool) {
	switch k {
	case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum":
		return "a number", valueOf(v, "number")
	case "multipleOf":
		f, ok := asNumber(v)
		return "a number above 0", ok && valueOf(v, "number") && f > 0
	case "uniqueItems":
		_, ok := v.(bool)
		return "true or false", ok
	case "format":
		_, ok := v.(string)
		return "a string", ok
	}
	f, ok := asNumber(v)
	return "a whole number of 0 or more", ok && valueOf(v, "integer") && f >= 0
}

// asNumber answers v as a float64 when YAML or JSON decoded it as a number.
func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// valueOf reports whether v, as YAML or JSON decodes it, is a value of the
// parameter type typ. An integer is a finite number without a fraction.
func valueOf(v any, typ string) bool {
	var f float64
	switch n := v.(type) {
	case string:
		return typ == "string"
	case bool:
		return typ == "boolean"
	case int, int64, uint64:
		return typ == "integer" || typ == "number"
	case float64:
		f = n
	default:
		return false
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return false
	}
	return typ == "number" || typ == "integer" && f == math.Trunc(f)
}

// restBodyKeywords are the JSON Schema keywords a tool's body may hold.
var restBodyKeywords = map[string]bool{"type": true, "title": true, "description": true,
	"properties": true, "required": true, "additionalProperties": true, "items": true,
	"enum": true, "const": true, "default": true, "format": true, "minimum": true,
	"maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true, "multipleOf": true,
	"minLength": true, "maxLength": true, "minItems": true, "maxItems": true,
	"minProperties": true, "maxProperties": true, "uniqueItems": true}

// restBodyTypes are the names a body schema's type may hold, and
// restScalarTypes those the encoding form can send as one value.
var (
	restBodyTypes   = map[string]bool{"object": true, "array": true, "string": true, "integer": true, "number": true, "boolean": true, "null": true}
	restScalarTypes = map[string]bool{"string": true, "integer": true, "number": true, "boolean": true, "null": true}
)

// body checks a tool's body: the methods that carry one, its top type
// against the encoding, its files, and every schema in it against the
// keywords of SPEC.md section 9.4.
func (c *restCheck) body(t *RestTool, tool string) {
	if m := t.Request.Method; m == "GET" {
		c.fail("the tool %s has a body on %s, and only POST, PUT, PATCH and DELETE carry one. Remove the body, or move its fields to query parameters", tool, m)
	}
	top, _ := t.Body["type"].(string)
	switch enc := t.Request.Encoding; {
	case enc == "multipart" || enc == "raw" || enc == "related" || markedFile(t.Body): // files checks its shape
	case top != "object" && top != "array":
		c.fail("the tool %s has a body whose type is not object or array. Write type: object for named fields, or type: array for a list", tool)
	case top == "array" && (enc == "form" || enc == "form_brackets"):
		c.fail("the tool %s has a body of type array with the encoding %s, which sends named fields only. Write type: object, or use the encoding json", tool, enc)
	case enc == "form":
		c.form(t.Body, tool)
	}
	if props, _ := t.Body["properties"].(map[string]any); props != nil {
		if _, ok := props["_method"]; ok {
			c.fail("the tool %s has the body field _method, which some web frameworks read as the request's real method, so the tool would run under another method than the one a person reviewed. Remove it", tool)
		}
	}
	c.files(t, tool)
	c.at = c.at[:0]
	c.schema(tool, t.Body, 1)
}

// form checks that the encoding form can send each top-level field of the
// body: a scalar, or a list of scalars.
func (c *restCheck) form(body map[string]any, tool string) {
	props, _ := body["properties"].(map[string]any)
	for _, name := range sortedKeys(props) {
		if s, ok := props[name].(map[string]any); ok && !formScalar(s) && !formList(s) {
			c.fail("the tool %s has the body field %s, which the encoding form cannot send, because form sends only scalars and lists of scalars. Use the encoding form_brackets for nested fields, or json", tool, plainShown(name))
		}
	}
	if s, ok := body["additionalProperties"].(map[string]any); ok && !formScalar(s) {
		c.fail("the tool %s has a body whose additionalProperties is neither true, false nor a scalar schema, which the encoding form cannot send. Use the encoding form_brackets, or json", tool)
	}
}

// formScalar reports whether the schema s names a type and only scalar
// types, such as string or [integer, "null"].
func formScalar(s map[string]any) bool {
	names := typeNames(s["type"])
	for _, n := range names {
		if !restScalarTypes[n] {
			return false
		}
	}
	return len(names) > 0
}

// formList reports whether the schema s is a list of scalars: its type is
// array, alone or with null, and its items are a scalar schema.
func formList(s map[string]any) bool {
	array := false
	for _, n := range typeNames(s["type"]) {
		switch n {
		case "array":
			array = true
		case "null":
		default:
			return false
		}
	}
	items, ok := s["items"].(map[string]any)
	return array && ok && formScalar(items)
}

// typeNames answers the names a schema's type holds, one or a list, or nil
// for a value that is neither.
func typeNames(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		names := make([]string, 0, len(t))
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil
			}
			names = append(names, s)
		}
		return names
	}
	return nil
}

// schema checks one schema of a body at depth, where the body is 1 and
// each step into properties, items or additionalProperties adds one. It
// stops below the deepest level the rule takes, so a deep document costs
// no more than the rule allows. The top type is the body's own rule.
func (c *restCheck) schema(tool string, s map[string]any, depth int) {
	if depth > maxRestBodyDepth {
		c.fail("the tool %s has a body nested deeper than 10 levels at %s. Leave out the deepest fields, or describe them as type: object without properties", tool, bodyPlace{c})
		return
	}
	for _, k := range sortedKeys(s) {
		v := s[k]
		switch k {
		case "type":
			if depth > 1 && !bodyType(v) {
				c.fail("the tool %s has a body type at %s that is not one of object, array, string, integer, number, boolean and null, or a list of distinct names from these. Write one of these names", tool, bodyPlace{c})
			}
		case "title", "description":
			c.bodyText(tool, k, v)
		case "properties":
			props, ok := v.(map[string]any)
			if !ok {
				c.fail("the tool %s has properties at %s that is not a mapping of names to schemas. Write each property as name: schema", tool, bodyPlace{c})
				continue
			}
			for _, name := range sortedKeys(props) {
				if n := utf8.RuneCountInString(name); n < 1 || n > 128 {
					c.fail("the tool %s has a body property name of %d characters at %s, and a name holds 1 to 128. Shorten it", tool, n, bodyPlace{c})
				} else {
					c.bodyString(tool, "property name", name, 128, "128", true)
				}
				c.sub(tool, props[name], depth, "properties", name)
			}
		case "additionalProperties":
			switch v.(type) {
			case bool:
			case map[string]any:
				if looseMark(v) {
					c.fail(restKeywordFault, tool, quoteCut(restFileKey), bodyPlace{c}.String()+".additionalProperties")
				}
				c.sub(tool, v, depth, "additionalProperties")
			default:
				c.fail("the tool %s has additionalProperties at %s that is neither true, false nor a schema. Write one of these", tool, bodyPlace{c})
			}
		case "items":
			if _, ok := v.(map[string]any); !ok {
				c.fail("the tool %s has items at %s that is not one schema. Write one schema, such as {type: string}", tool, bodyPlace{c})
				continue
			}
			c.sub(tool, v, depth, "items")
		case "required":
			l, ok := v.([]any)
			names := typeNames(l)
			if !ok || names == nil {
				c.fail("the tool %s has required at %s that is not a list of property names. Write a list such as [name]", tool, bodyPlace{c})
			}
			for _, name := range names {
				if c.bodyString(tool, "required entry", name, 128, "128", true) {
					break
				}
			}
		case "enum", "const", "default":
			if l, ok := v.([]any); k == "enum" && (!ok || len(l) == 0) {
				c.fail("the tool %s has enum at %s that is not a list of at least one value. List the values the field may take", tool, bodyPlace{c})
				continue
			}
			c.bodyValue(tool, k, v)
		case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf", "minLength", "maxLength",
			"minItems", "maxItems", "minProperties", "maxProperties", "uniqueItems", "format":
			if words, ok := keywordValue(k, v); !ok {
				c.fail("the tool %s has %s at %s that is not %s. Write %s", tool, k, bodyPlace{c}, words, words)
			} else if k == "format" {
				c.bodyString(tool, "format", v.(string), 64, "64", true)
			} else {
				c.bodyValue(tool, k, v)
			}
		case restFileKey: // files checks it
		default:
			if !restBodyKeywords[k] {
				c.fail(restKeywordFault, tool, quoteCut(k), bodyPlace{c})
			}
		}
	}
}

// sub checks the schema v one step below a schema at depth, at the steps
// that lead to it.
func (c *restCheck) sub(tool string, v any, depth int, steps ...string) {
	c.at = append(c.at, steps...)
	if s, ok := v.(map[string]any); ok {
		c.schema(tool, s, depth+1)
	} else {
		c.fail("the tool %s has a body schema at %s that is not a mapping. Write the schema as a mapping, such as {type: string}", tool, bodyPlace{c})
	}
	c.at = c.at[:len(c.at)-len(steps)]
}

// bodyText checks a schema's title or description: text, within its limit
// and under the text rule.
func (c *restCheck) bodyText(tool, key string, v any) {
	limit, words := 1024, "1,024"
	if key == "title" {
		limit, words = 256, "256"
	}
	if s, ok := v.(string); !ok {
		c.fail("the tool %s has a body %s at %s that is not text. Write it as a string", tool, key, bodyPlace{c})
	} else {
		c.bodyString(tool, key, s, limit, words, false)
	}
}

// bodyString checks a string of a body that words name against its limit
// and the text rule, and answers whether it refused the string.
func (c *restCheck) bodyString(tool, words, s string, limit int, limitWords string, oneLine bool) bool {
	if n := utf8.RuneCountInString(s); n > limit {
		c.fail("the tool %s has a body %s of %d characters at %s, and the limit is %s. Shorten it", tool, words, n, bodyPlace{c}, limitWords)
	} else if f := textFault(s, oneLine); f != "" {
		c.fail("the tool %s has a body %s at %s that %s. Remove it", tool, words, bodyPlace{c}, f)
	} else {
		return false
	}
	return true
}

// bodyType reports whether v is one type name or a list of distinct ones.
func bodyType(v any) bool {
	names := typeNames(v)
	seen := map[string]bool{}
	for _, n := range names {
		if !restBodyTypes[n] || seen[n] {
			return false
		}
		seen[n] = true
	}
	return len(names) > 0
}

// bodyPlace words where the body walk stands, such as body.properties.a,
// when a refusal is formatted, so a problem past the cap costs no text.
type bodyPlace struct{ c *restCheck }

func (p bodyPlace) String() string {
	var b strings.Builder
	b.WriteString("body")
	for _, step := range p.c.at {
		b.WriteString(".")
		if len(step) > 64 {
			step = strings.ToValidUTF8(step[:61], "") + "..."
		}
		b.WriteString(step)
	}
	return b.String()
}

// plainShown answers s as it is when it is 1 to 64 printable ASCII
// characters without a space or a quote, and quoted otherwise.
func plainShown(s string) string {
	if len(s) == 0 || len(s) > 64 || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' || r == '"' }) {
		return quoteCut(s)
	}
	return s
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
