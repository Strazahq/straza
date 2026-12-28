package manager

import (
	"net/url"
	"slices"
	"strings"

	"github.com/strazahq/straza/internal/filesend"
)

// RestAddress is the request.address of a tool that sends a file to an
// address which the API handed out before (SPEC.md section 9.8).
type RestAddress struct {
	// Hosts are where the API hands out addresses: host names, or *. and one
	// for every host below it.
	Hosts []string `yaml:"hosts" json:"hosts"`
	// From names the tools of the server whose answers hold the address, each
	// with its place there, such as data.items[].url.
	From map[string]string `yaml:"from" json:"from"`
}

// The limits of a request.address (SPEC.md section 9.8).
const (
	maxRestHosts      = 8
	maxRestSources    = 16
	maxRestPlace      = 256
	maxRestPlaceSteps = 10
	// maxRestSourceBytes is the largest answer that a tool which hands out
	// addresses may return, because it is read whole for them.
	maxRestSourceBytes = 1 << 20
)

// restAddressArg is the argument that takes the address of an upload.
const restAddressArg = "address"

// target checks where the request of t goes. For a request to the API it
// answers what path answers, and for one to an address no places and false,
// because such a tool takes no parameter in a path.
func (c *restCheck) target(t *RestTool, tool string) (map[string]bool, bool) {
	if t.Request.Address == nil {
		return c.path(tool, t.Request.Path)
	}
	c.address(t, tool)
	return nil, false
}

// address checks the request.address of t as far as t alone says it. The
// compiler runs the same check over a stored tool.
func (c *restCheck) address(t *RestTool, tool string) {
	a := t.Request.Address
	if t.Request.Path != "" {
		c.fail("the tool %s has both request.path and request.address. Keep path for a request to the API, or address for one to an address that the API hands out", tool)
	}
	if len(a.Hosts) == 0 {
		c.fail("the tool %s has a request.address without hosts. List the hosts at which the API hands out addresses, such as uploads.example.com or *.blobstore.apple.com", tool)
	} else if n := len(a.Hosts); n > maxRestHosts {
		c.fail("the tool %s lists %d hosts, and the limit is 8. Keep the ones the API hands out", tool, n)
	}
	for i, h := range a.Hosts {
		switch {
		case !filesend.ValidHost(h):
			c.fail("the tool %s lists the host %s, which is not a host name. Write it in lower case without scheme, port or path, such as uploads.example.com, or with *. in front for every host below a name", tool, quoteCut(h))
		case slices.Index(a.Hosts, h) < i:
			c.fail("the tool %s lists the host %s twice. Keep one", tool, h)
		}
	}
	if m := t.Request.Method; m != "PUT" && m != "POST" {
		c.fail("the tool %s sends a file to an address with %s. Use PUT or POST", tool, plainShown(m))
	}
	switch enc := t.Request.Encoding; {
	case !filesend.Marked(t.Body):
		c.fail("the tool %s sends to an address and marks no file. An address is for files only, so mark one with x-straza-file", tool)
	case enc == "":
		c.fail(restAddressEncoding, tool, "json")
	case enc != "raw" && enc != "multipart":
		c.fail(restAddressEncoding, tool, plainShown(enc))
	}
	for _, k := range sortedKeys(t.Params) {
		if in := t.Params[k].In; in == "path" || in == "query" {
			c.fail("the tool %s has the parameter %s in the %s, and Straza sends an address as the API gave it. Keep only header parameters", tool, shownName(k, argumentRe), in)
		}
		if k == restAddressArg {
			c.fail("the tool %s has a parameter named address, which it takes already. Rename the parameter", tool)
		}
	}
	if len(a.From) == 0 {
		c.fail("the tool %s has a request.address without from. Name the tools whose answers hold the address and where it stands there, such as upload_reserve: data.uploadUrl", tool)
	} else if n := len(a.From); n > maxRestSources {
		c.fail("the tool %s takes addresses from %d tools, and the limit is 16. Keep the ones it needs", tool, n)
	}
	for _, name := range sortedKeys(a.From) {
		if place := a.From[name]; parsePlace(place) == nil {
			c.fail("the tool %s looks for the address in the answer of %s at %s, which is no place in a JSON answer. Write at most 10 names from the outside in, with dots between them and [] after a list, such as data.items[].url",
				tool, shownName(name, restToolNameRe), quoteCut(place))
		}
	}
}

// restAddressEncoding refuses an encoding that sends no file as it is. It
// takes the tool and the encoding.
const restAddressEncoding = "the tool %s sends a file to an address with the encoding %s. Use raw or multipart"

// sources checks what the request.address of t says about the rest of its
// document, the API at base and the tools ts: no host is the API's own, and
// each tool that hands out addresses is one of ts, has a path itself and
// answers no more than Straza reads whole. The compiler runs the same check.
func (c *restCheck) sources(t *RestTool, tool, base string, ts []RestTool) {
	a := t.Request.Address
	if a == nil {
		return
	}
	if u, err := url.Parse(base); err == nil && u.Hostname() != "" {
		for _, h := range a.Hosts {
			if filesend.TakesHost([]string{h}, strings.ToLower(u.Hostname())) {
				c.fail("the tool %s sends files to %s, where the API itself answers. Straza sends no credential to an address, so give this tool a path instead", tool, plainShown(h))
			}
		}
	}
	for _, name := range sortedKeys(a.From) {
		shown := shownName(name, restToolNameRe)
		i := slices.IndexFunc(ts, func(s RestTool) bool { return s.Name == name })
		if i < 0 || ts[i].Request.Address != nil {
			c.fail("the tool %s takes its address from %s, which is not a tool of this server with a request.path. Name the tool whose answer holds the address", tool, shown)
		} else if b := ts[i].MaxResponseBytes; b > maxRestSourceBytes {
			c.fail("the tool %s hands out addresses for %s and has maxResponseBytes %d. Keep it at 1048576 or below, because Straza reads the whole answer for the address", shown, tool, b)
		}
	}
}

// parsePlace reads the place of an address in a JSON answer, such as
// data.items[].url, and answers its steps from the outside in: the name of a
// property, or "" for the entries of a list. It answers nil for a text that
// is no place: one over 256 bytes or 10 names, or with a name that is empty
// or holds a bracket or a character that a reviewer cannot see. The first
// name may be missing in front of [], for an answer that is a list.
func parsePlace(place string) []string {
	names := strings.Split(place, ".")
	if place == "" || len(place) > maxRestPlace || len(names) > maxRestPlaceSteps {
		return nil
	}
	var steps []string
	for i, s := range names {
		name := s
		for strings.HasSuffix(name, "[]") {
			name = name[:len(name)-2]
		}
		switch {
		case name == "" && i == 0 && s == "[]":
		case name == "" || strings.ContainsAny(name, "[]") || textFault(name, true) != "":
			return nil
		default:
			steps = append(steps, name)
		}
		for range (len(s) - len(name)) / 2 {
			steps = append(steps, "")
		}
	}
	return steps
}
