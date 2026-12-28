package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// shortenAnswerWrite sets the bound on the write of an answer to base and
// per for each 64 KiB of its printed length until t ends. A test that calls
// it must not run in parallel.
func shortenAnswerWrite(t *testing.T, base, per time.Duration) {
	t.Helper()
	oldBase, oldPer := answerWriteBase, answerWritePer64KiB
	answerWriteBase, answerWritePer64KiB = base, per
	t.Cleanup(func() { answerWriteBase, answerWritePer64KiB = oldBase, oldPer })
}

// installOneTool installs the rest server name at base with no credential
// and the one read tool big, a GET of path with the largest limit, and
// binds it to dev.
func installOneTool(t *testing.T, app *App, name, base, path string) {
	t.Helper()
	ctx := context.Background()
	mf, err := managerParse(t, fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: %s}
server: {name: straza.test/%s, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: %q
      tools:
        - {name: big, access: read, description: Get a long text., request: {method: GET, path: %s}, maxResponseBytes: 16777216}
  limits: {rps: 1000}
`, name, name, base, path))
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
	catWaitRunning(t, app, name)
}

// rawMCPRequest writes one tools/call of tool with id on conn, an HTTP/1.1
// connection to base that stays open, with the session token tok.
func rawMCPRequest(t *testing.T, conn net.Conn, host, tok, tool string, id int) {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, id, tool)
	if _, err := fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\n"+
		"Accept: application/json, text/event-stream\r\nContent-Length: %d\r\n\r\n%s", host, tok, len(body), body); err != nil {
		t.Fatal(err)
	}
}

// TestGatewayStalledAgentReleasesAnswer pins an agent that sends a call
// through the app's HTTP server and never reads its answer of 12 MiB: the
// write of the answer has a deadline, shortened here to a second and 20
// milliseconds for each 64 KiB, so after it the bytes in flight are back at
// zero, and a second agent's call of the same tool, which does not fit
// beside the first, is served. The second call's answer is written under
// the same deadline, so the part for each 64 KiB leaves a slow machine
// under the race detector the time to write 12 MiB.
func TestGatewayStalledAgentReleasesAnswer(t *testing.T) {
	shortenAnswerWrite(t, time.Second, 20*time.Millisecond)
	const size = 12 << 20
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, strings.Repeat("x", size))
	}))
	t.Cleanup(api.Close)
	app, base := testAppPreRun(t, []func(*App){budgetSize(160 << 20)})
	seedGatewayUser(t, app, "kim", "dev")
	installOneTool(t, app, "stallapi", api.URL, "/big")
	tok, _ := gatewaySession(t, base, "kim")
	one := answerCost(size, size, 0, false)
	if 2*one-requestFloor <= app.mem.size {
		t.Fatalf("two answers of %d fit the budget of %d", one, app.mem.size)
	}

	u, _ := url.Parse(base)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4 << 10)
	}
	rawMCPRequest(t, conn, u.Host, tok, "stallapi__big", 1)
	deadline := time.Now().Add(20 * time.Second)
	for app.mem.inFlight.Load() < one-requestFloor {
		if time.Now().After(deadline) {
			t.Fatalf("the stalled call's answer was never charged: %d in flight", app.mem.inFlight.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitInFlightZero(t, app)
	code, res, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "stallapi__big", "arguments": map[string]any{}})
	if code != http.StatusOK || res["result"] == nil {
		t.Errorf("a second agent's call after the deadline answered %d %.300s, want its result", code, raw)
	}
	waitInFlightZero(t, app)
}

// TestGatewayNextCallAfterAnswerDeadline pins that net/http clears the
// deadline on the write of one answer after its request, so that it does
// not cut the next answer on the same kept-alive connection: after an
// answer of 1 MiB that was read at once, a whoami sent once the first
// deadline's time has passed still gets its result.
func TestGatewayNextCallAfterAnswerDeadline(t *testing.T) {
	shortenAnswerWrite(t, 300*time.Millisecond, 0)
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	installBigAPI(t, app, startBigAPI(t, 0))
	tok, _ := gatewaySession(t, base, "kim")
	u, _ := url.Parse(base)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	read := func(what string) string {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatalf("%s: no answer on the connection: %v", what, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"result":`) {
			t.Fatalf("%s answered %d %.300s (%v), want its result", what, resp.StatusCode, body, err)
		}
		return string(body)
	}
	rawMCPRequest(t, conn, u.Host, tok, "bigapi__fits", 1)
	read("the answer of 1 MiB")
	time.Sleep(time.Second)
	rawMCPRequest(t, conn, u.Host, tok, "straza__whoami", 2)
	read("the whoami after the first deadline")
}

// eachFitsAPI answers 4 MiB of plain text on every path: all but its last
// byte first, and the last byte once as many requests as it expects have
// sent the rest, and 300 ms later, so that their reads overlap.
type eachFitsAPI struct {
	*httptest.Server
	mu      sync.Mutex
	want    int
	arrived int
	all     chan struct{}
}

const eachFitsSize = 4 << 20

func startEachFitsAPI(t *testing.T) *eachFitsAPI {
	t.Helper()
	api := &eachFitsAPI{}
	api.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", fmt.Sprint(eachFitsSize))
		_, _ = io.WriteString(w, strings.Repeat("x", eachFitsSize-1))
		w.(http.Flusher).Flush()
		api.mu.Lock()
		all := api.all
		if api.arrived++; api.arrived == api.want {
			close(all)
		}
		api.mu.Unlock()
		select {
		case <-all:
		case <-time.After(5 * time.Second):
		}
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(w, "x")
	}))
	t.Cleanup(api.Close)
	return api
}

// expect makes the API hold the last bytes until n requests arrived.
func (api *eachFitsAPI) expect(n int) {
	api.mu.Lock()
	defer api.mu.Unlock()
	api.want, api.arrived, api.all = n, 0, make(chan struct{})
}

// TestGatewayAnswersThatEachFitAlone pins answers of 4 MiB of plain text
// from a server with no credential, which cost about 46 MiB each and fit
// the budget of 50 MiB alone, with the read's booking ahead of its bytes,
// and not two together. Read at the same time through the gateway's
// handler, alone, as a pair in each of three runs, and ten at once, at
// least one call is served, every other call reads that the budget had no
// room, and nothing stays charged.
func TestGatewayAnswersThatEachFitAlone(t *testing.T) {
	t.Parallel()
	app, _ := testAppPreRun(t, []func(*App){budgetSize(50 << 20)})
	kim := seedGatewayUser(t, app, "kim", "dev")
	api := startEachFitsAPI(t)
	installOneTool(t, app, "eachfit", api.URL, "/big")
	one := answerCost(eachFitsSize, eachFitsSize+2, 0, false)
	if one > app.mem.size || 2*one <= app.mem.size {
		t.Fatalf("one answer costs %d against a budget of %d, want it to fit alone and not two together", one, app.mem.size)
	}
	want := fmt.Sprintf(wantAnswerNoRoomMsg, "eachfit")
	for run, n := range []int{1, 2, 2, 2, 10} {
		api.expect(n)
		recs := make([]*httptest.ResponseRecorder, n)
		var wg sync.WaitGroup
		for i := range n {
			recs[i] = httptest.NewRecorder()
			wg.Add(1)
			go func() {
				defer wg.Done()
				callAsKim(app, recs[i], kim.ID, fmt.Sprintf("sess-fit-%d", run), "eachfit__big", i+1)
			}()
		}
		wg.Wait()
		served := 0
		for i, rec := range recs {
			body := rec.Body.Bytes()
			if strings.Contains(string(body), `"result":`) {
				served++
				continue
			}
			if msg, code := rpcFailure(body); msg != want || code != -32000 {
				t.Errorf("run %d, call %d read %.300s, want its result or the JSON-RPC error -32000 %q", run+1, i+1, body, want)
			}
		}
		if served == 0 {
			t.Errorf("run %d: none of %d answers was served, though each fits alone", run+1, n)
		}
		waitInFlightZero(t, app)
	}
}

// TestGatewayRemoteErrorAnswerDropped pins a remote MCP server's JSON-RPC
// error of 1 MiB that the budget has no room for: the agent reads HTTP 200
// with JSON-RPC error -32000 and the sentence that the budget had no room,
// and the call leaves exactly one outcome record with outcome error and
// errorClass memory_full. The drop counts one refusal at the door answer,
// and nothing stays charged.
func TestGatewayRemoteErrorAnswerDropped(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	srv := mcp.NewServer(&mcp.Implementation{Name: "errs", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "small", Description: "small"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "wrong", Description: "wrong"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return nil, nil, &jsonrpc.Error{Code: -32000, Message: strings.Repeat("e", 1<<20)}
		})
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(up.Close)
	deploySlowApp(t, app, "errapp", up.URL, 0)
	tok, _ := gatewaySession(t, base, "kim")
	// A first call with room opens the session that the second reuses.
	if code, res, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "errapp__small", "arguments": map[string]any{}}); code != http.StatusOK || res["result"] == nil {
		t.Fatalf("the first call answered %d %.300s, want its result", code, raw)
	}
	waitInFlightZero(t, app)
	filler := fillBudget(t, app, requestFloor)
	code, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "errapp__wrong", "arguments": map[string]any{}})
	filler.release()
	want := fmt.Sprintf(wantAnswerNoRoomMsg, "errapp")
	if msg, rpcCode := rpcFailure(raw); code != http.StatusOK || msg != want || rpcCode != -32000 {
		t.Errorf("the call answered %d %.400s, want 200 with the JSON-RPC error -32000 %q", code, raw, want)
	}
	allow := awaitMCPRecords(t, app, 1, isAllow("wrong"))[0]
	_, allowIDs := auditRecordsOf(t, app, "straza.audit.mcp", isAllow("wrong"))
	out := awaitMCPRecords(t, app, 1, isOutcome("wrong"))[0]
	checkOutcomeRecord(t, "a remote error answer with no room", allow, out, allowIDs[0], "error", "memory_full", 0)
	if got := answerRefused(t, app.metrics); got != 1 {
		t.Errorf("straza_memory_refused_total{door=\"answer\"} = %v, want 1", got)
	}
	waitInFlightZero(t, app)
}
