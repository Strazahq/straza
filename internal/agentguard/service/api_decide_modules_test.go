package service

import (
	"context"
	"testing"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/policy"
)

// TestServedNameModules pins what a Rego module reads of a call with two
// readings. The engine runs no module on a reading the profile default
// denies, so that reading's modules are asked about the decision a rule
// gives the other one, and about none when no rule allows either.
func TestServedNameModules(t *testing.T) {
	const (
		onOther  = "    - {id: on-other, tools: [other], effect: allow}\n"
		onKind   = "    - {id: on-kind, tools: [shell.exec], effect: allow}\n"
		askKind  = "    - {id: on-kind, tools: [shell.exec], effect: allow, mode: approve, approve: {roles: [straza-admin]}}\n"
		denyKind = "    - {id: on-kind, tools: [shell.exec], effect: deny}\n"
		noRule   = "    - {id: mcp, tools: [mcp.call], effect: allow}\n"
		byRule   = `deny contains "only a rule may allow" if { input.decision.default }`
		// A module with two values for one name fails when it is asked.
		fails = `v := 1 if { input.event.tool == "other" }
      v := 2 if { input.event.tool == "other" }
      deny contains "two values" if { v == 3 }`
	)
	rows := []struct {
		name, rules, rego  string
		effect, rule, tool string // tool is the kind of the reading that decided
	}{
		{"a rule on the kind, a module that denies other", onKind, `deny contains "x" if { input.event.tool == "other" }`, policy.EffectDeny, "rego", policy.ToolOther},
		{"a rule on other, a module that denies the kind", onOther, `deny contains "x" if { input.event.tool == "shell.exec" }`, policy.EffectDeny, "rego", policy.ToolShellExec},
		{"a rule on the kind, a module that denies the tool's name", onKind, `deny contains "x" if { input.event.toolName == "NewShell" }`, policy.EffectDeny, "rego", policy.ToolOther},
		{"a rule on the kind, a module that denies a default", onKind, byRule, policy.EffectAllow, "on-kind", policy.ToolShellExec},
		{"a rule on other, a module that denies a default", onOther, byRule, policy.EffectAllow, "on-other", policy.ToolOther},
		{"an approval on the kind, a module that denies a default", askKind, byRule, policy.EffectAllow, "by-strazad", policy.ToolShellExec},
		{"a rule on the kind, a module that denies its decision for other", onKind,
			`deny contains "x" if { input.event.tool == "other"; input.decision.ruleId == "on-kind" }`, policy.EffectDeny, "rego", policy.ToolOther},
		{"a rule on the kind, a module that denies what no person is asked about", onKind,
			`deny contains "x" if { input.event.tool == "other"; not input.decision.approve }`, policy.EffectDeny, "rego", policy.ToolOther},
		{"an approval on the kind, a module that denies what no person is asked about", askKind,
			`deny contains "x" if { input.event.tool == "other"; not input.decision.approve }`, policy.EffectAllow, "by-strazad", policy.ToolShellExec},
		{"a rule on the kind, a module that fails for other", onKind, fails, policy.EffectDeny, "rego", policy.ToolOther},
		{"no rule, a module that denies everything", noRule, `deny contains "x"`, policy.EffectDeny, "", policy.ToolShellExec},
		{"a deny on the kind, a module that denies everything", denyKind, `deny contains "x"`, policy.EffectDeny, "on-kind", policy.ToolShellExec},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, servedTable, setDoc("rules", row.rules, row.rego)),
				decide: func(context.Context, policy.Event) (DecideOutcome, error) {
					return DecideOutcome{Answer: agentguard.DecideResponse{Effect: policy.EffectAllow, RuleID: "by-strazad"}}, nil
				}}
			a, _ := testAPI(f, false)
			ans := decideVia(t, a, otherReq("NewShell", `{"command":"ls"}`))
			tool := ans.Journal.Tool
			if tool == "" {
				tool = policy.ToolOther
			}
			if ans.Decision.Effect != row.effect || ans.Decision.RuleID != row.rule || tool != row.tool {
				t.Errorf("decision %+v read as %s, want %s by %q read as %s", ans.Decision, tool, row.effect, row.rule, row.tool)
			}
		})
	}
}
