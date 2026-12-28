package agentguard

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// TestCodexServedNames pins how Normalize reads the five tools a Codex
// release sends under names of their own: the kind, the text that
// write_stdin types as the command, tagged as an interpreter call when it is
// one, and no path for webrun, even when its input has the key of its kind.
func TestCodexServedNames(t *testing.T) {
	codex := loadTestAdapters(t)["codex"]
	rows := []struct {
		tool  string
		input map[string]any
		want  policy.Event
	}{
		{"collaborationspawn_agent", map[string]any{"message": "opaque"}, policy.Event{Tool: policy.ToolTaskSpawn}},
		{"webrun", map[string]any{"open": []any{map[string]any{"ref_id": "https://example.com"}}}, policy.Event{Tool: policy.ToolNetFetch}},
		{"webrun", map[string]any{"url": "https://example.com"}, policy.Event{Tool: policy.ToolNetFetch}},
		{"write_stdin", map[string]any{"session_id": json.Number("7"), "chars": "rm -rf /\n"}, policy.Event{Tool: policy.ToolShellExec, Command: "rm -rf /\n"}},
		{"write_stdin", map[string]any{"session_id": json.Number("7"), "chars": "python3 -c x"}, policy.Event{Tool: policy.ToolShellExec, Command: "python3 -c x", Interpreter: "python3"}},
		{"write_stdin", map[string]any{"session_id": json.Number("7"), "chars": ""}, policy.Event{Tool: policy.ToolShellExec}},
		{"write_stdin", map[string]any{"command": "not the key of this tool"}, policy.Event{Tool: policy.ToolShellExec}},
		{"list_mcp_resources", map[string]any{"server": "docs"}, policy.Event{Tool: policy.ToolFileRead}},
		{"read_mcp_resource", map[string]any{"server": "docs", "uri": "docs://a"}, policy.Event{Tool: policy.ToolFileRead}},
		// A tool with no entry of its own keeps the keys of its kind.
		{"Bash", map[string]any{"command": "ls", "chars": "x"}, policy.Event{Tool: policy.ToolShellExec, Command: "ls"}},
		{"WebFetch", map[string]any{"url": "https://example.com"}, policy.Event{Tool: policy.ToolNetFetch, Paths: []string{"https://example.com"}}},
	}
	for _, row := range rows {
		n, err := Normalize(codex, map[string]any{"hook_event_name": "PreToolUse", "session_id": "s1", "cwd": "/w",
			"tool_name": row.tool, "tool_input": row.input})
		if err != nil {
			t.Fatalf("%s: %v", row.tool, err)
		}
		row.want.Kind, row.want.Workspace = policy.EventToolPre, "/w"
		if !reflect.DeepEqual(n.Event, row.want) || n.NativeTool != row.tool {
			t.Errorf("%s %v read as %+v native %q, want %+v", row.tool, row.input, n.Event, n.NativeTool, row.want)
		}
	}
}

// TestServedToolNames pins the table strazad puts into a snapshot against
// the embedded dialects: every name of every harness with its kind, own
// input keys only where a name has them, and none of the python kit's
// entries, whose names are Straza's own kinds. Compile takes the table.
func TestServedToolNames(t *testing.T) {
	names, err := ServedToolNames()
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(names)); !slices.Equal(got, []string{"claude-code", "codex", "gemini"}) {
		t.Errorf("harnesses %v, want claude-code, codex and gemini", got)
	}
	for harness, a := range loadTestAdapters(t) {
		if harness != "python-sdk" && !maps.Equal(names[harness].Kinds, a.Tools) {
			t.Errorf("%s: kinds %v, want the dialect's table %v", harness, names[harness].Kinds, a.Tools)
		}
	}
	want := map[string]policy.ToolInputKeys{"write_stdin": {Command: []string{"chars"}}, "webrun": {}}
	if got := names["codex"].Inputs; !reflect.DeepEqual(got, want) {
		t.Errorf("codex input keys %v, want %v", got, want)
	}
	if len(names["claude-code"].Inputs) != 0 || len(names["gemini"].Inputs) != 0 {
		t.Errorf("claude-code and gemini carry input keys %v and %v, want none", names["claude-code"].Inputs, names["gemini"].Inputs)
	}
	snap, err := policy.Compile(policy.CompileInput{LocalDefault: policy.EffectDeny, ToolNames: names})
	if err != nil || !reflect.DeepEqual(snap.ToolNames, names) {
		t.Errorf("Compile answered %v, want it to take the embedded table as it is", err)
	}
}

// without copies a without the tool name, the dialect of a client built
// before the name was added.
func without(a *Adapter, name string) *Adapter {
	old := *a
	old.Tools, old.ToolInputs = maps.Clone(a.Tools), maps.Clone(a.ToolInputs)
	delete(old.Tools, name)
	delete(old.ToolInputs, name)
	return &old
}

// overTheSocket is n as the service receives it from the hook: the decide
// request after its JSON encoding, with the native name put on the event
// the way the service puts it there.
func overTheSocket(t *testing.T, n Normalized) localapi.DecideRequest {
	t.Helper()
	raw, err := json.Marshal(localapi.DecideRequest{Harness: windowOf(n), NativeEvent: n.NativeEvent, Event: n.Event,
		NativeTool: n.NativeTool, ToolInput: n.ToolInput, AgentType: n.AgentType, AgentID: n.AgentID, GatewayProxied: n.GatewayProxied})
	if err != nil {
		t.Fatal(err)
	}
	var req localapi.DecideRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	req.Event.NativeTool = req.NativeTool
	return req
}

// servedInputs are tool inputs that differ in what the reading makes of
// them. key stands for the first command key and the first path key of the
// tool, so each case reaches every tool.
var servedInputs = map[string]string{
	"no input":                     ``,
	"an empty input":               `{}`,
	"a text":                       `{"KEY":"rm -rf /tmp/x"}`,
	"an interpreter":               `{"KEY":"FOO=1 python3 -c 'print(1)'"}`,
	"an empty text":                `{"KEY":""}`,
	"a number":                     `{"KEY":9007199254740993}`,
	"null":                         `{"KEY":null}`,
	"a list of texts":              `{"KEY":["/w/a","","/w/b"]}`,
	"a list that is mixed":         `{"KEY":["/w/a",7,{"x":1}]}`,
	"numbers beside the key":       `{"KEY":"/w/a","big":9007199254740993,"exp":1e400,"frac":0.10}`,
	"characters JSON may escape":   `{"KEY":"a && b <c> \u2028 \u00e9 \ud83d\ude00 \u0000","z":"</script>"}`,
	"a broken character":           `{"KEY":"\ud800 x"}`,
	"the same member twice":        `{"KEY":"first","KEY":"second"}`,
	"keys that need sorting":       `{"zz":1,"KEY":"/w/a","aa":{"y":1,"b":2}}`,
	"a long text":                  `{"KEY":"` + strings.Repeat("ab<é", 6000) + `","note":"kept"}`,
	"a long text beside the key":   `{"KEY":"/w/a","content":"` + strings.Repeat("x", 20000) + `"}`,
	"more values than a cut keeps": `{"KEY":"/w/a","list":[` + strings.Repeat("1,", 9000) + `1]}`,
	"a deep value":                 `{"KEY":"/w/a","deep":` + strings.Repeat("[", 200) + strings.Repeat("]", 200) + `}`,
}

// TestServedNameReadsAsCompiledIn is the property the approval key stands
// on: for every name of every embedded table, a client that has the name
// compiled in and one that learned it from the snapshot give the same
// event, the same native name and the same tool input, whatever the input
// is. A client that differed in one byte would open a second approval for a
// call a person approved.
func TestServedNameReadsAsCompiledIn(t *testing.T) {
	names, err := ServedToolNames()
	if err != nil {
		t.Fatal(err)
	}
	for harness, a := range loadTestAdapters(t) {
		if a.Fields.NativeTool != "" {
			continue // TestServedNamesLeftAlone covers the python kit.
		}
		for name, kind := range a.Tools {
			keys := []string{"command"}
			own := names[harness].Inputs[name]
			keys = append(append(keys, own.Command...), own.Paths...)
			keys = append(append(keys, a.ToolInputs[kind]["command"]...), a.ToolInputs[kind]["paths"]...)
			slices.Sort(keys)
			for _, key := range slices.Compact(keys) {
				for label, input := range servedInputs {
					for native, event := range a.Events {
						if event != policy.EventToolPre && event != policy.EventPermissionRequest {
							continue
						}
						body := `{"hook_event_name":"` + native + `","session_id":"s1","cwd":"/w","agent_id":"a1","tool_name":"` + name + `"`
						if input != "" {
							body += `,"tool_input":` + strings.ReplaceAll(input, "KEY", key)
						}
						payload, err := ParsePayload([]byte(body + "}"))
						if err != nil {
							t.Fatal(err)
						}
						compiled, err := Normalize(a, payload)
						if err != nil {
							t.Fatal(err)
						}
						old := without(a, name)
						plain, err := Normalize(old, payload)
						if err != nil {
							t.Fatal(err)
						}
						sent := overTheSocket(t, plain)
						if sent.Event.Tool != policy.ToolOther || sent.Event.ToolName != name {
							t.Fatalf("%s %s: the older client sent %+v, want other with the tool's name", harness, name, sent.Event)
						}
						got, ok := old.ReadServed(names[harness], sent)
						want := overTheSocket(t, compiled)
						if !ok || !reflect.DeepEqual(got, want) {
							t.Fatalf("%s %s with %s in %s: read as\n%+v %+v (%v)\nwant what a client with the name compiled in sends\n%+v %+v",
								harness, name, label, key, got, got.ToolInput, ok, want, want.ToolInput)
						}
					}
				}
			}
		}
	}
}

// TestServedNamesLeftAlone pins every call the reading must not touch: a
// name the client's own table knows, one the snapshot's table does not, a
// call the gateway decides, an MCP call, a classified call, a nameless
// tool, a tool of the python kit, and an input that is no JSON object, which
// no hook sends and whose command the rules could not see.
func TestServedNamesLeftAlone(t *testing.T) {
	adapters := loadTestAdapters(t)
	table := policy.HarnessToolNames{Kinds: map[string]string{"new_shell": policy.ToolShellExec, "Bash": policy.ToolFileRead}}
	other := func(name string) localapi.DecideRequest {
		return localapi.DecideRequest{Harness: localapi.Harness{Name: "codex", Session: "w1"},
			Event: policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolOther, ToolName: name, Args: json.RawMessage(`{"command":"ls"}`)}}
	}
	with := func(edit func(*localapi.DecideRequest)) localapi.DecideRequest {
		req := other("new_shell")
		edit(&req)
		return req
	}
	rows := []struct {
		name  string
		a     *Adapter
		req   localapi.DecideRequest
		reads bool
	}{
		{"a name only the snapshot knows", adapters["codex"], other("new_shell"), true},
		{"a name the client knows", adapters["codex"], other("Bash"), false},
		{"a name neither knows", adapters["codex"], other("newer_shell"), false},
		{"a tool with no name", adapters["codex"], other(""), false},
		{"a call the gateway decides", adapters["codex"], with(func(r *localapi.DecideRequest) { r.GatewayProxied = true }), false},
		{"an MCP call", adapters["codex"], with(func(r *localapi.DecideRequest) { r.Event.Tool, r.Event.App = policy.ToolMCPCall, "docs" }), false},
		{"a classified call", adapters["codex"], with(func(r *localapi.DecideRequest) { r.Event.Tool = policy.ToolFileRead }), false},
		{"a tool of the python kit", adapters["python-sdk"], other("new_shell"), false},
		{"an input that is a list", adapters["codex"], with(func(r *localapi.DecideRequest) { r.Event.Args = json.RawMessage(`["ls"]`) }), false},
		{"an input that is null", adapters["codex"], with(func(r *localapi.DecideRequest) { r.Event.Args = json.RawMessage(`null`) }), false},
		{"an input that is not JSON", adapters["codex"], with(func(r *localapi.DecideRequest) { r.Event.Args = json.RawMessage(`{"command":`) }), false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, ok := row.a.ReadServed(table, row.req)
			if ok != row.reads {
				t.Fatalf("read = %v, want %v (%+v)", ok, row.reads, got.Event)
			}
			if !ok && !reflect.DeepEqual(got, row.req) {
				t.Errorf("a call left alone changed to %+v, want %+v", got, row.req)
			}
		})
	}
	// What the caller put on an unclassified event beside its name and input
	// does not survive, because Normalize never puts it there.
	forged := with(func(r *localapi.DecideRequest) {
		r.Event.Command, r.Event.Argv, r.Event.Paths, r.Event.Interpreter, r.Event.Granted = "true", []string{"true"}, []string{"/w"}, "sh", true
		r.Event.Workspace = "/w"
	})
	got, ok := adapters["codex"].ReadServed(table, forged)
	want := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "ls", Workspace: "/w", NativeTool: "new_shell"}
	if !ok || !reflect.DeepEqual(got.Event, want) {
		t.Errorf("read %+v, want %+v", got.Event, want)
	}
}
