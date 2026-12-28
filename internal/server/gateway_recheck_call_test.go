package server

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// judged answers the fixture's push on /mcp as the shared decision judges
// it before it asks a person.
func (h *heldCall) judged(t *testing.T) (gatewayCall, judgedCall) {
	t.Helper()
	e, ok := h.r.app.subjectFor(context.Background(), h.s.claims)
	if !ok {
		t.Fatalf("this server holds no subject for %s", h.name)
	}
	c := gatewayCall{claims: h.s.claims, sub: e.sub, name: h.server + "__git_push", args: json.RawMessage(pushArgs(h.repo))}
	j, _, visible := h.r.app.findCall(c)
	if !visible || j.hidden {
		t.Fatalf("%s's push is not visible", h.name)
	}
	j.object, j.pinned = h.r.app.objectCall(j.tier1, j.target, c.args)
	h.r.app.judgeCall(&j)
	if j.refusedObject() || j.decision.Approve == nil {
		t.Fatalf("%s's push was judged %+v %+v, want a hold", h.name, j.gate, j.decision)
	}
	return c, j
}

// TestRecheckReadsNoMoreThanItNeeds pins what the check after an approval
// reads: the account of the person who approved and nothing else while this
// server holds the session's subject, whatever changed beside it, one
// rebuild besides when it does not, and never the
// call's arguments a second time while the server names its object in the
// same argument, because a waiting call is not charged for parsing them.
func TestRecheckReadsNoMoreThanItNeeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newGrantRig(t, grantRigOpts{})
	for i, tc := range []struct {
		name   string
		change func(t *testing.T, h *heldCall)
		// rebuilds says that the check reads the session's row once.
		rebuilds bool
	}{
		{"nothing changed", func(*testing.T, *heldCall) {}, false},
		{"the subject cached again with nothing changed", func(t *testing.T, h *heldCall) { h.checkIn(t); h.judged(t) }, false},
		{"a policy published", func(t *testing.T, h *heldCall) {
			catActivate(t, r.app, h.name+"-more", recheckSet(h.name+"-more", "somebody-else", recheckRules("hold", "elsewhere", "git-approvers")))
		}, false},
		{"the cover narrowed to the repo", func(t *testing.T, h *heldCall) {
			h.bind(t, h.role, `["*"]`, &store.ObjectScope{Objects: []store.CoveredObject{{ID: "101", Value: "Strazahq/pay-api"}}})
		}, false},
		{"the subject dropped", func(_ *testing.T, h *heldCall) { r.app.subjects.drop(h.s.claims.Session) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHeldCall(t, r, fmt.Sprintf("read-%d", i), "ghapp", "https://github.com")
			c, was := h.judged(t)
			tc.change(t, h)
			// Bytes no parser takes: a check that read them would refuse.
			c.args = json.RawMessage(`{"repo":`)
			before := r.cs.snapshot()
			answer := r.app.recheckCall(ctx, c, was, approval.Record{ID: "ref-1", UserID: h.user.ID, DecidedBy: r.approver.ID, ApproverRoles: []string{"git-approvers"}})
			after := r.cs.snapshot()
			if answer.refusal != "" || answer.blocked || answer.entry == nil {
				t.Fatalf("the check answered %+v, want a judgment with the session's entry", answer)
			}
			now := answer.judged
			if now.target.role != h.role.Name || now.gate.Object == nil || now.gate.Object.Value != "Strazahq/pay-api" || now.gate.Object.ID != "101" {
				t.Errorf("judged %+v on %+v, want the role %s on Strazahq/pay-api", now.target, now.gate.Object, h.role.Name)
			}
			reads := map[string]int64{}
			for repo, rule := range storeRepoLanes {
				if n := after[repo] - before[repo]; n != 0 && rule.lane == laneForbidden {
					reads[repo] = n
				}
			}
			if tc.rebuilds {
				if reads["sessions"] != 1 {
					t.Errorf("the check read the store %v, want the session's row read once", reads)
				}
			} else if len(reads) != 1 || reads["users"] != 1 {
				t.Errorf("the check read the store %v, want the approver's account read once", reads)
			}
		})
	}
}

// TestRecheckFailsClosedWhenTheRuleCannotBeRead pins the check of a held
// call whose rule now asks the sponsor while the store does not say who that
// is: the call is refused as one whose access could not be read again, with
// the time the unused approval has left, and one fail-closed record.
func TestRecheckFailsClosedWhenTheRuleCannotBeRead(t *testing.T) {
	t.Parallel()
	faults := &faultStore{}
	r := newGrantRig(t, grantRigOpts{wrap: faultWrap(faults)})
	h := newHeldCall(t, r, "unread", "ghapp", "https://github.com")
	c, was := h.judged(t)
	h.publish(t, askRule("hold-push", "tools: [mcp.call]\n      apps: [ghapp]", "approve", "deciders: [sponsor]"))
	until := time.Now().Add(5*time.Minute + 900*time.Millisecond)
	rec := approval.Record{ID: "ref-1", UserID: h.user.ID, DecidedBy: r.approver.ID, ApproverRoles: []string{"git-approvers"}, GrantExpiresAt: &until}
	counted := failClosedCounter(t, r.app, "gateway")
	faults.arm("users", pgDown)
	answer := r.app.recheckCall(context.Background(), c, was, rec)
	faults.disarm()
	if want := fmt.Sprintf(recheckUnreadText, "ref-1", "5 minutes"); answer.refusal != want || answer.blocked {
		t.Errorf("the check answered %q\nwant %q", answer.refusal, want)
	}
	if n := failClosedCounter(t, r.app, "gateway") - counted; n != 1 {
		t.Errorf("the check counted %v faults of the server, want one", n)
	}
}

// TestRecheckAsksTheClassifierOnce pins when a held call that a classify
// rule judges too is classified again after its approval: only when the
// policy changed, because the classifier reads the event alone.
func TestRecheckAsksTheClassifierOnce(t *testing.T) {
	t.Parallel()
	cls := &switchClassifier{}
	r := newGrantRig(t, grantRigOpts{pre: func(a *App) { a.classifier = cls }})
	for i, tc := range []struct {
		name   string
		change func(t *testing.T, h *heldCall)
		want   int64
	}{
		{"nothing changed", func(*testing.T, *heldCall) {}, 1},
		{"the role replaced under the same policy", func(t *testing.T, h *heldCall) { h.assign(t, h.spare, nil); h.unassign(t, h.role) }, 1},
		{"a policy published", func(t *testing.T, h *heldCall) {
			catActivate(t, r.app, h.name+"-more", recheckSet(h.name+"-more", "somebody-else", recheckRules("hold", "elsewhere", "git-approvers")))
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHeldCall(t, r, fmt.Sprintf("cls-%d", i), "ghapp", "https://github.com")
			h.publish(t, recheckRules("hold-push", "ghapp", "git-approvers")+classifyRule("ghapp"))
			before := cls.asked.Load()
			id, answer := h.sendHeld(t, recheckDoors[0])
			tc.change(t, h)
			r.decide(t, id, "approved")
			if got := <-answer; !got.ran {
				t.Fatalf("the push answered %+v, want it to run", got)
			}
			if n := cls.asked.Load() - before; n != tc.want {
				t.Errorf("the classifier was asked %d times, want %d", n, tc.want)
			}
		})
	}
}

// TestHeldGrantNamesTheKindOfNow pins that the grant of a held push names
// the kind the user has when the approval arrives: a person made an agent
// during the wait, whose session checked in since, gets an agent's grant.
func TestHeldGrantNamesTheKindOfNow(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{})
	h := newHeldCall(t, r, "kind", "ghapp", "https://github.com")
	ch := asyncGrant(t, r, h.s, payAPI, "push", mainRef)
	id := r.pendingOf(t, h.s)
	ctx := context.Background()
	u, err := r.app.store.Users().GetByID(ctx, h.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	u.UserType = store.UserTypeAgent
	if _, err := r.app.store.Users().Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	r.app.subjects.drop(h.s.claims.Session)
	r.decide(t, id, "approved")
	ans := <-ch
	grant, _ := ans.out["grant"].(string)
	if ans.status != 200 || grant == "" {
		t.Fatalf("answer = %d %v, want the grant", ans.status, ans.out)
	}
	_, claims := grantClaims(t, grant)
	if act, _ := claims["act"].(map[string]any); act["kind"] != "agent" {
		t.Errorf("act.kind = %v, want agent", act["kind"])
	}
}

// TestAccessUnreadReason pins the sentence of a check that could not read
// the subject: the whole seconds a retry can still use the approval, and
// the sentence without a retry when less than one is left or the approval
// carries no window.
func TestAccessUnreadReason(t *testing.T) {
	t.Parallel()
	in := func(d time.Duration) *time.Time { at := time.Now().Add(d); return &at }
	for _, tc := range []struct {
		name  string
		until *time.Time
		want  string
	}{
		{"minutes left", in(5*time.Minute + 900*time.Millisecond), fmt.Sprintf(recheckUnreadText, "ref-1", "5 minutes")},
		{"one second left", in(1900 * time.Millisecond), fmt.Sprintf(recheckUnreadText, "ref-1", "1 second")},
		{"less than a second left", in(500 * time.Millisecond), fmt.Sprintf(recheckUnreadLateText, "ref-1")},
		{"the window over", in(-time.Minute), fmt.Sprintf(recheckUnreadLateText, "ref-1")},
		{"no window", nil, fmt.Sprintf(recheckUnreadLateText, "ref-1")},
	} {
		if got := accessUnreadReason(approval.Record{ID: "ref-1", GrantExpiresAt: tc.until}); got != tc.want {
			t.Errorf("%s = %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// TestSubjectUnread pins which reasons of a rebuild that missed say that the
// store did not answer. Any other one is what the store said of the session,
// its user or its device, so the caller's access changed.
func TestSubjectUnread(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{
		"": true, reasonStoreOutage: true, reasonRolesFailed: true,
		reasonRolesDiffer: false, reasonEntraDiffers: false,
		"session is no longer active": false, "user is disabled": false, "device or user revoked": false,
		"user record could not be read": false, "attestation required": false,
	} {
		if got := subjectUnread(reason); got != want {
			t.Errorf("subjectUnread(%q) = %v, want %v", reason, got, want)
		}
	}
}
