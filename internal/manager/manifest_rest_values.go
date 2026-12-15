package manager

import (
	"math"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// UnmarshalYAML decodes a parameter as strictly as the rest of the
// manifest and notes a fixed key whose value is null. Fixed is nil after
// the decode, so any fixed key the mapping or a mapping it merges holds
// was null.
func (p *RestParam) UnmarshalYAML(unmarshal func(any) error) error {
	if err := unmarshal((*restParam)(p)); err != nil || p.Fixed != nil {
		return err
	}
	var n nodeOf
	if unmarshal(&n) == nil && n.node != nil {
		p.fixedNone = holdsKey(n.node, "fixed")
	}
	return nil
}

// restParam is RestParam without its UnmarshalYAML.
type restParam RestParam

// nodeOf holds the node a value decodes from, without decoding it.
type nodeOf struct{ node *yaml.Node }

// UnmarshalYAML keeps n.
func (o *nodeOf) UnmarshalYAML(n *yaml.Node) error {
	o.node = n
	return nil
}

// holdsKey reports whether the mapping n, or a mapping it merges with <<,
// holds key.
func holdsKey(n *yaml.Node, key string) bool {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if n.Kind == yaml.SequenceNode {
		for _, m := range n.Content {
			if holdsKey(m, key) {
				return true
			}
		}
	}
	for i := 0; n.Kind == yaml.MappingNode && i+1 < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Value == key || k.ShortTag() == "!!merge" && holdsKey(n.Content[i+1], key) {
			return true
		}
	}
	return false
}

// dated refuses an enum or fixed value v of a parameter that YAML read as
// a date, key naming which, and answers whether it did.
func (c *restCheck) dated(v any, key, pk, tool string) bool {
	if _, ok := v.(time.Time); ok {
		c.fail("the parameter %s of the tool %s has %s that YAML reads as a date, so it would be stored in another form. Put the value in quotes", pk, tool, valueWords(key))
		return true
	}
	return false
}

// valueWords answers how a refusal names a value of the key fixed or enum.
func valueWords(key string) string {
	if key == "enum" {
		return "an enum value"
	}
	return "a fixed value"
}

// carried refuses an enum or fixed value v of p, key naming which, that
// the request cannot carry as written: a whole number JSON does not carry
// exactly, a path value that would make a segment empty, . or .., and a
// header value that is not plain ASCII. It answers whether it refused v.
func (c *restCheck) carried(p RestParam, v any, key, pk, tool string) bool {
	s, isText := v.(string)
	switch num := wideNumber(v); {
	case num != "":
		c.fail("the parameter %s of the tool %s has the whole number %s, which JSON cannot carry exactly, so the stored document would hold another number. Write a number between -9,007,199,254,740,991 and 9,007,199,254,740,991, or make the parameter a string and quote the value", pk, tool, num)
	case p.In == "path" && isText && dotPart(s, p.Slashes):
		c.fail("the parameter %s of the tool %s fills a place in the path, and its %s value %s would leave a path segment empty or make it . or .., which a client or a proxy resolves away. Write another value", pk, tool, key, quoteCut(s))
	case p.In == "header" && !headerValueRe.MatchString(s):
		c.fail("the parameter %s of the tool %s is a header and has %s with a character other than printable ASCII, a space or a tab, which a request header cannot carry. Write the value in plain ASCII", pk, tool, valueWords(key))
	default:
		return false
	}
	return true
}

// dotPart reports whether a path value s is empty, . or .., or with
// slashes holds a part between slashes that is.
func dotPart(s string, slashes bool) bool {
	if !slashes {
		return s == "" || s == "." || s == ".."
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part == "." || part == ".." {
			return true
		}
	}
	return false
}

// bodyValueWords name a string under the body keywords enum, const and
// default in a refusal.
var bodyValueWords = map[string]string{"enum": "enum value", "const": "const", "default": "default"}

// bodyValue checks the value v of the body keyword key and each value and
// key in it, and answers whether it refused one: a date, a whole number
// JSON does not carry exactly, and a string over 1,024 characters or on
// more than one line or that the text rule refuses.
func (c *restCheck) bodyValue(tool, key string, v any) bool {
	switch x := v.(type) {
	case time.Time:
		c.fail("the tool %s has a value at %s that YAML reads as a date, so it would be stored in another form. Put the value in quotes", tool, keyPlace{c, key})
	case string:
		return c.bodyString(tool, bodyValueWords[key], x, 1024, "1,024", true)
	case []any:
		for _, e := range x {
			if c.bodyValue(tool, key, e) {
				return true
			}
		}
		return false
	case map[string]any:
		for _, k := range sortedKeys(x) {
			if c.bodyString(tool, bodyValueWords[key], k, 1024, "1,024", true) || c.bodyValue(tool, key, x[k]) {
				return true
			}
		}
		return false
	default:
		num := wideNumber(v)
		if num == "" {
			return false
		}
		c.fail("the tool %s has the whole number %s at %s, which JSON cannot carry exactly, so the stored document would hold another number. Write a number between -9,007,199,254,740,991 and 9,007,199,254,740,991", tool, num, keyPlace{c, key})
	}
	return true
}

// keyPlace words the place of the keyword key in the schema the body walk
// stands at, such as body.properties.a.default.
type keyPlace struct {
	c   *restCheck
	key string
}

func (p keyPlace) String() string { return bodyPlace{p.c}.String() + "." + p.key }

// maxExact is 2^53. A float64 holds every whole number below it exactly,
// and 2^53 itself also stands for 2^53+1, which YAML and JSON readers
// round to it, so the safe range ends one below.
const maxExact = 1 << 53

// wideNumber answers the text of v when it is a whole number of 2^53 or
// more either way, and "" for any other value. An infinite or NaN float
// counts as none, because the storable check refuses it.
func wideNumber(v any) string {
	switch n := v.(type) {
	case int:
		if n <= -maxExact || n >= maxExact {
			return strconv.Itoa(n)
		}
	case int64:
		if n <= -maxExact || n >= maxExact {
			return strconv.FormatInt(n, 10)
		}
	case uint64:
		if n >= maxExact {
			return strconv.FormatUint(n, 10)
		}
	case float64:
		if a := math.Abs(n); a >= maxExact && a < 1e21 {
			return strconv.FormatFloat(n, 'f', -1, 64)
		} else if a >= 1e21 && !math.IsInf(n, 0) {
			return strconv.FormatFloat(n, 'g', -1, 64)
		}
	}
	return ""
}

// restStored gives the rest block the form its stored JSON reopens to:
// each whole number of a fixed value, an enum and a body as a float64, a
// negative zero as 0, and a collection written empty as absent.
func restStored(r *RestSpec) {
	if len(r.Headers) == 0 {
		r.Headers = nil
	}
	for i := range r.Tools {
		t := &r.Tools[i]
		jsonNumber(t.Body)
		if len(t.ResponseHeaders) == 0 {
			t.ResponseHeaders = nil
		}
		if len(t.Params) == 0 {
			t.Params = nil
		}
		for k, p := range t.Params {
			p.Fixed = jsonNumber(p.Fixed)
			jsonNumber(p.Enum)
			if len(p.Enum) == 0 {
				p.Enum = nil
			}
			t.Params[k] = p
		}
	}
}

// jsonNumber answers v with an int, int64 or uint64 as a float64 and a
// negative zero as 0, and changes the lists and mappings in v in place
// the same way.
func jsonNumber(v any) any {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case uint64:
		return float64(n)
	case float64:
		if n == 0 {
			return 0.0
		}
	case []any:
		for i, e := range n {
			n[i] = jsonNumber(e)
		}
	case map[string]any:
		for k, e := range n {
			n[k] = jsonNumber(e)
		}
	}
	return v
}
