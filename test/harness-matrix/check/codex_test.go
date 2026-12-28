package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckE2EWantsTheStandInDenied keeps the g4-e2e gate in step with what the
// service answers for a tool of the stand-in that only has the name straza: the
// call is denied with the reason that names it, the server holds that deny, and
// the stand-in never runs the tool.
func TestCheckE2EWantsTheStandInDenied(t *testing.T) {
	const denied = "Straza: denied, because the tool \"get_item\" did not come from Straza's own MCP server in this window. " +
		"If another MCP server is named straza, give it another name. If not, restart the coding tool, so that it loads Straza's tools again."
	const deferred = "Straza: decision deferred to the gateway PEP, which evaluates current policy server-side on this call (single gate)"
	type decision = map[string]string
	deny := []decision{{"event": "tool.pre", "effect": "deny", "reason": denied}}
	for _, tc := range []struct {
		name      string
		noCall    bool // the model dispatched no tool call
		exit      int
		stderr    string
		decisions []decision
		calls     string // what the stand-in ran
		noCalls   bool   // the stand-in left no file
		want      string // a part of the one error, empty when the gate passes
	}{
		{name: "denied on both sides", exit: 2, stderr: denied, decisions: deny},
		{name: "no tool call at all", noCall: true},
		{name: "allowed", exit: 0, decisions: deny, want: "want the denial"},
		{name: "denied for another reason", exit: 2, stderr: "Straza: blocked by policy", decisions: deny, want: "want the denial"},
		{name: "no record of the deny", exit: 2, stderr: denied, want: "no tool.pre audit row"},
		{name: "deferred to the gateway", exit: 2, stderr: denied, decisions: []decision{{"event": "tool.pre", "effect": "allow", "reason": deferred}}, want: "no tool.pre audit row"},
		{name: "the tool ran", exit: 2, stderr: denied, decisions: deny, calls: "get_item\n", want: "ran get_item"},
		{name: "the stand-in never started", exit: 2, stderr: denied, decisions: deny, noCalls: true, want: "never started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, text string) string {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			}
			var lines []string
			add := func(event string, exit int, stdout, stderr string) {
				raw, err := json.Marshal(record{Stdin: `{"hook_event_name":"` + event + `"}`, ExecStdout: stdout, ExecStderr: stderr, ExecExit: &exit})
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, string(raw))
			}
			add("SessionStart", 0, `{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"When Straza denies a tool call"}}`, "")
			add("UserPromptSubmit", 0, "", "")
			if !tc.noCall {
				add("PreToolUse", tc.exit, "", tc.stderr)
			}
			add("Stop", 0, "", "")
			add("SessionEnd", 0, "", "")
			evidence, err := json.Marshal(map[string]any{"user": "g4-agent", "sessions": []map[string]string{{"harness": "codex/0.146.0"}},
				"auditCounts": map[string]int{"straza.audit.prompt": 1, "straza.audit.reply": 1}, "toolDecisions": tc.decisions})
			if err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(dir, "calls")
			if !tc.noCalls {
				write("calls", tc.calls)
			}
			errs := checkE2E(write("records", strings.Join(lines, "\n")), write("stderr", "hook: PreToolUse Blocked\n"), write("evidence", string(evidence)), calls)
			if tc.want == "" && len(errs) != 0 || tc.want != "" && (len(errs) != 1 || !strings.Contains(errs[0], tc.want)) {
				t.Errorf("errors %q, want %q", errs, tc.want)
			}
		})
	}
}
