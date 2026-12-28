package service

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"slices"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
)

// notListed is the deny of a call of a server named straza whose tool strazad
// did not list to the window. It takes the tool's name.
const notListed = "Straza: denied, because the tool %q did not come from Straza's own MCP server in this window. " +
	"If another MCP server is named straza, give it another name. " +
	"If not, restart the coding tool, so that it loads Straza's tools again."

// gatewayName is the tool of ev, a call of a server named straza, as that
// server names it: with its app in front, unless the event names none.
func gatewayName(ev policy.Event) string {
	if ev.App == "straza" {
		return ev.ToolName
	}
	return ev.App + "__" + ev.ToolName
}

// Bounds of what the proxy reads of a tools/list: the request, which is small,
// and what it keeps at a time of strazad's answer. callRequestMax bounds what
// it reads of a tools/call that it refuses.
const (
	listRequestMax = 4 << 10
	listAnswerMax  = 8 << 20
	callRequestMax = 1 << 20
)

// readsList reports whether r, a request to the gateway, is a tools/list. It
// looks at the body of a POST of at most listRequestMax declared bytes, and r
// keeps a body that reads as the one it came with. It leaves a request that
// carries files alone, because nothing may read those before strazad asks for
// them.
func readsList(r *http.Request) bool {
	if r.Method != http.MethodPost || r.ContentLength <= 0 || r.ContentLength > listRequestMax || r.Header.Get(filesend.HeaderSession) != "" {
		return false
	}
	raw, err := peekBody(r, listRequestMax)
	var msg struct {
		Method string `json:"method"`
	}
	return err == nil && json.Unmarshal(raw, &msg) == nil && msg.Method == "tools/list"
}

// peekBody returns the first limit bytes of r's body, and r keeps a body that
// reads as the one it came with.
func peekBody(r *http.Request, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit))
	r.Body = resumed(raw, r.Body, err)
	return raw, err
}

// resumed is body again after raw was read from it and err ended that read:
// raw, then what is left of body, or err.
func resumed(raw []byte, body io.ReadCloser, err error) io.ReadCloser {
	rest := io.Reader(body)
	if err != nil {
		rest = failed{err}
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), body}
}

// failed is a reader that only answers err.
type failed struct{ err error }

func (f failed) Read([]byte) (int, error) { return 0, f.err }

// watchTools hands note the tool names of resp, strazad's answer to a
// tools/list, before the caller can read the byte that completes the list. So
// a harness never calls a tool that the service does not know yet. It reads a
// JSON answer whole and an event stream as it comes, and it leaves resp with a
// body that reads as strazad sent it. A refused request, a longer answer than
// listAnswerMax and one that breaks off give no names.
func watchTools(resp *http.Response, note func(names []string)) {
	if resp.StatusCode != http.StatusOK {
		return
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch kind {
	case "application/json":
		raw, err := io.ReadAll(io.LimitReader(resp.Body, listAnswerMax+1))
		if err == nil && len(raw) <= listAnswerMax {
			noteList(raw, note)
		}
		resp.Body = resumed(raw, resp.Body, err)
	case "text/event-stream":
		resp.Body = &toolEvents{ReadCloser: resp.Body, note: note}
	}
}

// noteList hands note the names in raw when it is an answer to a tools/list.
func noteList(raw []byte, note func(names []string)) {
	if names, ok := listedNames(raw); ok {
		note(names)
	}
}

// listedNames returns the tool names in raw, a JSON-RPC message, and false
// when its result holds no tools.
func listedNames(raw []byte) ([]string, bool) {
	var msg struct {
		Result struct {
			Tools json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Result.Tools == nil {
		return nil, false
	}
	// One tool is decoded at a time, and no more of them than the service
	// keeps, because many small ones would hold far more memory than raw.
	dec := json.NewDecoder(bytes.NewReader(msg.Result.Tools))
	if open, err := dec.Token(); err != nil || open != json.Delim('[') {
		return nil, open == nil && err == nil // null is an empty list
	}
	var names []string
	for n := 0; n < maxListedTools && dec.More(); n++ {
		var tool struct {
			Name string `json:"name"`
		}
		if dec.Decode(&tool) != nil {
			return nil, false
		}
		if tool.Name != "" {
			names = append(names, tool.Name)
		}
	}
	return names, true
}

// toolEvents is an event stream that answers a tools/list. It passes the
// stream on as it comes and notes the tools of an event before the caller gets
// the line end that completes it. It keeps at most listAnswerMax bytes of one
// event, and of a longer one nothing.
type toolEvents struct {
	io.ReadCloser
	note func(names []string)
	line []byte // the line that is being read
	data []byte // the data lines of the event so far
	over bool   // the event is over listAnswerMax
}

func (e *toolEvents) Read(p []byte) (int, error) {
	n, err := e.ReadCloser.Read(p)
	rest := p[:n]
	for {
		line, after, ended := bytes.Cut(rest, []byte("\n"))
		e.keep(line)
		if !ended {
			break
		}
		e.endLine()
		rest = after
	}
	if err == io.EOF {
		// A caller may take the last event without the empty line.
		e.endLine()
		e.endEvent()
	}
	return n, err
}

// keep adds part to the line. Of an event that is too long it keeps only
// enough of each line to tell the empty one that ends it.
func (e *toolEvents) keep(part []byte) {
	if e.over = e.over || len(e.data)+len(e.line)+len(part) > listAnswerMax+len("data: "); e.over {
		const enough = 2
		e.data, e.line = nil, slices.Clone(e.line[:min(len(e.line), enough)])
		part = part[:min(len(part), enough)]
	}
	e.line = append(e.line, part...)
}

// endLine takes the line that ended: its value when it is a data line, and the
// end of the event when it is empty.
func (e *toolEvents) endLine() {
	line := bytes.TrimSuffix(e.line, []byte("\r"))
	value, data := bytes.CutPrefix(line, []byte("data:"))
	switch {
	case len(line) == 0:
		e.endEvent()
	case data && !e.over:
		e.data = append(append(e.data, bytes.TrimPrefix(value, []byte(" "))...), '\n')
	}
	e.line = e.line[:0]
}

// endEvent notes the tools of the event that ended.
func (e *toolEvents) endEvent() {
	if len(e.data) > 0 {
		noteList(e.data, e.note)
	}
	e.data, e.over = nil, false
}
