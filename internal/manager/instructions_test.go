package manager

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// The notes of a running server whose instructions Straza withholds, as an
// administrator reads them, with the size filled in for the first.
const (
	noteOver5120 = "the server's instructions are 5120 bytes, over the limit of 4096, so Straza does not pass them on to agents. Its tools work as before. " +
		"An administrator shortens the instructions on the server, then runs strazactl apps disable and strazactl apps enable for it, so that Straza connects to it again and reads them."
	noteOver4097 = "the server's instructions are 4097 bytes, over the limit of 4096, so Straza does not pass them on to agents. Its tools work as before. " +
		"An administrator shortens the instructions on the server, then runs strazactl apps disable and strazactl apps enable for it, so that Straza connects to it again and reads them."
	noteEcho = "the server's instructions hold the credential Straza injects for it, so Straza does not pass them on to agents. Its tools work as before. " +
		"An administrator fixes the server so that its instructions do not hold the credential, then runs strazactl apps disable and strazactl apps enable for it."
)

// injectedValue is what the tests inject for the server, long enough for
// the echo check.
const injectedValue = "fixture-value-for-the-echo-check"

// TestServedInstructions pins which instructions Straza passes on to agents:
// a text within maxInstructionsBytes as it is, and none with a note for a
// longer text, measured in bytes and withheld whole, or for a text that
// holds the injected credential in any form the echo check reads.
func TestServedInstructions(t *testing.T) {
	echo := echoValues("Bearer {{secret}}", injectedValue)
	for _, tc := range []struct {
		name, text   string
		echo         []string
		served, note string
	}{
		{name: "none", text: "", echo: echo},
		{name: "short", text: "call skill_list first", echo: echo, served: "call skill_list first"},
		{name: "exactly the bound", text: strings.Repeat("a", 4096), echo: echo, served: strings.Repeat("a", 4096)},
		{name: "one byte over the bound", text: strings.Repeat("a", 4097), echo: echo, note: noteOver4097},
		{name: "5120 bytes", text: strings.Repeat("a", 5120), echo: echo, note: noteOver5120},
		{name: "the bound counts bytes, not characters", text: strings.Repeat("é", 2560), echo: echo, note: noteOver5120},
		{name: "holds the credential", text: "send " + injectedValue + " with each call", echo: echo, note: noteEcho},
		{name: "holds the credential in base64", text: "send " + base64.StdEncoding.EncodeToString([]byte(injectedValue)) + " with each call", echo: echo, note: noteEcho},
		{name: "holds the rendered header", text: "send Bearer " + injectedValue, echo: echo, note: noteEcho},
		{name: "over the bound and holds the credential", text: injectedValue + strings.Repeat("a", 5120-len(injectedValue)), echo: echo, note: noteOver5120},
		{name: "no credential injected", text: "send " + injectedValue + " with each call", served: "send " + injectedValue + " with each call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served, note := servedInstructions(tc.text, tc.echo)
			if served != tc.served || note != tc.note {
				t.Errorf("servedInstructions = (%.40q, %q), want (%.40q, %q)", served, note, tc.served, tc.note)
			}
		})
	}
}

// textRuntime is a Runtime whose tools and instructions a test sets before
// each probe.
type textRuntime struct {
	listingRuntime
	tools []*mcp.Tool
	text  string
	err   error
}

func (r *textRuntime) Tools(context.Context, *Secret) ([]*mcp.Tool, error) { return r.tools, nil }
func (r *textRuntime) Instructions(context.Context, *Secret) (string, error) {
	return r.text, r.err
}

// textInstance answers a manager that logs into a buffer and a command
// server on rt that it never registered, whose process was started with
// echo, so a test drives its probes by hand.
func textInstance(t *testing.T, rt Runtime, echo []string) (*Manager, *instance, *eventSink, *lockedBuffer) {
	t.Helper()
	sink, logs := &eventSink{}, &lockedBuffer{}
	mgr := New(Options{Store: testStore(t), Emit: sink.emit, HealthInterval: time.Hour, Log: slog.New(slog.NewTextHandler(logs, nil))})
	inst := &instance{app: store.App{ID: "app-1", Name: "notes"}, manifest: callerManifest(CredentialNone, "", RuntimeCommand),
		runtime: rt, ring: NewRing(16), spawnEcho: echo}
	return mgr, inst, sink, logs
}

// driftEvents answers the data of every straza.apps.drift sink holds.
func driftEvents(sink *eventSink) []map[string]any {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	var out []map[string]any
	for _, e := range sink.events {
		if e.subject == "straza.apps.drift" {
			out = append(out, e.data)
		}
	}
	return out
}

// TestInstructionsDrift pins the drift rule for instructions, the rule of a
// changed tool description: the first probe after a start is the baseline,
// a changed text is served at once, the server reads degraded with a reason
// that names the change until the next check, and one straza.apps.drift
// carries instructions: true, with no other change listed when the tools
// stayed. A tools-only drift carries no instructions field. A failed read
// of the instructions fails the probe.
func TestInstructionsDrift(t *testing.T) {
	tool := func(name string) *mcp.Tool {
		return &mcp.Tool{Name: name, Description: name + " notes", InputSchema: map[string]any{"type": "object"}}
	}
	one, two := []*mcp.Tool{tool("list")}, []*mcp.Tool{tool("list"), tool("drop")}
	over := strings.Repeat("a", 4097)
	const changed = "inventory drift: the server changed its instructions"
	type step struct {
		tools          []*mcp.Tool
		text           string
		err            error
		status, detail string
		served         string
		drifts         int
		flag           bool // the last drift event carries instructions: true
	}
	running := func(tools []*mcp.Tool, text string) step {
		return step{tools: tools, text: text, status: StatusRunning, served: text}
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"first sight is the baseline", []step{running(one, "call list first")}},
		{"first sight of a server with none", []step{running(one, "")}},
		{"the same text", []step{running(one, "call list first"), running(one, "call list first")}},
		{"a changed text", []step{
			running(one, "call list first"),
			{tools: one, text: "call drop first", status: StatusDegraded, detail: changed, served: "call drop first", drifts: 1, flag: true},
			{tools: one, text: "call drop first", status: StatusRunning, served: "call drop first", drifts: 1, flag: true},
		}},
		{"tools and text changed", []step{
			running(one, "call list first"),
			{tools: two, text: "call drop first", status: StatusDegraded, served: "call drop first", drifts: 1, flag: true,
				detail: "inventory drift: +[drop] -[], and the server changed its instructions"},
		}},
		{"tools changed and the text stayed", []step{
			running(one, "call list first"),
			{tools: two, text: "call list first", status: StatusDegraded, detail: "inventory drift: +[drop] -[]", served: "call list first", drifts: 1},
		}},
		{"text removed", []step{
			running(one, "call list first"),
			{tools: one, status: StatusDegraded, detail: changed, drifts: 1, flag: true},
		}},
		{"text added", []step{
			running(one, ""),
			{tools: one, text: "call list first", status: StatusDegraded, detail: changed, served: "call list first", drifts: 1, flag: true},
		}},
		{"text grown over the bound", []step{
			running(one, "call list first"),
			{tools: one, text: over, status: StatusDegraded, detail: changed, drifts: 1, flag: true},
			{tools: one, text: over, status: StatusRunning, detail: noteOver4097, drifts: 1, flag: true},
		}},
		{"a withheld text that changes stays withheld", []step{
			{tools: one, text: over, status: StatusRunning, detail: noteOver4097},
			{tools: one, text: strings.Repeat("a", 5120), status: StatusRunning, detail: noteOver5120},
		}},
		{"the read of the instructions failed", []step{
			running(one, "call list first"),
			{tools: one, err: errors.New("the MCP server is not running"), status: StatusDegraded, detail: "the MCP server is not running", served: "call list first"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &textRuntime{}
			mgr, inst, sink, _ := textInstance(t, rt, nil)
			for i, s := range tc.steps {
				rt.tools, rt.text, rt.err = s.tools, s.text, s.err
				mgr.probe(context.Background(), inst)
				v := inst.view()
				if v.Status != s.status || v.Detail != s.detail || v.Instructions != s.served {
					t.Errorf("probe %d: %s with the reason %q serving %.40q, want %s with %q serving %.40q", i+1, v.Status, v.Detail, v.Instructions, s.status, s.detail, s.served)
				}
				events := driftEvents(sink)
				if len(events) != s.drifts {
					t.Fatalf("probe %d: %d drift events, want %d", i+1, len(events), s.drifts)
				}
				if s.drifts == 0 {
					continue
				}
				last := events[len(events)-1]
				if flag, ok := last["instructions"]; ok != s.flag || (ok && flag != true) {
					t.Errorf("probe %d: the event's instructions field is %v (present %v), want present %v and true", i+1, flag, ok, s.flag)
				}
				if s.flag && s.detail == changed {
					for _, key := range []string{"added", "removed", "changed"} {
						if got, ok := last[key].([]string); !ok || len(got) != 0 {
							t.Errorf("probe %d: the event's %s list is %v, want an empty list", i+1, key, last[key])
						}
					}
				}
			}
		})
	}
}

// TestInstructionsNoteLogsOnce pins that a withheld text becomes the reason
// of the running server on every probe and is logged once per change, not
// on every probe, for each of the two notes.
func TestInstructionsNoteLogsOnce(t *testing.T) {
	echo := echoValues("Bearer {{secret}}", injectedValue)
	tool := &mcp.Tool{Name: "list", Description: "list notes", InputSchema: map[string]any{"type": "object"}}
	for _, tc := range []struct {
		name, text, note string
	}{
		{"over the bound", strings.Repeat("a", 5120), noteOver5120},
		{"holds the credential", "send " + injectedValue + " with each call", noteEcho},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &textRuntime{tools: []*mcp.Tool{tool}, text: tc.text}
			mgr, inst, _, logs := textInstance(t, rt, echo)
			for i := range 2 {
				mgr.probe(context.Background(), inst)
				if v := inst.view(); v.Status != StatusRunning || v.Detail != tc.note || v.Instructions != "" {
					t.Errorf("probe %d: %s with the reason %q serving %.40q, want running with the note and nothing served", i+1, v.Status, v.Detail, v.Instructions)
				}
			}
			if n := strings.Count(logs.String(), tc.note); n != 1 {
				t.Errorf("the note was logged %d times over two probes, want once:\n%s", n, logs.String())
			}
			if strings.Contains(logs.String(), injectedValue) {
				t.Error("the log holds the credential")
			}
		})
	}
}

// TestCommandRuntimeInstructions pins that a command server's instructions
// come from the initialize answer of its live session, none reads as "",
// and a server with no live session answers notRunning.
func TestCommandRuntimeInstructions(t *testing.T) {
	file := filepath.Join(t.TempDir(), "instructions")
	if err := os.WriteFile(file, []byte("call echo first"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  []EnvVar
		want string
	}{
		{"instructions sent", []EnvVar{{Name: "STRAZA_HELPER_INSTRUCTIONS_FILE", Value: file}}, "call echo first"},
		{"none sent", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := NewCommandRuntime("helper", helperSpec(t, tc.env...), nil, nil)
			if got, err := rt.Instructions(context.Background(), nil); err == nil || !errors.Is(err, ErrNotReady) || got != "" {
				t.Errorf("before the start = (%q, %v), want no text and ErrNotReady", got, err)
			}
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rt.Stop)
			waitFor(t, 15*time.Second, "helper session", rt.Ready)
			got, err := rt.Instructions(context.Background(), nil)
			if err != nil || got != tc.want {
				t.Errorf("Instructions = (%q, %v), want %q", got, err, tc.want)
			}
		})
	}
}

// TestCommandRestartChangesInstructions pins the path a command server's new
// text takes: a restarted process sends it, the probe after the restart
// raises one drift, and the new text is served.
func TestCommandRestartChangesInstructions(t *testing.T) {
	mgr, sink := testManager(t)
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "instructions")
	if err := os.WriteFile(file, []byte("call echo first"), 0o600); err != nil {
		t.Fatal(err)
	}
	mf := helperManifest(t, "textapp", nil, EnvVar{Name: "STRAZA_HELPER_INSTRUCTIONS_FILE", Value: file})
	if _, err := mgr.Install(ctx, mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	if v := waitStatus(t, mgr, "textapp", StatusRunning); v.Instructions != "call echo first" || v.Detail != "" {
		t.Fatalf("serving %q with the reason %q, want the first text and no reason", v.Instructions, v.Detail)
	}
	if err := os.WriteFile(file, []byte("call env first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Call(ctx, "ses-1", "", "textapp", "die", nil, nil, nil); err != nil {
		t.Logf("die call: %v", err)
	}
	waitFor(t, 15*time.Second, "drift event", func() bool { return sink.count("straza.apps.drift") > 0 })
	v, _ := mgr.View("textapp")
	if v.Status != StatusDegraded || v.Detail != "inventory drift: the server changed its instructions" || v.Instructions != "call env first" {
		t.Errorf("%s with the reason %q serving %q, want degraded with the instructions drift, serving the new text", v.Status, v.Detail, v.Instructions)
	}
	if ev := driftEvents(sink); len(ev) != 1 || ev[0]["instructions"] != true {
		t.Errorf("drift events %v, want one with instructions: true", ev)
	}
}

// textUpstream is a streamable-HTTP MCP server that gives each new session
// the instructions set at its initialize and counts those sessions.
type textUpstream struct {
	*httptest.Server
	text     atomic.Pointer[string]
	sessions atomic.Int32
}

func newTextUpstream(t *testing.T, text string) *textUpstream {
	t.Helper()
	u := &textUpstream{}
	u.text.Store(&text)
	u.Server = httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		u.sessions.Add(1)
		srv := mcp.NewServer(&mcp.Implementation{Name: "text-upstream", Version: "1.0.0"}, &mcp.ServerOptions{Instructions: *u.text.Load()})
		mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "echo"},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo"}}}, nil, nil
			})
		return srv
	}, nil))
	t.Cleanup(u.Close)
	return u
}

// TestRemoteRuntimeInstructions pins that a remote server's instructions
// come from the app-level session Tools listed on, with no session of its
// own, and never from the session of a caller, which may have seen a text
// the drift check did not.
func TestRemoteRuntimeInstructions(t *testing.T) {
	ctx := context.Background()
	up := newTextUpstream(t, "call echo first")
	rt := besideRuntime("notes", RemoteSpec{URL: up.URL}, nil)
	t.Cleanup(rt.Stop)
	if _, err := rt.Tools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	got, err := rt.Instructions(ctx, nil)
	if err != nil || got != "call echo first" {
		t.Errorf("Instructions = (%q, %v), want the text of the app-level session", got, err)
	}
	if n := up.sessions.Load(); n != 1 {
		t.Errorf("the upstream saw %d sessions for a listing and a read of the instructions, want 1", n)
	}

	text := "call nothing"
	up.text.Store(&text)
	if _, err := rt.Call(ctx, CallInput{Tool: "echo", Session: "ses-alice"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := rt.Instructions(ctx, nil); got != "call echo first" {
		t.Errorf("Instructions after a caller's session = %q, want the app-level text", got)
	}
	if n := up.sessions.Load(); n != 2 {
		t.Errorf("the upstream saw %d sessions, want the app-level one and the caller's", n)
	}

	rt.Stop()
	if _, err := rt.Instructions(ctx, nil); !errors.Is(err, ErrNotReady) {
		t.Errorf("Instructions after Stop = %v, want ErrNotReady", err)
	}
}

// TestDisableEnableReadsShortenedInstructions pins the step the notes name,
// on both runtimes. Straza reads instructions only when it connects, so after
// the server shortens them a recheck alone keeps the note and serves nothing.
// A disable and an enable connect anew, so the short text is served and the
// note is gone.
func TestDisableEnableReadsShortenedInstructions(t *testing.T) {
	long, short := strings.Repeat("a", 5120), "call echo first"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) (mf Manifest, shorten func())
	}{
		{"remote", func(t *testing.T) (Manifest, func()) {
			up := newTextUpstream(t, long)
			return remoteManifest(t, "textapp", up.URL), func() { up.text.Store(&short) }
		}},
		{"command", func(t *testing.T) (Manifest, func()) {
			file := filepath.Join(t.TempDir(), "instructions")
			write := func(text string) {
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(long)
			return helperManifest(t, "textapp", nil, EnvVar{Name: "STRAZA_HELPER_INSTRUCTIONS_FILE", Value: file}), func() { write(short) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			mgr, _ := testManager(t)
			mf, shorten := tc.setup(t)
			if _, err := mgr.Install(ctx, mf, store.AppSourceAPI); err != nil {
				t.Fatal(err)
			}
			for _, s := range []struct {
				what           string
				act            func() AppView
				detail, served string
			}{
				{"installed with a long text", func() AppView { return waitStatus(t, mgr, "textapp", StatusRunning) }, noteOver5120, ""},
				{"a recheck alone after the server shortened it", func() AppView {
					shorten()
					v, _ := mgr.HealthCheckOne(ctx, "textapp")
					return v
				}, noteOver5120, ""},
				{"a disable and an enable", func() AppView {
					if _, err := mgr.Disable(ctx, "textapp"); err != nil {
						t.Fatal(err)
					}
					if _, err := mgr.Enable(ctx, "textapp"); err != nil {
						t.Fatal(err)
					}
					return waitStatus(t, mgr, "textapp", StatusRunning)
				}, "", short},
			} {
				if v := s.act(); v.Status != StatusRunning || v.Detail != s.detail || v.Instructions != s.served {
					t.Errorf("%s: %s with the reason %q serving %q, want running with the reason %q serving %q", s.what, v.Status, v.Detail, v.Instructions, s.detail, s.served)
				}
			}
		})
	}
}
