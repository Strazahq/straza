package service

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// servedTable is a table with names no embedded dialect knows: a shell
// tool with the keys of its kind, one whose command key is its own, a read
// tool, and a fetch tool with no keys.
var servedTable = policy.ToolNames{"claude-code": {
	Kinds: map[string]string{"NewShell": policy.ToolShellExec, "NewTyper": policy.ToolShellExec, "NewRead": policy.ToolFileRead,
		"NewWeb": policy.ToolNetFetch, "Bash": policy.ToolFileRead},
	Inputs: map[string]policy.ToolInputKeys{"NewTyper": {Command: []string{"chars"}}, "NewWeb": {}},
}, "other-harness": {Kinds: map[string]string{"NewShell": policy.ToolShellExec}}}

// setDoc is a PolicySet name for the dev role with rules, a YAML list, and
// a Rego module when rego is not empty.
func setDoc(name, rules, rego string) string {
	doc := "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: {name: " + name + "}\nspec:\n  match: {roles: [dev]}\n  rules:\n" + rules
	if rego != "" {
		doc += "  escape:\n    rego: |\n      package straza.ext\n\n      " + rego + "\n"
	}
	return doc
}

// openedPolicy is the policy of a snapshot of docs with the table names over
// the profile default localDefault, signed and opened as the service opens
// the one it fetched.
func openedPolicy(t *testing.T, localDefault string, names policy.ToolNames, docs ...string) *snapshotPolicy {
	t.Helper()
	in := policy.CompileInput{LocalDefault: localDefault, MaxAge: 900, CreatedUnix: 1700000000, ToolNames: names}
	for _, doc := range docs {
		in.Documents = append(in.Documents, []byte(doc))
	}
	snap, err := policy.Compile(in)
	if err != nil {
		t.Fatalf("%v in\n%s", err, strings.Join(docs, "---\n"))
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, _, err := snap.Sign("k1", priv)
	if err != nil {
		t.Fatal(err)
	}
	held, err := openSnapshot(signed, "", map[string]string{"k1": base64.StdEncoding.EncodeToString(pub)})
	if err != nil {
		t.Fatal(err)
	}
	return held.eng
}

// otherReq is a call of a tool the client does not classify, as the hook
// sends it.
func otherReq(tool, args string) localapi.DecideRequest {
	return localapi.DecideRequest{
		Harness: localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w1"},
		Event:   policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolOther, ToolName: tool, Args: json.RawMessage(args), Workspace: "/w"},
	}
}

// outcomes are what one reading can come to, each as the rule that brings
// it on. %s is the kind the rule is about.
var outcomes = []struct{ name, rule, rego string }{
	{"no rule", "    - {id: r-%[1]s, tools: [mcp.call], effect: allow}\n", ""},
	{"an allow", "    - {id: r-%[1]s, tools: [%[2]s], effect: allow}\n", ""},
	{"a classify allow", "    - {id: r-%[1]s, tools: [%[2]s], effect: allow, mode: classify}\n", ""},
	{"a serverCheck allow", "    - {id: r-%[1]s, tools: [%[2]s], effect: allow, mode: serverCheck}\n", ""},
	{"an approval", "    - {id: r-%[1]s, tools: [%[2]s], effect: allow, mode: approve, approve: {roles: [straza-admin]}}\n", ""},
	{"a confirmation", "    - {id: r-%[1]s, tools: [%[2]s], effect: allow, mode: confirm}\n", ""},
	{"a deny", "    - {id: r-%[1]s, tools: [%[2]s], effect: deny}\n", ""},
	{"a Rego deny", "    - {id: r-%[1]s, tools: [mcp.call], effect: allow}\n", `deny contains "rego" if { input.event.tool == "%[2]s" }`},
}

// readingMatrix says which reading decides for each pair of outcomes: a row
// is what the call comes to as other, a column what it comes to as the
// served kind, both in the order of outcomes. o is the reading as other and
// s the served one.
var readingMatrix = []string{
	"ssssssss", // no rule
	"oossssss", // an allow
	"ooosssss", // a classify allow
	"oooossss", // a serverCheck allow
	"ooooooss", // an approval
	"ooooooss", // a confirmation
	"oooooooo", // a deny
	"oooooooo", // a Rego deny
}

// judgeDouble is a classifier that answers allowed and keeps what it judged.
type judgeDouble struct {
	allowed bool
	judged  []policy.Event
}

func (j *judgeDouble) Classify(_ context.Context, ev policy.Event) (policy.ClassifyVerdict, error) {
	j.judged = append(j.judged, ev)
	return policy.ClassifyVerdict{Allowed: j.allowed, Reason: "shape"}, nil
}

// TestServedNameReadings pins which reading of a served tool name decides,
// for every pair of outcomes under both profile defaults, and that the
// record or the question to strazad, the journal and the answer all carry
// the reading that decided and one of them only. A classifier or a server
// check that either reading asks for runs whichever of them decides, unless
// a rule denies, and a classifier that says no denies.
func TestServedNameReadings(t *testing.T) {
	for _, localDefault := range []string{policy.EffectDeny, policy.EffectAllow} {
		for _, allowed := range []bool{true, false} {
			for oi, other := range outcomes {
				for si, served := range outcomes {
					t.Run(fmt.Sprintf("%s by default, %s as other and %s as the kind, classifier allows %v", localDefault, other.name, served.name, allowed), func(t *testing.T) {
						checkReadings(t, localDefault, oi, si, allowed)
					})
				}
			}
		}
	}
}

// checkReadings makes one call that comes to outcomes[oi] as other and to
// outcomes[si] as the served kind, with a classifier that answers allowed.
func checkReadings(t *testing.T, localDefault string, oi, si int, allowed bool) {
	set := func(id, kind string, o struct{ name, rule, rego string }) string {
		rego := o.rego
		if rego != "" {
			rego = fmt.Sprintf(o.rego, id, kind)
		}
		return setDoc("set-"+id, fmt.Sprintf(o.rule, id, kind), rego)
	}
	f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, localDefault, servedTable, set("other", policy.ToolOther, outcomes[oi]), set("kind", policy.ToolShellExec, outcomes[si])),
		decide: func(context.Context, policy.Event) (DecideOutcome, error) {
			return DecideOutcome{Answer: agentguard.DecideResponse{Effect: policy.EffectAllow, RuleID: "by-strazad"}}, nil
		}}
	a, _ := testAPI(f, false)
	judge := &judgeDouble{allowed: allowed}
	a.classifier = judge
	ans := decideVia(t, a, otherReq("NewShell", `{"command":"ls"}`))

	// Under the default deny no module is asked about a reading that no rule
	// allows, unless a rule allows the other reading or asks a person about
	// it, so the call then comes to the default as it does with no module.
	if localDefault == policy.EffectDeny {
		hidden := func(i, beside int) bool {
			return outcomes[i].name == "a Rego deny" && slices.Contains([]string{"no rule", "a deny", "a Rego deny"}, outcomes[beside].name)
		}
		hiddenOther, hiddenServed := hidden(oi, si), hidden(si, oi)
		if hiddenOther {
			oi = 0
		}
		if hiddenServed {
			si = 0
		}
	}
	wantServed := readingMatrix[oi][si] == 's'
	won, lost, id := outcomes[oi].name, outcomes[si].name, "r-other"
	asShell := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "ls", Workspace: "/w", NativeTool: "NewShell"}
	wantEvent := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolOther, ToolName: "NewShell", Args: json.RawMessage(`{"command":"ls"}`), Workspace: "/w"}
	if wantServed {
		won, lost, id, wantEvent = lost, won, "r-kind", asShell
	}
	wantEffect, wantRule := policy.EffectAllow, id
	switch won {
	case "no rule":
		wantEffect, wantRule = localDefault, ""
	case "a deny":
		wantEffect = policy.EffectDeny
	case "a Rego deny":
		wantEffect, wantRule = policy.EffectDeny, "rego"
	}
	// A rule's allow or question is checked as either reading asks for it.
	// No rule asks beside a profile default, and a deny is final.
	either := func(names ...string) bool {
		return wantRule == id && wantEffect == policy.EffectAllow && (slices.Contains(names, won) || slices.Contains(names, lost))
	}
	classified := either("a classify allow")
	online := either("a serverCheck allow", "an approval", "a confirmation")
	if classified && !allowed {
		wantEffect, online = policy.EffectDeny, false
	}
	if online {
		wantRule = "by-strazad"
	}
	if classified != (len(judge.judged) == 1) || len(judge.judged) > 1 || classified && !reflect.DeepEqual(judge.judged[0], asShell) {
		t.Errorf("the classifier judged %+v, want %+v once: %v", judge.judged, asShell, classified)
	}
	if ans.Decision.Effect != wantEffect || ans.Decision.RuleID != wantRule || ans.Decision.Default != (won == "no rule") || ans.Decision.Classify || ans.Decision.ServerCheck {
		t.Errorf("decision %+v, want %s by %q with no check left open", ans.Decision, wantEffect, wantRule)
	}
	if won == "no rule" && localDefault == policy.EffectDeny && !strings.Contains(ans.Decision.Reason, "shell.exec is not permitted by default") {
		t.Errorf("default reason %q, want the one of the served kind", ans.Decision.Reason)
	}
	wantTool := ""
	if wantServed {
		wantTool = policy.ToolShellExec
	}
	if ans.Journal.Tool != wantTool {
		t.Errorf("journal tool %q, want %q", ans.Journal.Tool, wantTool)
	}
	if online {
		if len(f.decideCalls) != 1 || len(f.recorded()) != 0 || !reflect.DeepEqual(f.decideCalls[0].event, wantEvent) {
			t.Fatalf("asked strazad %+v and wrote %d records, want one question about %+v and no record", f.decideCalls, len(f.recorded()), wantEvent)
		}
		if in := f.decideCalls[0].input; (in != nil) != wantServed || in != nil && in.Text != `{"command":"ls"}` {
			t.Errorf("tool input beside the event %+v, want it only for the served kind", in)
		}
		return
	}
	recs := f.recorded()
	if len(f.decideCalls) != 0 || len(recs) != 1 {
		t.Fatalf("asked strazad %d times and wrote %d records, want one record", len(f.decideCalls), len(recs))
	}
	data := recs[0].data
	wantName, wantNative := any("NewShell"), any(nil)
	if wantServed {
		wantName, wantNative = nil, "NewShell"
	}
	if recs[0].ceType != "straza.audit.tool" || data["tool"] != wantEvent.Tool || data["command"] != wantEvent.Command ||
		data["toolName"] != wantName || data["nativeTool"] != wantNative || data["arguments"] != `{"command":"ls"}` || data["effect"] != wantEffect {
		t.Errorf("record %v, want the reading as %s", data, wantEvent.Tool)
	}
}

// TestServedNameByName pins the rules that name the tool itself: a by-name
// rule reaches both readings, so its deny always holds, its allow gives way
// to a deny or a question of a rule on the kind, and between two approvals
// the one of the reading as other is asked.
func TestServedNameByName(t *testing.T) {
	const allow, deny, ask = "effect: allow", "effect: deny", "effect: allow, mode: approve, approve: {roles: [straza-admin]}"
	byName := func(effect string) string {
		side := "allow"
		if effect == deny {
			return "    - {id: by-name, tools: [other], toolNames: {deny: [NewShell]}}\n"
		}
		return "    - {id: by-name, tools: [other], toolNames: {" + side + ": [NewShell]}, " + effect + "}\n"
	}
	rows := []struct {
		name, byName, onKind string
		effect, rule, tool   string // tool is the kind of the reading that decided
	}{
		{"an allow by name alone", byName(allow), "", policy.EffectAllow, "by-name", policy.ToolOther},
		{"a deny by name alone", byName(deny), "", policy.EffectDeny, "by-name", policy.ToolOther},
		{"an allow by name against a deny on the kind", byName(allow), "    - {id: on-kind, tools: [shell.exec], effect: deny}\n", policy.EffectDeny, "on-kind", policy.ToolShellExec},
		{"an allow by name against a deny on the command", byName(allow), "    - {id: on-kind, tools: [shell.exec], command: {denyPatterns: [\"rm -rf *\"]}}\n", policy.EffectDeny, "on-kind", policy.ToolShellExec},
		{"a deny by name against an allow on the kind", byName(deny), "    - {id: on-kind, tools: [shell.exec], effect: allow}\n", policy.EffectDeny, "by-name", policy.ToolOther},
		{"an allow by name against an approval on the kind", byName(allow), "    - {id: on-kind, tools: [shell.exec], " + ask + "}\n", "ask", "", policy.ToolShellExec},
		{"an approval by name against one on the kind", byName(ask), "    - {id: on-kind, tools: [shell.exec], " + ask + "}\n", "ask", "", policy.ToolOther},
		{"a deny of every unclassified tool against an allow on the kind", "    - {id: by-name, tools: [other], effect: deny}\n",
			"    - {id: on-kind, tools: [shell.exec], effect: allow}\n", policy.EffectDeny, "by-name", policy.ToolOther},
		{"an allow on the kind alone, the renamed tool that works again", "", "    - {id: on-kind, tools: [shell.exec], effect: allow}\n", policy.EffectAllow, "on-kind", policy.ToolShellExec},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, servedTable, setDoc("rules", row.byName+row.onKind, "")),
				decide: func(context.Context, policy.Event) (DecideOutcome, error) {
					return DecideOutcome{Answer: agentguard.DecideResponse{Effect: policy.EffectDeny, Reason: "wait"}}, nil
				}}
			a, _ := testAPI(f, false)
			ans := decideVia(t, a, otherReq("NewShell", `{"command":"rm -rf /"}`))
			if row.effect == "ask" {
				if len(f.decideCalls) != 1 || f.decideCalls[0].event.Tool != row.tool || ans.Journal.Escalation != "approve" {
					t.Errorf("asked strazad %+v, want one approval question about %s", f.decideCalls, row.tool)
				}
				return
			}
			recs := f.recorded()
			if ans.Decision.Effect != row.effect || ans.Decision.RuleID != row.rule || len(recs) != 1 || recs[0].data["tool"] != row.tool {
				t.Errorf("decision %+v with records %v, want %s by %s read as %s", ans.Decision, recs, row.effect, row.rule, row.tool)
			}
		})
	}
}

// TestServedNameInputs pins what the rules see of a served tool's input:
// its own command key, the keys of its kind when it has none of its own,
// the path, the interpreter, and no path at all for a tool whose entry is
// empty.
func TestServedNameInputs(t *testing.T) {
	const rules = "    - {id: no-rm, tools: [shell.exec], command: {denyPatterns: [\"rm -rf *\"]}}\n" +
		"    - {id: no-python, tools: [shell.exec], interpreters: {deny: [python3]}}\n" +
		"    - {id: no-secret, tools: [file.read], paths: {deny: [\"/w/secret/**\"]}}\n" +
		"    - {id: no-host, tools: [net.fetch], paths: {deny: [\"https://bad.example/**\"]}}\n"
	rows := []struct{ tool, args, rule string }{
		{"NewShell", `{"command":"rm -rf /"}`, "no-rm"},
		{"NewShell", `{"chars":"rm -rf /"}`, ""},
		{"NewTyper", `{"chars":"rm -rf /"}`, "no-rm"},
		{"NewTyper", `{"command":"rm -rf /"}`, ""},
		{"NewTyper", `{"chars":"python3 x.py"}`, "no-python"},
		{"NewRead", `{"file_path":"secret/key"}`, "no-secret"},
		{"NewRead", `{"file_path":"open/key"}`, ""},
		{"NewWeb", `{"url":"https://bad.example/x"}`, ""},
	}
	for _, row := range rows {
		f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectAllow, servedTable, setDoc("rules", rules, ""))}
		a, _ := testAPI(f, false)
		ans := decideVia(t, a, otherReq(row.tool, row.args))
		if ans.Decision.RuleID != row.rule || (ans.Decision.Effect == policy.EffectDeny) != (row.rule != "") {
			t.Errorf("%s %s: decision %+v, want rule %q", row.tool, row.args, ans.Decision, row.rule)
		}
	}
}

// TestServedNameLeftAlone pins the calls no second reading touches: each is
// decided, recorded and journaled as the hook sent it, although a rule
// allows every kind.
func TestServedNameLeftAlone(t *testing.T) {
	rows := []struct {
		name  string
		edit  func(*localapi.DecideRequest)
		names policy.ToolNames
	}{
		{"a snapshot with no table", func(*localapi.DecideRequest) {}, nil},
		{"a name the table does not hold", func(r *localapi.DecideRequest) { r.Event.ToolName = "Newer" }, servedTable},
		{"a name the client knows", func(r *localapi.DecideRequest) { r.Event.ToolName = "Bash" }, servedTable},
		{"a nameless tool", func(r *localapi.DecideRequest) { r.Event.ToolName = "" }, servedTable},
		{"a harness the table does not hold", func(r *localapi.DecideRequest) { r.Harness.Name = "codex" }, servedTable},
		{"a harness this client does not know", func(r *localapi.DecideRequest) { r.Harness.Name = "other-harness" }, servedTable},
		{"an MCP call", func(r *localapi.DecideRequest) { r.Event.Tool, r.Event.App = policy.ToolMCPCall, "docs" }, servedTable},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, row.names, setDoc("rules", "    - {id: kinds, tools: [shell.exec, file.read], effect: allow}\n", ""))}
			a, _ := testAPI(f, false)
			req := otherReq("NewShell", `{"command":"ls"}`)
			row.edit(&req)
			ans := decideVia(t, a, req)
			recs := f.recorded()
			if ans.Decision.Effect != policy.EffectDeny || !ans.Decision.Default || ans.Journal.Tool != "" || len(recs) != 1 || recs[0].data["tool"] != req.Event.Tool {
				t.Errorf("decision %+v journal %+v records %v, want the default deny of the call as it was sent", ans.Decision, ans.Journal, recs)
			}
		})
	}
	t.Run("a call the gateway decides", func(t *testing.T) {
		f := &apiDouble{session: liveSession(), maxAge: 900, listed: true, policy: openedPolicy(t, policy.EffectDeny, servedTable, setDoc("rules", "    - {id: no-shell, tools: [shell.exec], effect: deny}\n", ""))}
		a, _ := testAPI(f, false)
		req := otherReq("NewShell", `{"command":"ls"}`)
		req.GatewayProxied = true
		if ans := decideVia(t, a, req); ans.Decision.Effect != policy.EffectAllow || ans.Journal.Escalation != "gateway" || ans.Journal.Tool != "" {
			t.Errorf("answer %+v, want the deferral to the gateway", ans)
		}
	})
	t.Run("an event that decides nothing", func(t *testing.T) {
		f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, servedTable, setDoc("rules", "    - {id: no-shell, events: [tool.pre, tool.post], tools: [shell.exec], effect: deny}\n", ""))}
		a, _ := testAPI(f, false)
		req := otherReq("NewShell", `{"command":"ls"}`)
		req.Event.Kind = policy.EventToolPost
		if ans := decideVia(t, a, req); ans.Decision.Effect != policy.EffectAllow || len(f.recorded()) != 0 {
			t.Errorf("answer %+v with %d records, want an allow and none", ans, len(f.recorded()))
		}
	})
}

// TestServedNameAsksAsCompiledIn pins the approval of a renamed tool: the
// question the service asks strazad about write_stdin is the same, byte for
// byte, whether the hook read the name from its own table or the service
// from the snapshot's. strazad keys the approval on that question, so the
// approval a person gave one client lets the other's call run.
func TestServedNameAsksAsCompiledIn(t *testing.T) {
	const doc = "    - {id: ask, tools: [shell.exec], effect: allow, mode: approve, approve: {roles: [straza-admin]}}\n"
	for _, chars := range []string{"deploy --now\n", "", "python3 -c 'print(\"<&>\")'", strings.Repeat("long ", 5000)} {
		args, err := json.Marshal(map[string]any{"session_id": 7, "chars": chars})
		if err != nil {
			t.Fatal(err)
		}
		adapters, err := agentguard.LoadAdapters()
		if err != nil {
			t.Fatal(err)
		}
		payload, err := agentguard.ParsePayload([]byte(`{"hook_event_name":"PreToolUse","session_id":"w1","cwd":"/w","tool_name":"write_stdin","tool_input":` + string(args) + `}`))
		if err != nil {
			t.Fatal(err)
		}
		n, err := agentguard.Normalize(adapters["codex"], payload)
		if err != nil {
			t.Fatal(err)
		}
		codex := localapi.Harness{Name: "codex", Version: "0.178.0", Session: "w1"}
		compiled := localapi.DecideRequest{Harness: codex, Event: n.Event, NativeTool: n.NativeTool, ToolInput: n.ToolInput}
		// The same tool under a name only the snapshot knows, with the
		// entry write_stdin has in the embedded table.
		names := policy.ToolNames{"codex": {Kinds: map[string]string{"type_text": policy.ToolShellExec},
			Inputs: map[string]policy.ToolInputKeys{"type_text": {Command: []string{"chars"}}}}}
		served := otherReq("type_text", string(args))
		served.Harness = codex

		ask := func(req localapi.DecideRequest) decideCall {
			f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, names, setDoc("rules", doc, "")),
				decide: func(context.Context, policy.Event) (DecideOutcome, error) {
					return DecideOutcome{Answer: agentguard.DecideResponse{Effect: policy.EffectAllow}}, nil
				}}
			a, _ := testAPI(f, false)
			decideVia(t, a, req)
			if len(f.decideCalls) != 1 {
				t.Fatalf("asked strazad %d times, want once", len(f.decideCalls))
			}
			return f.decideCalls[0]
		}
		want, got := ask(compiled), ask(served)
		if want.event.NativeTool != "write_stdin" || got.event.NativeTool != "type_text" {
			t.Fatalf("native names %q and %q", want.event.NativeTool, got.event.NativeTool)
		}
		got.event.NativeTool = want.event.NativeTool
		if !reflect.DeepEqual(got, want) {
			t.Errorf("chars %.20q: asked %+v with %+v, want %+v with %+v", chars, got.event, got.input, want.event, want.input)
		}
	}
}

// TestServedNameRevokedWindow pins the record of a served name in a window
// the server revoked. Such a call is refused before any policy is read, so
// its record says what the hook sent: an unclassified tool, its name and
// its input.
func TestServedNameRevokedWindow(t *testing.T) {
	s := liveSession()
	f := &apiDouble{session: s, sessionErr: &Refused{Status: http.StatusForbidden, Sentence: "revoked"}, policy: openedPolicy(t, policy.EffectAllow, servedTable, setDoc("rules", "    - {id: shell, tools: [shell.exec], effect: allow}\n", ""))}
	a, _ := testAPI(f, false)
	if w := serveAs(a, "1000", http.MethodPost, localapi.RouteDecide, otherReq("NewShell", `{"command":"ls"}`)); w.Code != http.StatusForbidden {
		t.Fatalf("answer %d %q, want the refusal", w.Code, w.Body.String())
	}
	recs := f.recorded()
	if len(recs) != 1 {
		t.Fatalf("%d records, want one", len(recs))
	}
	if d := recs[0].data; d["tool"] != policy.ToolOther || d["toolName"] != "NewShell" || d["arguments"] != `{"command":"ls"}` || d["ruleId"] != "revoked" || d["effect"] != policy.EffectDeny {
		t.Errorf("record %v, want the call as the hook sent it, denied by the rule revoked", d)
	}
}

// TestServedNameNeverLoosensADeny is the differential test: for random
// policies and calls, a call that a rule or a Rego module denies while the
// snapshot carries no table is denied with one too, and one that a rule
// sends to a person is never allowed without the question. A module's deny
// that the profile default hides counts, so the same policy over the default
// allow, which hides none, says what a rule denies. A module that reads the
// decision is held to the policy as it is, because over another default it
// judges another decision. What a rule denies of the call as the served kind
// is denied as well, and a classifier or a server check that a rule asks for
// in either reading is asked for when the call may run.
func TestServedNameNeverLoosensADeny(t *testing.T) {
	// The seed is fixed, so a failure repeats.
	rnd := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a repeatable test, no secret
	pick := func(of ...string) string { return of[rnd.IntN(len(of))] }
	kinds := []string{"other", "shell.exec", "file.read", "net.fetch", "other, shell.exec", "shell.exec, file.read, net.fetch"}
	matchers := []string{"", "", "command: {denyPatterns: [\"rm *\"]}, ", "command: {allowPatterns: [\"ls*\"]}, ", "paths: {deny: [\"/w/secret/**\"]}, ",
		"paths: {allow: [\"/w/**\"]}, ", "interpreters: {deny: [\"*\"]}, ", "require: {attestation: managed}, ", "require: {harness: [\"codex\"]}, "}
	effects := []string{"effect: allow", "effect: allow", "effect: deny", "effect: allow, mode: classify", "effect: allow, mode: serverCheck",
		"effect: allow, mode: approve, approve: {roles: [straza-admin]}", "effect: allow, mode: confirm"}
	const rounds = 6000
	parsed, denied, hidden, asked, lifted, carried := 0, 0, 0, 0, 0, 0
	for i := range rounds {
		rules := ""
		for r := range 1 + rnd.IntN(4) {
			if rnd.IntN(4) == 0 {
				rules += fmt.Sprintf("    - {id: r%d, tools: [other], toolNames: {%s: [%s]}, %s}\n", r, pick("allow", "deny"), pick("NewShell", "NewRead", "NewWeb"), pick("effect: allow", "effect: allow, mode: confirm"))
				continue
			}
			rules += fmt.Sprintf("    - {id: r%d, tools: [%s], %s%s}\n", r, pick(kinds...), pick(matchers...), pick(effects...))
		}
		rego := ""
		if rnd.IntN(6) == 0 {
			rego = "deny contains \"rego\" if { " + pick(`input.event.tool == "other"`, `input.event.tool == "shell.exec"`, `input.event.toolName == "NewShell"`,
				`input.decision.default`, `not input.decision.approve`) + " }"
		}
		raw := setDoc("random", rules, rego)
		doc, err := policy.Parse([]byte(raw))
		if err != nil {
			continue // A combination the grammar refuses is no policy.
		}
		parsed++
		engine := func(localDefault string) *policy.Engine {
			eng, err := policy.NewEngine([]policy.Document{doc}, localDefault)
			if err != nil {
				t.Fatal(err)
			}
			return eng
		}
		def := pick("allow", "deny")
		pol := newSnapshotPolicy(engine(def), policy.Snapshot{Documents: [][]byte{[]byte(raw)}, ToolNames: servedTable})
		req := otherReq(pick("NewShell", "NewTyper", "NewRead", "NewWeb"),
			pick(`{"command":"rm -rf /","chars":"rm x"}`, `{"command":"ls","chars":"ls"}`, `{"file_path":"/w/secret/a","url":"https://a.example"}`, `{"path":"/w/a"}`, `{"command":"bash -c x"}`, `{}`))
		sub := liveSession().Subject()
		sub.AgencyMode = pick("", "interactive", "autonomous")
		says := def // the default that shows what a rule or a module denies
		if !strings.Contains(rego, "input.decision") {
			says = policy.EffectAllow
		}
		plain, open := pol.Evaluate(req.Event, sub), engine(says).Evaluate(req.Event, sub)
		with, read := pol.decide(req, sub)
		what := func() string {
			return fmt.Sprintf("round %d: %s %s, %+v without the table, is %+v read as %s over the default %s under\n%s%s", i, req.Event.ToolName, req.Event.Args, open, with, read.Event.Tool, def, rules, rego)
		}
		if open.Effect == policy.EffectDeny && !open.Default {
			denied++
			if plain.Default {
				hidden++
			}
			if with.Effect != policy.EffectDeny {
				t.Fatal("a denied call gets through. " + what())
			}
		}
		known, err := dialects()
		if err != nil {
			t.Fatal(err)
		}
		served, ok := known["claude-code"].ReadServed(servedTable["claude-code"], req)
		if !ok {
			t.Fatal("the table did not reach the call. " + what())
		}
		if d := engine(says).Evaluate(served.Event, sub); d.Effect == policy.EffectDeny && !d.Default && with.Effect != policy.EffectDeny {
			t.Fatal("a call denied as the served kind gets through. " + what())
		}
		asServed := pol.Evaluate(served.Event, sub)
		classify, server := plain.Classify || asServed.Classify, plain.ServerCheck || asServed.ServerCheck
		if with.Effect == policy.EffectAllow && (with.Classify != classify || with.ServerCheck != server) {
			t.Fatal("a check a rule asks for is skipped, or one that none asks for is made. " + what())
		}
		own := plain
		if read.Event.Tool != policy.ToolOther {
			own = asServed
		}
		if with.Effect == policy.EffectAllow && (with.Classify != own.Classify || with.ServerCheck != own.ServerCheck) {
			carried++
		}
		if plain.Approve != nil {
			asked++
			if with.Effect != policy.EffectDeny && with.Approve == nil {
				t.Fatal("a call that asked a person runs unasked. " + what())
			}
		}
		if plain.Default && plain.Effect == policy.EffectDeny && with.Effect == policy.EffectAllow {
			lifted++
		}
	}
	// The test proves nothing unless the random policies reach each case.
	if denied < 200 || hidden < 20 || asked < 100 || lifted < 100 || carried < 10 {
		t.Errorf("of %d policies: a rule's deny %d, one the default hid %d, a question %d, a default deny a rule on the kind lifted %d, a check carried over from the other reading %d, want enough of each", parsed, denied, hidden, asked, lifted, carried)
	}
}

// TestServedNamesAcrossSnapshots pins where the service gets the table: from
// the snapshot it holds, so a newer snapshot's names count from the call
// after it is adopted, in a session that stays open, and a restarted service
// has them from the snapshot on disk while strazad cannot be asked.
func TestServedNamesAcrossSnapshots(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	ses, err := r.start(alice, "w1")
	if err != nil {
		t.Fatal(err)
	}
	reads := func() string {
		t.Helper()
		pol, _, _, err := r.s.Policy(context.Background(), ses)
		if err != nil {
			t.Fatal(err)
		}
		_, req := pol.decide(otherReq("NewShell", `{"command":"ls"}`), ses.Subject())
		return req.Event.Tool
	}
	if got := reads(); got != policy.ToolOther {
		t.Fatalf("read as %s under a snapshot with no table, want other", got)
	}
	r.srv.with(func() { r.srv.names = servedTable })
	r.srv.activate(t, 901)
	if ses = r.renewNow(t, ses); ses.SnapshotID != r.srv.snapID() {
		t.Fatalf("the window pins %s, want the new snapshot", ses.SnapshotID)
	}
	if got := reads(); got != policy.ToolShellExec {
		t.Fatalf("read as %s after the snapshot swap, want shell.exec", got)
	}
	r.srv.with(func() { r.srv.snapFail = http.StatusServiceUnavailable })
	r.restart()
	if ses, err = r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got != policy.ToolShellExec {
		t.Fatalf("read as %s after a restart with the snapshot on disk, want shell.exec", got)
	}
}
