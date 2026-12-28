package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestSecondPersonRefusalIsRecorded pins the admin.refused record of a
// change that admin.secondPerson keeps from one person: a draft publish for
// each reason and a direct change of each kind leave one record with the
// status 409, the code second_person and the sentence the caller read, and
// one WARN line. Every other 409 of the same routes leaves neither, and a
// 403 has its record without a code.
func TestSecondPersonRefusalIsRecorded(t *testing.T) {
	t.Parallel()
	logger, logs := captureLogger()
	f := newDraftsFixture(t, []func(*App){func(a *App) { a.log = logger }}, func(c *config.Config) { c.Admin.SecondPerson = true })
	for _, name := range []string{"srv-a", "srv-b", "srv-c", "srv-d"} {
		putServer(t, f.app, draftApp(name, "https://"+name+".example/mcp", "A server."))
	}
	lar := mkHuman(t, f.app, "lars", AdminRole)
	lars, rob := f.login(t, "lars"), seedAgent(t, f.app, "rob", "kim", DraftConfigRole)
	ctx := context.Background()
	gone, goneID := f.mintToken(t, "drafter2", "drafts:read,drafts:write,apps:read")
	byKim := f.create(t, f.root, removalDoc("App", "srv-a")).Draft.ID
	byToken := f.create(t, f.token, removalDoc("App", "srv-b")).Draft.ID
	byGone := f.create(t, gone, removalDoc("App", "srv-c")).Draft.ID
	if code := adminReq(t, http.MethodDelete, f.base+"/v1/admin/api-tokens/"+goneID, f.root, nil, nil); code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("revoke drafter2 = %d", code)
	}
	byRob := f.agentDraft(t, rob, removalDoc("App", "srv-d"))
	acked := func(id string) map[string]any {
		rev, v := f.read(t, f.root, id)
		return acksFor(rev, v)
	}
	moved, unacked := acked(byKim), acked(byKim)
	moved["revision"] = moved["revision"].(int) + 1
	unacked["ticked"], unacked["typed"] = []string{}, map[string]string{}

	mkOwnedRole(t, f, "held-app", f.jira)
	team := mkRole(t, f, "team", store.RoleKindBusiness)
	mkHuman(t, f.app, "quin", "held-app", "team")
	strong := mkRole(t, f, "strong-app", store.RoleKindApplication)
	if _, err := f.app.store.ToolBindings().Create(ctx, store.ToolBinding{RoleID: strong.ID, AppID: f.github.ID, ToolMatcher: `["*"]`}); err != nil {
		t.Fatal(err)
	}
	unheld := mkRole(t, f, "quiet", store.RoleKindBusiness)

	ada, err := f.app.store.Users().GetByUsername(ctx, "ada")
	if err != nil {
		t.Fatal(err)
	}
	const publish = "/v1/admin/drafts/{id}/publish"
	for _, tc := range []struct {
		name, bearer        string
		method, route, path string
		body                any
		status              int
		// actor and target are those of the record, and an empty actor says
		// that the answer leaves none.
		actor, actorID, target, code string
	}{
		{"a publish by its author", f.root, "POST", publish, byKim, acked(byKim), 409, "kim", f.kim.ID, byKim, "second_person"},
		{"a publish by the minter of the token that wrote it", f.root, "POST", publish, byToken, acked(byToken), 409, "kim", f.kim.ID, byToken, "second_person"},
		{"a publish when the token's minter cannot be traced", lars, "POST", publish, byGone, acked(byGone), 409, "lars", lar.ID, byGone, "second_person"},
		{"a publish by the sponsor of the agent that wrote it", f.root, "POST", publish, byRob, acked(byRob), 409, "kim", f.kim.ID, byRob, "second_person"},
		{"a direct removal of a server", f.root, "DELETE", "/v1/admin/apps/{id}", "srv-a", nil, 409, "kim", f.kim.ID, "srv-a", "second_person"},
		{"a direct access row", f.root, "POST", "/v1/admin/apps/{id}/bindings", "jira", map[string]any{"role": "held-app", "tools": []string{"x"}}, 409, "kim", f.kim.ID, "jira", "second_person"},
		{"a direct implication", f.root, "POST", "/v1/admin/roles/{id}/implications", team.ID, map[string]any{"implies_role_id": strong.ID}, 409, "kim", f.kim.ID, team.ID, "second_person"},
		{"a direct update of a server", f.root, "POST", "/v1/admin/apps", "", draftApp("jira", "https://elsewhere.example/mcp", "The Jira server."), 409, "kim", f.kim.ID, "jira", "second_person"},

		{"a publish of a revision that moved", lars, "POST", publish, byKim, moved, 409, "", "", "", ""},
		{"a publish with a risk left unacknowledged", lars, "POST", publish, byKim, unacked, 409, "", "", "", ""},
		{"a direct change of an id no role has", f.root, "POST", "/v1/admin/roles/{id}/implications", unheld.ID, map[string]any{"implies_role_id": unheld.ID}, 409, "", "", "", ""},
		{"a direct change without a risk", f.root, "PATCH", "/v1/admin/roles/{id}", unheld.ID, map[string]any{"description": "Quiet."}, 200, "", "", "", ""},
		{"a publish by a person short of standing", f.ada, "POST", publish, byKim, acked(byKim), 403, "ada", ada.ID, byKim, ""},
	} {
		raw, _ := json.Marshal(tc.body)
		if doc, ok := tc.body.(string); ok {
			raw = []byte(doc)
		}
		logs.Reset()
		var answer struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		got := recordsDuring(t, f.app, func() {
			path := strings.Replace(tc.route, "{id}", tc.path, 1)
			code, out, _ := adminBytes(t, tc.method, f.base+path, tc.bearer, "application/json", raw)
			if code != tc.status || json.Unmarshal(out, &answer) != nil {
				t.Errorf("%s = %d %s, want %d", tc.name, code, out, tc.status)
			}
		})
		lines := warnLines(logs, `msg="admin change refused"`, "status="+strconv.Itoa(tc.status))
		if tc.actor == "" {
			for _, rec := range got {
				if strings.Contains(rec, "admin.refused") {
					t.Errorf("%s wrote %s, want no admin.refused record", tc.name, rec)
				}
			}
			if lines != 0 {
				t.Errorf("%s logged %d refusal lines, want none", tc.name, lines)
			}
			continue
		}
		want := map[string]any{"action": "admin.refused", "actor": tc.actor, "actorId": tc.actorID, "actorVia": "login",
			"route": tc.method + " " + tc.route, "httpStatus": tc.status, "reason": answer.Error, "target": tc.target}
		if tc.code != "" {
			want["code"] = tc.code
		}
		wantRecords(t, tc.name, got, adminRecord(want))
		if lines != 1 || answer.Error == "" {
			t.Errorf("%s logged %d refusal lines for %q, want 1 with a sentence", tc.name, lines, answer.Error)
		}
	}
}

// TestSecondPersonRefusalOfAPolicyChange pins the same record for the
// direct routes of a policy set, the activate of a saved edit included,
// whose path gives the name of the set as the target.
func TestSecondPersonRefusalOfAPolicyChange(t *testing.T) {
	t.Parallel()
	p := newPolicyRig(t, func(a *App) { a.cfg.Admin.SecondPerson = true })
	p.live(t, "drift-probe", driftProbeV1)
	p.mustPut(t, strings.Replace(driftProbeV2, "  rules:\n", "  capture:\n    conversations: true\n    mode: redact\n  rules:\n", 1), http.StatusOK)
	refused := func(route, sentence string) string {
		return adminRecord(map[string]any{"action": "admin.refused", "actor": "kim", "actorId": p.user.ID, "actorVia": "session",
			"route": route, "httpStatus": 409, "code": "second_person", "reason": sentence, "target": "drift-probe"})
	}
	d, _ := savedEditOf(t, p.app, "drift-probe")
	id := strconv.FormatInt(d.ID, 10)
	wantRecords(t, "the activate of a saved edit", recordsDuring(t, p.app, func() {
		if code, out := p.activate(t, "drift-probe", "active"); code != http.StatusConflict {
			t.Errorf("the risky activate = %d %v, want 409", code, out)
		}
	}), refused("POST /v1/admin/policies/{name}/activate", "This deployment needs a second person to publish a change that widens access (admin.secondPerson), and the saved edit of drift-probe is draft "+
		id+". Ask another administrator to review and publish draft "+id+" on the console under Drafts."))
	wantRecords(t, "the deactivate of a policy set", recordsDuring(t, p.app, func() {
		if code, out := p.activate(t, "drift-probe", "draft"); code != http.StatusConflict {
			t.Errorf("the deactivate = %d %v, want 409", code, out)
		}
	}), refused("POST /v1/admin/policies/{name}/activate", secondPersonDirectRefusal))
	wantRecords(t, "the removal of an active policy set, which is refused for its state", recordsDuring(t, p.app, func() {
		if code, out, _ := adminBytes(t, http.MethodDelete, p.base+"/v1/admin/policies/drift-probe", p.tok, "", nil); code != http.StatusConflict {
			t.Errorf("the removal = %d %s, want 409", code, out)
		}
	}))
}

// TestSecondPersonRefusalPastTheBoundRecordsNothing pins that a 409 for a
// second person that the write bound holds back writes no record, because
// the caller reads the bound's 503. It shrinks the bound, so it does not
// run in parallel.
func TestSecondPersonRefusalPastTheBoundRecordsNothing(t *testing.T) {
	old := adminWriteBound
	adminWriteBound = 300 * time.Millisecond
	t.Cleanup(func() { adminWriteBound = old })
	logger, _ := captureLogger()
	app := &App{log: logger}
	answer := httptest.NewRecorder()
	w, r, report := app.watchRefusals(answer, httptest.NewRequest(http.MethodPost, "/v1/admin/drafts/7/publish", nil), auditActor{Name: "kim"})
	app.serveAdmin(w, r, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		refusalCode(r.Context(), codeSecondPerson)
		apiErrorCode(w, http.StatusConflict, codeSecondPerson, "late")
	})
	report() // the App has no store, so a record would panic here
	if rw := w.(*refusalWatch); answer.Code != http.StatusServiceUnavailable || rw.code != codeSecondPerson || rw.refused() {
		t.Errorf("the answer is %d with the code %q and refused %v, want 503, the code and no refusal", answer.Code, rw.code, rw.refused())
	}
}
