package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/store"
)

// goodbyeUpstream is a remote MCP server that counts the sessions Straza
// ended. It answers the DELETE that ends one after late, and never while
// late is negative, until the test ends.
type goodbyeUpstream struct {
	*httptest.Server
	heard, answered atomic.Int32
}

func startGoodbyeUpstream(t *testing.T, late time.Duration) *goodbyeUpstream {
	t.Helper()
	u := &goodbyeUpstream{}
	srv := mcp.NewServer(&mcp.Implementation{Name: "bye", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "echo"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	over := make(chan struct{})
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			u.heard.Add(1)
			wait := time.After(late)
			if late < 0 {
				wait = nil
			}
			select {
			case <-wait:
			case <-over:
			}
			u.answered.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(u.Close)
	t.Cleanup(func() { close(over) })
	return u
}

// goodbyeApp builds an App that may call a server on loopback, without
// running it, and answers the context whose end stops Run.
func goodbyeApp(t *testing.T) (*App, context.Context, context.CancelFunc) {
	t.Helper()
	cfg := spoolTestConfig(t, eventstest.Dir(t))
	cfg.Apps.AllowLoopbackUpstreams = true
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := captureLogger()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	app, err := build(ctx, cfg, log, st)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return app, ctx, cancel
}

// installGoodbye installs up as the remote server bye and waits until it runs,
// which leaves one session open on it.
func installGoodbye(t *testing.T, app *App, up *goodbyeUpstream) {
	t.Helper()
	mf, err := managerParse(t, fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: bye}
server: {name: straza.test/bye, version: "1.0.0"}
straza:
  runtime:
    kind: remote
    remote: {url: %q}
`, up.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.manager.Install(context.Background(), mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	catWaitRunning(t, app, "bye")
}

// TestRunTellsRemoteServersThatItStops pins that a stop waits until each
// remote MCP server was told that its sessions ended, on both stop paths: the
// end of Run's context and a listener that dies. A server that takes half a
// second to answer has answered by the time Run returns.
func TestRunTellsRemoteServersThatItStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(app *App, cancel context.CancelFunc) error
	}{
		{"the context ends", func(_ *App, cancel context.CancelFunc) error { cancel(); return nil }},
		{"a listener dies", func(app *App, _ context.CancelFunc) error { return app.ln.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, ctx, cancel := goodbyeApp(t)
			up := startGoodbyeUpstream(t, 500*time.Millisecond)
			done := runUntilStopped(t, app, ctx)
			installGoodbye(t, app, up)
			stopped := time.Now()
			if err := tc.stop(app, cancel); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("Run did not stop")
			}
			if took := time.Since(stopped); took > 5*time.Second {
				t.Errorf("Run took %s to stop beside a server that answers in half a second", took)
			}
			if heard, answered := up.heard.Load(), up.answered.Load(); heard != 1 || answered != 1 {
				t.Errorf("when Run returned the server had heard %d ends of a session and answered %d, want 1 and 1", heard, answered)
			}
		})
	}
}

// TestRunStopsWhenARemoteServerHangs pins the bound of that wait: a server
// that never answers the end of its session holds the stop for
// managerStopGrace after the listeners are down, and no wait goes past the
// time the listeners have to shut down.
func TestRunStopsWhenARemoteServerHangs(t *testing.T) {
	t.Parallel()
	app, ctx, cancel := goodbyeApp(t)
	up := startGoodbyeUpstream(t, -1)
	done := runUntilStopped(t, app, ctx)
	installGoodbye(t, app, up)
	stopped := time.Now()
	cancel()
	waitStopped(t, done)
	if took := time.Since(stopped); took > managerStopGrace+3*time.Second {
		t.Errorf("Run took %s to stop, want %s at most and a margin", took, managerStopGrace)
	}
	if up.heard.Load() != 1 || up.answered.Load() != 0 {
		t.Errorf("the server heard %d ends of a session and answered %d, want 1 and 0", up.heard.Load(), up.answered.Load())
	}

	spent, cancelSpent := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelSpent()
	waited := time.Now()
	awaitManager(spent, make(chan struct{}))
	if took := time.Since(waited); took > managerStopGrace/2 {
		t.Errorf("the wait took %s beside 50ms left of the shutdown", took)
	}
}
