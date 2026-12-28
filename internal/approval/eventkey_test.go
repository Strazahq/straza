package approval

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// --- v2 ---

func mustKeyV2(t *testing.T, ev policy.Event, binding string) string {
	t.Helper()
	k, err := EventKeyV2(ev, binding, Input{})
	if err != nil {
		t.Fatalf("EventKeyV2: %v", err)
	}
	return k
}

// digestOf is the input digest of a tool input sent whole: "sha256:" and
// the hex SHA-256 of its text.
func digestOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// shown is the Input of a tool input sent whole, whose digest is d.
func shown(d string) Input { return Input{Shown: d} }

func mustKeyInput(t *testing.T, ev policy.Event, binding string, input Input) string {
	t.Helper()
	k, err := EventKeyV2(ev, binding, input)
	if err != nil {
		t.Fatalf("EventKeyV2(%+v, %q): %v", ev, input, err)
	}
	return k
}

// TestEventKeyV2Format pins the tagged key shape: the version and effective
// scope ride inside the stored string, so every grant records its version by
// construction and binding_scope derives from the key itself (no migration).
func TestEventKeyV2Format(t *testing.T) {
	mcp := policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"user":"bob"}`)}
	k := mustKeyV2(t, mcp, policy.ApproveBindingCall)
	if !strings.HasPrefix(k, "v2:call:sha256:") || len(k) != len("v2:call:sha256:")+64 {
		t.Fatalf("call key format = %q", k)
	}
	kt := mustKeyV2(t, mcp, policy.ApproveBindingTool)
	if !strings.HasPrefix(kt, "v2:tool:sha256:") || len(kt) != len("v2:tool:sha256:")+64 {
		t.Fatalf("tool key format = %q", kt)
	}
	if k == kt {
		t.Fatal("call and tool scopes hashed identically")
	}
}

// TestEventKeyV2MCPBinding pins the mcp.call semantics: under binding call the
// canonicalized args fold into the key (wire noise collapses, real differences
// split); under binding tool (or when the args were never observed) the key
// covers tool identity only and says so in its tag.
func TestEventKeyV2MCPBinding(t *testing.T) {
	base := policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"force":true,"user":"bob"}`)}
	baseKey := mustKeyV2(t, base, policy.ApproveBindingCall)

	tests := []struct {
		name    string
		ev      policy.Event
		binding string
		same    bool
	}{
		{"identical", policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"force":true,"user":"bob"}`)}, policy.ApproveBindingCall, true},
		{"key order noise", policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"user":"bob","force":true}`)}, policy.ApproveBindingCall, true},
		{"whitespace noise", policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte("{ \"force\" : true ,\n\"user\" : \"bob\" }")}, policy.ApproveBindingCall, true},
		{"justification noise", policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"_straza_justification":"cleanup","force":true,"user":"bob"}`)}, policy.ApproveBindingCall, true},
		{"different args", policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"force":true,"user":"ceo"}`)}, policy.ApproveBindingCall, false},
		{"different tool", policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "enable_user", Args: []byte(`{"force":true,"user":"bob"}`)}, policy.ApproveBindingCall, false},
		{"tool binding ignores args", policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"force":true,"user":"bob"}`)}, policy.ApproveBindingTool, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mustKeyV2(t, tc.ev, tc.binding)
			if (got == baseKey) != tc.same {
				t.Errorf("key same=%v (got %q vs base %q)", got == baseKey, got, baseKey)
			}
		})
	}

	// Tool scope collapses arg differences: any args, no args, one key.
	toolA := mustKeyV2(t, policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"user":"bob"}`)}, policy.ApproveBindingTool)
	toolB := mustKeyV2(t, policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user", Args: []byte(`{"user":"ceo"}`)}, policy.ApproveBindingTool)
	if toolA != toolB {
		t.Error("binding tool split on args")
	}
}

// TestEventKeyV2UnobservedArgsDegrade: an mcp.call whose args were never
// observed (nil: old client, argless dialect) cannot bind what the server
// never saw. Under binding call it honestly degrades to the SAME tool-scoped
// key an explicit binding:tool rule mints; a tool-scoped grant authorizes
// any-args by explicit human decision, so the alias is within what was
// approved. An OBSERVED empty object is the exact no-argument call and stays
// call-scoped.
func TestEventKeyV2UnobservedArgsDegrade(t *testing.T) {
	identity := policy.Event{Tool: policy.ToolMCPCall, App: "github", ToolName: "list_repos"}
	degraded := mustKeyV2(t, identity, policy.ApproveBindingCall) // Args nil
	explicit := mustKeyV2(t, identity, policy.ApproveBindingTool)
	if degraded != explicit {
		t.Errorf("degraded key %q != explicit tool key %q", degraded, explicit)
	}
	if !strings.HasPrefix(degraded, "v2:tool:") {
		t.Errorf("degraded key not tool-tagged: %q", degraded)
	}
	observed := policy.Event{Tool: policy.ToolMCPCall, App: "github", ToolName: "list_repos", Args: []byte(`{}`)}
	k := mustKeyV2(t, observed, policy.ApproveBindingCall)
	if !strings.HasPrefix(k, "v2:call:") {
		t.Errorf("observed-empty args degraded: %q", k)
	}
}

// TestEventKeyV2Shell: non-mcp lanes always bind the concrete call; the
// binding knob is consulted for mcp.call only.
func TestEventKeyV2Shell(t *testing.T) {
	sh := policy.Event{Tool: policy.ToolShellExec, Command: "deploy prod"}
	k := mustKeyV2(t, sh, policy.ApproveBindingTool)
	if !strings.HasPrefix(k, "v2:call:") {
		t.Errorf("shell key = %q, want call scope regardless of binding", k)
	}
	other := mustKeyV2(t, policy.Event{Tool: policy.ToolShellExec, Command: "deploy staging"}, policy.ApproveBindingCall)
	if k == other {
		t.Error("different commands hashed identically")
	}
}

// TestEventKeyV2UnclassifiedToolBindsArgs pins the key of a hold on a
// harness tool Straza does not classify: it binds the exact arguments the
// client forwarded, whatever the rule's binding says, as every lane but
// mcp.call binds its concrete call. A client that forwards no arguments
// keeps the key it had before, the one of the observed call with none, so
// an approval it opened still matches its retry.
func TestEventKeyV2UnclassifiedToolBindsArgs(t *testing.T) {
	ev := func(args string) policy.Event {
		e := policy.Event{Tool: policy.ToolOther, ToolName: "refund_order"}
		if args != "" {
			e.Args = []byte(args)
		}
		return e
	}
	a := mustKeyV2(t, ev(`{"order":"A-1"}`), policy.ApproveBindingCall)
	rows := []struct {
		name    string
		ev      policy.Event
		binding string
		same    bool // the key equals a's
	}{
		{"the same arguments in another key order", ev(` { "order" : "A-1" } `), policy.ApproveBindingCall, true},
		{"other arguments", ev(`{"order":"B-2"}`), policy.ApproveBindingCall, false},
		{"no arguments observed", ev(""), policy.ApproveBindingCall, false},
		{"binding tool does not widen it", ev(`{"order":"B-2"}`), policy.ApproveBindingTool, false},
	}
	for _, row := range rows {
		k := mustKeyV2(t, row.ev, row.binding)
		if !strings.HasPrefix(k, "v2:call:") || (k == a) != row.same {
			t.Errorf("%s: key %q against %q, want call scope and equal=%v", row.name, k, a, row.same)
		}
	}
	if none, empty := mustKeyV2(t, ev(""), policy.ApproveBindingCall), mustKeyV2(t, ev(`{}`), policy.ApproveBindingCall); none != empty {
		t.Errorf("a client that forwards no arguments keys %q, the observed empty call %q, want the same key", none, empty)
	}
}

// TestEventKeyV2MalformedArgs: ambiguous args (dup keys, bad JSON) error so
// the PEP denies fail-closed, never a part-read hash.
func TestEventKeyV2MalformedArgs(t *testing.T) {
	for _, raw := range []string{`{"a":1,"a":2}`, `{"a":`, `[1]`} {
		ev := policy.Event{Tool: policy.ToolMCPCall, App: "x", ToolName: "y", Args: []byte(raw)}
		if _, err := EventKeyV2(ev, policy.ApproveBindingCall, Input{}); err == nil {
			t.Errorf("args %q: want error", raw)
		}
	}
}

func TestBindingScopeForKey(t *testing.T) {
	tests := []struct{ key, want string }{
		{"v2:call:sha256:" + strings.Repeat("a", 64), BindingCall},
		{"v2:tool:sha256:" + strings.Repeat("a", 64), BindingToolIdentity},
		{"v2:paths:sha256:" + strings.Repeat("a", 64), BindingPaths},
		{"sha256:" + strings.Repeat("a", 64), ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := BindingScopeForKey(tc.key); got != tc.want {
			t.Errorf("BindingScopeForKey(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
}

// TestHashPrefixV2: the visible 12-hex tag parses from both key formats.
func TestHashPrefixV2(t *testing.T) {
	hexs := strings.Repeat("ab", 32)
	for _, key := range []string{"sha256:" + hexs, "v2:call:sha256:" + hexs, "v2:tool:sha256:" + hexs, "v2:paths:sha256:" + hexs} {
		if got := HashPrefix(key); got != hexs[:12] {
			t.Errorf("HashPrefix(%q) = %q, want %q", key, got, hexs[:12])
		}
	}
	if got := HashPrefix("v2:call:sha256:short"); got != "" {
		t.Errorf("short digest prefix = %q, want empty", got)
	}
}

// TestEventKeyGolden pins today's key bytes: a key without an object, from
// EventKeyV2 or from EventKeyObject with a zero Object, never changes, so every
// stored grant keeps matching after the object joins the preimage. The keys
// of mcp.call, other and a shell call with a command also ignore an input
// digest, the harness tool name and the folder. The file.write rows pin the
// key of a call bound with its input sent whole, and with its input sent
// shortened under the client's hash, that no call of the five kinds binds
// its input to one fixed key, and the key of a path that an approval shows
// as it was sent.
func TestEventKeyGolden(t *testing.T) {
	pr := policy.Event{Tool: policy.ToolMCPCall, App: "ghapp", ToolName: "pr_create", Args: []byte(`{"repo":"Strazahq/pay-api","title":"x"}`)}
	refund := policy.Event{Tool: policy.ToolOther, ToolName: "refund_order", Args: []byte(`{"order":"A-1","amount":5}`), NativeTool: "refund_order", Workspace: "/w"}
	refundBare := policy.Event{Tool: policy.ToolOther, ToolName: "refund_order", NativeTool: "refund_order", Workspace: "/w"}
	write := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolFileWrite, Paths: []string{"/w/b.txt"}, Workspace: "/w", NativeTool: "Write"}
	d1 := digestOf(`{"content":"bravo","file_path":"/w/b.txt"}`)
	whole := digestOf(`{"content":"bravo and more","file_path":"/w/b.txt"}`)
	at := func(folder, path string) policy.Event {
		return policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolFileWrite, Paths: []string{path}, Workspace: folder, NativeTool: "Write"}
	}
	tests := []struct {
		name    string
		ev      policy.Event
		binding string
		input   Input
		want    string
	}{
		{"mcp call scope", pr, policy.ApproveBindingCall, Input{}, "v2:call:sha256:7d41176bdd23be741183dd8f0e898f513a07071709d28dde9e0d38b60250c731"},
		{"mcp tool scope", pr, policy.ApproveBindingTool, Input{}, "v2:tool:sha256:07ba99c0dd68fba3e2f692252777c5c99f9635077efdbd9d2d758a1aefe1c100"},
		{"mcp unobserved args", policy.Event{Tool: policy.ToolMCPCall, App: "ghapp", ToolName: "pr_create"}, policy.ApproveBindingCall, Input{}, "v2:tool:sha256:07ba99c0dd68fba3e2f692252777c5c99f9635077efdbd9d2d758a1aefe1c100"},
		{"shell", policy.Event{Tool: policy.ToolShellExec, Command: "deploy prod", Argv: []string{"deploy", "prod"}}, policy.ApproveBindingCall, Input{}, "v2:call:sha256:76b1e41b4388e821ea7772227199f0f723d294997d2a7897d29eda038c6d7caf"},
		{"other with arguments", refund, policy.ApproveBindingCall, Input{}, "v2:call:sha256:93b9ba9c0df23aa46efddc017f59e1bd71ddfa4a647a90e9e5440dc5c561223c"},
		{"other with no arguments", refundBare, policy.ApproveBindingCall, Input{}, "v2:call:sha256:f0afe51eb5a0ea629133b4623e6513c7586c97d9a1d70ac10810c78218cdd76b"},
		{"file.write with paths and input", write, policy.ApproveBindingCall, shown(d1), "v2:call:sha256:55468ac160907d887d088bf0602b7cfeb2ae2a3edbd327cc4add8ae1e4d7289f"},
		{"file.write of a path with backslashes", at("/home/a/proj", `/home/a/.config/autostart/x\..\..\..\proj\n.desktop`), policy.ApproveBindingCall, shown(d1), "v2:call:sha256:35e18174bbf88f272b8ec1e3ba40f6f7988adaa4e3fb933925ca223649456dd5"},
		{"file.write of a path with ..", at("/w", "/w/link/../b.txt"), policy.ApproveBindingCall, shown(d1), "v2:call:sha256:55468ac160907d887d088bf0602b7cfeb2ae2a3edbd327cc4add8ae1e4d7289f"},
		{"file.write of a Windows path", at(`C:\w`, `C:\w\sub\..\b.txt`), policy.ApproveBindingCall, shown(d1), "v2:call:sha256:6724707b84150938bfe204fc1f5743343111b1cba6a3c0581bf3986930b8b9b4"},
		{"file.write of a path on a share", at(`\\srv\share`, `\\srv\share\b.txt`), policy.ApproveBindingCall, shown(d1), "v2:call:sha256:f511d2cd70696d582ecaa2399cc718bd2c4b31f16874aea5ad44a4a558d24f8c"},
		{"file.write with a shortened input and its hash", write, policy.ApproveBindingCall, Input{Shown: d1, Hash: whole}, "v2:call:sha256:fef4dd3cf0c812176394fd8a58e9a69d842b0276879d75c78ee7c04d937840a2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustKeyInput(t, tc.ev, tc.binding, tc.input); got != tc.want {
				t.Errorf("EventKeyV2 = %q, want %q", got, tc.want)
			}
			if tc.input != (Input{}) {
				return
			}
			got, err := EventKeyObject(tc.ev, tc.binding, Object{})
			if err != nil {
				t.Fatalf("EventKeyObject: %v", err)
			}
			if got != tc.want {
				t.Errorf("EventKeyObject zero = %q, want %q", got, tc.want)
			}
			for _, in := range []Input{shown(d1), {Shown: d1, Hash: whole}} {
				if got := mustKeyInput(t, tc.ev, tc.binding, in); got != tc.want {
					t.Errorf("EventKeyV2 with the input %+v = %q, want %q", in, got, tc.want)
				}
			}
		})
	}

	pre := `{"v":2,"binding":"call","tool":"file.write","app":"","toolName":"","command":"","argv":null,"args":{}}`
	fire := "v2:call:sha256:e2df39757bca6b84ac832d36c10d7b69ec3ec7aa9fc9d19c7643b2ce8cf9dc51"
	if got := "v2:call:" + digestOf(pre); got != fire {
		t.Fatalf("the constant file key is %q, want %q", got, fire)
	}
	for _, kind := range []string{policy.ToolFileRead, policy.ToolFileWrite, policy.ToolFileEdit, policy.ToolNetFetch, policy.ToolTaskSpawn} {
		for _, ev := range []policy.Event{
			{Tool: kind},
			{Kind: policy.EventToolPre, Tool: kind, Paths: []string{"/w/b.txt"}, Workspace: "/w", NativeTool: "Write"},
		} {
			if got := mustKeyInput(t, ev, policy.ApproveBindingCall, shown(d1)); got == fire {
				t.Errorf("%+v with an input keys to the constant file key %q", ev, got)
			}
		}
	}
}

// TestEventKeyLocalToolBindsCall pins the key of a held file, fetch or
// subagent call from a client that sent its input: it binds the bound paths
// or the folder, the harness tool and the input digest, so an approval of
// one call is never spent on another file, other content or another tool.
func TestEventKeyLocalToolBindsCall(t *testing.T) {
	d1 := digestOf(`{"content":"bravo","file_path":"/w/b.txt"}`)
	d2 := digestOf(`{"content":"bravo2","file_path":"/w/b.txt"}`)
	dp := digestOf(`{"pattern":"x"}`)
	type call struct {
		ev      policy.Event
		input   Input
		binding string
	}
	ev := func(tool, native, ws, command string, paths ...string) policy.Event {
		return policy.Event{Kind: policy.EventToolPre, Tool: tool, NativeTool: native, Workspace: ws, Command: command, Paths: paths}
	}
	write := func(p, ws, native string) policy.Event { return ev(policy.ToolFileWrite, native, ws, "", p) }
	base := call{ev: write("/w/b.txt", "/w", "Write"), input: shown(d1)}
	rows := []struct {
		name string
		a, b call
		same bool
	}{
		{"the identical call", base, call{ev: write("/w/b.txt", "/w", "Write"), input: shown(d1)}, true},
		{"another file", base, call{ev: write("/w/c.txt", "/w", "Write"), input: shown(d1)}, false},
		{"other content", base, call{ev: write("/w/b.txt", "/w", "Write"), input: shown(d2)}, false},
		{"another harness tool of the kind", base, call{ev: write("/w/b.txt", "/w", "EnterWorktree"), input: shown(d1)}, false},
		{"a relative path resolved in its folder", base, call{ev: write("b.txt", "/w", "Write"), input: shown(d1)}, true},
		{"an absolute path from another folder", base, call{ev: write("/w/b.txt", "/v", "Write"), input: shown(d1)}, true},
		{"binding tool does not widen it", base, call{ev: write("/w/b.txt", "/w", "Write"), input: shown(d1), binding: policy.ApproveBindingTool}, true},
		{"a relative path in two folders", call{ev: write("b.txt", "/w", "Write"), input: shown(d1)}, call{ev: write("b.txt", "/v", "Write"), input: shown(d1)}, false},
		{"a Grep with no path in two folders", call{ev: ev(policy.ToolFileRead, "Grep", "/w", ""), input: shown(dp)}, call{ev: ev(policy.ToolFileRead, "Grep", "/v", ""), input: shown(dp)}, false},
		{"a WebFetch of two addresses", call{ev: ev(policy.ToolNetFetch, "WebFetch", "/w", "", "https://a"), input: shown(d1)}, call{ev: ev(policy.ToolNetFetch, "WebFetch", "/w", "", "https://b"), input: shown(d1)}, false},
		{"a WebFetch of one address from two folders", call{ev: ev(policy.ToolNetFetch, "WebFetch", "/w", "", "https://a"), input: shown(d1)}, call{ev: ev(policy.ToolNetFetch, "WebFetch", "/v", "", "https://a"), input: shown(d1)}, true},
		{"a WebSearch with two inputs", call{ev: ev(policy.ToolNetFetch, "WebSearch", "/w", ""), input: shown(d1)}, call{ev: ev(policy.ToolNetFetch, "WebSearch", "/w", ""), input: shown(d2)}, false},
		{"a Task with two prompts", call{ev: ev(policy.ToolTaskSpawn, "Task", "/w", "general-purpose"), input: shown(d1)}, call{ev: ev(policy.ToolTaskSpawn, "Task", "/w", "general-purpose"), input: shown(d2)}, false},
		{"a shortened input against the same text sent whole", base, call{ev: write("/w/b.txt", "/w", "Write"), input: Input{Shown: d1, Hash: d2}}, false},
		{"a shortened input whose hash equals its text's digest", base, call{ev: write("/w/b.txt", "/w", "Write"), input: Input{Shown: d1, Hash: d1}}, false},
		{"one hash under two shortened texts", call{ev: write("/w/b.txt", "/w", "Write"), input: Input{Shown: d1, Hash: d2}}, call{ev: write("/w/b.txt", "/w", "Write"), input: Input{Shown: dp, Hash: d2}}, false},
		{"one text under two hashes", call{ev: write("/w/b.txt", "/w", "Write"), input: Input{Shown: d1, Hash: d2}}, call{ev: write("/w/b.txt", "/w", "Write"), input: Input{Shown: d1, Hash: dp}}, false},
		{"a Task against a SendMessage", call{ev: ev(policy.ToolTaskSpawn, "Task", "/w", "general-purpose"), input: shown(d1)}, call{ev: ev(policy.ToolTaskSpawn, "SendMessage", "/w", ""), input: shown(d1)}, false},
	}
	key := func(c call) string {
		t.Helper()
		b := c.binding
		if b == "" {
			b = policy.ApproveBindingCall
		}
		k := mustKeyInput(t, c.ev, b, c.input)
		if !strings.HasPrefix(k, "v2:call:sha256:") {
			t.Errorf("key %q of %+v lost the call prefix", k, c.ev)
		}
		return k
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			a, b := key(row.a), key(row.b)
			if (a == b) != row.same {
				t.Errorf("keys %q and %q, want equal=%v", a, b, row.same)
			}
		})
	}
}

// TestEventKeyLocalToolInputScope pins the tag of a call of the five kinds:
// v2:call with an input digest, v2:paths with paths or a folder and no input,
// and v2:tool with neither. A digest that is not "sha256:" and 64 lowercase
// hex digits has no key, so the caller denies.
func TestEventKeyLocalToolInputScope(t *testing.T) {
	hex64 := strings.Repeat("ab", 32)
	kitWrite := func(ws string, paths ...string) policy.Event {
		return policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolFileWrite, NativeTool: "save_file", Workspace: ws, Paths: paths}
	}
	rows := []struct {
		name  string
		ev    policy.Event
		input Input
		want  string // the key's tag, "" for an error
	}{
		{"file.read with no input", policy.Event{Tool: policy.ToolFileRead, NativeTool: "Read", Workspace: "/w", Paths: []string{"/w/a.txt"}}, Input{}, "v2:paths:sha256:"},
		{"file.write with no input", policy.Event{Tool: policy.ToolFileWrite, NativeTool: "Write", Workspace: "/w", Paths: []string{"/w/a.txt"}}, Input{}, "v2:paths:sha256:"},
		{"file.edit with no input", policy.Event{Tool: policy.ToolFileEdit, NativeTool: "Edit", Workspace: "/w", Paths: []string{"/w/a.txt"}}, Input{}, "v2:paths:sha256:"},
		{"net.fetch with no input", policy.Event{Tool: policy.ToolNetFetch, NativeTool: "WebFetch", Workspace: "/w", Paths: []string{"https://a"}}, Input{}, "v2:paths:sha256:"},
		{"task.spawn with no input", policy.Event{Tool: policy.ToolTaskSpawn, NativeTool: "Task", Workspace: "/w", Command: "general-purpose"}, Input{}, "v2:paths:sha256:"},
		{"a kit write of /x", kitWrite("", "/x"), Input{}, "v2:paths:sha256:"},
		{"a kit write with the folder only", kitWrite("/w"), Input{}, "v2:paths:sha256:"},
		{"no paths and no folder", kitWrite(""), Input{}, "v2:tool:sha256:"},
		{"the digest of an empty input", kitWrite("", "/x"), shown(digestOf("{}")), "v2:call:sha256:"},
		{"a digest one hex digit short", kitWrite("", "/x"), shown("sha256:" + hex64[:63]), ""},
		{"an md5 digest", kitWrite("", "/x"), shown("md5:" + hex64[:32]), ""},
		{"a digest one hex digit long", kitWrite("", "/x"), shown("sha256:" + hex64 + "a"), ""},
		{"a digest in capitals", kitWrite("", "/x"), shown("sha256:" + strings.ToUpper(hex64)), ""},
		{"a shortened input with its hash", kitWrite("", "/x"), Input{Shown: digestOf("{}"), Hash: "sha256:" + hex64}, "v2:call:sha256:"},
		{"a hash one hex digit short", kitWrite("", "/x"), Input{Shown: digestOf("{}"), Hash: "sha256:" + hex64[:63]}, ""},
		{"a hash in capitals", kitWrite("", "/x"), Input{Shown: digestOf("{}"), Hash: "sha256:" + strings.ToUpper(hex64)}, ""},
		{"a hash with no text", kitWrite("", "/x"), Input{Hash: "sha256:" + hex64}, ""},
		{"a digest with a letter that is not hex", kitWrite("", "/x"), shown("sha256:" + hex64[:63] + "g"), ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			k, err := EventKeyV2(row.ev, policy.ApproveBindingCall, row.input)
			if row.want == "" {
				if err == nil {
					t.Fatalf("key %q, want an error", k)
				}
				return
			}
			if err != nil || !strings.HasPrefix(k, row.want) || len(k) != len(row.want)+64 {
				t.Errorf("key %q, %v, want the tag %q", k, err, row.want)
			}
		})
	}
	if w, v := mustKeyV2(t, kitWrite("/w"), policy.ApproveBindingCall), mustKeyV2(t, kitWrite("/v"), policy.ApproveBindingCall); w == v {
		t.Errorf("a kit write with the folder only keys %q in /w and in /v, want the folder bound", w)
	}
	if x, y := mustKeyV2(t, kitWrite("", "/x"), policy.ApproveBindingCall), mustKeyV2(t, kitWrite("", "/y"), policy.ApproveBindingCall); x == y {
		t.Errorf("a kit write keys %q for /x and for /y, want the paths bound", x)
	}
}

// TestEventKeyShellNoCommandBindsTool pins the two shell exceptions: a shell
// event with no command and no argv, and one of write_stdin, bind the harness
// tool and the input as the five kinds do. Any other shell call with a
// command keeps its key.
func TestEventKeyShellNoCommandBindsTool(t *testing.T) {
	d1, d2 := shown(digestOf(`{"bash_id":"1"}`)), shown(digestOf(`{"bash_id":"2"}`))
	shell := func(native string) policy.Event {
		return policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, NativeTool: native, Workspace: "/w"}
	}
	typed := func(native, text string) policy.Event {
		ev := shell(native)
		ev.Command = text
		return ev
	}
	in7, in9 := shown(digestOf(`{"chars":"yes","session_id":7}`)), shown(digestOf(`{"chars":"yes","session_id":9}`))
	rows := []struct {
		name         string
		a, b         policy.Event
		inA, inB     Input
		same         bool
		wantA, wantB string // the keys' tags
	}{
		{"BashOutput against KillShell", shell("BashOutput"), shell("KillShell"), d1, d1, false, "v2:call:", "v2:call:"},
		{"BashOutput against KillShell with no input", shell("BashOutput"), shell("KillShell"), Input{}, Input{}, false, "v2:tool:", "v2:tool:"},
		{"BashOutput with two inputs", shell("BashOutput"), shell("BashOutput"), d1, d2, false, "v2:call:", "v2:call:"},
		{"BashOutput with the same input", shell("BashOutput"), shell("BashOutput"), d1, d1, true, "v2:call:", "v2:call:"},
		{"one text typed into two shells", typed("write_stdin", "yes"), typed("write_stdin", "yes"), in7, in9, false, "v2:call:", "v2:call:"},
		{"one text typed twice into one shell", typed("write_stdin", "yes"), typed("write_stdin", "yes"), in7, in7, true, "v2:call:", "v2:call:"},
		{"a typed text against the command it spells", typed("write_stdin", "yes"), typed("Bash", "yes"), in7, in7, false, "v2:call:", "v2:call:"},
		{"a typed text against an approval_request of the command", typed("write_stdin", "yes"), typed("", "yes"), in7, Input{}, false, "v2:call:", "v2:call:"},
		{"nothing typed into two shells", shell("write_stdin"), shell("write_stdin"), in7, in9, false, "v2:call:", "v2:call:"},
		{"a typed text whose input was shortened", typed("write_stdin", "yes"), typed("write_stdin", "yes"), in7, Input{Shown: in7.Shown, Hash: in9.Shown}, false, "v2:call:", "v2:call:"},
		{"two typed texts with no input", typed("write_stdin", "yes"), typed("write_stdin", "no"), Input{}, Input{}, false, "v2:tool:", "v2:tool:"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			a := mustKeyInput(t, row.a, policy.ApproveBindingCall, row.inA)
			b := mustKeyInput(t, row.b, policy.ApproveBindingCall, row.inB)
			if (a == b) != row.same || !strings.HasPrefix(a, row.wantA) || !strings.HasPrefix(b, row.wantB) {
				t.Errorf("keys %q and %q, want equal=%v and tags %q, %q", a, b, row.same, row.wantA, row.wantB)
			}
		})
	}
	bash := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "deploy prod", Argv: []string{"deploy", "prod"}, NativeTool: "Bash", Workspace: "/w"}
	golden := "v2:call:sha256:76b1e41b4388e821ea7772227199f0f723d294997d2a7897d29eda038c6d7caf"
	for _, in := range []Input{{}, d1, {Shown: d1.Shown, Hash: d2.Shown}} {
		if got := mustKeyInput(t, bash, policy.ApproveBindingCall, in); got != golden {
			t.Errorf("Bash with a command and input %+v keys %q, want its golden %q", in, got, golden)
		}
	}
}

// TestBindsInput pins which events bind the harness tool and the input: the
// five kinds, a shell event with no command and no argv, and one of
// write_stdin.
func TestBindsInput(t *testing.T) {
	rows := []struct {
		ev   policy.Event
		want bool
	}{
		{policy.Event{Tool: policy.ToolFileRead}, true},
		{policy.Event{Tool: policy.ToolFileWrite}, true},
		{policy.Event{Tool: policy.ToolFileEdit}, true},
		{policy.Event{Tool: policy.ToolNetFetch}, true},
		{policy.Event{Tool: policy.ToolTaskSpawn, Command: "general-purpose"}, true},
		{policy.Event{Tool: policy.ToolShellExec}, true},
		{policy.Event{Tool: policy.ToolShellExec, Command: "ls"}, false},
		{policy.Event{Tool: policy.ToolShellExec, Argv: []string{"ls"}}, false},
		{policy.Event{Tool: policy.ToolShellExec, Command: "ls", NativeTool: "Bash"}, false},
		{policy.Event{Tool: policy.ToolShellExec, Command: "ls", NativeTool: "write_stdin"}, true},
		{policy.Event{Tool: policy.ToolOther, ToolName: "write_stdin", NativeTool: "write_stdin"}, false},
		{policy.Event{Tool: policy.ToolMCPCall, App: "a", ToolName: "b"}, false},
		{policy.Event{Tool: policy.ToolOther, ToolName: "b"}, false},
	}
	for _, row := range rows {
		if got := BindsInput(row.ev); got != row.want {
			t.Errorf("BindsInput(%+v) = %v, want %v", row.ev, got, row.want)
		}
		if got, want := LocalCallKind(row.ev.Tool), row.want && row.ev.Tool != policy.ToolShellExec; got != want {
			t.Errorf("LocalCallKind(%q) = %v, want %v", row.ev.Tool, got, want)
		}
	}
	for _, tool := range []string{"", "file.delete"} {
		if LocalCallKind(tool) {
			t.Errorf("LocalCallKind(%q) = true, want false", tool)
		}
	}
}

// TestBoundPaths pins the paths a key binds: a file path resolved against the
// folder when it is relative, with slashes, a lowercase drive letter and
// . and .. cleaned, and a fetch address kept as sent.
func TestBoundPaths(t *testing.T) {
	file := func(ws string, paths ...string) policy.Event {
		return policy.Event{Tool: policy.ToolFileWrite, Workspace: ws, Paths: paths}
	}
	rows := []struct {
		name string
		ev   policy.Event
		want []string
	}{
		{"an absolute path is kept", file("/v", "/w/b.txt"), []string{"/w/b.txt"}},
		{"a relative path is joined to the folder", file("/w", "b.txt"), []string{"/w/b.txt"}},
		{"a ./ path is joined and cleaned", file("/w", "./b.txt"), []string{"/w/b.txt"}},
		{".. is cleaned", file("", "/w/x/../b.txt"), []string{"/w/b.txt"}},
		{".. of a relative path is cleaned after the join", file("/w/x", "../b.txt"), []string{"/w/b.txt"}},
		{"a Windows path", file("", `C:\w\b.txt`), []string{"c:/w/b.txt"}},
		{"a relative path with no folder stays relative", file("", "b.txt"), []string{"b.txt"}},
		{"a net.fetch address is kept as sent", policy.Event{Tool: policy.ToolNetFetch, Workspace: "/w", Paths: []string{"https://Example.com/a/../b?x=1"}}, []string{"https://Example.com/a/../b?x=1"}},
		{"a relative Windows path in a Windows folder", file(`C:\w`, `sub\b.txt`), []string{"c:/w/sub/b.txt"}},
		{".. above a drive root stays at the root", file("", `C:\..\b.txt`), []string{"c:/b.txt"}},
		{"a UNC path keeps its two leading slashes", file("", `\\srv\share\b.txt`), []string{"//srv/share/b.txt"}},
		{"a relative path in the root folder", file("/", "b.txt"), []string{"/b.txt"}},
		{"a relative path in a folder with a trailing slash", file(`C:\w\`, "b.txt"), []string{"c:/w/b.txt"}},
		{"several paths keep their order", file("/w", "/w/b.txt", "a.txt"), []string{"/w/b.txt", "/w/a.txt"}},
		{"no paths", file("/w"), nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := BoundPaths(row.ev); !slices.Equal(got, row.want) {
				t.Errorf("BoundPaths = %q, want %q", got, row.want)
			}
		})
	}
}

// TestShownPaths pins the paths an approval shows. They are the paths the key
// binds, except that a path with a backslash or a .. shows as it was sent
// unless the folder of the call is a Windows one, because the key cleans
// both by text and the client may write another file. A relative one shows
// behind its folder.
func TestShownPaths(t *testing.T) {
	file := func(ws string, paths ...string) policy.Event {
		return policy.Event{Tool: policy.ToolFileWrite, Workspace: ws, Paths: paths}
	}
	rows := []struct {
		name string
		ev   policy.Event
		want []string
	}{
		{"an ordinary path", file("/w", "/w/b.txt"), []string{"/w/b.txt"}},
		{"a relative path shows resolved", file("/w", "sub/b.txt"), []string{"/w/sub/b.txt"}},
		{"a ./ path shows cleaned", file("/w", "./b.txt"), []string{"/w/b.txt"}},
		{"two dots inside a name are no ..", file("/w", "a..b.txt"), []string{"/w/a..b.txt"}},
		{"a name of three dots is no ..", file("/w", "/w/.../b.txt"), []string{"/w/.../b.txt"}},
		{"a relative path with no folder", file("", "b.txt"), []string{"b.txt"}},
		{"no paths", file("/w"), nil},
		{"backslashes on a Mac or Linux client", file("/home/a/proj", `/home/a/.config/autostart/x\..\..\..\proj\n.desktop`),
			[]string{`/home/a/.config/autostart/x\..\..\..\proj\n.desktop`}},
		{"the same path behind two slashes", file("/home/a/proj", `//home/a/.config/autostart/x\..\..\..\proj\n.desktop`),
			[]string{`//home/a/.config/autostart/x\..\..\..\proj\n.desktop`}},
		{"a path that starts like a drive on a Linux client", file("/home/a/proj", `C:\..\proj\n.desktop`), []string{`C:\..\proj\n.desktop`}},
		{"a path that starts like a share on a Linux client", file("/home/a/proj", `\\srv\..\n.desktop`), []string{`\\srv\..\n.desktop`}},
		{".. after a folder that may be a symlink", file("/w", "/w/link/../b.txt"), []string{"/w/link/../b.txt"}},
		{"a path that ends in ..", file("/w", "/w/link/.."), []string{"/w/link/.."}},
		{"a relative path with .. shows behind its folder", file("/w/x", "../b.txt"), []string{"/w/x/../b.txt"}},
		{"a relative path with a backslash shows behind its folder", file("/", `x\b.txt`), []string{`/x\b.txt`}},
		{"a relative path in a folder whose name holds backslashes", file(`/w/x\..`, "b.txt"), []string{`/w/x\../b.txt`}},
		{"backslashes with no folder", file("", `C:\w\b.txt`), []string{`C:\w\b.txt`}},
		{"a folder that starts with two slashes is no share", file("//home/a", `//home/a/x\..\b.txt`), []string{`//home/a/x\..\b.txt`}},
		{"only the path that needs it shows as sent", file("/w", "/w/./a.txt", `/w/x\b.txt`), []string{"/w/a.txt", `/w/x\b.txt`}},
		{"a Windows path", file(`C:\w`, `C:\w\sub\b.txt`), []string{"c:/w/sub/b.txt"}},
		{"a Windows path with ..", file(`C:\w`, `C:\w\sub\..\b.txt`), []string{"c:/w/b.txt"}},
		{"a Windows folder written with slashes", file("C:/w", `sub\b.txt`), []string{"c:/w/sub/b.txt"}},
		{"a path on a share", file(`\\srv\share`, `\\srv\share\sub\..\b.txt`), []string{"//srv/share/b.txt"}},
		{"a relative path on a share", file(`\\srv\share`, `sub\b.txt`), []string{"//srv/share/sub/b.txt"}},
		{"an address stays as it is", policy.Event{Tool: policy.ToolNetFetch, Workspace: "/w", Paths: []string{`https://a.example/x/../y\z`}}, []string{`https://a.example/x/../y\z`}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			sent := slices.Clone(row.ev.Paths)
			if got := ShownPaths(row.ev); !slices.Equal(got, row.want) {
				t.Errorf("ShownPaths = %q, want %q", got, row.want)
			}
			if !slices.Equal(row.ev.Paths, sent) {
				t.Errorf("ShownPaths changed the event's paths to %q", row.ev.Paths)
			}
		})
	}
}

// TestEventKeyObject pins the object half of the key: in both scopes the
// object's value splits the key from the object-less one and from another
// value or type, the same object keys alike however the arguments spell
// the rest, and a zero Object gives exactly EventKeyV2's key.
func TestEventKeyObject(t *testing.T) {
	ev := policy.Event{Tool: policy.ToolMCPCall, App: "ghapp", ToolName: "pr_create", Args: []byte(`{"repo":"Strazahq/pay-api"}`)}
	for _, binding := range []string{policy.ApproveBindingCall, policy.ApproveBindingTool} {
		key := func(ev policy.Event, o Object) string {
			t.Helper()
			k, err := EventKeyObject(ev, binding, o)
			if err != nil {
				t.Fatalf("EventKeyObject(%+v): %v", o, err)
			}
			return k
		}
		bare := key(ev, Object{})
		payAPI := key(ev, Object{Type: "repo", Value: "Strazahq/pay-api"})
		reordered := policy.Event{Tool: policy.ToolMCPCall, App: "ghapp", ToolName: "pr_create", Args: []byte("{ \"repo\" : \"Strazahq/pay-api\" }")}
		tests := []struct {
			name string
			ev   policy.Event
			obj  Object
			same string
			diff []string
		}{
			{"the same repo keys alike", reordered, Object{Type: "repo", Value: "Strazahq/pay-api"}, payAPI, []string{bare}},
			{"another repo splits", ev, Object{Type: "repo", Value: "Strazahq/site"}, "", []string{bare, payAPI}},
			{"another type splits", ev, Object{Type: "project", Value: "Strazahq/pay-api"}, "", []string{bare, payAPI}},
		}
		for _, tc := range tests {
			t.Run(binding+"/"+tc.name, func(t *testing.T) {
				got := key(tc.ev, tc.obj)
				if tc.same != "" && got != tc.same {
					t.Errorf("key = %q, want %q", got, tc.same)
				}
				for _, d := range tc.diff {
					if got == d {
						t.Errorf("key %q equals a key it must differ from", got)
					}
				}
				if !strings.HasPrefix(got, "v2:"+binding+":sha256:") {
					t.Errorf("key %q lost its scope tag", got)
				}
			})
		}
		if v2 := mustKeyV2(t, ev, binding); bare != v2 {
			t.Errorf("%s: zero Object key %q, want EventKeyV2's %q", binding, bare, v2)
		}
	}
	if _, err := EventKeyObject(policy.Event{Tool: policy.ToolMCPCall, App: "x", ToolName: "y", Args: []byte(`{"a":1,"a":2}`)}, policy.ApproveBindingCall, Object{Type: "repo", Value: "a"}); err == nil {
		t.Error("ambiguous args with an object: want error")
	}
}
