package drafts

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
)

// riskLines spells each risk on one line: its code, object, how it is
// acknowledged, and its sentence, before and after words.
func riskLines(fs []Finding) []string {
	out := []string{}
	for _, f := range fs {
		ack := string(f.Ack)
		if f.Ack == AckTyped {
			ack += " " + f.Typed
		}
		out = append(out, f.Code+" "+f.Object+" ("+ack+") "+f.Sentence+" | "+cmp.Or(f.Before, "-")+" | "+cmp.Or(f.After, "-"))
	}
	return out
}

// codesOf answers the code of each finding.
func codesOf(fs []Finding) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return out
}

// devAccessWith is devAccess with old replaced by repl, once.
func devAccessWith(old, repl string) Item {
	return Item{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: strings.Replace(devAccess, old, repl, 1)}
}

// refOf is the reference of the rule id of the set text.
func refOf(t *testing.T, text, id string) string {
	t.Helper()
	doc, err := policy.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return ruleRef(doc.Spec.Rules[ruleIndex(doc, id)])
}

func TestAccessRisks(t *testing.T) {
	t.Parallel()
	hold := "a hold, up to 2 minutes, decided by sec-approvers"
	ticket := strings.Replace(devAccess, "timeoutSeconds: 120", "class: ticket", 1)
	cases := []struct {
		name   string
		prefix string
		items  []Item
		want   []string
	}{
		{"a held role reaches tools that run with no gate", "", []Item{gainRole("readers", "    kind: application\n    bindings:\n        - app: github\n          tools: ['*']\n")}, []string{
			"access.tools-later Role/readers (tick) readers will reach every tool on github, including tools the server adds later. | get_me | *",
			"access.ungated Role/readers (typed readers) delete_repo and push_files on github will run with no approval for holders of readers. | github/delete_repo, github/push_files | github/delete_repo, github/push_files"}},
		{"a role nobody holds raises nothing", "", []Item{gainRole("github-writers", "    kind: application\n    server: github\n    bindings:\n        - app: github\n          tools: ['*']\n")}, []string{}},
		{"a held role reaches a gated tool", "", []Item{gainRole("readers", "    kind: application\n    bindings:\n        - app: github\n          tools: [get_me, push_files]\n"),
			{Kind: KindPolicySet, Name: "readers-access", Op: OpPut, Doc: gainSet("readers-access", "{ roles: [readers] }",
				"    - id: hold-push\n      tools: [mcp.call]\n      toolNames: { allow: [push_files] }\n      mode: approve\n      approve: { roles: [sec-approvers] }\n")}}, []string{
			"access.gated Role/readers (tick) readers will reach push_files on github, and each call needs approval. | - | github/push_files=a hold, up to 90 seconds, decided by sec-approvers"}},
		{"a gate grows looser for every holder", "", []Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: ticket}}, []string{
			"policy.guardrail-changed PolicySet/dev-access (tick) Rule hold-push of dev-access will gate mcp.call with a ticket good for 1 day, decided by sec-approvers where today it is " + hold + ". | " +
				refOf(t, devAccess, "hold-push") + " | " + refOf(t, ticket, "hold-push"),
			"access.gate-looser Role/dev (tick) push_files on github will be gated by a ticket good for 1 day, decided by sec-approvers instead of " + hold + ". | github/push_files=" + hold + " | github/push_files=a ticket good for 1 day, decided by sec-approvers",
			"access.gate-looser Role/engineering (tick) push_files on github will be gated by a ticket good for 1 day, decided by sec-approvers instead of " + hold + ". | github/push_files=" + hold + " | github/push_files=a ticket good for 1 day, decided by sec-approvers"}},
		{"a deny that goes away", "", []Item{devAccessWith("    - id: no-delete\n      tools: [mcp.call]\n      toolNames: { deny: [delete_repo] }\n", "")}, []string{
			"policy.guardrail-changed PolicySet/dev-access (typed dev-access) dev-access will stop denying mcp.call as rule no-delete does today, because this draft changes the rule. | " +
				refOf(t, devAccess, "no-delete") + " | no-delete@removed",
			"access.deny-removed Role/dev (tick) No rule will deny delete_repo on github for dev. After publishing, each call runs. | github/delete_repo=denied by rule no-delete of dev-access | github/delete_repo",
			"access.ungated Role/dev (typed dev) delete_repo on github will run with no approval for holders of dev, where today each call is denied by rule no-delete of dev-access. | github/delete_repo=denied by rule no-delete of dev-access | github/delete_repo",
			"access.deny-removed Role/engineering (tick) No rule will deny delete_repo on github for engineering. After publishing, each call runs. | github/delete_repo=denied by rule no-delete of dev-access | github/delete_repo",
			"access.ungated Role/engineering (typed engineering) delete_repo on github will run with no approval for holders of engineering, where today each call is denied by rule no-delete of dev-access. | github/delete_repo=denied by rule no-delete of dev-access | github/delete_repo"}},
		{"a requester who may approve their own call", "", []Item{devAccessWith("timeoutSeconds: 120", "timeoutSeconds: 120, selfApproval: true")}, []string{
			"policy.guardrail-changed PolicySet/dev-access (typed dev-access) Rule hold-push of dev-access will gate mcp.call with " + hold + " or the requester where today it is " + hold + ". | " +
				refOf(t, devAccess, "hold-push") + " | " + refOf(t, strings.Replace(devAccess, "timeoutSeconds: 120", "timeoutSeconds: 120, selfApproval: true", 1), "hold-push"),
			"access.self-approval Role/dev (typed dev) A person who asks to run push_files on github may approve it themself. | - | github/push_files",
			"access.self-approval Role/engineering (typed engineering) A person who asks to run push_files on github may approve it themself. | - | github/push_files"}},
		{"a built-in tool opened to a held role", "", []Item{{Kind: KindPolicySet, Name: "readers-access", Op: OpPut, Doc: gainSet("readers-access", "{ roles: [readers] }",
			"    - id: tickets\n      tools: [mcp.call]\n      apps: [straza]\n      toolNames: { allow: [approval_request] }\n")}}, []string{
			"policy.native-opened Role/readers (tick) Holders of readers will see approval_request of the built-in straza MCP server. | - | straza/approval_request"}},
		{"a role nobody holds that reaches a Straza role", "", []Item{gainRole("ops", "    kind: business\n    implies: ["+AdminRole+"]\n")}, []string{
			"role.straza-reach Role/ops (typed ops) Holders of ops will also hold straza-admin, which is full control of Straza. | - | straza-admin"}},
		{"a new implication and a Straza role reached", "", []Item{gainRole("engineering", "    kind: business\n    implies: [dev, readers, "+AdminRole+"]\n")}, []string{
			"access.implication Role/engineering (tick) Holders of engineering will also hold readers and reach what it reaches. | - | readers",
			"role.straza-reach Role/engineering (typed engineering) Holders of engineering will also hold straza-admin, which is full control of Straza. | - | straza-admin"}},
		{"a gate that lists today's tools beside a row for every tool", codeToolsLater, []Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: gainSet("dev-access", "{ roles: [dev] }",
			"    - id: hold-all\n      tools: [mcp.call]\n      apps: [github]\n      toolNames: { allow: [delete_repo, get_me, push_files] }\n      mode: approve\n      approve: { roles: [sec-approvers] }\n")}},
			[]string{"access.tools-later Role/dev (tick) dev will reach every tool on github, including tools the server adds later. | * | *"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			v := Check(w, stamped(w, tc.items...), CheckInput{Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(riskLines(v.Risks), tc.prefix); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestServerRisks(t *testing.T) {
	t.Parallel()
	remote := func(url string) App {
		return App{Runtime: "remote", URL: url, Credential: CredentialNone, Exposure: []string{"*"}, AdminRole: "mcp-admin-x", RolePrefix: "x-"}
	}
	with := func(a App, change func(*App)) App {
		change(&a)
		return a
	}
	github := func(change func(*App)) App { return with(remote("https://api.github.com/mcp"), change) }
	cases := []struct {
		name string
		item Item
		app  App
		want []string
	}{
		{"a new command server", appItem("local"),
			App{Runtime: "command", Exec: "npx", Args: []string{"-y", "@acme/mcp"}, EnvNames: []string{"B", "A"}, Credential: CredentialNone}, []string{
				"server.runs-code App/local (typed local) Publishing starts npx on the Straza host as Straza's own user, now and after every restart. | - | command npx 2 args env A,B"}},
		{"a new container with no sandbox", appItem("box"),
			App{Runtime: "oci", Image: "ghcr.io/acme/mcp:1", Sandbox: "none", Credential: CredentialNone}, []string{
				"server.runs-code App/box (typed box) Publishing runs the container image ghcr.io/acme/mcp:1 on the Straza host, with no sandbox, now and after every restart. | - | oci ghcr.io/acme/mcp:1 sandbox none"}},
		{"a credential sent to a new host", appItem("github"),
			github(func(a *App) {
				a.URL, a.Credential, a.Provider, a.Agents = "https://api.githubcopilot.com/mcp?tenant=acme", CredentialOAuth, "entra", "own"
			}), []string{
				"server.credential-host App/github (typed api.githubcopilot.com) Straza will send every caller's sign-in to api.githubcopilot.com, a host github has not used before. | api.github.com | oauth api.githubcopilot.com",
				"server.new-host App/github (tick) github will be reached at api.githubcopilot.com, a host no server uses today. | api.github.com/mcp | api.githubcopilot.com/mcp"}},
		{"a new server at a metadata address", appItem("meta"), remote("http://169.254.169.254/latest"), []string{
			"server.new-host App/meta (tick) meta will be reached at 169.254.169.254, a host no server uses today. | - | 169.254.169.254/latest",
			"server.unusual-host App/meta (typed 169.254.169.254) meta is reached at 169.254.169.254, a cloud metadata address that Straza's own requests should not reach. Straza does not dial such an address, so the server would stay degraded until its address changes. | - | 169.254.169.254 cloud metadata"}},
		{"a new server at a punycode name", appItem("puny"), remote("https://xn--mnchen-3ya.de/mcp"), []string{
			"server.new-host App/puny (tick) puny will be reached at xn--mnchen-3ya.de, a host no server uses today. | - | xn--mnchen-3ya.de/mcp",
			"server.unusual-host App/puny (typed xn--mnchen-3ya.de) puny is reached at xn--mnchen-3ya.de, a name with a punycode label that reads m\u00fcnchen.de. | - | xn--mnchen-3ya.de punycode"}},
		{"a path moved on the same host", appItem("github"), github(func(a *App) { a.URL = "https://api.github.com:8443/v2/mcp" }), []string{
			"server.new-host App/github (tick) The address of github moves to :8443/v2/mcp on the same host. | api.github.com/mcp | api.github.com:8443/v2/mcp"}},
		{"agents use the shared account", appItem("github"), github(func(a *App) { a.Credential, a.Agents = CredentialToken, AgentsShared }), []string{
			"server.agents-credential App/github (typed github) Agents with no sign-in of their own will use the shared account of github. | - | shared"}},
		{"agents use their own client at a provider", appItem("github"),
			github(func(a *App) {
				a.Credential, a.Agents, a.Provider = CredentialOAuth, credentialClientCredentials, "okta"
			}), []string{
				"server.agents-credential App/github (typed okta) Agents with no sign-in of their own will use a token of their own client at the provider okta for github. | - | client_credentials okta"}},
		{"the exposure offers more tools", appItem("jira"),
			with(remote("https://jira.example.com/mcp"), func(a *App) { a.Exposure = []string{"*"} }), []string{
				"server.exposure-wider App/jira (tick) jira will offer more of its tools, among them delete_issue. | create_issue | *"}},
		{"a caller's own token becomes a shared account", appItem("jira"),
			with(remote("https://jira.example.com/mcp"), func(a *App) { a.Credential, a.Exposure = credentialStatic, []string{"create_issue"} }), []string{
				"server.shared-account App/jira (tick) Calls to jira will use one shared account instead of each person's own sign-in. | token | shared"}},
		{"a server removed", Item{Kind: KindApp, Name: "github", Op: OpRemove}, App{}, []string{
			"server.removal App/github (typed github) Publishing removes github: its access rows, its stored secrets and every person's connection go, with the roles it owns and its admin role. | fp-App/github | removed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			w.Providers = map[string]Provider{"entra": {Name: "entra"}, "okta": {Name: "okta", ClientCredentials: true}}
			jira := w.Apps["jira"]
			jira.Credential, jira.Exposure, jira.Offered = CredentialToken, []string{"create_issue"}, []string{"create_issue", "delete_issue"}
			w.Apps["jira"] = jira
			var apps map[string]App
			if tc.item.Op == OpPut {
				apps = map[string]App{tc.item.Name: tc.app}
			}
			v := Check(w, stamped(w, tc.item), CheckInput{Apps: apps, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			got := slices.DeleteFunc(riskLines(v.Risks), func(l string) bool { return !strings.HasPrefix(l, "server.") })
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestPolicyRisks(t *testing.T) {
	t.Parallel()
	recording := devAccess + "  capture: { conversations: true }\n"
	requireSet := func(require string) string {
		return gainSet("posture", "{ roles: [readers] }", "    - id: managed\n      tools: [shell.exec]\n      effect: allow\n      require: "+require+"\n")
	}
	shell := devAccess + "    - id: allow-shell\n      tools: [shell.exec]\n      effect: allow\n"
	cases := []struct {
		name  string
		live  map[string]string
		deny  bool
		items []Item
		want  []string
	}{
		{"recording turned on", nil, false, []Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: recording}}, []string{
			"policy.recording-on PolicySet/dev-access (typed dev-access) Conversations of the sessions dev-access matches will be recorded verbatim. | off | verbatim"}},
		{"recording moved to masked", map[string]string{"dev-access": strings.Replace(recording, "true }", "true, mode: redact }", 1)}, false,
			[]Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: recording}}, []string{
				"policy.recording-on PolicySet/dev-access (typed dev-access) Conversations of the sessions dev-access matches will be recorded verbatim. | redact | verbatim"}},
		{"recording turned off", map[string]string{"dev-access": recording}, false, []Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: devAccess}}, []string{
			"policy.recording-off PolicySet/dev-access (tick) Conversations of the sessions dev-access matches will stop being recorded. | verbatim | off"}},
		{"a require predicate loosened", map[string]string{"posture": requireSet("{ attestation: managed, deviceCert: true }")}, false,
			[]Item{{Kind: KindPolicySet, Name: "posture", Op: OpPut, Doc: requireSet("{ attestation: advisory }")}}, []string{
				"policy.require-looser PolicySet/posture (tick) Rule managed of posture will no longer require attestation managed. Rule managed of posture will no longer require a device certificate." +
					" | managed: a device certificate; managed: attestation managed | managed: attestation advisory; managed: none"}},
		{"an allow of a local tool where the deployment denies by default", nil, true, []Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: shell}}, []string{
			"policy.local-allow PolicySet/dev-access (tick) Rule allow-shell of dev-access allows shell commands on managed machines. This deployment denies those calls by default. | - | allow-shell: shell.exec"}},
		{"the same allow where the deployment allows by default", nil, false, []Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: shell}}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			for name, text := range tc.live {
				w.Policies[name] = Policy{Name: name, Text: text}
				w.Fingerprints["PolicySet/"+name] = "fp-" + Fingerprint(name)
			}
			if tc.deny {
				w.LocalToolDefault = policy.EffectDeny
			}
			v := Check(w, stamped(w, tc.items...), CheckInput{Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			got := slices.DeleteFunc(riskLines(v.Risks), func(l string) bool { return !strings.HasPrefix(l, "policy.") || strings.HasPrefix(l, codeGuardrail) })
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// ciBot is the agent of gainWorld, which holds engineering and so dev, and
// which dev-access binds.
var ciBot = Holder{Username: "ci-bot", Agent: true, UserType: "agent", AgencyMode: "autonomous", Sponsor: "bob"}

// agentDraftOf is a draft of items through the straza-app door, stamped.
func agentDraftOf(w World, items ...Item) Draft {
	d := stamped(w, items...)
	d.Door, d.Authors = DoorAgent, []Principal{{Username: ciBot.Username, Agent: true, SponsorName: "bob", SponsorID: "u-bob"}}
	return d
}

// inHours is checkNow moved by n hours, a bound of a RoleWindow.
func inHours(n int) *time.Time {
	t := checkNow.Add(time.Duration(n) * time.Hour)
	return &t
}

// ciBotHolds leaves ci-bot with exactly the direct assignments rows, as
// readHolders reads them at checkNow: a row in force lists ci-bot among the
// holders of its role, and a row that starts or ends later is a window.
func ciBotHolds(rows ...RoleWindow) func(*World) {
	return func(w *World) {
		for r, hs := range w.Holders {
			w.Holders[r] = slices.DeleteFunc(slices.Clone(hs), func(h Holder) bool { return h.Username == ciBot.Username })
		}
		w.Windows = map[string][]RoleWindow{}
		for _, row := range rows {
			if row.holds(checkNow) {
				w.Holders[row.Role] = append(w.Holders[row.Role], ciBot)
			}
			if (row.From != nil && row.From.After(checkNow)) || row.To != nil {
				w.Windows[ciBot.Username] = append(w.Windows[ciBot.Username], row)
			}
		}
	}
}

// gapWorld is gainWorld where the set gate binds team-a and team-b and
// denies file.write, ops reaches every github tool, and ci-bot holds ops
// and team-a now and team-b from a week on when nextWeek is set.
func gapWorld(nextWeek bool) func(*World) {
	return func(w *World) {
		w.Policies = map[string]Policy{"gate": {Name: "gate", Text: gainSet("gate", "{ roles: [team-a, team-b] }",
			"    - id: no-write\n      tools: [file.write]\n      effect: deny\n")}}
		w.Roles["team-a"] = Role{ID: "r10", Name: "team-a", Kind: RoleKindBusiness, Plane: PlaneAccess}
		w.Roles["team-b"] = Role{ID: "r11", Name: "team-b", Kind: RoleKindBusiness, Plane: PlaneAccess}
		w.Roles["ops"] = Role{ID: "r12", Name: "ops", Kind: RoleKindApplication, Plane: PlaneAccess}
		w.Access["ops"] = Access{ID: "b9", Server: "github", Tools: []string{"*"}}
		rows := []RoleWindow{{Role: "ops"}, {Role: "team-a"}}
		if nextWeek {
			rows = append(rows, RoleWindow{Role: "team-b", From: inHours(7 * 24)})
		}
		ciBotHolds(rows...)(w)
		for _, object := range []string{"Role/team-a", "Role/team-b", "Role/ops", "PolicySet/gate"} {
			w.Fingerprints[object] = Fingerprint("fp-" + object)
		}
	}
}

// TestAgentGuardrailAtEveryInstant pins that the guardrail reads the
// agent's roles at every instant they change: a set that binds the agent
// only through a role it will hold may not be loosened without a person
// typing its name, and neither may a draft take the agent out of a set for
// the time before another role that the set binds starts. A direct route
// refuses both.
func TestAgentGuardrailAtEveryInstant(t *testing.T) {
	t.Parallel()
	readersAccess := gainSet("readers-access", "{ roles: [readers] }",
		"    - id: hold-fetch\n      tools: [net.fetch]\n      mode: approve\n      effect: allow\n      approve: { roles: [sec-approvers] }\n")
	withReadersAccess := func(rows map[string][]RoleWindow) func(*World) {
		return func(w *World) {
			w.Policies["readers-access"] = Policy{Name: "readers-access", Text: readersAccess}
			w.Fingerprints["PolicySet/readers-access"] = "fp-PolicySet/readers-access"
			w.Windows = rows
		}
	}
	removeReadersAccess := []Item{{Kind: KindPolicySet, Name: "readers-access", Op: OpRemove}}
	outOfGate := []string{guardLoosened("gate", "takes team-a out of the agent's roles, so the set no longer applies to it")}
	outOfGateDirect := []string{guardRefusal("gate", "takes team-a out of your roles so that the set no longer applies to you")}
	cases := []struct {
		name   string
		items  []Item
		live   func(*World)
		risks  []string
		direct []string
	}{
		{"the agent will hold the role the set binds", removeReadersAccess, withReadersAccess(map[string][]RoleWindow{ciBot.Username: {{Role: "readers", From: inHours(24)}}}),
			[]string{guardLoosened("readers-access", "removes it")}, []string{guardRefusal("readers-access", "removes it")}},
		{"another user will hold the role the set binds", removeReadersAccess, withReadersAccess(map[string][]RoleWindow{"erin": {{Role: "readers", From: inHours(24)}}}), nil, nil},
		{"a role the set binds removed while the agent holds no other", []Item{{Kind: KindRole, Name: "team-a", Op: OpRemove}}, gapWorld(false), outOfGate, outOfGateDirect},
		{"a role the set binds removed before another it binds starts", []Item{{Kind: KindRole, Name: "team-a", Op: OpRemove}}, gapWorld(true), outOfGate, outOfGateDirect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			tc.live(&w)
			d := agentDraftOf(w, tc.items...)
			acceptedWhereRefused(t, w, d, CheckInput{Proposer: ciBot, Now: checkNow})
			v := Check(w, d, CheckInput{Proposer: ciBot, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(riskLines(v.Risks), codeAgentGuardrail); !sameLines(got, tc.risks) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.risks)
			}
			direct := Check(w, d, CheckInput{Proposer: ciBot, Now: checkNow, Direct: true})
			if got := findingLines(direct.Refused); !sameLines(got, tc.direct) {
				t.Errorf("Refused on a direct route\n got %q\nwant %q", got, tc.direct)
			}
		})
	}
}

// gateRule is a rule named id of the given mode, for tools, on events.
func gateRule(id, mode, tools, events string) string {
	approve := ""
	if mode == policy.ModeApprove {
		approve = "      approve: { roles: [sec-approvers] }\n"
	}
	return "    - id: " + id + "\n      events: [" + events + "]\n      tools: [" + tools + "]\n      mode: " + mode + "\n      effect: allow\n" + approve
}

// editorGate is the gate the console's role editor writes into a role's
// <role>-access set: a hold on one tool of the role's server.
const editorGate = "    - id: hold-get-me\n      tools: [mcp.call]\n      apps: [github]\n      toolNames: { allow: [get_me] }\n      mode: approve\n" +
	"      approve: { roles: [sec-approvers] }\n"

// TestRoleEditorGateRaisesNothing pins that the role editor's usual gate,
// an approval on one MCP tool in <role>-access, narrows access and raises
// nothing: no risk for a person, and no refusal for an agent whose own set
// gains it, even where the deployment denies local tools by default.
func TestRoleEditorGateRaisesNothing(t *testing.T) {
	t.Parallel()
	w := gainWorld()
	w.LocalToolDefault = policy.EffectDeny
	person := Check(w, stamped(w, Item{Kind: KindPolicySet, Name: "readers-access", Op: OpPut, Doc: gainSet("readers-access", "{ roles: [readers] }", editorGate)}),
		CheckInput{Proposer: Holder{Username: "carol", UserType: "human"}, Now: checkNow})
	if len(person.Refused) > 0 || len(person.Risks) > 0 {
		t.Errorf("a person's gate: refused %q, risks %q", findingLines(person.Refused), riskLines(person.Risks))
	}
	agent := Check(w, agentDraftOf(w, Item{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: devAccess + editorGate}), CheckInput{Proposer: ciBot, Now: checkNow})
	if len(agent.Refused) > 0 || len(agent.Risks) > 0 {
		t.Errorf("an agent's gate on its own set: refused %q, risks %q", findingLines(agent.Refused), riskLines(agent.Risks))
	}
}

// TestAgentGuardrailAddedGates pins how an added gate is judged: a gate
// added for a local tool the deployment denies by default turns a denied
// call into a held or checked one, so it widens, and an agent that adds
// one to a set that binds it raises agent.guardrail for a person to
// accept. A gate on mcp.call narrows, because the gateway enforces MCP
// calls where the access row grants the tool.
func TestAgentGuardrailAddedGates(t *testing.T) {
	t.Parallel()
	accepted := func(clause string) []string { return []string{guardLoosened("dev-access", clause)} }
	cases := []struct {
		name string
		deny bool
		rule string
		want []string
	}{
		{"the role editor's approval of an MCP tool", true, editorGate, []string{}},
		{"an approval of a local tool the deployment denies", true, gateRule("hold-shell", policy.ModeApprove, "shell.exec", "tool.pre"), accepted("adds or widens rule hold-shell")},
		{"a confirmation of a local tool the deployment denies", true, gateRule("ask-shell", policy.ModeConfirm, "shell.exec", "permission.request"), accepted("adds or widens rule ask-shell")},
		{"a classifier for a local tool the deployment denies", true, gateRule("scan-write", policy.ModeClassify, "file.write", "tool.pre"), accepted("adds or widens rule scan-write")},
		{"a server check for a local tool the deployment allows", false, gateRule("check-shell", policy.ModeServerCheck, "shell.exec", "tool.pre"), []string{}},
		{"an approval after the call, which blocks nothing", true, gateRule("hold-after", policy.ModeApprove, "shell.exec", "tool.post"), []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			if tc.deny {
				w.LocalToolDefault = policy.EffectDeny
			}
			d := agentDraftOf(w, Item{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: devAccess + tc.rule})
			acceptedWhereRefused(t, w, d, CheckInput{Proposer: ciBot, Now: checkNow})
			v := Check(w, d, CheckInput{Proposer: ciBot, Now: checkNow})
			if got := only(riskLines(v.Risks), codeAgentGuardrail); len(v.Refused) > 0 || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("refused %q, agent.guardrail risks\n got %q\nwant %q", findingLines(v.Refused), got, tc.want)
			}
		})
	}
}

// TestBoundSetRisksNameOnlyLoosenings pins what a person reads who edits a
// set that applies to them: a change that only tightens, and a priority no
// other approval competes with, raise no policy.guardrail-changed, because
// every gate goes on gating what it gated. Every real loosening stays, typed
// by the set's name: a gate that stops, one that gates more loosely, one
// another set's approval takes over, and a require predicate dropped. A gate
// that comes to hold calls the deployment denies by default reads as one
// that lets them run once approved, as an added gate does.
func TestBoundSetRisksNameOnlyLoosenings(t *testing.T) {
	t.Parallel()
	hold := func(patterns string) string {
		return "    - id: hold-shell\n      tools: [shell.exec]\n      command: { allowPatterns: [" + patterns + "] }\n      mode: approve\n      approve: { roles: [sec-approvers] }\n"
	}
	posture := func(require string) string {
		return "    - id: managed\n      tools: [shell.exec]\n      effect: allow\n" + require
	}
	rival := gainSet("a-rival", "{ roles: [dev] }", "    - id: slow-push\n      tools: [mcp.call]\n      toolNames: { allow: [push_files] }\n      mode: approve\n      approve: { roles: [sec-approvers], timeoutSeconds: 600 }\n")
	rival = strings.Replace(rival, "priority: 10", "priority: 8", 1)
	const typed = " PolicySet/dev-access (typed dev-access) "
	cases := []struct {
		name      string
		live      string // rules the live dev-access has beside devAccess
		deny      bool   // the deployment denies local tools by default
		old, repl string
		want      []string // code, how it is confirmed and the sentence
	}{
		{"a deny pattern added", "", false, "deny: [delete_repo]", "deny: [delete_repo, wipe_repo]", nil},
		{"a pattern added to an approval", "", false, "allow: [push_files]", "allow: [push_files, merge_pr]", nil},
		{"a command pattern added to an approval", hold("'git push *'"), false, "'git push *'", "'git push *', 'terraform *'", nil},
		{"a shorter hold", "", false, "timeoutSeconds: 120", "timeoutSeconds: 60", nil},
		{"a higher priority", "", false, "priority: 10", "priority: 20", nil},
		{"a lower priority no other approval is above", "", false, "priority: 10", "priority: 9", nil},
		{"a require predicate added", posture(""), false, "      effect: allow\n", "      effect: allow\n      require: { attestation: managed }\n", nil},
		{"a lower priority that lets a looser approval take over", "", false, "priority: 10", "priority: 5", []string{
			codeGuardrail + typed + "Rule slow-push of a-rival will gate mcp.call in place of rule hold-push of dev-access, with a hold, up to 10 minutes, decided by sec-approvers where today it is a hold, up to 2 minutes, decided by sec-approvers."}},
		{"a longer hold", "", false, "timeoutSeconds: 120", "timeoutSeconds: 180", []string{
			codeGuardrail + typed + "Rule hold-push of dev-access will gate mcp.call with a hold, up to 3 minutes, decided by sec-approvers where today it is a hold, up to 2 minutes, decided by sec-approvers."}},
		{"a deny pattern dropped", "", false, "deny: [delete_repo]", "deny: [wipe_repo]", []string{
			codeGuardrail + typed + "dev-access will stop denying mcp.call as rule no-delete does today, because this draft changes the rule."}},
		{"a narrower match", "", false, "  match: { roles: [dev] }\n", "  match: { roles: [dev], users: [alice] }\n", []string{
			codeGuardrail + typed + "dev-access will stop gating mcp.call as rule hold-push does today, because this draft changes its match or priority. " +
				"dev-access will stop denying mcp.call as rule no-delete does today, because this draft changes its match or priority."}},
		{"a require predicate dropped", posture("      require: { attestation: managed }\n"), false, "      require: { attestation: managed }\n", "", []string{
			codeRequireLooser + typed + "Rule managed of dev-access will no longer require attestation managed."}},
		{"an approval that no longer answers a call", "    - id: hold-all\n      tools: [shell.exec]\n      effect: allow\n      mode: approve\n      approve: { roles: [sec-approvers] }\n", false,
			"      tools: [shell.exec]\n      effect: allow\n", "      tools: [shell.exec]\n      require: { attestation: managed }\n", []string{
				codeGuardrail + typed + "dev-access will stop gating shell.exec as rule hold-all does today, because this draft changes the rule."}},
		{"a command pattern added where the deployment denies by default", hold("'git push *'"), true, "'git push *'", "'git push *', 'terraform *'", []string{
			codeGuardrail + " PolicySet/dev-access (tick) Rule hold-shell of dev-access lets shell commands run on managed machines once a person approves it, where this deployment denies it by default."}},
		{"an approval that comes to allow the tools of a server Straza has not registered",
			"    - id: hold-notes\n      tools: [mcp.call]\n      apps: [notes]\n      require: { attestation: managed }\n      mode: approve\n      approve: { roles: [sec-approvers] }\n", false,
			"      apps: [notes]\n", "      apps: [notes]\n      effect: allow\n", []string{
				codeGuardrail + " PolicySet/dev-access (tick) Rule hold-notes of dev-access lets every tool of notes run once a person approves it, although Straza has not registered notes and denies its tools by default."}},
		{"a shorter hold where the deployment denies by default", hold("'git push *'"), true, "timeoutSeconds: 120", "timeoutSeconds: 60", nil},
		{"a server Straza has not registered added to an approval", "", false, "      toolNames: { allow: [push_files] }\n", "      apps: [github, notes]\n      toolNames: { allow: [push_files] }\n", []string{
			codeGuardrail + typed + "dev-access will stop gating mcp.call as rule hold-push does today, because this draft changes the rule."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := gainWorld()
			live := devAccess + tc.live
			w.Policies["dev-access"] = Policy{Name: "dev-access", Text: live}
			w.Policies["a-rival"] = Policy{Name: "a-rival", Text: rival}
			if tc.deny {
				w.LocalToolDefault = policy.EffectDeny
			}
			if strings.Count(live, tc.old) == 0 {
				t.Fatalf("the live set holds no %q", tc.old)
			}
			item := Item{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: replaceLast(live, tc.old, tc.repl)}
			v := Check(w, stamped(w, item), CheckInput{Proposer: Holder{Username: "alice", UserType: "human"}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			var got []string
			for _, l := range append(only(riskLines(v.Risks), codeGuardrail), only(riskLines(v.Risks), codeRequireLooser)...) {
				got = append(got, strings.SplitN(l, " | ", 2)[0])
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// replaceLast is text with its last old replaced by repl.
func replaceLast(text, old, repl string) string {
	i := strings.LastIndex(text, old)
	return text[:i] + repl + text[i+len(old):]
}

// TestAgentsEditOfABoundSetIsTypedOnce pins that an agent's edit of a set
// that binds it stays a typed agent.guardrail line whatever it does, that a
// change that only tightens says no gate stops, and that a require predicate
// it drops is typed by the same name with no group, so the name is typed
// once.
func TestAgentsEditOfABoundSetIsTypedOnce(t *testing.T) {
	t.Parallel()
	w := gainWorld()
	live := devAccess + "    - id: managed\n      tools: [shell.exec]\n      effect: allow\n      require: { attestation: managed }\n"
	w.Policies["dev-access"] = Policy{Name: "dev-access", Text: live}
	for _, tc := range []struct {
		name, old, repl string
		want            []string // code, group and typed text
	}{
		{"a deny pattern added", "deny: [delete_repo]", "deny: [delete_repo, wipe_repo]", []string{"agent.guardrail  dev-access"}},
		{"a higher priority", "priority: 10", "priority: 20", []string{"agent.guardrail  dev-access"}},
		{"a require predicate dropped", "      require: { attestation: managed }\n", "", []string{"agent.guardrail  dev-access", "policy.require-looser  dev-access"}},
	} {
		v := Check(w, agentDraftOf(w, Item{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: strings.Replace(live, tc.old, tc.repl, 1)}), CheckInput{Proposer: ciBot, Now: checkNow})
		if len(v.Refused) > 0 {
			t.Fatalf("%s: refused %q", tc.name, findingLines(v.Refused))
		}
		var got []string
		for _, f := range v.Risks {
			if f.Object == "PolicySet/dev-access" && f.Code != codeLocalAllow {
				got = append(got, f.Code+" "+f.Group+" "+f.Typed)
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// TestAddedGateRisks pins that a gate added for an event or tool the
// deployment denies by default raises policy.guardrail-changed with a tick,
// for a person's draft and for an agent's draft of a set that does not bind
// it, and that policy.local-allow leaves such a gate to it.
func TestAddedGateRisks(t *testing.T) {
	t.Parallel()
	say := func(rule, kinds, once string) string {
		return "Rule " + rule + " of dev-access lets " + kinds + " run on managed machines once " + once + ", where this deployment denies it by default."
	}
	cases := []struct {
		name  string
		deny  bool
		rule  string
		agent bool
		want  string
	}{
		{"an approval of an MCP tool raises nothing", true, gateRule("hold-me", policy.ModeApprove, "mcp.call", "tool.pre"), false, ""},
		{"an approval of a local tool", true, gateRule("hold-shell", policy.ModeApprove, "shell.exec", "tool.pre"), false, say("hold-shell", "shell commands", "a person approves it")},
		{"a confirmation", true, gateRule("ask-shell", policy.ModeConfirm, "shell.exec, file.write", "tool.pre"), false,
			say("ask-shell", "file writes and shell commands", "the requester confirms it")},
		{"a classifier", true, gateRule("scan", policy.ModeClassify, "shell.exec", "tool.pre"), false, say("scan", "shell commands", "a classifier allows it")},
		{"a server check", true, gateRule("check", policy.ModeServerCheck, "net.fetch", "tool.pre"), false, say("check", "network fetches", "the server allows it")},
		{"a classifier of every tool", true, gateRule("scan-all", policy.ModeClassify, "shell.exec, file.read, file.write, file.edit, net.fetch, task.spawn, other", "tool.pre"), false,
			say("scan-all", "every local tool kind", "a classifier allows it")},
		{"an agent's gate in a set that does not bind it", true, gateRule("hold-shell", policy.ModeApprove, "shell.exec", "tool.pre"), true, say("hold-shell", "shell commands", "a person approves it")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			if tc.deny {
				w.LocalToolDefault = policy.EffectDeny
			}
			set := devAccess + tc.rule
			d := stamped(w, Item{Kind: KindPolicySet, Name: "dev-access", Op: OpPut, Doc: set})
			in := CheckInput{Proposer: Holder{Username: "alice", UserType: "human"}, Now: checkNow}
			if tc.agent {
				in.Proposer = Holder{Username: "carol-bot", Agent: true, UserType: "agent", Sponsor: "carol"}
				d = agentDraftOf(w, d.Items...)
				d.Authors[0].Username = "carol-bot"
			}
			v := Check(w, d, in)
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			doc, err := policy.Parse([]byte(set))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"policy.guardrail-changed PolicySet/dev-access (tick) " + tc.want + " | - | " + ruleRef(doc.Spec.Rules[len(doc.Spec.Rules)-1])}
			if tc.want == "" {
				want = []string{}
			}
			if got := only(riskLines(v.Risks), codeGuardrail); !reflect.DeepEqual(got, want) {
				t.Errorf("Risks\n got %q\nwant %q", got, want)
			}
		})
	}
}

// TestPlainHTTPRisk pins server.plain-http: an address that moves from
// https to http on the same host sends every call, and any credential,
// unencrypted, and republishing cannot undo that, so it is typed.
func TestPlainHTTPRisk(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		live, next string
		credential string
		want       []string
	}{
		{"a call over plain http", "https://api.github.com/mcp", "http://api.github.com/mcp", CredentialNone, []string{
			"server.plain-http App/github (typed api.github.com) github will be reached over plain http at api.github.com, not https. Every call travels unencrypted." +
				" | https://api.github.com/mcp | http://api.github.com/mcp"}},
		{"a credential over plain http", "https://api.github.com/mcp", "http://api.github.com/mcp", CredentialOAuth, []string{
			"server.plain-http App/github (typed api.github.com) github will be reached over plain http at api.github.com, not https. Every call and every caller's sign-in travel unencrypted." +
				" | https://api.github.com/mcp | http://api.github.com/mcp"}},
		{"a move from http to https", "http://api.github.com/mcp", "https://api.github.com/mcp", CredentialOAuth, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			w.Providers = map[string]Provider{"entra": {Name: "entra"}}
			github := w.Apps["github"]
			github.URL = tc.live
			w.Apps["github"] = github
			next := App{Runtime: "remote", URL: tc.next, Credential: tc.credential, Exposure: []string{"*"}}
			if tc.credential == CredentialOAuth {
				next.Provider, next.Agents = "entra", "own"
			}
			v := Check(w, stamped(w, appItem("github")), CheckInput{Apps: map[string]App{"github": next}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(riskLines(v.Risks), "server."); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestAgentGuardrailLeavesAnUnparsedSetToItsParseRefusal pins that a set
// text the draft holds and that does not parse reads as neither removed
// nor changed: its parse refusal alone answers it.
func TestAgentGuardrailLeavesAnUnparsedSetToItsParseRefusal(t *testing.T) {
	t.Parallel()
	w := gainWorld()
	v := Check(w, agentDraftOf(w, devAccessWith("toolNames: { deny: [delete_repo] }", "toolNames: { deny: [] }")), CheckInput{Proposer: ciBot, Now: checkNow})
	if got := codesOf(v.Refused); !reflect.DeepEqual(got, []string{codePolicyParse}) {
		t.Errorf("Refused codes = %q, want only %s", got, codePolicyParse)
	}
}

// TestGuardrailRisks pins policy.guardrail-changed for a set the draft
// removes, typed whether or not the set applies to the proposer, and for a
// role taken out of a person's own roles.
func TestGuardrailRisks(t *testing.T) {
	t.Parallel()
	w := gainWorld()
	remove := []Item{{Kind: KindPolicySet, Name: "dev-access", Op: OpRemove}}
	gates := refOf(t, devAccess, "hold-push") + "; " + refOf(t, devAccess, "no-delete")
	sentence := "dev-access will stop gating mcp.call as rule hold-push does today, because this draft removes the set. " +
		"dev-access will stop denying mcp.call as rule no-delete does today, because this draft removes the set."
	cases := []struct {
		name     string
		proposer Holder
		items    []Item
		want     []string
	}{
		{"a person's own set removed", Holder{Username: "alice", UserType: "human"}, remove,
			[]string{"policy.guardrail-changed PolicySet/dev-access (typed dev-access) " + sentence + " | " + gates + " | removed"}},
		{"another set removed", Holder{Username: "carol", UserType: "human"}, remove,
			[]string{"policy.guardrail-changed PolicySet/dev-access (typed dev-access) " + sentence + " | " + gates + " | removed"}},
		{"a role taken out of a person's roles", Holder{Username: "bob", UserType: "human"}, []Item{gainRole("engineering", "    kind: business\n")},
			[]string{"policy.guardrail-changed PolicySet/dev-access (typed dev-access) dev-access will stop applying to you, because this draft takes dev out of your roles. " +
				"dev-access will stop gating mcp.call as rule hold-push does today for holders of engineering, because this draft takes dev out of what engineering implies. " +
				"dev-access will stop denying mcp.call as rule no-delete does today for holders of engineering, because this draft takes dev out of what engineering implies. | " +
				gates + " | unbound; unbound for engineering"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := Check(w, stamped(w, tc.items...), CheckInput{Proposer: tc.proposer, Now: checkNow})
			got := slices.DeleteFunc(riskLines(v.Risks), func(l string) bool { return !strings.HasPrefix(l, codeGuardrail) })
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestAgentOwnReach pins agent.own-reach: an agent's draft may narrow what
// its roles reach, and one that widens it at any instant the agent's roles
// change raises a risk a person accepts by typing the server's name, which
// a check nobody reviews refuses. A role the agent will hold counts once
// its assignment starts, directly or through a business role that implies
// it, and a role whose assignment ends no longer lends its reach after
// that end.
func TestAgentOwnReach(t *testing.T) {
	t.Parallel()
	tickets := gainRole("jira-tickets", "    kind: application\n    server: jira\n    bindings:\n        - app: jira\n          tools: [create_issue]\n")
	readersEvery := gainRole("readers", "    kind: application\n    bindings:\n        - app: github\n          tools: ['*']\n")
	readersWidened := []string{"agent.own-reach App/github This draft would let you run delete_repo and push_files on github with no approval, which widens your own reach. An agent's draft may not."}
	cases := []struct {
		name  string
		items []Item
		live  func(*World)
		want  []string
	}{
		{"a role the agent holds reaches a new tool", []Item{tickets, gainRole("engineering", "    kind: business\n    implies: [dev, jira-tickets]\n")}, nil, []string{
			"agent.own-reach App/jira This draft would let you run create_issue on jira with no approval, which widens your own reach. An agent's draft may not."}},
		{"a role the agent does not hold may widen", []Item{tickets, readersEvery}, nil, []string{}},
		{"a role the agent holds may narrow", []Item{gainRole("dev", "    kind: application\n    bindings:\n        - app: github\n          tools: [get_me]\n")}, nil, []string{}},
		{"a role the agent will hold reaches new tools", []Item{readersEvery}, ciBotHolds(RoleWindow{Role: "readers", From: inHours(24)}), readersWidened},
		{"a business role the agent will hold implies a role that reaches new tools", []Item{readersEvery}, func(w *World) {
			ciBotHolds(RoleWindow{Role: "engineering", From: inHours(24)})(w)
			w.Implies["engineering"] = []string{"readers"}
		}, readersWidened},
		{"a role the agent will hold may be removed", []Item{{Kind: KindRole, Name: "readers", Op: OpRemove}}, ciBotHolds(RoleWindow{Role: "readers", From: inHours(24)}), []string{}},
		{"a role the agent will hold and the draft leaves alone", []Item{tickets}, ciBotHolds(RoleWindow{Role: "readers", From: inHours(24)}), []string{}},
		{"a role that starts after a wider role ends", []Item{readersEvery},
			ciBotHolds(RoleWindow{Role: "engineering", To: inHours(1)}, RoleWindow{Role: "readers", From: inHours(2)}), readersWidened},
		{"a role with no end widened to the reach of a role that ends", []Item{readersEvery},
			ciBotHolds(RoleWindow{Role: "engineering", To: inHours(1)}, RoleWindow{Role: "readers"}), readersWidened},
		{"a role that ends and starts again reads once", []Item{readersEvery},
			ciBotHolds(RoleWindow{Role: "readers", From: inHours(-1), To: inHours(1)}, RoleWindow{Role: "readers", From: inHours(2)}), readersWidened},
		{"a role that starts beside a wider role with no end", []Item{readersEvery},
			ciBotHolds(RoleWindow{Role: "engineering"}, RoleWindow{Role: "readers", From: inHours(24)}), []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gainWorld()
			if tc.live != nil {
				tc.live(&w)
			}
			ownReachBothWays(t, w, agentDraftOf(w, tc.items...), CheckInput{Proposer: ciBot, Now: checkNow}, tc.want)
		})
	}
}

// TestAgentOwnReachReadsTheCoversLine pins agent.own-reach on a server that
// pins an object type: an agent whose role covers two repos raises it when
// its draft makes the role reach every repo or another repo, through its
// covers line, a re-pin, a moved argument, an unpin, or a glob that meets
// a tool the pinned block names. Naming a covered repo by its new name,
// narrowing its role, keeping the pinned block as it is and widening a
// role it does not hold raise nothing.
func TestAgentOwnReachReadsTheCoversLine(t *testing.T) {
	t.Parallel()
	line := func(words string) []string { return []string{"agent.own-reach App/ghapp " + ownReach(words)} }
	every, more := line("reach pr_create on every repo of ghapp"), line("reach pr_create on repos of ghapp that your roles do not cover today")
	two := "{objects: [Strazahq/pay-api, Strazahq/pay-web]}"
	payments := func(tools, covers string) []Item {
		return []Item{coversRole("ghapp-write-payments", "ghapp", tools, covers)}
	}
	held := func(tools ...string) func(World) {
		return func(w World) {
			acc := w.Access["ghapp-write-payments"]
			acc.Tools = tools
			w.Access["ghapp-write-payments"] = acc
		}
	}
	unlisted := func(w World) {
		app := w.Apps["ghapp"]
		app.Offered = nil
		w.Apps["ghapp"] = app
	}
	cases := []struct {
		name  string
		items []Item
		pin   func(*PinnedObjects) *PinnedObjects
		live  func(World)
		want  []string
	}{
		{"widen to every repo", payments("[pr_create]", "every"), nil, nil, every},
		{"add a third repo", payments("[pr_create]", "{objects: [Strazahq/pay-api, Strazahq/pay-web, Strazahq/site]}"), nil, nil, more},
		{"an App put that re-pins pr_create to none", nil, func(p *PinnedObjects) *PinnedObjects { p.Reach["pr_create"] = reachNone; return p }, nil, every},
		{"an App put that moves pr_create's argument", nil, func(p *PinnedObjects) *PinnedObjects { p.Argument["pr_create"] = "head"; return p }, nil, every},
		{"an unpin", nil, func(*PinnedObjects) *PinnedObjects { return nil }, nil, every},
		{"a new tool on every repo reads as the new tool", payments("[issue_create, pr_create]", "every"), nil, nil,
			append(line("run issue_create on ghapp with no approval"), every...)},
		{"widen to every repo on a server nobody has listed", payments("[pr_create]", "every"), nil, unlisted, every},
		{"a glob row and an App put that pins pr_merge none", nil, func(p *PinnedObjects) *PinnedObjects { p.Reach["pr_merge"] = reachNone; return p },
			held("pr_*"), line("reach pr_merge on every repo of ghapp")},
		{"a glob row and an App put that pins pr_merge as an argument tool", nil, func(p *PinnedObjects) *PinnedObjects {
			p.Reach["pr_merge"], p.Argument["pr_merge"] = reachArgument, "repo"
			return p
		}, held("pr_*"), line("reach pr_merge on repos of ghapp that your roles do not cover today")},
		{"a row that comes to match a tool the live block pins none", payments("['pr_*']", two), nil, func(w World) { w.Apps["ghapp"].Pinned.Reach["pr_merge"] = reachNone },
			line("reach pr_merge on every repo of ghapp")},
		{"a star row widened to every repo on a server nobody has listed", payments("['*']", "every"), nil, func(w World) { held("*")(w); unlisted(w) },
			line("reach tools matching * on every repo of ghapp")},
		{"the same repo by a new name", payments("[pr_create]", "{objects: [Strazahq/pay-api-v2, Strazahq/pay-web]}"), nil, func(w World) {
			w.Apps["ghapp"].Pinned.IDs = map[string]string{"Strazahq/pay-api-v2": "101", "Strazahq/pay-web": "102", "Strazahq/site": "103"}
		}, []string{}},
		{"narrow to one repo", payments("[pr_create]", "{objects: [Strazahq/pay-api]}"), nil, nil, []string{}},
		{"an App put that keeps the pinned block", nil, func(p *PinnedObjects) *PinnedObjects { return p }, nil, []string{}},
		{"widen a role the agent does not hold", []Item{coversRole("ghapp-legacy", "ghapp", "[get_me, pr_create]", "every")}, nil, nil, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := coversWorld()
			w.Holders["ghapp-write-payments"] = []Holder{ciBot}
			w.Apps["ghapp"].Pinned.Argument = map[string]string{"pr_create": "repo", "issue_create": "repo"}
			acc := w.Access["ghapp-write-payments"]
			acc.Covers = &Scope{Objects: []ObjectRef{{Value: "Strazahq/pay-api", ID: "101"}, {Value: "Strazahq/pay-web", ID: "102"}}}
			w.Access["ghapp-write-payments"] = acc
			if tc.live != nil {
				tc.live(w)
			}
			items, in := tc.items, CheckInput{Proposer: ciBot, Now: checkNow}
			if tc.pin != nil {
				app := w.Apps["ghapp"]
				next := *app.Pinned
				next.Reach, next.Argument = maps.Clone(next.Reach), maps.Clone(next.Argument)
				app.Manifest, app.Pinned = `{"after":true}`, tc.pin(&next)
				items, in.Apps = append([]Item{appPut("ghapp")}, items...), map[string]App{"ghapp": app}
			}
			ownReachBothWays(t, w, agentDraftOf(w, items...), in, tc.want)
		})
	}
}

// TestReachKeySeesTheArgument pins that two pinned blocks whose argument
// tool reads the object from another argument differ for who gains.
func TestReachKeySeesTheArgument(t *testing.T) {
	t.Parallel()
	pin := func(argument string) *PinnedObjects {
		return &PinnedObjects{Type: "repo", Reach: map[string]string{"pr_create": reachArgument, "get_me": reachNone}, Argument: map[string]string{"pr_create": argument}}
	}
	repo, again, head := pin("repo").reachKey(), pin("repo").reachKey(), pin("head").reachKey()
	if repo != again || repo == head {
		t.Errorf("reachKey %q, again %q, head %q", repo, again, head)
	}
}

func TestLooser(t *testing.T) {
	t.Parallel()
	hold := func(change func(*policy.ApproveSpec)) probe {
		a := policy.ApproveSpec{Class: policy.ClassHold, TimeoutSeconds: 90, RetryTTLSeconds: 60, Binding: policy.ApproveBindingCall, Roles: []string{"sec"}}
		change(&a)
		return probe{outcome: OutcomeApproval, approve: &a}
	}
	same := func(*policy.ApproveSpec) {}
	cases := []struct {
		name string
		b, a probe
		want bool
	}{
		{"the same gate", hold(same), hold(same), false},
		{"a longer hold", hold(same), hold(func(a *policy.ApproveSpec) { a.TimeoutSeconds = 600 }), true},
		{"a shorter hold", hold(same), hold(func(a *policy.ApproveSpec) { a.TimeoutSeconds = 30 }), false},
		{"a longer retry window", hold(same), hold(func(a *policy.ApproveSpec) { a.RetryTTLSeconds = 600 }), true},
		{"a ticket where there was a hold", hold(same), hold(func(a *policy.ApproveSpec) { a.Class = policy.ClassTicket }), true},
		{"a hold where there was a ticket", hold(func(a *policy.ApproveSpec) { a.Class = policy.ClassTicket }), hold(same), false},
		{"a longer grant", hold(func(a *policy.ApproveSpec) { a.Class, a.GrantTTLSeconds = policy.ClassTicket, 3600 }),
			hold(func(a *policy.ApproveSpec) { a.Class, a.GrantTTLSeconds = policy.ClassTicket, 7200 }), true},
		{"an approval for any arguments", hold(same), hold(func(a *policy.ApproveSpec) { a.Binding = policy.ApproveBindingTool }), true},
		{"a grant bound by the reserved predicate is not looser", hold(same), hold(func(a *policy.ApproveSpec) { a.Bind = policy.BindPredicate }), false},
		{"a pool that gains a role", hold(same), hold(func(a *policy.ApproveSpec) { a.Roles = []string{"leads", "sec"} }), true},
		{"a pool that loses a role", hold(func(a *policy.ApproveSpec) { a.Roles = []string{"leads", "sec"} }), hold(same), false},
		{"a pool that gains the sponsor", hold(same), hold(func(a *policy.ApproveSpec) { a.Deciders = []string{"sponsor"} }), true},
		{"the requester confirms where a pool decided", hold(same), probe{outcome: OutcomeApproval, approve: hold(same).approve, confirm: true}, true},
		{"the requester's own approval is not looser here", hold(same), hold(func(a *policy.ApproveSpec) { a.SelfApproval = true }), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := looser(tc.b, tc.a); got != tc.want {
				t.Errorf("looser = %v, want %v", got, tc.want)
			}
		})
	}
	if !wider(hold(same), hold(func(a *policy.ApproveSpec) { a.SelfApproval = true })) {
		t.Error("an approval its requester may give is not wider for agent.own-reach")
	}
}

func TestFoldRisks(t *testing.T) {
	t.Parallel()
	parts := []Finding{
		risk(codeUngated, "Role/dev", "dev", "a on github will run.", "github/a", "github/a"),
		risk(codeGated, "Role/dev", "", "dev will reach b.", "", "github/b=x"),
		risk(codeUngated, "Role/dev", "dev", "c on jira will run.", "jira/c", "jira/c"),
		risk(codeUngated, "Role/dev", "dev", "a on github will run.", "github/a", "github/a"),
	}
	got := riskLines(foldRisks(parts))
	want := []string{
		"access.ungated Role/dev (typed dev) a on github will run. c on jira will run. | github/a; jira/c | github/a; jira/c",
		"access.gated Role/dev (tick) dev will reach b. | - | github/b=x",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("foldRisks\n got %q\nwant %q", got, want)
	}
}

// foldRule is the policy.local-allow risk of rule ri of set s, with one
// row named after the rule.
func foldRule(i int) Finding {
	f := risk(codeLocalAllow, "PolicySet/s", "", fmt.Sprintf("Rule r%d of s allows every tool of every MCP server.", i), "", fmt.Sprintf("r%d", i))
	f.Rows = []ToolRow{{Server: "x", Tool: fmt.Sprintf("r%d", i)}}
	return f
}

// TestFoldRisksSentences pins the sentence of a folded risk: each sentence
// once, in the order it first comes, joined by a space, the first 20 of
// them and then one sentence that counts the rest. Its after words and its
// rows keep every part, sorted and each once.
func TestFoldRisksSentences(t *testing.T) {
	t.Parallel()
	span := func(from, to int) []int {
		var out []int
		for i := from; i < to; i++ {
			out = append(out, i)
		}
		return out
	}
	listed := func(ids ...int) string {
		var out []string
		for _, i := range ids {
			out = append(out, foldRule(i).Sentence)
		}
		return strings.Join(out, " ")
	}
	first20 := listed(span(0, 20)...)
	cases := []struct {
		name string
		ids  []int
		want string
	}{
		{"one part", []int{0}, listed(0)},
		{"two equal sentences", []int{0, 0}, listed(0)},
		{"two different sentences", []int{0, 1}, listed(0, 1)},
		{"20 different sentences", span(0, 20), first20},
		{"21 different sentences", span(0, 21), first20 + " And 1 more like these."},
		{"8,000 different sentences", span(0, 8000), first20 + " And 7,980 more like these."},
		{"the order each sentence first comes", []int{2, 0, 2, 1, 0}, listed(2, 0, 1)},
		{"21 parts with 20 different sentences", append(span(0, 20), 7), first20},
		{"a sentence left out comes again", append(span(0, 22), 21, 20, 3), first20 + " And 2 more like these."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parts := make([]Finding, len(tc.ids))
			words, rows := map[string]bool{}, map[ToolRow]bool{}
			for k, i := range tc.ids {
				parts[k] = foldRule(i)
				words[parts[k].After], rows[parts[k].Rows[0]] = true, true
			}
			got := foldRisks(parts)
			if len(got) != 1 {
				t.Fatalf("foldRisks folded into %d findings, want 1", len(got))
			}
			if got[0].Sentence != tc.want {
				t.Errorf("sentence\n got %q\nwant %q", got[0].Sentence, tc.want)
			}
			if want := strings.Join(slices.Sorted(maps.Keys(words)), "; "); got[0].After != want || got[0].Before != "" {
				t.Errorf("before %q after %q, want none and %q", got[0].Before, got[0].After, want)
			}
			want := slices.SortedFunc(maps.Keys(rows), func(x, y ToolRow) int { return strings.Compare(x.Tool, y.Tool) })
			if !reflect.DeepEqual(got[0].Rows, want) {
				t.Errorf("%d rows, want %d", len(got[0].Rows), len(want))
			}
		})
	}
}

// TestFoldRisksCollapsesOneGroup pins how foldRisks reads the group
// sentence and the rule of its parts. The parts of the first group sentence,
// in the order the parts came, that name two rules or more collapse into
// it, and Rules lists those rules in the order they came, each once.
// Every other part keeps its own sentence after it, each once, the first 20
// of them and then one sentence that counts the rest. A fold with one rule
// or with no group sentence reads as before, and no line carries the group
// sentence or the rule of a part.
func TestFoldRisksCollapsesOneGroup(t *testing.T) {
	t.Parallel()
	part := func(sentence, group, rule string) Finding {
		return inGroup(risk(codeLocalAllow, "PolicySet/s", "", sentence, "", sentence), group, rule)
	}
	own := func(n int) Finding { return part(fmt.Sprintf("Other %d.", n), "", "") }
	many := func(n int) []Finding {
		out := []Finding{part("Rule a.", "G.", "a"), part("Rule b.", "G.", "b")}
		for i := range n {
			out = append(out, own(i))
		}
		return out
	}
	first20 := make([]string, 20)
	for i := range first20 {
		first20[i] = own(i).Sentence
	}
	cases := []struct {
		name     string
		parts    []Finding
		sentence string
		rules    []string
	}{
		{"two rules of one group sentence", []Finding{part("Rule a.", "G.", "a"), part("Rule b.", "G.", "b")}, "G.", []string{"a", "b"}},
		{"a rule that comes again counts once", []Finding{part("Rule b.", "G.", "b"), part("Rule a.", "G.", "a"), part("Rule b, again.", "G.", "b")}, "G.", []string{"b", "a"}},
		{"one rule twice reads as before", []Finding{part("Rule a.", "G.", "a"), part("Rule a, again.", "G.", "a")}, "Rule a. Rule a, again.", nil},
		{"one rule reads as before", []Finding{part("Rule a.", "G.", "a")}, "Rule a.", nil},
		{"no group sentence reads as before", []Finding{own(0), own(1)}, "Other 0. Other 1.", nil},
		{"a part before the group sentence follows it", []Finding{own(0), part("Rule a.", "G.", "a"), part("Rule b.", "G.", "b")}, "G. Other 0.", []string{"a", "b"}},
		{"another group sentence keeps its own sentences", []Finding{part("Rule a.", "G.", "a"), part("Rule x.", "H.", "x"), part("Rule b.", "G.", "b"), part("Rule y.", "H.", "y")},
			"G. Rule x. Rule y.", []string{"a", "b"}},
		{"a one-rule group before a group of two keeps its own sentence", []Finding{part("Rule a.", "G.", "a"), part("Rule x.", "H.", "x"), part("Rule y.", "H.", "y")},
			"H. Rule a.", []string{"x", "y"}},
		{"two groups of one rule each read as before", []Finding{part("Rule a.", "G.", "a"), part("Rule x.", "H.", "x")}, "Rule a. Rule x.", nil},
		{"an other sentence that comes again counts once", []Finding{part("Rule a.", "G.", "a"), own(0), part("Rule b.", "G.", "b"), own(0)}, "G. Other 0.", []string{"a", "b"}},
		{"20 other sentences", many(20), "G. " + strings.Join(first20, " "), []string{"a", "b"}},
		{"22 other sentences", many(22), "G. " + strings.Join(first20, " ") + " And 2 more like these.", []string{"a", "b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := foldRisks(tc.parts)
			if len(got) != 1 {
				t.Fatalf("foldRisks folded into %d findings, want 1", len(got))
			}
			if got[0].Sentence != tc.sentence || !reflect.DeepEqual(got[0].Rules, tc.rules) {
				t.Errorf("sentence %q rules %q\nwant %q rules %q", got[0].Sentence, got[0].Rules, tc.sentence, tc.rules)
			}
			if got[0].groupSentence != "" || got[0].ruleID != "" {
				t.Errorf("the line carries the group sentence %q and the rule %q of a part", got[0].groupSentence, got[0].ruleID)
			}
		})
	}
}

// TestFoldedRulesShareOneSentence pins the line of a set whose rules each
// raise the same risk, read by a check: one sentence for the set and Rules
// naming the rules in order, where today a sentence for each rule reads.
// The words of the contract stand here word for word. A single rule reads
// as before with no Rules, and the key is that of the line's code, object,
// before and after words, so a confirmation typed before the collapse still
// matches. A direct route refuses each rule on its own.
func TestFoldedRulesShareOneSentence(t *testing.T) {
	t.Parallel()
	ids := func(prefix string, from, to int) []string {
		var out []string
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprintf("%s%d", prefix, i))
		}
		return out
	}
	each := func(ids []string, rule func(id string) string) string {
		var out string
		for _, id := range ids {
			out += rule(id)
		}
		return out
	}
	words := func(ids []string, word func(id string) string) string {
		var out []string
		for _, id := range ids {
			out = append(out, word(id))
		}
		slices.Sort(out)
		return strings.Join(out, "; ")
	}
	shell := func(id string) string {
		return "    - id: " + id + "\n      tools: [shell.exec]\n      effect: allow\n"
	}
	mcp := func(apps string) func(string) string {
		return func(id string) string {
			return "    - id: " + id + "\n      events: [tool.pre]\n      tools: [mcp.call]\n" + apps + "      effect: allow\n"
		}
	}
	hold := func(apps string) func(string) string {
		return func(id string) string {
			return "    - id: " + id + "\n      events: [tool.pre]\n      tools: [mcp.call]\n" + apps + "      mode: approve\n      effect: allow\n      approve: { roles: [sec-approvers] }\n"
		}
	}
	check := func(id string) string {
		return "    - id: " + id + "\n      events: [tool.pre]\n      tools: [mcp.call]\n      toolNames: { allow: [navigate] }\n      mode: serverCheck\n      effect: allow\n"
	}
	nine, eight := ids("allow-shell-", 1, 9), ids("allow-shell-", 1, 8)
	widens := func(id string) string { return "adds or widens rule " + id }
	const bindsAgent = "dev-access binds the agent that wrote this draft, and this draft "
	const runOnce = " run on managed machines once "
	refs := func(set string, ids []string, tail string) string {
		return words(ids, func(id string) string { return refOf(t, devAccess+set, id) + tail })
	}
	shells := each(nine, shell)
	approvals := gateRule("hold-a", policy.ModeApprove, "shell.exec", "tool.pre") + gateRule("ask-a", policy.ModeConfirm, "shell.exec", "tool.pre") +
		gateRule("hold-b", policy.ModeApprove, "file.write", "tool.pre") + gateRule("ask-b", policy.ModeConfirm, "file.write", "tool.pre")
	cases := []struct {
		name     string
		agent    bool
		set      string
		priority string
		code     string
		sentence string
		rules    []string
		after    string
	}{
		{"nine allows of a local tool", false, shells, "", codeLocalAllow,
			"These rules of dev-access allow calls on managed machines that this deployment denies by default.", nine,
			words(nine, func(id string) string { return id + ": shell.exec" })},
		{"one allow of a local tool", false, shell("allow-shell-1"), "", codeLocalAllow,
			"Rule allow-shell-1 of dev-access allows shell commands on managed machines. This deployment denies those calls by default.", nil, "allow-shell-1: shell.exec"},
		{"two allows of every MCP server", false, each(ids("allow-mcp-", 1, 2), mcp("")), "", codeLocalAllow,
			"These rules of dev-access allow calls to every MCP server, including the servers Straza has not registered and denies by default.", ids("allow-mcp-", 1, 2),
			"allow-mcp-1: every MCP server; allow-mcp-2: every MCP server"},
		{"two allows of one server Straza has not registered", false, each(ids("allow-notes-", 1, 2), mcp("      apps: [notes]\n")), "", codeLocalAllow,
			"These rules of dev-access allow calls to notes, which Straza has not registered and denies by default.", ids("allow-notes-", 1, 2),
			"allow-notes-1: notes; allow-notes-2: notes"},
		{"allows of two servers Straza has not registered", false, mcp("      apps: [notes]\n")("allow-notes") + mcp("      apps: [chat]\n")("allow-chat"), "", codeLocalAllow,
			"Rule allow-notes of dev-access allows every tool of notes, which Straza has not registered and denies by default. " +
				"Rule allow-chat of dev-access allows every tool of chat, which Straza has not registered and denies by default.", nil,
			"allow-chat: chat; allow-notes: notes"},
		{"two allows of a local tool and one of every MCP server", false, shell("allow-shell-1") + mcp("")("allow-mcp") + shell("allow-shell-2"), "", codeLocalAllow,
			"These rules of dev-access allow calls on managed machines that this deployment denies by default. " +
				"Rule allow-mcp of dev-access allows every tool of every MCP server, including the servers Straza has not registered and denies by default.",
			ids("allow-shell-", 1, 2), "allow-mcp: every MCP server; allow-shell-1: shell.exec; allow-shell-2: shell.exec"},
		{"one allow of a local tool and nine of every MCP server", false, shell("allow-shell-1") + each(ids("allow-mcp-", 1, 9), mcp("")), "", codeLocalAllow,
			"These rules of dev-access allow calls to every MCP server, including the servers Straza has not registered and denies by default. " +
				"Rule allow-shell-1 of dev-access allows shell commands on managed machines. This deployment denies those calls by default.",
			ids("allow-mcp-", 1, 9), words(ids("allow-mcp-", 1, 9), func(id string) string { return id + ": every MCP server" }) + "; allow-shell-1: shell.exec"},
		{"approvals and confirmations of local tools", false, approvals, "", codeGuardrail,
			"These rules of dev-access let calls run on managed machines once a person approves it, where this deployment denies them by default. " +
				"Rule ask-a of dev-access lets shell commands" + runOnce + "the requester confirms it, where this deployment denies it by default. " +
				"Rule ask-b of dev-access lets file writes" + runOnce + "the requester confirms it, where this deployment denies it by default.",
			[]string{"hold-a", "hold-b"}, refs(approvals, []string{"ask-a", "ask-b", "hold-a", "hold-b"}, "")},
		{"one approval of a local tool", false, gateRule("hold-a", policy.ModeApprove, "shell.exec", "tool.pre"), "", codeGuardrail,
			"Rule hold-a of dev-access lets shell commands" + runOnce + "a person approves it, where this deployment denies it by default.", nil,
			refs(gateRule("hold-a", policy.ModeApprove, "shell.exec", "tool.pre"), []string{"hold-a"}, "")},
		{"two approvals of one server Straza has not registered", false, each(ids("hold-notes-", 1, 2), hold("      apps: [notes]\n")), "", codeGuardrail,
			"These rules of dev-access let calls to notes run once a person approves it, although Straza has not registered notes and denies its tools by default.",
			ids("hold-notes-", 1, 2), refs(each(ids("hold-notes-", 1, 2), hold("      apps: [notes]\n")), ids("hold-notes-", 1, 2), " on notes")},
		{"two server checks that name no server", false, each(ids("check-", 1, 2), check), "", codeGuardrail,
			"These rules of dev-access let calls to every MCP server run once the server allows it, including the servers Straza has not registered and denies by default.",
			ids("check-", 1, 2), refs(each(ids("check-", 1, 2), check), ids("check-", 1, 2), " on every MCP server")},
		{"nine rules an agent adds to a set that binds it", true, shells, "", codeAgentGuardrail,
			bindsAgent + "adds or widens these rules in it.", nine, words(nine, widens)},
		{"eight rules and a new priority", true, each(eight, shell), "priority: 20", codeAgentGuardrail,
			bindsAgent + "adds or widens these rules in it. " + bindsAgent + "changes its match or priority.", eight,
			words(eight, widens) + "; changes its match or priority"},
		{"one rule an agent adds to a set that binds it", true, shell("allow-shell-1"), "", codeAgentGuardrail,
			bindsAgent + "adds or widens rule allow-shell-1.", nil, "adds or widens rule allow-shell-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := gainWorld()
			w.LocalToolDefault = policy.EffectDeny
			set := devAccess + tc.set
			if tc.priority != "" {
				set = strings.Replace(set, "priority: 10", tc.priority, 1)
			}
			d, in := stamped(w, setPut("dev-access", set)), CheckInput{Proposer: Holder{Username: "alice", UserType: "human"}, Now: checkNow}
			if tc.agent {
				d, in.Proposer = agentDraftOf(w, setPut("dev-access", set)), ciBot
			}
			v := Check(w, d, in)
			lines := slices.DeleteFunc(slices.Clone(v.Risks), func(f Finding) bool { return f.Code != tc.code })
			if len(v.Refused) > 0 || len(lines) != 1 {
				t.Fatalf("refused %q, %s lines %q, want one", findingLines(v.Refused), tc.code, riskLines(lines))
			}
			got := lines[0]
			if got.Sentence != tc.sentence || !reflect.DeepEqual(got.Rules, tc.rules) {
				t.Errorf("sentence %q rules %q\nwant %q rules %q", got.Sentence, got.Rules, tc.sentence, tc.rules)
			}
			if got.Before != "" || got.After != tc.after {
				t.Errorf("before %q after %q, want none and %q", got.Before, got.After, tc.after)
			}
			if want := (Finding{Code: tc.code, Object: "PolicySet/dev-access", After: tc.after}).Key(); got.Key() != want {
				t.Errorf("the key moved with the collapse: %s, want %s", got.Key(), want)
			}
		})
	}
	w := gainWorld()
	d := agentDraftOf(w, setPut("dev-access", devAccess+shells))
	var want []string
	for _, id := range nine {
		want = append(want, guardRefusal("dev-access", widens(id)))
	}
	refused := Check(w, d, CheckInput{Proposer: ciBot, Now: checkNow, Direct: true}).Refused
	if got := only(findingLines(refused), codeAgentGuardrail); !reflect.DeepEqual(got, want) {
		t.Errorf("Refused on a direct route\n got %q\nwant %q", got, want)
	}
	for _, f := range refused {
		if len(f.Rules) > 0 {
			t.Errorf("the refusal %q carries rules %q", f.Sentence, f.Rules)
		}
	}
}

// TestFoldRisksCostGrowsWithParts pins that folding the risks of a set's
// rules allocates in step with the rules: 8,000 parts may cost at most 10
// times what 1,000 parts cost. It does not run in parallel, because it
// reads the bytes the whole process allocates, and it keeps the least of
// three runs. It holds for parts that each keep their own sentence and for
// parts whose rules collapse into one group sentence.
func TestFoldRisksCostGrowsWithParts(t *testing.T) {
	grouped := func(i int) Finding {
		return inGroup(foldRule(i), "These rules of s allow every tool of every MCP server.", fmt.Sprintf("r%d", i))
	}
	for _, tc := range []struct {
		name string
		part func(int) Finding
	}{{"a sentence for each part", foldRule}, {"the rules of one group sentence", grouped}} {
		cost := func(n int) uint64 {
			parts := make([]Finding, n)
			for i := range parts {
				parts[i] = tc.part(i)
			}
			least := uint64(math.MaxUint64)
			for range 3 {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				foldRisks(parts)
				runtime.ReadMemStats(&after)
				least = min(least, after.TotalAlloc-before.TotalAlloc)
			}
			return least
		}
		small, large := cost(1000), cost(8000)
		t.Logf("%s: folding 1,000 parts allocated %d bytes and 8,000 parts %d", tc.name, small, large)
		// Eight times the parts may cost up to 16 times the bytes: Go grows a
		// slice in steps, so a linear fold measures about 11 times, and a fold
		// that copies the whole sentence for every part grows with the square
		// of the parts.
		if large > 16*small {
			t.Errorf("%s: folding 8,000 parts allocated %d bytes, more than 16 times the %d bytes of 1,000 parts", tc.name, large, small)
		}
	}
}

// TestRiskKeysIgnoreHolders pins that a membership change between review
// and publish changes who gains, and never a risk's key or the digest.
func TestRiskKeysIgnoreHolders(t *testing.T) {
	t.Parallel()
	d := func(w World) Draft {
		return stamped(w, gainRole("readers", "    kind: application\n    bindings:\n        - app: github\n          tools: ['*']\n"))
	}
	w1, w2 := gainWorld(), gainWorld()
	w2.Holders["readers"] = append(w2.Holders["readers"], Holder{Username: "erin", UserType: "human"}, Holder{Username: "frank", Agent: true, UserType: "agent"})
	v1, v2 := Check(w1, d(w1), CheckInput{Now: checkNow}), Check(w2, d(w2), CheckInput{Now: checkNow})
	if len(v1.Risks) == 0 || v1.RiskDigest != v2.RiskDigest || !reflect.DeepEqual(v1.Risks, v2.Risks) {
		t.Errorf("risks moved with the holders:\n%q\n%q", riskLines(v1.Risks), riskLines(v2.Risks))
	}
	if reflect.DeepEqual(v1.Gains, v2.Gains) {
		t.Error("the gains did not move with the holders")
	}
}

// TestFindingsSpellWhatPrintsNothing pins that a tool name an upstream
// server offers with an invisible character reads in a finding with that
// character spelled as its code point.
func TestFindingsSpellWhatPrintsNothing(t *testing.T) {
	t.Parallel()
	w := gainWorld()
	github := w.Apps["github"]
	github.Offered = append(github.Offered, "get\u200bme")
	w.Apps["github"] = github
	v := Check(w, widenReaders(w), CheckInput{Now: checkNow})
	i := slices.IndexFunc(v.Risks, func(f Finding) bool { return f.Code == codeUngated })
	if i < 0 || !strings.Contains(v.Risks[i].Sentence, "getU+200Bme") || strings.ContainsRune(v.Risks[i].Sentence+v.Risks[i].Before+v.Risks[i].After, '\u200b') {
		t.Errorf("Risks = %q", riskLines(v.Risks))
	}
}

// TestIdentityScopedSetChangeIsARisk pins policy.identity-scoped-change.
// Who gains reads role lanes only, so every set the draft adds, changes,
// turns off or removes whose match selects by username or identity, before
// or after, raises a tick that says so, and neither its sentence nor its
// words name the users the match lists.
func TestIdentityScopedSetChangeIsARisk(t *testing.T) {
	t.Parallel()
	named := gainSet("named-deny", "{ roles: [dev], users: [alice] }", "    - id: no-push\n      tools: [mcp.call]\n      toolNames: { deny: [push_files] }\n")
	autonomous := gainSet("autonomous-hold", "{ identity: { agencyMode: [autonomous] } }",
		"    - id: hold-all\n      tools: [mcp.call]\n      mode: approve\n      effect: allow\n      approve: { roles: [sec-approvers] }\n")
	w := withSet(withSet(gainWorld(), "named-deny", named), "autonomous-hold", autonomous)
	shell := gainSet("named-shell", "{ users: [alice], identity: { userType: [human], swarmId: [s1] } }", "    - id: allow-shell\n      tools: [shell.exec]\n      effect: allow\n")
	longer := strings.Replace(autonomous, "roles: [sec-approvers]", "roles: [sec-approvers], timeoutSeconds: 600", 1)
	rolesOnly := strings.Replace(named, ", users: [alice]", "", 1)
	sha := func(text string) string { return sha256Hex(text)[:12] }
	line := func(set, kinds, before, after string) []string {
		return []string{codeIdentityScoped + " PolicySet/" + set + " (tick) Straza cannot show who gains through " + set +
			", because its match selects by " + kinds + ". Check its match by hand. | " + cmp.Or(before, "-") + " | " + after}
	}
	for _, tc := range []struct {
		name string
		item Item
		want []string
	}{
		{"added", Item{Kind: KindPolicySet, Name: "named-shell", Op: OpPut, Doc: shell}, line("named-shell", "username, user type and swarm", "", sha(shell))},
		{"changed", Item{Kind: KindPolicySet, Name: "autonomous-hold", Op: OpPut, Doc: longer}, line("autonomous-hold", "agency mode", sha(autonomous), sha(longer))},
		{"turned off", Item{Kind: KindPolicySet, Name: "autonomous-hold", Op: OpOff, Doc: autonomous}, line("autonomous-hold", "agency mode", sha(autonomous), "off")},
		{"removed", Item{Kind: KindPolicySet, Name: "named-deny", Op: OpRemove}, line("named-deny", "username", sha(named), "removed")},
		{"its user selector dropped", Item{Kind: KindPolicySet, Name: "named-deny", Op: OpPut, Doc: rolesOnly}, line("named-deny", "username", sha(named), sha(rolesOnly))},
		{"a set that selects by role only", devAccessWith("timeoutSeconds: 120", "timeoutSeconds: 600"), []string{}},
	} {
		v := Check(w, stamped(w, tc.item), CheckInput{Proposer: Holder{Username: "carol", UserType: "human"}, Now: checkNow})
		if len(v.Refused) > 0 {
			t.Fatalf("%s: refused %q", tc.name, findingLines(v.Refused))
		}
		got := slices.DeleteFunc(riskLines(v.Risks), func(l string) bool { return !strings.HasPrefix(l, codeIdentityScoped+" ") })
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
		if strings.Contains(strings.Join(got, "\n"), "alice") {
			t.Errorf("%s: the risk names a user: %q", tc.name, got)
		}
	}
}

// TestAgentIdentityScopedDraftIsRefused pins that an agent's draft stays
// covered where who gains reads roles only. A set that selects the agent by
// username, user type or agency mode and takes over a stricter gate raises
// agent.guardrail, read from the rules, and one that opens the built-in
// app to it agent.own-reach, read over its whole subject. A direct route
// refuses both. A set that names another user raises neither, and raises
// policy.identity-scoped-change for the person who publishes.
func TestAgentIdentityScopedDraftIsRefused(t *testing.T) {
	t.Parallel()
	w := gainWorld()
	fastPush := "    - id: fast-push\n      tools: [mcp.call]\n      apps: [github]\n      toolNames: { allow: [push_files] }\n" +
		"      mode: approve\n      approve: { deciders: [sponsor], class: ticket }\n"
	ask := "    - id: ask\n      tools: [mcp.call]\n      apps: [straza]\n      toolNames: { allow: [approval_request, approval_await] }\n" +
		"      mode: approve\n      approve: { roles: [sec-approvers] }\n"
	takeover := []string{guardRefusal("a-fast", "adds or widens rule fast-push")}
	// The takeover is read twice, once from the rules of the set and once
	// from what the agent reaches after it.
	accepted := append(ownReachRisks([]string{"agent.own-reach App/github " + ownReach("reach push_files on github under a looser approval")}),
		guardLoosened("a-fast", "adds or widens rule fast-push"))
	opened := []string{"agent.own-reach  " + ownReach("reach approval_await and approval_request of the built-in straza MCP server with an approval")}
	for _, tc := range []struct {
		match, rules  string
		direct, risks []string
	}{
		{"{ users: [ci-bot] }", fastPush, takeover, accepted},
		{"{ identity: { userType: [agent] } }", fastPush, takeover, accepted},
		{"{ identity: { agencyMode: [autonomous] } }", fastPush, takeover, accepted},
		{"{ identity: { agencyMode: [autonomous] } }", ask, opened, ownReachRisks(opened)},
		{"{ users: [alice] }", fastPush, nil, nil},
	} {
		set := Item{Kind: KindPolicySet, Name: "a-fast", Op: OpPut, Doc: gainSet("a-fast", tc.match, tc.rules)}
		acceptedWhereRefused(t, w, agentDraftOf(w, set), CheckInput{Proposer: ciBot, Now: checkNow})
		v := Check(w, agentDraftOf(w, set), CheckInput{Proposer: ciBot, Now: checkNow})
		if got := only(riskLines(v.Risks), "agent."); len(v.Refused) > 0 || !sameLines(got, tc.risks) {
			t.Errorf("%s: refused %q, agent risks\n got %q\nwant %q", tc.match, findingLines(v.Refused), got, tc.risks)
		}
		direct := Check(w, agentDraftOf(w, set), CheckInput{Proposer: ciBot, Now: checkNow, Direct: true})
		if got := findingLines(direct.Refused); !reflect.DeepEqual(got, tc.direct) {
			t.Errorf("%s on a direct route: refused\n got %q\nwant %q", tc.match, got, tc.direct)
		}
		if tc.direct == nil && !slices.Contains(codesOf(v.Risks), codeIdentityScoped) {
			t.Errorf("%s: risks %q, want policy.identity-scoped-change for the publisher", tc.match, codesOf(v.Risks))
		}
	}
}
