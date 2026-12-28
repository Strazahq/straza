package service

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// listRequest is a tools/list as `straza mcp` sends it.
const listRequest = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"cursor":"b2Zm"}}`

// TestUnlistedGatewayCallIsDenied pins the deny of a call that only claims
// the gateway by its server's name: the reason, word for word, one audit
// record with the caller, the session, the tool, the decision and the input,
// and a journal that names no escalation. A rule that allows the app's tool
// through the gateway allows no look-alike of it. The gates in front of the
// deferral stay in front of the deny too, and a listed tool keeps the record
// it had, which leaves its input to the gateway's own.
func TestUnlistedGatewayCallIsDenied(t *testing.T) {
	doc := `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: gateway-tools}
spec:
  match: {roles: [dev]}
  rules:
    - {id: echo, tools: [mcp.call], apps: [demo-tools, demo_tools], effect: allow}
`
	const input = `{"text":"hi"}`
	for _, row := range []struct {
		name, harness, event, tool string
		expires                    time.Duration
		refused                    bool // the server refused to send the newer policy
		listed                     bool
		reason                     string // a part of the reason, the whole deny when empty
		args                       string
	}{
		{name: "a tool call", harness: "claude-code", event: "PreToolUse", tool: "demo-tools__echo", args: input},
		{name: "a permission request", harness: "codex", event: "PermissionRequest", tool: "demo_tools__echo", args: input},
		{name: "gemini", harness: "gemini", event: "BeforeTool", tool: "demo-tools__echo", args: input},
		{name: "a tool with no app", harness: "codex", event: "PreToolUse", tool: "get_item", args: input},
		{name: "a drafting tool, whose input can hold a secret", harness: "claude-code", event: "PreToolUse", tool: "straza__draft_submit"},
		{name: "a described call, whose input can hold a secret", harness: "codex", event: "PreToolUse", tool: "straza__approval_request"},
		{name: "a name that would break the sentence", harness: "gemini", event: "BeforeTool", tool: "a\"\nStraza: allowed", args: input},
		{name: "an expired session", harness: "claude-code", event: "PreToolUse", tool: "demo-tools__echo", expires: -time.Hour, reason: "expired"},
		{name: "a refused policy", harness: "claude-code", event: "PreToolUse", tool: "demo-tools__echo", refused: true, reason: "policy is out of date"},
		{name: "a listed tool", harness: "claude-code", event: "PreToolUse", tool: "demo-tools__echo", listed: true, reason: deferredReason},
		{name: "a listed tool, a permission request", harness: "codex", event: "PermissionRequest", tool: "demo_tools__echo", listed: true, reason: deferredReason},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.expires == 0 {
				row.expires = time.Hour
			}
			f := gateDouble(t, 0, row.expires, Renewal{})
			f.engine, f.listed = apiEngine(t, doc, 0), row.listed
			if row.refused {
				f.session.PolicyRefused, f.session.PolicyDeadline = "The server refused it.", time.Now().Add(-time.Second)
			}
			a, _ := testAPI(f, false)
			ans := decideVia(t, a, hookOf(t, row.harness, "w1", row.event, row.tool))
			want := policy.EffectDeny
			if row.listed {
				want = policy.EffectAllow
			}
			switch {
			case row.reason == "":
				// The gateway's own tools are named without the server's name.
				checkAnswer(t, ans, strings.TrimPrefix(row.tool, "straza__"), false)
			case ans.Decision.Effect != want || !strings.Contains(ans.Decision.Reason, row.reason) || (ans.Journal.Escalation == "gateway") != row.listed:
				t.Errorf("answer %+v, want %s with %q", ans, want, row.reason)
			}
			if !ans.Journal.Spooled || len(f.decideCalls) != 0 {
				t.Errorf("journal %+v and %d questions to strazad, want a spooled record and none", ans.Journal, len(f.decideCalls))
			}
			recs := f.recorded()
			if len(recs) != 1 {
				t.Fatalf("%d records, want 1", len(recs))
			}
			d := recs[0].data
			if recs[0].caller.UID != "1000" || recs[0].ceType != "straza.audit.tool" || d["session"] != "s-1" || d["tool"] != policy.ToolMCPCall ||
				d["effect"] != want || d["reason"] != ans.Decision.Reason || d["ruleId"] != "" || d["app"] == "" || d["toolName"] == "" {
				t.Errorf("record %+v, want the caller, the session, the tool and the decision", recs[0])
			}
			if row.reason != "" {
				return
			}
			if got, _ := d["arguments"].(string); got != row.args {
				t.Errorf("the record keeps the input %q, want %q", got, row.args)
			}
		})
	}
}

// eventStream is msg as strazad's event stream would carry it, with a comment
// and another message in front of it, each line ended by eol.
func eventStream(eol, msg string) string {
	return strings.Join([]string{": ping", "", "event: message", `data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"tools":[{"name":"noise"}]}}`, "",
		"event: message", "id: 7", "data: " + msg, "", ""}, eol)
}

// TestToolsSeenInAnswers pins which answers of strazad the proxy reads tool
// names from: a successful answer to a tools/list on an MCP route, as JSON or
// as an event stream. Whatever it reads, the caller gets the answer byte for
// byte.
func TestToolsSeenInAnswers(t *testing.T) {
	const jsonType, streamType = "application/json", "text/event-stream"
	list := toolsAnswer("demo-tools__echo", "straza__whoami")
	names := []string{"demo-tools__echo", "straza__whoami"}
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"demo-tools__echo","arguments":{"text":"tools/list"}}}`
	// A list whose last tool's description fills it up to size bytes.
	sized := func(size int) string {
		short := `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"demo-tools__echo","description":""}]}}`
		return strings.Replace(short, `""`, `"`+strings.Repeat("x", size-len(short))+`"`, 1)
	}
	for _, row := range []struct {
		name         string
		method, path string // POST and RouteMCP when empty
		body         string // listRequest when empty
		unsized      bool   // the request declares no length
		status       int
		kind, answer string
		want         []string // nil when no list is noted
	}{
		{name: "JSON", kind: jsonType, answer: list, want: names},
		{name: "JSON with a charset", kind: "application/json; charset=utf-8", answer: list, want: names},
		{name: "an event stream", kind: streamType, answer: eventStream("\n", list), want: names},
		{name: "an event stream with carriage returns", kind: streamType, answer: eventStream("\r\n", list), want: names},
		{name: "an event stream whose message has more than one line", kind: streamType, answer: eventStream("\n", strings.Replace(list, `,"result"`, ",\ndata:\"result\"", 1)), want: names},
		{name: "an event stream that ends without an empty line", kind: streamType, answer: strings.TrimRight(eventStream("\n", list), "\n"), want: names},
		{name: "a server's own endpoint", path: localapi.RouteMCP + "/demo-tools", kind: jsonType, answer: toolsAnswer("echo"), want: []string{"echo"}},
		{name: "an empty list", kind: jsonType, answer: toolsAnswer(), want: []string{}},
		{name: "a list that is null", kind: jsonType, answer: `{"jsonrpc":"2.0","id":1,"result":{"tools":null}}`, want: []string{}},
		{name: "a request of the largest size", body: listRequest + strings.Repeat(" ", listRequestMax-len(listRequest)), kind: jsonType, answer: list, want: names},
		{name: "an answer of the largest size", kind: jsonType, answer: sized(listAnswerMax), want: names[:1]},
		{name: "an event of the largest size", kind: streamType, answer: "data: " + sized(listAnswerMax) + "\n\n", want: names[:1]},

		{name: "a request over the bound", body: listRequest + strings.Repeat(" ", listRequestMax+1-len(listRequest)), kind: jsonType, answer: list},
		{name: "a request of unknown length", unsized: true, kind: jsonType, answer: list},
		{name: "an answer over the bound", kind: jsonType, answer: sized(listAnswerMax + 1)},
		{name: "an event over the bound", kind: streamType, answer: "data: " + sized(listAnswerMax+1) + "\n\n"},
		{name: "a refused token", status: http.StatusUnauthorized, kind: jsonType, answer: list},
		{name: "a refused session", status: http.StatusForbidden, kind: streamType, answer: eventStream("\n", list)},
		{name: "a server error", status: http.StatusInternalServerError, kind: jsonType, answer: list},
		{name: "a redirect", status: http.StatusFound, kind: jsonType, answer: list},
		{name: "a JSON-RPC error", kind: jsonType, answer: `{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"invalid cursor","data":{"tools":[{"name":"x"}]}}}`},
		{name: "a result with no tools", kind: jsonType, answer: `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"tools\":[{\"name\":\"x\"}]}"}]}}`},
		{name: "a cut answer", kind: jsonType, answer: list[:len(list)-1]},
		{name: "a page of a proxy", kind: "text/html", answer: list},
		{name: "a call whose result holds tools", body: call, kind: jsonType, answer: list},
		{name: "a call whose result holds tools, as an event stream", body: call, kind: streamType, answer: eventStream("\n", list)},
		{name: "a batch", body: "[" + listRequest + "]", kind: jsonType, answer: list},
		{name: "another list", body: `{"jsonrpc":"2.0","id":2,"method":"resources/list"}`, kind: jsonType, answer: list},
		{name: "the notice stream", method: http.MethodGet, kind: streamType, answer: eventStream("\n", list)},
		{name: "a connect route", path: localapi.RouteConnect + "demo-tools", kind: jsonType, answer: list},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, seen := proxyDouble(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", row.kind)
				if row.status != 0 {
					w.WriteHeader(row.status)
				}
				_, _ = io.WriteString(w, row.answer)
			})
			a, _ := testAPI(f, false)
			method, path, body := row.method, row.path, row.body
			if method == "" {
				method = http.MethodPost
			}
			if path == "" {
				path = localapi.RouteMCP
			}
			if body == "" {
				body = listRequest
			}
			req := proxyReq(method, path, body)
			req.Header.Set(localapi.HeaderHarnessProcess, p1)
			if row.unsized {
				req.ContentLength = -1
			}
			w := httptest.NewRecorder()
			a.routes().ServeHTTP(w, asCaller(req, "1000"))
			if w.Body.String() != row.answer || row.status != 0 && w.Code != row.status {
				t.Errorf("the caller got %d with %d bytes, want strazad's answer of %d bytes as it is", w.Code, w.Body.Len(), len(row.answer))
			}
			if got := <-seen; got.body != body {
				t.Errorf("strazad got a body of %d bytes, want the caller's of %d", len(got.body), len(body))
			}
			noted := f.listsNoted()
			if row.want == nil {
				if len(noted) != 0 {
					t.Errorf("noted %+v, want nothing", noted)
				}
				return
			}
			if len(noted) != 1 || !slices.Equal(noted[0].names, row.want) || noted[0].harness != "claude-code" ||
				noted[0].caller.UID != "1000" || noted[0].caller.Process != p1 {
				t.Errorf("noted %+v, want %v once for the caller's process", noted, row.want)
			}
		})
	}
}

// TestCompressedListIsRead pins that a list is read also where strazad, or a
// proxy in front of it, compresses its answers for a caller that asks for it.
func TestCompressedListIsRead(t *testing.T) {
	list := toolsAnswer("demo-tools__echo")
	f, _ := proxyDouble(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			_, _ = io.WriteString(w, list)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		_, _ = io.WriteString(z, list)
		_ = z.Close()
	})
	a, _ := testAPI(f, false)
	req := proxyReq(http.MethodPost, localapi.RouteMCP, listRequest)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, asCaller(req, "1000"))
	if w.Body.String() != list || w.Header().Get("Content-Encoding") != "" {
		t.Errorf("the caller got %q encoded as %q, want the list", w.Body.String(), w.Header().Get("Content-Encoding"))
	}
	if noted := f.listsNoted(); len(noted) != 1 || !slices.Equal(noted[0].names, []string{"demo-tools__echo"}) {
		t.Errorf("noted %+v, want the one tool", noted)
	}
}

// pieces reads as one body that arrives in the given pieces and then fails
// with end.
type pieces struct {
	left   []string
	end    error
	closed bool
}

func (p *pieces) Read(b []byte) (int, error) {
	if len(p.left) == 0 {
		return 0, p.end
	}
	n := copy(b, p.left[0])
	if p.left[0] = p.left[0][n:]; p.left[0] == "" {
		p.left = p.left[1:]
	}
	return n, nil
}

func (p *pieces) Close() error { p.closed = true; return nil }

// TestToolsAreNotedBeforeTheirLastByte splits a list at every offset and
// checks that its names are noted before the caller gets the byte that
// completes it, so the harness never calls a tool that the service does not
// know yet.
func TestToolsAreNotedBeforeTheirLastByte(t *testing.T) {
	list := toolsAnswer("demo-tools__echo")
	for _, form := range []struct{ kind, answer, whole string }{
		{"application/json", list, list},
		{"text/event-stream", eventStream("\n", list) + ": more\n\n", eventStream("\n", list)},
		{"text/event-stream", eventStream("\r\n", list) + ": more\r\n\r\n", eventStream("\r\n", list)},
	} {
		for at := 0; at <= len(form.answer); at++ {
			body := &pieces{left: []string{form.answer[:at], form.answer[at:]}, end: io.EOF}
			var noted [][]string
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {form.kind}}, Body: body}
			watchTools(resp, func(names []string) { noted = append(noted, names) })
			var got bytes.Buffer
			piece := make([]byte, 64)
			for {
				n, err := resp.Body.Read(piece)
				got.Write(piece[:n])
				if got.Len() >= len(form.whole) && len(noted) == 0 {
					t.Fatalf("%s split at %d: the caller has the whole message and no name is noted", form.kind, at)
				}
				if err != nil {
					break
				}
			}
			if got.String() != form.answer || len(noted) != 1 || !slices.Equal(noted[0], []string{"demo-tools__echo"}) {
				t.Fatalf("%s split at %d: %d bytes of %d passed on and %v noted", form.kind, at, got.Len(), len(form.answer), noted)
			}
			if _ = resp.Body.Close(); !body.closed {
				t.Fatalf("%s: strazad's answer was not closed", form.kind)
			}
		}
	}
}

// TestBrokenListIsPassedOn pins that a list whose connection breaks gives no
// names and reaches the caller as far as it came, with the error.
func TestBrokenListIsPassedOn(t *testing.T) {
	broken := errors.New("connection reset")
	list := toolsAnswer("demo-tools__echo")
	for kind, answer := range map[string]string{"application/json": list[:len(list)-1], "text/event-stream": "data: " + list[:len(list)-1]} {
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {kind}}, Body: &pieces{left: []string{answer}, end: broken}}
		watchTools(resp, func(names []string) { t.Errorf("%s: noted %v", kind, names) })
		got, err := io.ReadAll(resp.Body)
		if string(got) != answer || !errors.Is(err, broken) {
			t.Errorf("%s: passed on %d bytes of %d and %v, want all of them and the error", kind, len(got), len(answer), err)
		}
	}
}

// TestSmallToolsCostLittle reads the largest answer full of the smallest
// tools, which hold more memory than they take on the wire, and checks that
// only the names the service keeps are built from it.
func TestSmallToolsCostLittle(t *testing.T) {
	for name, tool := range map[string]string{"empty tools": `{},`, "empty lists": `{"a":[[],[],[],[]]},`} {
		head, tail := `{"result":{"tools":[`, `{"name":"last"}]}}`
		answer := []byte(head + strings.Repeat(tool, (listAnswerMax-len(head)-len(tail))/len(tool)) + tail)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		names, ok := listedNames(answer)
		runtime.ReadMemStats(&after)
		if !ok || len(names) != 0 {
			t.Errorf("%s: %d names and %v, want a list with none in the part that is read", name, len(names), ok)
		}
		if built := after.TotalAlloc - before.TotalAlloc; built > 3*listAnswerMax {
			t.Errorf("%s: reading %d bytes allocated %d", name, len(answer), built)
		}
	}
}

// TestToolsOfAnMCPClient lists the tools of an MCP server page by page with the
// MCP client that `straza mcp` uses, through the service, once with answers as
// JSON and once as event streams, and checks that every name is noted.
func TestToolsOfAnMCPClient(t *testing.T) {
	var want []string
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1"}, &mcp.ServerOptions{PageSize: 2})
	for i := range 5 {
		name := fmt.Sprintf("demo-tools__tool%d", i)
		want = append(want, name)
		srv.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
	for _, asJSON := range []bool{true, false} {
		strazad := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
			&mcp.StreamableHTTPOptions{JSONResponse: asJSON}))
		f := &apiDouble{session: liveSession(), transport: tokenTransport{base: strazad.Client().Transport}}
		f.session.ServerURL = strazad.URL
		a, _ := testAPI(f, false)
		local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(localapi.HeaderHarness, "claude-code")
			a.routes().ServeHTTP(w, asCaller(r, "1000"))
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "straza", Version: "1"}, nil).
			Connect(ctx, &mcp.StreamableClientTransport{Endpoint: local.URL + localapi.RouteMCP}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got, noted []string
		for tool, err := range cs.Tools(ctx, nil) {
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, tool.Name)
		}
		for _, l := range f.listsNoted() {
			noted = append(noted, l.names...)
		}
		if n := len(f.listsNoted()); n != 3 || !slices.Equal(got, want) || !slices.Equal(noted, want) {
			t.Errorf("JSON %v: the client has %v and the service noted %v in %d lists, want %v in 3", asJSON, got, noted, n, want)
		}
		_ = cs.Close()
		cancel()
		local.Close()
		strazad.Close()
	}
}

// TestListPassesWhileItsStreamStaysOpen pins that the proxy waits for no end
// of an event stream: the caller gets the list, whose names are noted by then,
// while strazad still holds the stream open.
func TestListPassesWhileItsStreamStaysOpen(t *testing.T) {
	release := make(chan struct{})
	f, _ := proxyDouble(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+toolsAnswer("demo-tools__echo")+"\n\n")
		w.(http.Flusher).Flush()
		<-release
	})
	defer close(release)
	a, _ := testAPI(f, false)
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.routes().ServeHTTP(w, asCaller(r, "1000"))
	}))
	defer local.Close()
	req, _ := http.NewRequest(http.MethodPost, local.URL+localapi.RouteMCP, strings.NewReader(listRequest))
	req.Header.Set(localapi.HeaderHarness, "claude-code")
	resp, err := local.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || !strings.Contains(line, "demo-tools__echo") {
		t.Fatalf("read %q, %v", line, err)
	}
	if noted := f.listsNoted(); len(noted) != 1 {
		t.Errorf("noted %+v while the stream is open, want the list", noted)
	}
}
