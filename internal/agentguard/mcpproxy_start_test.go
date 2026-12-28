package agentguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// `straza mcp` at start, against a service and a gateway that are not ready.
// A failure that heals keeps the bridge up: the harness's initialize is
// answered without tools once the wait bound passes, and the tools follow
// with list_changed. A failure that does not heal ends the bridge after one
// try, with the sentence of that failure.

const (
	// waitsTail ends every waiting reason.
	waitsTail = "`straza mcp` stays up and keeps trying, and its tools appear once it connects."
	// notYet answers a call before the connect step met any failure.
	notYet = "Straza has not connected this session yet, so this call was not sent. Try it again in a minute."
	// busy is a service's own sentence on a busy answer.
	busy = "Straza's background service is busy. Try again in a moment."
	// refusedStart is a service's own sentence on a refused session start.
	refusedStart = "This device is not enrolled with Straza. Run `straza enroll` first."
	// checkinFailed is a service's own sentence on a 502, a check-in that
	// strazad answered with an error after it wrote the session.
	checkinFailed = "The server could not start this session and answered HTTP 500. Start the session again in a minute."
	// serverDown and serverSilent are the service's own sentences on its 503
	// and its 502 for a gateway dial it could not take to the Straza server.
	serverDown = "The Straza background service could not reach the Straza server at https://straza.example.test " +
		"(dial tcp: connect: connection refused). Check that this machine reaches the server, then run `straza doctor`."
	serverSilent = "The Straza background service did not get an answer from the Straza server at https://straza.example.test " +
		"(EOF), so the request may or may not have run there. Check that this machine reaches the server, then run `straza doctor`."
	// gatewayForm opens the exit sentence of a failed gateway dial.
	gatewayForm = "Straza: the gateway did not answer through the Straza background service: "
	// missedInstructions is the line logged when the bridge connects after
	// it answered the harness without the gateway's instructions.
	missedInstructions = "This chat app started before Straza answered, so it did not get the gateway's instructions. " +
		"Restart the chat app to give it them."
	// connectedLine is the line logged once the bridge connected after it
	// printed a waiting line.
	connectedLine = "`straza mcp` connected, and its tools are listed."
	// gatewayText is the instructions the test gateways send.
	gatewayText = "Call skill_list first."
	// notReadyText is strazad's sentence of a server that waits for its secret.
	notReadyText = "Straza: the MCP server demo has no stored secret yet, so its tools cannot be used. " +
		"Ask an administrator to store it in the console under MCP servers, then try again."
	// The capabilities of each bridge form's initialize answer when tools exist.
	capsCombined = `{"logging":{},"tools":{"listChanged":true}}`
	capsServer   = `{"extensions":{"io.modelcontextprotocol/ui":{}},"logging":{},"resources":{"listChanged":true},"tools":{"listChanged":true}}`
)

// plainForm is the exit sentence of a dial whose initialize got an HTTP
// status that go-sdk words as plain text.
func plainForm(text string) string {
	return gatewayForm + `calling "initialize": sending "initialize": ` + text
}

// initText is text without the words go-sdk puts before a refused initialize
// on some runs: it closes the session then, and names that when the close
// wins the race with the answer. Both forms are true.
func initText(text string) string {
	return strings.Replace(text, mcp.ErrConnectionClosed.Error()+`: calling "initialize"`, `calling "initialize"`, 1)
}

// capsFor is the capabilities member the bridge for server answers.
func capsFor(server string) string {
	if server == "" {
		return capsCombined
	}
	return capsServer
}

// answer writes a test's answer to one request and reports true, or reports
// false to hand the request to the fake service.
type answer func(http.ResponseWriter, *http.Request) bool

// statusAnswer answers code, with the service's not-sent mark when marked
// and sentence as the refusal body when it is not empty.
func statusAnswer(code int, marked bool, sentence string) answer {
	return func(w http.ResponseWriter, _ *http.Request) bool {
		if marked {
			w.Header().Set(localapi.HeaderNotSent, "1")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if sentence != "" {
			_ = json.NewEncoder(w).Encode(localapi.Refusal{Error: sentence})
		}
		return true
	}
}

// catalogAnswer answers the JSON-RPC error -32602 with message and data, none
// when data is empty.
func catalogAnswer(message, data string) answer {
	return func(w http.ResponseWriter, r *http.Request) bool {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		e := map[string]any{"code": -32602, "message": message}
		if data != "" {
			e["data"] = json.RawMessage(data)
		}
		writeRPC(w, req.ID, map[string]any{"error": e})
		return true
	}
}

// thenIdle answers first to the first request and the service's answer of an
// idle window to the later ones, which the bridge must mark as its own.
func thenIdle(t *testing.T, first answer) answer {
	var n atomic.Int64
	return func(w http.ResponseWriter, r *http.Request) bool {
		if n.Add(1) == 1 {
			return first(w, r)
		}
		if r.Header.Get(localapi.HeaderPeriodic) == "" {
			t.Error("a later dial would renew the window's session, although nobody asked for it")
		}
		w.Header().Set(localapi.HeaderNotSent, "1")
		w.Header().Set(localapi.HeaderIdle, "1")
		w.WriteHeader(http.StatusNoContent)
		return true
	}
}

// garbled answers 200 with a body that is not JSON.
func garbled(w http.ResponseWriter, _ *http.Request) bool {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("not json"))
	return true
}

// until answers a until release is closed, then hands every request on.
func until(release <-chan struct{}, a answer) answer {
	return func(w http.ResponseWriter, r *http.Request) bool {
		select {
		case <-release:
			return false
		default:
			return a(w, r)
		}
	}
}

// switchAt answers before until flip is closed, then after.
func switchAt(flip <-chan struct{}, before, after answer) answer {
	return func(w http.ResponseWriter, r *http.Request) bool {
		select {
		case <-flip:
			return after(w, r)
		default:
			return before(w, r)
		}
	}
}

// hang holds a request until release is closed, then hands it on. A
// request whose client left is dropped.
func hang(release <-chan struct{}) answer {
	return func(_ http.ResponseWriter, r *http.Request) bool {
		select {
		case <-release:
			return false
		case <-r.Context().Done():
			return true
		}
	}
}

// startService is a fake service in front of a fake gateway whose session
// starts and gateway initialize requests a test answers first. It listens
// only once up is called, so a test can start with no service at all.
type startService struct {
	*fakeService
	home       string
	onStart    atomic.Pointer[answer]
	onInit     atomic.Pointer[answer]
	startTries atomic.Int64 // session starts that reached the service
	initTries  atomic.Int64 // gateway initialize requests that reached the service
	srv        *httptest.Server
}

// newStartService makes the service for g and points STRAZA_HOME at it.
func newStartService(t *testing.T, g *fakeGateway) *startService {
	t.Helper()
	f := proxyService(t, g) // its own socket stays unused
	home, err := os.MkdirTemp("", "straza-up-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("STRAZA_HOME", home)
	s := &startService{fakeService: f, home: home}
	// Closed after a bridge run made later ends, because Close waits for the
	// bridge's open stream.
	t.Cleanup(func() {
		if s.srv != nil {
			s.srv.Close()
		}
	})
	return s
}

func (s *startService) answerStart(a answer) { s.onStart.Store(&a) }
func (s *startService) answerInit(a answer)  { s.onInit.Store(&a) }

// up starts listening on the service's socket.
func (s *startService) up(t *testing.T) {
	t.Helper()
	socket, _, _ := localapi.Paths(s.home)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	inner := s.routes()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == localapi.RouteSessions {
			s.startTries.Add(1)
			if a := s.onStart.Load(); a != nil && (*a)(w, r) {
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, localapi.RouteMCP) && r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var req rpcRequest
			if json.Unmarshal(body, &req) == nil && req.Method == "initialize" {
				s.initTries.Add(1)
				if a := s.onInit.Load(); a != nil && (*a)(w, r) {
					return
				}
			}
		}
		inner.ServeHTTP(w, r)
	}))
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	s.srv = srv
}

// gatewayFor is a gateway with the one tool "show" and gatewayText as its
// instructions, combined when server is empty, else serving server alone.
func gatewayFor(t *testing.T, server string) *fakeGateway {
	t.Helper()
	up := withInstructions(gatewayText)
	if server == "" {
		return combinedGateway(t, func() *mcp.Server { return up })
	}
	return newViewsGateway(t, server, up, nil).fakeGateway
}

// bridgeRun is one run of the bridge over pipes, wired the way runMCPProxy
// wires it, against the service at STRAZA_HOME.
type bridgeRun struct {
	p       *mcpProxy
	ctx     context.Context
	cancel  context.CancelFunc // ends the run's context
	harness mcp.Transport
	wire    *lockedBuffer
	dials   *atomic.Int64
	done    chan error
	once    sync.Once
	err     error
}

// runBridge runs the bridge for server with wait as its wait bound and a
// short backoff. tune, when set, changes the proxy before the run starts.
func runBridge(t *testing.T, server string, wait time.Duration, tune func(*mcpProxy)) *bridgeRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	svc := NewServiceClient()
	p := newMCPProxy(nil)
	p.ctx, p.harness, p.server = ctx, "claude-code", server
	p.startWait, p.jitterMax = wait, 0
	p.redialBase, p.redialCap = 5*time.Millisecond, 20*time.Millisecond
	p.dial = newGatewayDialer(p, bridgeHTTPClient(svc, "claude-code"), gatewayEndpoint(server))
	if tune != nil {
		tune(p)
	}
	b := &bridgeRun{p: p, ctx: ctx, cancel: cancel, dials: countDials(p), wire: &lockedBuffer{}, done: make(chan error, 1)}
	h2pR, h2pW := io.Pipe()
	p2hR, p2hW := io.Pipe()
	b.harness = &mcp.IOTransport{Reader: p2hR, Writer: h2pW}
	req := localapi.SessionRequest{Harness: localapi.Harness{Name: "claude-code", Version: proxyHarnessVersion}}
	start := func(ctx context.Context) (localapi.SessionAnswer, error) { return svc.StartSession(ctx, req) }
	go func() {
		b.done <- p.run(ctx, &mcp.IOTransport{Reader: h2pR, Writer: &teeWriteCloser{w: p2hW, tee: b.wire}}, start)
	}()
	t.Cleanup(func() {
		cancel()
		if err := b.result(); err != nil && strings.Contains(err.Error(), "did not end") {
			t.Error(err)
		}
	})
	return b
}

// result waits for the run to end and answers its error.
func (b *bridgeRun) result() error {
	b.once.Do(func() {
		select {
		case b.err = <-b.done:
		case <-time.After(15 * time.Second):
			b.err = errors.New("the bridge did not end within 15s")
		}
	})
	return b.err
}

// harnessSession connects the harness. The channel gets a value on every
// list_changed the harness reads.
func (b *bridgeRun) harnessSession(t *testing.T) (*mcp.ClientSession, <-chan struct{}) {
	t.Helper()
	changed := make(chan struct{}, 8)
	opts := &mcp.ClientOptions{ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
		select {
		case changed <- struct{}{}:
		default:
		}
	}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, opts).Connect(b.ctx, b.harness, nil)
	if err != nil {
		t.Fatalf("harness connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, changed
}

// initialize answers the members of the initialize result on the wire.
func (b *bridgeRun) initialize(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	for _, line := range strings.Split(b.wire.String(), "\n") {
		var frame struct {
			Result map[string]json.RawMessage `json:"result"`
		}
		if json.Unmarshal([]byte(line), &frame) == nil && frame.Result["protocolVersion"] != nil {
			return frame.Result
		}
	}
	t.Fatalf("no initialize answer on the wire: %q", b.wire.String())
	return nil
}

// waitForReason waits until the connect step met a failure that heals.
func waitForReason(t *testing.T, p *mcpProxy) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for p.notConnected() == notYet {
		if time.Now().After(deadline) {
			t.Fatal("the connect step met no failure")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// callMessage calls name, which the bridge refuses without sending it, and
// answers the JSON-RPC error's message. The error carries the code -32005
// of a call that did not run.
func callMessage(t *testing.T, ctx context.Context, harness *mcp.ClientSession, name string) string {
	t.Helper()
	_, err := harness.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("call %s = %v, want a JSON-RPC error", name, err)
	}
	if rpcErr.Code != sdkCodeRejected {
		t.Errorf("call %s: the error's code is %d, want %d", name, rpcErr.Code, sdkCodeRejected)
	}
	return rpcErr.Message
}

// logLine is how a test writes one line the bridge logs: the event and the
// message, with the mark of a line that is no error after the event.
func logLine(event, msg string, note bool) string {
	if note {
		return event + " (note): " + msg
	}
	return event + ": " + msg
}

// callShow calls the gateway's tool through the bridge and fails unless the
// gateway's held result comes back.
func callShow(t *testing.T, ctx context.Context, harness *mcp.ClientSession) {
	t.Helper()
	out, err := harness.CallTool(ctx, &mcp.CallToolParams{Name: "show", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("call through the gateway: %v", err)
	}
	if txt := out.Content[0].(*mcp.TextContent).Text; txt != "Straza: held" {
		t.Errorf("result = %q, want the gateway's", txt)
	}
}

// toolNames lists the harness's tools.
func toolNames(t *testing.T, ctx context.Context, harness *mcp.ClientSession) []string {
	t.Helper()
	tools, err := harness.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	return names
}

// captureStd swaps os.Stdout and os.Stderr for pipes. The function it
// returns restores them and answers what each stream got.
func captureStd(t *testing.T) func() (stdout, stderr string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	var procOut, procErr lockedBuffer
	var copies sync.WaitGroup
	copies.Add(2)
	go func() { defer copies.Done(); _, _ = io.Copy(&procOut, outR) }()
	go func() { defer copies.Done(); _, _ = io.Copy(&procErr, errR) }()
	var once sync.Once
	stop := func() (string, string) {
		once.Do(func() {
			os.Stdout, os.Stderr = origOut, origErr
			_ = outW.Close()
			_ = errW.Close()
			copies.Wait()
		})
		return procOut.String(), procErr.String()
	}
	t.Cleanup(func() { stop() })
	return stop
}

func TestStartHeals(t *testing.T) {
	refusal := func(status int) error { return &localapi.RefusalError{Status: status, Msg: busy} }
	for _, tc := range []struct {
		name  string
		err   error
		heals bool
	}{
		{"the service is not running", fmt.Errorf("%w: dial unix /x/service.sock: connect: no such file or directory", localapi.ErrUnreachable), true},
		{"the service did not answer in time", fmt.Errorf("%w: context deadline exceeded", localapi.ErrTimeout), true},
		{"429", refusal(http.StatusTooManyRequests), true},
		{"502, after strazad answered the check-in", refusal(http.StatusBadGateway), false},
		{"503", refusal(http.StatusServiceUnavailable), true},
		{"400", refusal(http.StatusBadRequest), false},
		{"401", refusal(http.StatusUnauthorized), false},
		{"403", refusal(http.StatusForbidden), false},
		{"404", refusal(http.StatusNotFound), false},
		{"405", refusal(http.StatusMethodNotAllowed), false},
		{"500", refusal(http.StatusInternalServerError), false},
		{"504", refusal(http.StatusGatewayTimeout), false},
		{"an answer that does not decode", fmt.Errorf("read the service's answer to %s: %w", localapi.RouteSessions, io.ErrUnexpectedEOF), false},
		{"a cancelled start", context.Canceled, false},
		{"an unknown failure", errors.New("something else"), false},
	} {
		if got := startHeals(tc.err); got != tc.heals {
			t.Errorf("%s: startHeals = %v, want %v", tc.name, got, tc.heals)
		}
	}
}

func TestDialHeals(t *testing.T) {
	rejected := &jsonrpc.Error{Code: sdkCodeRejected, Message: "rejected by transport"}
	initialize := func(inner error) error { return fmt.Errorf(`calling "initialize": %w`, inner) }
	missing := initialize(fmt.Errorf(`sending "initialize": failed to connect (session ID: ): %w`, mcp.ErrSessionMissing))
	// status is the dial's error for an answer that the bridge itself turned
	// into the request's error.
	status := func(status int) error {
		return initialize(fmt.Errorf(`sending "initialize": %w: %w`, rejected, &requestRefused{status: status}))
	}
	for _, tc := range []struct {
		name, server string
		err          error
		heals        bool
	}{
		{"the service is not running", "", initialize(fmt.Errorf(`sending "initialize": %w: %w`, rejected,
			fmt.Errorf("%w: no socket", localapi.ErrUnreachable))), true},
		{"the service did not answer in time", "", fmt.Errorf("%w: slow", localapi.ErrTimeout), true},
		{"the handshake bound", "", &handshakeTimeout{limit: 15 * time.Second}, true},
		{"a transport rejection", "", initialize(fmt.Errorf(`%w: sending "initialize": Service Unavailable`, rejected)), true},
		{"a transport rejection on one server", "demo", initialize(fmt.Errorf(`%w: sending "initialize": Bad Gateway`, rejected)), true},
		{"the service's refusal", "", initialize(fmt.Errorf(`sending "initialize": %w: %w`, rejected,
			&localapi.RefusalError{Status: http.StatusForbidden, Msg: refusedStart})), false},
		{"a plain status", "", initialize(errors.New(`sending "initialize": Forbidden`)), false},
		{"501", "", initialize(errors.New(`sending "initialize": Not Implemented`)), false},
		{"505", "", status(505), true},
		{"511", "", status(511), true},
		{"520", "", status(520), true},
		{"521", "", status(521), true},
		{"522", "", status(522), true},
		{"524 on one server", "demo", status(524), true},
		{"527", "", status(527), true},
		{"530", "", status(530), true},
		{"599", "", status(599), true},
		{"600, no server error", "", status(600), false},
		{"the 401 to the notice after initialize", "", status(http.StatusUnauthorized), false},
		{"the 403 to the notice after initialize", "", status(http.StatusForbidden), false},
		{"a 404 to initialize", "", status(http.StatusNotFound), false},
		{"a 404 to initialize for one server", "demo", status(http.StatusNotFound), false},
		{"the 408 to the notice after initialize", "", status(http.StatusRequestTimeout), false},
		{"the 413 to the notice after initialize", "", status(http.StatusRequestEntityTooLarge), false},
		{"the 499 to the notice after initialize", "", status(499), false},
		{"no endpoint on the combined bridge", "", missing, false},
		{"no endpoint for one server", "demo", missing, false},
		{"a catalog refusal", "demo", initialize(&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "no MCP server named"}), false},
		{"a server that is not ready", "demo", initialize(&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: notReadyText, Data: json.RawMessage(`{"notReady":true}`)}), true},
		{"a server that is not ready, with more said of it", "demo", initialize(&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: notReadyText, Data: json.RawMessage(`{"since":1,"notReady":true}`)}), true},
		{"a catalog refusal with other data", "demo", initialize(&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "no MCP server named", Data: json.RawMessage(`{"notReady":false}`)}), false},
		{"a catalog refusal with data that is no object", "demo", initialize(&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "no MCP server named", Data: json.RawMessage(`"notReady"`)}), false},
		{"another gateway answer", "", initialize(&jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "internal"}), false},
		{"a cancelled dial", "", context.Canceled, false},
		{"an unknown failure", "", errors.New("something else"), false},
	} {
		if got := dialHeals(tc.server, tc.err); got != tc.heals {
			t.Errorf("%s: dialHeals = %v, want %v", tc.name, got, tc.heals)
		}
	}
	if got := (&handshakeTimeout{limit: 100 * time.Millisecond}).Error(); got != "gateway handshake exceeded 100ms" {
		t.Errorf("handshake timeout reads %q, want the text revive logs", got)
	}
}

// TestGatewayUnreachable pins the sentence of a failed gateway dial. A
// handshake that ran out names the Straza server's address and the next step,
// as the service's sentence for a server it cannot reach does. Without an
// address, and for any other dial error, the sentence stays the dial error.
func TestGatewayUnreachable(t *testing.T) {
	handshake := &handshakeTimeout{limit: 15 * time.Second}
	for _, tc := range []struct {
		name, server string
		err          error
		want         string
	}{
		{"a handshake that ran out", "https://straza.example", handshake,
			gatewayForm + "gateway handshake exceeded 15s with the Straza server at https://straza.example. " +
				"Check that this machine reaches the server, then run `straza doctor`"},
		{"a handshake that ran out, with no address", "", handshake, gatewayForm + "gateway handshake exceeded 15s"},
		{"another dial error", "https://straza.example", errors.New(`calling "initialize": sending "initialize": Forbidden`),
			gatewayForm + `calling "initialize": sending "initialize": Forbidden`},
	} {
		if got := gatewayUnreachable(tc.err, outcomeMCPWaits, tc.server).Error(); got != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.name, got, tc.want)
		}
	}
}

// TestMCPProxyStartWaitsForStraza pins waiting mode: a start whose
// connect step has not connected when the bound passes answers the
// harness with the tools capability, no instructions and no tools. A call
// reads why: the service's own sentence when the dial's answer carries one,
// else go-sdk's text. Once Straza answers, list_changed brings the gateway's
// tools and a call goes through, so a 502 too leaves the bridge waiting. The
// session is started once.
func TestMCPProxyStartWaitsForStraza(t *testing.T) {
	down := func(home string) string { return notRunningSentence(home) + " " + waitsTail }
	busyReason := func(string) string { return busy + " " + waitsTail }
	gatewayReason := func(text string) func(string) string {
		return func(string) string { return gatewayForm + text + " " + waitsTail }
	}
	proxyReason := func(server, text string) func(string) string {
		return gatewayReason(`calling "initialize": sending "initialize": rejected by transport: Post "` + gatewayEndpoint(server) + `": ` + text + ".")
	}
	busyUntil := func(code int) func(<-chan struct{}) answer {
		return func(release <-chan struct{}) answer { return until(release, statusAnswer(code, true, busy)) }
	}
	rejectUntil := func(code int, marked bool) func(<-chan struct{}) answer {
		return func(release <-chan struct{}) answer { return until(release, statusAnswer(code, marked, "")) }
	}
	sayUntil := func(code int, marked bool, sentence string) func(<-chan struct{}) answer {
		return func(release <-chan struct{}) answer { return until(release, statusAnswer(code, marked, sentence)) }
	}
	said := func(sentence string) func(string) string {
		return func(string) string { return "Straza: " + sentence + " " + waitsTail }
	}
	for _, tc := range []struct {
		name   string
		server string
		down   bool // no service listens until the release
		start  func(release <-chan struct{}) answer
		init   func(release <-chan struct{}) answer
		tune   func(p *mcpProxy, release <-chan struct{})
		// reason is the sentence a call reads while the bridge waits, nil
		// before any failure.
		reason func(home string) string
		// tries is the count of session starts that reached the service,
		// -1 when it depends on timing.
		tries int64
	}{
		{name: "the service is not running at start", down: true, reason: down, tries: 1},
		{name: "one server, the service is not running at start", server: "demo", down: true, reason: down, tries: 1},
		{name: "the service is busy (503)", start: busyUntil(http.StatusServiceUnavailable), reason: busyReason, tries: -1},
		{name: "the service is busy (429)", start: busyUntil(http.StatusTooManyRequests), reason: busyReason, tries: -1},
		{name: "the start outlasts the wait bound", start: hang, tries: 1},
		{name: "the dial is rejected (503)", init: rejectUntil(http.StatusServiceUnavailable, false),
			reason: gatewayReason(`calling "initialize": rejected by transport: sending "initialize": Service Unavailable.`), tries: 1},
		{name: "the dial is rejected (500)", init: rejectUntil(http.StatusInternalServerError, false),
			reason: gatewayReason(`calling "initialize": rejected by transport: sending "initialize": Internal Server Error.`), tries: 1},
		{name: "the dial is rejected (504)", init: rejectUntil(http.StatusGatewayTimeout, false),
			reason: gatewayReason(`calling "initialize": rejected by transport: sending "initialize": Gateway Timeout.`), tries: 1},
		{name: "the dial gets the service's 429", init: rejectUntil(http.StatusTooManyRequests, true),
			reason: gatewayReason(`calling "initialize": rejected by transport: sending "initialize": Too Many Requests.`), tries: 1},
		{name: "one server, the dial is rejected (502)", server: "demo", init: rejectUntil(http.StatusBadGateway, false),
			reason: gatewayReason(`calling "initialize": rejected by transport: sending "initialize": Bad Gateway.`), tries: 1},
		{name: "Cloudflare answers the dial for strazad (521)", init: rejectUntil(521, false), reason: proxyReason("", "HTTP 521"), tries: 1},
		{name: "Cloudflare answers the dial for strazad (522)", init: rejectUntil(522, false), reason: proxyReason("", "HTTP 522"), tries: 1},
		{name: "Cloudflare answers the dial for strazad (524)", init: rejectUntil(524, false), reason: proxyReason("", "HTTP 524"), tries: 1},
		{name: "Cloudflare answers the dial for strazad (530)", init: rejectUntil(530, false), reason: proxyReason("", "HTTP 530"), tries: 1},
		{name: "one server, Cloudflare answers the dial for strazad (521)", server: "demo", init: rejectUntil(521, false),
			reason: proxyReason("demo", "HTTP 521"), tries: 1},
		{name: "a network that wants a sign-in answers the dial (511)", init: rejectUntil(http.StatusNetworkAuthenticationRequired, false),
			reason: proxyReason("", "Network Authentication Required"), tries: 1},
		{name: "a proxy answers the dial with 521 and a sentence", init: sayUntil(521, false, "The origin is down."),
			reason: said("The origin is down."), tries: 1},
		{name: "the dial gets the service's 502 and its sentence", init: sayUntil(http.StatusBadGateway, false, serverSilent),
			reason: said(serverSilent), tries: 1},
		{name: "one server, the dial gets the service's 502 and its sentence", server: "demo",
			init: sayUntil(http.StatusBadGateway, false, serverSilent), reason: said(serverSilent), tries: 1},
		{name: "the dial gets the service's 503 and its sentence", init: sayUntil(http.StatusServiceUnavailable, true, serverDown),
			reason: said(serverDown), tries: 1},
		{name: "the dial gets 500 and a sentence", init: sayUntil(http.StatusInternalServerError, false, checkinFailed),
			reason: said(checkinFailed), tries: 1},
		{name: "the dial gets the service's 429 and its sentence", init: sayUntil(http.StatusTooManyRequests, true, busy),
			reason: busyReason, tries: 1},
		{name: "one server that is not ready", server: "demo", tries: 1,
			init: func(release <-chan struct{}) answer {
				return until(release, catalogAnswer(notReadyText, `{"notReady":true}`))
			},
			reason: func(string) string { return notReadyText + " " + waitsTail }},
		{name: "one server that is not ready in a window that goes idle", server: "demo", tries: 1,
			tune: func(p *mcpProxy, _ <-chan struct{}) {
				p.dial = newGatewayDialer(p, fromProcess(bridgeHTTPClient(NewServiceClient(), "claude-code"), "100@1"), gatewayEndpoint(p.server))
			},
			init: func(release <-chan struct{}) answer {
				return until(release, thenIdle(t, catalogAnswer(notReadyText, `{"notReady":true}`)))
			},
			reason: func(string) string { return notReadyText + " " + waitsTail }},
		{name: "the dial outruns its bound", init: hang,
			tune: func(p *mcpProxy, _ <-chan struct{}) { p.redialTimeout = 50 * time.Millisecond },
			reason: gatewayReason("gateway handshake exceeded 50ms with the Straza server at https://straza.example. " +
				"Check that this machine reaches the server, then run `straza doctor`."), tries: 1},
		{name: "the service is out of reach for the dial", reason: down, tries: 1,
			tune: func(p *mcpProxy, release <-chan struct{}) {
				dead, err := os.MkdirTemp("", "straza-dead-")
				if err != nil {
					panic(err)
				}
				gone := newGatewayDialer(p, bridgeHTTPClient(localapi.NewClient(dead), "claude-code"), gatewayEndpoint(p.server))
				live := p.dial
				p.dial = func(ctx context.Context) (*mcp.ClientSession, error) {
					select {
					case <-release:
						_ = os.RemoveAll(dead)
						return live(ctx)
					default:
						return gone(ctx)
					}
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, tc.server))
			release := make(chan struct{})
			if tc.start != nil {
				s.answerStart(tc.start(release))
			}
			if tc.init != nil {
				s.answerInit(tc.init(release))
			}
			if !tc.down {
				s.up(t)
			}
			b := runBridge(t, tc.server, 100*time.Millisecond, func(p *mcpProxy) {
				if tc.tune != nil {
					tc.tune(p, release)
				}
			})
			harness, changed := b.harnessSession(t)
			init := b.initialize(t)
			if raw, sent := init["instructions"]; sent {
				t.Errorf("the waiting answer carries instructions %s, want none", raw)
			}
			if got := string(init["capabilities"]); got != capsFor(tc.server) {
				t.Errorf("capabilities = %s, want %s", got, capsFor(tc.server))
			}
			if names := toolNames(t, b.ctx, harness); len(names) != 0 {
				t.Errorf("tools while waiting = %v, want none", names)
			}
			want := notYet
			if tc.reason != nil {
				waitForReason(t, b.p)
				want = tc.reason(s.home)
			}
			if got := initText(callMessage(t, b.ctx, harness, "show")); got != want {
				t.Errorf("a call while waiting reads:\n%s\nwant:\n%s", got, want)
			}

			close(release)
			if tc.down {
				s.up(t)
			}
			select {
			case <-changed:
			case <-time.After(10 * time.Second):
				t.Fatal("no list_changed after Straza answered")
			}
			if names := toolNames(t, b.ctx, harness); len(names) != 1 || names[0] != "show" {
				t.Errorf("tools after Straza answered = %v, want the gateway's", names)
			}
			callShow(t, b.ctx, harness)
			if n := len(s.started()); n != 1 {
				t.Errorf("session starts the service answered = %d, want 1", n)
			}
			if n := s.startTries.Load(); tc.tries >= 0 && n != tc.tries {
				t.Errorf("session starts tried = %d, want %d", n, tc.tries)
			}
		})
	}
}

// TestMCPProxyStartInsideBound pins that a start which connects inside the
// bound answers the harness at once: the gateway's instructions and the
// tools.
func TestMCPProxyStartInsideBound(t *testing.T) {
	for _, server := range []string{"", "demo"} {
		t.Run("server "+server, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, server))
			s.up(t)
			b := runBridge(t, server, defaultStartWait, nil)
			harness, _ := b.harnessSession(t)
			init := b.initialize(t)
			var text string
			if err := json.Unmarshal(init["instructions"], &text); err != nil || text != gatewayText {
				t.Errorf("instructions = %q (%v), want %q", text, err, gatewayText)
			}
			if got := string(init["capabilities"]); got != capsFor(server) {
				t.Errorf("capabilities = %s, want %s", got, capsFor(server))
			}
			if names := toolNames(t, b.ctx, harness); len(names) != 1 || names[0] != "show" {
				t.Errorf("tools at once = %v, want the gateway's", names)
			}
			if a, i := s.startTries.Load(), s.initTries.Load(); a != 1 || i != 1 {
				t.Errorf("tries = %d starts, %d dials, want one of each", a, i)
			}
		})
	}
}

// TestMCPProxyStartExits pins every failure that does not heal: the bridge
// exits after one try with that failure's sentence, which the client error
// log records as an error.
func TestMCPProxyStartExits(t *testing.T) {
	older := func(t *testing.T) *fakeGateway { return newFakeGateway(t) }
	for _, tc := range []struct {
		name    string
		server  string
		gateway func(*testing.T) *fakeGateway // nil: gatewayFor(server)
		start   answer
		init    answer
		want    string // the whole exit sentence, or its start when prefix is set
		prefix  bool
		is      error // the exit error wraps it
		refusal bool  // the exit error carries the service's refusal
		dials   int64
	}{
		{name: "the start is refused (403)", start: statusAnswer(http.StatusForbidden, false, refusedStart), want: "Straza: " + refusedStart},
		{name: "the start is refused (400)", start: statusAnswer(http.StatusBadRequest, false, refusedStart), want: "Straza: " + refusedStart},
		{name: "the start is refused (401)", start: statusAnswer(http.StatusUnauthorized, false, refusedStart), want: "Straza: " + refusedStart},
		{name: "the start gets 405 and no reason", start: statusAnswer(http.StatusMethodNotAllowed, false, ""),
			want: "Straza: The Straza background service answered HTTP 405 and gave no reason."},
		{name: "the start gets 500", start: statusAnswer(http.StatusInternalServerError, false, busy), want: busy},
		{name: "the start gets 502", start: statusAnswer(http.StatusBadGateway, false, checkinFailed), want: "Straza: " + checkinFailed},
		{name: "the start gets 504", start: statusAnswer(http.StatusGatewayTimeout, false, busy), want: busy},
		{name: "the start's answer does not decode", start: garbled, prefix: true,
			want: "Straza could not read the answer of its background service (read the service's answer to /local/v1/sessions: "},
		{name: "the dial gets 400", init: statusAnswer(http.StatusBadRequest, false, ""), want: plainForm("Bad Request"), dials: 1},
		{name: "the dial gets 401", init: statusAnswer(http.StatusUnauthorized, false, ""), want: plainForm("Unauthorized"), dials: 1},
		{name: "the dial gets 403", init: statusAnswer(http.StatusForbidden, false, ""), want: plainForm("Forbidden"), dials: 1},
		{name: "the dial gets 405", init: statusAnswer(http.StatusMethodNotAllowed, false, ""), want: plainForm("Method Not Allowed"), dials: 1},
		{name: "the dial gets 409", init: statusAnswer(http.StatusConflict, false, ""), want: plainForm("Conflict"), dials: 1},
		{name: "the dial gets 422", init: statusAnswer(http.StatusUnprocessableEntity, false, ""), want: plainForm("Unprocessable Entity"), dials: 1},
		{name: "the dial gets 499 from a proxy", init: statusAnswer(499, false, ""), want: plainForm(""), dials: 1},
		{name: "the dial gets the service's 403 without a sentence", init: statusAnswer(http.StatusForbidden, true, ""),
			want: plainForm("Forbidden"), dials: 1},
		{name: "the dial gets 403 with a sentence but no mark", init: statusAnswer(http.StatusForbidden, false, refusedStart),
			want: plainForm("Forbidden"), dials: 1},
		{name: "the dial gets 501", init: statusAnswer(http.StatusNotImplemented, false, ""), want: plainForm("Not Implemented"), dials: 1},
		{name: "the dial gets 404 on the combined bridge", init: statusAnswer(http.StatusNotFound, false, ""),
			want: gatewayForm, prefix: true, is: mcp.ErrSessionMissing, dials: 1},
		{name: "the dial is refused by the service", init: statusAnswer(http.StatusForbidden, true, refusedStart),
			want: gatewayForm, prefix: true, refusal: true, dials: 1},
		{name: "one server not in the catalog", server: "nope", gateway: func(t *testing.T) *fakeGateway { return gatewayFor(t, "demo") },
			want: `Straza: no MCP server named "nope" is in your catalog.`, prefix: true, dials: 1},
		{name: "one server on an older gateway", server: "demo", gateway: older,
			want: "Straza: the gateway has no endpoint for one server", prefix: true, dials: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw := tc.gateway
			if gw == nil {
				gw = func(t *testing.T) *fakeGateway { return gatewayFor(t, tc.server) }
			}
			s := newStartService(t, gw(t))
			if tc.start != nil {
				s.answerStart(tc.start)
			}
			if tc.init != nil {
				s.answerInit(tc.init)
			}
			s.up(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, st := mcp.NewInMemoryTransports()
			err := runMCPProxy(ctx, "claude-code", tc.server, st)
			if err == nil {
				t.Fatal("the bridge must exit")
			}
			exit := initText(err.Error())
			if tc.prefix && !strings.HasPrefix(exit, tc.want) || !tc.prefix && exit != tc.want {
				t.Errorf("exit error:\n%s\nwant (prefix %v):\n%s", err, tc.prefix, tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("exit error %v does not wrap %v", err, tc.is)
			}
			if tc.refusal && !errors.As(err, new(*localapi.RefusalError)) {
				t.Errorf("exit error %v does not carry the service's refusal", err)
			}
			if a, i := s.startTries.Load(), s.initTries.Load(); a != 1 || i != tc.dials {
				t.Errorf("tries = %d starts, %d dials, want 1 and %d", a, i, tc.dials)
			}
			// The exit's sentence is in the client error log too, as an error.
			store, openErr := OpenStore()
			if openErr != nil {
				t.Fatal(openErr)
			}
			want := ClientError{Kind: "mcp", Harness: "claude-code", Event: "start", Err: err.Error()}
			if errs, _ := ClientErrors(store); len(errs) != 1 || errs[0].Kind != want.Kind || errs[0].Harness != want.Harness ||
				errs[0].Event != want.Event || errs[0].Err != want.Err || errs[0].Note {
				t.Errorf("client error log = %+v, want one record %+v", errs, want)
			}
		})
	}
}

// TestMCPProxyStartExitsWhileWaiting pins that a failure that does not heal
// ends the bridge in waiting mode too, with the same sentence.
func TestMCPProxyStartExitsWhileWaiting(t *testing.T) {
	noServer := `Straza: no MCP server named "demo" is in your catalog. Check the name, or ask an administrator for access to it`
	for _, tc := range []struct {
		name        string
		server      string
		start, init func(flip <-chan struct{}) answer
		want        string
		started     int // session starts the service answered
	}{
		{name: "the access to a server that is not ready is taken away", server: "demo",
			init: func(flip <-chan struct{}) answer {
				return switchAt(flip, catalogAnswer(notReadyText, `{"notReady":true}`), catalogAnswer(noServer+".", ""))
			},
			want:    noServer + `. If the server name "demo" is wrong, fix the argument after mcp in this chat app's MCP configuration, then restart the chat app`,
			started: 1},
		{name: "the start is refused after a busy answer",
			start: func(flip <-chan struct{}) answer {
				return switchAt(flip, statusAnswer(http.StatusServiceUnavailable, true, busy), statusAnswer(http.StatusForbidden, false, refusedStart))
			},
			want: "Straza: " + refusedStart},
		{name: "the dial gets 403 after a rejected one",
			init: func(flip <-chan struct{}) answer {
				return switchAt(flip, statusAnswer(http.StatusServiceUnavailable, false, ""), statusAnswer(http.StatusForbidden, false, ""))
			},
			want: plainForm("Forbidden"), started: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, tc.server))
			flip := make(chan struct{})
			if tc.start != nil {
				s.answerStart(tc.start(flip))
			}
			if tc.init != nil {
				s.answerInit(tc.init(flip))
			}
			s.up(t)
			b := runBridge(t, tc.server, 100*time.Millisecond, nil)
			harness, _ := b.harnessSession(t)
			waitForReason(t, b.p)
			close(flip)
			if err := b.result(); err == nil || initText(err.Error()) != tc.want {
				t.Errorf("exit error:\n%v\nwant:\n%s", err, tc.want)
			}
			ended := make(chan error, 1)
			go func() { ended <- harness.Wait() }()
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				t.Error("the harness's session stayed open after the bridge exited")
			}
			if n := len(s.started()); n != tc.started {
				t.Errorf("session starts the service answered = %d, want %d", n, tc.started)
			}
		})
	}
}

// TestMCPProxyStart502NotRepeated pins that a 502 on the session start ends
// the bridge after one start. The service answers 502 after a start already
// ran: for a check-in that strazad answered with an error after it wrote the
// session, and when the policy step after a start that succeeded failed. A
// second start would start another session.
func TestMCPProxyStart502NotRepeated(t *testing.T) {
	s := newStartService(t, gatewayFor(t, ""))
	inner := s.routes()
	s.answerStart(func(w http.ResponseWriter, r *http.Request) bool {
		inner.ServeHTTP(httptest.NewRecorder(), r) // the start ran: the service holds the session
		return statusAnswer(http.StatusBadGateway, false, checkinFailed)(w, r)
	})
	s.up(t)
	b := runBridge(t, "", 50*time.Millisecond, nil)
	if err := b.result(); err == nil || err.Error() != "Straza: "+checkinFailed {
		t.Errorf("exit error = %v, want the service's sentence", err)
	}
	if n := len(s.started()); n != 1 {
		t.Errorf("the service ran the session start %d times, want 1", n)
	}
}

// TestMCPProxyWaitingAnswers pins that every request that needs the gateway
// session before it exists is answered without a crash and without a dial.
func TestMCPProxyWaitingAnswers(t *testing.T) {
	for _, tc := range []struct {
		name string
		down bool // the service is not running, else the start hangs
	}{
		{name: "before any failure"},
		{name: "after a failure that heals", down: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, "demo"))
			release := make(chan struct{})
			defer close(release)
			if !tc.down {
				s.answerStart(hang(release))
				s.up(t)
			}
			b := runBridge(t, "demo", 100*time.Millisecond, nil)
			harness, _ := b.harnessSession(t)
			want := notYet
			if tc.down {
				waitForReason(t, b.p)
				want = notRunningSentence(s.home) + " " + waitsTail
			}
			for _, name := range []string{"show", "other__tool"} {
				if got := callMessage(t, b.ctx, harness, name); got != want {
					t.Errorf("call %s reads:\n%s\nwant:\n%s", name, got, want)
				}
			}
			if names := toolNames(t, b.ctx, harness); len(names) != 0 {
				t.Errorf("tools = %v, want none", names)
			}
			if res, err := harness.ListResources(b.ctx, nil); err != nil || len(res.Resources) != 0 {
				t.Errorf("resources = %+v, %v, want none", res, err)
			}
			b.p.resync(b.ctx)
			if views, ok := b.p.listAllViews(b.ctx); views != nil || ok {
				t.Errorf("listAllViews = %v, %v, want nothing and not ok", views, ok)
			}
			if tools, ok := b.p.listAllTools(b.ctx); tools != nil || ok {
				t.Errorf("listAllTools = %v, %v, want nothing and not ok", tools, ok)
			}
			_, err := b.p.readView(b.ctx, &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: panelURI}})
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInternalError || rpcErr.Message != want {
				t.Errorf("readView = %#v, want code %d reading %q", err, jsonrpc.CodeInternalError, want)
			}
			if n := b.dials.Load(); n != 0 {
				t.Errorf("dials while waiting = %d, want none", n)
			}
		})
	}
}

// TestMCPProxyStartRunsOnce pins that nothing starts a session again after
// the first start succeeded: a revival dials the gateway only. A revival
// logs no change of instructions either way. In waiting mode the harness got
// none, and the connect logged that once.
func TestMCPProxyStartRunsOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		down   bool
		missed int // lines that say the chat app did not get the instructions
	}{
		{name: "connected inside the bound"},
		{name: "connected after waiting", down: true, missed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, ""))
			if !tc.down {
				s.up(t)
			}
			var mu sync.Mutex
			var changedLines []string
			missed := 0
			wait := defaultStartWait
			if tc.down {
				wait = 100 * time.Millisecond
			}
			b := runBridge(t, "", wait, func(p *mcpProxy) {
				p.logf = func(event, msg string, _ bool) {
					mu.Lock()
					defer mu.Unlock()
					switch {
					case event == "instructions":
						changedLines = append(changedLines, msg)
					case event == "start" && msg == missedInstructions:
						missed++
					}
				}
			})
			harness, changed := b.harnessSession(t)
			if tc.down {
				waitForReason(t, b.p)
				s.up(t)
				select {
				case <-changed:
				case <-time.After(10 * time.Second):
					t.Fatal("no list_changed after Straza answered")
				}
			}
			tries, dials := s.startTries.Load(), b.dials.Load()
			_ = b.p.session().Close()
			callShow(t, b.ctx, harness)
			if n := s.startTries.Load(); n != tries {
				t.Errorf("session starts after the revival = %d, want still %d", n, tries)
			}
			if n := b.dials.Load(); n != dials+1 {
				t.Errorf("dials = %d, want %d: one revival", n, dials+1)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(changedLines) != 0 {
				t.Errorf("a revival with unchanged instructions logged %q", changedLines)
			}
			if missed != tc.missed {
				t.Errorf("lines saying the chat app missed the instructions = %d, want %d", missed, tc.missed)
			}
		})
	}
}

// TestRedialDelayBounds pins the full-jitter backoff for a range of failure
// counts: at least 1ms and below 1ms plus the base doubled per failure after
// the first, capped.
func TestRedialDelayBounds(t *testing.T) {
	p := newMCPProxy(nil)
	for _, tc := range []struct{ base, ceil time.Duration }{
		{0, 0},
		{50 * time.Millisecond, 50 * time.Millisecond},
		{5 * time.Millisecond, 40 * time.Millisecond},
	} {
		p.redialBase, p.redialCap = tc.base, tc.ceil
		base, ceil := tc.base, tc.ceil
		if base == 0 {
			base, ceil = defaultRedialBase, defaultRedialCap
		}
		for fails := 0; fails <= 64; fails++ {
			bound := base
			for i := 1; i < fails && bound < ceil; i++ {
				bound *= 2
			}
			bound = min(bound, ceil)
			for range 50 {
				if d := p.redialDelay(fails); d < time.Millisecond || d >= time.Millisecond+bound {
					t.Fatalf("base %s cap %s: redialDelay(%d) = %s, want in [1ms, %s)", base, ceil, fails, d, time.Millisecond+bound)
				}
			}
		}
	}
}

// TestMCPProxyStartDoesNotSpin pins that a start which keeps failing pauses
// between its tries.
func TestMCPProxyStartDoesNotSpin(t *testing.T) {
	noService(t)
	p := newMCPProxy(nil)
	p.redialBase, p.redialCap = 50*time.Millisecond, 50*time.Millisecond
	var tries atomic.Int64
	start := func(context.Context) (localapi.SessionAnswer, error) {
		tries.Add(1)
		return localapi.SessionAnswer{}, fmt.Errorf("%w: no socket", localapi.ErrUnreachable)
	}
	stop := captureStd(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	r := p.connect(ctx, start)
	stop()
	if !errors.Is(r.err, context.DeadlineExceeded) {
		t.Errorf("connect = %v, want the context's end", r.err)
	}
	if n := tries.Load(); n < 2 || n >= 100 {
		t.Errorf("tries in 200ms = %d, want more than one and under 100", n)
	}
}

// TestMCPProxyWaitingReasonLines pins stderr and the client error log while
// the connect step heals: one line per change of reason, none for a repeated
// one, and nothing on stdout. The log marks each waiting line as no error.
// The failure that ends the step goes to the log as an error, and stderr gets
// nothing for it here, because the command prints the error it ends with.
func TestMCPProxyWaitingReasonLines(t *testing.T) {
	home := noService(t)
	unreachable := fmt.Errorf("%w: no socket", localapi.ErrUnreachable)
	busyErr := &localapi.RefusalError{Status: http.StatusServiceUnavailable, Msg: busy}
	seq := []error{unreachable, unreachable, unreachable, busyErr, busyErr, unreachable,
		&localapi.RefusalError{Status: http.StatusForbidden, Msg: refusedStart}}
	p := newMCPProxy(nil)
	p.redialBase, p.redialCap = time.Millisecond, time.Millisecond
	var logged []string
	p.logf = func(event, msg string, note bool) { logged = append(logged, logLine(event, msg, note)) }
	n := 0
	start := func(context.Context) (localapi.SessionAnswer, error) {
		err := seq[n]
		n++
		return localapi.SessionAnswer{}, err
	}
	stop := captureStd(t)
	r := p.connect(context.Background(), start)
	stdout, stderr := stop()
	if r.err == nil || r.err.Error() != "Straza: "+refusedStart {
		t.Errorf("connect = %v, want the refusal's sentence", r.err)
	}
	down := notRunningSentence(home) + " " + waitsTail
	lines := []string{down, busy + " " + waitsTail, down}
	if want := strings.Join(lines, "\n") + "\n"; stderr != want {
		t.Errorf("stderr:\n%s\nwant:\n%s", stderr, want)
	}
	want := []string{logLine("start", lines[0], true), logLine("start", lines[1], true), logLine("start", lines[2], true),
		logLine("start", "Straza: "+refusedStart, false)}
	if !slices.Equal(logged, want) {
		t.Errorf("client error log:\n%q\nwant:\n%q", logged, want)
	}
	if stdout != "" {
		t.Errorf("stdout carries %q, want nothing", stdout)
	}
}

// TestMCPProxyConnectedLine pins the client error log's last word on the
// start: once the bridge connected after it printed a waiting line, one line
// says so, and stderr gets nothing for it. A bridge that printed nothing
// logs nothing. Every one of these lines is marked as no error.
func TestMCPProxyConnectedLine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		down    bool          // no service listens until the test starts it
		wait    time.Duration // the wait bound
		waiting bool          // the harness is answered in waiting mode
	}{
		{name: "connected at once", wait: defaultStartWait},
		{name: "connected inside the bound after a waiting line", down: true, wait: defaultStartWait},
		{name: "connected in waiting mode after a waiting line", down: true, wait: 100 * time.Millisecond, waiting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, ""))
			if !tc.down {
				s.up(t)
			}
			stop := captureStd(t)
			var mu sync.Mutex
			var logged []string
			b := runBridge(t, "", tc.wait, func(p *mcpProxy) {
				p.logf = func(event, msg string, note bool) {
					mu.Lock()
					defer mu.Unlock()
					logged = append(logged, logLine(event, msg, note))
				}
			})
			if tc.down {
				waitForReason(t, b.p)
			}
			var harness *mcp.ClientSession
			if tc.waiting {
				// The harness is answered at the bound, before the service is up.
				var changed <-chan struct{}
				harness, changed = b.harnessSession(t)
				s.up(t)
				select {
				case <-changed:
				case <-time.After(10 * time.Second):
					t.Fatal("no list_changed after Straza answered")
				}
			} else {
				if tc.down {
					s.up(t)
				}
				harness, _ = b.harnessSession(t)
			}
			callShow(t, b.ctx, harness)
			down := notRunningSentence(s.home) + " " + waitsTail
			var want []string
			if tc.down {
				want = []string{logLine("start", down, true), logLine("start", connectedLine, true)}
				if tc.waiting {
					want = []string{logLine("start", down, true), logLine("start", missedInstructions, true),
						logLine("start", connectedLine, true)}
				}
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				mu.Lock()
				got := slices.Clone(logged)
				mu.Unlock()
				if slices.Equal(got, want) || time.Now().After(deadline) {
					if !slices.Equal(got, want) {
						t.Errorf("client error log:\n%q\nwant:\n%q", got, want)
					}
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			wantErr := ""
			if tc.down {
				wantErr = down + "\n"
			}
			if _, stderr := stop(); stderr != wantErr {
				t.Errorf("stderr:\n%s\nwant:\n%s", stderr, wantErr)
			}
		})
	}
}

// TestMCPProxyHarnessLeftLine pins the client error log's last word on a
// bridge whose harness closed it while it waited: one line, marked as no
// error, says so. A harness that closes the bridge after it connected, and
// a bridge whose own context ends while it waits, log no such line.
func TestMCPProxyHarnessLeftLine(t *testing.T) {
	const harnessClosed = "straza mcp ended while it waited for the Straza server, because the harness closed it."
	for _, tc := range []struct {
		name      string
		connected bool // Straza answers before the harness leaves
		ctxEnds   bool // the bridge's own context ends, and the harness stays
		last      []string
	}{
		{name: "the harness closed the bridge while it waited", last: []string{logLine("start", harnessClosed, true)}},
		{name: "the harness closed the bridge after it connected", connected: true,
			last: []string{logLine("start", missedInstructions, true), logLine("start", connectedLine, true)}},
		{name: "the bridge's context ended while it waited", ctxEnds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, ""))
			stop := captureStd(t)
			var mu sync.Mutex
			var logged []string
			b := runBridge(t, "", 100*time.Millisecond, func(p *mcpProxy) {
				p.logf = func(event, msg string, note bool) {
					mu.Lock()
					defer mu.Unlock()
					logged = append(logged, logLine(event, msg, note))
				}
			})
			harness, changed := b.harnessSession(t)
			waitForReason(t, b.p)
			if tc.connected {
				s.up(t)
				select {
				case <-changed:
				case <-time.After(10 * time.Second):
					t.Fatal("no list_changed after Straza answered")
				}
			}
			if tc.ctxEnds {
				b.cancel()
			} else {
				_ = harness.Close()
			}
			_ = b.result()
			stop()
			mu.Lock()
			defer mu.Unlock()
			want := append([]string{logLine("start", notRunningSentence(s.home)+" "+waitsTail, true)}, tc.last...)
			if !slices.Equal(logged, want) {
				t.Errorf("client error log:\n%q\nwant:\n%q", logged, want)
			}
		})
	}
}

// TestMCPProxyWaitingStdoutPurity pins that in waiting mode the harness
// reads only JSON-RPC frames and stdout gets nothing, while stderr gets the
// waiting reason once.
func TestMCPProxyWaitingStdoutPurity(t *testing.T) {
	s := newStartService(t, gatewayFor(t, ""))
	stop := captureStd(t)
	b := runBridge(t, "", 100*time.Millisecond, nil)
	harness, changed := b.harnessSession(t)
	waitForReason(t, b.p)
	toolNames(t, b.ctx, harness)
	callMessage(t, b.ctx, harness, "show")
	s.up(t)
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("no list_changed after Straza answered")
	}
	callShow(t, b.ctx, harness)
	_ = harness.Close()
	if err := b.result(); err != nil {
		t.Errorf("the bridge ended with %v after the harness left", err)
	}
	stdout, stderr := stop()

	frames := 0
	for _, line := range strings.Split(strings.TrimSpace(b.wire.String()), "\n") {
		var frame struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil || frame.JSONRPC != "2.0" {
			t.Fatalf("non-JSON-RPC bytes reached the harness: %q (%v)", line, err)
		}
		frames++
	}
	if frames < 5 {
		t.Errorf("only %d frames on the wire", frames)
	}
	if stdout != "" {
		t.Errorf("stdout carries %q, want nothing", stdout)
	}
	if want := notRunningSentence(s.home) + " " + waitsTail + "\n"; stderr != want {
		t.Errorf("stderr:\n%s\nwant:\n%s", stderr, want)
	}
}

// TestMCPProxyAbandonedDialsEnd pins that a dial the bridge stops waiting for
// is ended, not only reaped: its requests to the service close, whether the
// handshake outran its bound in the connect step or the caller stopped
// waiting. A gateway that answers nothing gave out no session id, so go-sdk
// sends it no DELETE to close a session. That gateway answers go-sdk's cancel
// notice, which go-sdk bounds itself at a fixed 5s, so the row runs fast.
func TestMCPProxyAbandonedDialsEnd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller bool // the caller stops waiting, else the bound passes in the connect step
		wedged bool // every request but the cancel notice hangs, not only initialize
	}{
		{name: "the handshake outran its bound"},
		{name: "the caller stopped waiting", caller: true},
		{name: "the gateway answers nothing", wedged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, ""))
			release, settled := make(chan struct{}), make(chan struct{})
			defer close(release)
			var open, deletes atomic.Int64
			held := func(w http.ResponseWriter, r *http.Request) bool {
				select {
				case <-settled: // no new request hangs, so only abandoned ones stay open
					return statusAnswer(http.StatusServiceUnavailable, false, "")(w, r)
				default:
				}
				open.Add(1)
				defer open.Add(-1)
				if r.Method == http.MethodDelete {
					deletes.Add(1)
				}
				return hang(release)(w, r)
			}
			if tc.wedged {
				s.mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					var req rpcRequest
					if json.Unmarshal(body, &req) == nil && req.Method == "notifications/cancelled" {
						w.WriteHeader(http.StatusAccepted)
						return
					}
					held(w, r)
				})
			} else {
				s.answerInit(held)
			}
			if tc.caller {
				s.answerStart(hang(release)) // the connect step dials nothing
			}
			s.up(t)
			b := runBridge(t, "", defaultStartWait, func(p *mcpProxy) {
				if !tc.caller {
					p.redialTimeout = 20 * time.Millisecond
				}
				boundDeletes(p, 100*time.Millisecond)
			})
			if tc.caller {
				ctx, cancel := context.WithTimeout(b.ctx, 20*time.Millisecond)
				_, err := b.p.dialBounded(ctx)
				cancel()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("dialBounded = %v, want the caller's end", err)
				}
			} else {
				waitForReason(t, b.p)
				time.Sleep(300 * time.Millisecond)
			}
			tries := s.initTries.Load()
			close(settled)
			deadline := time.Now().Add(5 * time.Second)
			for open.Load() != 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if n := open.Load(); n != 0 {
				t.Errorf("%d requests of %d gateway handshakes stay open at the service after the bridge gave up on them", n, tries)
			}
			if n := deletes.Load(); n != 0 {
				t.Errorf("%d session closes reached the gateway, which gave out no session id", n)
			}
		})
	}
}

// boundDeletes rewires p's dialer the way runMCPProxy wires it, with bound
// as the bound of go-sdk's session close.
func boundDeletes(p *mcpProxy, bound time.Duration) {
	c := bridgeHTTPClient(NewServiceClient(), "claude-code")
	nt := c.Transport.(postedTransport).base.(notSentTransport)
	nt.deleteBound = bound
	c.Transport = postedTransport{base: nt}
	p.dial = newGatewayDialer(p, c, gatewayEndpoint(p.server))
}

// TestMCPProxyDeleteBoundOnly pins that the bound of the session close cuts
// nothing else: a call that takes longer than the bound gets its answer, and
// the gateway's notice stream outlives it.
func TestMCPProxyDeleteBoundOnly(t *testing.T) {
	const bound = 100 * time.Millisecond
	up := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1.0.0"}, nil)
	up.AddTool(&mcp.Tool{Name: "slow", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			time.Sleep(3 * bound)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow answered"}}}, nil
		})
	s := newStartService(t, combinedGateway(t, func() *mcp.Server { return up }))
	s.up(t)
	b := runBridge(t, "", defaultStartWait, func(p *mcpProxy) { boundDeletes(p, bound) })
	harness, changed := b.harnessSession(t)
	out, err := harness.CallTool(b.ctx, &mcp.CallToolParams{Name: "slow", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("a call longer than the bound: %v", err)
	}
	if txt := out.Content[0].(*mcp.TextContent).Text; txt != "slow answered" {
		t.Errorf("result = %q, want the gateway's", txt)
	}
	time.Sleep(3 * bound)
	up.AddTool(&mcp.Tool{Name: "late", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("the gateway's list_changed did not arrive after the bound passed")
	}
	if names := toolNames(t, b.ctx, harness); !slices.Contains(names, "late") {
		t.Errorf("tools = %v, want the gateway's new tool", names)
	}
}

// TestMCPProxyStartClearsReason pins that the waiting reason ends when the
// session start succeeds. A call during the dial that follows reads that the
// session has not connected yet, not the start's old failure, and stderr
// gets no line for the change.
func TestMCPProxyStartClearsReason(t *testing.T) {
	s := newStartService(t, gatewayFor(t, ""))
	startOK, dialOK := make(chan struct{}), make(chan struct{})
	s.answerStart(until(startOK, statusAnswer(http.StatusServiceUnavailable, true, busy)))
	s.answerInit(hang(dialOK))
	s.up(t)
	stop := captureStd(t)
	b := runBridge(t, "", 100*time.Millisecond, nil)
	harness, changed := b.harnessSession(t)
	waitForReason(t, b.p)
	if got, want := callMessage(t, b.ctx, harness, "show"), busy+" "+waitsTail; got != want {
		t.Errorf("a call while the start fails reads:\n%s\nwant:\n%s", got, want)
	}
	close(startOK)
	deadline := time.Now().Add(10 * time.Second)
	for s.initTries.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := callMessage(t, b.ctx, harness, "show"); got != notYet {
		t.Errorf("a call during the dial after the start reads:\n%s\nwant:\n%s", got, notYet)
	}
	close(dialOK)
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("no list_changed after Straza answered")
	}
	callShow(t, b.ctx, harness)
	if _, stderr := stop(); stderr != busy+" "+waitsTail+"\n" {
		t.Errorf("stderr:\n%s\nwant the busy line once", stderr)
	}
}

// memorySession is a gateway session over in-memory pipes whose initialize
// answer carries text as its instructions.
func memorySession(t *testing.T, ctx context.Context, text string) *mcp.ClientSession {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "test"}, &mcp.ServerOptions{Instructions: text})
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "straza-mcp", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// TestMCPProxyAdoptInstructions pins what the client error log says about
// instructions after waiting mode, where the harness got none: one line at
// the connect when the gateway has instructions, and no line from a
// revival, whatever the revived session carries.
func TestMCPProxyAdoptInstructions(t *testing.T) {
	for _, tc := range []struct {
		name, adopted, revived string
		logged                 []string
	}{
		{"the gateway has instructions", gatewayText, gatewayText, []string{"start: " + missedInstructions}},
		{"the revived session carries other instructions", gatewayText, "Call repo_list first.", []string{"start: " + missedInstructions}},
		{"the gateway has none", "", "", nil},
		{"the gateway has some only after a revival", "", gatewayText, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p := newMCPProxy(nil)
			p.ctx = ctx
			var mu sync.Mutex
			var logged []string
			p.logf = func(event, msg string, _ bool) {
				mu.Lock()
				defer mu.Unlock()
				if event != "redial" {
					logged = append(logged, event+": "+msg)
				}
			}
			boot := memorySession(t, ctx, tc.adopted)
			p.adopt(boot)
			p.dial = func(context.Context) (*mcp.ClientSession, error) { return memorySession(t, ctx, tc.revived), nil }
			if _, err := p.revive(ctx, boot); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(logged, tc.logged) {
				t.Errorf("logged %q, want %q", logged, tc.logged)
			}
		})
	}
}
