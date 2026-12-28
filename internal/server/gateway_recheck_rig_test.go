package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The sentences of a call that waited for a person and is refused by the
// check of access after the approval. Each takes the approval's id first.
// recheckDeniedText also takes the denying rule's reason with its period,
// and recheckUnreadText the time the approval can still be used.
const (
	recheckChangedText = "Straza: approval %s was granted, but your access changed while the call waited, so the call did not run. " +
		"The approval was not used. Tell the user, and ask your Straza administrator if you still need this access."
	recheckDeniedText = "Straza: approval %s was granted, but the policy changed while the call waited and now denies the call: %s " +
		"The call did not run, and the approval was not used."
	recheckOtherText = "Straza: approval %s was granted, but the policy changed while the call waited and now asks for another approval. " +
		"The call did not run, and the approval was not used. Send the call again to ask for a new one."
	recheckGiverText = "Straza: approval %s was granted, but the person who gave it may not decide this call any more. " +
		"The call did not run, and the approval was not used. Send the call again to ask for a new one."
	recheckUnreadText = "Straza: approval %s was granted, but the Straza server could not check your access again, so the call did not run. " +
		"Denied (fail-closed). The approval was not used: send the same call again within %s. " +
		"If this keeps happening, ask your Straza administrator to check the server's database connection."
	recheckUnreadLateText = "Straza: approval %s was granted, but the Straza server could not check your access again, so the call did not run. " +
		"Denied (fail-closed). The approval was not used. Send the call again to ask for a new approval."
)

// recheckDoor is one way a held push reaches the shared gateway decision.
type recheckDoor struct {
	name  string
	event string // the event its record carries
	send  func(t *testing.T, h *heldCall) heldAnswer
}

// heldAnswer is what the caller of a held push read: the HTTP status, the
// refusal's sentence, empty when the call ran, and whether it ran.
type heldAnswer struct {
	status int
	text   string
	ran    bool
}

// pushArgs are the arguments of the tools/call of git_push on repo.
func pushArgs(repo string) string {
	return `{"repo":` + jsonString(repo) + `,"branch":"main","_straza_justification":"release"}`
}

// recheckDoors are /mcp, the server's own endpoint and the git grant route.
var recheckDoors = []recheckDoor{
	{"/mcp", "tool.pre", func(t *testing.T, h *heldCall) heldAnswer {
		return h.toolCall(t, "/mcp", h.server+"__git_push")
	}},
	{"/mcp/{server}", "tool.pre", func(t *testing.T, h *heldCall) heldAnswer {
		return h.toolCall(t, "/mcp/"+h.server, "git_push")
	}},
	{"/v1/grants", "grant", func(t *testing.T, h *heldCall) heldAnswer {
		status, out := h.r.grant(t, h.s, h.host+"/"+h.repo+".git", "push", mainRef, nil)
		text, _ := out["error"].(string)
		return heldAnswer{status: status, text: text, ran: status == 200 && out["grant"] != nil}
	}},
}

// toolCall sends the push as a tools/call of name to path.
func (h *heldCall) toolCall(t *testing.T, path, name string) heldAnswer {
	t.Helper()
	return h.callWith(t, path, name, pushArgs(h.repo))
}

// callWith sends a tools/call of name with args to path and reads the
// answer: a tool result, a JSON-RPC error or an HTTP refusal.
func (h *heldCall) callWith(t *testing.T, path, name, args string) heldAnswer {
	t.Helper()
	status, out := h.r.post(t, h.s, path, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":`+jsonString(name)+`,"arguments":`+args+`}}`)
	ans := heldAnswer{status: status}
	if res, ok := out["result"].(map[string]any); ok {
		content, _ := res["content"].([]any)
		first, _ := firstOf(content).(map[string]any)
		text, _ := first["text"].(string)
		if res["isError"] != true {
			ans.ran = text == "done git_push"
			return ans
		}
		ans.text = text
		return ans
	}
	switch e := out["error"].(type) {
	case string:
		ans.text = e
	case map[string]any:
		ans.text, _ = e["message"].(string)
	}
	return ans
}

// heldCall is the fixture of one push that waits for a person: a user of
// its own, who holds a role of its own with every tool of one git server on
// every repo, a policy set that holds git_push for that role, a spare role
// with the same access and policy that nobody holds, and the session the
// push is sent on, which has a row in the store.
type heldCall struct {
	r           *grantRig
	name        string
	server      string // the MCP server of the push
	host        string // the git host it serves
	repo        string
	row         store.App
	role, spare store.Role
	user        store.User
	set         store.PolicySet
	s           *grantSessionT
}

// recheckRules is the rules block of a set that holds git_push on server
// under the rule id for an approver of roles, for 60 seconds.
func recheckRules(id, server, roles string) string {
	return fmt.Sprintf(`    - id: %s
      tools: [mcp.call]
      apps: [%s]
      toolNames: {allow: ["git_push"]}
      effect: allow
      mode: approve
      approve: {roles: [%s], timeoutSeconds: 60}
`, id, server, roles)
}

// recheckSet is the policy set name for roles with the rules block rules.
func recheckSet(name, roles, rules string) string {
	return fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: %s}
spec:
  match: {roles: [%s]}
  rules:
%s`, name, roles, rules)
}

// faultWrap puts f around the rig's store with nothing armed.
func faultWrap(f *faultStore) func(store.Store) store.Store {
	return func(st store.Store) store.Store {
		f.Store, f.faults = st, map[string]error{}
		return f
	}
}

// classifyRule is a rules block that lets every tool of server run once the
// classifier passes the call.
func classifyRule(server string) string {
	return fmt.Sprintf("    - id: judge-push\n      tools: [mcp.call]\n      apps: [%s]\n      effect: allow\n      mode: classify\n", server)
}

// switchClassifier passes every event, or fails while down is set, and
// counts the events it was asked about.
type switchClassifier struct {
	down  atomic.Bool
	asked atomic.Int64
}

func (c *switchClassifier) Classify(context.Context, policy.Event) (policy.ClassifyVerdict, error) {
	c.asked.Add(1)
	if c.down.Load() {
		return policy.ClassifyVerdict{}, errors.New("the classifier does not answer")
	}
	return policy.ClassifyVerdict{Allowed: true}, nil
}

// newHeldCall seeds the fixture name on server, which serves host.
func newHeldCall(t *testing.T, r *grantRig, name, server, host string) *heldCall {
	t.Helper()
	ctx := context.Background()
	h := &heldCall{r: r, name: name, server: server, host: host, repo: "Strazahq/pay-api"}
	var err error
	if h.row, err = r.app.store.Apps().GetByName(ctx, server); err != nil {
		t.Fatal(err)
	}
	for i, role := range []*store.Role{&h.role, &h.spare} {
		if *role, err = r.app.store.Roles().Create(ctx, store.Role{Name: []string{name, name + "-spare"}[i], Kind: store.RoleKindApplication}); err != nil {
			t.Fatal(err)
		}
		h.bind(t, *role, `["*"]`, &store.ObjectScope{Every: true})
	}
	if h.user, err = r.app.store.Users().Create(ctx, store.User{Username: name}); err != nil {
		t.Fatal(err)
	}
	h.assign(t, h.role, nil)
	h.set = catActivate(t, r.app, name, recheckSet(name, h.roles(), recheckRules("hold-push", server, "git-approvers")))
	tok, claims := mintSession(t, r.app, store.Session{UserID: h.user.ID, HarnessName: "claude-code", HarnessVersion: "2.1.0"}, r.key)
	h.s = &grantSessionT{user: name, claims: claims, token: tok}
	return h
}

// roles is the match.roles list of the fixture's set.
func (h *heldCall) roles() string { return h.role.Name + ", " + h.spare.Name }

// bind replaces role's access row on the fixture's server with one that
// binds tools over scope, as a publish of an Access document leaves it.
func (h *heldCall) bind(t *testing.T, role store.Role, tools string, scope *store.ObjectScope) {
	t.Helper()
	ctx := context.Background()
	rows, err := h.r.app.store.ToolBindings().ListByRole(ctx, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range rows {
		if err := h.r.app.store.ToolBindings().Delete(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.r.app.store.ToolBindings().Create(ctx, store.ToolBinding{RoleID: role.ID, AppID: h.row.ID, ToolMatcher: tools, Scope: scope}); err != nil {
		t.Fatal(err)
	}
	h.r.loadAccess(t)
}

// loadAccess loads the access rows into the gateway under the lock of an
// apply. Without it, of two cases that load at once the one that read first
// can write last, and the other's role then has no access.
func (r *grantRig) loadAccess(t *testing.T) {
	t.Helper()
	r.app.configMu.Lock()
	defer r.app.configMu.Unlock()
	if err := r.app.refreshBindings(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// assign gives the fixture's user role until to, as the assignment route
// does.
func (h *heldCall) assign(t *testing.T, role store.Role, to *time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.r.app.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: h.user.ID, RoleID: role.ID, ValidTo: to}); err != nil {
		t.Fatal(err)
	}
	h.r.app.resolver.Bump()
}

// unassign takes role from the fixture's user, as the assignment route
// does.
func (h *heldCall) unassign(t *testing.T, role store.Role) {
	t.Helper()
	ctx := context.Background()
	held, err := h.r.app.store.Roles().ListAssignments(ctx, store.SubjectUser, h.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, as := range held {
		if as.RoleID == role.ID {
			if err := h.r.app.store.Roles().Unassign(ctx, as.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.r.app.resolver.Bump()
	h.r.app.holdingChanged(ctx, h.user.ID)
}

// publish replaces the rules of the fixture's set and activates it.
func (h *heldCall) publish(t *testing.T, rules string) {
	t.Helper()
	h.set = catRepublish(t, h.r.app, h.set, recheckSet(h.set.Name, h.roles(), rules))
}

// settle builds the subject of the fixture's session before its first call.
// The cases of a test change the config at once, and a server that sees it
// change during each read of the session's roles gives up and answers 401.
// The client then checks in again, and so does this.
func (h *heldCall) settle(t *testing.T) {
	t.Helper()
	for range 50 {
		if _, ok := h.r.app.subjectFor(context.Background(), h.s.claims); ok {
			return
		}
		h.r.app.subjects.drop(h.s.claims.Session)
	}
	t.Fatalf("this server built no subject for %s in 50 check-ins", h.name)
}

// denyPush activates another set for the fixture's roles with one rule that
// denies git_push for reason, or with the engine's own reason for "", and
// answers what removes it.
func (h *heldCall) denyPush(t *testing.T, reason string) func(*testing.T) {
	t.Helper()
	ps := catActivate(t, h.r.app, h.name+"-freeze", recheckSet(h.name+"-freeze", h.roles(), denyRule("freeze", h.server, reason)))
	return func(t *testing.T) {
		t.Helper()
		if err := h.r.app.store.Policies().Delete(context.Background(), ps.ID); err != nil {
			t.Fatal(err)
		}
		catRecompile(t, h.r.app)
	}
}

// hidePush hides git_push in the session's overlay or shows it again, as an
// overlay that a rule built at another time of the clock would.
func (h *heldCall) hidePush(t *testing.T, hidden bool) {
	t.Helper()
	e, ok := h.r.app.subjectFor(context.Background(), h.s.claims)
	if !ok {
		t.Fatalf("this server holds no subject for %s", h.name)
	}
	ov := h.r.app.overlayFor(h.s.claims.Session, e.sub, h.r.app.catalogFor(e.sub.Roles))
	h.r.app.gateway.mu.Lock()
	defer h.r.app.gateway.mu.Unlock()
	ov.hidden[h.server+"__git_push"] = hidden
}

// splitSpare moves the spare role to a policy set of its own with the rules
// block rules, before the push is sent, so a move to the spare role meets
// another rule under the same policy.
func (h *heldCall) splitSpare(t *testing.T, rules string) {
	t.Helper()
	h.set.YAMLSource = recheckSet(h.set.Name, h.role.Name, recheckRules("hold-push", h.server, "git-approvers"))
	set, err := h.r.app.store.Policies().Update(context.Background(), h.set)
	if err != nil {
		t.Fatal(err)
	}
	h.set = set
	catActivate(t, h.r.app, h.name+"-spare", recheckSet(h.name+"-spare", h.spare.Name, rules))
}

// toSpare moves the fixture's user from its role to the spare one.
func (h *heldCall) toSpare(t *testing.T) {
	t.Helper()
	h.assign(t, h.spare, nil)
	h.unassign(t, h.role)
}

// endSession ends the fixture's session in the store alone, as another
// server that ends it leaves the row before its event is heard here.
func (h *heldCall) endSession(t *testing.T) {
	t.Helper()
	if err := h.r.app.store.Sessions().SetStatus(context.Background(), h.s.claims.Session, store.SessionRevoked); err != nil {
		t.Fatal(err)
	}
}

// denyRule is a rules block that denies git_push on server under the rule
// id for reason, or with the engine's own reason for "".
func denyRule(id, server, reason string) string {
	rule := fmt.Sprintf("    - id: %s\n      tools: [mcp.call]\n      apps: [%s]\n      toolNames: {deny: [\"git_push\"]}\n      effect: deny\n", id, server)
	if reason != "" {
		rule += "      reason: " + jsonString(reason) + "\n"
	}
	return rule
}

// entraID writes id as the Entra agent id of the fixture's user, as the
// admin route does.
func (h *heldCall) entraID(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	u, err := h.r.app.store.Users().GetByID(ctx, h.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	u.EntraAgentID = id
	if _, err := h.r.app.store.Users().Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	h.r.app.userFieldsChanged(ctx, u.ID, []string{"entra_agent_id"})
}

// relist gives repo the id at ghapp, and waits until this server's list of
// ghapp's repos holds it.
func (h *heldCall) relist(t *testing.T, repo, id string) {
	t.Helper()
	h.r.up.recreate(repo, id)
	h.r.clock.advance(2 * time.Minute)
	if err := h.r.app.objects.MarkDue(context.Background(), h.r.appID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, repo+" under the id "+id, func() bool {
		o, ok := h.r.app.objects.Get(h.r.appID).ByValue(repo)
		return ok && o.ID == id
	})
}

// reinstall installs the fixture's own server again with its manifest
// edited by edit, and waits until it serves its repos.
func (h *heldCall) reinstall(t *testing.T, edit func(string) string) {
	t.Helper()
	ctx := context.Background()
	doc := secondManifest(h.server, h.r.upstreams[h.server].URL, h.host, "{fetch: git_fetch, push: git_push}")
	next := edit(doc)
	if next == doc {
		t.Fatal("the edit left the manifest as it was")
	}
	mf, err := managerParse(t, next)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.r.app.manager.Install(ctx, mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	catWaitRunning(t, h.r.app, h.server)
	waitFor(t, h.server+"'s object list", func() bool { l := h.r.app.objects.Get(h.row.ID); return l != nil && len(l.Objects) == 3 })
}

// checkIn gives the fixture's session the token a check-in mints now, for
// the roles and the Entra agent id the store holds, and forgets the entry
// of this server, so the next call resolves the subject anew.
func (h *heldCall) checkIn(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	roles, _, err := h.r.app.resolver.ResolveRolesFresh(ctx, h.user.ID, h.r.app.subjects.now())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(roles))
	for i, role := range roles {
		ids[i] = role.ID
	}
	u, err := h.r.app.store.Users().GetByID(ctx, h.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := h.s.claims
	c.RolesHash, c.EntraAgentID, c.JTI = authn.RolesHash(ids), u.EntraAgentID, ""
	h.r.app.subjects.drop(c.Session)
	h.s.token = bindToken(t, h.r.app, c, h.r.key)
}

// sendHeld sends the push at door in the background, waits until it waits
// for a person, and answers its approval's id and its answer.
func (h *heldCall) sendHeld(t *testing.T, door recheckDoor) (string, <-chan heldAnswer) {
	t.Helper()
	ch := make(chan heldAnswer, 1)
	go func() {
		var ans heldAnswer
		defer func() { ch <- ans }()
		ans = door.send(t, h)
	}()
	return h.r.pendingOf(t, h.s), ch
}

// approvalRow answers the stored approval id.
func (r *grantRig) approvalRow(t *testing.T, id string) store.Approval {
	t.Helper()
	row, err := r.app.store.Approvals().GetByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// pushRecords answers the records of the fixture's session other than an
// outcome record, so a call that ran has one as a refused call does.
func (h *heldCall) pushRecords(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, rec := range h.r.recordsBehindFence(t, h.s) {
		if rec.data["event"] != "tool.post" {
			out = append(out, rec.data)
		}
	}
	return out
}

// recordText is one record as a failed test prints it.
func recordText(d map[string]any) string {
	raw, _ := json.Marshal(d)
	return strings.TrimSpace(string(raw))
}

// sameAccess is the check of access for a test of the approval gate alone:
// nothing changed while the call waited.
func sameAccess(approval.Record) string { return "" }

// resolveApprove is gateApprove on the combined endpoint with nothing
// changed while the call waited, answered as (reason, run).
func (a *App) resolveApprove(ctx context.Context, gate approvalGate, claims authn.Claims, sub policy.Subject, ev policy.Event, d policy.Decision, justification string, callArgs json.RawMessage) (string, bool) {
	o := a.gateApprove(ctx, gate, claims, sub, ev, d, justification, callArgs, approval.Object{}, true, sameAccess)
	return o.reason, o.run
}
