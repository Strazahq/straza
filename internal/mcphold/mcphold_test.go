package mcphold

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// peer is an MCP server written by hand. It answers initialize with the
// revision speaks, or with the one asked for when speaks is empty, and a
// tools/call with result. It keeps every request it got.
type peer struct {
	speaks, result string
	mu             sync.Mutex
	got            []string // the method of each message, and DELETE
	offered        string   // the revision the last initialize asked for
}

// answer answers one message, "" for a notification.
func (p *peer) answer(raw []byte) string {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	_ = json.Unmarshal(raw, &msg)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, msg.Method)
	if len(msg.ID) == 0 {
		return ""
	}
	result := `{}`
	switch msg.Method {
	case "server/discover":
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"no such method"}}`, msg.ID)
	case "initialize":
		p.offered = msg.Params.ProtocolVersion
		speaks := p.speaks
		if speaks == "" {
			speaks = msg.Params.ProtocolVersion
		}
		result = fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{"tools":{}},"serverInfo":{"name":"peer","version":"1"}}`, speaks)
	case "tools/call":
		result = p.result
	}
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, msg.ID, result)
}

func (p *peer) count(method string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.got) - len(slices.DeleteFunc(slices.Clone(p.got), func(m string) bool { return m == method }))
}

// overHTTP serves p over streamable HTTP, with event streams when stream is
// set, and answers the client transport.
func (p *peer) overHTTP(t *testing.T, stream bool) mcp.Transport {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			p.mu.Lock()
			p.got = append(p.got, r.Method)
			p.mu.Unlock()
			return
		}
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Mcp-Session-Id", "s-1")
		switch out := p.answer(raw); {
		case out == "":
			w.WriteHeader(http.StatusAccepted)
		case stream:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: %s\n\n", out)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, out)
		}
	}))
	t.Cleanup(srv.Close)
	return &mcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true}
}

// overPipes serves p over a pair of pipes, one message a line, as a process
// answers on its stdout.
func (p *peer) overPipes(t *testing.T) mcp.Transport {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		defer func() { _ = outW.Close() }()
		for lines := bufio.NewScanner(inR); lines.Scan(); {
			if out := p.answer(lines.Bytes()); out != "" {
				_, _ = io.WriteString(outW, out+"\n")
			}
		}
	}()
	return &mcp.IOTransport{Reader: outR, Writer: inW}
}

func impl() *mcp.Implementation { return &mcp.Implementation{Name: "hold-test", Version: "1"} }

// TestConnectHoldsTheRevision pins what a connection offers and what it takes
// for an answer, over JSON answers, event streams and pipes: every client
// offers 2025-11-25 in initialize and never sends server/discover, an older
// revision is spoken, a newer one ends the session with a RevisionError, and
// a revision the SDK does not know is its own error.
func TestConnectHoldsTheRevision(t *testing.T) {
	t.Parallel()
	lanes := map[string]func(*peer) mcp.Transport{
		"JSON":         func(p *peer) mcp.Transport { return p.overHTTP(t, false) },
		"event stream": func(p *peer) mcp.Transport { return p.overHTTP(t, true) },
		"pipes":        func(p *peer) mcp.Transport { return p.overPipes(t) },
	}
	rows := []struct {
		name, speaks string
		refused      bool // by the revision held
		failed       bool // by the SDK
	}{
		{"the revision offered", "", false, false},
		{"2025-06-18", "2025-06-18", false, false},
		{"2025-03-26", "2025-03-26", false, false},
		{"2024-11-05", "2024-11-05", false, false},
		{"2026-07-28", "2026-07-28", true, false},
		{"a revision nobody knows", "2031-01-01", false, true},
	}
	for lane, over := range lanes {
		for _, row := range rows {
			p := &peer{speaks: row.speaks}
			cs, err := Connect(context.Background(), impl(), nil, over(p))
			var refusal *RevisionError
			switch refused := errors.As(err, &refusal); {
			case refused != row.refused, (err != nil) != (row.refused || row.failed):
				t.Errorf("%s, %s: Connect = %v, want a RevisionError %v", lane, row.name, err, row.refused)
			case refused && refusal.Answered != row.speaks:
				t.Errorf("%s, %s: the refusal names %q", lane, row.name, refusal.Answered)
			}
			if p.offered != Revision || p.count("server/discover") != 0 {
				t.Errorf("%s, %s: offered %q and sent %d server/discover, want %s and none", lane, row.name, p.offered, p.count("server/discover"), Revision)
			}
			if err == nil {
				_ = cs.Close()
			} else if lane != "pipes" && p.count(http.MethodDelete) != 1 {
				t.Errorf("%s, %s: the refused session was ended %d times, want once", lane, row.name, p.count(http.MethodDelete))
			}
		}
	}
}

// TestRevisionErrorText pins the sentence an operator reads.
func TestRevisionErrorText(t *testing.T) {
	t.Parallel()
	const want = "the server answered with the MCP revision 2026-07-28, which Straza does not speak yet. " +
		"An administrator sets the server to speak 2025-11-25 as well, or installs a version of it that does"
	if got := (&RevisionError{Answered: "2026-07-28"}).Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// inputAnswers are the answers that ask for input instead of finishing a
// request, by name.
var inputAnswers = map[string]string{
	"requests":           `{"resultType":"input_required","inputRequests":{"a":{"method":"elicitation/create","params":{"message":"sure?","requestedSchema":{"type":"object"}}}}}`,
	"roots":              `{"resultType":"input_required","inputRequests":{"r":{"method":"roots/list"}}}`,
	"requests, no type":  `{"inputRequests":{"r":{"method":"roots/list"}}}`,
	"only a state":       `{"resultType":"input_required","requestState":"s"}`,
	"a state, no type":   `{"requestState":"s"}`,
	"neither":            `{"resultType":"input_required"}`,
	"with content":       `{"resultType":"input_required","content":[{"type":"text","text":"x"}],"contents":[]}`,
	"requests and state": `{"resultType":"input_required","requestState":"s","inputRequests":{"r":{"method":"roots/list"}}}`,
}

// TestCallIsSentOnce pins that the SDK never repeats a call whose answer asks
// for input, and hands the answer on, also when the caller set options of its
// own, which stay as they were.
func TestCallIsSentOnce(t *testing.T) {
	t.Parallel()
	for name, answer := range inputAnswers {
		for _, opts := range []*mcp.ClientOptions{nil, {}, {MultiRoundTrip: &mcp.MultiRoundTripOptions{}}} {
			p := &peer{result: answer}
			cs, err := Connect(context.Background(), impl(), opts, p.overHTTP(t, false))
			if err != nil {
				t.Fatal(err)
			}
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "act"})
			if err != nil {
				t.Errorf("%s: the call = %v", name, err)
			} else if out, err := FinishedCall("up", res); out != nil || !errors.As(err, new(*InputRequiredError)) {
				t.Errorf("%s: FinishedCall took it for a result", name)
			}
			if n := p.count("tools/call"); n != 1 {
				t.Errorf("%s: the call was sent %d times, want once", name, n)
			}
			if opts != nil && opts.MultiRoundTrip != nil && opts.MultiRoundTrip.Disabled {
				t.Errorf("%s: Connect wrote the caller's options", name)
			}
			_ = cs.Close()
		}
	}
}

// TestConnectKeepsTheCallersOptions pins that a caller's capabilities reach
// the server.
func TestConnectKeepsTheCallersOptions(t *testing.T) {
	t.Parallel()
	var caps string
	p := &peer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"initialize"`) {
			caps = string(raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, p.answer(raw))
	}))
	t.Cleanup(srv.Close)
	cs, err := Connect(context.Background(), impl(), &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}},
		&mcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = cs.Close()
	if !strings.Contains(caps, `"capabilities":{}`) {
		t.Errorf("initialize = %s, want the caller's empty capabilities", caps)
	}
}

// TestFinished pins which answers count as a result, and that a result loses
// every member of a later revision and keeps the rest.
func TestFinished(t *testing.T) {
	t.Parallel()
	calls := []struct{ name, sent, want string }{
		{"a text", `{"content":[{"type":"text","text":"x"}]}`, `{"content":[{"type":"text","text":"x"}]}`},
		{"complete", `{"resultType":"complete","_meta":{"k":1},"content":[],"isError":true}`, `{"_meta":{"k":1},"content":[],"isError":true}`},
		{"complete with a state", `{"resultType":"complete","requestState":"s","content":[{"type":"text","text":"x"}]}`, `{"content":[{"type":"text","text":"x"}]}`},
		{"structured content and a state", `{"requestState":"s","structuredContent":{"a":1}}`, `{"content":[],"structuredContent":{"a":1}}`},
		{"structured content of null", `{"content":[],"structuredContent":null}`, `{"content":[]}`},
		{"nothing", `{}`, `{"content":[]}`},
	}
	for _, row := range calls {
		res := new(mcp.CallToolResult)
		if err := json.Unmarshal([]byte(row.sent), res); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		out, err := FinishedCall("up", res)
		if got, _ := json.Marshal(out); err != nil || string(got) != row.want {
			t.Errorf("%s: FinishedCall = %s, %v, want %s", row.name, got, err, row.want)
		}
	}
	for name, sent := range inputAnswers {
		res := new(mcp.ReadResourceResult)
		if err := json.Unmarshal([]byte(sent), res); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if FinishedRead(res) {
			t.Errorf("%s: FinishedRead took it for a result", name)
		}
	}
	for _, sent := range []string{`{"contents":[]}`, `{"resultType":"complete","ttlMs":5,"contents":[{"uri":"ui://x","text":"x"}]}`,
		`{"requestState":"s","contents":[{"uri":"ui://x","text":"x"}]}`} {
		res := new(mcp.ReadResourceResult)
		if err := json.Unmarshal([]byte(sent), res); err != nil {
			t.Fatal(err)
		}
		if !FinishedRead(res) {
			t.Errorf("FinishedRead refused %s", sent)
		}
	}
	if out, err := FinishedCall("up", nil); out != nil || err != nil {
		t.Errorf("FinishedCall(nil) = %v, %v, want nil and nil", out, err)
	}
}

// TestNewServerHoldsTheRevision pins what a harness gets from a server made
// here: the revision it offers up to 2025-11-25, 2025-11-25 for a newer or an
// unknown one, and an error for server/discover, after which a client of the
// new revision falls back to initialize.
func TestNewServerHoldsTheRevision(t *testing.T) {
	t.Parallel()
	for _, opts := range []*mcp.ServerOptions{nil, {Instructions: "hello"}} {
		for offer, want := range map[string]string{
			"2026-07-28": Revision, "2031-01-01": Revision, "2025-11-25": "2025-11-25", "2025-06-18": "2025-06-18", "2024-11-05": "2024-11-05",
		} {
			ct, st := mcp.NewInMemoryTransports()
			ss, err := NewServer(impl(), opts).Connect(context.Background(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := ct.Connect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			ask := func(body string) string {
				msg, err := decode(body)
				if err != nil {
					t.Fatal(err)
				}
				if err := conn.Write(context.Background(), msg); err != nil {
					t.Fatal(err)
				}
				out, err := conn.Read(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return encode(t, out)
			}
			if got := ask(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
				`"io.modelcontextprotocol/clientInfo":{"name":"h","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`); !strings.Contains(got, `"error"`) {
				t.Errorf("server/discover = %s, want an error", got)
			}
			got := ask(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"h","version":"1"}}}`, offer))
			if !strings.Contains(got, fmt.Sprintf(`"protocolVersion":%q`, want)) {
				t.Errorf("a harness that offers %s got %s, want %s", offer, got, want)
			}
			if opts != nil && (!strings.Contains(got, `"instructions":"hello"`) || opts.SupportedProtocolVersions != nil) {
				t.Errorf("the server lost or wrote the caller's options: %s", got)
			}
			_ = conn.Close()
			_ = ss.Wait()
		}
	}
	// A client of the SDK that is held by nothing agrees on the held revision.
	ct, st := mcp.NewInMemoryTransports()
	if _, err := NewServer(impl(), nil).Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(impl(), nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cs.InitializeResult().ProtocolVersion; got != Revision {
		t.Errorf("a client of the SDK agreed on %s, want %s", got, Revision)
	}
	_ = cs.Close()
}
