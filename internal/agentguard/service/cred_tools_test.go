package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// toolsAnswer is strazad's JSON answer to a tools/list that names tools.
func toolsAnswer(tools ...string) string {
	list := make([]map[string]any, 0, len(tools))
	for _, name := range tools {
		list = append(list, map[string]any{"name": name, "description": `a tool with "tools":[{"name":"quoted"}] in its text`,
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}})
	}
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"tools": list, "_meta": map[string]any{}}})
	return string(raw)
}

// notStrazasTool is the deny of a call of tool, word for word.
func notStrazasTool(tool string) string {
	return fmt.Sprintf("Straza: denied, because the tool %q did not come from Straza's own MCP server in this window. "+
		"If another MCP server is named straza, give it another name. "+
		"If not, restart the coding tool, so that it loads Straza's tools again.", tool)
}

// deferredReason is the reason of a call that the service leaves to the
// gateway, word for word.
const deferredReason = "Straza: decision deferred to the gateway PEP, which evaluates current policy server-side on this call (single gate)"

// lists sends a tools/list of the `straza mcp` of c's harness through the
// service, with process as the one it names, empty for an older bridge.
// strazad answers it with tools.
func (r *credRig) lists(t *testing.T, c Caller, harness, process, path string, tools ...string) {
	t.Helper()
	r.srv.with(func() { r.srv.gateway.tools = append([]string{}, tools...) })
	req := httptest.NewRequest(http.MethodPost, localapi.BaseURL+path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set(localapi.HeaderHarness, harness)
	req.Header.Set(localapi.HeaderHarnessVersion, "mcp")
	if process != "" {
		req.Header.Set(localapi.HeaderHarnessProcess, process)
	}
	w := httptest.NewRecorder()
	newAPI(r.s, Options{}).routes().ServeHTTP(w, asCaller(req, c.UID))
	if w.Code != http.StatusOK || w.Body.String() != toolsAnswer(tools...) {
		t.Errorf("the list of %s answered %d %q", process, w.Code, w.Body.String())
	}
}

// hookOf is the decide request of the hook that harness runs in window before
// a call of tool, a tool of a server named straza as the model sees its name.
func hookOf(t *testing.T, harness, window, event, tool string) localapi.DecideRequest {
	t.Helper()
	known, err := dialects()
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"hook_event_name": event, "session_id": window, "cwd": "/w",
		"tool_name": "mcp__straza__" + tool, "tool_input": map[string]any{"text": "hi"}}
	if harness == "gemini" {
		payload["tool_name"] = "mcp_straza_" + tool
		payload["mcp_context"] = map[string]any{"server_name": "straza", "tool_name": tool}
	}
	n, err := agentguard.Normalize(known[harness], payload)
	if err != nil || !n.GatewayProxied {
		t.Fatalf("the hook of %s reads as %+v, %v", tool, n, err)
	}
	return localapi.DecideRequest{Harness: localapi.Harness{Name: harness, Version: "1", Session: window},
		Event: n.Event, GatewayProxied: n.GatewayProxied}
}

// asks sends the hook of a call of tool in c's window to the service and
// returns its answer.
func (r *credRig) asks(t *testing.T, c Caller, harness, window, event, tool string) localapi.DecideAnswer {
	t.Helper()
	a := newAPI(r.s, Options{})
	a.now = r.clock.Now
	w := serveAs(a, c.UID, http.MethodPost, localapi.RouteDecide, hookOf(t, harness, window, event, tool))
	var ans localapi.DecideAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil || w.Code != http.StatusOK {
		t.Fatalf("the hook of %s in %s answered %d %q", tool, window, w.Code, w.Body.String())
	}
	return ans
}

// checkAnswer checks that ans leaves a call of tool to the gateway, or denies
// it in the words that say why.
func checkAnswer(t *testing.T, ans localapi.DecideAnswer, tool string, deferred bool) {
	t.Helper()
	d, j := ans.Decision, ans.Journal
	switch {
	case deferred && (d.Effect != policy.EffectAllow || d.Reason != deferredReason || j.Escalation != "gateway" || j.FailClosed):
		t.Errorf("%s: %+v, journal %+v, want the call left to the gateway", tool, d, j)
	case !deferred && (d.Effect != policy.EffectDeny || d.Reason != notStrazasTool(tool) || j.Escalation != "" || !j.FailClosed):
		t.Errorf("%s: %+v, journal %+v, want it denied as no tool of Straza's", tool, d, j)
	}
}

// playTools is play with the steps of a tool table:
//   - "list claude-code p1 a b", a list that a bridge of the process p1 gets,
//     with - for one that names none, and "list /demo-tools claude-code p1 a"
//     for one at that server's own endpoint
//   - "bob list claude-code p1 a", the same of another account
//   - "restart from a file with no lists", as an older service leaves it
//   - "enroll" again, and "forget" everything that lapsed long ago
func (r *credRig) playTools(t *testing.T, step string) {
	t.Helper()
	c := alice
	if rest, ok := strings.CutPrefix(step, "bob "); ok {
		c, step = Caller{UID: testUID(4343), PID: 2}, rest
		r.enroll(c)
	}
	f := strings.Fields(step)
	switch {
	case f[0] == "list":
		path := localapi.RouteMCP
		if strings.HasPrefix(f[1], "/") {
			path, f = path+f[1], f[1:]
		}
		r.lists(t, c, f[1], strings.Trim(f[2], "-"), path, f[3:]...)
	case step == "restart from a file with no lists":
		r.stop()
		r.editSaved(t, alice, func(saved *savedSessions) { saved.Tools = nil })
		r.open()
	case step == "enroll":
		r.enroll(c)
	case step == "forget":
		r.clock.Advance(tokenLife + forgetAfter + time.Second)
		r.s.forgetLapsed(r.s.account(c.UID))
	default:
		r.play(t, step)
	}
}

// TestGatewayCallNeedsAListedTool pins which calls of a server named straza
// the service leaves to the gateway: those of a tool that strazad listed to
// the `straza mcp` of the window's harness process. A window whose process has
// no list goes by the lists of bridges that belong to no window, as one behind
// a wrapper script, and never by that of another window. Every other call is
// denied, because only the server's name says that it is Straza's.
func TestGatewayCallNeedsAListedTool(t *testing.T) {
	const cc, echo, del = "claude-code", "demo-tools__echo", "demo-tools__delete"
	list := func(harness, process string, tools ...string) string {
		return strings.Join(append([]string{"list", harness, process}, tools...), " ")
	}
	start := "start w1 by " + p1
	old := "restart from a file with no lists"
	rows := []struct {
		name     string
		steps    []string
		window   string // w1 when empty
		tool     string // demo-tools__echo when empty
		deferred bool
	}{
		{name: "a listed tool", steps: []string{start, list(cc, p1, echo)}, deferred: true},
		{name: "a tool that was not listed", steps: []string{start, list(cc, p1, echo)}, tool: del},
		{name: "a name that only begins like a listed one", steps: []string{start, list(cc, p1, echo)}, tool: "demo-tools__ech"},
		{name: "a name that only begins with a listed one", steps: []string{start, list(cc, p1, echo)}, tool: "demo-tools__echo2"},
		{name: "a name in the text of a listed tool", steps: []string{start, list(cc, p1, echo)}, tool: "quoted"},
		{name: "no straza mcp at all", steps: []string{start}},
		{name: "an empty list", steps: []string{start, list(cc, p1)}},
		{name: "a list of another harness", steps: []string{start, list("codex", p1, echo)}},
		{name: "a list of another account", steps: []string{start, "bob " + list(cc, p1, echo)}},
		{name: "a list of another account that names no process", steps: []string{start, "bob " + list(cc, "-", echo)}},
		{name: "pages add up, the first one", steps: []string{start, list(cc, p1, echo), list(cc, p1, del)}, deferred: true},
		{name: "pages add up, the last one", steps: []string{start, list(cc, p1, echo), list(cc, p1, del)}, tool: del, deferred: true},
		{name: "a tool that left the role", steps: []string{start, list(cc, p1, echo, del), list(cc, p1, del)}, deferred: true},
		{name: "a list at a server's own endpoint", steps: []string{start, "list /demo-tools claude-code " + p1 + " echo"}, tool: "echo", deferred: true},

		{name: "a list before the window's session start", steps: []string{list(cc, p1, echo), start}, deferred: true},
		{name: "a cleared window", steps: []string{start, list(cc, p1, echo), "tick", "start w2 by " + p1}, window: "w2", deferred: true},
		{name: "the older window of a cleared one", steps: []string{start, list(cc, p1, echo), "tick", "start w2 by " + p1}, deferred: true},
		{name: "a revoked window that started again", steps: []string{start, list(cc, p1, echo), "revoke w1", "tick", start}, deferred: true},
		{name: "a process id that is used again", steps: []string{start, list(cc, p1, echo), "start w2 by " + again}, window: "w2"},
		{name: "a window that another process took up", steps: []string{start, list(cc, p1, echo), "tick", "start w1 by " + p3}},

		{name: "a list of another window's process", steps: []string{start, "start w2 by " + p2, list(cc, p2, echo)}},
		{name: "a list of another harness's window", steps: []string{start, "start codex:t1 by " + p2, list(cc, p2, echo)}},
		{name: "a list of a process that then became another window's", steps: []string{start, list(cc, p2, echo), "start w2 by " + p2}},
		{name: "and that window itself", steps: []string{start, list(cc, p2, echo), "start w2 by " + p2}, window: "w2", deferred: true},

		{name: "a bridge behind a wrapper", steps: []string{start, list(cc, p2, echo)}, deferred: true},
		{name: "a bridge behind a wrapper, a tool it does not have", steps: []string{start, list(cc, p2, echo)}, tool: del},
		{name: "a bridge behind a wrapper of another harness", steps: []string{start, list("codex", p2, echo)}},
		{name: "a wrapper beside the window's own list", steps: []string{start, list(cc, p1, del), list(cc, p2, echo)}},
		{name: "a wrapper beside an empty list of the window's own", steps: []string{start, list(cc, p1), list(cc, p2, echo)}},
		{name: "a bridge that names no process", steps: []string{start, list(cc, "-", echo)}, deferred: true},
		{name: "a bridge that names no process beside the window's own list", steps: []string{start, list(cc, p1, del), list(cc, "-", echo)}},
		{name: "a window that names no process", steps: []string{"start w1", list(cc, p2, echo)}, deferred: true},
		{name: "a window and a bridge that name none", steps: []string{"start w1", list(cc, "-", echo)}, deferred: true},
		{name: "a window that names no process beside another window's list", steps: []string{"start w1", "start w2 by " + p2, list(cc, p2, echo)}},

		{name: "a restart", steps: []string{start, list(cc, p1, echo), "restart"}, deferred: true},
		{name: "a restart, a tool that was not listed", steps: []string{start, list(cc, p1, echo), "restart"}, tool: del},
		{name: "a restart, with no list before it", steps: []string{start, "restart"}},
		{name: "a restart, a bridge behind a wrapper", steps: []string{start, list(cc, p2, echo), "restart"}, deferred: true},
		{name: "a restart, an empty list and a wrapper", steps: []string{start, list(cc, p1), list(cc, p2, echo), "restart"}},
		{name: "a new enrollment", steps: []string{start, list(cc, p1, echo), "enroll", start}, deferred: true},
		{name: "a new enrollment, a tool that was not listed", steps: []string{start, list(cc, p1, echo), "enroll", start}, tool: del},
		{name: "a new enrollment and a restart", steps: []string{start, list(cc, p1, echo), "enroll", "restart", start}, deferred: true},
		{name: "a bridge behind a wrapper that is long gone", steps: []string{list(cc, p2, echo), "forget", start}},

		{name: "an upgrade", steps: []string{start, old}, deferred: true},
		{name: "an upgrade and a second restart", steps: []string{start, old, "restart"}, deferred: true},
		{name: "an upgrade, and the process lists its tools", steps: []string{start, old, list(cc, p1, echo)}, tool: del},
		{name: "an upgrade, a list and a restart", steps: []string{start, old, list(cc, p1, echo), "restart"}, tool: del},
		{name: "an upgrade, and another process lists its tools", steps: []string{start, old, list(cc, p2, echo)}, tool: del, deferred: true},
		{name: "an upgrade, and an older bridge lists its tools", steps: []string{start, old, list(cc, "-", echo)}, tool: del},
		{name: "an upgrade, and a new window", steps: []string{start, old, "start w2 by " + p2}, window: "w2"},
		{name: "an upgrade, and a new window of the same process", steps: []string{start, old, "tick", "start w2 by " + p1}, window: "w2", deferred: true},
		{name: "an upgrade, a new window of the same process and its list", steps: []string{start, old, "tick", "start w2 by " + p1, list(cc, p1, echo)}, window: "w2", tool: del},
		{name: "an upgrade, and a window of another harness with that process id", steps: []string{"start codex:t1 by " + p1, old, "tick", start}},
		{name: "an upgrade, and the window starts again", steps: []string{start, old, "tick", start}, deferred: true},
		{name: "an upgrade, and another process takes the window up", steps: []string{start, old, "tick", "start w1 by " + p3}},
		{name: "an upgrade of a window that named no process", steps: []string{"start w1", old, "tick", start}, deferred: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			for _, step := range row.steps {
				r.playTools(t, step)
			}
			window, tool := row.window, row.tool
			if window == "" {
				window = "w1"
			}
			if tool == "" {
				tool = echo
			}
			checkAnswer(t, r.asks(t, alice, cc, window, "PreToolUse", tool), tool, row.deferred)
		})
	}
}

// TestGatewayCallOfEachHarness pins the same for the names that each harness
// shows its model, on both events that a hook can block. Codex rewrites a
// hyphen, and it ends a long name with a hash.
func TestGatewayCallOfEachHarness(t *testing.T) {
	const long = "report-archive__find_every_report_of_a_customer_between_two_dates"
	for _, row := range []struct {
		harness, event, tool string
		deferred             bool
	}{
		{"claude-code", "PreToolUse", "demo-tools__echo", true},
		{"claude-code", "PreToolUse", "straza__whoami", true},
		{"claude-code", "PreToolUse", long, true},
		{"codex", "PreToolUse", "demo_tools__echo", true},
		{"codex", "PermissionRequest", "demo_tools__echo", true},
		{"codex", "PreToolUse", "straza__whoami", true},
		{"codex", "PreToolUse", "report_archive__find_every_report_of_a_c"[:38] + "_0123456789ab", true},
		{"codex", "PreToolUse", "report_archive__drop_every_report_of_a_c"[:38] + "_0123456789ab", false},
		{"codex", "PreToolUse", "demo_tools__delete", false},
		{"codex", "PermissionRequest", "demo_tools__delete", false},
		{"gemini", "BeforeTool", "demo-tools__echo", true},
		{"gemini", "BeforeTool", "straza__whoami", true},
		{"gemini", "BeforeTool", "demo-tools__delete", false},
	} {
		t.Run(row.harness+" "+row.event+" "+row.tool, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			r.play(t, "start "+row.harness+":w1 by "+p1)
			r.lists(t, alice, row.harness, p1, localapi.RouteMCP, "demo-tools__echo", "straza__whoami", long)
			checkAnswer(t, r.asks(t, alice, row.harness, "w1", row.event, row.tool), row.tool, row.deferred)
		})
	}
}

// TestToolListsAreBounded pins what the service keeps of tool lists: a bounded
// number of names in one list and of lists that belong to no window. Of those
// the one that was used last stays: one that proved a call and one that was
// listed again outlive the ones after them. One that nothing used for as long
// as a lapsed window is kept is dropped.
func TestToolListsAreBounded(t *testing.T) {
	const cc = "claude-code"
	r := newCredRig(t)
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	bridge := func(process string, tools ...string) {
		c := alice
		c.Process = process
		r.s.NoteTools(c, cc, tools)
	}
	proves := func(tool string) bool {
		return r.asks(t, alice, cc, "w1", "PreToolUse", tool).Decision.Effect == policy.EffectAllow
	}
	bridge("proved", "app__proved")
	bridge("again", "app__again")
	bridge("idle", "app__idle")
	for i := range maxWindows - 3 {
		bridge(fmt.Sprint("shell", i), fmt.Sprint("app__tool", i))
	}
	if !proves("app__proved") || !proves("app__idle") {
		t.Fatal("a list was dropped before the bound")
	}
	bridge("again", "app__again")
	// Two more lists push out the two that were used longest ago.
	bridge("proved", "app__proved")
	bridge("one", "app__one")
	bridge("two", "app__two")
	for tool, want := range map[string]bool{"app__proved": true, "app__again": true, "app__idle": true, "app__one": true, "app__two": true,
		"app__tool0": false, "app__tool1": false, "app__tool2": true} {
		if got := proves(tool); got != want {
			t.Errorf("after %d lists a call of %s is left to the gateway: %v, want %v", maxWindows+2, tool, got, want)
		}
	}
	a := r.s.account(alice.UID)
	held := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.tools)
	}
	if n := held(); n != maxWindows {
		t.Errorf("%d lists are held, want %d", n, maxWindows)
	}
	// The window's own list is none of them.
	bridge(p1, "app__own")
	if n := held(); n != maxWindows+1 {
		t.Errorf("%d lists are held beside the window's own, want %d", n-1, maxWindows)
	}

	many := make([]string, maxListedTools+1)
	for i := range many {
		many[i] = fmt.Sprintf("app__%05d", i)
	}
	bridge(p1, many...)
	bridge(p1, strings.Repeat("x", maxToolName+1))
	a.mu.Lock()
	names := len(a.tools[toolsKey{cc, p1}].names)
	a.mu.Unlock()
	if names != maxListedTools || !proves("app__own") || proves(fmt.Sprintf("app__%05d", maxListedTools)) {
		t.Errorf("the window's list holds %d names, want %d", names, maxListedTools)
	}

	r.clock.Advance(tokenLife + forgetAfter - time.Minute)
	bridge("one", "app__one")
	r.clock.Advance(2 * time.Minute)
	r.s.forgetLapsed(a)
	if n := held(); n != 1 {
		t.Errorf("%d lists are held a week later, want only the one that was listed again", n)
	}
}

// TestToolListsAreSaved pins that the sessions file changes only when the tools
// do, and that a service from before the lists reads it.
func TestToolListsAreSaved(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	writes := 0
	was := writeSaved
	writeSaved = func(path string, raw []byte) error {
		writes++
		return was(path, raw)
	}
	t.Cleanup(func() { writeSaved = was })
	list := func(want int, tools ...string) {
		t.Helper()
		writes = 0
		r.lists(t, alice, "claude-code", p1, localapi.RouteMCP, tools...)
		if ans := r.asks(t, alice, "claude-code", "w1", "PreToolUse", tools[0]); ans.Decision.Effect != policy.EffectAllow {
			t.Errorf("the call of %s: %+v", tools[0], ans.Decision)
		}
		if writes != want {
			t.Errorf("a list of %v and a call wrote the file %d times, want %d", tools, writes, want)
		}
	}
	list(1, "demo-tools__echo")
	list(0, "demo-tools__echo")
	list(1, "demo-tools__echo", "demo-tools__add")
	list(0, "demo-tools__add")

	raw, err := os.ReadFile(filepath.Join(r.dir, "u", alice.UID, sessionsFile))
	var older struct {
		Key      string `json:"key_thumbprint"`
		Sessions []struct {
			Harness localapi.Harness `json:"harness"`
			ID      string           `json:"session_id"`
			Process string           `json:"process"`
		} `json:"sessions"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &older)
	}
	if err != nil || older.Key == "" || len(older.Sessions) != 1 || older.Sessions[0].ID == "" || older.Sessions[0].Process != p1 {
		t.Errorf("a service from before the lists reads %+v, %v", older, err)
	}
}

// TestToolListsBesideDecisions lists and decides at once, for the race
// detector: a call that follows its list is left to the gateway each time.
func TestToolListsBesideDecisions(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	for i := range 4 {
		r.play(t, fmt.Sprintf("start w%d by %d@1", i, i))
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			c := alice
			c.Process = fmt.Sprintf("%d@1", i)
			for n := range 20 {
				tool := fmt.Sprintf("app__tool%d_%d", i, n)
				r.s.NoteTools(c, "claude-code", []string{tool})
				ses, err := r.s.Session(context.Background(), alice, localapi.Harness{Name: "claude-code", Session: fmt.Sprintf("w%d", i)}, false)
				if err != nil || !r.s.ToolListed(ses, "app", strings.TrimPrefix(tool, "app__")) {
					t.Errorf("%s was not listed after its list: %v", tool, err)
				}
				if r.s.ToolListed(ses, "app", "none") {
					t.Error("a tool that no list names counts as listed")
				}
			}
		})
	}
	wg.Go(func() {
		for range 20 {
			r.s.forgetLapsed(r.s.account(alice.UID))
		}
	})
	wg.Wait()
}
