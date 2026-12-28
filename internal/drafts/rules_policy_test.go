package drafts

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// probeDoc parses a set that matches match and holds one approve rule whose
// pool is pool, both comma-separated role lists.
func probeDoc(t *testing.T, match, pool string) policy.Document {
	t.Helper()
	doc, err := policy.Parse([]byte(`apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: { name: rules-probe }
spec:
  priority: 100
  match: { roles: [` + match + `] }
  rules:
    - id: held
      tools: [shell.exec]
      command: { allowPatterns: ["echo *"] }
      effect: allow
      mode: approve
      approve:
        roles: [` + pool + `]
      reason: "Straza: held"
`))
	if err != nil {
		t.Fatalf("parse the probe set: %v", err)
	}
	return doc
}

// policyWorld holds one role of every kind the policy rules tell apart.
func policyWorld() World {
	return World{Roles: map[string]Role{
		"sec-approvers": {Name: "sec-approvers", Kind: RoleKindApprover, Plane: "access"},
		"dev":           {Name: "dev", Kind: RoleKindApplication, Plane: "access"},
		"engineering":   {Name: "engineering", Kind: RoleKindBusiness, Plane: "access"},
		"auditor":       {Name: "auditor", Kind: RoleKindBusiness, Plane: PlaneControl},
		AdminRole:       {Name: AdminRole, Kind: RoleKindBusiness, Plane: PlaneControl},
	}}
}

func TestApprovePoolViolations(t *testing.T) {
	t.Parallel()
	fix := "only approver roles or straza-admin may decide. Create one (strazactl roles create <name> --kind approver), assign it in your identity manager, then name it here"
	cases := []struct {
		name  string
		world World
		pool  string
		want  []string
	}{
		{"an approver role is a legal pool", policyWorld(), "sec-approvers", nil},
		{"straza-admin is legal by name", policyWorld(), AdminRole, nil},
		{"an approver role the World holds and the store does not is a legal pool",
			World{Roles: map[string]Role{"release-approvers": {Name: "release-approvers", Kind: RoleKindApprover}}}, "release-approvers", nil},
		{"a name no role has is refused", policyWorld(), "ghost", []string{
			`rule "held": approve.roles names "ghost", which is not a role in Straza: create it first (strazactl roles create ghost --kind approver) or fix the name`}},
		{"a Straza role is refused", policyWorld(), "auditor", []string{`rule "held": approve.roles names "auditor" (straza role): ` + fix}},
		{"an application role is refused", policyWorld(), "dev", []string{`rule "held": approve.roles names "dev" (application role): ` + fix}},
		{"a business role is refused", policyWorld(), "engineering", []string{`rule "held": approve.roles names "engineering" (business role): ` + fix}},
		{"every refused name gets its own line, in order", policyWorld(), "dev, sec-approvers, ghost", []string{
			`rule "held": approve.roles names "dev" (application role): ` + fix,
			`rule "held": approve.roles names "ghost", which is not a role in Straza: create it first (strazactl roles create ghost --kind approver) or fix the name`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ApprovePoolViolations(tc.world, probeDoc(t, "dev", tc.pool)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("violations = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMatchRoleViolations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		match string
		want  []string
	}{
		{"an application role is a legal selector", "dev", nil},
		{"a name no role has is a legal selector", "ghost", nil},
		{"a Straza role is refused", "auditor", []string{
			`match.roles names "auditor" (straza role): a Straza role governs Straza itself and never matches sessions`}},
		{"an approver role is refused", "sec-approvers", []string{
			`match.roles names "sec-approvers" (approver role): approver roles carry no tools and never match sessions; name them in approve.roles`}},
		{"a business role is refused", "engineering", []string{
			`match.roles names "engineering" (business role): policies match the application roles that carry the tools (a session holds every role its roles compose, so those cover every holder). Name the application roles it composes instead`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := MatchRoleViolations(policyWorld(), probeDoc(t, tc.match, "sec-approvers")); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("violations = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNamesRoles(t *testing.T) {
	t.Parallel()
	plain, err := policy.Parse([]byte(`apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: { name: plain-probe }
spec:
  priority: 90
  match: { users: [kim] }
  rules:
    - id: no-rm
      tools: [shell.exec]
      command: { denyPatterns: ["rm -rf *"] }
      effect: deny
      reason: "Straza: blocked"
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pooled := probeDoc(t, "dev", "sec-approvers")
	matchOnly := probeDoc(t, "dev", "sec-approvers")
	matchOnly.Spec.Rules = nil
	poolOnly := probeDoc(t, "dev", "sec-approvers")
	poolOnly.Spec.Match.Roles = nil
	cases := []struct {
		name string
		doc  policy.Document
		want bool
	}{
		{"a set that names no role", plain, false},
		{"a set with a pool and a selector", pooled, true},
		{"a set with a selector alone", matchOnly, true},
		{"a set with a pool alone", poolOnly, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := NamesRoles(tc.doc); got != tc.want {
				t.Errorf("NamesRoles = %v, want %v", got, tc.want)
			}
			if !tc.want && (ApprovePoolViolations(World{}, tc.doc) != nil || MatchRoleViolations(World{}, tc.doc) != nil) {
				t.Error("a set that names no role is refused over a World with no roles")
			}
		})
	}
}

func TestObligationViolations(t *testing.T) {
	t.Parallel()
	const set = `apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: { name: obligations-probe }
spec:
  priority: 90
  match: { roles: [dev] }
  rules:
    - id: quiet
      tools: [shell.exec]
      command: { allowPatterns: ["echo *"] }
      effect: allow
    - id: watch-secrets
      tools: [file.read]
      paths: { allow: ["**/secrets/**"] }
      effect: allow
      OBLIGATIONS
`
	cases := []struct {
		name string
		list string
		want []string
	}{
		{"a set without the list passes", "", nil},
		{"a rule with the list is refused with both replacements named", "obligations: [redact, notify]", []string{
			"rules[1] (watch-secrets): obligations are not supported and never ran. Remove the obligations list. To keep recorded content out of the transcript, set capture.mode: redact on the set. To tell people about a call waiting on a hold, set approve.notify on the rule."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := policy.Parse([]byte(strings.Replace(set, "OBLIGATIONS", tc.list, 1)))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := ObligationViolations(doc); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("violations = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestByNameViolations pins the write gate of a rule that names harness
// tools: it lists only other, carries no other matcher and takes whole
// names, and it allows a classified tool by name only when the published
// set already did, so a set keeps that rule after a release classifies the
// tool.
func TestByNameViolations(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, rules string) policy.Document {
		t.Helper()
		doc, err := policy.Parse([]byte("apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: { name: by-name }\nspec:\n  rules:\n" + rules))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		return doc
	}
	classified := func() (map[string]string, error) {
		return map[string]string{"Bash": policy.ToolShellExec, "SubagentHandback": policy.ToolTaskSpawn}, nil
	}
	const handback = "    - id: handback\n      tools: [other]\n      toolNames: { allow: [SubagentHandback] }\n"
	cases := []struct {
		name, rules, live string
		want              []string
	}{
		{"an unclassified name passes", "    - id: future\n      tools: [other]\n      toolNames: { allow: [FutureTool] }\n", "", nil},
		{"a classified name on the deny side passes", "    - id: no-bash\n      tools: [other]\n      toolNames: { deny: [Bash] }\n", "", nil},
		{"a toolNames rule without other is not a by-name rule", "    - id: mcp\n      toolNames: { allow: [\"read_*\"] }\n", "", nil},
		{"a classified name the live set allowed stays", handback, handback, nil},
		{"a classified name on the allow side is refused", "    - id: bash\n      tools: [other]\n      toolNames: { allow: [Bash] }\n", "", []string{
			`rule "bash": toolNames.allow names Bash, which Straza already classifies as shell.exec. Allow it with a shell.exec rule, so the rules for that kind keep governing it. A straza client that still reports the tool as unclassified is too old to know it, so upgrade that client.`}},
		{"a newly added classified name is refused", handback, "    - id: handback\n      tools: [other]\n      toolNames: { deny: [SubagentHandback] }\n", []string{
			`rule "handback": toolNames.allow names SubagentHandback, which Straza already classifies as task.spawn. Allow it with a task.spawn rule, so the rules for that kind keep governing it. A straza client that still reports the tool as unclassified is too old to know it, so upgrade that client.`}},
		{"a pattern is refused", "    - id: subs\n      tools: [other]\n      toolNames: { allow: [\"Sub*\"], deny: [\"re:Cron.*\"] }\n", "", []string{
			`rule "subs": toolNames on the other tool takes exact tool names only, and "Sub*", "re:Cron.*" are patterns. Straza compares these names whole, so a pattern matches no tool. Write each name in full, for example SubagentHandback.`}},
		{"another tool kind is refused", "    - id: mixed\n      tools: [other, shell.exec]\n      toolNames: { deny: [FutureTool] }\n", "", []string{
			`rule "mixed": a rule that names harness tools in toolNames lists only other in tools, because the names pick the tools. Move the other tool kinds to a rule of their own.`}},
		{"another matcher is refused", "    - id: extra\n      tools: [other]\n      toolNames: { deny: [FutureTool] }\n      command: { denyPatterns: [\"rm *\"] }\n", "", []string{
			`rule "extra": a rule that names harness tools takes no command block, because it governs exactly the tools it names. Move that block to a rule of its own.`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var live policy.Document
			if tc.live != "" {
				live = parse(t, tc.live)
			}
			if got := ByNameViolations(parse(t, tc.rules), live, classified); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("violations = %q, want %q", got, tc.want)
			}
		})
	}
	// The gate fails closed: a table it cannot read refuses a set with a
	// by-name rule, and a set without one never reads it.
	broken := func() (map[string]string, error) { return nil, errors.New("embedded mappings unreadable") }
	future := parse(t, "    - id: future\n      tools: [other]\n      toolNames: { allow: [FutureTool] }\n")
	for _, tools := range []func() (map[string]string, error){broken, nil} {
		if got := ByNameViolations(future, policy.Document{}, tools); len(got) != 1 || !strings.Contains(got[0], "could not read its built-in tool mappings") {
			t.Errorf("violations with no table = %q, want the one fail-closed refusal", got)
		}
	}
	if got := ByNameViolations(parse(t, "    - id: plain\n      tools: [shell.exec]\n      effect: allow\n"), policy.Document{}, broken); got != nil {
		t.Errorf("a set without a by-name rule read the table: %q", got)
	}
}

// The words of a key that names nothing, after the rule and the set.
const (
	appsKeyWords  = "the apps key names no MCP server, and such a rule is read as one without an apps key, which is not limited to any server. Name the servers in it, for example apps: [github], or remove the key if the rule is meant for every server and for local tools."
	toolsKeyWords = "the tools key names no tool, and such a rule is read as one without a tools key, which covers every tool. Name the tools in it, for example tools: [shell.exec], or remove the key if the rule is meant for every tool."
)

// TestKeyViolations pins the write gate of a key the policy parser reads as
// something else than the text says: a tools or apps key that is there and
// names nothing, in each way YAML can write that, a match list that names
// nobody, and a priority or an approval window with a fraction. Every text
// here parses, so nothing but this gate refuses it.
func TestKeyViolations(t *testing.T) {
	t.Parallel()
	const head = "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: { name: keys }\nspec:\n"
	rule := func(keys string) string {
		return head + "  rules:\n    - id: one\n      effect: allow\n" + keys
	}
	apps := []string{`rule "one" of PolicySet "keys": ` + appsKeyWords}
	tools := []string{`rule "one" of PolicySet "keys": ` + toolsKeyWords}
	priority := func(got, cut string) []string {
		return []string{`PolicySet "keys": spec.priority is ` + got + `, and a priority is a whole number, so Straza would cut it to ` + cut +
			`. Write a whole number from 0 to 1000000, for example priority: ` + cut + `.`}
	}
	const one = "  rules:\n    - { id: one, effect: allow }\n"
	const (
		roles = `PolicySet "keys": match.roles is empty, so this policy would apply to everyone. If you want that, remove match.roles. If not, name the roles, for example roles: [dev].`
		users = `PolicySet "keys": match.users is empty, so this policy would apply to everyone. If you want that, remove match.users. If not, name the users, for example users: [alice].`
	)
	approve := func(knobs string) string {
		return head + "  rules:\n    - { id: one, tools: [shell.exec], effect: allow, mode: approve, approve: { " + knobs + " } }\n"
	}
	seconds := func(key, got, cut, example string) string {
		return `rule "one" of PolicySet "keys": approve.` + key + ` is ` + got + `, and it is a whole number of seconds, so Straza would cut it to ` + cut +
			`. Write a whole number, for example ` + key + `: ` + example + `.`
	}
	cases := []struct {
		name, text string
		want       []string
	}{
		{"a rule without either key passes", rule(""), nil},
		{"a rule with both keys filled passes", rule("      tools: [mcp.call]\n      apps: [github]\n"), nil},
		{"an empty apps list", rule("      apps: []\n"), apps},
		{"an apps key with every entry commented out", rule("      apps:\n        # - github\n"), apps},
		{"an apps key set to null", rule("      apps: null\n"), apps},
		{"an apps key set to a tilde", rule("      apps: ~\n"), apps},
		{"an empty tools list", rule("      tools: []\n"), tools},
		{"a tools key with every entry commented out", rule("      tools:\n        # - shell.exec\n"), tools},
		{"both keys empty, one line each", rule("      tools: []\n      apps: []\n"), []string{tools[0], apps[0]}},
		{"an empty list behind an alias", head + "  rules:\n    - { id: one, effect: allow, events: &none [], apps: *none }\n", apps},
		{"a filled list behind an alias passes", head + "  match: { users: &some [github] }\n  rules:\n    - { id: one, effect: allow, apps: *some }\n", nil},
		{"an empty list a merge key brings in", head + "  rules:\n    - &one { id: zero, effect: deny, tools: [] }\n    - { <<: *one, id: one, effect: allow }\n",
			[]string{`rule "zero" of PolicySet "keys": ` + toolsKeyWords, tools[0]}},
		{"a rule's own list over an empty one a merge key brings in passes", head + "  rules:\n    - &one { id: zero, effect: deny, tools: [] }\n    - { <<: *one, id: one, effect: allow, tools: [file.read] }\n",
			[]string{`rule "zero" of PolicySet "keys": ` + toolsKeyWords}},
		{"every offending rule, in rule order", head + "  rules:\n    - { id: zero, effect: deny, apps: [] }\n    - { id: mid, effect: deny }\n    - { id: one, effect: allow, apps: [] }\n",
			[]string{`rule "zero" of PolicySet "keys": ` + appsKeyWords, apps[0]}},
		{"a priority with a fraction", head + "  priority: 1.5\n" + one, priority("1.5", "1")},
		{"a fraction below zero, which the parser reads as zero", head + "  priority: -0.5\n" + one, priority("-0.5", "0")},
		{"a fraction behind an alias", head + "  match: { users: [&p 2.5] }\n  priority: *p\n" + one, priority("2.5", "2")},
		{"a whole priority passes", head + "  priority: 100\n" + one, nil},
		{"a whole priority written as a float passes", head + "  priority: 1e3\n" + one, nil},
		{"a priority with no value passes, because it reads as the default", head + "  priority:\n" + one, nil},
		{"no match passes and applies to everyone", head + one, nil},
		{"an empty match passes and applies to everyone", head + "  match: {}\n" + one, nil},
		{"a match with no value passes and applies to everyone", head + "  match:\n" + one, nil},
		{"filled match lists pass", head + "  match: { roles: [dev], users: [alice] }\n" + one, nil},
		{"an empty roles list", head + "  match: { roles: [] }\n" + one, []string{roles}},
		{"a roles key with every entry commented out", head + "  match:\n    roles:\n      # - dev\n" + one, []string{roles}},
		{"a roles key set to null", head + "  match: { roles: null }\n" + one, []string{roles}},
		{"an empty roles list behind an alias", head + "  match: { roles: &none [] }\n  rules:\n    - { id: one, effect: allow, tools: *none }\n", []string{roles, tools[0]}},
		{"an empty users list", head + "  match: { users: [] }\n" + one, []string{users}},
		{"both match lists empty, one line each", head + "  match: { roles: [], users: [] }\n" + one, []string{roles, users}},
		// Another list still limits these sets, so the sentence would be wrong.
		{"an empty roles list beside named users passes", head + "  match: { roles: [], users: [alice] }\n" + one, nil},
		{"an empty users list beside named roles passes", head + "  match: { roles: [dev], users: [] }\n" + one, nil},
		{"an empty roles list beside an identity passes", head + "  match: { roles: [], identity: { userType: [agent] } }\n" + one, nil},
		{"an empty roles list beside an identity with no value", head + "  match: { roles: [], identity: null }\n" + one, []string{roles}},
		{"whole seconds pass", approve("timeoutSeconds: 30, retryTTLSeconds: 60"), nil},
		{"whole seconds written as a float pass", approve("timeoutSeconds: 30.0"), nil},
		{"seconds with no value pass, because they read as the default", approve("timeoutSeconds: "), nil},
		{"a timeout with a fraction", approve("timeoutSeconds: 30.9"), []string{seconds("timeoutSeconds", "30.9", "30", "30")}},
		{"a timeout under one second, which would read as the default", approve("timeoutSeconds: 0.5"), []string{seconds("timeoutSeconds", "0.5", "0", "1")}},
		{"a timeout just below zero", approve("timeoutSeconds: -0.5"), []string{seconds("timeoutSeconds", "-0.5", "0", "1")}},
		{"a timeout of zero passes, because the parser takes it as the default", approve("timeoutSeconds: 0"), nil},
		{"a retry window with a fraction", approve("retryTTLSeconds: 1.5"), []string{seconds("retryTTLSeconds", "1.5", "1", "1")}},
		{"both windows of a ticket with a fraction, one line each", approve("class: ticket, grantTTLSeconds: 0.25, ticketTTLSeconds: 3600.5"),
			[]string{seconds("ticketTTLSeconds", "3600.5", "3600", "3600"), seconds("grantTTLSeconds", "0.25", "0", "1")}},
		{"the seconds of a rule that a person confirms", head + "  rules:\n    - { id: one, tools: [shell.exec], effect: allow, mode: confirm, approve: { timeoutSeconds: 45.5 } }\n",
			[]string{seconds("timeoutSeconds", "45.5", "45", "45")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := policy.Parse([]byte(tc.text)); err != nil {
				t.Fatalf("the parser refuses the text, so this row tests nothing: %v", err)
			}
			if got := KeyViolations(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("violations\n got %q\nwant %q", got, tc.want)
			}
		})
	}
	// strazactl policy validate reads a file of more than one set.
	stream := rule("      tools: []\n") + "---\n" + strings.Replace(rule("      apps: []\n"), "name: keys", "name: other", 1)
	if got, want := KeyViolations(stream), []string{tools[0], strings.Replace(apps[0], `"keys"`, `"other"`, 1)}; !reflect.DeepEqual(got, want) {
		t.Errorf("violations of two sets\n got %q\nwant %q", got, want)
	}
}
