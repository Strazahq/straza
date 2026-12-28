package server

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// useLane is one way a call that needs an approval reaches the decision:
// the three gateway doors and the hook of a harness.
type useLane struct {
	name string
	// audit is the type of the call's record, and open says that a call
	// whose hold is still open writes one.
	audit string
	open  bool
	// rules is the policy rule of the lane's call under the mode and the
	// approve block, and send sends the call.
	rules func(h *heldCall, mode, approve string) string
	send  func(t *testing.T, h *heldCall) heldAnswer
}

// useLanes are the four lanes. The gateway doors send the fixture's push,
// and the hook a shell command.
func useLanes() []useLane {
	push := func(h *heldCall, mode, approve string) string {
		return askRule("hold-push", fmt.Sprintf("tools: [mcp.call]\n      apps: [%s]\n      toolNames: {allow: [\"git_push\"]}", h.server), mode, approve)
	}
	var lanes []useLane
	for _, door := range recheckDoors {
		lanes = append(lanes, useLane{door.name, "straza.audit.mcp", door.event != "grant", push, door.send})
	}
	return append(lanes, useLane{"the hook", "straza.audit.tool", true,
		func(_ *heldCall, mode, approve string) string {
			return askRule("hold-push", `tools: [shell.exec]
      command: {allowPatterns: ["deploy-prod*"]}`, mode, approve)
		},
		func(t *testing.T, h *heldCall) heldAnswer {
			status, out := h.r.post(t, h.s, "/v1/decide", `{"event":{"kind":"tool.pre","tool":"shell.exec","command":"deploy-prod"}}`)
			text, _ := out["reason"].(string)
			return heldAnswer{status: status, text: text, ran: out["effect"] == "allow"}
		}})
}

// askRule is a rules block with one rule that asks a person for the calls
// match names, in the mode and with the approve block.
func askRule(id, match, mode, approve string) string {
	return fmt.Sprintf("    - id: %s\n      %s\n      effect: allow\n      mode: %s\n      approve: {%s}\n", id, match, mode, approve)
}

// ruleEdit is an edit of a rule that is published between a request and its
// decision, or between the decision and its use.
type ruleEdit struct {
	name             string
	wasMode, was     string // the mode and the approve block of the request
	nowMode, now     string // and the ones published after it
	sponsored        bool   // the rig's approver is the sponsor of the person who asks
	own              bool   // the person who asks decides, on a device of theirs
	counts           bool   // the approval still runs the call
	joins            bool   // a request that is still open keeps the call
	nextOwn, nextOld bool   // who the new request asks: the person who asks or the rig's approver, else the other approver
	// class says that the edit also turns a hold into a ticket or back.
	class bool
}

// ruleEdits are the edits every lane meets, with a hold and with a ticket.
// %s stands for the fixture's own role, which the person who asks holds.
var ruleEdits = []ruleEdit{
	{name: "an unchanged rule", wasMode: "approve", was: "roles: [git-approvers]", nowMode: "approve", now: "roles: [git-approvers]", counts: true, joins: true},
	{name: "the approvers replaced", wasMode: "approve", was: "roles: [git-approvers]", nowMode: "approve", now: "roles: [other-approvers]"},
	{name: "an approver added", wasMode: "approve", was: "roles: [git-approvers]", nowMode: "approve", now: "roles: [other-approvers, git-approvers]", counts: true, joins: true},
	{name: "approve to confirm", wasMode: "approve", was: "roles: [git-approvers]", nowMode: "confirm", now: "", counts: true, nextOwn: true},
	{name: "confirm to approve", wasMode: "confirm", was: "", nowMode: "approve", now: "roles: [git-approvers]", own: true, nextOld: true},
	{name: "selfApproval taken away from who used it", wasMode: "approve", was: "roles: [%s], selfApproval: true", nowMode: "approve", now: "roles: [%s, other-approvers]", own: true},
	{name: "selfApproval taken away with another decider", wasMode: "approve", was: "roles: [git-approvers], selfApproval: true", nowMode: "approve", now: "roles: [git-approvers]", counts: true, nextOld: true},
	{name: "the sponsor to a role of others", wasMode: "approve", was: "deciders: [sponsor]", nowMode: "approve", now: "roles: [other-approvers]", sponsored: true},
	{name: "the sponsor to a role the sponsor holds", wasMode: "approve", was: "deciders: [sponsor]", nowMode: "approve", now: "roles: [git-approvers]", sponsored: true, counts: true, nextOld: true},
	{name: "a hold to a ticket or back", wasMode: "approve", was: "roles: [git-approvers]", nowMode: "approve", now: "roles: [git-approvers]", nextOld: true, class: true},
	{name: "a role of others to the sponsor", wasMode: "approve", was: "roles: [git-approvers]", nowMode: "approve", now: "deciders: [sponsor]", nextOwn: true},
}

// block is the approve block text for the class, with the fixture's role
// for its %s.
func (h *heldCall) block(text, class string) string {
	if strings.Contains(text, "%s") {
		text = fmt.Sprintf(text, h.role.Name)
	}
	parts := []string{"timeoutSeconds: 60"}
	if class == policy.ClassTicket {
		parts = []string{"class: ticket"}
	}
	if text != "" {
		parts = append(parts, text)
	}
	return strings.Join(parts, ", ")
}

// decideAs decides the approval id: the person who asks on a device of
// theirs when own is set, else the person deciderID on the console.
func (h *heldCall) decideAs(t *testing.T, id, deciderID string, own bool) {
	t.Helper()
	channel, device := "console", ""
	if own {
		deciderID, channel, device = h.user.ID, "phone", "dev-1"
	}
	if _, err := h.r.app.approval.Decide(context.Background(), id, "approved", deciderID, channel, "", device); err != nil {
		t.Fatal(err)
	}
}

// requests answers the approvals of the fixture's session, oldest first.
func (h *heldCall) requests(t *testing.T) []store.Approval {
	t.Helper()
	rows, err := h.r.app.store.Approvals().PageByState(context.Background(), "", h.user.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(rows)
	return rows
}

// opens sends the first call on lane and answers the request it opened.
func (h *heldCall) opens(t *testing.T, lane useLane) store.Approval {
	t.Helper()
	h.settle(t)
	got, rows := lane.send(t, h), h.requests(t)
	if got.ran || len(rows) == 0 {
		t.Fatalf("the first call answered %+v, want it to open a request", got)
	}
	return rows[0]
}

// sessionRecords counts the records of the type subject that the fixture's
// session wrote for a call, behind the fence of another session.
func (h *heldCall) sessionRecords(t *testing.T, subject string) int {
	t.Helper()
	_ = h.r.records(t, h.r.session(t, "eve"))
	n := 0
	for _, d := range h.r.outboxData(t, subject) {
		if d["session"] == h.s.claims.Session && d["event"] != "tool.post" && d["event"] != "tools.list" {
			n++
		}
	}
	return n
}

// outboxData answers the data of every record of the type subject.
func (r *grantRig) outboxData(t *testing.T, subject string) []map[string]any {
	t.Helper()
	rows, err := r.app.store.Outbox().ListAfter(context.Background(), "", []string{subject}, 100000)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]map[string]any, len(rows))
	for i, row := range rows {
		var ce struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(row.CE), &ce); err != nil {
			t.Fatal(err)
		}
		out[i] = ce.Data
	}
	return out
}

// approvalPhases answers how many records of each phase and state the
// approval id has, with the reason of the ones that carry one.
func (r *grantRig) approvalPhases(t *testing.T, id string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, d := range r.outboxData(t, "straza.audit.approval") {
		if d["approvalId"] == id {
			key := fmt.Sprintf("%v %v", d["phase"], d["state"])
			if why, ok := d["reason"]; ok {
				key += fmt.Sprintf(", %v", why)
			}
			out[key]++
		}
	}
	return out
}

// newRuleRig is a rig whose holds answer pending after a second, with a
// second approver, who holds other-approvers.
func newRuleRig(t *testing.T) (*grantRig, store.User) {
	t.Helper()
	r := newGrantRig(t, grantRigOpts{pre: func(a *App) { a.cfg.Approval.GatewayHoldSeconds = 1 }})
	return r, seedApprover(t, r.app, "audrey", "other-approvers")
}

// eachRuleEdit runs f for every edit on every lane, with a hold and with a
// ticket, on a fixture of its own whose set holds the rule before the edit.
// edit publishes the rule after it, which asks for a class.
func eachRuleEdit(t *testing.T, r *grantRig, f func(t *testing.T, tc ruleEdit, lane useLane, class string, h *heldCall, edit func())) {
	for i, tc := range ruleEdits {
		for j, lane := range useLanes() {
			for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
				t.Run(tc.name+" on "+lane.name+" with a "+class, func(t *testing.T) {
					t.Parallel()
					h := newHeldCall(t, r, fmt.Sprintf("edit-%d-%d-%s", i, j, class), "ghapp", "https://github.com")
					if tc.sponsored {
						if _, err := r.app.store.Users().UpdateFields(context.Background(), h.user.ID, store.UserFields{Sponsor: &r.approver.Username}, nil); err != nil {
							t.Fatal(err)
						}
					}
					h.publish(t, lane.rules(h, tc.wasMode, h.block(tc.was, class)))
					after := class
					if tc.class {
						after = map[string]string{policy.ClassHold: policy.ClassTicket, policy.ClassTicket: policy.ClassHold}[class]
					}
					f(t, tc, lane, after, h, func() { h.publish(t, lane.rules(h, tc.nowMode, h.block(tc.now, after))) })
				})
			}
		}
	}
}

// nextDecider is who the new request of the edit asks.
func (tc ruleEdit) nextDecider(r *grantRig, other store.User) string {
	if tc.nextOld {
		return r.approver.ID
	}
	return other.ID
}

// TestApprovalMeetsAnEditedRule pins the use of an approval after its rule
// was edited, for the retry of a hold and for a ticket, on /mcp, on a
// server's own endpoint, on the git grant route and on the hook. An approval
// that the rule still accepts runs the call once. Any other one stays unused
// with no record of a use, the call asks the people the rule names now, and
// it runs on their approval, although the old one ends first. Each call
// leaves one record.
func TestApprovalMeetsAnEditedRule(t *testing.T) {
	t.Parallel()
	r, other := newRuleRig(t)
	eachRuleEdit(t, r, func(t *testing.T, tc ruleEdit, lane useLane, class string, h *heldCall, edit func()) {
		old := h.opens(t, lane)
		h.decideAs(t, old.ID, r.approver.ID, tc.own)
		edit()

		before := h.sessionRecords(t, lane.audit)
		got := lane.send(t, h)
		if got.ran != tc.counts {
			t.Fatalf("the call answered %+v, want it to run = %v", got, tc.counts)
		}
		wantRecords := 1
		if !tc.counts && class == policy.ClassHold && !lane.open {
			wantRecords = 0 // the open hold of a git grant, which its last request records
		}
		if n := h.sessionRecords(t, lane.audit) - before; n != wantRecords {
			t.Errorf("the call left %d records, want %d", n, wantRecords)
		}
		rows := h.requests(t)
		if tc.counts {
			if len(rows) != 1 || rows[0].ConsumedAt == nil || r.approvalPhases(t, old.ID)["consumed approved"] != 1 {
				t.Errorf("approvals = %+v, records = %v, want the one used once", rows, r.approvalPhases(t, old.ID))
			}
			return
		}
		// An open hold of a git grant answers its ref in a field of its own.
		if len(rows) != 2 || rows[1].State != "pending" || (got.text != "" && !strings.Contains(got.text, rows[1].ID)) {
			t.Fatalf("the call answered %q with the approvals %+v, want one new request, which it names", got.text, rows)
		}
		h.decideAs(t, rows[1].ID, tc.nextDecider(r, other), tc.nextOwn)
		if got := lane.send(t, h); !got.ran {
			t.Fatalf("after the new approval the call answered %+v, want it to run", got)
		}
		rows = h.requests(t)
		if len(rows) != 2 || rows[0].ConsumedAt != nil || rows[0].State != "approved" || rows[1].ConsumedAt == nil {
			t.Errorf("approvals = %+v, want the new one used and the old one left", rows)
		}
		for i, want := range []map[string]int{
			{"request pending": 1, "resolution approved": 1},
			{"request pending": 1, "resolution approved": 1, "consumed approved": 1},
		} {
			if got := r.approvalPhases(t, rows[i].ID); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("the approval %d has the records %v, want %v", i, got, want)
			}
		}
	})
}

// TestOpenRequestMeetsAnEditedRule pins what a call sent again does with its
// open request after the rule was edited, on every lane: it stays on a
// request that asks people the rule still asks, and otherwise closes it as expired,
// with its one resolution record, and asks the people the rule names now.
func TestOpenRequestMeetsAnEditedRule(t *testing.T) {
	t.Parallel()
	r, other := newRuleRig(t)
	eachRuleEdit(t, r, func(t *testing.T, tc ruleEdit, lane useLane, _ string, h *heldCall, edit func()) {
		old := h.opens(t, lane)
		edit()
		if got := lane.send(t, h); got.ran {
			t.Fatalf("the second call ran: %+v", got)
		}
		rows := h.requests(t)
		if tc.joins {
			if len(rows) != 1 || rows[0].State != "pending" {
				t.Fatalf("requests = %+v, want the first one still open", rows)
			}
			h.decideAs(t, old.ID, r.approver.ID, tc.own)
			if got := lane.send(t, h); !got.ran {
				t.Errorf("after the approval the call answered %+v, want it to run", got)
			}
			return
		}
		if len(rows) != 2 || rows[0].State != "expired" || rows[0].DecidedBy != "" || rows[1].State != "pending" {
			t.Fatalf("requests = %+v, want the first one expired and a new one open", rows)
		}
		if got := r.approvalPhases(t, old.ID); fmt.Sprint(got) != fmt.Sprint(map[string]int{"request pending": 1, "resolution expired, the rule or its deciders changed": 1}) {
			t.Errorf("the closed request has the records %v", got)
		}
		h.decideAs(t, rows[1].ID, tc.nextDecider(r, other), tc.nextOwn)
		if got := lane.send(t, h); !got.ran {
			t.Errorf("after the new approval the call answered %+v, want it to run", got)
		}
	})
}

// waitingClosedText is the answer of a call whose request was closed while
// it waited. It takes the request's id.
const waitingClosedText = "Straza: the rule for this approval or its deciders changed while the call waited, so request %s was closed. " +
	"The call did not run. Send the call again to ask under the rule as it is now."

// TestWaitingCallMeetsAnEditedRule pins the call that still waits on a
// request which the same call closes under the edited rule, on each gateway
// door: it answers why its request was closed, with one deny record, and the
// second call runs on the new approver's word.
func TestWaitingCallMeetsAnEditedRule(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{})
	other := seedApprover(t, r.app, "audrey", "other-approvers")
	for j, door := range recheckDoors {
		t.Run(door.name, func(t *testing.T) {
			t.Parallel()
			h := newHeldCall(t, r, fmt.Sprintf("wait-%d", j), "ghapp", "https://github.com")
			id, first := h.sendHeld(t, door)
			h.publish(t, recheckRules("hold-push", h.server, "other-approvers"))
			second := make(chan heldAnswer, 1)
			go func() {
				var ans heldAnswer
				defer func() { second <- ans }()
				ans = door.send(t, h)
			}()
			want := fmt.Sprintf(waitingClosedText, id)
			select {
			case got := <-first:
				if got.ran || got.text != want {
					t.Errorf("the waiting call answered %+v\nwant %q", got, want)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the waiting call did not hear that its request was closed")
			}
			next := h.r.pendingOf(t, h.s)
			h.decideAs(t, next, other.ID, false)
			if got := <-second; !got.ran || next == id {
				t.Errorf("the second call answered %+v on the request %s, want it to run on a new one", got, next)
			}
			recs := h.pushRecords(t)
			if len(recs) != 2 || recs[0]["effect"] != "deny" || recs[0]["reason"] != want || recs[1]["effect"] != "allow" {
				t.Errorf("the two calls left the records %v, want a deny with the sentence and an allow", recs)
			}
		})
	}
}

// TestADenialAsTheRequestIsClosed pins the answer of a call whose open
// request a person denies in the moment the changed rule closes it, on the
// hook and on the gateway, for a hold and for a ticket, and for a git
// command: the denial's own sentence, and never that an approval was
// requested. The next call reads the same.
func TestADenialAsTheRequestIsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, hooks := newCloseHookRig(t)
	for i, lane := range useLanes() {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(lane.name+" with a "+class, func(t *testing.T) {
				h := newHeldCall(t, r, fmt.Sprintf("deny-%d-%s", i, class), "ghapp", "https://github.com")
				h.publish(t, lane.rules(h, "approve", h.block("roles: [git-approvers]", class)))
				id := h.opens(t, lane).ID
				h.publish(t, lane.rules(h, "approve", h.block("roles: [other-approvers]", class)))
				hooks.arm(func() {
					if _, err := r.app.approval.Decide(ctx, id, "denied", r.approver.ID, "console", "", ""); err != nil {
						t.Errorf("Decide: %v", err)
					}
				})
				got := lane.send(t, h)
				rows := h.requests(t)
				if len(rows) != 1 || rows[0].State != "denied" {
					t.Fatalf("requests = %+v, want the one that was denied", rows)
				}
				rec, err := r.app.approval.Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				git := lane.name == "/v1/grants"
				standing := map[bool]map[string]string{
					false: {policy.ClassHold: holdDeniedFinalReason(rec), policy.ClassTicket: ticketDeniedFinalReason(rec)},
					true:  {policy.ClassHold: gitHoldDeniedReason(rec), policy.ClassTicket: gitTicketDeniedReason(rec)},
				}[git][class]
				want := standing
				if class == policy.ClassHold && lane.name != "the hook" {
					// This call waited on the request, so it hears the decision.
					want = fmt.Sprintf("Straza: approval denied by %s (ref %s)", rec.DecidedByName, id)
				}
				if got.ran || got.text != want {
					t.Errorf("the call answered %+v\nwant %q", got, want)
				}
				if got := lane.send(t, h); got.ran || got.text != standing {
					t.Errorf("the next call answered %+v\nwant %q", got, standing)
				}
			})
		}
	}
}

// TestAnApprovalAsTheRequestIsClosed pins the other verdict in that moment,
// given by somebody the changed rule still asks: nobody is asked again. A
// call that waits runs at once, and on the lanes that do not wait the same
// call sent again runs.
func TestAnApprovalAsTheRequestIsClosed(t *testing.T) {
	t.Parallel()
	r, hooks := newCloseHookRig(t)
	for i, lane := range useLanes() {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(lane.name+" with a "+class, func(t *testing.T) {
				h := newHeldCall(t, r, fmt.Sprintf("grant-%d-%s", i, class), "ghapp", "https://github.com")
				h.publish(t, lane.rules(h, "approve", h.block("roles: [git-approvers, other-approvers]", class)))
				id := h.opens(t, lane).ID
				h.publish(t, lane.rules(h, "approve", h.block("roles: [git-approvers]", class)))
				hooks.arm(func() { h.decideAs(t, id, r.approver.ID, false) })
				waits := class == policy.ClassHold && lane.name != "the hook"
				if got := lane.send(t, h); got.ran != waits {
					t.Errorf("the call answered %+v, want it to run = %v", got, waits)
				}
				if !waits {
					if got := lane.send(t, h); !got.ran {
						t.Errorf("the call sent again answered %+v, want it to run", got)
					}
				}
				if rows := h.requests(t); len(rows) != 1 || rows[0].ConsumedAt == nil {
					t.Errorf("requests = %+v, want the one, used", rows)
				}
			})
		}
	}
}

// newCloseHookRig is a rig whose store can run a function as an open request
// is closed, with audrey as the approver of the role other-approvers.
func newCloseHookRig(t *testing.T) (*grantRig, *closeHookStore) {
	t.Helper()
	hooks := &closeHookStore{}
	r := newGrantRig(t, grantRigOpts{
		pre:  func(a *App) { a.cfg.Approval.GatewayHoldSeconds = 1 },
		wrap: func(st store.Store) store.Store { hooks.Store = st; return hooks },
	})
	seedApprover(t, r.app, "audrey", "other-approvers")
	return r, hooks
}

// closeHookStore runs the function of arm once, before the next close of an
// open request.
type closeHookStore struct {
	store.Store
	mu   sync.Mutex
	hook func()
}

func (s *closeHookStore) arm(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = f
}

func (s *closeHookStore) Approvals() store.ApprovalRepo {
	return closeHookApprovals{s.Store.Approvals(), s}
}

type closeHookApprovals struct {
	store.ApprovalRepo
	s *closeHookStore
}

func (a closeHookApprovals) ClosePending(ctx context.Context, id string, at time.Time) (bool, error) {
	a.s.mu.Lock()
	f := a.s.hook
	a.s.hook = nil
	a.s.mu.Unlock()
	if f != nil {
		f()
	}
	return a.ApprovalRepo.ClosePending(ctx, id, at)
}

// TestAdminApprovalUnderAnUnchangedSponsorRule pins a rule that asks the
// sponsor and allows selfApproval, for a person whose sponsor Straza does
// not know. The admin role decides such a request, and with nothing edited
// its approval runs the held call on every gateway door.
func TestAdminApprovalUnderAnUnchangedSponsorRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newGrantRig(t, grantRigOpts{})
	admin, err := r.app.store.Users().Create(ctx, store.User{Username: "root-admin"})
	if err != nil {
		t.Fatal(err)
	}
	grantRole(t, r.app, admin.ID, approval.AdminFallbackRole)
	for i, door := range recheckDoors {
		t.Run(door.name, func(t *testing.T) {
			h := newHeldCall(t, r, fmt.Sprintf("admin-%d", i), "ghapp", "https://github.com")
			gone := "left-the-company"
			if _, err := r.app.store.Users().UpdateFields(ctx, h.user.ID, store.UserFields{Sponsor: &gone}, nil); err != nil {
				t.Fatal(err)
			}
			h.publish(t, useLanes()[0].rules(h, "approve", h.block("deciders: [sponsor], selfApproval: true", policy.ClassHold)))
			id, answer := h.sendHeld(t, door)
			h.decideAs(t, id, admin.ID, false)
			if got := <-answer; !got.ran || h.r.approvalRow(t, id).ConsumedAt == nil {
				t.Errorf("the call answered %+v, want it to run on the admin's approval", got)
			}
		})
	}
}

// TestOldApprovalIsNoWayPastALaterDenial pins on every lane that a call does
// not run on an approval that a changed rule left unused, once the people
// the changed rule asked denied the call and the rule is put back: it reads
// the denial.
func TestOldApprovalIsNoWayPastALaterDenial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, other := newRuleRig(t)
	for i, lane := range useLanes() {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(lane.name+" with a "+class, func(t *testing.T) {
				t.Parallel()
				h := newHeldCall(t, r, fmt.Sprintf("past-%d-%s", i, class), "ghapp", "https://github.com")
				ask := func(role string) { h.publish(t, lane.rules(h, "approve", h.block("roles: ["+role+"]", class))) }
				ask("git-approvers")
				h.decideAs(t, h.opens(t, lane).ID, r.approver.ID, false)
				ask("other-approvers")
				if got := lane.send(t, h); got.ran {
					t.Fatalf("the call ran under the changed rule: %+v", got)
				}
				id := h.requests(t)[1].ID
				if _, err := r.app.approval.Decide(ctx, id, "denied", other.ID, "console", "", ""); err != nil {
					t.Fatal(err)
				}
				ask("git-approvers")
				got := lane.send(t, h)
				if got.ran || !strings.Contains(got.text, id) || !strings.Contains(got.text, "denied by audrey") {
					t.Errorf("with the rule put back the call answered %+v, want the denial %s", got, id)
				}
				if rows := h.requests(t); len(rows) != 2 || rows[0].ConsumedAt != nil {
					t.Errorf("requests = %+v, want the two, and the approval unused", rows)
				}
			})
		}
	}
}
