package agentguard

// Gateway-session revival tests. Without revival, an 8h-idle claude-code
// session fails every straza call with a closed connection until the
// harness restarts. The latch is simulated by closing the proxy's live session:
// the go-sdk client refuses every subsequent send exactly like one whose
// standalone SSE stream exhausted reconnection, same closing state and same
// error spelling, without waiting out the sdk's real retry schedule.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/trace"
)

// countDials wraps p.dial to count revival attempts (boot already happened
// in buildProxy, so the counter sees revivals only).
func countDials(p *mcpProxy) *atomic.Int64 {
	var n atomic.Int64
	base := p.dial
	p.dial = func(ctx context.Context) (*mcp.ClientSession, error) {
		n.Add(1)
		return base(ctx)
	}
	return &n
}

func echoCall(ctx context.Context, harness *mcp.ClientSession, text string) (string, error) {
	out, err := harness.CallTool(ctx, &mcp.CallToolParams{
		Name: "everything__echo", Arguments: map[string]any{"text": text}})
	if err != nil {
		return "", err
	}
	return out.Content[0].(*mcp.TextContent).Text, nil
}

func TestMCPProxyRevivesLatchedSession(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	ctx, p, harness := buildProxy(t, g, store)
	p.jitterMax = 0 // revive arms a scheduled resync; fire it immediately
	dials := countDials(p)

	dead := p.session()
	_ = dead.Close()

	// Classification pin against the REAL closed client: the pre-send
	// refusal must read as session-dead, and the bridge's transport must not
	// have marked the call as sent.
	sendCtx, posted := markingPosted(ctx)
	_, derr := dead.CallTool(sendCtx, &mcp.CallToolParams{
		Name: "everything__echo", Arguments: map[string]any{"text": "x"}})
	if derr == nil || !sessionDeadErr(derr, posted) || posted.Load() {
		t.Fatalf("closed-client error classification broke: err=%v dead=%v posted=%v",
			derr, sessionDeadErr(derr, posted), posted.Load())
	}

	// The harness call must heal transparently: revive once, replay once.
	txt, err := echoCall(ctx, harness, "revive me")
	if err != nil {
		t.Fatalf("call through latched session must transparently heal, got: %v", err)
	}
	if txt != "gateway: revive me" {
		t.Errorf("healed call result = %q", txt)
	}
	if n := dials.Load(); n != 1 {
		t.Errorf("revival dials = %d, want exactly 1", n)
	}
	if p.session() == dead {
		t.Error("proxy still holds the corpse")
	}
}

func TestMCPProxyRevivalSingleFlight(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	ctx, p, harness := buildProxy(t, g, store)
	p.jitterMax = 0 // revive arms a scheduled resync; fire it immediately
	dials := countDials(p)
	_ = p.session().Close()

	const callers = 8
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = echoCall(ctx, harness, "concurrent")
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("caller %d failed through revival: %v", i, err)
		}
	}
	if n := dials.Load(); n != 1 {
		t.Errorf("concurrent revival dials = %d, want exactly 1 (single-flight)", n)
	}
}

func TestMCPProxyRevivalFailureBacksOffThenRecovers(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	ctx, p, harness := buildProxy(t, g, store)
	p.jitterMax = 0 // revive arms a scheduled resync; fire it immediately
	orig := p.dial
	var attempts atomic.Int64
	p.dial = func(context.Context) (*mcp.ClientSession, error) {
		attempts.Add(1)
		return nil, errors.New("dial refused (test)")
	}
	_ = p.session().Close()

	// First call: revival attempted, fails; the error names both halves.
	_, err := echoCall(ctx, harness, "x")
	if err == nil {
		t.Fatal("call must fail while the gateway is unreachable")
	}
	if !strings.Contains(err.Error(), "Straza:") || !strings.Contains(err.Error(), "reconnect") {
		t.Errorf("failure must carry the prefix and name the reconnect attempt: %v", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Fatalf("revival attempts = %d, want 1", n)
	}

	// Immediate second call: the backoff gate refuses fast, no dial storm.
	_, err = echoCall(ctx, harness, "y")
	if err == nil || !strings.Contains(err.Error(), "backing off") {
		t.Errorf("second call must hit the backoff gate: %v", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Errorf("backoff window dialed anyway: attempts = %d", n)
	}

	// Gateway back + gate cleared: the next call heals. No latch is ever
	// permanent.
	p.dial = orig
	p.csMu.Lock()
	p.redialNext = time.Time{}
	p.csMu.Unlock()
	txt, err := echoCall(ctx, harness, "healed")
	if err != nil || txt != "gateway: healed" {
		t.Fatalf("post-recovery call = %q, %v", txt, err)
	}
}

// newKillerGateway is a real sdk-served gateway whose mux kills the TCP
// connection on every tools/call for "everything__boom" AFTER receiving the
// request. That is the indeterminate class: sent, possibly executed, never
// answered.
func newKillerGateway(t *testing.T) (*fakeGateway, *atomic.Int64) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "everything__echo", Description: "echo"},
		func(_ context.Context, _ *mcp.CallToolRequest, a echoArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "gateway: " + a.Text}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "everything__boom", Description: "dies mid-flight"},
		func(_ context.Context, _ *mcp.CallToolRequest, a echoArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "boom ran"}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var boomReceived atomic.Int64
	g := &fakeGateway{token: "ses-token-1", mcpSrv: srv}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkin", g.handleCheckin)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		want := "Bearer " + g.token
		g.mu.Unlock()
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			var req struct {
				Method string `json:"method"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			if json.Unmarshal(body, &req) == nil && req.Method == "tools/call" &&
				req.Params.Name == "everything__boom" {
				boomReceived.Add(1)
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Error("test server must support hijack")
					return
				}
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close() // request received, connection torn down, no answer
				}
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		handler.ServeHTTP(w, r)
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g, &boomReceived
}

func TestMCPProxyMidflightErrorNeverReplays(t *testing.T) {
	g, boomReceived := newKillerGateway(t)
	store := proxyTestStore(t, g)
	ctx, p, harness := buildProxy(t, g, store)
	dials := countDials(p)

	// The killed call errors and is NOT replayed: the gateway may have
	// executed it, and plumbing never replays a possibly-executed governed
	// call. This is the safety pin of revival.
	_, err := harness.CallTool(ctx, &mcp.CallToolParams{
		Name: "everything__boom", Arguments: map[string]any{"text": "x"}})
	if err == nil {
		t.Fatal("killed call must surface an error")
	}
	if n := boomReceived.Load(); n != 1 {
		t.Fatalf("gateway received the killed call %d times, want exactly 1 (no replay)", n)
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("indeterminate error must not revive (dials = %d): the session is not proven dead", n)
	}

	// One failed POST does not kill the client: the next call rides the
	// SAME session.
	txt, err := echoCall(ctx, harness, "still alive")
	if err != nil || txt != "gateway: still alive" {
		t.Fatalf("session must survive a mid-flight failure: %q, %v", txt, err)
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("healthy session was revived anyway (dials = %d)", n)
	}
}

// newAnsweringGateway is a real sdk-served gateway that counts every
// tools/call for "everything__write" it receives. When code is not 0, it
// answers that call with the JSON-RPC error code and message instead of
// running it. The call has then reached the gateway, so it may have run.
func newAnsweringGateway(t *testing.T, code int, message string) (*fakeGateway, *atomic.Int64) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1.0.0"}, nil)
	type writeArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "everything__write", Description: "a write that is not idempotent"},
		func(_ context.Context, _ *mcp.CallToolRequest, a writeArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "wrote " + a.Text}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var received atomic.Int64
	g := &fakeGateway{token: "ses-token-1", mcpSrv: srv}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkin", g.handleCheckin)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		want := "Bearer " + g.token
		g.mu.Unlock()
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			if json.Unmarshal(body, &req) == nil && req.Method == "tools/call" &&
				req.Params.Name == "everything__write" {
				received.Add(1)
				if code != 0 {
					writeRPC(w, req.ID, map[string]any{"error": map[string]any{"code": code, "message": message}})
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		handler.ServeHTTP(w, r)
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g, &received
}

// TestMCPProxyReconnectAnswer pins what the agent reads when the gateway
// session dies under a call, and that no call that may have run is sent
// twice. A call that may have reached the gateway is never sent again, and
// the agent reads that its outcome is unknown. Only a call that provably
// never left the bridge is sent once more. An error the gateway answered
// passes through without a reconnect, whatever its text says.
func TestMCPProxyReconnectAnswer(t *testing.T) {
	const (
		lost    = "The gateway session was lost while this call was in flight. "
		unknown = "The call may or may not have run. " +
			"Check whether its effect happened, or ask the user, before you send the call again"
		notRun = "The call did not run, because the gateway could not be reached. " +
			"Send it again once the gateway answers, and run `straza doctor` if it stays out of reach"
		// closing is the answer the sdk's server gives a call that arrives
		// while it shuts down. The bridge's client reads it as a dead session.
		closing = "server is closing"
		// relayed is strazad's answer when its own client to the upstream
		// server is latched closed. It passes the upstream failure through
		// word for word, so the text names the sdk's latched spelling.
		relayed = `upstream call failed: connection closed: calling "tools/call": client is closing`
	)
	cases := []struct {
		name string
		// code and message make the gateway answer the call with that
		// JSON-RPC error. A zero code runs the call.
		code    int
		message string
		// latch closes the live session first, so the call never leaves.
		latch bool
		// dialFails refuses the reconnect dial, and backoff arms the gate
		// that refuses a reconnect after a failed one without dialing.
		dialFails, backoff bool
		// wantEnd is how the agent's error text ends, empty when the call
		// succeeds, and wantCode is the error's JSON-RPC code.
		wantEnd  string
		wantCode int64
		// wantReceived is how often the gateway received the call, and
		// wantDials how often the bridge dialed a new session.
		wantReceived, wantDials int64
	}{
		{name: "call in flight when the session dies is not sent again",
			code: -32004, message: closing,
			wantEnd:      ". " + lost + "Straza reconnected the session but did not send the call again. " + unknown,
			wantReceived: 1, wantDials: 1},
		{name: "call that never left the bridge is sent once on the new session",
			latch: true, wantReceived: 1, wantDials: 1},
		{name: "call in flight with a failed reconnect has an unknown outcome",
			code: -32004, message: closing, dialFails: true,
			wantEnd:      "; gateway reconnect also failed: dial refused (test). " + lost + unknown,
			wantReceived: 1, wantDials: 1},
		{name: "call in flight while the reconnect backs off has an unknown outcome",
			code: -32004, message: closing, backoff: true,
			wantEnd:      "; gateway reconnect also failed: gateway reconnect backing off after 1 failed attempts. " + lost + unknown,
			wantReceived: 1, wantDials: 0},
		{name: "call that never left the bridge with a failed reconnect did not run",
			latch: true, dialFails: true,
			wantEnd:  "; gateway reconnect also failed: dial refused (test). " + notRun,
			wantCode: sdkCodeRejected, wantReceived: 0, wantDials: 1},
		{name: "call that never left the bridge while the reconnect backs off did not run",
			latch: true, backoff: true,
			wantEnd:  "; gateway reconnect also failed: gateway reconnect backing off after 1 failed attempts. " + notRun,
			wantCode: sdkCodeRejected, wantReceived: 0, wantDials: 0},
		{name: "gateway answer that names a closing client passes through",
			code: -32000, message: relayed,
			wantEnd: relayed, wantCode: -32000, wantReceived: 1, wantDials: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, received := newAnsweringGateway(t, tc.code, tc.message)
			store := proxyTestStore(t, g)
			ctx, p, harness := buildProxy(t, g, store)
			p.jitterMax = 0 // a revive arms a resync, and this fires it at once
			if tc.dialFails {
				p.dial = func(context.Context) (*mcp.ClientSession, error) {
					return nil, errors.New("dial refused (test)")
				}
			}
			if tc.backoff {
				p.csMu.Lock()
				p.redialFails, p.redialNext = 1, time.Now().Add(time.Hour)
				p.csMu.Unlock()
			}
			dials := countDials(p)
			if tc.latch {
				_ = p.session().Close()
			}

			out, err := harness.CallTool(ctx, &mcp.CallToolParams{
				Name: "everything__write", Arguments: map[string]any{"text": "row"}})
			if n := received.Load(); n != tc.wantReceived {
				t.Errorf("gateway received the call %d times, want %d", n, tc.wantReceived)
			}
			if n := dials.Load(); n != tc.wantDials {
				t.Errorf("reconnect dials = %d, want %d", n, tc.wantDials)
			}
			if tc.wantEnd == "" {
				if err != nil {
					t.Fatalf("call must succeed, got: %v", err)
				}
				if txt := out.Content[0].(*mcp.TextContent).Text; txt != "wrote row" {
					t.Errorf("result = %q, want the gateway's answer", txt)
				}
				return
			}
			// The bridge answers with a JSON-RPC error. Its own text starts
			// "Straza: gateway call failed:", and its code is -32005 for a
			// call that did not run and 0 otherwise. The gateway's own
			// answer passes as the gateway wrote it, code and all.
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) {
				t.Fatalf("the bridge must answer with a JSON-RPC error, got: %v", err)
			}
			msg := rpcErr.Message
			own := tc.wantCode == 0 || tc.wantCode == sdkCodeRejected
			relayed := !own && msg == tc.wantEnd
			bridged := own && strings.HasPrefix(msg, "Straza: gateway call failed: ") && strings.HasSuffix(msg, tc.wantEnd)
			if rpcErr.Code != tc.wantCode || !relayed && !bridged {
				t.Errorf("error code %d, text:\n%s\nwant code %d and the text, or the Straza prefix and the ending:\n%s",
					rpcErr.Code, msg, tc.wantCode, tc.wantEnd)
			}
			if strings.Contains(msg, "retry the call") {
				t.Errorf("the agent must not be told to retry a call that may have run: %s", msg)
			}
			if (tc.dialFails || tc.backoff) && strings.Contains(msg, "reconnected") {
				t.Errorf("a failed reconnect must not be called a reconnect: %s", msg)
			}
		})
	}
}

// scriptedAnswer writes one answer of newScriptedGateway to r.
type scriptedAnswer func(w http.ResponseWriter, r *http.Request)

// gatewayRefusal answers with status and sentence as the refusal's body, an
// empty body when sentence is empty. marked adds the service's not-sent
// mark, the way the service marks a refusal of its own.
func gatewayRefusal(status int, sentence string, marked bool) scriptedAnswer {
	return func(w http.ResponseWriter, _ *http.Request) {
		if marked {
			w.Header().Set(localapi.HeaderNotSent, "1")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if sentence != "" {
			_ = json.NewEncoder(w).Encode(localapi.Refusal{Error: sentence})
		}
	}
}

// afterRenewal is answer with the service's mark that it renewed the session
// for the request and that the gateway refused the new token too.
func afterRenewal(answer scriptedAnswer) scriptedAnswer {
	return withMark(localapi.HeaderRenewed, localapi.RenewedRefused, answer)
}

// beforeRenewal is answer with the service's mark that it renewed the session
// for a request that was too large to be sent again.
func beforeRenewal(answer scriptedAnswer) scriptedAnswer {
	return withMark(localapi.HeaderRenewed, localapi.RenewedSince, answer)
}

// withMark is answer with the header name set to value.
func withMark(name, value string, answer scriptedAnswer) scriptedAnswer {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(name, value)
		answer(w, r)
	}
}

// holdCall answers nothing until the bridge gives up on the request.
func holdCall(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

// newScriptedGateway is a real sdk-served gateway that counts every
// tools/call for "everything__write" it receives. It answers the n-th one
// with calls[n-1] and runs every call past the end of calls. It answers the
// n-th notifications/cancelled with notices[n-1], and serves every notice
// past the end of notices.
func newScriptedGateway(t *testing.T, calls, notices []scriptedAnswer) (*fakeGateway, *atomic.Int64) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1.0.0"}, nil)
	type writeArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "everything__write", Description: "a write that is not idempotent"},
		func(_ context.Context, _ *mcp.CallToolRequest, a writeArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "wrote " + a.Text}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var received, noticed atomic.Int64
	g := &fakeGateway{token: "ses-token-1", mcpSrv: srv}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkin", g.handleCheckin)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
			var req struct {
				Method string `json:"method"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.Unmarshal(body, &req)
			switch {
			case req.Method == "tools/call" && req.Params.Name == "everything__write":
				if n := received.Add(1); n <= int64(len(calls)) {
					calls[n-1](w, r)
					return
				}
			case req.Method == "notifications/cancelled":
				if n := noticed.Add(1); n <= int64(len(notices)) {
					notices[n-1](w, r)
					return
				}
			}
		}
		handler.ServeHTTP(w, r)
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g, &received
}

// TestMCPProxyResendsAfterStateExpired pins what the bridge does with the
// gateway's 401 "session state expired", which the gateway answers before
// any upstream call runs and the service passes on after its own renewal.
// The bridge sends the call once more on the same gateway session, and the
// agent reads the refusal only when that send is refused too. It reads the
// bridge's sentence where the service marked that it renewed the session, and
// the gateway's where nothing says so. No other
// answer is sent again, and the resend's own answer words its outcome. No
// 401 or 403 makes the bridge dial a new session. The gateway counts each
// call it receives, so a resend that did not happen or happened twice fails,
// and the next call must reach the gateway and succeed.
func TestMCPProxyResendsAfterStateExpired(t *testing.T) {
	const (
		revoked = "Straza: this session was revoked. Start a new session"
		failed  = "Straza: internal error"
		renewed = "Straza: the server did not accept this session, although the client renewed it once. The call did not run. " +
			"Try again in a minute. If it keeps failing, ask your administrator to run straza doctor on this machine."
		unknown = ". The gateway's answer to this call did not arrive. The call may or may not have run. " +
			"Check whether its effect happened, or ask the user, before you send the call again"
	)
	expired := gatewayRefusal(http.StatusUnauthorized, SessionStateExpired, false)
	// timedOut is an ingress's 504 whose body is no refusal.
	timedOut := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = io.WriteString(w, "<html><body>504 Gateway Time-out</body></html>")
	}
	// broken is an answer that breaks after its headers, as when the
	// gateway ran the call and its answer was lost.
	broken := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0",`)
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	rows := []struct {
		name    string
		calls   []scriptedAnswer // the gateway's answer to each call it receives, then it runs them
		notices []scriptedAnswer // the gateway's answer to each cancel notice it receives
		latch   bool             // the live gateway session is closed first
		// cancel ends the first call from the agent's side once the gateway
		// received it.
		cancel bool
		// dialFails refuses every dial of a new gateway session for the
		// first call. The next call dials through.
		dialFails bool
		// want is what the agent reads on the first call, empty when it
		// succeeds: the whole message when whole is set, else the end of the
		// bridge's own text. code is the error's JSON-RPC code.
		want  string
		whole bool
		code  int64
		// received and dials count the calls the gateway received and the
		// new gateway sessions the bridge dialed after the first call, and
		// thenReceived and thenDials after the next call.
		received, dials, thenReceived, thenDials int64
	}{
		{name: "a 401 state expired once is sent again on the same session",
			calls:    []scriptedAnswer{expired},
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a 401 state expired on the call and on its resend reaches the agent once",
			calls: []scriptedAnswer{expired, expired}, want: SessionStateExpired, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a 401 state expired on the call and on its resend, each after a renewal",
			calls: []scriptedAnswer{afterRenewal(expired), afterRenewal(expired)}, want: renewed, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a 401 state expired whose renewal failed only on the resend",
			calls: []scriptedAnswer{afterRenewal(expired), expired}, want: renewed, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a large call refused twice, each time renewed after it",
			calls: []scriptedAnswer{beforeRenewal(expired), beforeRenewal(expired)}, want: renewed, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a large call refused twice, whose second renewal failed",
			calls: []scriptedAnswer{beforeRenewal(expired), expired}, want: renewed, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a large call refused twice, renewed only after the second refusal",
			calls: []scriptedAnswer{expired, beforeRenewal(expired)}, want: SessionStateExpired, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a call renewed for its resend alone",
			calls: []scriptedAnswer{expired, afterRenewal(expired)}, want: renewed, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a 401 state expired after a renewal, then a 403",
			calls: []scriptedAnswer{afterRenewal(expired), gatewayRefusal(http.StatusForbidden, revoked, false)}, want: revoked, whole: true, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a 401 state expired after a renewal, then an answer",
			calls:    []scriptedAnswer{afterRenewal(expired)},
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a 401 with another sentence after a renewal keeps it",
			calls: []scriptedAnswer{afterRenewal(gatewayRefusal(http.StatusUnauthorized, revoked, false))}, want: revoked, whole: true, code: sdkCodeRejected,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "a resend answered with a 504 that is no refusal has an unknown outcome",
			calls: []scriptedAnswer{expired, timedOut}, want: "Gateway Timeout" + unknown, code: sdkCodeRejected,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a resend whose answer breaks has an unknown outcome",
			calls: []scriptedAnswer{expired, broken}, want: unknown,
			received: 2, dials: 0, thenReceived: 3, thenDials: 1},
		{name: "a 401 state expired is sent again while no new session can be dialed",
			calls: []scriptedAnswer{expired}, dialFails: true,
			received: 2, dials: 0, thenReceived: 3, thenDials: 0},
		{name: "a cancelled call whose cancel notice gets the 401 state expired is not sent again",
			calls: []scriptedAnswer{holdCall}, notices: []scriptedAnswer{expired}, cancel: true,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "a 401 with another sentence is not sent again",
			calls: []scriptedAnswer{gatewayRefusal(http.StatusUnauthorized, revoked, false)}, want: revoked, whole: true, code: sdkCodeRejected,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "a 401 without a sentence is not sent again",
			calls: []scriptedAnswer{gatewayRefusal(http.StatusUnauthorized, "", false)}, want: "Unauthorized" + unknown, code: sdkCodeRejected,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "the service's own 401 is not sent again",
			calls: []scriptedAnswer{gatewayRefusal(http.StatusUnauthorized, SessionStateExpired, true)},
			want:  SessionStateExpired, whole: true, code: sdkCodeRejected,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "a 403 with the sentence of the 401 state expired is not sent again",
			calls: []scriptedAnswer{gatewayRefusal(http.StatusForbidden, SessionStateExpired, false)},
			want:  SessionStateExpired, whole: true, code: sdkCodeRejected,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "a 403 is not sent again",
			calls: []scriptedAnswer{gatewayRefusal(http.StatusForbidden, revoked, false)}, want: revoked, whole: true, code: sdkCodeRejected,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "a 500 is not sent again",
			calls: []scriptedAnswer{gatewayRefusal(http.StatusInternalServerError, failed, false)},
			want:  "Internal Server Error" + unknown, code: sdkCodeRejected,
			received: 1, dials: 0, thenReceived: 2, thenDials: 0},
		{name: "a closed connection is sent once on a new session",
			latch:    true,
			received: 1, dials: 1, thenReceived: 2, thenDials: 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			g, received := newScriptedGateway(t, row.calls, row.notices)
			store := proxyTestStore(t, g)
			ctx, p, harness := buildProxy(t, g, store)
			p.jitterMax = 0 // a revive arms a resync, and this fires it at once
			p.tr = store.Trace()
			var failing atomic.Bool
			failing.Store(row.dialFails)
			orig := p.dial
			p.dial = func(ctx context.Context) (*mcp.ClientSession, error) {
				if failing.Load() {
					return nil, errors.New("dial refused (test)")
				}
				return orig(ctx)
			}
			dials := countDials(p)
			if row.latch {
				_ = p.session().Close()
			}
			call := func(ctx context.Context, text string) (*mcp.CallToolResult, error) {
				return harness.CallTool(ctx, &mcp.CallToolParams{
					Name: "everything__write", Arguments: map[string]any{"text": text}})
			}

			if row.cancel {
				cctx, cancel := context.WithCancel(ctx)
				go func() {
					defer cancel()
					for received.Load() == 0 && cctx.Err() == nil {
						time.Sleep(time.Millisecond)
					}
				}()
				if _, err := call(cctx, "row"); !errors.Is(err, context.Canceled) {
					t.Fatalf("the cancelled call must end with its cancel, got: %v", err)
				}
				// The bridge's journal record is the last step of the call, so
				// once it is there, any reconnect for the call has been tried.
				awaitCallRecord(t, store)
				p.csMu.Lock()
				fails := p.redialFails
				p.csMu.Unlock()
				if fails != 0 {
					t.Errorf("the cancelled call tried %d reconnects, want none", fails)
				}
			} else {
				out, err := call(ctx, "row")
				switch {
				case row.want == "" && err != nil:
					t.Errorf("the first call must succeed, got: %v", err)
				case row.want == "":
					if txt := out.Content[0].(*mcp.TextContent).Text; txt != "wrote row" {
						t.Errorf("result = %q, want the gateway's answer", txt)
					}
				default:
					var rpcErr *jsonrpc.Error
					if !errors.As(err, &rpcErr) {
						t.Fatalf("the bridge must answer with a JSON-RPC error, got: %v", err)
					}
					msg := rpcErr.Message
					whole := row.whole && msg == row.want
					bridged := !row.whole && strings.HasPrefix(msg, "Straza: gateway call failed: ") && strings.HasSuffix(msg, row.want)
					if rpcErr.Code != row.code || !whole && !bridged {
						t.Errorf("the agent reads code %d:\n%s\nwant code %d and:\n%s", rpcErr.Code, msg, row.code, row.want)
					}
				}
			}
			if n := received.Load(); n != row.received {
				t.Errorf("the gateway received the first call %d times, want %d", n, row.received)
			}
			if n := dials.Load(); n != row.dials {
				t.Errorf("new gateway sessions dialed for the first call = %d, want %d", n, row.dials)
			}

			// The next call is sent, whatever the first one met.
			failing.Store(false)
			p.csMu.Lock()
			p.redialFails, p.redialNext = 0, time.Time{}
			p.csMu.Unlock()
			out, err := call(ctx, "next")
			if err != nil {
				t.Fatalf("the next call must succeed, got: %v", err)
			}
			if txt := out.Content[0].(*mcp.TextContent).Text; txt != "wrote next" {
				t.Errorf("the next call's result = %q, want the gateway's answer", txt)
			}
			if n := received.Load(); n != row.thenReceived {
				t.Errorf("the gateway received %d calls after the next call, want %d", n, row.thenReceived)
			}
			if n := dials.Load(); n != row.thenDials {
				t.Errorf("new gateway sessions dialed after the next call = %d, want %d", n, row.thenDials)
			}
		})
	}
}

// awaitCallRecord waits until the bridge's journal holds a call record. A
// line still being written reads as unreadable, so the wait ignores those.
func awaitCallRecord(t *testing.T, store *Store) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		recs, _ := trace.Tail(store.stateDir(), 0)
		if len(recordsNamed(recs, "call")) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the bridge wrote no journal record for the call")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMCPProxyResyncRevivesAndCatchesDrift(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	ctx, p, _ := buildProxy(t, g, store)
	p.jitterMax = 0 // revive arms a scheduled resync; fire it immediately
	dials := countDials(p)

	// Session dies; the catalog drifts while the lane is dark (the
	// list_changed notification has no live stream to ride).
	_ = p.session().Close()
	type lateArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(g.mcpSrv, &mcp.Tool{Name: "everything__late", Description: "added during the outage"},
		func(_ context.Context, _ *mcp.CallToolRequest, a lateArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: a.Text}}}, nil, nil
		})

	// The periodic backstop's pass revives the lane and sees the drift. This
	// is what turns "idle sessions brick on deploy" into "self-heal within
	// one backstop interval".
	p.resync(ctx)
	if n := dials.Load(); n != 1 {
		t.Errorf("resync revival dials = %d, want 1", n)
	}
	p.mu.Lock()
	_, sawLate := p.registered["everything__late"]
	p.mu.Unlock()
	if !sawLate {
		t.Error("post-revival resync missed the catalog drift")
	}
}

func TestMCPProxyDialBoundedBlackHole(t *testing.T) {
	// A black-holed gateway accepts the connection and answers nothing. The
	// handshake must fail at the bound, not hang holding the lock.
	g := &fakeGateway{token: "ses-token-1"}
	released := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkin", g.handleCheckin)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // drain, else conn-close is invisible
		select {
		case <-r.Context().Done():
		case <-released:
		}
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	// LIFO: release the hung handler BEFORE Close waits on it. The abandoned
	// dial's POST is not bound to the test context.
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(released) }) })

	proxyTestStore(t, g)
	ctx, cancel := context.WithCancel(context.Background())
	// The abandoned handshake keeps running after dialBounded returns, so
	// the fake service's home goes only after that dial has ended.
	dialDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		release.Do(func() { close(released) })
		select {
		case <-dialDone:
		case <-time.After(5 * time.Second):
		}
	})
	p := newMCPProxy(mcp.NewServer(&mcp.Implementation{Name: "straza", Version: "test"}, nil))
	p.ctx = ctx
	p.redialTimeout = 100 * time.Millisecond
	dial := newGatewayDialer(p, serviceHTTPClient(NewServiceClient(), "claude-code"), gatewayEndpoint(""))
	var once sync.Once
	p.dial = func(c context.Context) (*mcp.ClientSession, error) {
		defer once.Do(func() { close(dialDone) })
		return dial(c)
	}

	start := time.Now()
	_, err := p.dialBounded(ctx)
	if err == nil || !strings.Contains(err.Error(), "handshake exceeded") {
		t.Fatalf("black-hole dial must fail at the bound, got: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("bounded dial took %s", elapsed)
	}
}
