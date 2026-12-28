package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// keysGateSet is a set whose one rule allows, with spec before its rules
// and keys on the rule.
func keysGateSet(name, spec, keys string) string {
	if spec != keysGateAnybody {
		spec += "  match: { roles: [dev] }\n"
	}
	return "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: { name: " + name + " }\nspec:\n" + spec +
		"  rules:\n    - id: later\n      effect: allow\n" + keys
}

// keysGateAnybody is a spec part that stands for the match of keysGateSet.
const keysGateAnybody = "  match: { roles: [] }\n"

const (
	keysGateRoles = `PolicySet "keys-gate": match.roles is empty, so this policy would apply to everyone. If you want that, remove match.roles. If not, name the roles, for example roles: [dev].`
	keysGateApps  = `rule "later" of PolicySet "keys-gate": the apps key names no MCP server, and such a rule is read as one without an apps key, which is not limited to any server. Name the servers in it, for example apps: [github], or remove the key if the rule is meant for every server and for local tools.`
	keysGateTools = `rule "later" of PolicySet "keys-gate": the tools key names no tool, and such a rule is read as one without a tools key, which covers every tool. Name the tools in it, for example tools: [shell.exec], or remove the key if the rule is meant for every tool.`
)

// TestPolicyKeysGate pins the gate of a key the parser reads as something
// else than the text says, at validate and at activate: a tools or apps key
// that names nothing, and a priority with a fraction. A save names it as a
// blocker and keeps the text, and the set stays off.
func TestPolicyKeysGate(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	tok, _ := checkinToken(t, app, base)

	cases := []struct {
		name, spec, keys, want string
	}{
		{"filled keys", "  priority: 1\n", "      tools: [mcp.call]\n      apps: [github]\n", ""},
		{"an empty apps list", "", "      apps: []\n", keysGateApps},
		{"an apps key with no value", "", "      apps:\n        # - github\n", keysGateApps},
		{"an empty tools list", "", "      tools: []\n", keysGateTools},
		{"a tools key with no value", "", "      tools:\n        # - shell.exec\n", keysGateTools},
		{"a priority with a fraction", "  priority: 1.5\n", "      tools: [shell.exec]\n",
			`PolicySet "keys-gate": spec.priority is 1.5, and a priority is a whole number, so Straza would cut it to 1. Write a whole number from 0 to 1000000, for example priority: 1.`},
		{"both keys empty", "", "      tools: []\n      apps: []\n", keysGateTools + " " + keysGateApps},
		{"an approval window with a fraction", "", "      tools: [shell.exec]\n      mode: approve\n      approve: { deciders: [sponsor], timeoutSeconds: 0.5 }\n",
			`rule "later" of PolicySet "keys-gate": approve.timeoutSeconds is 0.5, and it is a whole number of seconds, so Straza would cut it to 0. Write a whole number, for example timeoutSeconds: 1.`},
		{"an empty roles list", keysGateAnybody, "      tools: [shell.exec]\n", keysGateRoles},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := keysGateSet("keys-gate", tc.spec, tc.keys)
			wantCode := http.StatusOK
			if tc.want != "" {
				wantCode = http.StatusBadRequest
			}
			var res map[string]any
			code := yamlReq(t, http.MethodPost, base+"/v1/admin/policies/validate", tok, text, &res)
			if msg, _ := res["error"].(string); code != wantCode || msg != tc.want {
				t.Errorf("validate = %d %q, want %d %q", code, msg, wantCode, tc.want)
			}

			var saved policyPayload
			if code := yamlReq(t, http.MethodPut, base+"/v1/admin/policies", tok, text, &saved); code != http.StatusOK && code != http.StatusCreated {
				t.Fatalf("save = %d, want the text kept", code)
			}
			if got := strings.Join(saved.Blockers, " "); got != tc.want {
				t.Errorf("save blockers = %q, want %q", got, tc.want)
			}
			if tc.want == "" {
				return
			}
			var act map[string]any
			code = adminReq(t, "POST", base+"/v1/admin/policies/keys-gate/activate", tok, map[string]string{"status": "active"}, &act)
			if msg, _ := act["error"].(string); code != http.StatusBadRequest || msg != tc.want {
				t.Errorf("activate = %d %q, want 400 %q", code, msg, tc.want)
			}
			if ps, err := app.store.Policies().GetByName(context.Background(), "keys-gate"); err != nil || ps.Status != "draft" {
				t.Errorf("set after the refused activate = %q, %v; want still off", ps.Status, err)
			}
		})
	}
}

// TestLiveSetKeepsKeysThatNameNothing pins the live half: a set that went
// live with such a key before the gate keeps deciding as it did, publishes
// of other sets go through, it can still be turned off, and the boot names
// it once with the gate's words. A set that is off is not named.
func TestLiveSetKeepsKeysThatNameNothing(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = log }})
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	tok, _ := checkinToken(t, app, base)
	ctx := context.Background()

	for _, seed := range []struct{ name, status, keys string }{
		{"live-apps", "active", "      apps: []\n"}, {"live-tools", "active", "      tools:\n"}, {"off-apps", "draft", "      apps: []\n"},
	} {
		if _, err := app.store.Policies().Create(ctx, store.PolicySet{Name: seed.name, Status: seed.status, YAMLSource: keysGateSet(seed.name, "", seed.keys)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.snapshots.Recompile(ctx); err != nil {
		t.Fatalf("a live set with such a key no longer compiles: %v", err)
	}
	decides := func(when, want string) {
		t.Helper()
		d := app.snapshots.Current().Engine.Evaluate(policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "ls"},
			policy.Subject{User: "kim", Roles: []string{"dev"}, Attestation: "none"})
		if d.SetName != want || d.RuleID != "later" || d.Effect != policy.EffectAllow {
			t.Errorf("%s: decision = %+v, want an allow by rule later of %s", when, d, want)
		}
	}
	decides("before any publish", "live-apps")

	// Another set still publishes beside the live ones.
	if code := yamlReq(t, http.MethodPut, base+"/v1/admin/policies", tok, keysGateSet("beside", "", "      tools: [file.read]\n"), nil); code != http.StatusCreated {
		t.Fatalf("save beside = %d", code)
	}
	var act map[string]any
	if code := adminReq(t, "POST", base+"/v1/admin/policies/beside/activate", tok, map[string]string{"status": "active"}, &act); code != http.StatusOK {
		t.Fatalf("activate beside live sets with such keys = %d %v", code, act)
	}
	decides("after another set's publish", "live-apps")

	buf.Reset()
	app.warnLegacyKeys(ctx)
	named := map[string]int{}
	for _, line := range strings.Split(buf.String(), "\n") {
		for _, name := range []string{"live-apps", "live-tools", "off-apps", "beside"} {
			if strings.Contains(line, "level=WARN") && strings.Contains(line, "set="+name) {
				named[name]++
				if !strings.Contains(line, "Name the") {
					t.Errorf("the WARN of %s does not carry the fix: %s", name, line)
				}
			}
		}
	}
	if len(named) != 2 || named["live-apps"] != 1 || named["live-tools"] != 1 {
		t.Errorf("boot WARN lines by set = %v, want one each for live-apps and live-tools:\n%s", named, buf.String())
	}

	if code := adminReq(t, "POST", base+"/v1/admin/policies/live-apps/activate", tok, map[string]string{"status": "draft"}, &act); code != http.StatusOK {
		t.Fatalf("turn off = %d %v, want 200", code, act)
	}
	decides("after live-apps went off", "live-tools")
}

// TestLiveSetKeepsEmptyMatchAndCutSeconds pins the live half for a match
// list that names nobody and an approval window with a fraction: the set
// keeps applying to everyone with the default window, and the boot names it
// once.
func TestLiveSetKeepsEmptyMatchAndCutSeconds(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, _ := testAppPreRun(t, []func(*App){func(a *App) { a.log = log }})
	ctx := context.Background()
	text := keysGateSet("live-anybody", keysGateAnybody, "      tools: [shell.exec]\n      mode: approve\n      approve: { deciders: [sponsor], timeoutSeconds: 0.5 }\n")
	if _, err := app.store.Policies().Create(ctx, store.PolicySet{Name: "live-anybody", Status: "active", YAMLSource: text}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.snapshots.Recompile(ctx); err != nil {
		t.Fatalf("a live set with such keys no longer compiles: %v", err)
	}
	d := app.snapshots.Current().Engine.Evaluate(policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "ls"},
		policy.Subject{User: "kim", Roles: []string{"qa"}, Attestation: "none"})
	if d.SetName != "live-anybody" || d.Effect != policy.EffectAllow || d.Approve == nil || d.Approve.TimeoutSeconds != 90 {
		t.Errorf("decision for another role = %+v, want an allow of live-anybody held for 90 seconds", d)
	}
	buf.Reset()
	app.warnLegacyKeys(ctx)
	for _, want := range []string{"match.roles is empty", "approve.timeoutSeconds is 0.5"} {
		if strings.Count(buf.String(), want) != 1 {
			t.Errorf("the boot names %q %d times, want once:\n%s", want, strings.Count(buf.String(), want), buf.String())
		}
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
		t.Errorf("the boot wrote %d WARN lines, want one:\n%s", n, buf.String())
	}
}
