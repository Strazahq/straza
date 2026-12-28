package agentguard

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// askEvery is the wait of the tests here between two tries to catch up.
const askEvery = 20 * time.Millisecond

// idleBridge runs a whole bridge on a window whose session then lapses, and
// changes the person's tools meanwhile, so the bridge has a list to catch up
// on. drops says that the notice stream dropped before the change. It returns
// the bridge with its harness, which has wait to get its first answer.
func idleBridge(t *testing.T, drops bool, wait time.Duration, tune func(*mcpProxy)) (*windowService, *bridgeRun, *mcp.ClientSession) {
	t.Helper()
	g := newFakeGateway(t)
	svc := proxyService(t, g)
	s := &windowService{gateway: svc.mcp, idle: map[string]int{}}
	svc.mcp = s
	svc.store(t)
	b := runBridge(t, "", wait, func(p *mcpProxy) {
		p.idleEvery = askEvery
		p.dial = newGatewayDialer(p, fromProcess(bridgeHTTPClient(NewServiceClient(), "claude-code"), "7@1"), gatewayEndpoint(""))
		if tune != nil {
			tune(p)
		}
	})
	harness, _ := b.harnessSession(t)
	waitUntil(t, "the first tools", func() bool { return b.p.mirrored("everything__echo") })
	waitUntil(t, "the notice stream", func() bool { _, _, open := s.seen(http.MethodGet); return open == 1 })
	s.lapse()
	if drops {
		s.dropStreams()
	}
	mcp.AddTool(g.mcpSrv, &mcp.Tool{Name: "everything__late", Description: "added while the window was idle"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	waitUntil(t, "the bridge to find the window idle", b.p.missed.behind)
	return s, b, harness
}

// quiet fails when the service gets one more POST of the bridge within ten
// tries' time.
func quiet(t *testing.T, s *windowService, why string) {
	t.Helper()
	own, passed := s.asked()
	time.Sleep(10 * askEvery)
	if o, p := s.asked(); o != own || p != passed {
		t.Errorf("%s, and the bridge sent %d more requests, %d of them to the gateway", why, o-own+p-passed, p-passed)
	}
}

// TestIdleWindowCatchesUp pins that a window whose tools changed while nobody
// used it has them soon after somebody works in it again, with no MCP call.
// Until then the bridge asks its service alone: ten tries reach no strazad,
// start no session, log nothing and change nothing. Once it has listed the
// tools it asks no more.
func TestIdleWindowCatchesUp(t *testing.T) {
	for _, tc := range []struct {
		name         string
		drops, close bool
		passed       int // the requests the gateway gets for the catch-up
	}{
		{"the notice came while it was idle", false, false, 1},
		{"its notice stream dropped", true, false, 1},
		// The initialize, its notice and two lists, one of them the one after every new gateway session.
		{"its gateway session closed", true, true, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged atomic.Int64
			s, b, _ := idleBridge(t, tc.drops, 10*time.Second, func(p *mcpProxy) {
				p.logf = func(string, string, bool) { logged.Add(1) }
			})
			lines := logged.Load()
			if tc.close {
				_ = b.p.session().Close()
			}
			first, before := s.asked()
			waitUntil(t, "ten tries", func() bool { own, _ := s.asked(); return own >= first+10 })
			if _, passed := s.asked(); passed != before {
				t.Errorf("ten tries of an idle window sent the gateway %d requests", passed-before)
			}
			if _, renewals, _ := s.seen(http.MethodPost); renewals != 0 || b.p.mirrored("everything__late") {
				t.Errorf("ten tries of an idle window started %d sessions and brought the new tool: %v", renewals, b.p.mirrored("everything__late"))
			}
			if n := logged.Load(); n != lines {
				t.Errorf("the tries logged %d lines", n-lines)
			}

			s.worked()
			waitUntil(t, "the new tool without a call", func() bool { return b.p.mirrored("everything__late") })
			waitUntil(t, "the list to be the last", func() bool { _, passed := s.asked(); return passed == before+tc.passed })
			quiet(t, s, "the bridge has caught up")
			if _, renewals, _ := s.seen(http.MethodPost); renewals != 0 {
				t.Errorf("the catch-up started %d sessions", renewals)
			}
		})
	}
}

// TestCatchUpOutlastsAFailedList pins that a list that fails for another reason,
// here because strazad does not take the session's token, leaves the bridge
// with its list to catch up on. The refused tries start no session either.
func TestCatchUpOutlastsAFailedList(t *testing.T) {
	s, b, _ := idleBridge(t, true, 10*time.Second, func(p *mcpProxy) { p.retryPause = time.Millisecond })
	s.mu.Lock()
	s.lapsed, s.refused = false, true
	s.mu.Unlock()
	first, before := s.asked()
	waitUntil(t, "three refused lists", func() bool { own, _ := s.asked(); return own >= first+3*resyncListAttempts })
	if _, passed := s.asked(); !b.p.missed.behind() || passed != before {
		t.Errorf("after refused lists the bridge has a list to catch up on: %v, and the gateway took %d requests", b.p.missed.behind(), passed-before)
	}
	s.worked()
	waitUntil(t, "the new tool without a call", func() bool { return b.p.mirrored("everything__late") })
	if _, renewals, _ := s.seen(http.MethodPost); renewals != 0 {
		t.Errorf("the tries started %d sessions", renewals)
	}
}

// TestRevokedWindowEndsTheCatchUp pins that the tries bring no revoked window
// back. The service's refusal ends them, so its log does not get one for each.
// After the window started again, its next call lists the tools.
func TestRevokedWindowEndsTheCatchUp(t *testing.T) {
	s, b, _ := idleBridge(t, true, 10*time.Second, nil)
	s.mu.Lock()
	s.revoked = true
	s.mu.Unlock()
	waitUntil(t, "the refusal to end the tries", func() bool { return !b.p.missed.behind() })
	time.Sleep(resyncListAttempts * defaultResyncRetryPause) // the refused list tries that often
	quiet(t, s, "the window is revoked")
	if _, renewals, _ := s.seen(http.MethodPost); renewals != 0 || b.p.mirrored("everything__late") {
		t.Errorf("the revoked window started %d sessions and has the new tool: %v", renewals, b.p.mirrored("everything__late"))
	}
	s.worked()
	if _, err := b.p.callGateway(b.ctx, "everything__echo", []byte(`{"text":"hi"}`)); err != nil {
		t.Fatalf("the first call after the window started again: %v", err)
	}
	waitUntil(t, "the list after the call", func() bool { return b.p.mirrored("everything__late") })
}

// TestEndedBridgeAsksNoMore pins that the tries end with the bridge, for one
// that connected at once and for one whose harness did not wait for it.
func TestEndedBridgeAsksNoMore(t *testing.T) {
	for _, waited := range []bool{false, true} {
		name, wait := "connected at once", 10*time.Second
		if waited {
			name, wait = "connected after its harness", time.Millisecond
		}
		t.Run(name, func(t *testing.T) {
			s, b, harness := idleBridge(t, true, wait, func(p *mcpProxy) {
				dial := p.dial
				p.dial = func(ctx context.Context) (*mcp.ClientSession, error) {
					if waited {
						time.Sleep(50 * time.Millisecond)
					}
					return dial(ctx)
				}
			})
			b.p.csMu.Lock()
			got := b.p.waited
			b.p.csMu.Unlock()
			if got != waited {
				t.Fatalf("positive control: the harness was answered in waiting mode: %v, want %v", got, waited)
			}
			first, _ := s.asked()
			waitUntil(t, "two tries", func() bool { own, _ := s.asked(); return own >= first+2 })
			_ = harness.Close()
			_ = b.result()
			if b.ctx.Err() != nil {
				t.Fatal("the test ended the bridge's context, which would end the tries by itself")
			}
			time.Sleep(2 * askEvery) // a try that ran when the bridge ended
			quiet(t, s, "the bridge has ended")
		})
	}
}

// TestCatchUpWaitsForACallAndAList pins that no try runs beside a call, which
// lists the tools itself when it succeeds, or beside another list.
func TestCatchUpWaitsForACallAndAList(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count func(p *mcpProxy) *atomic.Int64
	}{
		{"a call runs", func(p *mcpProxy) *atomic.Int64 { return &p.calls }},
		{"a list runs", func(p *mcpProxy) *atomic.Int64 { return &p.missed.lists }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p := newMCPProxy(nil)
			p.idleEvery = time.Millisecond
			p.cs = memorySession(t, ctx, "")
			_ = p.cs.Close()
			var tries atomic.Int64
			p.dial = func(context.Context) (*mcp.ClientSession, error) {
				tries.Add(1)
				return nil, errWindowIdle
			}
			tc.count(p).Add(1)
			p.idle(errWindowIdle)
			go p.runPeriodicResync(ctx)
			time.Sleep(50 * time.Millisecond)
			if n := tries.Load(); n != 0 {
				t.Fatalf("%d tries ran meanwhile", n)
			}
			tc.count(p).Add(-1)
			waitUntil(t, "the tries after it", func() bool { return tries.Load() > 1 })
		})
	}
}

// TestIdleEvery pins how soon a window has its tools again.
func TestIdleEvery(t *testing.T) {
	if p := newMCPProxy(nil); p.idleEvery != 30*time.Second {
		t.Errorf("the bridge asks every %v, want 30 seconds", p.idleEvery)
	}
}
