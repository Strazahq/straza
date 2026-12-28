package manager

import (
	"context"
	"crypto/md5" // #nosec G501 -- an API asks for it as a checksum, and nothing trusts it
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/redact"
)

// A tool with a request.address sends one file to an address that a call of
// another tool of the same server answered before (SPEC.md section 9.8). The
// address is on a host of somebody else, often one that serves every customer
// of a vendor, so the server's credential never goes there, and only an
// address that carries the mark of an answer is taken (rest_marks.go).

// restUpload is the request.address of a compiled tool.
type restUpload struct {
	hosts []string
	from  map[string][]string // the steps of the place in the answer of each tool
	// answered names the tools that hand out the addresses, and described the
	// same tools each with its place.
	answered, described string
	// marks checks the mark of an address, and is set when the runtime starts.
	marks addressMarks
}

// compileUpload compiles the tool's request.address and reports whether it
// could, by the rules of the parser that the tool alone can break.
func (p *restPlan) compileUpload() bool {
	check := &restCheck{}
	check.address(&p.tool, p.tool.Name)
	if check.n > 0 {
		return false
	}
	a := p.tool.Request.Address
	up := &restUpload{hosts: a.Hosts, from: make(map[string][]string, len(a.From))}
	names := slices.Sorted(maps.Keys(a.From))
	places := make([]string, len(names))
	for i, name := range names {
		up.from[name] = parsePlace(a.From[name])
		places[i] = fmt.Sprintf("%s (%s)", name, a.From[name])
	}
	up.answered, up.described = filesend.OrWords(names), filesend.OrWords(places)
	p.upload = up
	return true
}

// soundSources reports whether the request.address of t fits the rest of the
// document spec, by the rules of the parser.
func soundSources(t RestTool, spec *RestSpec) bool {
	check := &restCheck{}
	check.sources(&t, t.Name, spec.BaseURL, spec.Tools)
	return check.n == 0
}

// linkUploads tells each tool that hands out addresses where they stand in
// its answer and at which hosts they are taken.
func (ps *restPlans) linkUploads() {
	for _, p := range ps.byName {
		if p.upload == nil {
			continue
		}
		for name, steps := range p.upload.from {
			source := ps.byName[name]
			if source.places == nil {
				source.places = &restPlace{}
			}
			source.places.add(steps, p.upload.hosts)
		}
	}
}

// schema is the argument that takes the address, as an agent reads it.
func (u *restUpload) schema() map[string]any {
	return map[string]any{"type": "string", "description": "The upload address from the answer of " + u.described + ". Copy it whole, with the part after #. " +
		"Straza sends the file there without the server's credential."}
}

// addressFault is what is wrong with an address before its mark is read.
type addressFault int

const (
	addressSound addressFault = iota
	addressLong
	addressUnplain // it is no plain https address
	addressElsewhere
)

// hostFault reads address, without its mark, and answers what is wrong with
// its form or its host for a tool that sends to hosts.
func hostFault(address string, hosts []string) addressFault {
	host, plain := filesend.AddressHost(address)
	switch {
	case len(address) > filesend.MaxAddress:
		return addressLong
	case !plain:
		return addressUnplain
	case !dnsName(host) || !filesend.TakesHost(hosts, host):
		return addressElsewhere
	}
	return addressSound
}

// setMarks gives each tool that sends to an address the marks it checks.
func (ps *restPlans) setMarks(marks addressMarks) {
	for _, p := range ps.byName {
		if p.upload != nil {
			p.upload.marks = marks
		}
	}
}

// address reads v, the argument address of a call of tool by user, and answers
// the address as it goes out, without its mark. It refuses, in this order, one
// that is no plain https address, one at a host the document does not name,
// and one that this server's API did not answer to a call of the same user.
func (u *restUpload) address(tool, user string, v any, given bool) (string, *restRefusal) {
	text, isText := v.(string)
	switch {
	case !given:
		return "", restRefuse("the argument %s is required", restAddressArg)
	case !isText:
		return "", restRefuse("the argument %s must be %s", restAddressArg, restScalarWords["string"])
	}
	address, mark, _ := strings.Cut(text, "#")
	switch hostFault(address, u.hosts) {
	case addressLong:
		return "", restRefuse("the address is longer than 8,192 characters")
	case addressUnplain:
		return "", restRefuse("the address is not a plain https address on port 443. Give it exactly as %s answered it", u.answered)
	case addressElsewhere:
		host, _ := filesend.AddressHost(address)
		return "", restRefuse("the address is at %s, and the tool %s sends files only to %s", restShown(host), restShown(tool), filesend.HostWords(u.hosts))
	}
	if !u.marks.by(user).right(address, mark) {
		return "", restRefuse("the address is not one that %s answered to a call of yours. Reserve the upload first, then give the address whole, with the part after #", u.answered)
	}
	return address, nil
}

// uploadPlan answers the compiled tool of the running server appName when it
// sends to an address, and nil for every other tool.
func (m *Manager) uploadPlan(appName, tool string) *restPlan {
	m.mu.RLock()
	inst, ok := m.byName[appName]
	m.mu.RUnlock()
	if !ok {
		return nil
	}
	if rt, rest := inst.runtime.(*RestRuntime); rest {
		if st := rt.state.Load(); st != nil {
			if p := st.plans.byName[tool]; p != nil && p.upload != nil {
				return p
			}
		}
	}
	return nil
}

// SendsToAddress reports whether the tool of the running server appName sends
// a file to an address that it takes as an argument. The query of that address
// lets its holder write there, so nobody but the API gets it back.
func (m *Manager) SendsToAddress(appName, tool string) bool {
	return m.uploadPlan(appName, tool) != nil
}

// AddressRefusal answers why the address in args, the arguments of a call by
// user of the tool of appName, is refused, in the words that the call itself
// would answer, and "" for a tool that takes none or takes this one. read is
// false when args hold no text for the address, so that nobody knows what they
// do hold.
func (m *Manager) AddressRefusal(appName, tool, user string, args json.RawMessage) (refusal string, read bool) {
	p := m.uploadPlan(appName, tool)
	if p == nil {
		return "", true
	}
	var in map[string]json.RawMessage
	var v any
	_ = json.Unmarshal(args, &in) // no object holds no address
	raw, given := in[restAddressArg]
	_ = json.Unmarshal(raw, &v)
	if _, r := p.upload.address(p.tool.Name, user, v, given); r != nil {
		_, read = v.(string)
		return r.text, read
	}
	return "", true
}

// answerer names what answers a request of p in a sentence, the API or the
// address that it handed out.
func (p *restPlan) answerer(api, address string) string {
	if p.upload != nil {
		return address
	}
	return api
}

// status is the sentence about an answer with the status code.
func (p *restPlan) status(code int) string {
	return fmt.Sprintf(restStatus, p.answerer("The API", "The upload address"), code, http.StatusText(code))
}

// moved reports whether an answer with the status code sends an upload to
// another place. Nobody took the file then, whenever the answer came, and the
// next step is a new address.
func (p *restPlan) moved(code int) bool {
	return p.upload != nil && code >= 300 && code < 400
}

// noAnswer says that the API of server, or the address it handed out, got the
// call and that no answer came back.
func (p *restPlan) noAnswer(server string) string {
	if p.upload != nil {
		return restAddressSilent
	}
	return fmt.Sprintf(restNoAnswer, server)
}

// handedOut answers err, the error of a dial to an address that the API handed
// out, whose refusal then sends nobody to the server's document.
func handedOut(err error) error {
	if refusal := (*dialRefusal)(nil); errors.As(err, &refusal) {
		refusal.handed = true
	}
	return err
}

const (
	// restAddressSilent is restNoAnswer for an upload address.
	restAddressSilent = "the upload address took the file, but no answer Straza could read came back"
	// restAddressMoved is the redirect sentence of an upload address, for the
	// status and its standard text.
	restAddressMoved = "The upload address answered HTTP %d %s, a redirect, and Straza follows none, so that the file reaches only hosts a person reviewed. Ask the API for a new address."
	// restSent follows the answer of an address that took a file, for the last
	// call of an upload, which can ask for a checksum.
	restSent = "Straza sent %s, %s. MD5 %s, SHA-256 %s."
)

// sentNameMax is the most bytes of a file's name in restSent.
const sentNameMax = 64

// sendToAddress sends req, the request of a tool with an address, which holds
// neither the server's credential nor a header of the document's list, and
// which nothing adds one to. The connection is one of its own under the address
// check of the API's: the host of the address is classed, and every address
// its name resolves to. A redirect is not followed.
func (r *RestRuntime) sendToAddress(ctx context.Context, p *restPlan, req *http.Request, built *restRequest, files *FileSend) (*mcp.CallToolResult, error) {
	guard := &dialGuard{AllowLoopback: r.AllowLoopback, name: r.name, url: built.URL, transport: r.once.Clone()}
	guard.transport.DialContext = guard.dialOnce
	if err := guard.refuseHost(); err != nil {
		return nil, handedOut(err)
	}
	// The transport itself follows no redirect and quotes no address.
	way := restWay{do: func(req *http.Request) (*http.Response, error) {
		resp, err := guard.transport.RoundTrip(req)
		if err != nil {
			return nil, &url.Error{Op: req.Method[:1] + strings.ToLower(req.Method[1:]), URL: guard.shownURL(), Err: handedOut(err)}
		}
		return resp, nil
	}}
	if built.Pieces == nil {
		return r.send(ctx, way, p, req)
	}
	counted, sums := *files, make([]hash.Hash, len(files.Files))
	counted.Open = func(i int) (io.Reader, error) {
		content, err := files.Open(i)
		if err != nil {
			return nil, err
		}
		sums[i] = md5.New() // #nosec G401 -- an API asks for it as a checksum, and nothing trusts it
		return io.TeeReader(content, sums[i]), nil
	}
	res, err := r.sendFiles(ctx, way, p, req, built, &counted)
	if err != nil || AnswerStatus(res, nil) >= 300 {
		return res, err
	}
	// A 2xx came after the last file passed its check, so each was read whole.
	for i, f := range files.Files {
		name, _ := redact.Middle(redact.Neutralize(redact.Shown(f.Name)), sentNameMax)
		sum, _ := base64.RawURLEncoding.DecodeString(f.Digest.Value)
		res.Content = append(res.Content, &mcp.TextContent{Text: fmt.Sprintf(restSent, name, filesend.SizeWords(f.Size), hex.EncodeToString(sums[i].Sum(nil)), hex.EncodeToString(sum))})
	}
	return res, nil
}
