package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/jsonlimit"
)

// parse reads raw once into maps, lists and scalars: JSON when IsJSON says
// so, YAML otherwise. It checks the values and
// the depth before it builds anything: JSON on its bytes, YAML on its
// bytes before yaml builds the node tree and then on that tree, every
// node counted, keys too. Every alias of a YAML node shares the one value
// decoded for the node, so the values parse answers are read only: code
// that changes one copies it first. Numbers read as the manifest's parser
// reads them, and every other YAML scalar but true, false and null as its
// text, so a date stays the text it is. The version under info keeps its
// text in either format.
func parse(raw []byte, lim Limits) (any, error) {
	if IsJSON(raw) {
		raw = bytes.TrimPrefix(raw, utf8Mark)
		switch jsonlimit.Scan(raw, lim.Values, lim.Depth) {
		case jsonlimit.Values:
			return nil, errValues(lim)
		case jsonlimit.Depth:
			return nil, errDepth(lim)
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("the file is not valid JSON: %s", cause(err))
		}
		return v, nil
	}
	// One mark can give two nodes, a key and its value, so half the value
	// limit in marks keeps the tree yaml builds within the limit.
	if yamlMarks(raw) > lim.Values/2 {
		return nil, errMarks(lim)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("the file is not valid YAML: %s", cause(err))
	}
	m := measure{lim: lim, done: map[*yaml.Node]extent{}}
	m.walk(&doc, 0)
	if m.err != nil {
		return nil, m.err
	}
	v := fromNode(&doc, map[*yaml.Node]any{})
	if s, ok := versionText(&doc); ok {
		// info may be shared by an alias, so the version goes into a copy,
		// which counts as values. The root is no alias's node, because an
		// alias inside the node it names is refused.
		if info := mapOf(mapOf(v)["info"]); info != nil {
			if m.count(len(info)); m.err != nil {
				return nil, m.err
			}
			cp := make(map[string]any, len(info))
			for k, e := range info {
				cp[k] = e
			}
			cp["version"] = s
			mapOf(v)["info"] = cp
		}
	}
	return v, nil
}

// utf8Mark is the byte order mark some editors put in front of a UTF-8
// file. encoding/json refuses it, so a JSON file is read without it.
var utf8Mark = []byte{0xEF, 0xBB, 0xBF}

// IsJSON reports whether Read takes raw as JSON: its first byte after a
// byte order mark and white space is {. Read takes every other file as
// YAML.
func IsJSON(raw []byte) bool {
	t := bytes.TrimLeft(bytes.TrimPrefix(raw, utf8Mark), " \t\r\n")
	return len(t) > 0 && t[0] == '{'
}

// yamlMarks counts the bytes of raw that can start or separate a YAML
// value: the comma, the colon, the hyphen, the question mark, the opening
// bracket and brace, the line feed, a carriage return that no line feed
// follows, and the line breaks U+0085, U+2028 and U+2029. A count over
// half the value limit refuses the file before yaml builds a node for it.
func yamlMarks(raw []byte) int {
	n := 0
	for i, c := range raw {
		switch {
		case c == ',' || c == ':' || c == '-' || c == '?' || c == '[' || c == '{' || c == '\n':
			n++
		case c == '\r' && (i+1 == len(raw) || raw[i+1] != '\n'):
			n++
		case c == 0x85 && i > 0 && raw[i-1] == 0xC2:
			n++
		case (c == 0xA8 || c == 0xA9) && i > 1 && raw[i-1] == 0x80 && raw[i-2] == 0xE2:
			n++
		}
	}
	return n
}

// extent is what walk knows of an anchored node: the keys of the mapping
// it decodes to, merged keys included, and its height: 0 for a scalar, one
// more than its highest child for a list or a mapping.
type extent struct{ keys, height int }

// measure counts the values of a YAML node tree: every node, the root and
// the mapping keys included, and each key a merge key copies. An alias
// counts as one value, because it shares the value decoded for its node.
type measure struct {
	lim    Limits
	values int
	done   map[*yaml.Node]extent // the anchored nodes walked to their end
	err    error
}

// count adds n values and refuses the file once they pass the limit.
func (m *measure) count(n int) {
	if m.values += n; m.values > m.lim.Values && m.err == nil {
		m.err = errValues(m.lim)
	}
}

// walk counts the values under n, which d lists and mappings enclose, and
// answers its extent. An alias takes the height of its node, which walk
// knows because a node's anchor comes before every alias of it. An alias
// whose node is not done yet sits inside that node and would unfold
// without end, so it passes the depth. A mapping key that is not a scalar
// or an alias of one is refused, so walk and fromNode recurse only into
// values, never deeper than the depth limit.
func (m *measure) walk(n *yaml.Node, d int) extent {
	if m.err != nil {
		return extent{}
	}
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			m.walk(c, d)
		}
		return extent{}
	case yaml.AliasNode:
		e, ok := m.done[n.Alias]
		if !ok || d+e.height > m.lim.Depth {
			m.err = errDepth(m.lim)
		}
		m.count(1)
		return e
	}
	var e extent
	if m.count(1); m.err != nil {
		return e
	}
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		if d+1 > m.lim.Depth {
			m.err = errDepth(m.lim)
			return e
		}
		for i := 0; i < len(n.Content); i++ {
			c := n.Content[i]
			if n.Kind == yaml.MappingNode && i%2 == 0 {
				m.key(c)
				e.keys++
				continue
			}
			ce := m.walk(c, d+1)
			e.height = max(e.height, ce.height)
			if n.Kind == yaml.MappingNode && n.Content[i-1].ShortTag() == "!!merge" {
				merged := m.merged(c, ce)
				m.count(merged)
				e.keys += merged
			}
		}
		e.height++
	}
	if n.Anchor != "" {
		m.done[n] = e
	}
	return e
}

// merged answers the keys a merge key copies from its value v, whose
// extent is ve: a mapping, an alias of one, or a list of those.
func (m *measure) merged(v *yaml.Node, ve extent) int {
	switch v.Kind {
	case yaml.AliasNode, yaml.MappingNode:
		return ve.keys
	case yaml.SequenceNode:
		n := 0
		for _, c := range v.Content {
			if c.Kind == yaml.AliasNode {
				n += m.done[c.Alias].keys
			} else {
				n += len(c.Content) / 2
			}
		}
		return n
	}
	return 0
}

// key counts a mapping key, and refuses one that is not a scalar or an
// alias of one.
func (m *measure) key(k *yaml.Node) {
	s := k
	if k.Kind == yaml.AliasNode {
		s = k.Alias
	}
	if s.Kind != yaml.ScalarNode {
		m.err = errKey
		return
	}
	m.count(1)
	if k.Anchor != "" {
		m.done[k] = extent{}
	}
}

// fromNode builds the value of a YAML node tree that measure took. An
// alias shares the value of its node, which seen holds once built, so
// memory follows the file and not what its aliases unfold to. A merge key
// adds the keys of the mappings it names that the mapping lacks, the first
// named winning.
func fromNode(n *yaml.Node, seen map[*yaml.Node]any) any {
	if v, ok := seen[n]; ok {
		return v
	}
	var v any
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) > 0 {
			v = fromNode(n.Content[0], seen)
		}
	case yaml.AliasNode:
		v = fromNode(n.Alias, seen)
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, c := range n.Content {
			list[i] = fromNode(c, seen)
		}
		v = list
	case yaml.MappingNode:
		v = mappingOf(n, seen)
	case yaml.ScalarNode:
		v = scalarOf(n)
	}
	if n.Anchor != "" {
		seen[n] = v
	}
	return v
}

func mappingOf(n *yaml.Node, seen map[*yaml.Node]any) map[string]any {
	m := make(map[string]any, len(n.Content)/2)
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, val := n.Content[i], n.Content[i+1]
		if k.Kind == yaml.AliasNode {
			k = k.Alias
		}
		switch {
		case k.Kind != yaml.ScalarNode:
		case k.ShortTag() == "!!merge":
			merges = append(merges, val)
		default:
			m[k.Value] = fromNode(val, seen)
		}
	}
	for _, mv := range merges {
		srcs := []any{fromNode(mv, seen)}
		if list, ok := srcs[0].([]any); ok {
			srcs = list
		}
		for _, src := range srcs {
			for k, val := range mapOf(src) {
				if _, ok := m[k]; !ok {
					m[k] = val
				}
			}
		}
	}
	return m
}

func scalarOf(n *yaml.Node) any {
	switch n.ShortTag() {
	case "!!null":
		return nil
	case "!!bool":
		var b bool
		if n.Decode(&b) == nil {
			return b
		}
	case "!!int", "!!float":
		var v any
		if n.Decode(&v) == nil {
			return v
		}
	}
	return n.Value
}

// versionText answers the text of info.version as the file writes it, so
// a version such as 1.0 is not read as the number 1.
func versionText(doc *yaml.Node) (string, bool) {
	if len(doc.Content) == 0 {
		return "", false
	}
	n := doc.Content[0]
	for _, key := range []string{"info", "version"} {
		var next *yaml.Node
		for i := 0; n.Kind == yaml.MappingNode && i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				next = n.Content[i+1]
			}
		}
		if next == nil {
			return "", false
		}
		n = next
	}
	return n.Value, n.Kind == yaml.ScalarNode
}

// mapOf and listOf answer v as a mapping or a list, or nil.
func mapOf(v any) map[string]any { m, _ := v.(map[string]any); return m }

func listOf(v any) []any { l, _ := v.([]any); return l }

// text answers a scalar as its text, and "" for anything else.
func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int, int64, uint64:
		return fmt.Sprint(x)
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

// texts answers the strings of a list, skipping every other value.
func texts(v any) []string {
	var out []string
	for _, e := range listOf(v) {
		if s, ok := e.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// lookup answers the value the reference ref names inside the file, or the
// reason it cannot: a reference to another file, or a place the file does
// not hold.
func (r *reader) lookup(ref string) (any, string) {
	r.textWork(ref)
	if !strings.HasPrefix(ref, "#") {
		return nil, reasonExternal
	}
	missing := fmt.Sprintf(reasonMissing, strconv.Quote(cutBytes(ref, 128)))
	ptr := ref[1:]
	if p, err := url.PathUnescape(ptr); err == nil {
		ptr = p
	}
	var cur any = r.root
	if ptr == "" {
		return cur, ""
	}
	if ptr[0] != '/' {
		return nil, missing
	}
	for _, tok := range strings.Split(ptr[1:], "/") {
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		switch c := cur.(type) {
		case map[string]any:
			v, ok := c[tok]
			if !ok {
				return nil, missing
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(c) {
				return nil, missing
			}
			cur = c[i]
		default:
			return nil, missing
		}
	}
	return cur, ""
}

// deref answers the object v names when v is a reference, following up to
// 32 references in a row, or the reason it cannot. A longer chain reads as
// a place the file does not hold, because it is a loop.
func (r *reader) deref(v any) (map[string]any, string) {
	ref := ""
	for range 32 {
		m := mapOf(v)
		var ok bool
		if ref, ok = m["$ref"].(string); !ok {
			return m, ""
		}
		var why string
		if v, why = r.lookup(ref); why != "" {
			return nil, why
		}
	}
	return nil, fmt.Sprintf(reasonMissing, strconv.Quote(cutBytes(ref, 128)))
}

// cutBytes answers s cut to n bytes at a character boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
