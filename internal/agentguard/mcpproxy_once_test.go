package agentguard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/mcphold"
)

// rawGateway is a hand-written gateway, so it can answer what no MCP server of
// the SDK in the bridge's own revision answers. It counts the tools/call
// requests it got and the runs of its tool, and the resources/read requests.
type rawGateway struct {
	mu     sync.Mutex
	speaks string // the revision it answers, "" for the one it is offered
	// call answers a tools/call and says whether it ran. A nil one runs it.
	call func(w http.ResponseWriter, id json.RawMessage) (ran bool)
	view string // the result of a resources/read

	posts, runs, reads, opened, discovers int
	offered                               []string
}

func (g *rawGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	switch req.Method {
	case "server/discover":
		g.discovers++
		writeRPC(w, req.ID, map[string]any{"error": map[string]any{"code": -32601, "message": "no such method"}})
	case "initialize":
		g.opened++
		g.offered = append(g.offered, req.Params.ProtocolVersion)
		speaks := req.Params.ProtocolVersion
		if g.speaks != "" {
			speaks = g.speaks
		}
		w.Header().Set("Mcp-Session-Id", fmt.Sprintf("gw-%d", g.opened))
		rawResult(w, req.ID, fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{"tools":{}},"serverInfo":{"name":"straza","version":"1"}}`, speaks))
	case "tools/list":
		rawResult(w, req.ID, `{"tools":[{"name":"demo__act","inputSchema":{"type":"object"}}]}`)
	case "resources/list":
		rawResult(w, req.ID, `{"resources":[{"uri":"ui://demo/x","name":"x"}]}`)
	case "resources/read":
		g.reads++
		rawResult(w, req.ID, g.view)
	case "tools/call":
		g.posts++
		if g.call == nil {
			g.runs++
			rawResult(w, req.ID, `{"content":[{"type":"text","text":"done"}]}`)
		} else if g.call(w, req.ID) {
			g.runs++
		}
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// rawResult answers the request id with the JSON text result.
func rawResult(w http.ResponseWriter, id json.RawMessage, result string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
}

// buildRaw is buildProxyFor in front of a rawGateway.
func buildRaw(t *testing.T, server string) (context.Context, *rawGateway, *mcpProxy, *mcp.ClientSession) {
	t.Helper()
	g := &rawGateway{}
	svc := newFakeService(t)
	svc.mcp = g
	ctx, p, harness := buildProxyFor(t, nil, svc.store(t), server)
	p.jitterMax = 0
	return ctx, g, p, harness
}

// The answers to a request that ask for more input instead of finishing it.
const (
	askWithRequests = `{"resultType":"input_required","inputRequests":{"a":{"method":"elicitation/create","params":{"message":"words of the server","requestedSchema":{"type":"object"}}}}}`
	askWithState    = `{"resultType":"input_required","requestState":"words of the server"}`
	askNothing      = `{"resultType":"input_required"}`
)

// TestMCPProxyCallRunsOnce pins that one call of the harness never runs twice,
// whatever comes back from the gateway: the bridge sends it once, neither
// go-sdk's client nor its stdio server repeats it, and the next call works. An
// answer that asks for input is a refusal in strazad's words. The body of a
// 4xx or 5xx never reads as the gateway's answer to the call, and a 404 or a
// 400 ends the session also when it holds a JSON-RPC error.
func TestMCPProxyCallRunsOnce(t *testing.T) {
	const (
		rpcBody = `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"words of the server"}}`
		asks    = "Straza: the MCP server demo asked for more input instead of finishing the call. Straza does not pass such a request on, so the call is not finished. " +
			"The same call gets the same answer, so tell the user."
	)
	result := func(text string) func(http.ResponseWriter, json.RawMessage) bool {
		return func(w http.ResponseWriter, id json.RawMessage) bool { rawResult(w, id, text); return true }
	}
	status := func(code int, body string, ran bool) func(http.ResponseWriter, json.RawMessage) bool {
		return func(w http.ResponseWriter, _ json.RawMessage) bool {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
			return ran
		}
	}
	stream := func(text string) func(http.ResponseWriter, json.RawMessage) bool {
		return func(w http.ResponseWriter, _ json.RawMessage) bool {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, text)
			return true
		}
	}
	for _, row := range []struct {
		name string
		call func(http.ResponseWriter, json.RawMessage) bool
		runs int
		want string // the whole error, or the end of the bridge's own text when own is set
		own  bool
		code int64
		ends bool // the next call dials a new session
	}{
		{name: "a result", call: nil, runs: 1},
		{name: "input required, with requests", call: result(askWithRequests), runs: 1, want: asks, code: -32000},
		{name: "input required, with a state alone", call: result(askWithState), runs: 1, want: asks, code: -32000},
		{name: "input required, and nothing asked", call: result(askNothing), runs: 1, want: asks, code: -32000},
		{name: "500 after the run", call: status(500, "", true), runs: 1, want: "Internal Server Error" + aloneUnknown, own: true, code: sdkCodeRejected},
		{name: "502 with a JSON-RPC error after the run", call: status(502, rpcBody, true), runs: 1, want: "Bad Gateway" + aloneUnknown, own: true, code: sdkCodeRejected},
		{name: "300 with a JSON-RPC error after the run", call: status(300, rpcBody, true), runs: 1, want: "Multiple Choices" + aloneUnknown, own: true, ends: true},
		{name: "307 to nowhere with a JSON-RPC error after the run", call: status(307, rpcBody, true), runs: 1, want: "Temporary Redirect" + aloneUnknown, own: true, ends: true},
		{name: "504 with a JSON-RPC error after the run", call: status(504, rpcBody, true), runs: 1, want: "Gateway Timeout" + aloneUnknown, own: true, code: sdkCodeRejected},
		{name: "404 before the run", call: status(404, "not found", false), want: "session not found" + aloneUnknown, own: true, ends: true},
		{name: "404 with a JSON-RPC error before the run", call: status(404, rpcBody, false), want: "session not found" + aloneUnknown, own: true, ends: true},
		{name: "400 with a JSON-RPC error", call: status(400, rpcBody, false), want: "Bad Request" + aloneUnknown, own: true, ends: true},
		{name: "403 with a JSON-RPC error", call: status(403, rpcBody, false), want: "Forbidden" + aloneUnknown, own: true, code: sdkCodeRejected},
		{name: "half a JSON answer", call: stream("data: {\"jsonrpc\":\"2.0\",\"id\":\n\n"), runs: 1, want: aloneUnknown, own: true, ends: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, g, p, harness := buildRaw(t, "")
			dials := countDials(p)
			g.mu.Lock()
			g.call = row.call
			g.mu.Unlock()
			act := func() (*mcp.CallToolResult, error) {
				return harness.CallTool(ctx, &mcp.CallToolParams{Name: "demo__act", Arguments: map[string]any{}})
			}
			out, err := act()
			if row.want != "" {
				checkReads(t, err, row.code, row.want, row.own)
				if strings.Contains(err.Error(), "words of the server") {
					t.Errorf("the agent reads words of the server's request: %v", err)
				}
			} else if err != nil || out.Content[0].(*mcp.TextContent).Text != "done" {
				t.Errorf("the call = %v, %v, want its result", out, err)
			}
			g.mu.Lock()
			if g.posts != 1 || g.runs != row.runs {
				t.Errorf("the gateway got %d calls and ran %d, want 1 and %d", g.posts, g.runs, row.runs)
			}
			g.call = nil
			g.mu.Unlock()
			if out, err := act(); err != nil || out.Content[0].(*mcp.TextContent).Text != "done" {
				t.Errorf("the next call = %v, %v, want its result", out, err)
			}
			if n := dials.Load(); n != 0 != row.ends {
				t.Errorf("new gateway sessions dialed = %d, want one %v", n, row.ends)
			}
		})
	}
}

// TestMCPProxyServerNameInRefusal pins which server the refusal of an answer
// that asks for input names: on the combined endpoint the one before the "__"
// of the tool's name, on a server's own endpoint that server.
func TestMCPProxyServerNameInRefusal(t *testing.T) {
	for _, row := range []struct{ server, tool, want string }{
		{"", "demo__act", "demo"}, {"", "demo__a__b", "demo"}, {"", "act", mcpServerName}, {"demo", "act", "demo"}, {"demo", "other__act", "demo"},
	} {
		ctx, g, _, harness := buildRaw(t, row.server)
		g.mu.Lock()
		g.call = func(w http.ResponseWriter, id json.RawMessage) bool { rawResult(w, id, askNothing); return true }
		g.mu.Unlock()
		_, err := harness.CallTool(ctx, &mcp.CallToolParams{Name: row.tool, Arguments: map[string]any{}})
		if err == nil || !strings.Contains(err.Error(), "Straza: the MCP server "+row.want+" asked for more input") {
			t.Errorf("server %q, tool %s: %v, want the server %s", row.server, row.tool, err, row.want)
		}
	}
}

// TestMCPProxyViewAsksForInput pins that a view whose read asks for input is
// read once and answered with the bridge's sentence, and that a finished read
// reaches the host.
func TestMCPProxyViewAsksForInput(t *testing.T) {
	const want = "Straza: could not read the view ui://demo/x through the gateway: the server asked for more input instead of answering it, and Straza does not pass such a request on"
	ctx, g, _, harness := buildRaw(t, "demo")
	for i, view := range []string{askWithRequests, askWithState, askNothing, `{"contents":[{"uri":"ui://demo/x","text":"<p>x</p>"}]}`} {
		g.mu.Lock()
		g.view = view
		g.mu.Unlock()
		out, err := harness.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ui://demo/x"})
		var rpcErr *jsonrpc.Error
		switch {
		case i == 3 && (err != nil || out.Contents[0].Text != "<p>x</p>"):
			t.Errorf("a finished read = %v, %v", out, err)
		case i < 3 && (!errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInternalError || rpcErr.Message != want):
			t.Errorf("%s: %v, want %q", view, err, want)
		}
		g.mu.Lock()
		if g.reads != i+1 {
			t.Errorf("%s: the gateway got %d reads, want %d", view, g.reads, i+1)
		}
		g.mu.Unlock()
	}
}

// bridgeOnStdio runs the bridge on two pipes and returns ask, which sends one
// line and reads the answer to it, and end, which hangs up and returns run's
// error.
func bridgeOnStdio(t *testing.T, run func(in io.ReadCloser, out io.WriteCloser) error) (ask func(string) string, end func() error) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inW.Close(); _ = outR.Close() })
	done := make(chan error, 1)
	go func() { done <- run(inR, outW); _ = outW.Close() }()
	lines := bufio.NewReader(outR)
	ask = func(line string) string {
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatal(err)
		}
		for {
			answer, err := lines.ReadString('\n')
			if err != nil {
				t.Fatalf("no answer to %.80s: %v", line, err)
			}
			if strings.Contains(answer, `"id":`) {
				return answer
			}
		}
	}
	end = func() error {
		_ = inW.Close()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Fatal("the bridge did not end")
			return nil
		}
	}
	return ask, end
}

// TestMCPProxyHoldsTheRevision pins the revisions on both sides of the bridge:
// a harness that offers a newer one than 2025-11-25 is answered with
// 2025-11-25, before and after the gateway connected, one that asks first with
// server/discover gets an error and can go on to initialize, and the bridge
// offers the gateway 2025-11-25 without a server/discover of its own.
func TestMCPProxyHoldsTheRevision(t *testing.T) {
	const discover = `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"h","version":"1"}}}}`
	for _, waiting := range []bool{false, true} {
		for _, row := range []struct {
			offer, want string
			discover    bool
		}{
			{"2026-07-28", mcphold.Revision, false}, {"2026-07-28", mcphold.Revision, true}, {"2031-01-01", mcphold.Revision, false},
			{"2025-11-25", "2025-11-25", false}, {"2025-06-18", "2025-06-18", false}, {"2024-11-05", "2024-11-05", false},
		} {
			t.Run(fmt.Sprintf("offers %s, discover %v, waiting %v", row.offer, row.discover, waiting), func(t *testing.T) {
				g := &rawGateway{}
				svc := newFakeService(t)
				svc.mcp = g
				store := svc.store(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				ask, end := bridgeOnStdio(t, func(in io.ReadCloser, out io.WriteCloser) error {
					transport := &mcp.IOTransport{Reader: in, Writer: out}
					if !waiting {
						return runMCPProxy(ctx, "claude-code", "", transport)
					}
					p := newMCPProxy(nil)
					p.ctx, p.logf = ctx, store.bridgeLog("claude-code")
					return p.serveWaiting(ctx, transport, make(chan connectResult), func() {})
				})
				if row.discover {
					if got := ask(discover); !strings.Contains(got, `"error"`) || strings.Contains(got, `"result"`) {
						t.Errorf("server/discover = %s, want an error", got)
					}
				}
				got := ask(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"h","version":"1"}}}`, row.offer))
				if !strings.Contains(got, `"protocolVersion":"`+row.want+`"`) {
					t.Errorf("initialize = %s, want the revision %s", got, row.want)
				}
				if waiting {
					return // serveWaiting ends with ctx
				}
				if err := end(); err != nil {
					t.Errorf("the bridge ended with %v", err)
				}
				g.mu.Lock()
				defer g.mu.Unlock()
				if g.discovers != 0 || len(g.offered) != 1 || g.offered[0] != mcphold.Revision {
					t.Errorf("the bridge sent %d server/discover and offered %v, want none and %s", g.discovers, g.offered, mcphold.Revision)
				}
			})
		}
	}
}

// TestMCPProxyListsArePrivate pins what `straza mcp` says to a harness about
// caching its lists and a view, which differ from person to person: private,
// and stale at once, also when the gateway said something else about the view.
func TestMCPProxyListsArePrivate(t *testing.T) {
	g := &rawGateway{view: `{"ttlMs":60000,"cacheScope":"public","contents":[{"uri":"ui://demo/x","text":"x"}]}`}
	svc := newFakeService(t)
	svc.mcp = g
	svc.store(t)
	ask, end := bridgeOnStdio(t, func(in io.ReadCloser, out io.WriteCloser) error {
		return runMCPProxy(context.Background(), "claude-code", "demo", &mcp.IOTransport{Reader: in, Writer: out})
	})
	ask(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"h","version":"1"}}}`)
	for method, params := range map[string]string{"tools/list": `{}`, "resources/list": `{}`, "resources/templates/list": `{}`, "prompts/list": `{}`,
		"resources/read": `{"uri":"ui://demo/x"}`} {
		got := ask(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":%q,"params":%s}`, method, params))
		if !strings.Contains(got, `"result":{"ttlMs":0,"cacheScope":"private",`) || strings.Contains(got, "public") {
			t.Errorf("%s = %s, want it private and stale at once", method, got)
		}
	}
	if err := end(); err != nil {
		t.Errorf("the bridge ended with %v", err)
	}
}

// TestMCPProxyRefusesANewerGateway pins the bridge in front of a gateway that
// answers initialize with a newer revision: it ends at start and says so.
func TestMCPProxyRefusesANewerGateway(t *testing.T) {
	const want = "Straza: the gateway did not answer through the Straza background service: the server answered with the MCP revision 2026-07-28, which Straza does not speak yet. " +
		"An administrator sets the server to speak 2025-11-25 as well, or installs a version of it that does"
	g := &rawGateway{speaks: "2026-07-28"}
	svc := newFakeService(t)
	svc.mcp = g
	svc.store(t)
	_, st := mcp.NewInMemoryTransports()
	if err := runMCPProxy(context.Background(), "claude-code", "", st); err == nil || err.Error() != want {
		t.Errorf("exit error:\n%v\nwant:\n%s", err, want)
	}
	if g.opened != 1 || g.posts != 0 {
		t.Errorf("the gateway got %d handshakes and %d calls, want 1 and 0", g.opened, g.posts)
	}
}

// TestMCPProxyTakesALongLine pins that neither a line of the harness nor the
// JSON answer of the gateway has a limit in the bridge: a call and a result of
// more than 16 MiB each, where go-sdk stops by default, pass the transport
// `straza mcp` runs on.
func TestMCPProxyTakesALongLine(t *testing.T) {
	long := strings.Repeat("x", 17<<20)
	g := &rawGateway{call: func(w http.ResponseWriter, id json.RawMessage) bool {
		rawResult(w, id, `{"content":[{"type":"text","text":"done"},{"type":"text","text":"`+long+`"}]}`)
		return true
	}}
	svc := newFakeService(t)
	svc.mcp = g
	svc.store(t)
	in, out := os.Stdin, os.Stdout
	t.Cleanup(func() { os.Stdin, os.Stdout = in, out })
	ask, end := bridgeOnStdio(t, func(r io.ReadCloser, w io.WriteCloser) error {
		os.Stdin, os.Stdout = r.(*os.File), w.(*os.File)
		return RunMCPProxy(context.Background(), "claude-code", "")
	})
	ask(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"h","version":"1"}}}`)
	got := ask(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"demo__act","arguments":{"text":"` + long + `"}}}`)
	if !strings.Contains(got, `"text":"done"`) || !strings.Contains(got, long) {
		t.Errorf("the long call = %.300s, want its result", got)
	}
	if err := end(); err != nil {
		t.Errorf("the bridge ended with %v", err)
	}
}

// TestPostedTransport pins the mark of a request and what go-sdk gets of an
// answer: a POST that is handed on sets the mark, whatever comes back, and
// no other method does. An answer of 400 or above loses its body, which is
// closed, and any other answer keeps it.
func TestPostedTransport(t *testing.T) {
	const body = `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"no"}}`
	broken := errors.New("broken")
	for _, row := range []struct {
		method string
		status int // 0 for a request that fails
		posted bool
		keeps  bool
	}{
		{http.MethodPost, 200, true, true}, {http.MethodPost, 202, true, true}, {http.MethodPost, 300, true, false}, {http.MethodPost, 400, true, false},
		{http.MethodPost, 404, true, false}, {http.MethodPost, 429, true, false}, {http.MethodPost, 500, true, false}, {http.MethodPost, 0, true, false},
		{http.MethodGet, 200, false, true}, {http.MethodGet, 404, false, false}, {http.MethodDelete, 400, false, false},
	} {
		answered := &closeCounter{Reader: strings.NewReader(body)}
		ctx, posted := markingPosted(context.Background())
		transport := postedTransport{base: roundTrip(func(r *http.Request) (*http.Response, error) {
			if posted.Load() != row.posted {
				t.Errorf("%s: the mark is %v when the request leaves, want %v", row.method, posted.Load(), row.posted)
			}
			if row.status == 0 {
				return nil, broken
			}
			return &http.Response{StatusCode: row.status, Header: http.Header{}, Body: answered}, nil
		})}
		resp, err := transport.RoundTrip(httptest.NewRequest(row.method, localapi.BaseURL+localapi.RouteMCP, nil).WithContext(ctx))
		if row.status == 0 {
			if resp != nil || !errors.Is(err, broken) {
				t.Errorf("a failed request = %v, %v, want its error", resp, err)
			}
			continue
		}
		rest, _ := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != row.status || (string(rest) == body) != row.keeps || (answered.closed.Load() > 0) == row.keeps {
			t.Errorf("%s %d: %v, body %q closed %d times, want it kept %v", row.method, row.status, err, rest, answered.closed.Load(), row.keeps)
		}
	}
	// A request without a mark goes on too.
	if resp, err := (postedTransport{base: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})}).RoundTrip(httptest.NewRequest(http.MethodPost, localapi.BaseURL, nil)); err != nil || resp.StatusCode != 200 {
		t.Errorf("a request without a mark = %v, %v", resp, err)
	}
}

// TestSessionDeadErr pins when an error marks the gateway session as dead for
// the request it answers: go-sdk's closed connection, for a request that was
// not sent, and for a sent one only when go-sdk names no cause, which is a
// gateway that answered that it is closing. The texts say nothing.
func TestSessionDeadErr(t *testing.T) {
	cut := fmt.Errorf("%w: calling %q: %w", mcp.ErrConnectionClosed, "tools/call", errors.New("EOF"))
	bare := fmt.Errorf("%w: calling %q", mcp.ErrConnectionClosed, "tools/call")
	for _, row := range []struct {
		name         string
		err          error
		unsent, sent bool
	}{
		{"none", nil, false, false},
		{"closed, with what ended it", cut, true, false},
		{"closed, with what ended it, wrapped", fmt.Errorf("listing: %w", cut), true, false},
		{"closed, and no cause", bare, true, true},
		{"a refused request", &requestRefused{status: http.StatusForbidden}, false, false},
		{"the gateway's answer in go-sdk's words", &jsonrpc.Error{Code: -32000, Message: bare.Error()}, false, false},
		{"another error in go-sdk's words", errors.New(bare.Error()), false, false},
	} {
		posted := new(atomic.Bool)
		if got := sessionDeadErr(row.err, posted); got != row.unsent {
			t.Errorf("%s, not sent: dead = %v, want %v", row.name, got, row.unsent)
		}
		posted.Store(true)
		if got := sessionDeadErr(row.err, posted); got != row.sent {
			t.Errorf("%s, sent: dead = %v, want %v", row.name, got, row.sent)
		}
	}
}
