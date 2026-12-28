package drafts

import (
	"reflect"
	"testing"
)

// TestRisksCountALaterHolder pins that a role whose only holder is assigned
// from a later start raises the risks a held role raises and is not said to
// be held by nobody, through its own assignment or one of a role that
// implies it. The rows on the wire go on counting the holders in force, so
// each says 0. A role nobody holds or will hold raises none, and neither
// does one that the same draft leaves out of reach of the later holder.
func TestRisksCountALaterHolder(t *testing.T) {
	t.Parallel()
	readersEvery := gainRole("readers", "    kind: application\n    bindings:\n        - app: github\n          tools: ['*']\n")
	later := func(role string) func(*World) {
		return func(w *World) {
			w.Holders["readers"] = nil
			w.Roles["night"] = Role{ID: "r20", Name: "night", Kind: RoleKindBusiness, Plane: PlaneAccess}
			w.Implies["night"] = []string{"readers"}
			w.Fingerprints["Role/night"] = "fp-Role/night"
			if role != "" {
				w.Windows = map[string][]RoleWindow{"erin": {{Role: role, From: inHours(24)}}}
			}
		}
	}
	const nobody = "info.nobody-holds Role/readers Nobody holds readers yet, so it reaches nothing until someone is assigned it."
	widened := []string{
		"access.tools-later Role/readers (tick) readers will reach every tool on github, including tools the server adds later. | get_me | *",
		"access.ungated Role/readers (typed readers) delete_repo and push_files on github will run with no approval for holders of readers. | github/delete_repo, github/push_files | github/delete_repo, github/push_files"}
	listsToday := []Item{{Kind: KindPolicySet, Name: "spare-gate", Op: OpPut, Doc: gainSet("spare-gate", "{ roles: [spare] }",
		"    - id: hold-all\n      tools: [mcp.call]\n      apps: [jira]\n      toolNames: { allow: [create_issue] }\n      mode: approve\n      approve: { roles: [sec-approvers] }\n")}}
	spare := func(holder string) func(*World) {
		return func(w *World) {
			w.Roles["spare"] = Role{ID: "r21", Name: "spare", Kind: RoleKindApplication, Plane: PlaneAccess}
			w.Access["spare"] = Access{ID: "b21", Server: "jira", Tools: []string{"*"}}
			if holder != "" {
				w.Windows = map[string][]RoleWindow{holder: {{Role: "spare", From: inHours(24)}}}
			}
		}
	}
	desk := func(holder string) func(*World) {
		return func(w *World) {
			*w = deskWorld()
			if holder != "" {
				w.Windows = map[string][]RoleWindow{holder: {{Role: "desk-spare", From: inHours(24)}}}
			}
		}
	}
	cases := []struct {
		name  string
		live  func(*World)
		items []Item
		risks []string
		info  []string
	}{
		{"the role itself is held from tomorrow", later("readers"), []Item{readersEvery}, widened, []string{}},
		{"a role that implies it is held from tomorrow", later("night"), []Item{readersEvery}, append([]string{
			"access.ungated Role/night (typed night) delete_repo and push_files on github will run with no approval for holders of night. | github/delete_repo, github/push_files | github/delete_repo, github/push_files"}, widened...), []string{}},
		{"nobody holds it now or later", later(""), []Item{readersEvery}, []string{}, []string{nobody}},
		{"the draft removes the role the later holder gets it through", later("night"),
			[]Item{readersEvery, {Kind: KindRole, Name: "night", Op: OpRemove}}, []string{}, []string{nobody}},
		{"an implication added to a role held from tomorrow", later("night"),
			[]Item{gainRole("night", "    kind: business\n    implies: [dev, readers]\n")}, []string{
				"access.gated Role/night (tick) night will reach push_files on github, and each call needs approval. | - | github/push_files=a hold, up to 2 minutes, decided by sec-approvers",
				"access.implication Role/night (tick) Holders of night will also hold dev and reach what it reaches. | - | dev"}, []string{}},
		{"a gate lists today's tools of a role held from tomorrow", spare("erin"), listsToday, []string{
			"access.tools-later Role/spare (tick) spare will reach every tool on jira, including tools the server adds later. | * | *"}, []string{}},
		{"a gate lists today's tools of a role nobody will hold", spare(""), listsToday, []string{}, []string{}},
		{"a covers line widened on a role held from tomorrow", desk("erin"), []Item{deskRole("desk-spare", "{objects: [T-1, T-2]}")}, []string{
			"role.covers-wider Role/desk-spare (tick) desk-spare will reach more tickets on desk: T-2. | T-1 | T-1, T-2"}, []string{}},
		{"a covers line widened on a role nobody will hold", desk(""), []Item{deskRole("desk-spare", "{objects: [T-1, T-2]}")}, []string{}, []string{
			"info.nobody-holds Role/desk-spare Nobody holds desk-spare yet, so it reaches nothing until someone is assigned it."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := gainWorld()
			tc.live(&w)
			v := Check(w, stamped(w, tc.items...), CheckInput{Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := riskLines(v.Risks); !reflect.DeepEqual(got, tc.risks) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.risks)
			}
			if got := only(noteLines(v.Info), codeNobodyHolds); !reflect.DeepEqual(got, tc.info) {
				t.Errorf("Info\n got %q\nwant %q", got, tc.info)
			}
			for _, g := range v.Gains {
				if (g.Role == "readers" || g.Role == "night") && (g.HolderCount != 0 || len(g.Holders) != 0) {
					t.Errorf("the row of %s names holders %v and counts %d, want none in force", g.Role, g.Holders, g.HolderCount)
				}
			}
			for _, cv := range v.Objects {
				if cv.Role == "desk-spare" && cv.HolderCount != 0 {
					t.Errorf("the coverage of desk-spare counts %d holders, want none in force", cv.HolderCount)
				}
			}
		})
	}
}
