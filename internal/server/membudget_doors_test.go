package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/jsonlimit"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The exact answers of the two doors when the memory budget is full.
const (
	wantGatewayBusyMsg = "Straza: this MCP request was not run, because this Straza server is handling as many large requests as its memory allows right now. Nothing was done. Try the call again in a few seconds, or send less data in one call."
	wantDecideBusyMsg  = "Straza: this tool call was not decided, because the Straza server is handling as many large requests as its memory allows right now. Try the call again in a few seconds."
)

// The bodies the door tests send: a whoami call on the gateway, which every
// session may run and which writes one record, and a decision of a shell
// command, which writes one too.
const (
	whoamiCall  = `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"straza__whoami","arguments":{}}}`
	decideShell = `{"event":{"kind":"tool.pre","tool":"shell.exec","command":"ls -la"}}`
	pingCall    = `{"jsonrpc":"2.0","id":3,"method":"ping","params":{}}`
)

// doorAnswer is one answer of a door: status, headers and decoded body.
type doorAnswer struct {
	status int
	header http.Header
	body   map[string]any
	raw    []byte
}

// postDoor posts body as it stands to url with the session token tok.
func postDoor(t *testing.T, url, tok, body string) doorAnswer {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return doorAnswer{status: resp.StatusCode, header: resp.Header, body: decoded, raw: raw}
}

// waitInFlightZero waits until nothing is charged against app's budget, as
// a handler releases its charge only once its answer is written.
func waitInFlightZero(t *testing.T, app *App) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for app.mem.inFlight.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("in flight = %d bytes, want 0", app.mem.inFlight.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := gaugeValue(t, app, "straza_memory_in_flight_bytes"); got != 0 {
		t.Errorf("straza_memory_in_flight_bytes = %v, want 0", got)
	}
}

// fillBudget charges app's budget so that room bytes are left, and answers
// the lease to release.
func fillBudget(t *testing.T, app *App, room int64) *memLease {
	t.Helper()
	l, ok := app.mem.charge(app.mem.size - room)
	if !ok {
		t.Fatalf("the filler of %d bytes was refused with %d in flight", app.mem.size-room, app.mem.inFlight.Load())
	}
	return l
}

// refusedTotal answers straza_memory_refused_total of door.
func refusedTotal(t *testing.T, app *App, door string) float64 {
	t.Helper()
	return memSeries(t, app.metrics, "straza_memory_refused_total", map[string]string{"door": door})
}

// emptyListsPad answers a JSON list of k empty lists, 2k+1 values in 3k+1
// bytes: small on the wire and large in memory.
func emptyListsPad(k int) string {
	return "[" + strings.TrimSuffix(strings.Repeat("[],", k), ",") + "]"
}

// TestMemoryBudgetFullDoors pins both doors when the memory budget has no
// room. A request whose first charge does not fit is refused before its
// body is read: the gateway answers JSON-RPC error -32000 with its sentence
// and id null on HTTP 429 with Retry-After 2, and the decision route
// answers HTTP 429 with Retry-After 2 and its sentence. A request read
// within the floor left whose computed cost does not fit is refused once
// read: the gateway answers on HTTP 200 with the request's id wherever it
// stands, and on HTTP 429 with Retry-After 2 and id null when the body has
// no id. The decision route answers as it does before the read. Each
// refusal counts under its door, the first logs the operator's Warn line
// and the rest of the minute log none, and no refusal writes an audit
// record: once the budget has room, the same calls each write exactly one.
func TestMemoryBudgetFullDoors(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.mem.log = log }})
	kim := seedGatewayUser(t, app, "kim", "dev")
	tok, sid := gatewaySession(t, base, "kim")
	// Bodies small on the wire whose values cost more than the floor, so
	// their first charge fits the floor and their computed cost does not.
	pad := emptyListsPad(1000)
	paddedWhoami := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"straza__whoami","arguments":{}},"pad":` + pad + `}`
	rows := []struct {
		name, path, body string
		room             int64
		status           int
		retryAfter       string
		id               any
	}{
		{"a tools/call with an id", "/mcp", whoamiCall, 0, http.StatusTooManyRequests, "2", nil},
		{"a string id after params", "/mcp", `{"jsonrpc":"2.0","method":"ping","params":{},"id":"p-1"}`, 0, http.StatusTooManyRequests, "2", nil},
		{"a message with no id", "/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 0, http.StatusTooManyRequests, "2", nil},
		{"a body that is not JSON", "/mcp", `{"jsonrpc":"2.0","id":`, 0, http.StatusTooManyRequests, "2", nil},
		{"a server endpoint", "/mcp/nope", whoamiCall, 0, http.StatusTooManyRequests, "2", nil},
		{"the decision route", "/v1/decide", decideShell, 0, http.StatusTooManyRequests, "2", nil},
		{"a tools/call with an id, once read", "/mcp", paddedWhoami, requestFloor, http.StatusOK, "", 5.0},
		{"a string id after params, once read", "/mcp", `{"jsonrpc":"2.0","method":"ping","params":{"pad":` + pad + `},"id":"p-1"}`, requestFloor, http.StatusOK, "", "p-1"},
		{"a message with no id, once read", "/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized","params":{"pad":` + pad + `}}`, requestFloor, http.StatusTooManyRequests, "2", nil},
		{"a server endpoint, once read", "/mcp/nope", paddedWhoami, requestFloor, http.StatusOK, "", 5.0},
		{"the decision route, once read", "/v1/decide", `{"event":{"kind":"tool.pre","tool":"shell.exec","command":"ls -la","args":{"pad":"` + strings.Repeat("a", 20_000) + `"}}}`, requestFloor, http.StatusTooManyRequests, "2", nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			filler := fillBudget(t, app, row.room)
			defer func() { filler.release(); waitInFlightZero(t, app) }()
			got := postDoor(t, base+row.path, tok, row.body)
			if got.status != row.status || got.header.Get("Retry-After") != row.retryAfter {
				t.Fatalf("answer = %d with Retry-After %q: %s, want %d with %q",
					got.status, got.header.Get("Retry-After"), got.raw, row.status, row.retryAfter)
			}
			if row.path == "/v1/decide" {
				if len(got.body) != 1 || got.body["error"] != wantDecideBusyMsg {
					t.Errorf("body = %s, want only the error %q", got.raw, wantDecideBusyMsg)
				}
				return
			}
			errObj, _ := got.body["error"].(map[string]any)
			if got.body["jsonrpc"] != "2.0" || got.body["id"] != row.id || len(errObj) != 2 ||
				errObj["code"] != -32000.0 || errObj["message"] != wantGatewayBusyMsg {
				t.Errorf("body = %s, want id %v and error -32000 %q", got.raw, row.id, wantGatewayBusyMsg)
			}
		})
	}
	if got := refusedTotal(t, app, "gateway"); got != 9 {
		t.Errorf("straza_memory_refused_total{door=\"gateway\"} = %v, want 9", got)
	}
	if got := refusedTotal(t, app, "decide"); got != 2 {
		t.Errorf("straza_memory_refused_total{door=\"decide\"} = %v, want 2", got)
	}
	var warns []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "level=WARN") {
			warns = append(warns, line)
		}
	}
	want := fmt.Sprintf(wantFullNoLimitLog, 1, 0, 0, 0, 0)
	if app.mem.goLimit != math.MaxInt64 {
		want = fmt.Sprintf("strazad refused requests, because its memory budget for requests in flight was full: %d MiB, half of its memory limit of %d MiB. Refusals since this line was last written: 1 at the gateway, 0 at the decision route, 0 for drafts, 0 for imports and 0 for answers of servers. The callers were told to retry. Raise strazad's memory limit if this line repeats for the gateway or the decision route. A draft that is refused again is better split into smaller drafts. An answer that is dropped again needs a smaller page or a filter in the call, or a higher memory limit.",
			app.mem.size>>20, app.mem.goLimit>>20)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], fmt.Sprintf("msg=%q", want)) {
		t.Errorf("Warn lines = %q, want one %q", warns, want)
	}

	if got := postDoor(t, base+"/mcp", tok, whoamiCall); got.status != http.StatusOK || got.body["result"] == nil {
		t.Fatalf("whoami with room = %d %s, want its result", got.status, got.raw)
	}
	awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["user"] == kim.ID && d["toolName"] == nativeToolWhoami })
	if got := postDoor(t, base+"/v1/decide", tok, decideShell); got.status != http.StatusOK {
		t.Fatalf("decide with room = %d %s, want 200", got.status, got.raw)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(shellRecords(t, app, sid)) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if recs := shellRecords(t, app, sid); len(recs) != 1 {
		t.Errorf("%d straza.audit.tool records of the session's ls -la, want exactly 1, the one with room", len(recs))
	}
}

// shellRecords answers the straza.audit.tool records of session sid that
// decided ls -la.
func shellRecords(t *testing.T, app *App, sid string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, d := range toolRecords(t, app) {
		if d["session"] == sid && d["command"] == "ls -la" {
			out = append(out, d)
		}
	}
	return out
}

// panicWriter is a ResponseWriter that panics when the handler first
// writes its answer, and notes what was in flight then.
type panicWriter struct {
	header  http.Header
	app     *App
	charged atomic.Int64
}

func (p *panicWriter) Header() http.Header { return p.header }

func (p *panicWriter) Write([]byte) (int, error) { p.fail(); return 0, nil }

func (p *panicWriter) WriteHeader(int) { p.fail() }

func (p *panicWriter) fail() {
	p.charged.Store(p.app.mem.inFlight.Load())
	panic("the answer could not be written")
}

// TestMemoryBudgetZeroAfterEachExit pins that every way out of either door
// leaves nothing charged: a served call, one refused for a full budget,
// malformed JSON, a body over a limit of bytes or values, and a handler
// that panics after its charge. A server's answer that is served, dropped
// for a budget with no room, dropped as larger than the whole budget of 64
// MiB, or whose agent leaves while it is written leaves nothing either.
// Held calls are pinned by TestMemoryBudgetHeldCalls.
func TestMemoryBudgetZeroAfterEachExit(t *testing.T) {
	t.Parallel()
	// The byte limit sits above the body of 100,001 values, about 150 KB.
	const mcpLimit = 256 << 10
	app, base := testAppPreRun(t, []func(*App){budgetSize(64 << 20)}, func(c *config.Config) { c.Server.MCPMaxBodyBytes = mcpLimit })
	kim := seedGatewayUser(t, app, "kim", "dev")
	installBigAPI(t, app, startBigAPI(t, 0))
	tok, sid := gatewaySession(t, base, "kim")
	overValues := `{"jsonrpc":"2.0","id":4,"method":"ping","params":{"pad":` + emptyListsPad(jsonlimit.MaxValues/2) + `}}`
	rows := []struct {
		name, path, body string
		status           int
		full             bool
	}{
		{"a served call", "/mcp", whoamiCall, http.StatusOK, false},
		{"a call refused for a full budget", "/mcp", whoamiCall, http.StatusTooManyRequests, true},
		{"malformed JSON", "/mcp", `{"jsonrpc":"2.0","id":`, http.StatusOK, false},
		{"a body over the limit of values", "/mcp", overValues, http.StatusOK, false},
		{"a body over the limit of bytes", "/mcp", `{"jsonrpc":"2.0","id":6,"method":"ping","params":{"pad":"` + strings.Repeat("a", mcpLimit) + `"}}`, http.StatusOK, false},
		{"a served decision", "/v1/decide", decideShell, http.StatusOK, false},
		{"a decision refused for a full budget", "/v1/decide", decideShell, http.StatusTooManyRequests, true},
		{"a malformed decision", "/v1/decide", `{"event":`, http.StatusBadRequest, false},
		{"a decision over the limit of values", "/v1/decide", `{"event":{"kind":"tool.pre","args":` + emptyListsPad(jsonlimit.MaxValues/2) + `}}`, http.StatusRequestEntityTooLarge, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var filler *memLease
			if row.full {
				filler = fillBudget(t, app, 0)
			}
			got := postDoor(t, base+row.path, tok, row.body)
			if got.status != row.status {
				t.Fatalf("answer = %d %s, want %d", got.status, got.raw, row.status)
			}
			if row.full {
				if app.mem.inFlight.Load() != app.mem.size {
					t.Errorf("in flight beside the filler = %d, want the size %d", app.mem.inFlight.Load(), app.mem.size)
				}
				filler.release()
			}
			waitInFlightZero(t, app)
		})
	}
	panics := []struct {
		name    string
		request func() *http.Request
		serve   func(w http.ResponseWriter, r *http.Request)
	}{
		{"a gateway handler that panics after its charge",
			func() *http.Request { return httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(pingCall)) },
			func(w http.ResponseWriter, r *http.Request) {
				app.handleMCPPost(w, r, authn.Claims{Session: sid}, policy.Subject{User: "kim", Roles: []string{"dev"}})
			}},
		{"a decision handler that panics after its charge",
			func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/v1/decide", strings.NewReader(decideShell))
				r.Header.Set("Authorization", "Bearer "+tok)
				return r
			},
			app.handleDecide},
	}
	for _, row := range panics {
		t.Run(row.name, func(t *testing.T) {
			w := &panicWriter{header: http.Header{}, app: app}
			func() {
				defer func() {
					if recover() == nil {
						t.Error("the handler did not panic")
					}
				}()
				row.serve(w, row.request())
			}()
			if w.charged.Load() <= 0 {
				t.Errorf("in flight when the handler panicked = %d, want its charge", w.charged.Load())
			}
			waitInFlightZero(t, app)
		})
	}
	answers := []struct {
		name, tool string
		room       int64 // the room left beside a filler, -1 for no filler
		w          func() http.ResponseWriter
		want       string // in what the agent reads
	}{
		{"a served answer", "bigapi__fits", -1, func() http.ResponseWriter { return httptest.NewRecorder() }, `"result":`},
		{"an answer dropped for a budget with no room", "bigapi__full", requestFloor, func() http.ResponseWriter { return httptest.NewRecorder() },
			fmt.Sprintf(wantAnswerNoRoomMsg, "bigapi")},
		{"an answer dropped as larger than the whole budget", "bigapi__huge", -1, func() http.ResponseWriter { return httptest.NewRecorder() },
			fmt.Sprintf(wantAnswerOverBudgetMsg, "bigapi")},
		{"an answer whose agent leaves while it is written", "bigapi__angle", -1, func() http.ResponseWriter { return &leftAgent{header: http.Header{}} }, ""},
	}
	for _, row := range answers {
		t.Run(row.name, func(t *testing.T) {
			var filler *memLease
			if row.room >= 0 {
				filler = fillBudget(t, app, row.room)
			}
			w := row.w()
			callAsKim(app, w, kim.ID, sid, row.tool, 8)
			filler.release()
			if rec, ok := w.(*httptest.ResponseRecorder); ok && !strings.Contains(rec.Body.String(), row.want) {
				t.Errorf("the agent read %.400s, want %q in it", rec.Body.String(), row.want)
			}
			waitInFlightZero(t, app)
		})
	}
}

// leftAgent is the ResponseWriter of an agent that left: every write fails.
type leftAgent struct{ header http.Header }

func (l *leftAgent) Header() http.Header { return l.header }

func (l *leftAgent) WriteHeader(int) {}

func (l *leftAgent) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// TestMemoryBudgetHeldCalls pins a call held for approval: while it waits
// for a person it is charged three times its body, and it leaves nothing
// charged however the wait ends, approved, denied, timed out or cut short
// by a client that hangs up.
func TestMemoryBudgetHeldCalls(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		timeout int
		end     func(t *testing.T, app *App, approverID string, hangUp context.CancelFunc)
		runs    int32
	}{
		{"approved", 60, func(t *testing.T, app *App, approverID string, _ context.CancelFunc) {
			if _, err := app.approval.Decide(context.Background(), onePending(t, app), "approved", approverID, "console", "", ""); err != nil {
				t.Fatalf("Decide: %v", err)
			}
		}, 1},
		{"denied", 60, func(t *testing.T, app *App, approverID string, _ context.CancelFunc) {
			if _, err := app.approval.Decide(context.Background(), onePending(t, app), "denied", approverID, "console", "", ""); err != nil {
				t.Fatalf("Decide: %v", err)
			}
		}, 0},
		{"timed out", 1, func(*testing.T, *App, string, context.CancelFunc) {}, 0},
		{"a client that hangs up", 60, func(_ *testing.T, _ *App, _ string, hangUp context.CancelFunc) { hangUp() }, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			app, _ := testApp(t)
			kim := seedGatewayUser(t, app, "kim", "dev")
			approver := seedApprover(t, app, "ada", "sec-approvers")
			up, runs := echoRunsUpstream(t)
			installEchoApp(t, app, up, "echoapp", 0)
			if _, err := app.store.Policies().Create(context.Background(), store.PolicySet{
				Name: "held", Status: "active", YAMLSource: fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: held}
spec:
  match: {roles: [dev]}
  rules:
    - id: gated
      tools: [mcp.call]
      apps: [echoapp]
      toolNames: {allow: ["echo"]}
      effect: allow
      mode: approve
      approve: {roles: [sec-approvers], timeoutSeconds: %d}
`, row.timeout),
			}); err != nil {
				t.Fatal(err)
			}
			catRecompile(t, app)
			body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"echoapp__echo","arguments":{"text":"` + strings.Repeat("held ", 2000) + `"}}}`
			sub := policy.Subject{User: "kim", Roles: []string{"dev"}}
			// A held call reads the session's subject again after its approval.
			app.subjects.put("sess-1", sub, time.Time{})
			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader([]byte(body))).WithContext(ctx)
				app.handleMCPPost(w, r, authn.Claims{Session: "sess-1", Subject: kim.ID, Expiry: time.Now().Add(time.Hour)}, sub)
			}()
			held := heldCost(int64(len(body)))
			deadline := time.Now().Add(10 * time.Second)
			for app.mem.inFlight.Load() != held {
				if time.Now().After(deadline) {
					t.Fatalf("in flight while the call waits = %d, want %d, three times its body of %d bytes",
						app.mem.inFlight.Load(), held, len(body))
				}
				time.Sleep(2 * time.Millisecond)
			}
			row.end(t, app, approver.ID, hangUp)
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("the gateway handler did not return")
			}
			waitInFlightZero(t, app)
			if n := runs.Load(); n != row.runs {
				t.Errorf("the upstream tool ran %d times, want %d: %s", n, row.runs, w.Body.String())
			}
		})
	}
}

// regoSetYAML is an active set with Rego, so the doors charge for one set.
const regoSetYAML = `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: budget-rego}
spec:
  match: {roles: [dev]}
  rules:
    - id: budget-shell
      tools: [shell.exec]
      effect: allow
  escape:
    rego: |
      package straza.ext

      deny contains "never" if { input.event.toolName == "nothing" }
`

// TestMemoryBudgetAtTheLimit pins each limit three ways, at each door under
// one set with Rego: a request whose cost is exactly the
// room left is served, one whose cost is one byte more than the room is
// refused, and a body small on the wire with close to 100,000 values is
// charged by its values, so it is refused where its bytes alone would fit.
func TestMemoryBudgetAtTheLimit(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	tok, _ := gatewaySession(t, base, "kim")
	if _, err := app.store.Policies().Create(context.Background(), store.PolicySet{
		Name: "budget-rego", Status: "active", YAMLSource: regoSetYAML,
	}); err != nil {
		t.Fatal(err)
	}
	catRecompile(t, app)
	if n := app.snapshots.Current().RegoSets; n != 1 {
		t.Fatalf("the live snapshot has %d sets with Rego, want 1", n)
	}
	pad := emptyListsPad(jsonlimit.MaxValues/2 - 10)
	bodies := []struct {
		name, door, path, body string
		manyValues             bool
	}{
		{"a ping", "gateway", "/mcp", pingCall, false},
		{"a ping of empty lists", "gateway", "/mcp", `{"jsonrpc":"2.0","id":3,"method":"ping","params":{"pad":` + pad + `}}`, true},
		{"a decision", "decide", "/v1/decide", decideShell, false},
		{"a decision of empty lists", "decide", "/v1/decide",
			`{"event":{"kind":"tool.pre","tool":"mcp.call","app":"x","toolName":"y","args":{"pad":` + pad + `}}}`, true},
	}
	for _, body := range bodies {
		over, values := jsonlimit.ScanCount([]byte(body.body), jsonlimit.MaxValues, jsonlimit.MaxDepth)
		if over != jsonlimit.None {
			t.Fatalf("%s is over the limit of %s", body.name, over)
		}
		b, v := int64(len(body.body)), int64(values)
		cost, bytesOnly := decideCost(b, v, 1), decideCost(b, 0, 1)
		if body.door == "gateway" {
			cost, bytesOnly = gatewayCost(b, v, 1), gatewayCost(b, 0, 1)
		}
		if body.manyValues && (v < 99_900 || b > 200_000 || cost-1 <= bytesOnly) {
			t.Fatalf("%s holds %d values in %d bytes and costs %d, %d by its bytes, want close to 100,000 values on a small body",
				body.name, v, b, cost, bytesOnly)
		}
		for _, room := range []struct {
			name   string
			room   int64
			served bool
		}{{"at the budget", cost, true}, {"over the budget", cost - 1, false}} {
			t.Run(body.name+" "+room.name, func(t *testing.T) {
				filler := fillBudget(t, app, room.room)
				got := postDoor(t, base+body.path, tok, body.body)
				filler.release()
				waitInFlightZero(t, app)
				switch {
				case room.served && body.door == "gateway" && (got.status != http.StatusOK || got.body["result"] == nil):
					t.Errorf("answer = %d %s, want the ping's result", got.status, got.raw)
				case room.served && body.door == "decide" && (got.status != http.StatusOK || got.body["effect"] == nil):
					t.Errorf("answer = %d %s, want a decision", got.status, got.raw)
				case !room.served && body.door == "gateway" && !strings.Contains(string(got.raw), wantGatewayBusyMsg):
					t.Errorf("answer = %d %s, want the refusal %q", got.status, got.raw, wantGatewayBusyMsg)
				case !room.served && body.door == "decide" && (got.status != http.StatusTooManyRequests || got.body["error"] != wantDecideBusyMsg):
					t.Errorf("answer = %d %s, want 429 %q", got.status, got.raw, wantDecideBusyMsg)
				}
			})
		}
	}
}
