package agentguard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestMCPProxyLogMarks pins which of the bridge's lines `straza doctor`
// counts as client errors. Each line goes to the client error log through the
// writer runMCPProxy wires, and `straza logs` reads every one of them. Doctor
// counts the failures and leaves out the lines that are no error: the waiting
// line, the line that the bridge connected, a revived session, the skipped
// tools, the notes on instructions and a harness that closed the bridge while
// it waited.
func TestMCPProxyLogMarks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	revived := func(text string) func(*testing.T, *mcpProxy) {
		return func(t *testing.T, p *mcpProxy) {
			boot := memorySession(t, ctx, gatewayText)
			p.csMu.Lock()
			p.cs, p.instructions = boot, gatewayText
			p.csMu.Unlock()
			p.dial = func(context.Context) (*mcp.ClientSession, error) { return memorySession(t, ctx, text), nil }
			if _, err := p.revive(ctx, boot); err != nil {
				t.Fatal(err)
			}
		}
	}
	started := func(context.Context) (localapi.SessionAnswer, error) { return localapi.SessionAnswer{}, nil }
	rows := []struct {
		name    string
		step    func(*testing.T, *mcpProxy)
		lines   int  // the lines the step logs
		counted bool // doctor counts them as client errors
	}{
		{"the waiting line", func(_ *testing.T, p *mcpProxy) { p.waitOn(busy, "") }, 1, false},
		{"the line that the bridge connected", func(_ *testing.T, p *mcpProxy) { p.listed(connectResult{printed: true}) }, 1, false},
		{"the note that the chat app missed the instructions", func(t *testing.T, p *mcpProxy) {
			p.adopt(memorySession(t, ctx, gatewayText))
		}, 1, false},
		{"a revived session", revived(gatewayText), 1, false},
		{"a revived session with other instructions", revived("Call repo_list first."), 2, false},
		{"the skipped tools", func(_ *testing.T, p *mcpProxy) {
			p.reconcile([]*mcp.Tool{{Name: "flat", InputSchema: "a string"}})
		}, 1, false},
		{"the harness closed the bridge while it waited", func(t *testing.T, p *mcpProxy) {
			result := make(chan connectResult, 1)
			ct, st := mcp.NewInMemoryTransports()
			done := make(chan error, 1)
			go func() {
				done <- p.serveWaiting(ctx, st, result, func() { result <- connectResult{err: context.Canceled} })
			}()
			harness, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = harness.Close()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the bridge did not end after the harness closed it")
			}
		}, 1, false},
		{"an exit at the session start", func(_ *testing.T, p *mcpProxy) {
			p.connect(ctx, func(context.Context) (localapi.SessionAnswer, error) {
				return localapi.SessionAnswer{}, &localapi.RefusalError{Status: http.StatusForbidden, Msg: refusedStart}
			})
		}, 1, true},
		{"an exit at the dial", func(_ *testing.T, p *mcpProxy) {
			p.dial = func(context.Context) (*mcp.ClientSession, error) {
				return nil, fmt.Errorf(`calling "initialize": %w`, errors.New(`sending "initialize": Forbidden`))
			}
			p.connect(ctx, started)
		}, 1, true},
		{"a failed reconnect", func(t *testing.T, p *mcpProxy) {
			boot := memorySession(t, ctx, "")
			p.csMu.Lock()
			p.cs = boot
			p.csMu.Unlock()
			p.dial = func(context.Context) (*mcp.ClientSession, error) { return nil, errors.New("dial refused (test)") }
			if _, err := p.revive(ctx, boot); err == nil {
				t.Fatal("the reconnect must fail")
			}
		}, 1, true},
		{"a skipped view", func(_ *testing.T, p *mcpProxy) {
			p.reconcileViews([]*mcp.Resource{{URI: "%zz", Name: "broken"}})
		}, 1, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			store := testErrorStore(t)
			p := newMCPProxy(nil)
			p.ctx = ctx
			p.logf = store.bridgeLog("claude-code")
			row.step(t, p)
			errs, unreadable := ClientErrors(store)
			if len(errs) != row.lines || unreadable != 0 {
				t.Fatalf("`straza logs` reads %d lines and %d unreadable: %+v, want %d lines", len(errs), unreadable, errs, row.lines)
			}
			for _, e := range errs {
				if e.Kind != "mcp" || e.Harness != "claude-code" || e.Note == row.counted {
					t.Errorf("record %+v, want kind mcp, harness claude-code and the mark %v", e, !row.counted)
				}
			}
			check := clientErrorsCheck(store, time.Now())
			switch {
			case !row.counted && check != nil:
				t.Errorf("doctor counts a line that is no error: %+v", check)
			case row.counted && (check == nil || check.Status != checkWarn ||
				!strings.HasPrefix(check.Detail, fmt.Sprintf("%d client error(s) in the last 24h", row.lines))):
				t.Errorf("doctor = %+v, want a warning that counts %d client error(s)", check, row.lines)
			}
		})
	}
}
