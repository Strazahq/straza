package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// restRefusal is the refusal of a call whose arguments do not fit its tool.
// Nothing was sent. Its text is what the agent reads.
type restRefusal struct{ text string }

// Error answers the refusal's text.
func (r *restRefusal) Error() string { return r.text }

// restRefuse answers the refusal whose middle part is format with args.
func restRefuse(format string, args ...any) *restRefusal {
	return &restRefusal{text: "Straza did not send the call, because " + fmt.Sprintf(format, args...) +
		". Correct the arguments and call the tool again."}
}

// restShown answers text of the agent as a refusal shows it: each
// character a reader cannot see written as its code point by visible, and
// cut at 64 characters.
func restShown(s string) string {
	return restCut(visible(restCut(s, 64)), 64)
}

// restCut answers s cut after n characters.
func restCut(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// The words of a value of a parameter type in a refusal, alone and as a
// list.
var (
	restScalarWords = map[string]string{"string": "a string", "integer": "a whole number", "number": "a number", "boolean": "true or false"}
	restListWords   = map[string]string{"string": "a list of strings", "integer": "a list of whole numbers", "number": "a list of numbers", "boolean": "a list of true or false values"}
)

// restArgs decodes the arguments of a call once, with each number kept as
// its text. They must be one JSON object with nothing after it, and absent
// or empty arguments read as {}. A key the object holds twice reads as its
// last value, which is the one the request carries.
func restArgs(raw json.RawMessage) (map[string]any, *restRefusal) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err == nil {
		if obj, ok := v.(map[string]any); ok {
			if _, err := dec.Token(); err == io.EOF {
				return obj, nil
			}
		}
	}
	return nil, restRefuse("the arguments are not one JSON object")
}

// check checks the decoded arguments in against the tool and answers, for
// each parameter in the order of args, the texts the request sends: the
// fixed value, the argument, or nothing for an absent optional one.
func (p *restPlan) check(in map[string]any) ([][]string, *restRefusal) {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		at, known := p.byKey[k]
		switch {
		case k == "body" && p.body != nil, k == restAddressArg && p.upload != nil:
		case k == "body":
			return nil, restRefuse("the tool %s takes no body", restShown(p.tool.Name))
		case !known:
			return nil, restRefuse("the tool %s takes no argument %s", restShown(p.tool.Name), restShown(k))
		case p.args[at].fixed != nil:
			return nil, restRefuse("the argument %s is fixed by the server and cannot be set", k)
		}
	}
	texts := make([][]string, len(p.args))
	for i := range p.args {
		a := &p.args[i]
		if a.fixed != nil {
			texts[i] = a.fixed
			continue
		}
		if v, given := in[a.key]; given {
			t, r := a.value(v)
			if r != nil {
				return nil, r
			}
			texts[i] = t
		}
		if a.p.Required && len(texts[i]) == 0 {
			return nil, restRefuse("the argument %s is required", a.key)
		}
	}
	if b, given := in["body"]; given && p.body != nil {
		w := &restWalk{}
		// Some web frameworks read a top-level _method as the request's
		// real method, so it is refused whatever the body's schema allows.
		// The first such key in the order of the names is named.
		obj, _ := b.(map[string]any)
		method, found := "", false
		for k := range obj {
			if restMethodKey(k, p.enc) && (!found || k < method) {
				method, found = k, true
			}
		}
		if found {
			return nil, w.refuse("the property %s is not allowed", restShown(method))
		}
		if r := w.check(p.body, b); r != nil {
			return nil, r
		}
	} else if p.bodyRequired {
		return nil, restRefuse("the argument body is required")
	}
	return texts, nil
}

// restMethodKey reports whether the top-level body key k reads as _method
// in the encoding enc. PHP drops the leading spaces of a top-level form
// name and then reads each space, . and unmatched [ as _, so a form body
// also refuses a key that reads as _method that way. A key that is no name
// of a form field is read as it is.
func restMethodKey(k, enc string) bool {
	const method = "_method"
	if enc == "json" || enc == "related" {
		return k == method
	}
	// PHP measures a name up to its first NUL, then drops leading spaces.
	if i := strings.IndexByte(k, 0); i >= 0 {
		k = k[:i]
	}
	if k = strings.TrimLeft(k, " "); len(k) != len(method) {
		return false
	}
	for i := range len(k) {
		c := k[i]
		if c == ' ' || c == '.' || c == '[' {
			c = '_'
		}
		if c != method[i] {
			return false
		}
	}
	return true
}

// value checks the argument v of a against its type, its list, its enum
// and its place, and answers its text, or the text of each entry.
func (a *restArg) value(v any) ([]string, *restRefusal) {
	values, words := []any{v}, restScalarWords[a.p.Type]
	if a.p.List != "" {
		list, ok := v.([]any)
		if words = restListWords[a.p.Type]; !ok {
			return nil, restRefuse("the argument %s must be %s", a.key, words)
		}
		values = list
	}
	texts := make([]string, 0, len(values))
	for _, e := range values {
		s, ok := restArgText(e, a.p.Type)
		if !ok {
			return nil, restRefuse("the argument %s must be %s", a.key, words)
		}
		if a.enum != nil {
			if key, _ := restCanon(nil, e); !a.enum[string(key)] {
				return nil, restRefuse("the argument %s must be one of the values the tool lists", a.key)
			}
		}
		if r := a.placeFault(s); r != nil {
			return nil, r
		}
		// Some servers, IIS among them, read a backslash in a path as a
		// slash, so an argument of ..\.. would reach another path with the
		// credential. A fixed value of the reviewed document may hold one.
		if a.p.In == "path" && strings.Contains(s, `\`) {
			return nil, restRefuse("the argument %s holds a backslash, and it fills a place in the path", a.key)
		}
		texts = append(texts, s)
	}
	return texts, nil
}

// restArgText answers the text an argument v of the parameter type typ
// sends, and whether v is of that type. A string is a JSON string, an
// integer a JSON number without a fraction and an exponent, a number a JSON
// number that reads as a finite float64, and a boolean true or false.
// Nothing is converted from another type, and a number keeps its digits.
func restArgText(v any, typ string) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, typ == "string"
	case bool:
		return strconv.FormatBool(x), typ == "boolean"
	case json.Number:
		s := string(x)
		if typ == "integer" {
			return s, !strings.ContainsAny(s, ".eE")
		}
		f, _ := strconv.ParseFloat(s, 64)
		return s, typ == "number" && !math.IsInf(f, 0)
	}
	return "", false
}

// restDocText answers the text a fixed value v of the document sends, and
// false for a value no parameter takes.
func restDocText(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), !math.IsInf(x, 0) && !math.IsNaN(x)
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case uint64:
		return strconv.FormatUint(x, 10), true
	}
	return "", false
}
