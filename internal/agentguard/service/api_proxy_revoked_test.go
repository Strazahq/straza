package service

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
)

// TestBridgeCallInRevokedWindowIsRecorded pins that a tools/call of `straza
// mcp` that the service refuses because the server revoked its window is
// spooled exactly once, as the deny of a hook call in that window is: under
// the revoked session, with the app, the tool and the arguments it named. A
// bridge whose gateway session is over sends the initialize of a new one
// instead of its call and names the call beside it. Nothing else that a bridge
// sends is recorded, and neither is a call that reached strazad.
func TestBridgeCallInRevokedWindowIsRecorded(t *testing.T) {
	const (
		p1    = "100@1"
		opens = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	)
	calls := func(name, args string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"_meta":{"name":"other"},"name":%q,"arguments":%s}}`, name, args)
	}
	// filled is the arguments with which the call's body has n bytes.
	filled := func(n int) string {
		return `{"text":"` + strings.Repeat("x", n-len(calls("demo-tools__echo", `{"text":""}`))) + `"}`
	}
	atBound := filled(callRequestMax)
	cut, hash := agentguard.CutArguments([]byte(atBound))
	over := filled(callRequestMax + 1) // only the end of the message is past the bound
	overCut, overHash := agentguard.CutArguments([]byte(over))
	type record struct{ app, tool, args, hash string }
	rows := []struct {
		name   string
		method string // POST when empty
		path   string // the route of all servers when empty
		body   string
		call   string // the call the bridge opens a gateway session for
		upload bool
		live   bool // the window is not revoked
		want   *record
	}{
		{name: "a call", body: calls("demo-tools__echo", `{"text":"hi"}`), want: &record{app: "demo-tools", tool: "echo", args: `{"text":"hi"}`}},
		{name: "a call without arguments", body: `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"demo-tools__echo"}}`, want: &record{app: "demo-tools", tool: "echo"}},
		{name: "a call whose method comes last", body: `{"params":{"arguments":{},"name":"demo-tools__echo"},"id":7,"method":"tools/call"}`, want: &record{app: "demo-tools", tool: "echo", args: `{}`}},
		{name: "a call on the endpoint of one server", path: "/demo-tools", body: calls("echo__twice", `{}`), want: &record{app: "demo-tools", tool: "echo__twice", args: `{}`}},
		{name: "a call of the gateway's own tool", body: calls("straza__whoami", `{}`), want: &record{app: "straza", tool: "whoami", args: `{}`}},
		{name: "a call that names no server", body: calls("whoami", `{}`), want: &record{app: "straza", tool: "whoami", args: `{}`}},
		{name: "a call that names no tool", body: `{"jsonrpc":"2.0","id":7,"method":"tools/call"}`, want: &record{app: "straza"}},
		{name: "a call at the bound", body: calls("demo-tools__echo", atBound), want: &record{app: "demo-tools", tool: "echo", args: cut, hash: hash}},
		{name: "a call one byte over the bound", body: calls("demo-tools__echo", over), want: &record{app: "demo-tools", tool: "echo", args: overCut, hash: overHash}},
		{name: "a call whose arguments are over the bound", body: calls("demo-tools__echo", filled(2*callRequestMax)), want: &record{app: "demo-tools", tool: "echo"}},
		{name: "a call with a name that no harness can send", body: calls("demo-tools__"+strings.Repeat("n", 9000), `{}`),
			want: &record{app: "demo-tools", tool: strings.Repeat("n", maxToolName-len("demo-tools__")), args: `{}`}},
		{name: "a draft, whose documents can hold a secret", body: calls("straza__draft_submit", `{"documents":["s3cret"]}`), want: &record{app: "straza", tool: "draft_submit"}},
		{name: "a new gateway session for a call", body: opens, call: "demo-tools__echo", want: &record{app: "demo-tools", tool: "echo"}},
		{name: "a new gateway session for a call on the endpoint of one server", path: "/demo-tools", body: opens, call: "echo", want: &record{app: "demo-tools", tool: "echo"}},
		{name: "a new gateway session for a call with a line end in its name", body: opens, call: "demo-tools__a\nb", want: &record{app: "demo-tools", tool: "a\nb"}},
		{name: "a new gateway session for no call", body: opens},
		{name: "a list", body: `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`},
		{name: "a list that speaks of a call", body: `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"method":"tools/call","name":"demo-tools__echo"}}`},
		{name: "a view", body: `{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"ui://demo/x"}}`},
		{name: "a notice", body: `{"jsonrpc":"2.0","method":"notifications/initialized"}`},
		{name: "no JSON", body: `tools/call`},
		{name: "a list of messages", body: `[` + calls("demo-tools__echo", `{}`) + `]`},
		{name: "the notice stream", method: http.MethodGet},
		{name: "the end of the gateway session", method: http.MethodDelete},
		{name: "the files of a call that strazad had", body: calls("demo-tools__echo", `{}`), upload: true},
		{name: "a request of straza connect", path: "connect", body: calls("demo-tools__echo", `{}`), call: "demo-tools__echo"},
		{name: "a call in a live window", body: calls("demo-tools__echo", `{}`), live: true},
		{name: "a new gateway session for a call in a live window", body: opens, call: "demo-tools__echo", live: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			if w := r.harnessStart("claude-code", "w1", p1); w.Code != http.StatusOK {
				t.Fatalf("the window's start answered %d %q", w.Code, w.Body.String())
			}
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			if !row.live {
				r.revokeWindow(t, alice, "w1")
			}
			path := localapi.RouteMCP + row.path
			if row.path == "connect" {
				path = localapi.RouteConnect + "demo-tools"
			}
			method := row.method
			if method == "" {
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, localapi.BaseURL+path, strings.NewReader(row.body))
			req.Header.Set(localapi.HeaderHarness, "claude-code")
			req.Header.Set(localapi.HeaderHarnessVersion, "mcp")
			req.Header.Set(localapi.HeaderHarnessProcess, p1)
			if row.call != "" {
				req.Header.Set(localapi.HeaderCall, url.QueryEscape(row.call))
			}
			if row.upload {
				req.Header.Set(filesend.HeaderSession, "a session that the service does not hold")
			}
			// Only the drain of a live window empties the spool.
			r.srv.with(func() { r.srv.auditFail = http.StatusInternalServerError })
			w := httptest.NewRecorder()
			newAPI(r.s, Options{Log: slog.New(slog.DiscardHandler)}).routes().ServeHTTP(w, asCaller(req, alice.UID))
			if !row.live && (w.Code != http.StatusForbidden || w.Header().Get(localapi.HeaderNotSent) == "" || !strings.Contains(w.Body.String(), "session revoked (")) {
				t.Fatalf("the service answered %d %q, want its refusal of a revoked window", w.Code, w.Body.String())
			}
			if row.live && w.Code != http.StatusOK {
				t.Fatalf("strazad answered %d %q", w.Code, w.Body.String())
			}
			got := spooled(t, r.s.account(alice.UID).dir)
			if row.want == nil {
				if len(got) != 0 {
					t.Fatalf("the spool holds %+v, want nothing", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("the spool holds %d records, want 1: %+v", len(got), got)
			}
			d := got[0].Data
			if got[0].Type != "straza.audit.tool" || d["effect"] != policy.EffectDeny || d["ruleId"] != "revoked" ||
				d["reason"] != "Straza: this session's access has been revoked" || d["session"] != ses.ID || d["harness"] != "claude-code/2.1.0" ||
				d["event"] != policy.EventToolPre || d["tool"] != policy.ToolMCPCall || d["snapshot"] != ses.SnapshotID {
				t.Errorf("the record is %s %v, want the deny of the revoked session %s", got[0].Type, d, ses.ID)
			}
			text := func(key string) string { s, _ := d[key].(string); return s }
			if have := (record{text("app"), text("toolName"), text("arguments"), text("argumentsHash")}); have != *row.want {
				t.Errorf("the record names %+v, want %+v", have, *row.want)
			}
		})
	}
}

// TestCallOfADialStaysOnThisMachine pins that strazad never gets the header in
// which a bridge names the call that it opens a gateway session for.
func TestCallOfADialStaysOnThisMachine(t *testing.T) {
	headers := make(chan http.Header, 1)
	strazad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		_, _ = io.WriteString(w, "{}")
	}))
	defer strazad.Close()
	f := &apiDouble{session: liveSession(), transport: tokenTransport{base: strazad.Client().Transport}}
	f.session.ServerURL = strazad.URL
	a, _ := testAPI(f, false)
	req := proxyReq(http.MethodPost, localapi.RouteMCP, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	req.Header.Set(localapi.HeaderCall, "demo-tools__echo")
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, asCaller(req, "1000"))
	if h := <-headers; len(h.Values(localapi.HeaderCall)) != 0 {
		raw, _ := json.Marshal(h)
		t.Errorf("strazad got %s", raw)
	}
}
