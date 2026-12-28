package openapi

import (
	"bytes"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/manager"
)

// maxTools is the most tools a REST API server holds, and maxHeadLeft the
// most left-out operations the head comment lists.
const (
	maxTools    = 200
	maxHeadLeft = 50
)

// StoppedEarly is the first line of the head comment of a manifest written
// from a read that stopped before the end of the file.
const StoppedEarly = "The reader stopped before the end of the file, so this server may lack operations."

// NoBaseURLError is Manifest's refusal when neither the caller nor the
// file gives the one base address. Servers holds the addresses Read kept,
// for the caller to offer, and Named counts every address the file names,
// the dropped ones too.
type NoBaseURLError struct {
	Servers []string
	Named   int
}

// Error words the refusal by what the file names: no server, an address
// Read dropped, one that is not a plain https address, or several.
func (e *NoBaseURLError) Error() string {
	switch {
	case e.Named == 0 && len(e.Servers) == 0:
		return "the file names no server, so Straza has no base address"
	case e.Named > len(e.Servers):
		return "the file names a server address Straza does not take, so Straza cannot choose the base address"
	case len(e.Servers) == 1:
		return fmt.Sprintf("the file's server address %s is not a plain https address, so Straza cannot use it as the base address", e.Servers[0])
	}
	return fmt.Sprintf("the file names %d servers, so Straza cannot choose the base address", len(e.Servers))
}

// NoNameError is Manifest's refusal when Read was given no server name and
// the file's title gives none.
type NoNameError struct{}

// Error words the refusal.
func (*NoNameError) Error() string { return "the file's title gives no server name" }

// Manifest writes one App manifest of the tools on the rest runtime, under
// the Document's server name, at the base address, or the Document's when
// baseURL is "", with the Document's credential. A head comment names the
// file's title and version and the credential note, and lists the left-out
// operations with their reasons, and a line comment beside a tool words
// its notes. It runs manager.Parse on what it wrote and answers Parse's
// refusal unchanged, so it never answers a document that publish refuses.
func (d *Document) Manifest(tools []Tool, left []LeftOut, baseURL string) ([]byte, error) {
	if len(tools) > maxTools {
		return nil, fmt.Errorf("%d operations are selected, and a REST API server may hold at most 200. Select fewer by tag, path or method", len(tools))
	}
	if d.Name == "" {
		return nil, &NoNameError{}
	}
	if baseURL == "" {
		baseURL = d.BaseURL
	}
	if baseURL == "" {
		return nil, &NoBaseURLError{Servers: d.Servers, Named: d.named}
	}
	if u, err := url.Parse(baseURL); err != nil || u.Scheme != "https" {
		return nil, fmt.Errorf("the base address %s is not an https address, and a REST API server needs one", baseURL)
	}
	doc := document(d.Name, d.Version, baseURL, tools, d.Credential)
	doc.Content[0].HeadComment = d.head(left)
	out, err := encode(doc)
	if err != nil {
		return nil, err
	}
	if _, err := manager.Parse(out); err != nil {
		return nil, err
	}
	return out, nil
}

// head answers the head comment: StoppedEarly when Read stopped before the
// end of the file, the title and version, the credential note, and a line
// for each of the first maxHeadLeft operations left out, with the count of
// the others.
func (d *Document) head(left []LeftOut) string {
	first := d.Title
	if d.Version != "" {
		first += ", version " + d.Version
	}
	var lines []string
	if d.Incomplete {
		lines = append(lines, StoppedEarly)
	}
	lines = append(lines, first)
	if d.CredentialNote != "" {
		lines = append(lines, d.CredentialNote)
	}
	for i, l := range left {
		if i == maxHeadLeft {
			lines = append(lines, fmt.Sprintf("and %d more that the file holds and this server leaves out", len(left)-maxHeadLeft))
			break
		}
		lines = append(lines, strings.TrimSpace(l.Method+" "+l.Path)+": "+l.Reason)
	}
	for i, l := range lines {
		lines[i] = "# " + commentSafe(l)
	}
	return strings.Join(lines, "\n")
}

// commentSafe answers s with each character that would end a comment line
// or that a reviewer cannot see turned into a space.
func commentSafe(s string) string {
	return strings.Map(func(c rune) rune {
		if c == '\u0085' || unicode.In(c, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Co,
			unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return ' '
		}
		return c
	}, s)
}

// encode writes a node tree as YAML indented by two spaces.
func encode(n *yaml.Node) ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// kv is one key and its value in a mapping node.
type kv struct {
	k string
	v *yaml.Node
}

func mapping(items ...kv) *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, it := range items {
		m.Content = append(m.Content, str(it.k), it.v)
	}
	return m
}

// str answers the node of the string s. yaml.v3 writes << plain, which its
// reader takes as a merge key, so << is written in double quotes.
func str(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if s == "<<" {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

func boolNode(b bool) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(b)}
}

// document answers the node tree of an App manifest on the rest runtime.
func document(name, version, base string, tools []Tool, cred *manager.CredentialSpec) *yaml.Node {
	if version == "" {
		version = "1.0.0"
	}
	list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, t := range tools {
		list.Content = append(list.Content, toolNode(t))
	}
	straza := mapping(kv{"runtime", mapping(kv{"kind", str(manager.RuntimeRest)},
		kv{"rest", mapping(kv{"baseUrl", str(base)}, kv{"tools", list})})})
	if cred != nil {
		c := mapping(kv{"kind", str(cred.Kind)})
		if in := cred.Inject; in != nil {
			c.Content = append(c.Content, str("inject"), mapping(kv{"as", str(in.As)}, kv{"name", str(in.Name)}, kv{"template", str(in.Template)}))
		}
		straza.Content = append(straza.Content, str("credential"), c)
	}
	root := mapping(kv{"apiVersion", str(manager.APIVersion)}, kv{"kind", str("App")},
		kv{"metadata", mapping(kv{"name", str(name)})},
		kv{"server", mapping(kv{"name", str("openapi/" + name)}, kv{"version", str(version)})},
		kv{"straza", straza})
	return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}
}

// toolNode answers the node of one tool, with its notes in words as a line
// comment beside its name.
func toolNode(t Tool) *yaml.Node {
	rt := t.Rest
	name := str(rt.Name)
	if len(t.Notes) > 0 {
		words := make([]string, len(t.Notes))
		for i, n := range t.Notes {
			words[i] = noteSentence(t, n)
		}
		name.LineComment = "# Review: " + strings.Join(words, " ")
	}
	req := mapping(kv{"method", str(rt.Request.Method)}, kv{"path", str(rt.Request.Path)})
	if rt.Request.Encoding != "" {
		req.Content = append(req.Content, str("encoding"), str(rt.Request.Encoding))
	}
	n := mapping(kv{"name", name}, kv{"access", str(rt.Access)}, kv{"description", str(rt.Description)}, kv{"request", req})
	if len(rt.Params) > 0 {
		keys := make([]string, 0, len(rt.Params))
		for k := range rt.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		params := mapping()
		for _, k := range keys {
			params.Content = append(params.Content, str(k), paramNode(rt.Params[k]))
		}
		n.Content = append(n.Content, str("params"), params)
	}
	if rt.Body != nil {
		n.Content = append(n.Content, str("body"), valueNode(rt.Body))
	}
	return n
}

func paramNode(p manager.RestParam) *yaml.Node {
	m := mapping(kv{"in", str(p.In)})
	add := func(k string, v *yaml.Node) { m.Content = append(m.Content, str(k), v) }
	if p.Name != "" {
		add("name", str(p.Name))
	}
	add("type", str(p.Type))
	if p.List != "" {
		add("list", str(p.List))
	}
	if p.Slashes {
		add("slashes", boolNode(true))
	}
	if p.Required {
		add("required", boolNode(true))
	}
	if p.Description != "" {
		add("description", str(p.Description))
	}
	if len(p.Enum) > 0 {
		add("enum", valueNode(p.Enum))
	}
	return m
}

// valueNode answers the node of a value of the file: a mapping with sorted
// keys, a list, flow style when it holds only scalars, or a scalar.
func valueNode(v any) *yaml.Node {
	switch x := v.(type) {
	case map[string]any:
		m := mapping()
		for _, k := range sortedKeys(x) {
			m.Content = append(m.Content, str(k), valueNode(x[k]))
		}
		return m
	case []any:
		s := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, e := range x {
			c := valueNode(e)
			if c.Kind != yaml.ScalarNode {
				s.Style = 0
			}
			s.Content = append(s.Content, c)
		}
		return s
	case string:
		return str(x)
	case bool:
		return boolNode(x)
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	case float64:
		switch {
		case math.IsInf(x, 1):
			return &yaml.Node{Kind: yaml.ScalarNode, Value: ".inf"}
		case math.IsInf(x, -1):
			return &yaml.Node{Kind: yaml.ScalarNode, Value: "-.inf"}
		case math.IsNaN(x):
			return &yaml.Node{Kind: yaml.ScalarNode, Value: ".nan"}
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Value: strconv.FormatFloat(x, 'g', -1, 64)}
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Value: fmt.Sprint(v)}
}
