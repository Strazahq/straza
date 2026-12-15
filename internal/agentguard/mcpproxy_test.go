package agentguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// fakeGateway is an authed in-process /mcp plus the /v1 endpoints the proxy
// needs: it accepts exactly one bearer token at a time and can rotate it,
// 401ing the old one (the shape of a real session-token rotation).
type fakeGateway struct {
	*httptest.Server
	mcpSrv    *mcp.Server // the backing catalog; tests mutate it to exercise resync
	mu        sync.Mutex
	token     string
	checkins  atomic.Int64
	refreshes atomic.Int64
	calls     atomic.Int64
	// refreshStatus, when not 0, is the status every session-token refresh
	// gets, with refreshMsg as its reason. A device check-in still mints.
	refreshStatus atomic.Int32
	refreshMsg    string
	// identity holds extra fields of every check-in answer, such as
	// user_type. It is set before the gateway serves.
	identity map[string]any

	// Pagination knobs, exercised only by newPagedGateway. When pageSize > 0 the
	// /mcp handler answers tools/list itself (slicing pagedTools into
	// cursor-linked pages) instead of forwarding to the SDK server, which gives
	// a test exact control over page boundaries, mid-listing errors, and the
	// tool set. pagedTools is guarded by mu so a test can grow it mid-flight.
	pageSize   int
	pagedTools []string
	failCursor atomic.Bool  // arm to answer the next cursored page with -32602
	listCalls  atomic.Int64 // tools/list requests served (coalescing/retry pins)
}

// handleCheckin answers /v1/checkin, minting a fresh session token each time and
// counting device checkins vs. token refreshes. Shared by every gateway shape.
func (g *fakeGateway) handleCheckin(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	w.Header().Set("Content-Type", "application/json")
	if body["device_token"] != nil {
		g.checkins.Add(1)
	} else {
		g.refreshes.Add(1)
		if status := g.refreshStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			_ = json.NewEncoder(w).Encode(map[string]string{"error": g.refreshMsg})
			return
		}
	}
	g.mu.Lock()
	g.token = "ses-token-" + time.Now().Format("150405.000000")
	tok := g.token
	g.mu.Unlock()
	answer := map[string]any{
		"session": "s-mcp", "session_token": tok, "expires_in": 300,
		"user": "bob", "roles": []string{"dev"}, "snapshot": "snap-1", "attestation": "advisory",
	}
	for k, v := range g.identity {
		answer[k] = v
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "everything__echo", Description: "echo through the gateway"},
		func(_ context.Context, _ *mcp.CallToolRequest, a echoArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "gateway: " + a.Text}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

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
		n := g.calls.Add(1)
		// Every authorized answer names its correlation id the way strazad
		// does (X-Request-Id), so the proxy's journal can be pinned
		// on the exact answer a call rode: "gw-<n>" for the n-th call served.
		w.Header().Set("X-Request-Id", "gw-"+strconv.FormatInt(n, 10))
		handler.ServeHTTP(w, r)
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

// newPagedGateway builds a gateway whose /mcp handler paginates tools/list over
// the given tool names at the given page size. The SDK streamable handler still
// serves the initialize handshake and the standing SSE stream; only tools/list
// is intercepted, which lets a test control page boundaries, cursors, and
// mid-listing errors exactly. The SDK server's own pagination would hand out
// only valid cursors, never the stale one the retry path needs.
func newPagedGateway(t *testing.T, pageSize int, tools ...string) *fakeGateway {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1.0.0"}, nil)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	g := &fakeGateway{token: "ses-token-1", mcpSrv: srv, pageSize: pageSize, pagedTools: tools}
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
		g.calls.Add(1)
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			var req rpcRequest
			if json.Unmarshal(body, &req) == nil && req.Method == "tools/list" {
				g.serveToolsPage(w, req)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body)) // restore for the SDK handler
		}
		handler.ServeHTTP(w, r)
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

// addTool appends a tool to the paged catalog and emits NO notification. The
// whole point of the backstop test is a change the proxy is never told about.
func (g *fakeGateway) addTool(name string) {
	g.mu.Lock()
	g.pagedTools = append(g.pagedTools, name)
	g.mu.Unlock()
}

// rpcRequest is the sliver of a JSON-RPC request the paged handler inspects.
type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Cursor string `json:"cursor"`
	} `json:"params"`
}

// serveToolsPage answers one tools/list page. The cursor is simply the decimal
// offset into pagedTools (empty = start); nextCursor is present iff tools
// remain past this page.
func (g *fakeGateway) serveToolsPage(w http.ResponseWriter, req rpcRequest) {
	g.listCalls.Add(1)
	offset := 0
	if req.Params.Cursor != "" {
		// A catalog change between pages makes the offset the cursor encoded
		// meaningless; the real gateway answers -32602, and so do we when armed.
		if g.failCursor.CompareAndSwap(true, false) {
			writeRPCError(w, req.ID)
			return
		}
		n, err := strconv.Atoi(req.Params.Cursor)
		if err != nil {
			writeRPCError(w, req.ID)
			return
		}
		offset = n
	}
	g.mu.Lock()
	names := append([]string(nil), g.pagedTools...)
	g.mu.Unlock()
	if offset > len(names) {
		offset = len(names)
	}
	end := min(offset+g.pageSize, len(names))
	tools := make([]map[string]any, 0, end-offset)
	for _, n := range names[offset:end] {
		tools = append(tools, map[string]any{
			"name": n, "description": "", "inputSchema": map[string]any{"type": "object"},
		})
	}
	result := map[string]any{"tools": tools}
	if end < len(names) {
		result["nextCursor"] = strconv.Itoa(end)
	}
	writeRPC(w, req.ID, map[string]any{"result": result})
}

// writeRPCError answers with the cursor contract's -32602 (JSON-RPC "invalid
// params") and the exact stale-cursor message.
func writeRPCError(w http.ResponseWriter, id json.RawMessage) {
	writeRPC(w, id, map[string]any{"error": map[string]any{
		"code":    -32602,
		"message": "invalid or stale cursor: re-issue tools/list from the start",
	}})
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, fields map[string]any) {
	env := map[string]any{"jsonrpc": "2.0"}
	if len(id) > 0 {
		env["id"] = id
	}
	for k, v := range fields {
		env[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(env)
}

// proxyTestStore starts a fake service in front of g (proxyService) and
// returns the thin client's store.
func proxyTestStore(t *testing.T, g *fakeGateway) *Store {
	t.Helper()
	return proxyService(t, g).store(t)
}

// proxyService starts a fake service whose MCP route forwards to g with g's
// current session token, the way the service's proxy adds the caller's
// session.
func proxyService(t *testing.T, g *fakeGateway) *fakeService {
	t.Helper()
	svc := newFakeService(t)
	target, err := url.Parse(g.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := &httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		g.mu.Lock()
		pr.Out.Header.Set("Authorization", "Bearer "+g.token)
		g.mu.Unlock()
	}}
	svc.mcp = rp
	return svc
}

// buildProxy assembles the proxy against the fake gateway and connects an
// in-memory MCP client to its server half (what the harness would be). It
// returns the request context and the proxy itself so a test can drive resync
// directly after mutating the gateway catalog; startProxy wraps it for tests
// that only need the harness.
func buildProxy(t *testing.T, g *fakeGateway, store *Store) (context.Context, *mcpProxy, *mcp.ClientSession) {
	t.Helper()
	return buildProxyFor(t, g, store, "")
}

// buildProxyFor is buildProxy for the one-server bridge when server is set:
// the stdio server takes the bridge's options and the dialer the per-server
// endpoint, exactly as runMCPProxy wires them.
func buildProxyFor(t *testing.T, g *fakeGateway, store *Store, server string) (context.Context, *mcpProxy, *mcp.ClientSession) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := newMCPProxy(nil)
	p.ctx = ctx // scheduled/periodic resyncs the new tests drive need a context
	p.server = server
	// Production wiring: boot and revival share the dialer (redial tests
	// wrap p.dial to count attempts).
	p.dial = newGatewayDialer(p, bridgeHTTPClient(NewServiceClient(), "claude-code"), gatewayEndpoint(server))
	cs, err := p.dial(ctx)
	if err != nil {
		t.Fatalf("connect gateway: %v", err)
	}
	t.Cleanup(func() { _ = p.session().Close() })
	srv := p.serve(cs)
	p.resync(ctx)

	ct, st := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, st) }()
	harness, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect harness side: %v", err)
	}
	t.Cleanup(func() { _ = harness.Close() })
	// Registered last = runs first: wait out scheduled resync timers while
	// the gateway and store are still alive, so no stray goroutine races
	// the TempDir teardown (the store lock's create/remove window).
	t.Cleanup(p.stopResyncs)
	return ctx, p, harness
}

// startProxy assembles the proxy against the fake gateway and connects an
// in-memory MCP client to its server half (what the harness would be).
func startProxy(t *testing.T, g *fakeGateway, store *Store) *mcp.ClientSession {
	t.Helper()
	_, _, harness := buildProxy(t, g, store)
	return harness
}

func TestMCPProxyEndToEnd(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	harness := startProxy(t, g, store)
	ctx := context.Background()

	// The gateway's catalog appears through the proxy, schema passthrough.
	tools, err := harness.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "everything__echo" {
		t.Fatalf("tools = %+v, %v", tools, err)
	}

	// A call forwards and returns the gateway's result.
	out, err := harness.CallTool(ctx, &mcp.CallToolParams{
		Name: "everything__echo", Arguments: map[string]any{"text": "hi"}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if txt := out.Content[0].(*mcp.TextContent).Text; txt != "gateway: hi" {
		t.Errorf("result = %q", txt)
	}
}

// TestMCPProxyNamesItsHarness pins what the bridge sends the service on every
// request: the harness it fronts, versioned by its role, and no session of
// its own, so the service picks the harness's newest live session. The
// bridge holds no credential, so it never sends one.
func TestMCPProxyNamesItsHarness(t *testing.T) {
	g := newFakeGateway(t)
	svc := proxyService(t, g)
	harness := startProxy(t, g, svc.store(t))
	if _, err := harness.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "everything__echo", Arguments: map[string]any{"text": "hi"}}); err != nil {
		t.Fatalf("call: %v", err)
	}
	svc.mu.Lock()
	sent := append([]http.Header(nil), svc.proxied...)
	svc.mu.Unlock()
	if len(sent) == 0 {
		t.Fatal("the bridge sent the service nothing")
	}
	for _, h := range sent {
		if h.Get(localapi.HeaderHarness) != "claude-code" || h.Get(localapi.HeaderHarnessVersion) != "mcp" ||
			h.Get(localapi.HeaderHarnessSession) != "" || h.Get("Authorization") != "" {
			t.Fatalf("request headers = %v, want the harness named, no session and no credential", h)
		}
	}
}

// TestMCPProxyPassesTheServiceRefusal pins what the agent reads when the
// service or strazad refuses the bridge's calls, as they do once the
// harness's session was revoked or its user disabled. A 4xx refusal other
// than 429 that carries a sentence reaches the agent as that sentence, never
// as a bare HTTP status. With the service's mark it does so on every call,
// also when the bridge must dial a new gateway session first, because a
// refused dial starts no reconnect backoff. Without the mark the answer
// closes the gateway session, so the next call dials a new one. A refusal
// without a sentence, and a 429, 502 or 503 the bridge words with its own
// next step, keep the bridge's own wording. Each answer carries the code
// -32005, except a 403 without the mark or a sentence, which keeps code 0
// because the bridge cannot tell that the call did not run. Once the service
// takes calls again, the next call goes through at once.
func TestMCPProxyPassesTheServiceRefusal(t *testing.T) {
	const (
		revoked = "session revoked (kill-switch push from the server). Tool calls stay denied until a new session " +
			"starts and checks in again. If only this session was revoked, that check-in starts a new session. " +
			"If the device or user was disabled, the check-in is refused until an administrator re-enables it. " +
			"Inform the user and stop."
		retry   = ". Try the call once more in a minute. If it fails again, tell the user to run `straza doctor`."
		unknown = ". The gateway's answer to this call did not arrive. The call may or may not have run. " +
			"Check whether its effect happened, or ask the user, before you send the call again"
	)
	rows := []struct {
		name     string
		status   int
		marked   bool   // the answer carries the service's not-sent mark
		sentence bool   // the answer carries the refusal sentence
		raw      string // the answer's body when it carries no sentence
		closed   bool   // the gateway session is closed first, so the bridge dials a new one
		end      string
		lost     bool  // the bridge cannot tell that the call did not run, so the code stays 0
		dials    int64 // the new gateway sessions the bridge dials, up to the call that goes through
	}{
		{name: "the service refused the call", status: http.StatusForbidden, marked: true, sentence: true},
		{name: "the service refused the new gateway session", status: http.StatusForbidden, marked: true, sentence: true, closed: true, dials: 4},
		{name: "the service's refusal without a sentence", status: http.StatusForbidden, marked: true, end: "Forbidden" + retry, dials: 1},
		{name: "strazad's 403 with a sentence", status: http.StatusForbidden, sentence: true, dials: 1},
		{name: "strazad's 401 with a sentence", status: http.StatusUnauthorized, sentence: true, dials: 1},
		{name: "a 403 without a sentence", status: http.StatusForbidden, end: "Forbidden" + unknown, lost: true, dials: 1},
		{name: "a 403 whose body is no refusal", status: http.StatusForbidden, raw: "<html>403 Forbidden</html>", end: "Forbidden" + unknown, lost: true, dials: 1},
		{name: "strazad's 429 with a sentence", status: http.StatusTooManyRequests, sentence: true, end: "Too Many Requests. " + busyRetry},
		{name: "the service's 429", status: http.StatusTooManyRequests, marked: true, sentence: true, end: "Too Many Requests" + retry},
		{name: "the service's 503", status: http.StatusServiceUnavailable, marked: true, sentence: true, end: "Service Unavailable" + retry},
		{name: "a 502 with a sentence", status: http.StatusBadGateway, sentence: true, end: "Bad Gateway" + unknown},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			g := newFakeGateway(t)
			svc := proxyService(t, g)
			var refusing atomic.Bool
			inner := svc.mcp
			svc.mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !refusing.Load() {
					inner.ServeHTTP(w, r)
					return
				}
				if row.marked {
					w.Header().Set(localapi.HeaderNotSent, "1")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(row.status)
				if row.sentence {
					_ = json.NewEncoder(w).Encode(localapi.Refusal{Error: revoked})
				}
				_, _ = w.Write([]byte(row.raw))
			})
			ctx, p, harness := buildProxy(t, g, svc.store(t))
			// A backoff that a refused dial would hold open for the whole test.
			p.redialBase, p.redialCap = 30*time.Second, 30*time.Second
			dials := countDials(p)
			call := func() (*mcp.CallToolResult, error) {
				return harness.CallTool(ctx, &mcp.CallToolParams{Name: "everything__echo", Arguments: map[string]any{"text": "pay"}})
			}
			if row.closed {
				_ = p.session().Close()
			}
			refusing.Store(true)
			steps := []string{"the first call after the refusal began", "the next call", "the call after that"}
			if row.end != "" || !row.marked {
				// The bridge's own wording differs once it must dial again, and
				// so does the next call after an answer that closed the session.
				steps = steps[:1]
			}
			for _, step := range steps {
				_, err := call()
				var rpcErr *jsonrpc.Error
				if !errors.As(err, &rpcErr) {
					t.Fatalf("%s: the bridge must answer with a JSON-RPC error, got: %v", step, err)
				}
				want := int64(sdkCodeRejected)
				if row.lost {
					want = 0
				}
				if rpcErr.Code != want {
					t.Errorf("%s: the error's code is %d, want %d", step, rpcErr.Code, want)
				}
				msg := rpcErr.Message
				if row.end == "" && msg != "Straza: "+revoked {
					t.Errorf("%s: the agent reads:\n%s\nwant the service's sentence:\nStraza: %s", step, msg, revoked)
				}
				if row.end != "" && (strings.Contains(msg, revoked) || !strings.HasPrefix(msg, "Straza: gateway call failed: ") || !strings.HasSuffix(msg, row.end)) {
					t.Errorf("%s: the agent reads:\n%s\nwant the bridge's own text ending:\n%s", step, msg, row.end)
				}
			}
			refusing.Store(false)
			out, err := call()
			if err != nil {
				t.Fatalf("the first call after the refusal ended: %v", err)
			}
			if txt := out.Content[0].(*mcp.TextContent).Text; txt != "gateway: pay" {
				t.Errorf("result = %q", txt)
			}
			if n := dials.Load(); n != row.dials {
				t.Errorf("new gateway sessions dialed = %d, want %d", n, row.dials)
			}
		})
	}
}

// TestMCPProxyRevivalRefusal pins what the agent reads when a call finds the
// gateway session dead and the new session's initialize is refused. A 4xx
// answer other than 429 that carries a sentence reaches the agent as that
// sentence, as on a call's own send. A 4xx without a sentence, a 429, a 502
// and no answer at all keep the bridge's reconnect wording. Each carries the
// code -32005, because the call never left the bridge, and each failed
// revival arms the reconnect backoff.
func TestMCPProxyRevivalRefusal(t *testing.T) {
	const (
		disabled = "Straza: this device or user has been revoked. Contact your administrator"
		notRun   = ". The call did not run, because the gateway could not be reached. " +
			"Send it again once the gateway answers, and run `straza doctor` if it stays out of reach"
	)
	rows := []struct {
		name     string
		status   int    // the initialize's answer, 0 to drop the connection without one
		sentence string // the refusal sentence in the answer's body
		want     string // the whole message when the sentence passes, else its end
		whole    bool
	}{
		{name: "403 with a sentence", status: http.StatusForbidden, sentence: disabled, want: disabled, whole: true},
		{name: "401 with a sentence", status: http.StatusUnauthorized, sentence: disabled, want: disabled, whole: true},
		{name: "403 without a sentence", status: http.StatusForbidden,
			want: `gateway reconnect also failed: calling "initialize": sending "initialize": Forbidden` + notRun},
		{name: "429 with a sentence", status: http.StatusTooManyRequests, sentence: disabled,
			want: `gateway reconnect also failed: calling "initialize": rejected by transport: sending "initialize": Too Many Requests` + notRun},
		{name: "502 with the service's sentence", status: http.StatusBadGateway, sentence: serverSilent,
			want: `gateway reconnect also failed: calling "initialize": rejected by transport: sending "initialize": Bad Gateway` + notRun},
		{name: "no answer", want: notRun},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			g := newFakeGateway(t)
			svc := proxyService(t, g)
			var refusing atomic.Bool
			inner := svc.mcp
			svc.mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				var req rpcRequest
				if !refusing.Load() || json.Unmarshal(body, &req) != nil || req.Method != "initialize" {
					inner.ServeHTTP(w, r)
					return
				}
				if row.status == 0 {
					if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
						_ = conn.Close()
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(row.status)
				if row.sentence != "" {
					_ = json.NewEncoder(w).Encode(localapi.Refusal{Error: row.sentence})
				}
			})
			ctx, p, harness := buildProxy(t, g, svc.store(t))
			p.redialBase, p.redialCap = 30*time.Second, 30*time.Second
			refusing.Store(true)
			_ = p.session().Close()
			_, err := harness.CallTool(ctx, &mcp.CallToolParams{Name: "everything__echo", Arguments: map[string]any{"text": "pay"}})
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) {
				t.Fatalf("the bridge must answer with a JSON-RPC error, got: %v", err)
			}
			if rpcErr.Code != sdkCodeRejected {
				t.Errorf("the error's code is %d, want %d", rpcErr.Code, sdkCodeRejected)
			}
			msg := rpcErr.Message
			if row.whole && msg != row.want {
				t.Errorf("the agent reads:\n%s\nwant the gateway's sentence:\n%s", msg, row.want)
			}
			if !row.whole && (!strings.HasPrefix(msg, "Straza: gateway call failed: ") || !strings.HasSuffix(msg, row.want)) {
				t.Errorf("the agent reads:\n%s\nwant the bridge's own text ending:\n%s", msg, row.want)
			}
			p.csMu.Lock()
			fails := p.redialFails
			p.csMu.Unlock()
			if fails != 1 {
				t.Errorf("failed revivals that arm the backoff = %d, want 1", fails)
			}
		})
	}
}

func TestMCPProxyFailClosedMessage(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	harness := startProxy(t, g, store)
	// Gateway gone mid-session: sever the listener AND live connections,
	// because a graceful Close would block on the proxy's standalone SSE stream.
	_ = g.Listener.Close()
	g.CloseClientConnections()

	_, err := harness.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "everything__echo", Arguments: map[string]any{"text": "x"}})
	if err == nil {
		t.Fatal("call must fail with the gateway down")
	}
	if !strings.Contains(err.Error(), "Straza:") {
		t.Errorf("failure must carry the actionable Straza: prefix, got: %v", err)
	}
}

// harnessSchemaHas reports whether the harness's view of tool `name` carries a
// property named `prop` anywhere in its input schema. It re-lists on every call
// so it observes the CURRENT mirrored contract, not a cached one.
func harnessSchemaHas(t *testing.T, ctx context.Context, harness *mcp.ClientSession, name, prop string) bool {
	t.Helper()
	tools, err := harness.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	for _, tl := range tools.Tools {
		if tl.Name != name {
			continue
		}
		b, err := json.Marshal(tl.InputSchema)
		if err != nil {
			t.Fatalf("marshal schema: %v", err)
		}
		return strings.Contains(string(b), prop)
	}
	t.Fatalf("tool %q not found in harness catalog", name)
	return false
}

// TestMCPProxyResyncPropagatesSchemaChange: a tool whose schema changes
// UNDER A STABLE NAME must reach the harness on the next resync. Here the
// gateway starts requiring _straza_justification (as a mode:approve policy
// would inject); a name-only skip would strand the model on the stale
// contract, so it would never supply the justification the approver reads.
func TestMCPProxyResyncPropagatesSchemaChange(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	ctx, p, harness := buildProxy(t, g, store)

	// Before: the mirrored echo has no justification field.
	if harnessSchemaHas(t, ctx, harness, "everything__echo", "_straza_justification") {
		t.Fatal("precondition: echo must not yet carry _straza_justification")
	}
	before := p.registered["everything__echo"]
	if before == "" {
		t.Fatal("echo should be registered after the first resync")
	}

	// The gateway revises echo IN PLACE: same name, gains a required field.
	type approvedEchoArgs struct {
		Text                string `json:"text"`
		StrazaJustification string `json:"_straza_justification" jsonschema:"why the human approver should allow this"`
	}
	mcp.AddTool(g.mcpSrv, &mcp.Tool{Name: "everything__echo", Description: "echo through the gateway"},
		func(_ context.Context, _ *mcp.CallToolRequest, a approvedEchoArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "gateway: " + a.Text}}}, nil, nil
		})

	// A second resync must carry the NEW schema through to the harness.
	p.resync(ctx)
	if !harnessSchemaHas(t, ctx, harness, "everything__echo", "_straza_justification") {
		t.Error("resync did not propagate the changed schema to the harness (T18)")
	}
	if after := p.registered["everything__echo"]; after == before {
		t.Errorf("digest unchanged across a real schema change (%q)", after)
	}
}

// TestMCPProxyResyncSkipsUnchanged asserts a resync over an unchanged catalog
// does not churn: each tool's stored digest is byte-stable, which is exactly
// the state the skip branch keys on (p.registered[name] == digest). The go-sdk
// Server exposes no per-tool AddTool counter, so digest stability is the
// observable proxy for "not re-added"; the sibling test above covers the
// opposite branch (a changed digest DOES re-add).
func TestMCPProxyResyncSkipsUnchanged(t *testing.T) {
	g := newFakeGateway(t)
	store := proxyTestStore(t, g)
	ctx, p, _ := buildProxy(t, g, store)

	first := p.registered["everything__echo"]
	if first == "" {
		t.Fatal("echo should be registered after the first resync")
	}
	// Re-list the identical catalog several times: the digest must not move,
	// so every pass takes the skip branch.
	for i := 0; i < 3; i++ {
		p.resync(ctx)
		if got := p.registered["everything__echo"]; got != first {
			t.Fatalf("resync %d changed a stable tool's digest: %q -> %q", i, first, got)
		}
	}
	if len(p.registered) != 1 {
		t.Errorf("registered = %v, want exactly the one gateway tool", p.registered)
	}
}

// TestMCPProxyResyncFollowsCursorPages pins cursor following: once the
// gateway paginates, a single ListTools would mirror only page 1 and strand
// every later tool. The proxy must follow nextCursor to the end.
func TestMCPProxyResyncFollowsCursorPages(t *testing.T) {
	names := []string{"a__one", "a__two", "a__three", "a__four", "a__five"}
	g := newPagedGateway(t, 2, names...) // 5 tools at page size 2 => 3 pages
	store := proxyTestStore(t, g)
	_, p, _ := buildProxy(t, g, store) // buildProxy performs the initial resync

	if len(p.registered) != len(names) {
		t.Fatalf("registered %d tools, want all %d across pages (saw only page 1?)",
			len(p.registered), len(names))
	}
	for _, n := range names {
		if _, ok := p.registered[n]; !ok {
			t.Errorf("tool %q from a later page never reached the mirror", n)
		}
	}
	if got := g.listCalls.Load(); got < 3 {
		t.Errorf("tools/list calls = %d, want >=3 to walk 3 pages", got)
	}
}

// TestMCPProxyResyncRetriesStaleCursorMidListing exercises the bounded retry: a
// catalog that changes between our page fetches invalidates the cursor and the
// gateway answers -32602 mid-walk. A single pass would abandon the listing and
// leave the mirror on the OLD catalog; the retry must re-walk from the start and
// land the full new set.
func TestMCPProxyResyncRetriesStaleCursorMidListing(t *testing.T) {
	g := newPagedGateway(t, 1, "a__one", "a__two") // start: 2 tools, 1 per page
	store := proxyTestStore(t, g)
	_, p, _ := buildProxy(t, g, store) // clean initial resync
	p.retryPause = 0                   // no real sleep between attempts

	// Grow the catalog AND arm a stale cursor on the next cursored page, the
	// exact mid-listing race the retry exists for.
	g.mu.Lock()
	g.pagedTools = []string{"a__one", "a__two", "a__three", "a__four"}
	g.mu.Unlock()
	before := g.listCalls.Load()
	g.failCursor.Store(true)

	p.resync(context.Background())

	want := []string{"a__one", "a__two", "a__three", "a__four"}
	if len(p.registered) != len(want) {
		t.Fatalf("registered %d tools after retry, want %d", len(p.registered), len(want))
	}
	for _, n := range want {
		if _, ok := p.registered[n]; !ok {
			t.Errorf("tool %q missing: the retry did not rebuild the full catalog", n)
		}
	}
	if g.failCursor.Load() {
		t.Error("stale-cursor injection never fired; the retry path was not exercised")
	}
	// A clean 4-page walk is 4 calls; the aborted first attempt adds more.
	if delta := g.listCalls.Load() - before; delta <= 4 {
		t.Errorf("tools/list calls after the failure = %d, want >4 (a retry occurred)", delta)
	}
}

// TestMCPProxyCoalescesRapidNotifications pins the jittered/coalesced handler: a
// single logical change fans out several list_changed (the go-sdk server
// re-notifies per tool edit, and a broadcast hits the whole fleet), and they
// must fold into exactly one resync rather than one walk apiece.
func TestMCPProxyCoalescesRapidNotifications(t *testing.T) {
	g := newPagedGateway(t, 2, "a__one", "a__two", "a__three") // 3 tools => 2 pages
	store := proxyTestStore(t, g)
	_, p, _ := buildProxy(t, g, store)
	p.jitterMax = 50 * time.Millisecond

	before := g.listCalls.Load()
	for i := 0; i < 3; i++ {
		p.scheduleResync()
	}
	// Wait for the single scheduled walk, then settle to catch any stray second.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && g.listCalls.Load() == before {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(250 * time.Millisecond)

	const pages = 2 // 3 tools at page size 2
	if delta := g.listCalls.Load() - before; delta != pages {
		t.Errorf("3 notifications caused %d tools/list calls, want one walk (%d)", delta, pages)
	}
}

// TestMCPProxyPeriodicResyncCatchesSilentChange pins the backstop: the SSE hub
// drops on slow consumers and offers no resumability, so a proxy can miss a
// list_changed outright. The periodic pass must still converge. addTool emits
// no notification (and the paged gateway never broadcasts), so ONLY the
// backstop can find the added tool.
func TestMCPProxyPeriodicResyncCatchesSilentChange(t *testing.T) {
	g := newPagedGateway(t, 10, "a__one") // one page, room to grow
	store := proxyTestStore(t, g)
	ctx, p, _ := buildProxy(t, g, store)
	p.periodicEvery = 5 * time.Millisecond
	p.periodicJitter = 0

	// Own the loop's lifetime: stop it and WAIT before teardown, else a
	// mid-flight resync races the TempDir removal (store lock window).
	pctx, pcancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); p.runPeriodicResync(pctx) }()
	t.Cleanup(func() { pcancel(); <-done })

	g.addTool("a__two") // no notification accompanies this

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		_, ok := p.registered["a__two"]
		p.mu.Unlock()
		if ok {
			return // the backstop converged
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("periodic resync never picked up the silently-added tool")
}
