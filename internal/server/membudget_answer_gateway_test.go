package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The answers on /mcp to a call whose server's answer the memory budget
// dropped, as format strings of the server's name: the budget had no room
// for it, or it needs more than the whole budget.
const (
	wantAnswerNoRoomMsg = "Straza: the answer from %s was dropped, because this Straza server is holding as many large answers as its memory allows right now. Your call may have run. " +
		"If it only reads, send it again in a few seconds or ask for less data in one call. If it changes something, check the result before you send it again."
	wantAnswerOverBudgetMsg = "Straza: the answer from %s was dropped, because it needs more memory than this Straza server may use for one answer. Your call may have run. " +
		"Ask for less data in one call, with a filter or a smaller page. An administrator can raise the memory limit of the Straza server."
)

// bigAPI is an API on loopback whose answers are long texts: /plain 1 MiB
// of x, /angle1 1 MiB of <, which JSON prints six times as long, and
// /angle2 2 MiB of <. /together answers as /angle1 once together requests
// have arrived, so that their answers are read at once. hits counts the
// requests of each path.
type bigAPI struct {
	*httptest.Server
	together int
	arrived  chan struct{}
	all      chan struct{}
	mu       sync.Mutex
	hits     map[string]int
}

func startBigAPI(t *testing.T, together int) *bigAPI {
	t.Helper()
	api := &bigAPI{together: together, arrived: make(chan struct{}, together), all: make(chan struct{}), hits: map[string]int{}}
	go func() {
		for range together {
			<-api.arrived
		}
		close(api.all)
	}()
	api.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		api.hits[r.URL.Path]++
		api.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		switch r.URL.Path {
		case "/plain":
			_, _ = io.WriteString(w, strings.Repeat("x", 1<<20))
		case "/angle1":
			_, _ = io.WriteString(w, strings.Repeat("<", 1<<20))
		case "/angle2":
			_, _ = io.WriteString(w, strings.Repeat("<", 2<<20))
		case "/together":
			api.arrived <- struct{}{}
			select {
			case <-api.all:
			case <-time.After(20 * time.Second):
			}
			_, _ = io.WriteString(w, strings.Repeat("<", 1<<20))
		}
	}))
	t.Cleanup(api.Close)
	return api
}

// hitsOf answers the requests the API counted for path.
func (api *bigAPI) hitsOf(path string) int {
	api.mu.Lock()
	defer api.mu.Unlock()
	return api.hits[path]
}

// installBigAPI installs the rest server bigapi at api with no credential,
// so no echo scan runs over its answers, a tool for each path of bigAPI,
// each with the largest limit, and binds every tool to dev.
func installBigAPI(t *testing.T, app *App, api *bigAPI) {
	t.Helper()
	ctx := context.Background()
	mf, err := managerParse(t, fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: bigapi}
server: {name: straza.test/bigapi, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: %q
      tools:
        - {name: full, access: read, description: Get a long text., request: {method: GET, path: /plain}, maxResponseBytes: 16777216}
        - {name: fits, access: read, description: Get a long text., request: {method: GET, path: /plain}, maxResponseBytes: 16777216}
        - {name: angle, access: read, description: Get an escaped text., request: {method: GET, path: /angle1}, maxResponseBytes: 16777216}
        - {name: huge, access: read, description: Get a long escaped text., request: {method: GET, path: /angle2}, maxResponseBytes: 16777216}
        - {name: together, access: read, description: Get an escaped text with others., request: {method: GET, path: /together}, maxResponseBytes: 16777216}
  limits: {rps: 1000}
`, api.URL))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := app.store.Roles().GetByName(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.ToolBindings().Create(ctx, store.ToolBinding{RoleID: dev.ID, AppID: row.ID, ToolMatcher: `["*"]`}); err != nil {
		t.Fatal(err)
	}
	if err := app.refreshBindings(ctx); err != nil {
		t.Fatal(err)
	}
	catWaitRunning(t, app, "bigapi")
}

// budgetSize sets the size of app's memory budget before it runs.
func budgetSize(size int64) func(*App) { return func(a *App) { a.mem.size = size } }

// rpcFailure answers the message and the code of the JSON-RPC error in raw,
// and empty for an answer without one.
func rpcFailure(raw []byte) (string, float64) {
	var res struct {
		Error struct {
			Code    float64 `json:"code"`
			Message string  `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &res)
	return res.Error.Message, res.Error.Code
}

// TestGatewayAnswerDropped pins a call of a rest server whose answer the
// memory budget of 64 MiB drops, through the gateway's handler: the API got
// the request once, the agent reads HTTP 200 with JSON-RPC error -32000 and
// the sentence that names the server, and the call leaves its allow record
// and exactly one outcome record with the allow record's actor and subject,
// outcome error, errorClass memory_full and no httpStatus. A budget with no
// room reads that the server holds as many large answers as it may, and an
// answer that needs more than the whole budget reads that it needs too much
// memory for one answer. The same text is served once there is room. Each
// drop counts one refusal at the door answer, and nothing stays charged.
func TestGatewayAnswerDropped(t *testing.T) {
	t.Parallel()
	app, base := testAppPreRun(t, []func(*App){budgetSize(64 << 20)})
	seedGatewayUser(t, app, "kim", "dev")
	api := startBigAPI(t, 0)
	installBigAPI(t, app, api)
	tok, _ := gatewaySession(t, base, "kim")
	rows := []struct {
		name, tool, path string
		room             int64 // the room left beside a filler, -1 for no filler
		failed           string
		outcome, cls     string
		status           int
	}{
		{"the budget has no room", "full", "/plain", requestFloor, fmt.Sprintf(wantAnswerNoRoomMsg, "bigapi"), "error", "memory_full", 0},
		{"an answer that needs more than the whole budget", "huge", "/angle2", -1, fmt.Sprintf(wantAnswerOverBudgetMsg, "bigapi"), "error", "memory_full", 0},
		{"the same text with room", "fits", "/plain", -1, "", "ok", "", 200},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			hits := api.hitsOf(row.path)
			var filler *memLease
			if row.room >= 0 {
				filler = fillBudget(t, app, row.room)
			}
			code, res, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "bigapi__" + row.tool, "arguments": map[string]any{}})
			filler.release()
			msg, rpcCode := rpcFailure(raw)
			switch {
			case code != http.StatusOK:
				t.Errorf("the call answered HTTP %d, want 200", code)
			case row.failed != "" && (msg != row.failed || rpcCode != -32000):
				t.Errorf("the agent read %.400s, want the JSON-RPC error -32000 %q", raw, row.failed)
			case row.failed == "" && res["result"] == nil:
				t.Errorf("the agent read %.400s, want the result", raw)
			}
			allow := awaitMCPRecords(t, app, 1, isAllow(row.tool))[0]
			_, allowIDs := auditRecordsOf(t, app, "straza.audit.mcp", isAllow(row.tool))
			out := awaitMCPRecords(t, app, 1, isOutcome(row.tool))[0]
			checkOutcomeRecord(t, row.name, allow, out, allowIDs[0], row.outcome, row.cls, row.status)
			if got := api.hitsOf(row.path) - hits; got != 1 {
				t.Errorf("the API counted %d requests of %s, want 1", got, row.path)
			}
			waitInFlightZero(t, app)
		})
	}
	if got := refusedTotal(t, app, "answer"); got != 2 {
		t.Errorf("straza_memory_refused_total{door=\"answer\"} = %v, want 2", got)
	}
}

// slowAgent is the ResponseWriter of an agent that reads a call's result
// only once read is closed: the write of a result blocks until then, and
// wrote is closed when it starts. Any other answer is taken at once.
type slowAgent struct {
	header http.Header
	read   <-chan struct{}
	wrote  chan struct{}
	once   sync.Once
	mu     sync.Mutex
	body   bytes.Buffer
}

func newSlowAgent(read <-chan struct{}) *slowAgent {
	return &slowAgent{header: http.Header{}, read: read, wrote: make(chan struct{})}
}

func (s *slowAgent) Header() http.Header { return s.header }

func (s *slowAgent) WriteHeader(int) {}

func (s *slowAgent) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"result":`)) {
		s.once.Do(func() { close(s.wrote) })
		<-s.read
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.Write(p)
}

// written answers what the agent was sent.
func (s *slowAgent) written() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.body.Bytes())
}

// callAsKim runs one tools/call of tool on the gateway's handler as kim of
// role dev in session sess, answering to w.
func callAsKim(app *App, w http.ResponseWriter, kimID, sess, tool string, id int) {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, id, tool)
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	app.handleMCPPost(w, r, authn.Claims{Session: sess, Subject: kimID}, policy.Subject{User: "kim", Roles: []string{"dev"}})
}

// TestGatewayAnswersAtOnce pins ten calls whose answers the API sends at
// once and which fit the budget of 100 MiB alone and not two together: 1
// MiB of <, charged as plain text while it is read, up to about 14 MiB,
// and about 56 MiB once it is printed. While the agent of a served call has not read its result, the
// bytes in flight never pass the budget, at least one call is served, and
// every other call reads the sentence that the budget had no room. Once
// the agents read, nothing stays charged.
func TestGatewayAnswersAtOnce(t *testing.T) {
	t.Parallel()
	const calls = 10
	app, _ := testAppPreRun(t, []func(*App){budgetSize(100 << 20)})
	kim := seedGatewayUser(t, app, "kim", "dev")
	installBigAPI(t, app, startBigAPI(t, calls))
	one := answerCost(1<<20, 6<<20, 0, false)
	if one > app.mem.size || 2*one <= app.mem.size {
		t.Fatalf("one answer costs %d against a budget of %d, want it to fit alone and not two together", one, app.mem.size)
	}
	stop := make(chan struct{})
	var most atomic.Int64
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			if n := app.mem.inFlight.Load(); n > most.Load() {
				most.Store(n)
			}
			select {
			case <-stop:
				return
			default:
				time.Sleep(100 * time.Microsecond)
			}
		}
	}()
	read := make(chan struct{})
	agents := make([]*slowAgent, calls)
	done := make([]chan struct{}, calls)
	for i := range calls {
		agents[i], done[i] = newSlowAgent(read), make(chan struct{})
		go func() {
			defer close(done[i])
			callAsKim(app, agents[i], kim.ID, "sess-at-once", "bigapi__together", i+1)
		}()
	}
	served, refused := 0, 0
	for i := range calls {
		select {
		case <-agents[i].wrote:
			served++
		case <-done[i]:
			want := fmt.Sprintf(wantAnswerNoRoomMsg, "bigapi")
			if msg, code := rpcFailure(agents[i].written()); msg != want || code != -32000 {
				t.Errorf("call %d read %.400s, want the JSON-RPC error -32000 %q", i+1, agents[i].written(), want)
			}
			refused++
		case <-time.After(30 * time.Second):
			t.Fatalf("call %d neither wrote a result nor ended", i+1)
		}
	}
	if served == 0 || refused == 0 {
		t.Errorf("%d calls were served and %d read the sentence, want at least one of each", served, refused)
	}
	if got := refusedTotal(t, app, "answer"); got != float64(refused) {
		t.Errorf("straza_memory_refused_total{door=\"answer\"} = %v, want %d", got, refused)
	}
	close(read)
	for i := range calls {
		<-done[i]
	}
	close(stop)
	<-sampled
	if most.Load() > app.mem.size {
		t.Errorf("the bytes in flight reached %d, past the budget of %d", most.Load(), app.mem.size)
	}
	waitInFlightZero(t, app)
}

// TestGatewaySlowAgentKeepsAnswerCharge pins that a served answer stays
// charged while its agent reads it: until the write of 1 MiB of < ends, the
// call holds at least the cost of the answer and its printed length, and
// nothing once the write ended.
func TestGatewaySlowAgentKeepsAnswerCharge(t *testing.T) {
	t.Parallel()
	app, _ := testAppPreRun(t, []func(*App){budgetSize(100 << 20)})
	kim := seedGatewayUser(t, app, "kim", "dev")
	installBigAPI(t, app, startBigAPI(t, 0))
	read := make(chan struct{})
	agent := newSlowAgent(read)
	done := make(chan struct{})
	go func() {
		defer close(done)
		callAsKim(app, agent, kim.ID, "sess-slow", "bigapi__angle", 1)
	}()
	select {
	case <-agent.wrote:
	case <-done:
		t.Fatalf("the call ended before its result was written: %.400s", agent.written())
	case <-time.After(30 * time.Second):
		t.Fatal("the result was never written")
	}
	time.Sleep(50 * time.Millisecond)
	if held, least := app.mem.inFlight.Load(), answerCost(1<<20, 6<<20, 0, false); held < least {
		t.Errorf("while the agent reads, %d bytes are charged, want at least %d", held, least)
	}
	close(read)
	<-done
	waitInFlightZero(t, app)
}

// TestGatewayRemoteAnswerDropped pins a remote MCP server's answer of 256
// KiB that the memory budget has no room for: the read of the answer is
// refused, the agent reads HTTP 200 with JSON-RPC error -32000 and the
// sentence that names the server, and the call leaves exactly one outcome
// record with the allow record's actor and subject, outcome error,
// errorClass memory_full and no httpStatus. The drop counts one refusal at
// the door answer, and nothing stays charged.
func TestGatewayRemoteAnswerDropped(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	srv := mcp.NewServer(&mcp.Implementation{Name: "wide", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "small", Description: "small"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "wide", Description: "wide"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("w", 256<<10)}}}, nil, nil
		})
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(up.Close)
	deploySlowApp(t, app, "wideapp", up.URL, 0)
	tok, _ := gatewaySession(t, base, "kim")
	// A first call with room opens the session that the second reuses.
	if code, res, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "wideapp__small", "arguments": map[string]any{}}); code != http.StatusOK || res["result"] == nil {
		t.Fatalf("the first call answered %d %.300s, want its result", code, raw)
	}
	waitInFlightZero(t, app)
	filler := fillBudget(t, app, requestFloor)
	code, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "wideapp__wide", "arguments": map[string]any{}})
	filler.release()
	want := fmt.Sprintf(wantAnswerNoRoomMsg, "wideapp")
	if msg, rpcCode := rpcFailure(raw); code != http.StatusOK || msg != want || rpcCode != -32000 {
		t.Errorf("the call answered %d %.400s, want 200 with the JSON-RPC error -32000 %q", code, raw, want)
	}
	allow := awaitMCPRecords(t, app, 1, isAllow("wide"))[0]
	_, allowIDs := auditRecordsOf(t, app, "straza.audit.mcp", isAllow("wide"))
	out := awaitMCPRecords(t, app, 1, isOutcome("wide"))[0]
	checkOutcomeRecord(t, "a remote answer with no room", allow, out, allowIDs[0], "error", "memory_full", 0)
	// answerRefused reads 0 when no door has refused yet, where the series
	// is not registered.
	if got := answerRefused(t, app.metrics); got != 1 {
		t.Errorf("straza_memory_refused_total{door=\"answer\"} = %v, want 1", got)
	}
	waitInFlightZero(t, app)
}
