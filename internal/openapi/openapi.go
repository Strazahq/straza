// Package openapi reads one OpenAPI 3 or Swagger 2 file and drafts the
// tools of a REST API server from it: a manager.RestTool for each operation
// the manifest can express, and the reason for each one it cannot. It reads
// only the file it is given and follows no reference out of it.
package openapi

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/strazahq/straza/internal/manager"
)

// Limits bound the number of values and the nesting depth of a file that
// Read takes. The caller bounds its bytes.
type Limits struct {
	Values int
	Depth  int
}

// RouteLimits bound a file that reaches strazad over a route, and
// LocalLimits a file the operator reads on their own machine.
var (
	RouteLimits = Limits{Values: 200_000, Depth: 64}
	LocalLimits = Limits{Values: 20_000_000, Depth: 64}
)

// Document is what Read drafts from one file.
type Document struct {
	Title, Version string
	// Name is the server name Read was given, or else the one derived from
	// the title, or "" when the title gives none that the manifest's
	// metadata.name rule takes.
	Name string
	// Servers holds the addresses the file names at its top that Read
	// kept, and BaseURL the one address when the file names only that one,
	// https and without variables. named counts every address the file
	// names, the dropped ones too.
	Servers []string
	BaseURL string
	named   int
	// Credential is the credential block, and CredentialNote says why it
	// is of kind none when it is.
	Credential     *manager.CredentialSpec
	CredentialNote string
	// Tools and LeftOut hold every operation of the file, each in one of
	// them, sorted by path, then method, unless Incomplete holds. Then
	// Read stopped, because what it answers would pass eight times the
	// file's bytes or its work 16 times them, and LeftOut holds the
	// operation where it stopped, without tags, and no later one.
	Tools      []Tool
	LeftOut    []LeftOut
	Incomplete bool
}

// Tool is one operation converted to a tool, with the operation's tags and
// the notes that tell a reviewer what the conversion changed. Names holds,
// by the note, the arguments or the headers that a note is about, for the
// notes that name some.
type Tool struct {
	Rest  manager.RestTool
	Tags  []string
	Notes []string
	Names map[string][]string
}

// LeftOut is one operation the manifest cannot express, why, and the
// operation's tags. Method is "" for a path whose operations the file does
// not hold.
type LeftOut struct {
	Method, Path, Reason string
	Tags                 []string
}

// Selection narrows the tools and the left-out operations of a Document.
// The values of one field are alternatives, and the fields narrow each
// other. An empty field selects every operation.
type Selection struct {
	Tags, Paths, Methods []string
}

// The reasons of a LeftOut.
const (
	reasonXML      = "It takes an XML body."
	reasonCookie   = "It takes a cookie parameter."
	reasonNoText   = "It has no description and no summary."
	reasonSelf     = "Its body refers to itself."
	reasonExternal = "It refers to another file, and Straza reads only this one."
	reasonCombine  = "Its body combines schemas in a way one tool cannot describe."
	reasonMethod   = "It sends %s, which a REST API server does not run."
	reasonServer   = "It names its own server address, and one server has one base address."
	reasonBudget   = "The file unfolds to more than Straza reads from a file of its size, so Straza stopped here."
	reasonRefused  = "Straza refuses it as a tool: %s"
	reasonMissing  = "It refers to %s, which the file does not hold."
	reasonParam    = "One of its parameters has a schema that one tool cannot describe."
	reasonNotOp    = "Its entry in the file is not an operation."
	reasonBody     = "It takes a body that is neither JSON, form fields nor one file."
	reasonForm     = "It sends a list or an object in a form, and the encoding multipart sends neither."
	reasonRelated  = "It takes a multipart/related body that is not one object and one file."
	reasonBase64   = "It takes a file as base64 text outside a JSON body, which Straza does not send."
)

var (
	errNotOpenAPI = errors.New("this is not an OpenAPI file: it has neither an openapi nor a swagger field at its top. Straza reads OpenAPI 3 and Swagger 2 in JSON or YAML")
	errName       = errors.New("the server name is not valid. A name is 1 to 64 lower-case letters, digits and hyphens, and it starts and ends with a letter or a digit")
	errKey        = errors.New("the file has a key that is a list or a mapping, which an OpenAPI file does not need and Straza does not read")
	// nameRe is the manifest's rule for metadata.name.
	nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
)

// Read drafts a Document from one OpenAPI file in JSON, when its first byte
// after white space is {, or in YAML, for the server name, or for the name
// the title gives when name is "". Tool names are shortened to fit beside
// that name. It refuses a file over lim before it builds anything from it,
// and a file that is not OpenAPI. It reads the file once and is
// deterministic: the same file gives the same Document. It refuses a name
// that CheckName refuses before it reads anything.
func Read(raw []byte, lim Limits, name string) (*Document, error) {
	if err := CheckName(name); err != nil {
		return nil, err
	}
	v, err := parse(raw, lim)
	if err != nil {
		return nil, err
	}
	top, _ := v.(map[string]any)
	_, oas := top["openapi"]
	_, swagger := top["swagger"]
	if !oas && !swagger {
		return nil, errNotOpenAPI
	}
	info := mapOf(top["info"])
	d := &Document{Title: text(info["title"]), Version: text(info["version"])}
	d.Name = name
	if name == "" {
		d.Name = serverName(d.Title)
	}
	r := newReader(top, swagger && !oas, len(raw), d.Name)
	r.textWork(d.Title)
	d.Servers, d.BaseURL = r.servers()
	d.named = r.named
	d.Credential, d.CredentialNote = r.credential()
	r.used = sat(r.used, jsonLen(d.Title)+jsonLen(d.Version)+jsonLen(d.CredentialNote))
	if in := d.Credential.Inject; in != nil {
		r.used = sat(r.used, jsonLen(in.Name)+jsonLen(in.Template))
	}
	r.operations(d)
	return d, nil
}

// CheckName refuses a server name that the manifest's metadata.name rule
// does not take, so the name cannot swell what Read answers. It passes "",
// for which Read derives the name from the title.
func CheckName(name string) error {
	if name != "" && !nameRe.MatchString(name) {
		return errName
	}
	return nil
}

// serverName answers the title in lower case with every run of characters
// outside a-z and 0-9 turned into one hyphen, trimmed, or "" when that is
// not a valid metadata.name.
func serverName(title string) string {
	var b strings.Builder
	run := false
	for _, c := range strings.ToLower(title) {
		if 'a' <= c && c <= 'z' || '0' <= c && c <= '9' {
			b.WriteRune(c)
			run = false
		} else if !run {
			b.WriteByte('-')
			run = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if !nameRe.MatchString(name) {
		return ""
	}
	return name
}

// Select answers the tools and the left-out operations the selection
// names, in the Document's order. A tag matches by equal text, a path
// matches itself and every path below it, and a method matches without
// regard to case.
func (d *Document) Select(s Selection) ([]Tool, []LeftOut) {
	var tools []Tool
	for _, t := range d.Tools {
		if s.match(t.Tags, t.Rest.Request.Path, t.Rest.Request.Method) {
			tools = append(tools, t)
		}
	}
	var left []LeftOut
	for _, l := range d.LeftOut {
		if s.match(l.Tags, l.Path, l.Method) {
			left = append(left, l)
		}
	}
	return tools, left
}

func (s Selection) match(tags []string, path, method string) bool {
	return matchAny(s.Tags, tags, func(a, b string) bool { return a == b }) &&
		matchAny(s.Paths, []string{path}, below) &&
		matchAny(s.Methods, []string{method}, strings.EqualFold)
}

// matchAny reports whether want is empty or one of its values matches one
// of have.
func matchAny(want, have []string, match func(want, have string) bool) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		for _, h := range have {
			if match(w, h) {
				return true
			}
		}
	}
	return false
}

// below reports whether the path p is the path want or below it.
func below(want, p string) bool {
	want = strings.TrimRight(want, "/")
	return p == want || strings.HasPrefix(p, want+"/")
}

// cause answers the text of err cut to 300 bytes at a character boundary,
// so a parser's message cannot swell a refusal.
func cause(err error) string { return cutBytes(err.Error(), 300) }

// errValues and errDepth word the limit a file passed.
func errValues(lim Limits) error {
	return fmt.Errorf("the file holds more than %d values, the most Straza reads from an OpenAPI file here", lim.Values)
}

// errMarks words the refusal of a YAML file whose bytes that start or
// separate a value pass half the value limit, which says nothing of its
// values.
func errMarks(lim Limits) error {
	return fmt.Errorf("this YAML file holds more than %d commas, colons, hyphens, brackets and line breaks, the most Straza reads from a YAML file here. Save it as JSON and try again. Straza counts the values of a JSON file exactly", lim.Values/2)
}

func errDepth(lim Limits) error {
	return fmt.Errorf("the file is nested deeper than %d levels, the most Straza reads from an OpenAPI file", lim.Depth)
}
