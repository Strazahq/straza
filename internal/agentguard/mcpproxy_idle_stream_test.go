package agentguard

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// windowService stands for the service in front of a gateway, with one window
// whose session lapses or gets refused by strazad. A request that the bridge
// marks as its own is answered as idle then, or with strazad's 401, and every
// other one starts a new session.
type windowService struct {
	gateway http.Handler

	mu       sync.Mutex
	lapsed   bool
	refused  bool
	revoked  bool // the service refuses every request, and nothing but a start of the window changes that
	passed   int  // the POSTs that reached the gateway
	mute     bool // a notice stream opened from now on brings nothing
	renewals int
	idle     map[string]int // the idle answers by method
	streams  []context.CancelFunc
}

func (s *windowService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	over := s.lapsed || s.refused
	idle := over && r.Header.Get(localapi.HeaderPeriodic) != ""
	unauthorized := idle && s.refused
	switch {
	case idle:
		s.idle[r.Method]++
	case over:
		s.lapsed, s.refused = false, false
		s.renewals++
	}
	if s.revoked {
		s.idle[r.Method]++
		s.mu.Unlock()
		w.Header().Set(localapi.HeaderNotSent, "1")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"session revoked (kill-switch push from the server)."}`))
		return
	}
	if !idle && r.Method == http.MethodPost {
		s.passed++
	}
	stream := !idle && r.Method == http.MethodGet
	mute := s.mute
	if stream {
		ctx, cut := context.WithCancel(r.Context())
		s.streams = append(s.streams, cut)
		r = r.WithContext(ctx)
	}
	s.mu.Unlock()
	switch {
	case unauthorized:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"` + SessionStateExpired + `"}`))
	case idle:
		w.Header().Set(localapi.HeaderNotSent, "1")
		w.Header().Set(localapi.HeaderIdle, "1")
		w.WriteHeader(http.StatusNoContent)
	case stream && mute:
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	default:
		s.gateway.ServeHTTP(w, r)
	}
}

// worked gives the window a live session, as a hook of the harness does when
// somebody works in it. No request of the bridge had a part in it.
func (s *windowService) worked() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lapsed, s.refused, s.revoked = false, false, false
}

// asked returns the POSTs the service answered itself and those it passed on.
func (s *windowService) asked() (own, passed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idle[http.MethodPost], s.passed
}

// lapse ends the window's session, which leaves its open stream open.
func (s *windowService) lapse() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lapsed = true
}

// dropStreams ends every open stream, as a restart of strazad or of a proxy in
// front of it does. A stream opened after it brings no notice, so a tool that
// appears later came from a list.
func (s *windowService) dropStreams() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mute = true
	for _, cut := range s.streams {
		cut()
	}
	s.streams = nil
}

func (s *windowService) seen(method string) (idle, renewals, streams int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idle[method], s.renewals, len(s.streams)
}

// TestIdleWindowStartsNothingByItself pins that only a call renews the session
// of a window that nobody uses. The bridge opens a dropped notice stream
// again, lists the tools after a notice and ends its gateway session, each
// without a new session for the window. The next call starts one, and the
// bridge then lists the tools, because it may have missed a change.
func TestIdleWindowStartsNothingByItself(t *testing.T) {
	for _, tc := range []struct {
		name   string
		drops  bool   // the stream drops while the window is idle
		method string // what the bridge sends by itself then
	}{
		{"its notice stream drops", true, http.MethodGet},
		{"the tools change", false, http.MethodPost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGateway(t)
			svc := proxyService(t, g)
			s := &windowService{gateway: svc.mcp, idle: map[string]int{}}
			svc.mcp = s
			svc.store(t)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			p := newMCPProxy(nil)
			p.ctx, p.jitterMax = ctx, 0
			p.dial = newGatewayDialer(p, fromProcess(bridgeHTTPClient(NewServiceClient(), "claude-code"), "7@1"), gatewayEndpoint(""))
			cs, err := p.dial(ctx)
			if err != nil {
				t.Fatal(err)
			}
			p.serve(cs)
			t.Cleanup(func() { p.stopResyncs(); _ = p.session().Close() })
			p.resync(ctx)
			waitUntil(t, "the notice stream", func() bool { _, _, open := s.seen(http.MethodGet); return open == 1 })

			s.lapse()
			if tc.drops {
				s.dropStreams()
			}
			mcp.AddTool(g.mcpSrv, &mcp.Tool{Name: "everything__late", Description: "added while the window was idle"},
				func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
					return &mcp.CallToolResult{}, nil, nil
				})
			waitUntil(t, "the bridge's own request", func() bool { idle, renewals, _ := s.seen(tc.method); return idle+renewals > 0 })
			if _, renewals, _ := s.seen(tc.method); renewals != 0 {
				t.Fatalf("the idle window started %d sessions by itself", renewals)
			}
			if p.mirrored("everything__late") {
				t.Fatal("the idle window has the new tool, so something listed the tools under its session")
			}

			if _, err := p.callGateway(ctx, "everything__echo", []byte(`{"text":"hi"}`)); err != nil {
				t.Fatalf("the next call: %v", err)
			}
			waitUntil(t, "the list after the call", func() bool { return p.mirrored("everything__late") })
			if _, renewals, _ := s.seen(tc.method); renewals != 1 {
				t.Errorf("the call started %d sessions, want one", renewals)
			}

			s.lapse()
			p.stopResyncs()
			_ = p.session().Close()
			if idle, renewals, _ := s.seen(http.MethodDelete); idle != 1 || renewals != 1 {
				t.Errorf("the end of the bridge was answered as idle %d times and left %d sessions started, want 1 and 1", idle, renewals)
			}
		})
	}
}

// TestCallBesideADroppedStream pins that a notice stream that drops while a
// call of the agent runs does not end the call. The call outlasts the
// session's token, or strazad refuses that token meanwhile. go-sdk closes the
// whole gateway session when it cannot open the stream again, so the stream
// renews the session then, as the call itself would.
func TestCallBesideADroppedStream(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(s *windowService)
	}{
		{"the token ran out", func(s *windowService) { s.lapsed = true }},
		{"strazad refuses the token", func(s *windowService) { s.refused = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGateway(t)
			running, finish := make(chan struct{}), make(chan struct{})
			mcp.AddTool(g.mcpSrv, &mcp.Tool{Name: "everything__slow", Description: "runs until the test ends it"},
				func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
					close(running)
					select {
					case <-finish:
					case <-ctx.Done():
					}
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil, nil
				})
			svc := proxyService(t, g)
			s := &windowService{gateway: svc.mcp, idle: map[string]int{}}
			svc.mcp = s
			svc.store(t)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			p := newMCPProxy(nil)
			p.ctx, p.jitterMax = ctx, 0
			p.dial = newGatewayDialer(p, fromProcess(bridgeHTTPClient(NewServiceClient(), "claude-code"), "7@1"), gatewayEndpoint(""))
			cs, err := p.dial(ctx)
			if err != nil {
				t.Fatal(err)
			}
			p.serve(cs)
			t.Cleanup(func() { p.stopResyncs(); _ = p.session().Close() })
			waitUntil(t, "the notice stream", func() bool { _, _, open := s.seen(http.MethodGet); return open == 1 })

			type answer struct {
				out *mcp.CallToolResult
				err error
			}
			ended := make(chan answer, 1)
			go func() {
				out, err := p.callGateway(ctx, "everything__slow", []byte(`{}`))
				ended <- answer{out, err}
			}()
			<-running
			s.mu.Lock()
			tc.end(s)
			s.mu.Unlock()
			s.dropStreams()
			waitUntil(t, "the bridge to open the stream again", func() bool { idle, _, open := s.seen(http.MethodGet); return idle+open > 0 })
			select {
			case a := <-ended:
				t.Fatalf("the running call ended with the stream: %v", a.err)
			case <-time.After(200 * time.Millisecond):
			}
			if idle, renewals, open := s.seen(http.MethodGet); idle != 0 || renewals != 1 || open != 1 {
				t.Errorf("beside a running call the stream got %d idle answers, started %d sessions and left %d streams, want 0, 1 and 1", idle, renewals, open)
			}
			close(finish)
			if a := <-ended; a.err != nil || a.out.Content[0].(*mcp.TextContent).Text != "done" {
				t.Errorf("the call ended with %+v, %v, want its result", a.out, a.err)
			}
			if p.session() != cs {
				t.Error("the bridge has another gateway session than before")
			}
			if n := p.calls.Load(); n != 0 {
				t.Errorf("%d calls count as running after the only one ended", n)
			}
		})
	}
}

// TestOwnTransport pins which requests say that no call asked for them. A
// notice stream says so only while no call runs, and one that got no session
// goes out once more when a call started meanwhile.
func TestOwnTransport(t *testing.T) {
	const own, call = "own", "call"
	for _, tc := range []struct {
		name          string
		method        string
		periodic      bool // the context of a session that a list dialed
		before, after int64
		status        int // 0 for an idle window
		sent          []string
	}{
		{"a call", http.MethodPost, false, 1, 1, 200, []string{call}},
		{"a list nobody asked for", http.MethodPost, true, 0, 0, 200, []string{own}},
		{"a list beside a call", http.MethodPost, true, 1, 1, 0, []string{own}},
		{"the stream while no call runs", http.MethodGet, false, 0, 0, 200, []string{own}},
		{"the stream of an idle window", http.MethodGet, false, 0, 0, 0, []string{own}},
		{"the stream of a refused token", http.MethodGet, false, 0, 0, 401, []string{own}},
		{"the stream beside a call", http.MethodGet, false, 1, 1, 401, []string{call}},
		{"the stream of a list's session beside a call", http.MethodGet, true, 1, 1, 200, []string{call}},
		{"a call starts while an idle window is asked for the stream", http.MethodGet, false, 0, 1, 0, []string{own, call}},
		{"a call starts while a refused token asks for the stream", http.MethodGet, false, 0, 1, 401, []string{own, call}},
		{"a call starts while the stream opens", http.MethodGet, false, 0, 1, 200, []string{own}},
		{"the end of the session", http.MethodDelete, false, 0, 0, 200, []string{own}},
		{"the end of a session beside a call", http.MethodDelete, false, 1, 1, 401, []string{own}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newMCPProxy(nil)
			p.calls.Store(tc.before)
			var sent []string
			base := roundTrip(func(r *http.Request) (*http.Response, error) {
				who := call
				if isPeriodic(r.Context()) {
					who = own
				}
				sent = append(sent, who)
				p.calls.Store(tc.after)
				if tc.status == 0 {
					return nil, errWindowIdle
				}
				return &http.Response{StatusCode: tc.status, Body: http.NoBody}, nil
			})
			ctx := context.Background()
			if tc.periodic {
				ctx = periodically(ctx)
			}
			req, _ := http.NewRequestWithContext(ctx, tc.method, localapi.BaseURL, nil)
			resp, err := ownTransport{base: base, p: p}.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !slices.Equal(sent, tc.sent) || (err != nil) != (tc.status == 0) || p.missed.behind() != (tc.status == 0) {
				t.Errorf("sent as %v with %v and a list after the next call %v, want %v", sent, err, p.missed.behind(), tc.sent)
			}
		})
	}
}

// TestViewReadCountsAsACall pins that a view a host reads keeps the stream's
// session too, while it runs and no longer.
func TestViewReadCountsAsACall(t *testing.T) {
	ctx := context.Background()
	p := newMCPProxy(nil)
	var during int64
	srv := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "test"}, nil)
	srv.AddResource(&mcp.Resource{Name: "panel", URI: "ui://demo/panel"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		during = p.calls.Load()
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "ui://demo/panel", Text: "panel"}}}, nil
	})
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "straza-mcp", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	p.cs = cs
	if _, err := p.readView(ctx, &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "ui://demo/panel"}}); err != nil {
		t.Fatal(err)
	}
	if after := p.calls.Load(); during != 1 || after != 0 {
		t.Errorf("%d calls counted during the read and %d after it, want 1 and 0", during, after)
	}
}

// waitUntil waits up to ten seconds for cond, which leaves room for the first
// try of go-sdk to open a dropped stream again, one to two seconds after it.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
