package agentguard

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestFromProcess pins what the bridge says of itself on a request: its
// process where the system names one, and that nobody asked for the request
// when its context says so.
func TestFromProcess(t *testing.T) {
	for _, tc := range []struct {
		name, process, method string
		periodic              bool
		want, marked          string
	}{
		{"no process", "", http.MethodPost, true, "", ""},
		{"a call", "7@1", http.MethodPost, false, "7@1", ""},
		{"a periodic list", "7@1", http.MethodPost, true, "7@1", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var process, marked string
			base := roundTrip(func(r *http.Request) (*http.Response, error) {
				process, marked = r.Header.Get(localapi.HeaderHarnessProcess), r.Header.Get(localapi.HeaderPeriodic)
				return nil, errors.New("not sent")
			})
			ctx := context.Background()
			if tc.periodic {
				ctx = periodically(ctx)
			}
			req, _ := http.NewRequestWithContext(ctx, tc.method, localapi.BaseURL, nil)
			_, _ = fromProcess(&http.Client{Transport: base}, tc.process).Transport.RoundTrip(req)
			if process != tc.want || marked != tc.marked || len(req.Header) != 0 {
				t.Errorf("the request names %q, marked %q, and the caller's own has %v, want %q, %q and none", process, marked, req.Header, tc.want, tc.marked)
			}
		})
	}
}

// idleService is a service whose window is idle while idle is set: it answers
// a request of a periodic list as such and everything else as the gateway. It
// counts the list requests that said so and those it passed on.
type idleService struct {
	idle          atomic.Bool
	asked, passed atomic.Int64
}

// TestPeriodicListOfAnIdleWindow pins the bridge's periodic list on a window
// that nobody uses. It asks the service once, logs nothing, starts no
// reconnect backoff and leaves the tools as they are, also when the gateway
// session died meanwhile. The next call of the agent goes through at once, and
// the bridge lists the tools once after it.
func TestPeriodicListOfAnIdleWindow(t *testing.T) {
	for _, dead := range []bool{false, true} {
		name := "with an open gateway session"
		if dead {
			name = "with a gateway session that died"
		}
		t.Run(name, func(t *testing.T) {
			g := newFakeGateway(t)
			svc := proxyService(t, g)
			var s idleService
			gateway := svc.mcp
			svc.mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					// No notice stream, so only a list can bring a new tool.
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.Header.Get(localapi.HeaderPeriodic) != "" && r.Method == http.MethodPost {
					s.asked.Add(1)
					if s.idle.Load() {
						w.Header().Set(localapi.HeaderNotSent, "1")
						w.Header().Set(localapi.HeaderIdle, "1")
						w.WriteHeader(http.StatusNoContent)
						return
					}
				}
				s.passed.Add(1)
				gateway.ServeHTTP(w, r)
			})
			svc.store(t)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			p := newMCPProxy(nil)
			p.ctx, p.jitterMax = ctx, 0
			var logged []string
			p.logf = func(event, msg string, _ bool) { logged = append(logged, event+": "+msg) }
			p.dial = newGatewayDialer(p, fromProcess(bridgeHTTPClient(NewServiceClient(), "claude-code"), "7@1"), gatewayEndpoint(""))
			dials := countDials(p)
			cs, err := p.dial(ctx)
			if err != nil {
				t.Fatal(err)
			}
			p.serve(cs)
			t.Cleanup(func() { p.stopResyncs(); _ = p.session().Close() })
			p.resync(ctx)
			mcp.AddTool(g.mcpSrv, &mcp.Tool{Name: "everything__late", Description: "added while the window was idle"},
				func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
					return &mcp.CallToolResult{}, nil, nil
				})
			if dead {
				_ = p.session().Close()
			}

			s.idle.Store(true)
			before := s.passed.Load()
			p.resync(periodically(ctx))
			if asked := s.asked.Load(); asked != 1 {
				t.Errorf("one periodic list asked the service %d times, want once", asked)
			}
			if n := s.passed.Load(); n != before {
				t.Errorf("the periodic list sent the gateway %d requests", n-before)
			}
			if len(logged) != 0 {
				t.Errorf("the idle list logged %q, want nothing", logged)
			}
			if !p.mirrored("everything__echo") || p.mirrored("everything__late") {
				t.Error("the idle list changed the tools")
			}
			p.csMu.Lock()
			fails := p.redialFails
			p.csMu.Unlock()
			if fails != 0 {
				t.Errorf("the idle list counted %d failed reconnects", fails)
			}

			s.idle.Store(false)
			if _, err := p.callGateway(ctx, "everything__echo", []byte(`{"text":"hi"}`)); err != nil {
				t.Fatalf("the agent's next call: %v", err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for !p.mirrored("everything__late") {
				if time.Now().After(deadline) {
					t.Fatal("the bridge listed no tools after the call")
				}
				time.Sleep(5 * time.Millisecond)
			}
			want := int64(1)
			if dead {
				want = 3 // the boot, the idle list's try and the call's
			}
			if n := dials.Load(); n != want {
				t.Errorf("the bridge dialed %d gateway sessions, want %d", n, want)
			}
		})
	}
}

// TestPeriodicResyncSaysSo pins that the backstop's own loop marks its list.
func TestPeriodicResyncSaysSo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newMCPProxy(nil)
	p.periodicEvery, p.periodicJitter = time.Millisecond, 0
	marked := make(chan bool, 1)
	p.cs = memorySession(t, ctx, "")
	_ = p.cs.Close()
	p.dial = func(ctx context.Context) (*mcp.ClientSession, error) {
		select {
		case marked <- isPeriodic(ctx):
		default:
		}
		return nil, errWindowIdle
	}
	go p.runPeriodicResync(ctx)
	select {
	case got := <-marked:
		if !got {
			t.Error("the periodic loop's list is not marked as one")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the periodic loop listed nothing")
	}
}
