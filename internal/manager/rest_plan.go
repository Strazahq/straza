package manager

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// restDefaultAnswerBytes is the answer limit of a tool that sets no
// maxResponseBytes (SPEC.md section 9.2).
const restDefaultAnswerBytes = 1 << 20

// The fault words of a tool compileRest cannot compile. The place words
// name the commonest fault, and the others cover every other one, because
// publishing the document again names the fault exactly. A fixed header and
// the base address of the server have sentences of their own, since they
// belong to no tool.
const (
	restCompileFault  = "the document of %s cannot be run, because the tool %s %s. Publish the server's document again"
	restPlaceFault    = "has a place in its path with no parameter"
	restCannotCompile = "cannot be compiled"
	restHeaderFault   = "the document of %s cannot be run, because the fixed header %s cannot be sent. Publish the server's document again"
	restBaseFault     = "the document of %s cannot be run, because its base address cannot be used. Publish the server's document again"
)

// restPlans holds the compiled tools of one rest server.
type restPlans struct {
	tools  []*mcp.Tool // what the server announces, sorted by name
	byName map[string]*restPlan
}

// restPlan is one compiled tool.
type restPlan struct {
	tool  RestTool // the tool as the document states it
	limit int64    // maxResponseBytes, or restDefaultAnswerBytes
	args  []restArg
	byKey map[string]int // the index in args of each parameter key
	path  []restSeg      // the path below the base URL, segment by segment
	body  *restSchema    // the body's schema, nil when the tool takes none
	enc   string         // the body's encoding, one of restEncodings
	// bodyRequired holds when the body's own required list is not empty or
	// its encoding always sends a file, so a call must carry a body.
	bodyRequired bool
	// files is an input schema that holds the body alone, with which a call
	// finds its files, and nil for a tool whose body marks none.
	files map[string]any
	// upload is set on a tool that sends to an address the API handed out,
	// and places on one whose answer holds such an address.
	upload *restUpload
	places *restPlace
}

// restArg is one compiled parameter of a tool.
type restArg struct {
	key  string
	p    RestParam
	wire string          // the name on the wire: p.Name, or the key
	enum map[string]bool // the canonical form of each enum value, nil without enum
	// fixed holds the text of the fixed value, one for each entry of a
	// list, and is nil when the parameter is not fixed.
	fixed []string
}

// restSeg is one segment of a tool's path: literal text and places.
type restSeg struct {
	parts  []restPart
	placed bool // the segment holds a place
}

// restPart is literal text of a path segment, or a place, which the
// argument at index arg of the plan's args fills. Literal text has arg -1.
type restPart struct {
	text string
	arg  int
}

// compileRest compiles the tools of the rest server named server. It
// trusts no stored document: a tool it cannot compile fails the whole
// compile, so the instance does not start and its status says why.
func compileRest(server string, spec *RestSpec) (*restPlans, error) {
	plans := &restPlans{byName: map[string]*restPlan{}}
	if spec == nil {
		return plans, nil
	}
	if stored, err := restURL(restBaseWords, spec.BaseURL, false); err != nil || stored != spec.BaseURL {
		return nil, fmt.Errorf(restBaseFault, server)
	}
	for _, h := range spec.Headers {
		if restRefusedHeader(h.Name) {
			return nil, fmt.Errorf(restHeaderFault, server, restShown(h.Name))
		}
	}
	for i, t := range spec.Tools {
		p, fault := compileTool(t)
		if _, twice := plans.byName[t.Name]; fault == "" && (twice || !soundSources(t, spec)) {
			fault = restCannotCompile
		}
		if fault != "" {
			return nil, fmt.Errorf(restCompileFault, server, toolLabel(t.Name, i), fault)
		}
		plans.byName[t.Name] = p
		plans.tools = append(plans.tools, p.announce())
	}
	plans.linkUploads()
	slices.SortFunc(plans.tools, func(a, b *mcp.Tool) int { return strings.Compare(a.Name, b.Name) })
	return plans, nil
}

// compileTool compiles one tool, or answers the words of its fault.
func compileTool(t RestTool) (*restPlan, string) {
	p := &restPlan{tool: t, limit: restDefaultAnswerBytes, byKey: map[string]int{}}
	switch {
	case !restToolNameRe.MatchString(t.Name):
		return nil, restCannotCompile
	case t.Access != "read" && t.Access != "write" && t.Access != "destructive":
		return nil, restCannotCompile
	case !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, t.Request.Method):
		return nil, restCannotCompile
	case t.Access == "read" && t.Request.Method != "GET" && t.Request.Method != "POST":
		return nil, restCannotCompile
	}
	for _, h := range t.ResponseHeaders {
		if low := strings.ToLower(h); len(h) > 64 || !httpTokenRe.MatchString(h) || low == "set-cookie" || low == "set-cookie2" {
			return nil, restCannotCompile
		}
	}
	if b := t.MaxResponseBytes; b != 0 {
		if b < 1024 || b > 16<<20 {
			return nil, restCannotCompile
		}
		p.limit = int64(b)
	}
	keys := make([]string, 0, len(t.Params))
	for k := range t.Params {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		a, ok := compileArg(k, t.Params[k])
		if !ok {
			return nil, restCannotCompile
		}
		p.byKey[k] = len(p.args)
		p.args = append(p.args, a)
	}
	if t.Request.Address != nil {
		if !p.compileUpload() {
			return nil, restCannotCompile
		}
	} else if fault := p.compilePath(); fault != "" {
		return nil, fault
	}
	if t.Body != nil && !p.compileBody() {
		return nil, restCannotCompile
	}
	return p, ""
}

// compileBody compiles the body's schema and encoding, and reports whether
// it could: a body goes with a method that carries one, its top type is
// object, array with the encoding json or string with raw, and its files
// keep the rules of the parser. raw and related always need their file.
func (p *restPlan) compileBody() bool {
	t := p.tool
	p.enc = t.Request.Encoding
	if p.enc == "" {
		p.enc = "json"
	}
	top, _ := t.Body["type"].(string)
	switch {
	case t.Request.Method == "GET":
		return false
	case !slices.Contains(restEncodings, p.enc):
		return false
	case top != "object" && (top != "array" || p.enc != "json") && p.enc != "raw":
		return false
	}
	check := &restCheck{}
	marks := check.files(&t, t.Name)
	if check.n > 0 {
		return false
	}
	if p.enc == "related" {
		t.Body = requireFile(t.Body)
		p.tool = t
	}
	s, ok := compileSchema(t.Body, 1)
	p.body, p.bodyRequired = s, ok && (len(s.required) > 0 || p.enc == "raw")
	if marks > 0 {
		p.files = map[string]any{"properties": map[string]any{"body": t.Body}}
	}
	return ok
}

// compileArg compiles the parameter p of the key k, and reports whether it
// could: the place, the type, the list and the wire name it sends, and its
// enum and fixed values, of its type and fit for its place.
func compileArg(k string, p RestParam) (restArg, bool) {
	a := restArg{key: k, p: p, wire: k}
	if k == "body" || !argumentRe.MatchString(k) || typeWords(p.Type) == "" {
		return a, false
	}
	if p.Name != "" {
		a.wire = p.Name
	}
	switch p.In {
	case "path":
		if p.Name != "" || p.List != "" || !p.Required && p.Fixed == nil || p.Slashes && p.Type != "string" {
			return a, false
		}
	case "query":
		if !queryNameRe.MatchString(a.wire) || a.wire == "_method" || p.Slashes || p.List != "" && p.List != "repeat" && p.List != "comma" {
			return a, false
		}
	case "header":
		if len(a.wire) > 64 || !httpTokenRe.MatchString(a.wire) || restRefusedHeader(a.wire) || p.Slashes || p.List != "" {
			return a, false
		}
	default:
		return a, false
	}
	if p.Enum != nil {
		if len(p.Enum) == 0 {
			return a, false
		}
		a.enum = make(map[string]bool, len(p.Enum))
		for _, v := range p.Enum {
			key, ok := restCanon(nil, v)
			if !ok || !valueOf(v, p.Type) {
				return a, false
			}
			a.enum[string(key)] = true
		}
	}
	return a, p.Fixed == nil || a.compileFixed()
}

// restRefusedHeader reports whether a request must not carry the header
// name from the document, by the parser's lists: it carries a credential,
// frames the request, or makes an API run another method.
func restRefusedHeader(name string) bool {
	low := strings.ToLower(name)
	return refusedHeaders[low] || overrideHeaders[low]
}

// compileFixed sets the text of the fixed value, and reports whether each
// value is of the parameter's type and fit for its place.
func (a *restArg) compileFixed() bool {
	values := []any{a.p.Fixed}
	if a.p.List != "" {
		list, ok := a.p.Fixed.([]any)
		if !ok || len(list) == 0 {
			return false
		}
		values = list
	}
	for _, v := range values {
		s, ok := restDocText(v)
		if !ok || !valueOf(v, a.p.Type) || a.placeFault(s) != nil {
			return false
		}
		a.fixed = append(a.fixed, s)
	}
	return true
}

// compilePath splits the tool's path into segments and answers the words
// of its fault, or "": a place names a path parameter, a slashes place is
// a whole segment, literal text is text a path carries as it is, and every
// path parameter has a place.
func (p *restPlan) compilePath() string {
	path := p.tool.Request.Path
	if path == "" || path[0] != '/' {
		return restCannotCompile
	}
	placed := map[int]bool{}
	segs := strings.Split(path[1:], "/")
	for i, s := range segs {
		seg := restSeg{}
		for j := 0; j < len(s); {
			if s[j] != '{' {
				end := strings.IndexByte(s[j:], '{')
				if end < 0 {
					end = len(s) - j
				}
				if pathFault(s[j:j+end]) != "" {
					return restCannotCompile
				}
				seg.parts = append(seg.parts, restPart{text: s[j : j+end], arg: -1})
				j += end
				continue
			}
			end := strings.IndexByte(s[j:], '}')
			if end < 0 {
				return restCannotCompile
			}
			at, ok := p.byKey[s[j+1:j+end]]
			if !ok || p.args[at].p.In != "path" {
				return restPlaceFault
			}
			if p.args[at].p.Slashes && (j != 0 || j+end+1 != len(s)) {
				return restCannotCompile
			}
			seg.parts, seg.placed, placed[at] = append(seg.parts, restPart{arg: at}), true, true
			j += end + 1
		}
		if !seg.placed && (s == "" && i < len(segs)-1 || dotSegment(s)) {
			return restCannotCompile
		}
		p.path = append(p.path, seg)
	}
	for i, a := range p.args {
		if a.p.In == "path" && !placed[i] {
			return restCannotCompile
		}
	}
	return ""
}

// announce answers the tool as the server announces it: the input schema
// holds each parameter without fixed under its key and the body under
// body, with what announceFiles adds, and the hints follow the access
// (SPEC.md section 9.2).
func (p *restPlan) announce() *mcp.Tool {
	props := map[string]any{}
	var required []string
	for _, a := range p.args {
		if a.fixed != nil {
			continue
		}
		s := map[string]any{"type": a.p.Type}
		if a.p.Enum != nil {
			s["enum"] = a.p.Enum
		}
		if a.p.List != "" {
			s = map[string]any{"type": "array", "items": s}
		}
		if a.p.Description != "" {
			s["description"] = a.p.Description
		}
		props[a.key] = s
		if a.p.Required {
			required = append(required, a.key)
		}
	}
	if p.body != nil {
		props["body"] = p.tool.Body
		if p.files != nil {
			props["body"] = announceFiles(p.tool.Body)
		}
		if p.bodyRequired {
			required = append(required, "body")
		}
	}
	if p.upload != nil {
		props[restAddressArg] = p.upload.schema()
		required = append(required, restAddressArg)
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		slices.Sort(required)
		list := make([]any, len(required))
		for i, k := range required {
			list[i] = k
		}
		schema["required"] = list
	}
	hints := &mcp.ToolAnnotations{}
	switch p.tool.Access {
	case "read":
		hints.ReadOnlyHint = true
	case "write", "destructive":
		destructive := p.tool.Access == "destructive"
		hints.DestructiveHint = &destructive
	}
	return &mcp.Tool{Name: p.tool.Name, Description: p.tool.Description, InputSchema: schema, Annotations: hints}
}

// placeFault answers the refusal of s as the value of a, by the rules of
// its place, or nil. A path value is not empty and holds no control
// character, and with slashes no part between its slashes is empty, . or
// .., and a header value holds only printable ASCII, a space and a tab.
func (a *restArg) placeFault(s string) *restRefusal {
	switch {
	case a.p.In == "path" && s == "":
		return restRefuse("the argument %s is empty, and it fills a place in the path", a.key)
	case a.p.In == "path" && strings.ContainsFunc(s, unicode.IsControl):
		return restRefuse("the argument %s holds a control character, and it fills a place in the path", a.key)
	case a.p.In == "path" && a.p.Slashes && dotPart(s, true):
		return restRefuse("the argument %s holds an empty part, . or .. between its slashes", a.key)
	case a.p.In == "header" && !headerValueRe.MatchString(s):
		return restRefuse("the argument %s holds a character a header cannot carry", a.key)
	}
	return nil
}
