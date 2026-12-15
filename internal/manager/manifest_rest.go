package manager

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// RestSpec is the runtime.rest block: an HTTP API that Straza calls itself,
// with one request for each tool (SPEC.md section 9).
type RestSpec struct {
	BaseURL string       `yaml:"baseUrl" json:"baseUrl"`
	Headers []RestHeader `yaml:"headers,omitempty" json:"headers,omitempty"`
	Tools   []RestTool   `yaml:"tools" json:"tools"`
}

// RestHeader is a header every request of the server carries.
type RestHeader struct {
	Name  string `yaml:"name" json:"name"`
	Value string `yaml:"value" json:"value"`
}

// RestTool is one tool: the request it makes and the arguments it takes.
type RestTool struct {
	Name             string               `yaml:"name" json:"name"`
	Access           string               `yaml:"access" json:"access"`
	Description      string               `yaml:"description" json:"description"`
	Request          RestRequest          `yaml:"request" json:"request"`
	Params           map[string]RestParam `yaml:"params,omitempty" json:"params,omitempty"`
	Body             map[string]any       `yaml:"body,omitempty" json:"body,omitempty"`
	ResponseHeaders  []string             `yaml:"responseHeaders,omitempty" json:"responseHeaders,omitempty"`
	MaxResponseBytes int                  `yaml:"maxResponseBytes,omitempty" json:"maxResponseBytes,omitempty"`
}

// RestRequest is a tool's method, its path below the base URL and the
// encoding of its body.
type RestRequest struct {
	Method   string `yaml:"method" json:"method"`
	Path     string `yaml:"path" json:"path"`
	Encoding string `yaml:"encoding,omitempty" json:"encoding,omitempty"`
}

// RestParam is one argument of a tool and where the request carries it.
type RestParam struct {
	In          string `yaml:"in" json:"in"`
	Name        string `yaml:"name,omitempty" json:"name,omitempty"`
	Type        string `yaml:"type" json:"type"`
	List        string `yaml:"list,omitempty" json:"list,omitempty"`
	Slashes     bool   `yaml:"slashes,omitempty" json:"slashes,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Enum        []any  `yaml:"enum,omitempty" json:"enum,omitempty"`
	Fixed       any    `yaml:"fixed,omitempty" json:"fixed,omitempty"`
	// fixedNone holds when the document writes fixed with no value or null,
	// which decodes as no fixed at all.
	fixedNone bool
}

// ServiceTokenSpec is the credential.serviceToken block: the grant with
// which Straza gets the server's own token at the token address.
type ServiceTokenSpec struct {
	Grant    string   `yaml:"grant" json:"grant"`
	TokenURL string   `yaml:"tokenUrl" json:"tokenUrl"`
	ClientID string   `yaml:"clientId" json:"clientId"`
	Scopes   []string `yaml:"scopes,omitempty" json:"scopes,omitempty"`
}

// The limits of a rest runtime and a service token (SPEC.md section 9).
const (
	maxRestDocBytes  = 512 << 10
	maxRestTools     = 200
	maxRestHeaders   = 16
	maxRestParams    = 64
	maxRestAnswerHdr = 8
	maxRestProblems  = 10
	maxRestBodyDepth = 10
	maxRestURL       = 2048
	maxRestPath      = 1024
	maxRestScopes    = 32
)

var (
	restToolNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,61}$`)
	httpTokenRe    = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	headerValueRe  = regexp.MustCompile(`^[\t\x20-\x7E]*$`)
	queryNameRe    = regexp.MustCompile(`^[\x21\x22\x24\x25\x27-\x3C\x3E-\x7E]{1,128}$`)
	scopeRe        = regexp.MustCompile(`^[\x21\x23-\x5B\x5D-\x7E]{1,256}$`)
	// refusedHeaders carry a credential or frame the request, so Straza
	// alone sets them.
	refusedHeaders = map[string]bool{"authorization": true, "proxy-authorization": true, "cookie": true,
		"host": true, "content-length": true, "content-type": true, "transfer-encoding": true,
		"connection": true, "upgrade": true, "te": true, "trailer": true}
	// overrideHeaders make an API that honors them run the request under
	// another method, so a read could delete.
	overrideHeaders = map[string]bool{"x-http-method-override": true, "x-http-method": true, "x-method-override": true}
	restBaseWords   = urlWords{field: "runtime.rest.baseUrl", what: "the API's base URL, such as https://api.example.com",
		crosses: "the server's credential and the API's answers",
		userWhy: "a manifest must hold no secret and Straza sends the server's credential itself",
		pathWhy: "Straza adds each tool's path and query to this base URL"}
	tokenURLWords = urlWords{field: "credential.serviceToken.tokenUrl", what: "the identity provider's token address, such as https://oauth2.googleapis.com/token",
		crosses: "the server's secret and the tokens it gets",
		userWhy: "a manifest must hold no secret and Straza sends the server's secret itself",
		pathWhy: "Straza posts the token request to this address and puts every parameter in the request body"}
)

// UnmarshalYAML decodes the block as strictly as the rest of the manifest.
// Before that it reads each key of a tool's params by its text, so a
// parameter named on, yes or null keeps its name, and it refuses a key of a
// tool's body that is not a string, which JSON cannot carry.
func (r *RestSpec) UnmarshalYAML(unmarshal func(any) error) error {
	var raw map[string]yaml.Node
	if err := unmarshal(&raw); err != nil {
		return err
	}
	if tools, ok := raw["tools"]; ok {
		if err := prepareRestTools(&tools); err != nil {
			return err
		}
	}
	return unmarshal((*restSpec)(r))
}

// restSpec is RestSpec without its UnmarshalYAML.
type restSpec RestSpec

// prepareRestTools gives each scalar key of a tool's params the string tag
// and answers the refusal of the first body key that is not a string. It
// visits the node an alias names once, so a document of nested aliases
// costs no more than its own nodes.
func prepareRestTools(tools *yaml.Node) error {
	seen := map[*yaml.Node]bool{}
	tools = aliasTarget(tools, seen)
	if tools == nil || tools.Kind != yaml.SequenceNode {
		return nil
	}
	for i, item := range tools.Content {
		tool := aliasTarget(item, seen)
		if tool == nil || tool.Kind != yaml.MappingNode {
			continue
		}
		name := ""
		for j := 0; j+1 < len(tool.Content); j += 2 {
			if tool.Content[j].Value == "name" {
				name = tool.Content[j+1].Value
			}
		}
		for j := 0; j+1 < len(tool.Content); j += 2 {
			switch tool.Content[j].Value {
			case "params":
				if p := aliasTarget(tool.Content[j+1], seen); p != nil && p.Kind == yaml.MappingNode {
					for k := 0; k < len(p.Content); k += 2 {
						if key := p.Content[k]; key.Kind == yaml.ScalarNode && key.Tag != "!!merge" {
							key.Tag = "!!str"
						}
					}
				}
			case "body":
				if k := nonStringKey(tool.Content[j+1], seen, 0); k != nil {
					return fmt.Errorf("line %d: the tool %s has the key %s in its body, which is not a string, so JSON cannot carry it. Quote the key", k.Line, toolLabel(name, i), quoteCut(k.Value))
				}
			}
		}
	}
	return nil
}

// aliasTarget answers the node n stands for, or nil for an alias whose
// node was visited before.
func aliasTarget(n *yaml.Node, seen map[*yaml.Node]bool) *yaml.Node {
	if n == nil || n.Kind != yaml.AliasNode {
		return n
	}
	if seen[n.Alias] {
		return nil
	}
	seen[n.Alias] = true
	return n.Alias
}

// nonStringKey answers the first mapping key under n that is not a string,
// down to 64 levels, deeper than any body the depth rule takes.
func nonStringKey(n *yaml.Node, seen map[*yaml.Node]bool, depth int) *yaml.Node {
	if n = aliasTarget(n, seen); n == nil || depth > 64 {
		return nil
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && (c.Kind != yaml.ScalarNode || c.ShortTag() != "!!str" && c.ShortTag() != "!!merge") {
			return c
		}
		if k := nonStringKey(c, seen, depth+1); k != nil {
			return k
		}
	}
	return nil
}

// restDefaults gives each tool with a body and no encoding the encoding json.
func restDefaults(r *RestSpec) {
	if r == nil {
		return
	}
	for i := range r.Tools {
		if t := &r.Tools[i]; t.Body != nil && t.Request.Encoding == "" {
			t.Request.Encoding = "json"
		}
	}
}

// restCheck collects the problems of one rest block. It words the first
// maxRestProblems and only counts the others, so a broken document of many
// tools answers with a bounded text.
type restCheck struct {
	m      *Manifest
	inject string   // the header the credential is injected as, lower case, or ""
	n      int      // the problems found
	msgs   []string // the first maxRestProblems of them
	at     []string // the steps from a tool's body to the schema the walk checks
}

func (c *restCheck) fail(format string, args ...any) {
	c.n++
	if c.n <= maxRestProblems {
		c.msgs = append(c.msgs, fmt.Sprintf(format, args...))
	}
}

// validateRest checks a manifest on the rest runtime against SPEC.md
// section 9: the document's size, the blocks a rest runtime refuses, and
// the rest block, which it stores with the base URL in canonical form.
func validateRest(m *Manifest, size int, fail func(string, ...any)) {
	if size > maxRestDocBytes {
		fail("the document of %s is %d KiB, and a REST API server's document may be at most 512 KiB. Shorten the descriptions, or split the API into two servers", m.Metadata.Name, (size+1023)/1024)
	}
	if m.Straza.Objects != nil {
		fail("straza.objects is not available on a rest runtime in this revision, because the object listing reads an MCP tool's answer and a REST API has none. Remove the objects block")
	}
	if m.Straza.Git != nil {
		fail("straza.git is not available on a rest runtime, because a git grant is decided as a call of a tool that the objects block pins, and a rest runtime has none. Remove the git block")
	}
	if e := m.Straza.Exposure; e != nil && e.Views {
		fail("exposure.views does nothing on a rest runtime, because a REST API serves no MCP Apps views. Remove views")
	}
	r := m.Straza.Runtime.Rest
	if r == nil {
		return
	}
	c := &restCheck{m: m}
	if cr := m.Straza.Credential; cr != nil && cr.Inject != nil {
		switch n, low := cr.Inject.Name, strings.ToLower(cr.Inject.Name); {
		case n != "" && (len(n) > 64 || !httpTokenRe.MatchString(n)):
			c.fail("credential.inject.name %s is not a header name, and on a rest runtime Straza sends the secret in that header. Write 1 to 64 letters, digits or the characters !#$%%&'*+-.^_`|~, such as Authorization", quoteCut(n))
		case (refusedHeaders[low] || overrideHeaders[low]) && low != "authorization" && low != "proxy-authorization" && low != "cookie":
			c.fail("credential.inject.name %s frames the request, so only Straza sets it. Send the secret under another name, such as Authorization", n)
		}
		if cr.Inject.As == InjectHeader {
			c.inject = strings.ToLower(cr.Inject.Name)
		}
	}
	if u, err := restURL(restBaseWords, r.BaseURL, false); err != nil {
		c.fail("%v", err)
	} else {
		r.BaseURL = u
	}
	c.headers(r.Headers)
	c.tools(r.Tools)
	for _, msg := range c.msgs {
		fail("%s", msg)
	}
	if c.n > maxRestProblems {
		fail("%d more problems of runtime.rest are not listed. Fix the ones above, then check the document again", c.n-maxRestProblems)
	}
	restStored(r)
}

func (c *restCheck) headers(hs []RestHeader) {
	if n := len(hs); n > maxRestHeaders {
		c.fail("runtime.rest.headers holds %d headers, and the limit is 16. Keep the headers every request needs and remove the rest", n)
	}
	seen := map[string]bool{}
	for _, h := range hs {
		low := strings.ToLower(h.Name)
		switch {
		case len(h.Name) > 64 || !httpTokenRe.MatchString(h.Name):
			c.fail("runtime.rest.headers names %s, which is not a header name. Write 1 to 64 letters, digits or the characters !#$%%&'*+-.^_`|~, such as X-Api-Version", quoteCut(h.Name))
		case seen[low]:
			c.fail("runtime.rest.headers names %s twice, and header names do not count case. Keep one entry for it", h.Name)
		case overrideHeaders[low]:
			c.fail("runtime.rest.headers sets %s, which makes an API run the request under another method than the tool says, so a read could delete. Remove it", h.Name)
		case refusedHeaders[low]:
			c.fail("runtime.rest.headers sets %s, which carries a credential or frames the request, so only Straza sets it. Remove it, and store a secret as the server's credential", h.Name)
		case low == c.inject:
			c.fail("runtime.rest.headers sets %s, the header credential.inject.name sends the secret in. Remove it, or send the secret under another name", h.Name)
		}
		seen[low] = true
		name := shownName(h.Name, httpTokenRe)
		if n := utf8.RuneCountInString(h.Value); n < 1 || n > 1024 {
			c.fail("runtime.rest.headers gives %s a value of %d characters, and a value holds 1 to 1,024. Write the value the API expects", name, n)
		} else if !headerValueRe.MatchString(h.Value) {
			c.fail("runtime.rest.headers gives %s a value with a character other than printable ASCII, a space or a tab, which a request header cannot carry. Write the value in plain ASCII", name)
		}
	}
}

func (c *restCheck) tools(ts []RestTool) {
	switch n := len(ts); {
	case n == 0:
		c.fail("runtime.rest.tools is empty, so the server would offer nothing. Add at least one tool with a name, an access, a description and a request")
	case n > maxRestTools:
		c.fail("%s holds %d tools, and a REST API server may hold at most 200. Split the API into two servers, or leave out the tools no role needs", c.m.Metadata.Name, n)
	}
	seen := make(map[string]bool, len(ts))
	for i := range ts {
		t := &ts[i]
		label := toolLabel(t.Name, i)
		if t.Name != "" && seen[t.Name] {
			c.fail("the tool %s appears twice in runtime.rest.tools, so a role could not tell which request it grants. Rename one of them, or remove the copy", label)
		}
		seen[t.Name] = true
		c.tool(t, label)
	}
}

func (c *restCheck) tool(t *RestTool, tool string) {
	switch {
	case t.Name == "":
		c.fail("the tool %s has no name. Write 1 to 61 letters, digits, underscores, dots or hyphens, such as repos_get", tool)
	case !restToolNameRe.MatchString(t.Name):
		c.fail("the tool %s has a name that is not a valid tool name. Write 1 to 61 letters, digits, underscores, dots or hyphens, such as repos_get", tool)
	default:
		if served := c.m.Metadata.Name + "__" + t.Name; len(served) > 64 {
			c.fail("the tool %s is served as %s, which is %d characters long, and clients cut a name over 64 characters. Shorten the tool name or metadata.name, so the two hold at most 62 characters together", tool, served, len(served))
		}
	}
	switch n := utf8.RuneCountInString(t.Description); {
	case t.Description == "":
		c.fail("the tool %s has no description, and an agent and a reviewer read it to know what the tool does. Write one, such as the API's own summary of the operation", tool)
	case n > 1024:
		c.fail("the tool %s has a description of %d characters, and the limit is 1,024. Shorten it to what an agent needs to choose the tool", tool, n)
	default:
		if f := textFault(t.Description, false); f != "" {
			c.fail("the tool %s has a description that %s. Remove it", tool, f)
		}
	}
	switch t.Access {
	case "read", "write", "destructive":
	default:
		c.fail("the tool %s has the access %s. Write read for a call that changes nothing, write for one that changes data, or destructive for one that deletes or cannot be undone", tool, quoteCut(t.Access))
	}
	switch m := t.Request.Method; m {
	case "GET", "POST":
	case "PUT", "PATCH", "DELETE":
		if t.Access == "read" {
			c.fail("the tool %s is marked read and sends %s, which changes data. Mark it write or destructive, or send GET or POST for a call that only reads", tool, m)
		}
	default:
		c.fail("the tool %s has the method %s. Write GET, POST, PUT, PATCH or DELETE in upper case", tool, quoteCut(t.Request.Method))
	}
	places, pathOK := c.path(tool, t.Request.Path)
	if e := t.Request.Encoding; e != "" {
		if e != "json" && e != "form" && e != "form_brackets" {
			c.fail("the tool %s has the encoding %s. Write json, form or form_brackets", tool, quoteCut(e))
		}
		if t.Body == nil {
			c.fail("the tool %s has request.encoding and no body, and the encoding says how the body is sent. Remove request.encoding, or add the body", tool)
		}
	}
	c.params(t, tool, places, pathOK)
	if t.Body != nil {
		c.body(t, tool)
	}
	c.answerHeaders(t.ResponseHeaders, tool)
	if b := t.MaxResponseBytes; b != 0 && (b < 1024 || b > 16<<20) {
		c.fail("the tool %s has maxResponseBytes %d, and it must be from 1,024 to 16,777,216. Write a limit in that range, or leave it out for 1 MiB", tool, b)
	}
}

// path checks request.path. It answers the places the path names, each
// with whether every place of that name fills a whole segment, and false
// when the path is broken, so its places are not held against the params.
func (c *restCheck) path(tool, p string) (map[string]bool, bool) {
	switch n := utf8.RuneCountInString(p); {
	case p == "":
		c.fail("the tool %s has no request.path. Write the path below runtime.rest.baseUrl, starting with /, such as /repos/{owner}/{repo}", tool)
		return nil, false
	case n > maxRestPath:
		c.fail("the tool %s has a request.path of %d characters, and the limit is 1,024. Shorten it", tool, n)
		return nil, false
	case p[0] != '/':
		c.fail("the tool %s has a request.path that does not start with /. Write it starting with /, such as /repos/{owner}/{repo}", tool)
		return nil, false
	}
	places := map[string]bool{}
	segs := strings.Split(p[1:], "/")
	for i, seg := range segs {
		switch {
		case seg == "" && i < len(segs)-1:
			c.fail("the tool %s has a request.path with an empty segment, two slashes in a row. Remove one slash, because only a single trailing slash is kept", tool)
			return nil, false
		case dotSegment(seg):
			c.fail("the tool %s has a request.path with the segment %s, which a client or a proxy would resolve away. Write the path without it", tool, seg)
			return nil, false
		}
		for j := 0; j < len(seg); {
			switch ch := seg[j]; {
			case ch == '{':
				end := strings.IndexByte(seg[j:], '}')
				if end < 0 || !argumentRe.MatchString(seg[j+1:j+end]) {
					c.fail("the tool %s has a request.path with a { that opens no place. Write {argument} with the key of a path parameter, or percent-encode the brace as %%7B", tool)
					return nil, false
				}
				name, whole := seg[j+1:j+end], j == 0 && end+1 == len(seg)
				if prev, ok := places[name]; ok {
					whole = whole && prev
				}
				places[name] = whole
				j += end + 1
			case ch == '%' && j+2 < len(seg) && isHex(seg[j+1]) && isHex(seg[j+2]):
				j += 3
			case ch != '%' && ch < utf8.RuneSelf && pathChar(ch):
				j++
			default:
				r, _ := utf8.DecodeRuneInString(seg[j:])
				c.fail("the tool %s has a request.path that holds %q, which a URL path cannot carry as it is. Percent-encode it, such as %%20 for a space, or make that part a place filled by a path parameter", tool, string(r))
				return nil, false
			}
		}
		if strings.Contains(seg, "{") && (strings.Contains(seg, "%2e") || strings.Contains(seg, "%2E")) {
			c.fail("the tool %s has a request.path whose segment %s holds a percent-encoded dot beside a place, so an argument could turn it into . or .., which a client or a proxy resolves away. Write the dot as a dot, or remove it", tool, plainShown(seg))
			return nil, false
		}
	}
	return places, true
}

// pathChar reports whether a path segment may hold ch as it is (RFC 3986).
func pathChar(ch byte) bool {
	return 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z' || '0' <= ch && ch <= '9' ||
		strings.IndexByte("-._~!$&'()*+,;=:@", ch) >= 0
}

func isHex(ch byte) bool {
	return '0' <= ch && ch <= '9' || 'a' <= ch && ch <= 'f' || 'A' <= ch && ch <= 'F'
}

func (c *restCheck) answerHeaders(hs []string, tool string) {
	if n := len(hs); n > maxRestAnswerHdr {
		c.fail("the tool %s passes back %d response headers, and the limit is 8. Keep the headers an agent needs", tool, n)
	}
	seen := map[string]bool{}
	for _, h := range hs {
		low := strings.ToLower(h)
		switch {
		case len(h) > 64 || !httpTokenRe.MatchString(h):
			c.fail("the tool %s passes back the response header %s, which is not a header name. Write 1 to 64 letters, digits or the characters !#$%%&'*+-.^_`|~", tool, quoteCut(h))
		case seen[low]:
			c.fail("the tool %s passes back the response header %s twice, and header names do not count case. Keep one entry for it", tool, h)
		case low == "set-cookie" || low == "set-cookie2":
			c.fail("the tool %s passes back the response header %s, which carries the API's session cookie. Remove it, because an agent must not hold the session the credential opened", tool, h)
		}
		seen[low] = true
	}
}

// validateServiceToken checks a credential of kind service_token against
// SPEC.md section 3 and stores the token address in canonical form.
func validateServiceToken(m *Manifest, fail func(string, ...any)) {
	c := m.Straza.Credential
	switch rk := m.Straza.Runtime.Kind; rk {
	case RuntimeCommand, RuntimeRemote, RuntimeOCI:
		fail("credential.kind service_token works on a rest runtime only, because Straza itself must make the call that carries the token. Use kind static on a %s runtime", rk)
	}
	if c.Inject != nil {
		fail("credential.kind service_token takes no inject block, because the token always travels as Authorization: Bearer. Remove credential.inject")
	}
	if c.OAuth != nil {
		fail("credential.oauth does not go with kind service_token, because Straza gets the token itself at credential.serviceToken.tokenUrl. Remove credential.oauth")
	}
	if c.Agents != "" {
		fail("credential.agents is only valid with kind oauth or token")
	}
	s := c.ServiceToken
	if s == nil {
		fail("credential.kind service_token needs credential.serviceToken, because Straza must know where to get the token and for which client. Add serviceToken with grant, tokenUrl and clientId")
		return
	}
	if s.Grant != "secret" && s.Grant != "assertion" {
		fail("credential.serviceToken.grant is %s. Write secret when the identity provider takes the client secret, or assertion when it takes a JWT signed with a private key", quoteCut(s.Grant))
	}
	if u, err := restURL(tokenURLWords, s.TokenURL, true); err != nil {
		fail("%v", err)
	} else {
		s.TokenURL = u
	}
	switch n := utf8.RuneCountInString(s.ClientID); {
	case n == 0:
		fail("credential.serviceToken.clientId is empty, so the identity provider would not know which client asks. Write the client id the provider issued")
	case n > 256:
		fail("credential.serviceToken.clientId is %d characters long, and the limit is 256. Write the client id the provider issued", n)
	default:
		if f := textFault(s.ClientID, true); f != "" {
			fail("credential.serviceToken.clientId %s. Remove it", f)
		}
	}
	switch n := len(s.Scopes); {
	case n == 0:
		s.Scopes = nil // stored as absent, so it reopens as absent
	case n > maxRestScopes:
		fail("credential.serviceToken.scopes lists %d scopes, and the limit is 32. Keep the scopes the tools need", n)
		return
	}
	// Only the first bad and the first repeated scope are reported.
	seen, bad, twice := map[string]bool{}, false, false
	for _, sc := range s.Scopes {
		switch {
		case !scopeRe.MatchString(sc):
			if !bad {
				fail("credential.serviceToken.scopes lists %s, which is not a scope. Write 1 to 256 printable ASCII characters without space, \" and \\", quoteCut(sc))
			}
			bad = true
		case seen[sc] && !twice:
			twice = true
			fail("credential.serviceToken.scopes lists %s twice. Keep one entry for it", sc)
		}
		seen[sc] = true
	}
}

// textFault words the first character of s that the text rule refuses, a
// byte that is not UTF-8 or a character of the Unicode categories Cc, Cf,
// Zl, Zp or Co or the properties Variation_Selector and
// Other_Default_Ignorable_Code_Point, other than a line break and a tab,
// which oneLine refuses too. A reviewer cannot see such characters, and
// they can hide instructions. It answers "" for a text the rule takes.
func textFault(s string, oneLine bool) string {
	if !utf8.ValidString(s) {
		return "holds a byte that is not UTF-8 text"
	}
	for _, r := range s {
		switch {
		case r == '\n' && oneLine:
			return "holds a line break, which a value on one line cannot hold"
		case r == '\t' && oneLine:
			return "holds a tab, which a value on one line cannot hold"
		case r == '\n' || r == '\t':
		case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Co,
			unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return fmt.Sprintf("holds the invisible character U+%04X, which a reviewer cannot see", r)
		}
	}
	return ""
}

// toolLabel answers how a refusal names the tool at index i of the list.
func toolLabel(name string, i int) string {
	if name == "" {
		return fmt.Sprintf("number %d", i+1)
	}
	return shownName(name, restToolNameRe)
}

// shownName answers name as it is when re takes it, and quoted otherwise.
func shownName(name string, re *regexp.Regexp) string {
	if re.MatchString(name) {
		return name
	}
	return quoteCut(name)
}

// quoteCut answers s quoted, cut after 61 bytes when it is longer than 64,
// so a long value cannot swell a refusal.
func quoteCut(s string) string {
	if len(s) <= 64 {
		return strconv.Quote(s)
	}
	cut := 61
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strconv.Quote(s[:cut]) + "..."
}
