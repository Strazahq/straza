package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/jsonlimit"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The exact answers of the two doors to a request whose cost alone is above
// the whole memory budget, while other requests are charged.
const (
	wantGatewayTooLargeMsg = "Straza: this MCP request was not run, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was done. Send less data in one call, or ask an admin to raise the server's memory limit."
	wantDecideTooLargeMsg  = "Straza: this tool call was not decided, because its input needs more memory than the Straza server has for one request while other requests are running. Split the input into smaller calls, or ask an admin to raise the server's memory limit."
)

// withBudget answers a preRun hook that gives the app a memory budget of
// size bytes.
func withBudget(size int64) func(*App) {
	return func(a *App) { a.mem = newMemBudget(2*size, a.log, a.metrics) }
}

// doorPath answers the path of door, gateway or decide.
func doorPath(door string) string {
	if door == "gateway" {
		return "/mcp"
	}
	return "/v1/decide"
}

// checkUnreadRefusal checks a door's refusal of a request whose first
// charge did not fit: HTTP 429 with Retry-After 2, at the gateway the
// JSON-RPC error -32000 with id null and the busy sentence, at the decision
// route the busy sentence alone.
func checkUnreadRefusal(t *testing.T, door string, status int, header http.Header, raw []byte) {
	t.Helper()
	if status != http.StatusTooManyRequests || header.Get("Retry-After") != "2" {
		t.Fatalf("answer = %d with Retry-After %q: %s, want 429 with 2", status, header.Get("Retry-After"), raw)
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	if door == "decide" {
		if len(body) != 1 || body["error"] != wantDecideBusyMsg {
			t.Errorf("body = %s, want only the error %q", raw, wantDecideBusyMsg)
		}
		return
	}
	errObj, _ := body["error"].(map[string]any)
	if v, ok := body["id"]; !ok || v != nil || body["jsonrpc"] != "2.0" || len(errObj) != 2 ||
		errObj["code"] != -32000.0 || errObj["message"] != wantGatewayBusyMsg {
		t.Errorf("body = %s, want id null and error -32000 %q", raw, wantGatewayBusyMsg)
	}
}

// stallUpload opens a connection to base and sends a POST to path whose
// Content-Length is length, with all of its body but the last byte, and
// leaves the request there. The body is written beside the caller, so a
// server that answers without reading it does not block the caller.
func stallUpload(t *testing.T, base, path, tok string, length int) net.Conn {
	t.Helper()
	host := strings.TrimPrefix(base, "http://")
	c, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n",
		path, host, tok, length)
	prefix := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"`
	payload := head + prefix + strings.Repeat("a", length-1-len(prefix))
	go func() { _, _ = c.Write([]byte(payload)) }()
	return c
}

// readAnswer reads one HTTP answer from c within d.
func readAnswer(t *testing.T, c net.Conn, d time.Duration) (int, http.Header, []byte) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(d))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer within %v: %v", d, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw
}

// waitInFlight waits until app's budget holds want bytes.
func waitInFlight(t *testing.T, app *App, want int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for app.mem.inFlight.Load() != want {
		if time.Now().After(deadline) {
			t.Fatalf("in flight = %d bytes, want %d", app.mem.inFlight.Load(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestMemoryBudgetStalledUploads pins that a door charges a body before it
// reads it. Uploads that send all of a body at the door's byte limit but its
// last byte and then stall are each charged twice the limit while they
// stall, as many as the budget holds. Every upload after those is refused at
// once with HTTP 429 and Retry-After 2 without its body being read, and
// counted under its door. Once the stalled clients hang up, nothing is
// charged.
func TestMemoryBudgetStalledUploads(t *testing.T) {
	t.Parallel()
	// The byte limit of both doors, and a budget that four first charges of
	// twice the limit fill.
	const limit, size = 512 << 10, 4 << 20
	const first, fit, extra = 2 * limit, size / (2 * limit), 3
	for _, door := range []string{"gateway", "decide"} {
		t.Run(door, func(t *testing.T) {
			t.Parallel()
			app, base := testAppPreRun(t, []func(*App){withBudget(size)}, func(c *config.Config) {
				c.Server.MCPMaxBodyBytes, c.Server.MaxBodyBytes = limit, limit
			})
			seedGatewayUser(t, app, "kim", "dev")
			tok, _ := gatewaySession(t, base, "kim")
			var conns []net.Conn
			defer func() {
				for _, c := range conns {
					_ = c.Close()
				}
			}()
			for i := range fit + extra {
				c := stallUpload(t, base, doorPath(door), tok, limit)
				conns = append(conns, c)
				if i < fit {
					waitInFlight(t, app, int64(i+1)*first)
					continue
				}
				status, header, raw := readAnswer(t, c, 5*time.Second)
				checkUnreadRefusal(t, door, status, header, raw)
			}
			if got := app.mem.inFlight.Load(); got != fit*first {
				t.Errorf("in flight while %d uploads stall = %d, want %d", fit, got, fit*first)
			}
			if got := gaugeValue(t, app, "straza_memory_in_flight_bytes"); got != float64(fit*first) {
				t.Errorf("straza_memory_in_flight_bytes = %v, want %d", got, fit*first)
			}
			if got := refusedTotal(t, app, door); got != extra {
				t.Errorf("straza_memory_refused_total{door=%q} = %v, want %d", door, got, extra)
			}
			for _, c := range conns {
				_ = c.Close()
			}
			waitInFlightZero(t, app)
		})
	}
}

// chargeRecorder is a ResponseRecorder that notes what app's budget held
// when the handler first wrote its answer.
type chargeRecorder struct {
	*httptest.ResponseRecorder
	app     *App
	once    sync.Once
	charged atomic.Int64
}

func (c *chargeRecorder) note() { c.once.Do(func() { c.charged.Store(c.app.mem.inFlight.Load()) }) }

func (c *chargeRecorder) WriteHeader(status int) { c.note(); c.ResponseRecorder.WriteHeader(status) }

func (c *chargeRecorder) Write(p []byte) (int, error) { c.note(); return c.ResponseRecorder.Write(p) }

// serveDoor runs door's handler on r and w as the routes would, with the
// session sid of kim at the gateway and the token tok at the decision route.
func serveDoor(app *App, door, sid, tok string, w http.ResponseWriter, r *http.Request) {
	if door == "gateway" {
		app.handleMCPPost(w, r, authn.Claims{Session: sid}, policy.Subject{User: "kim", Roles: []string{"dev"}})
		return
	}
	r.Header.Set("Authorization", "Bearer "+tok)
	app.handleDecide(w, r)
}

// TestMemoryBudgetUnknownLength pins the first charge of a request with no
// Content-Length: twice the door's byte limit while its body is read, and
// the whole budget at the decision route when server.maxBodyBytes is 0 and
// so sets no limit. Once read, the request is charged its computed cost.
func TestMemoryBudgetUnknownLength(t *testing.T) {
	t.Parallel()
	const limit = 1 << 20
	pad := strings.Repeat("a", 20_000)
	rows := []struct {
		name, door string
		decideCap  int64
		body       string
		first      func(app *App) int64
	}{
		{"the gateway", "gateway", limit,
			`{"jsonrpc":"2.0","id":2,"method":"ping","params":{"pad":"` + pad + `"}}`,
			func(*App) int64 { return 2 * limit }},
		{"the decision route", "decide", limit,
			`{"event":{"kind":"tool.pre","tool":"shell.exec","command":"ls -la"},"pad":"` + pad + `"}`,
			func(*App) int64 { return 2 * limit }},
		{"the decision route without a byte limit", "decide", 0,
			`{"event":{"kind":"tool.pre","tool":"shell.exec","command":"ls -la"},"pad":"` + pad + `"}`,
			func(app *App) int64 { return app.mem.size }},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t, func(c *config.Config) {
				c.Server.MCPMaxBodyBytes, c.Server.MaxBodyBytes = limit, row.decideCap
			})
			seedGatewayUser(t, app, "kim", "dev")
			tok, sid := gatewaySession(t, base, "kim")
			_, values := jsonlimit.ScanCount([]byte(row.body), jsonlimit.MaxValues, jsonlimit.MaxDepth)
			cost := decideCost(int64(len(row.body)), int64(values), 0)
			if row.door == "gateway" {
				cost = gatewayCost(int64(len(row.body)), int64(values), 0)
			}
			pr, pw := io.Pipe()
			r := httptest.NewRequest(http.MethodPost, doorPath(row.door), pr)
			r.ContentLength = -1
			w := &chargeRecorder{ResponseRecorder: httptest.NewRecorder(), app: app}
			done := make(chan struct{})
			go func() {
				defer close(done)
				serveDoor(app, row.door, sid, tok, w, r)
			}()
			half := len(row.body) / 2
			if _, err := pw.Write([]byte(row.body[:half])); err != nil {
				t.Fatal(err)
			}
			if got, want := app.mem.inFlight.Load(), row.first(app); got != want {
				t.Errorf("in flight while the body is read = %d, want %d", got, want)
			}
			if _, err := pw.Write([]byte(row.body[half:])); err != nil {
				t.Fatal(err)
			}
			_ = pw.Close()
			<-done
			if w.Code != http.StatusOK || w.charged.Load() != cost {
				t.Errorf("answer = %d %s charged %d, want 200 charged its cost %d", w.Code, w.Body.String(), w.charged.Load(), cost)
			}
			waitInFlightZero(t, app)
		})
	}
}

// probeBody is a request body that notes what app's budget holds at its
// first read, gives data and then fails with err, or ends when err is nil.
type probeBody struct {
	app    *App
	data   *strings.Reader
	err    error
	read   bool
	atRead int64
}

func (p *probeBody) Read(b []byte) (int, error) {
	if !p.read {
		p.read, p.atRead = true, p.app.mem.inFlight.Load()
	}
	n, err := p.data.Read(b)
	if err == io.EOF && p.err != nil {
		return n, p.err
	}
	return n, err
}

func (p *probeBody) Close() error { return nil }

// TestMemoryBudgetReadExits pins that each door charges a body before its
// first byte is read, and that every way out of the read frees the charge:
// a body over the byte limit, a slow body whose read deadline passes, a
// client that hangs up and a read that fails.
func TestMemoryBudgetReadExits(t *testing.T) {
	t.Parallel()
	const limit = 256 << 10
	app, base := testApp(t, func(c *config.Config) { c.Server.MCPMaxBodyBytes, c.Server.MaxBodyBytes = limit, limit })
	seedGatewayUser(t, app, "kim", "dev")
	tok, sid := gatewaySession(t, base, "kim")
	over := `{"jsonrpc":"2.0","id":6,"method":"ping","params":{"pad":"` + strings.Repeat("a", limit) + `"}}`
	whole := `{"jsonrpc":"2.0","id":6,"method":"ping","params":{"pad":"` + strings.Repeat("a", 100_000) + `"}}`
	rows := []struct {
		name, door, body string
		sent             int // the bytes the body gives before err
		err              error
		first            int64
		status           int
	}{
		{"a gateway body over the byte limit", "gateway", over, len(over), nil, 2 * limit, http.StatusOK},
		{"a gateway body whose read deadline passes", "gateway", whole, len(whole) / 2, os.ErrDeadlineExceeded, 2 * int64(len(whole)), http.StatusOK},
		{"a gateway client that hangs up", "gateway", whole, len(whole) / 2, io.ErrUnexpectedEOF, 2 * int64(len(whole)), http.StatusOK},
		{"a gateway read that fails", "gateway", whole, len(whole) / 2, errors.New("connection reset by peer"), 2 * int64(len(whole)), http.StatusOK},
		{"a decision body over the byte limit", "decide", over, len(over), nil, 2 * limit, http.StatusRequestEntityTooLarge},
		{"a decision body whose read deadline passes", "decide", whole, len(whole) / 2, os.ErrDeadlineExceeded, 2 * int64(len(whole)), http.StatusBadRequest},
		{"a decision client that hangs up", "decide", whole, len(whole) / 2, io.ErrUnexpectedEOF, 2 * int64(len(whole)), http.StatusBadRequest},
		{"a decision read that fails", "decide", whole, len(whole) / 2, errors.New("connection reset by peer"), 2 * int64(len(whole)), http.StatusBadRequest},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			body := &probeBody{app: app, data: strings.NewReader(row.body[:row.sent]), err: row.err}
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, doorPath(row.door), body)
			r.ContentLength = int64(len(row.body))
			if row.door == "decide" {
				// The cap bodyCap puts on the decision route's body.
				r.Body = http.MaxBytesReader(w, body, limit)
			}
			serveDoor(app, row.door, sid, tok, w, r)
			if !body.read || body.atRead != row.first {
				t.Errorf("in flight at the first read = %d (read %v), want the first charge %d", body.atRead, body.read, row.first)
			}
			if w.Code != row.status {
				t.Errorf("answer = %d %s, want %d", w.Code, w.Body.String(), row.status)
			}
			waitInFlightZero(t, app)
		})
	}
}

// TestMemoryBudgetTooLargeForPod pins the answer to a request whose cost
// alone is above the whole budget while another request is charged: the
// same form as a full budget's, with its own sentence at each door, and the
// same request is served once nothing else is charged. A request that fits
// an empty budget but not the room left keeps the busy sentence.
func TestMemoryBudgetTooLargeForPod(t *testing.T) {
	t.Parallel()
	const size = 1 << 20
	app, base := testAppPreRun(t, []func(*App){withBudget(size)})
	seedGatewayUser(t, app, "kim", "dev")
	tok, _ := gatewaySession(t, base, "kim")
	rows := []struct {
		name, door, body string
		filler           int64
		status           int
		retryAfter       string
		id               any
		msg              string
		served           int
	}{
		{"a gateway call with an id", "gateway",
			`{"jsonrpc":"2.0","id":8,"method":"ping","params":{"pad":` + emptyListsPad(5000) + `}}`,
			64 << 10, http.StatusOK, "", 8.0, wantGatewayTooLargeMsg, http.StatusOK},
		{"a gateway message with no id", "gateway",
			`{"jsonrpc":"2.0","method":"notifications/initialized","params":{"pad":` + emptyListsPad(5000) + `}}`,
			64 << 10, http.StatusTooManyRequests, "2", nil, wantGatewayTooLargeMsg, http.StatusAccepted},
		{"a decision", "decide",
			`{"event":{"kind":"tool.pre","tool":"shell.exec","command":"ls -la","args":{"pad":"` + strings.Repeat("a", 100_000) + `"}}}`,
			64 << 10, http.StatusTooManyRequests, "2", nil, wantDecideTooLargeMsg, http.StatusOK},
		{"a gateway call that fits an empty budget", "gateway",
			`{"jsonrpc":"2.0","id":9,"method":"ping","params":{"pad":` + emptyListsPad(800) + `}}`,
			512 << 10, http.StatusOK, "", 9.0, wantGatewayBusyMsg, http.StatusOK},
	}
	refused := map[string]float64{}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, values := jsonlimit.ScanCount([]byte(row.body), jsonlimit.MaxValues, jsonlimit.MaxDepth)
			cost := decideCost(int64(len(row.body)), int64(values), 0)
			if row.door == "gateway" {
				cost = gatewayCost(int64(len(row.body)), int64(values), 0)
			}
			if tooLarge := row.msg != wantGatewayBusyMsg; tooLarge != (cost > size) || cost <= size-row.filler {
				t.Fatalf("the body costs %d against a budget of %d with %d charged beside it", cost, int64(size), row.filler)
			}
			filler := fillBudget(t, app, size-row.filler)
			got := postDoor(t, base+doorPath(row.door), tok, row.body)
			filler.release()
			refused[row.door]++
			if got.status != row.status || got.header.Get("Retry-After") != row.retryAfter {
				t.Fatalf("answer = %d with Retry-After %q: %s, want %d with %q",
					got.status, got.header.Get("Retry-After"), got.raw, row.status, row.retryAfter)
			}
			if row.door == "decide" {
				if len(got.body) != 1 || got.body["error"] != row.msg {
					t.Errorf("body = %s, want only the error %q", got.raw, row.msg)
				}
			} else {
				errObj, _ := got.body["error"].(map[string]any)
				if got.body["id"] != row.id || len(errObj) != 2 || errObj["code"] != -32000.0 || errObj["message"] != row.msg {
					t.Errorf("body = %s, want id %v and error -32000 %q", got.raw, row.id, row.msg)
				}
			}
			waitInFlightZero(t, app)
			if alone := postDoor(t, base+doorPath(row.door), tok, row.body); alone.status != row.served {
				t.Errorf("the same request alone = %d %s, want %d", alone.status, alone.raw, row.served)
			}
			waitInFlightZero(t, app)
		})
	}
	for door, want := range refused {
		if got := refusedTotal(t, app, door); got != want {
			t.Errorf("straza_memory_refused_total{door=%q} = %v, want %v", door, got, want)
		}
	}
}

// slowToolUpstream is an MCP server whose tool slow signals entered when it
// is called and answers once release closes or its call ends.
func slowToolUpstream(t *testing.T) (up *gatewayUpstream, entered chan struct{}, release chan struct{}) {
	t.Helper()
	entered, release = make(chan struct{}, 1), make(chan struct{})
	srv := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "slow", Description: "slow"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct {
			Text string `json:"text"`
		}) (*mcp.CallToolResult, any, error) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil, nil
		})
	up = &gatewayUpstream{Server: httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))}
	t.Cleanup(up.Close)
	return up, entered, release
}

// TestMemoryBudgetFloorWhileWaiting pins the floor of 128 KiB on a small
// gateway call while it waits: a call of 2 KiB is charged 128 KiB while its
// tool runs, and a small call held for a person is charged 128 KiB while it
// waits.
func TestMemoryBudgetFloorWhileWaiting(t *testing.T) {
	t.Parallel()
	const floor = 128 << 10
	t.Run("a 2 KiB call that waits on a slow tool", func(t *testing.T) {
		t.Parallel()
		app, base := testApp(t)
		seedGatewayUser(t, app, "kim", "dev")
		tok, _ := gatewaySession(t, base, "kim")
		up, entered, release := slowToolUpstream(t)
		installEchoApp(t, app, up, "slowapp", 0)
		prefix := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"slowapp__slow","arguments":{"text":"`
		suffix := `"}}}`
		body := prefix + strings.Repeat("a", 2048-len(prefix)-len(suffix)) + suffix
		done := make(chan doorAnswer, 1)
		go func() { done <- postDoor(t, base+"/mcp", tok, body) }()
		select {
		case <-entered:
		case <-time.After(20 * time.Second):
			t.Fatal("the upstream tool was never called")
		}
		if got := app.mem.inFlight.Load(); got != floor {
			t.Errorf("in flight while the tool of a %d-byte call runs = %d, want %d", len(body), got, floor)
		}
		close(release)
		if got := <-done; got.body["result"] == nil {
			t.Fatalf("the call was not served: %s", got.raw)
		}
		waitInFlightZero(t, app)
	})
	t.Run("a small call held for a person", func(t *testing.T) {
		t.Parallel()
		app, _ := testApp(t)
		kim := seedGatewayUser(t, app, "kim", "dev")
		seedApprover(t, app, "ada", "sec-approvers")
		up, _ := echoRunsUpstream(t)
		installEchoApp(t, app, up, "echoapp", 0)
		if _, err := app.store.Policies().Create(context.Background(), store.PolicySet{
			Name: "held", Status: "active", YAMLSource: `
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
      approve: {roles: [sec-approvers], timeoutSeconds: 60}
`,
		}); err != nil {
			t.Fatal(err)
		}
		catRecompile(t, app)
		body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"echoapp__echo","arguments":{"text":"held"}}}`
		ctx, hangUp := context.WithCancel(context.Background())
		defer hangUp()
		done := make(chan struct{})
		go func() {
			defer close(done)
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body)).WithContext(ctx)
			app.handleMCPPost(httptest.NewRecorder(), r, authn.Claims{Session: "sess-1", Subject: kim.ID}, policy.Subject{User: "kim", Roles: []string{"dev"}})
		}()
		onePending(t, app)
		waitInFlight(t, app, floor)
		hangUp()
		<-done
		waitInFlightZero(t, app)
	})
}
