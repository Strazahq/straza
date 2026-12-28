package manager

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// holdUpstream is a remote MCP server whose tool hold answers once release
// ran. held gets one value for each call that waits, and deletes counts the
// sessions that Straza ended.
type holdUpstream struct {
	url     string
	held    chan struct{}
	release func()
	deletes atomic.Int32
}

func newHoldUpstream(t *testing.T) *holdUpstream {
	t.Helper()
	gate := make(chan struct{})
	u := &holdUpstream{held: make(chan struct{}, 8), release: sync.OnceFunc(func() { close(gate) })}
	srv := mcp.NewServer(&mcp.Implementation{Name: "hold", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "hold", Description: "answers late"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			u.held <- struct{}{}
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "held"}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			u.deletes.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(up.Close)
	t.Cleanup(u.release)
	u.url = up.URL
	return u
}

// TestRetiredRemoteServerClosesInTheBackground pins every way a config
// change takes a remote server away while a call on it runs. The change
// returns at once, because it holds the config lock that every check-in
// waits for. The server takes no further call, the running call still gets
// its answer or its own deadline, and a stop of the manager, which runs
// while the call does, returns only once the upstream was told that each
// session ended.
func TestRetiredRemoteServerClosesInTheBackground(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	changes := []struct {
		name string
		run  func(mgr *Manager, next Manifest) error
		// stays says that a server of the same name serves after the change.
		stays bool
	}{
		{name: "a removal", run: func(mgr *Manager, _ Manifest) error {
			_, err := mgr.Remove(ctx, "up")
			return err
		}},
		{name: "a pause", run: func(mgr *Manager, _ Manifest) error {
			_, err := mgr.Disable(ctx, "up")
			return err
		}},
		{name: "a stop of a server whose row went", run: func(mgr *Manager, _ Manifest) error {
			row, err := mgr.opts.Store.Apps().GetByName(ctx, "up")
			if err != nil {
				return err
			}
			if err := mgr.opts.Store.Apps().SoftDelete(ctx, row.ID); err != nil {
				return err
			}
			return mgr.StopNamed(ctx, []string{"up"}, time.Now())
		}},
		{name: "an update of its manifest", stays: true, run: func(mgr *Manager, next Manifest) error {
			_, err := mgr.Install(ctx, next, store.AppSourceAPI)
			return err
		}},
	}
	for _, change := range changes {
		for _, answered := range []bool{true, false} {
			name := change.name + " while a call runs into its deadline"
			if answered {
				name = change.name + " while a call still gets its answer"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				mgr, _ := testManager(t)
				up := newHoldUpstream(t)
				if _, err := mgr.Install(ctx, remoteManifest(t, "up", up.url), store.AppSourceAPI); err != nil {
					t.Fatal(err)
				}
				waitStatus(t, mgr, "up", StatusRunning)
				type answer struct {
					res *mcp.CallToolResult
					err error
				}
				got := make(chan answer, 1)
				cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				go func() {
					res, err := mgr.Call(cctx, "ses-1", "", "up", "hold", nil, nil, nil)
					got <- answer{res, err}
				}()
				<-up.held

				next, changed := remoteManifest(t, "up", up.url+"/"), make(chan error, 1)
				within(t, 2*time.Second, change.name, func() { changed <- change.run(mgr, next) })
				if err := <-changed; err != nil {
					t.Fatalf("%s: %v", change.name, err)
				}
				select {
				case a := <-got:
					t.Fatalf("the running call ended with the change: %v, %v", a.res, a.err)
				default:
				}
				if _, live := mgr.View("up"); live != change.stays {
					t.Errorf("a server named up serves = %v, want %v", live, change.stays)
				}

				// A stop of the manager waits for the close that still runs.
				stopped := make(chan struct{})
				go func() { mgr.stopAll(); close(stopped) }()
				select {
				case <-stopped:
					t.Error("the manager stopped while a session was still open")
				case <-time.After(100 * time.Millisecond):
				}
				if answered {
					up.release()
				}
				a := <-got
				if answered && (a.err != nil || textOf(a.res) != "held") || !answered && a.err == nil {
					t.Errorf("the running call = %v, %v, want its answer %v", a.res, a.err, answered)
				}
				up.release() // the server ends the call too, so its answer to the DELETE does not wait
				select {
				case <-stopped:
				case <-time.After(10 * time.Second):
					t.Fatal("the manager still stops after the call ended")
				}
				want := int32(2) // the session of the health check and the caller's
				if change.stays {
					want = 3 // and the one the new server listed its tools on
				}
				if n := up.deletes.Load(); n != want {
					t.Errorf("the upstream heard of %d ended sessions once the manager stopped, want %d", n, want)
				}
			})
		}
	}
}

// TestStopAllBesideConfigChanges runs a stop of the manager beside removals
// of servers with open sessions. Each session is ended once both are done,
// whichever of the two took its server.
func TestStopAllBesideConfigChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	up := newHoldUpstream(t)
	for range 10 {
		mgr, _ := testManager(t)
		before := up.deletes.Load()
		names := []string{"one", "two", "three"}
		for _, name := range names {
			if _, err := mgr.Install(ctx, remoteManifest(t, name, up.url), store.AppSourceAPI); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, mgr, name, StatusRunning)
		}
		var wg sync.WaitGroup
		for _, name := range names {
			wg.Go(func() { mgr.stopInstance(name) })
		}
		wg.Go(mgr.stopAll)
		wg.Wait()
		mgr.stopAll()
		if n := up.deletes.Load() - before; n != 3 {
			t.Fatalf("the upstream heard of %d ended sessions, want 3", n)
		}
	}
}

// slowStopRuntime is a runtime whose Stop returns once gate is closed, as a
// command server whose process does not end.
type slowStopRuntime struct {
	Runtime
	gate <-chan struct{}
}

func (r slowStopRuntime) Stop() { <-r.gate }

// TestStopAllTellsRemoteServersFirst pins the order of a stop: a process that
// does not end holds back no remote server's word that its session ended,
// because strazad's stop waits only a short time for the manager.
func TestStopAllTellsRemoteServersFirst(t *testing.T) {
	t.Parallel()
	mgr, _ := testManager(t)
	up := newHoldUpstream(t)
	if _, err := mgr.Install(context.Background(), remoteManifest(t, "up", up.url), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "up", StatusRunning)
	gate := make(chan struct{})
	mgr.mu.Lock()
	for i := range 20 {
		name := fmt.Sprintf("slow-%d", i)
		mgr.byName[name] = &instance{app: store.App{Name: name}, runtime: slowStopRuntime{gate: gate}}
	}
	mgr.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); mgr.stopAll() }()
	waitFor(t, 5*time.Second, "the DELETE of the remote server's session", func() bool { return up.deletes.Load() == 1 })
	close(gate)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stopAll did not return once every process had ended")
	}
}
