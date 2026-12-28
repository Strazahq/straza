package manager

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// restCanon appends to b one encoding for each JSON value, so two values
// are equal exactly when their encodings are: a number by its value,
// whatever digits spell it, an object with its keys sorted, and a string
// with its length in front. It reports false for a value JSON cannot hold.
func restCanon(b []byte, v any) ([]byte, bool) {
	switch x := v.(type) {
	case nil:
		return append(b, 'n'), true
	case bool:
		if x {
			return append(b, 't'), true
		}
		return append(b, 'f'), true
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return b, false
		}
		return restDecimal(append(b, 'd'), strconv.FormatFloat(x, 'g', -1, 64)), true
	case int:
		return restDecimal(append(b, 'd'), strconv.Itoa(x)), true
	case int64:
		return restDecimal(append(b, 'd'), strconv.FormatInt(x, 10)), true
	case uint64:
		return restDecimal(append(b, 'd'), strconv.FormatUint(x, 10)), true
	case string:
		b = strconv.AppendInt(append(b, 's'), int64(len(x)), 10)
		return append(append(b, ':'), x...), true
	case json.Number:
		return restDecimal(append(b, 'd'), string(x)), true
	case []any:
		b = append(b, '[')
		for _, e := range x {
			var ok bool
			if b, ok = restCanon(b, e); !ok {
				return b, false
			}
		}
		return append(b, ']'), true
	case map[string]any:
		b = append(b, '{')
		for _, k := range sortedKeys(x) {
			b = strconv.AppendInt(append(b, 's'), int64(len(k)), 10)
			b = append(append(b, ':'), k...)
			var ok bool
			if b, ok = restCanon(b, x[k]); !ok {
				return b, false
			}
		}
		return append(b, '}'), true
	}
	return b, false
}

// restDecimal appends to b the value of the decimal number s, which JSON
// or strconv spells, in one form for each value: the sign, the digits
// without leading and trailing zeros, and the power of ten of the last
// digit, so 1, 1.0 and 10e-1 append the same, and then a ;.
func restDecimal(b []byte, s string) []byte {
	neg, digits, exp := restNorm(s)
	if digits == "" {
		return append(b, '0', ';')
	}
	if neg {
		b = append(b, '-')
	}
	b = strconv.AppendInt(append(append(b, digits...), 'e'), exp, 10)
	return append(b, ';')
}

// restNorm splits the decimal number s into its sign, its digits without
// leading and trailing zeros, "" for zero, and the power of ten of the
// last digit. An exponent past 15 digits saturates, which no document
// value reaches.
func restNorm(s string) (bool, string, int64) {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimLeft(s, "+-")
	var exp int64
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e := s[i+1:]
		minus := strings.HasPrefix(e, "-")
		for _, c := range strings.TrimLeft(e, "+-") {
			if exp < 1e15 {
				exp = exp*10 + int64(c-'0')
			}
		}
		if minus {
			exp = -exp
		}
		s = s[:i]
	}
	digits := s
	if whole, frac, ok := strings.Cut(s, "."); ok {
		digits, exp = whole+frac, exp-int64(len(frac))
	}
	digits = strings.TrimLeft(digits, "0")
	trimmed := strings.TrimRight(digits, "0")
	return neg, trimmed, exp + int64(len(digits)-len(trimmed))
}

// restWhole reports whether the JSON number s is a whole number.
func restWhole(s string) bool {
	_, digits, exp := restNorm(s)
	return digits == "" || exp >= 0
}

// restSchema is one compiled schema of a tool's body, with the keywords of
// SPEC.md section 9.4 that assert something.
type restSchema struct {
	types    uint8 // a bit for each name of restTypeNames, 0 for any type
	props    map[string]*restSchema
	required []string
	closed   bool        // additionalProperties is false
	extra    *restSchema // additionalProperties as a schema
	items    *restSchema
	enum     map[string]bool // the canonical form of each value, nil without enum
	konst    *string         // the canonical form of const, nil without it
	bound    [restBounds]float64
	has      [restBounds]bool
	unique   bool
}

// The keywords that bound a value, as indexes of restSchema.bound.
const (
	restMinimum = iota
	restMaximum
	restExclusiveMinimum
	restExclusiveMaximum
	restMultipleOf
	restMinLength
	restMaxLength
	restMinItems
	restMaxItems
	restMinProperties
	restMaxProperties
	restBounds
)

// The type names of a body schema as the bits of restSchema.types, in the
// order of restTypeNames.
const (
	restObject uint8 = 1 << iota
	restArray
	restString
	restInteger
	restNumber
	restBoolean
	restNull
)

var (
	restBoundKeys = [restBounds]string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
		"minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties"}
	restTypeNames = []string{"object", "array", "string", "integer", "number", "boolean", "null"}
	restTypeWords = []string{"an object", "a list", "a string", "a whole number", "a number", "true or false", "null"}
)

// compileSchema compiles the body schema m at depth, where the body is 1
// and each step into properties, items or additionalProperties adds one,
// and reports whether it could: every keyword is one the checker knows,
// with a value of the kind it takes, and the depth is at most 10.
func compileSchema(m map[string]any, depth int) (*restSchema, bool) {
	if depth > maxRestBodyDepth {
		return nil, false
	}
	s := &restSchema{}
	sub := func(v any) (*restSchema, bool) {
		sm, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		return compileSchema(sm, depth+1)
	}
	for k, v := range m {
		ok := true
		switch k {
		case "type":
			names := typeNames(v)
			ok = len(names) > 0
			for _, n := range names {
				if bit := slices.Index(restTypeNames, n); bit >= 0 {
					s.types |= 1 << bit
				} else {
					ok = false
				}
			}
		case "properties":
			props, isMap := v.(map[string]any)
			ok, s.props = isMap, make(map[string]*restSchema, len(props))
			for name, p := range props {
				var c *restSchema
				c, ok = sub(p)
				if !ok {
					break
				}
				s.props[name] = c
			}
		case "required":
			list, isList := v.([]any)
			s.required = typeNames(list)
			ok = isList && len(s.required) == len(list)
		case "additionalProperties":
			if closed, isBool := v.(bool); isBool {
				s.closed = !closed
			} else if s.extra, ok = sub(v); looseMark(v) {
				ok = false
			}
		case "items":
			s.items, ok = sub(v)
		case "enum":
			list, isList := v.([]any)
			ok, s.enum = isList && len(list) > 0, map[string]bool{}
			for _, e := range list {
				key, canon := restCanon(nil, e)
				ok = ok && canon
				s.enum[string(key)] = true
			}
		case "const":
			key, canon := restCanon(nil, v)
			konst := string(key)
			ok, s.konst = canon, &konst
		case "uniqueItems":
			s.unique, ok = v.(bool)
		case "format", "title", "description", "default", restFileKey: // restCheck.files checked the last one
		default:
			ok = s.setBound(k, v)
		}
		if !ok {
			return nil, false
		}
	}
	return s, true
}

// setBound sets the bounding keyword k to v, and reports whether k is one
// and v a finite number of its kind: above 0 for multipleOf, whole and at
// least 0 for a length or a count.
func (s *restSchema) setBound(k string, v any) bool {
	i := slices.Index(restBoundKeys[:], k)
	f, ok := asNumber(v)
	switch {
	case i < 0 || !ok || math.IsInf(f, 0) || math.IsNaN(f):
		return false
	case i == restMultipleOf && f <= 0, i >= restMinLength && (f < 0 || f != math.Trunc(f)):
		return false
	}
	s.bound[i], s.has[i] = f, true
	return true
}

// restWalk checks the body of a call against the body's schema and knows
// the place it stands at, such as body.items[3].name.
type restWalk struct{ steps []restStep }

// restStep is one step of a place: the index of an entry, or -1 and the
// name of a property.
type restStep struct {
	name  string
	index int
}

// refuse answers the refusal of the value at the walk's place, with the
// reason format and args. The place shows at most ten steps.
func (w *restWalk) refuse(format string, args ...any) *restRefusal {
	var b strings.Builder
	b.WriteString("body")
	for i, st := range w.steps {
		switch {
		case i >= 10:
		case st.index >= 0:
			fmt.Fprintf(&b, "[%d]", st.index)
		default:
			b.WriteString("." + restShown(st.name))
		}
	}
	return restRefuse("%s does not fit the tool's body: %s", b.String(), fmt.Sprintf(format, args...))
}

// check checks the value v against the schema s, and the values in it
// against the schemas s names for them, and answers the first refusal.
func (w *restWalk) check(s *restSchema, v any) *restRefusal {
	if s.types != 0 && !restTypeHolds(s.types, v) {
		return w.refuse("it must be %s", restTypeList(s.types))
	}
	if s.enum != nil || s.konst != nil {
		key, _ := restCanon(nil, v)
		if s.enum != nil && !s.enum[string(key)] || s.konst != nil && string(key) != *s.konst {
			return w.refuse("it is not one of the allowed values")
		}
	}
	switch x := v.(type) {
	case json.Number:
		return w.number(s, x)
	case string:
		return w.count(s, utf8.RuneCountInString(x), restMinLength, "it is shorter than allowed", "it is longer than allowed")
	case []any:
		return w.list(s, x)
	case map[string]any:
		return w.object(s, x)
	}
	return nil
}

// count checks the count n of a value against the bounds at least and at
// least plus one, its minimum and its maximum.
func (w *restWalk) count(s *restSchema, n, least int, fewer, more string) *restRefusal {
	switch {
	case s.has[least] && float64(n) < s.bound[least]:
		return w.refuse("%s", fewer)
	case s.has[least+1] && float64(n) > s.bound[least+1]:
		return w.refuse("%s", more)
	}
	return nil
}

// number checks a number against the numeric keywords, which compare it
// as a float64.
func (w *restWalk) number(s *restSchema, x json.Number) *restRefusal {
	if !slices.Contains(s.has[:restMinLength], true) {
		return nil
	}
	f, _ := strconv.ParseFloat(string(x), 64)
	b := s.bound
	switch {
	case s.has[restMinimum] && f < b[restMinimum], s.has[restExclusiveMinimum] && f <= b[restExclusiveMinimum]:
		return w.refuse("it is below the minimum")
	case s.has[restMaximum] && f > b[restMaximum], s.has[restExclusiveMaximum] && f >= b[restExclusiveMaximum]:
		return w.refuse("it is above the maximum")
	case s.has[restMultipleOf] && !restMultiple(f, b[restMultipleOf]):
		return w.refuse("it is not a multiple of the step")
	}
	return nil
}

// restMultiple reports whether f is a whole multiple of step. The
// quotient of two float64 values that stand for decimals, such as 0.3 and
// 0.1, misses the whole number by a few units of its last place, so that
// much counts as whole.
func restMultiple(f, step float64) bool {
	q := f / step
	if math.IsInf(q, 0) || math.IsNaN(q) {
		return false
	}
	return math.Abs(q-math.Round(q)) <= 4*0x1p-52*math.Abs(q)
}

// list checks a list: its count, its entries against uniqueItems, which
// compares their canonical forms in one pass, and each entry against
// items.
func (w *restWalk) list(s *restSchema, x []any) *restRefusal {
	if r := w.count(s, len(x), restMinItems, "it has fewer entries than allowed", "it has more entries than allowed"); r != nil {
		return r
	}
	if s.unique {
		seen := make(map[string]bool, len(x))
		var key []byte
		for _, e := range x {
			key, _ = restCanon(key[:0], e)
			if seen[string(key)] {
				return w.refuse("two of its entries are equal")
			}
			seen[string(key)] = true
		}
	}
	if s.items == nil {
		return nil
	}
	for i, e := range x {
		w.steps = append(w.steps, restStep{index: i})
		if r := w.check(s.items, e); r != nil {
			return r
		}
		w.steps = w.steps[:len(w.steps)-1]
	}
	return nil
}

// object checks an object: its count, its required properties, and each
// property, in the order of the names, against properties or
// additionalProperties.
func (w *restWalk) object(s *restSchema, x map[string]any) *restRefusal {
	if r := w.count(s, len(x), restMinProperties, "it has fewer properties than allowed", "it has more properties than allowed"); r != nil {
		return r
	}
	for _, name := range s.required {
		if _, ok := x[name]; !ok {
			return w.refuse("the property %s is required", restShown(name))
		}
	}
	if s.props == nil && !s.closed && s.extra == nil {
		return nil
	}
	for _, k := range sortedKeys(x) {
		sub, ok := s.props[k]
		switch {
		case ok:
		case s.closed:
			return w.refuse("the property %s is not allowed", restShown(k))
		case s.extra != nil:
			sub = s.extra
		default:
			continue
		}
		w.steps = append(w.steps, restStep{name: k, index: -1})
		if r := w.check(sub, x[k]); r != nil {
			return r
		}
		w.steps = w.steps[:len(w.steps)-1]
	}
	return nil
}

// restTypeHolds reports whether v is of one of the types. A number is an
// integer when its value is whole.
func restTypeHolds(types uint8, v any) bool {
	switch x := v.(type) {
	case map[string]any:
		return types&restObject != 0
	case []any:
		return types&restArray != 0
	case string:
		return types&restString != 0
	case json.Number:
		return types&restNumber != 0 || types&restInteger != 0 && restWhole(string(x))
	case bool:
		return types&restBoolean != 0
	case nil:
		return types&restNull != 0
	}
	return false
}

// restTypeList answers the words of the types, such as a string or null.
func restTypeList(types uint8) string {
	var words []string
	for i, w := range restTypeWords {
		if types&(1<<i) != 0 {
			words = append(words, w)
		}
	}
	if len(words) == 1 {
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}
