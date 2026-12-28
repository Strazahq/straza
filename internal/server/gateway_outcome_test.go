package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/mcphold"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// errorClasses are the words an outcome record's errorClass may hold.
var errorClasses = []string{
	"answer_too_large", "memory_full", "busy", "credential_rejected", "rate_limited", "refused", "not_running",
	"rpc_error", "reply_withheld", "upstream_failed", "no_answer", "cancelled",
}

// serverWords is what a fake MCP server sends as its error text. No outcome
// record may carry it.
const serverWords = "the upstream server says these private words"

// TestCallOutcome pins the outcome and the errorClass of the record that
// ends a call, over both kinds of answer and every kind of failure: the
// errorClass is one word of the fixed list, present only when the outcome
// is error or unknown, and never the server's text.
func TestCallOutcome(t *testing.T) {
	t.Parallel()
	alive := context.Background()
	expired, cancelExpired := context.WithDeadline(alive, time.Now().Add(-time.Second))
	defer cancelExpired()
	left, cancelLeft := context.WithCancel(alive)
	cancelLeft()
	refusal := func(status int) error {
		return fmt.Errorf("calling: %w", &manager.RefusedError{Server: "pg", Status: status})
	}
	answer := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fine"}}}
	failed := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: serverWords}}}
	rows := []struct {
		name         string
		ctx          context.Context
		res          *mcp.CallToolResult
		err          error
		outcome, cls string
	}{
		{"the server answered", alive, answer, nil, "ok", ""},
		{"the server answered with an empty result", alive, &mcp.CallToolResult{}, nil, "ok", ""},
		{"the server answered an error result", alive, failed, nil, "tool_error", ""},
		{"the reply held the credential", alive, nil, manager.ErrCredentialEcho, "error", "reply_withheld"},
		{"the answer was over 16 MiB", alive, nil, fmt.Errorf("calling \"tools/call\": %w", &manager.AnswerTooLargeError{}), "error", "answer_too_large"},
		{"a command server's line over 16 MiB ended the call", alive, nil,
			errors.Join(fmt.Errorf("the MCP server pg gave no answer to the call that Straza could read, so %w", manager.ErrMayHaveRun), &manager.AnswerTooLargeError{}),
			"error", "answer_too_large"},
		{"the answer was dropped for lack of memory", alive, nil, manager.ErrAnswerNoMemory, "error", "memory_full"},
		{"a runtime's wrapped drop for lack of memory", alive, nil, fmt.Errorf("calling \"tools/call\": %w", manager.ErrAnswerNoMemory), "error", "memory_full"},
		{"the answer was dropped for lack of memory as the call's time ran out", expired, nil, manager.ErrAnswerNoMemory, "error", "memory_full"},
		{"the server ended its session while the call ran", alive, nil,
			fmt.Errorf("the MCP server pg ended its session while the call ran, so %w", manager.ErrMayHaveRun), "unknown", "no_answer"},
		{"the session runs a call on each of its connections", alive, nil, &manager.BusyError{Server: "pg"}, "error", "busy"},
		{"the server speaks a newer revision", alive, nil, &mcphold.RevisionError{Answered: "2026-07-28"}, "error", "upstream_failed"},
		{"the server asked for more input", alive, nil, &mcphold.InputRequiredError{Server: "pg"}, "error", "upstream_failed"},
		{"the server asked for more input as the call's time ran out", expired, nil, &mcphold.InputRequiredError{Server: "pg"}, "error", "upstream_failed"},
		{"the call ran out of time", expired, nil, context.DeadlineExceeded, "timeout", ""},
		{"the caller left", left, nil, context.Canceled, "unknown", "cancelled"},
		{"the server refused the credential", alive, nil, refusal(http.StatusUnauthorized), "error", "credential_rejected"},
		{"the server refused the caller", alive, nil, refusal(http.StatusForbidden), "error", "credential_rejected"},
		{"the server is busy", alive, nil, refusal(http.StatusTooManyRequests), "error", "rate_limited"},
		{"the server refused the request", alive, nil, refusal(http.StatusBadRequest), "error", "refused"},
		{"the server refused with 404", alive, nil, refusal(http.StatusNotFound), "error", "refused"},
		{"the server is not running", alive, nil,
			fmt.Errorf("pg was not called because %w. An administrator reads the reason with strazactl apps show pg", manager.ErrNotReady), "error", "not_running"},
		{"the server's secret changed while the call was on its way", alive, nil, &manager.SecretChangedError{Server: "pg"}, "error", "not_running"},
		{"the server's secret changed and the call's time ran out", expired, nil, &manager.SecretChangedError{Server: "pg"}, "error", "not_running"},
		{"the server sent a JSON-RPC error", alive, nil,
			fmt.Errorf("calling \"tools/call\": %w", &jsonrpc.Error{Code: -32000, Message: serverWords}), "error", "rpc_error"},
		{"the client closed, which no server sent", alive, nil,
			fmt.Errorf("calling \"tools/call\": %w", &jsonrpc.Error{Code: -32003, Message: serverWords}), "error", "upstream_failed"},
		{"the dial failed", alive, nil, errors.New("dial tcp: connection refused: " + serverWords), "error", "upstream_failed"},
	}
	for _, row := range rows {
		outcome, cls := callOutcome(row.ctx, row.res, row.err)
		if outcome != row.outcome || cls != row.cls {
			t.Errorf("%s: callOutcome = %q, %q, want %q, %q", row.name, outcome, cls, row.outcome, row.cls)
		}
		withClass := outcome == "error" || outcome == "unknown"
		if withClass != (cls != "") || (cls != "" && !slices.Contains(errorClasses, cls)) {
			t.Errorf("%s: errorClass %q with outcome %q, want one word of the list exactly when the outcome is error or unknown", row.name, cls, outcome)
		}
	}
}

// outcomeStatuses are the HTTP statuses that startOutcomeUpstream answers
// a tools/call of the tool of the same name with, in place of running it.
var outcomeStatuses = map[string]int{"s401": 401, "s403": 403, "s429": 429, "s400": 400, "s504": 504}

// startOutcomeUpstream runs an MCP server whose tools each end a call in
// another way: echo answers, fail answers an error result, rpc answers a
// JSON-RPC error, hang and linger wait for the end of the call, big answers
// 16 MiB, and each tool of outcomeStatuses gets its HTTP status in place of
// an answer. Every error text it sends holds serverWords.
func startOutcomeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "outcome-upstream", Version: "1.0.0"}, nil)
	type textArgs struct {
		Text string `json:"text"`
	}
	echo := func(_ context.Context, _ *mcp.CallToolRequest, a textArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + a.Text}}}, nil, nil
	}
	wait := func(ctx context.Context, _ *mcp.CallToolRequest, _ textArgs) (*mcp.CallToolResult, any, error) {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(30 * time.Second):
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "late"}}}, nil, nil
		}
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "echo"}, echo)
	mcp.AddTool(srv, &mcp.Tool{Name: "fail", Description: "fail"},
		func(context.Context, *mcp.CallToolRequest, textArgs) (*mcp.CallToolResult, any, error) {
			return nil, nil, errors.New(serverWords)
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "rpc", Description: "rpc"},
		func(context.Context, *mcp.CallToolRequest, textArgs) (*mcp.CallToolResult, any, error) {
			return nil, nil, &jsonrpc.Error{Code: -32000, Message: serverWords}
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "hang", Description: "hang"}, wait)
	mcp.AddTool(srv, &mcp.Tool{Name: "linger", Description: "linger"}, wait)
	mcp.AddTool(srv, &mcp.Tool{Name: "big", Description: "big"},
		func(context.Context, *mcp.CallToolRequest, textArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 16<<20)}}}, nil, nil
		})
	for name := range outcomeStatuses {
		mcp.AddTool(srv, &mcp.Tool{Name: name, Description: name}, echo)
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(body, &msg) == nil && msg.Method == "tools/call" {
			if status, ok := outcomeStatuses[msg.Params.Name]; ok {
				http.Error(w, serverWords, status)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(up.Close)
	return up
}

// outcomeKeys are the keys an outcome record of a call by an access row
// carries, errorClass and httpStatus aside.
var outcomeKeys = []string{
	"app", "bindingId", "call", "durationMs", "event", "harness", "outcome", "role",
	"ruleId", "session", "setName", "snapshot", "tool", "toolName", "user",
}

// checkOutcomeRecord asserts that out is the outcome record of the call
// whose allow record is allow, with the id allowID: exactly outcomeKeys,
// plus errorClass cls when it is set and httpStatus status when it is
// above 0, the allow record's values in each key they share, call naming
// allowID, and the outcome want.
func checkOutcomeRecord(t *testing.T, name string, allow, out map[string]any, allowID, want, cls string, status int) {
	t.Helper()
	keys := slices.Clone(outcomeKeys)
	if cls != "" {
		keys = append(keys, "errorClass")
	}
	if status > 0 {
		keys = append(keys, "httpStatus")
		if out["httpStatus"] != float64(status) {
			t.Errorf("%s: httpStatus = %v, want %d", name, out["httpStatus"], status)
		}
	}
	sort.Strings(keys)
	var got []string
	for k := range out {
		if k != "$source" {
			got = append(got, k)
		}
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, keys) {
		t.Errorf("%s: the outcome record's keys are %v, want exactly %v", name, got, keys)
	}
	for _, k := range []string{"session", "user", "harness", "tool", "app", "toolName", "ruleId", "setName", "snapshot", "bindingId", "role"} {
		if out[k] != allow[k] {
			t.Errorf("%s: the outcome record's %s = %v, want the allow record's %v", name, k, out[k], allow[k])
		}
	}
	if out["event"] != "tool.post" || out["call"] != allowID || out["outcome"] != want {
		t.Errorf("%s: the outcome record has event %v, call %v and outcome %v, want tool.post, %s and %s", name, out["event"], out["call"], out["outcome"], allowID, want)
	}
	if cls != "" && out["errorClass"] != cls {
		t.Errorf("%s: errorClass = %v, want %s", name, out["errorClass"], cls)
	}
	if ms, ok := out["durationMs"].(float64); !ok || ms < 0 || ms != float64(int64(ms)) {
		t.Errorf("%s: durationMs = %v, want whole milliseconds", name, out["durationMs"])
	}
}

// isOutcome selects the outcome records of the tool toolName.
func isOutcome(toolName string) func(map[string]any) bool {
	return func(d map[string]any) bool { return d["toolName"] == toolName && d["outcome"] != nil }
}

// isAllow selects the allow records of the tool toolName.
func isAllow(toolName string) func(map[string]any) bool {
	return func(d map[string]any) bool {
		return d["toolName"] == toolName && d["event"] == "tool.pre" && d["effect"] == "allow"
	}
}

// TestGatewayCallOutcomeRecords pins the record that ends every call the
// gateway hands to an MCP server, for each way a call ends that a fake
// server can show: the call's allow record comes first, exactly one outcome
// record follows it whose call names the allow record's id, with no effect,
// reason or arguments, the outcome and the errorClass of the ending, the
// HTTP status of a 4xx answer the server refused the call with, and no
// text of the server. A caller that leaves before the call ends still gets
// its record. The outcome record does not change the agent's answer.
func TestGatewayCallOutcomeRecords(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	up := startOutcomeUpstream(t)
	// The same server twice: outapp with the default time, and timeapp, whose
	// calls end after 1 second.
	deploySlowApp(t, app, "outapp", up.URL, 0)
	installTimeApp(t, app, up.URL)
	tok, _ := gatewaySession(t, base, "kim")

	rows := []struct {
		name, app, tool, outcome, cls string
		// leave is how long the caller waits before it gives up, 0 for the
		// whole answer.
		leave time.Duration
		// status is the httpStatus of the record, 0 for none.
		status int
	}{
		{"an answer", "outapp", "echo", "ok", "", 0, 0},
		{"an error result", "outapp", "fail", "tool_error", "", 0, 0},
		{"a JSON-RPC error", "outapp", "rpc", "error", "rpc_error", 0, 0},
		{"no answer within the server's time", "timeapp", "hang", "timeout", "", 0, 0},
		{"the caller leaves first", "outapp", "linger", "unknown", "cancelled", 200 * time.Millisecond, 0},
		{"an answer over 16 MiB", "outapp", "big", "error", "answer_too_large", 0, 0},
		{"HTTP 401", "outapp", "s401", "error", "credential_rejected", 0, 401},
		{"HTTP 403", "outapp", "s403", "error", "credential_rejected", 0, 403},
		{"HTTP 429", "outapp", "s429", "error", "rate_limited", 0, 429},
		{"HTTP 400", "outapp", "s400", "error", "refused", 0, 400},
		{"HTTP 504 after the call was sent", "outapp", "s504", "unknown", "no_answer", 0, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			params := map[string]any{"name": row.app + "__" + row.tool, "arguments": map[string]string{"text": "hi"}}
			if row.leave > 0 {
				raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
				req, _ := http.NewRequest(http.MethodPost, base+"/mcp", bytes.NewReader(raw))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+tok)
				if resp, err := (&http.Client{Timeout: row.leave}).Do(req); err == nil {
					_ = resp.Body.Close()
					t.Fatalf("the call answered %d before the caller left", resp.StatusCode)
				}
			} else {
				code, res, raw := mcpCall(t, base, tok, "tools/call", params)
				if code != http.StatusOK || (res["result"] == nil && res["error"] == nil) {
					t.Fatalf("the call answered %d %.300s, want a result or a JSON-RPC error", code, raw)
				}
			}
			allow := awaitMCPRecords(t, app, 1, isAllow(row.tool))[0]
			_, allowIDs := auditRecordsOf(t, app, "straza.audit.mcp", isAllow(row.tool))
			out := awaitMCPRecords(t, app, 1, isOutcome(row.tool))[0]
			checkOutcomeRecord(t, row.name, allow, out, allowIDs[0], row.outcome, row.cls, row.status)
			if raw := rawMCPRecord(t, app, isOutcome(row.tool)); strings.Contains(raw, serverWords) || strings.Contains(raw, "private words") {
				t.Errorf("the outcome record carries the server's text: %s", raw)
			}
			if row.outcome == "timeout" && out["durationMs"].(float64) < 900 {
				t.Errorf("a call that ran out of its 1 second took %v ms by its record", out["durationMs"])
			}
		})
	}
}

// installTimeApp installs the server at url as timeapp, whose calls end
// after 1 second, gives dev reach into it through a role of its own, allows
// every call of it for dev and waits until it runs.
func installTimeApp(t *testing.T, app *App, url string) {
	t.Helper()
	mf, err := managerParse(t, fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: timeapp}
server: {name: straza.test/timeapp, version: "1.0.0"}
straza:
  runtime:
    kind: remote
    remote: {url: %q}
  limits: {timeoutSeconds: 1}
`, url))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(context.Background(), mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	catReach(t, app, "dev", row, `["*"]`)
	catActivate(t, app, "timeapp-allow", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: timeapp-allow}
spec:
  match: {roles: [dev]}
  rules:
    - id: timeapp-allow-all
      tools: [mcp.call]
      apps: [timeapp]
      effect: allow
`)
	catWaitRunning(t, app, "timeapp")
}

// TestGatewayHeldCallOutcome pins that a held call a person approves writes
// one outcome record once it runs, whether it runs in its own request or on
// the retry after its hold answered pending.
func TestGatewayHeldCallOutcome(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		hold  int
		retry bool
	}{
		{"approved while the request waits", 0, false},
		{"approved after the hold answered pending, then retried", 1, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t, func(c *config.Config) { c.Approval.GatewayHoldSeconds = row.hold })
			ctx := context.Background()
			seedGatewayUser(t, app, "kim", "dev")
			approver := seedApprover(t, app, "ada", "sec-approvers")
			installEchoApp(t, app, startGatewayUpstream(t), "holdapp", 0)
			catActivate(t, app, "hold-policy", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: hold-policy}
spec:
  match: {roles: [dev]}
  rules:
    - id: hold-echo
      tools: [mcp.call]
      apps: [holdapp]
      toolNames: {allow: ["echo"]}
      effect: allow
      mode: approve
      approve: {roles: [sec-approvers], timeoutSeconds: 60}
`)
			tok, _ := gatewaySession(t, base, "kim")
			call := func() []byte {
				_, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "holdapp__echo", "arguments": map[string]string{"text": "held"}})
				return raw
			}
			answer := make(chan []byte, 1)
			go func() { answer <- call() }()
			var id string
			for deadline := time.Now().Add(10 * time.Second); id == "" && time.Now().Before(deadline); {
				if pending, _ := app.approval.List(ctx, "pending"); len(pending) == 1 {
					id = pending[0].ID
				} else {
					time.Sleep(20 * time.Millisecond)
				}
			}
			if id == "" {
				t.Fatal("the held call opened no pending approval")
			}
			if row.retry {
				if raw := <-answer; !strings.Contains(string(raw), "approval pending") {
					t.Fatalf("the held call answered %s, want the pending sentence", raw)
				}
			}
			if _, err := app.approval.Decide(ctx, id, "approved", approver.ID, "console", "", ""); err != nil {
				t.Fatalf("Decide: %v", err)
			}
			if row.retry {
				go func() { answer <- call() }()
			}
			select {
			case raw := <-answer:
				if !strings.Contains(string(raw), "echo: held") {
					t.Fatalf("the approved call answered %s, want the server's answer", raw)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the approved call never answered")
			}
			allow := awaitMCPRecords(t, app, 1, isAllow("echo"))[0]
			_, allowIDs := auditRecordsOf(t, app, "straza.audit.mcp", isAllow("echo"))
			out := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["outcome"] != nil })[0]
			checkOutcomeRecord(t, row.name, allow, out, allowIDs[0], "ok", "", 0)
		})
	}
}

// TestGatewayNoOutcomeWithoutAServerCall pins that a tools/list, a view read
// on a server's endpoint and a call of a built-in straza tool, none of which
// reaches an MCP server's tool, write no outcome record, while a call of
// the server's tool in the same session writes one.
func TestGatewayNoOutcomeWithoutAServerCall(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	installViewsApp(t, app, startViewsUpstream(t), "viewapp", true, 0)
	catActivate(t, app, "views-policy", viewsPolicy("viewapp"))
	tok, _ := gatewaySession(t, base, "kim")

	if _, res, raw := mcpCall(t, base, tok, "tools/list", nil); res["result"] == nil {
		t.Fatalf("tools/list = %s", raw)
	}
	if _, _, raw := mcpServerCall(t, base, "viewapp", tok, "resources/read", map[string]any{"uri": panelURI}); !strings.Contains(string(raw), "doctype html") {
		t.Fatalf("resources/read = %s", raw)
	}
	if _, isErr, _ := callTool(t, base, tok, "straza__whoami", map[string]any{}); isErr {
		t.Fatal("straza__whoami was refused")
	}
	awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["event"] == "tools.list" })
	awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["event"] == eventResourcesRead })
	awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["toolName"] == nativeToolWhoami })
	awaitMCPRecords(t, app, 0, func(d map[string]any) bool { return d["outcome"] != nil })

	if _, _, raw := mcpServerCall(t, base, "viewapp", tok, "tools/call", map[string]any{"name": "plain", "arguments": map[string]string{"text": "hi"}}); !strings.Contains(string(raw), "plain: hi") {
		t.Fatalf("the control call answered %s", raw)
	}
	awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["outcome"] != nil })
}

// TestGatewayOutcomeUnderFullAuditQueue pins a call whose allow record found
// room in the queue and whose outcome record finds it full under block: the
// agent gets the server's answer after one submit bound, the lost record is
// counted where a dropped record is, and one Warn line names the call by
// the allow record's id. Nothing logs the fail-closed line of a refused call.
func TestGatewayOutcomeUnderFullAuditQueue(t *testing.T) {
	t.Parallel()
	const bound = 300 * time.Millisecond
	var token string
	_, base, sp, buf := heldAuditApp(t, true, bound, func(app *App, base string) {
		seedGatewayUser(t, app, "kim", "dev")
		installEchoApp(t, app, startGatewayUpstream(t), "fullapp", 0)
		catActivate(t, app, "full-policy", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: full-policy}
spec:
  match: {roles: [dev]}
  rules:
    - id: allow-echo
      tools: [mcp.call]
      apps: [fullapp]
      toolNames: {allow: ["echo"]}
      effect: allow
`)
		token, _ = gatewaySession(t, base, "kim")
	})
	// One record of room: the allow record takes it, and the outcome record
	// then finds the queue full.
	<-sp.ch
	start := time.Now()
	_, _, raw := mcpCall(t, base, token, "tools/call", map[string]any{"name": "fullapp__echo", "arguments": map[string]string{"text": "hi"}})
	if !strings.Contains(string(raw), "echo: hi") {
		t.Fatalf("the call answered %s, want the server's answer", raw)
	}
	if took := time.Since(start); took > bound+5*time.Second {
		t.Errorf("the answer took %s, want about one submit bound of %s", took, bound)
	}
	if d := sp.dropped.Load(); d != 1 {
		t.Errorf("dropped = %d, want the one outcome record", d)
	}
	var head struct {
		ID   string `json:"id"`
		Data struct {
			Effect string `json:"effect"`
		} `json:"data"`
	}
	queued := <-sp.ch
	if err := json.Unmarshal([]byte(queued.CE), &head); err != nil || head.Data.Effect != "allow" {
		t.Fatalf("the queue holds %s, want the call's allow record", queued.CE)
	}
	var warns []string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, "level=WARN") && strings.Contains(l, "call="+head.ID) {
			warns = append(warns, l)
		}
	}
	if len(warns) != 1 {
		t.Errorf("%d Warn lines name the call %s, want 1:\n%s", len(warns), head.ID, buf.String())
	}
	if lines := failClosedLines(buf); len(lines) != 0 {
		t.Errorf("fail-closed lines %q, want none for a call that ran", lines)
	}
}

// TestGatewayFailedCallAnswerUnderFullAuditQueue pins that a failed call
// answers the agent the same sentence whether or not its outcome record
// found room in the queue. The server's time for one call is 1 second and
// the submit bound 2 seconds, so the outcome record's wait outlasts the
// call's own deadline, and the answer must still name the failure.
func TestGatewayFailedCallAnswerUnderFullAuditQueue(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Second
	rows := []struct{ name, tool string }{
		{"HTTP 401", "s401"},
		{"HTTP 429", "s429"},
		{"a JSON-RPC error", "rpc"},
	}
	var token string
	answer := func(base, tool string) string {
		_, res, raw := mcpCall(t, base, token, "tools/call", map[string]any{"name": "timeapp__" + tool, "arguments": map[string]string{"text": "hi"}})
		e, _ := res["error"].(map[string]any)
		if e == nil {
			t.Fatalf("%s answered %s, want a JSON-RPC error", tool, raw)
		}
		return fmt.Sprint(e["message"])
	}
	want := map[string]string{}
	_, base, sp, _ := heldAuditApp(t, true, bound, func(app *App, base string) {
		seedGatewayUser(t, app, "kim", "dev")
		installTimeApp(t, app, startOutcomeUpstream(t).URL)
		token, _ = gatewaySession(t, base, "kim")
		// The queue still takes every record, so these are the answers with
		// no wait for the outcome record.
		for _, row := range rows {
			want[row.tool] = answer(base, row.tool)
		}
	})
	for i, row := range rows {
		// One record of room: the allow record takes it, and the outcome
		// record then finds the queue full and waits out the bound.
		<-sp.ch
		if got := answer(base, row.tool); got != want[row.tool] {
			t.Errorf("%s: the answer changed with the outcome record's wait:\n with room:  %s\n queue full: %s", row.name, want[row.tool], got)
		}
		if d := sp.dropped.Load(); d != uint64(i+1) {
			t.Fatalf("%s: dropped = %d, want %d, so the call did not reach the full queue", row.name, d, i+1)
		}
	}
}

// TestGatewayAllowAndOutcomeShareOneBound pins that a call's allow record
// and its outcome record wait for room in the audit queue for one submit
// bound together, and that the server's own time does not count against
// it. The allow record waits a while for room, the server takes its time,
// and the outcome record then finds the queue full and waits only for what
// the allow record left of the bound.
func TestGatewayAllowAndOutcomeShareOneBound(t *testing.T) {
	t.Parallel()
	const (
		bound = 1600 * time.Millisecond
		held  = 600 * time.Millisecond
		nap   = 500 * time.Millisecond
		slack = 300 * time.Millisecond
	)
	var calledAt, answeredAt atomic.Int64
	srv := mcp.NewServer(&mcp.Implementation{Name: "nap-upstream", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "nap", Description: "nap"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			calledAt.Store(time.Now().UnixNano())
			time.Sleep(nap)
			answeredAt.Store(time.Now().UnixNano())
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "rested"}}}, nil, nil
		})
	up := &gatewayUpstream{Server: httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))}
	t.Cleanup(up.Close)
	var token string
	_, base, sp, _ := heldAuditApp(t, true, bound, func(app *App, base string) {
		seedGatewayUser(t, app, "kim", "dev")
		installEchoApp(t, app, up, "napapp", 0)
		catActivate(t, app, "nap-policy", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: nap-policy}
spec:
  match: {roles: [dev]}
  rules:
    - id: allow-nap
      tools: [mcp.call]
      apps: [napapp]
      toolNames: {allow: ["nap"]}
      effect: allow
`)
		token, _ = gatewaySession(t, base, "kim")
	})
	done := make(chan []byte, 1)
	start := time.Now()
	go func() {
		_, _, raw := mcpCall(t, base, token, "tools/call", map[string]any{"name": "napapp__nap", "arguments": map[string]any{}})
		done <- raw
	}()
	time.Sleep(held)
	// Room for one record: the allow record, which waited held, takes it.
	<-sp.ch
	var raw []byte
	select {
	case raw = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the call never answered")
	}
	end := time.Now()
	if !strings.Contains(string(raw), "rested") || calledAt.Load() == 0 {
		t.Fatalf("the call answered %s, want the server's answer", raw)
	}
	allowWait := time.Unix(0, calledAt.Load()).Sub(start)
	outcomeWait := end.Sub(time.Unix(0, answeredAt.Load()))
	if allowWait < held {
		t.Fatalf("the server ran the call after %s, before the allow record found room at %s", allowWait, held)
	}
	if sum := allowWait + outcomeWait; sum > bound+slack {
		t.Errorf("the call waited %s for the audit queue, %s for the allow record and %s for the outcome record, want at most one bound of %s",
			sum, allowWait, outcomeWait, bound)
	}
	if outcomeWait < bound-allowWait-slack {
		t.Errorf("the outcome record waited %s, want what the allow record left of the bound, about %s, since the server's time does not count",
			outcomeWait, bound-allowWait)
	}
	if d := sp.dropped.Load(); d != 1 {
		t.Errorf("dropped = %d, want the one outcome record", d)
	}
}

// TestOutcomeRecordWithNoBoundLeft pins that an outcome record whose share
// of the bound is used up still gets one attempt without waiting: a queue
// with room takes it, and a full queue refuses it at once and counts it.
func TestOutcomeRecordWithNoBoundLeft(t *testing.T) {
	t.Parallel()
	app, _, sp, _ := heldAuditApp(t, true, 5*time.Second, func(*App, string) {})
	rec := mcpAuditRecord{
		claims: authn.Claims{Session: "sess-left", Subject: "user-left"},
		ev:     policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolMCPCall, App: "leftapp", ToolName: "echo"},
		id:     "allow-left",
	}
	<-sp.ch
	rows := []struct {
		name    string
		dropped uint64
	}{
		{"a queue with room takes it", 0},
		{"a full queue refuses it at once", 1},
	}
	for _, row := range rows {
		start := time.Now()
		app.auditOutcome(context.Background(), rec, callEnd{outcome: "ok"}, time.Now())
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s: auditOutcome took %s with no bound left, want no wait", row.name, took)
		}
		if d := sp.dropped.Load(); d != row.dropped {
			t.Errorf("%s: dropped = %d, want %d", row.name, d, row.dropped)
		}
	}
	if queued := <-sp.ch; !strings.Contains(queued.CE, `"call":"allow-left"`) {
		t.Errorf("the queue holds %s, want the outcome record of the first row", queued.CE)
	}
}

// seedOutcomeRecords chains one outcome record of demo-tools' get-sum at
// each of whens, as auditOutcome writes it, with the outcome and errorClass
// pairs in turn.
func seedOutcomeRecords(t *testing.T, app *App, whens []time.Time, ends [][2]string) {
	t.Helper()
	var events []store.ChainEvent
	batch := time.Now().UnixNano()
	for i, when := range whens {
		end := ends[i%len(ends)]
		data := map[string]any{
			"session": "s1", "user": "u1", "harness": "claude-code/2.1.0", "event": "tool.post", "tool": "mcp.call",
			"app": "demo-tools", "toolName": "get-sum", "ruleId": "r1", "setName": "baseline", "snapshot": "snap-1",
			"call": fmt.Sprintf("ce-allow-%d", i), "outcome": end[0], "durationMs": 12,
		}
		if end[1] != "" {
			data["errorClass"] = end[1]
		}
		id := fmt.Sprintf("ce-out-%d-%05d", batch, i)
		ce, err := json.Marshal(map[string]any{"specversion": "1.0", "id": id, "type": "straza.audit.mcp", "source": "strazad",
			"time": when.Format(time.RFC3339Nano), "data": data})
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, store.ChainEvent{CEID: id, CE: string(ce)})
	}
	if _, err := app.store.Audit().AppendChained(context.Background(), events, audit.Genesis, audit.Link); err != nil {
		t.Fatalf("AppendChained: %v", err)
	}
}

// TestOverviewCountsNoOutcomeRecord pins that the Overview's decision count
// counts an outcome record nowhere: not as a call, not as a stopped call,
// and not as the call that answers a held request.
func TestOverviewCountsNoOutcomeRecord(t *testing.T) {
	t.Parallel()
	since := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour)
	at := func(bucket, seconds int) time.Time {
		return since.Add(time.Duration(bucket)*time.Hour + time.Minute + time.Duration(seconds)*time.Second)
	}
	every := [][2]string{{"ok", ""}, {"tool_error", ""}, {"error", "upstream_failed"}, {"timeout", ""}, {"unknown", "no_answer"}}
	type counts struct{ allowed, approval, denied int }
	for _, tc := range []struct {
		name     string
		seeds    []decisionSeed
		outcomes []time.Time
		buckets  map[int]counts
	}{
		{"outcome records of every kind alone", nil, []time.Time{at(1, 0), at(1, 1), at(1, 2), at(1, 3), at(1, 4)}, map[int]counts{}},
		{"an allowed call and its outcome record",
			[]decisionSeed{{ceType: "straza.audit.mcp", when: at(2, 0), app: "demo-tools", tool: "get-sum", effect: "allow", count: 1}},
			[]time.Time{at(2, 1)}, map[int]counts{2: {allowed: 1}}},
		{"a held call that a person approved and that ran",
			[]decisionSeed{
				{ceType: "straza.audit.approval", when: at(4, 0), hold: "h", summary: "mcp.call demo-tools:get-sum", count: 1},
				{ceType: "straza.audit.approval", when: at(4, 60), hold: "h", state: "approved", count: 1},
				{ceType: "straza.audit.mcp", when: at(4, 61), app: "demo-tools", tool: "get-sum", effect: "allow", count: 1},
			},
			[]time.Time{at(4, 62)}, map[int]counts{4: {allowed: 1}}},
		{"an outcome record between a held request and its call",
			[]decisionSeed{
				{ceType: "straza.audit.approval", when: at(6, 0), hold: "w", summary: "mcp.call demo-tools:get-sum", count: 1},
			},
			[]time.Time{at(6, 1)}, map[int]counts{6: {approval: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := testApp(t)
			seedDecisions(t, app, tc.seeds)
			seedOutcomeRecords(t, app, tc.outcomes, every)
			buckets, groups, _, err := app.countDecisions(context.Background(), since, time.Hour, decisionHours)
			if err != nil {
				t.Fatalf("countDecisions: %v", err)
			}
			for i, b := range buckets {
				if got := (counts{b.Allowed, b.Approval, b.Denied}); got != tc.buckets[i] || b.Catalog != 0 {
					t.Errorf("hour %d = %+v and %d catalog reads, want %+v and none", i, got, b.Catalog, tc.buckets[i])
				}
			}
			for _, g := range topStopped(groups) {
				if g.Outcome != outcomeApproval {
					t.Errorf("stopped %+v, want no stopped call but a waiting hold", g)
				}
			}
		})
	}
}
