package server

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// recheckRow is one change that lands while a push waits for a person, and
// what the push answers once the person approves it.
type recheckRow struct {
	name string
	door string // the one door the row is about, "" for all three
	// server puts the row on a git server of its own, which it may change.
	server bool
	// before runs before the push is sent, and change while it waits.
	// change answers what gives the access back, nil when nothing does.
	before func(t *testing.T, h *heldCall)
	change func(t *testing.T, h *heldCall) func(t *testing.T)
	// want is the refusal's sentence without its approval id, "" when the
	// push runs, and reason what recheckDeniedText also takes.
	want, reason string
	// role and rule are what the record names: the role's suffix after the
	// fixture's name, and the rule, which is hold-push for "" on a push that
	// is refused. set is the suffix of the policy set that refused it, and
	// fault says that the refusal is a fault of the server's own.
	role, rule, set string
	fault           bool
	// own says that the person who sent the push decides it, on a device of
	// theirs, and not the rig's approver.
	own bool
	// again is what the refused push answers when it is sent again while the
	// change stands, decided afresh on a new check-in.
	again sentAgain
}

// sentAgain is the answer of a refused push that is sent again: refused by
// the first decision, run on the approval the refusal left, or not sent,
// because it would wait for a new approval.
type sentAgain int

const (
	againRefused sentAgain = iota
	againRuns
	againNotSent
)

// recheckRows are the rows every door runs with the catalog's policy
// filter off. clk is the clock of the rig's subject cache, faults its
// store's faults, cls its classifier, and other a role that neither reaches
// a server nor carries a rule.
func recheckRows(clk *ghClock, faults *faultStore, cls *switchClassifier, other store.Role) []recheckRow {
	every := &store.ObjectScope{Every: true}
	// pass moves the clock past the time of every token for one test.
	pass := func(t *testing.T) {
		clk.advance(time.Hour)
		t.Cleanup(func() { clk.advance(-time.Hour) })
	}
	covers := func(id, value string) *store.ObjectScope {
		return &store.ObjectScope{Objects: []store.CoveredObject{{ID: id, Value: value}}}
	}
	deny := func(reason string) func(*testing.T, *heldCall) func(*testing.T) {
		return func(t *testing.T, h *heldCall) func(*testing.T) { return h.denyPush(t, reason) }
	}
	rules := func(edit func(h *heldCall) string) func(*testing.T, *heldCall) func(*testing.T) {
		return func(t *testing.T, h *heldCall) func(*testing.T) {
			h.publish(t, edit(h))
			return func(t *testing.T) { h.publish(t, recheckRules("hold-push", h.server, "git-approvers")) }
		}
	}
	// ask publishes the rule hold-push in the mode with the approve block,
	// where %s stands for the fixture's role. was does it before the push is
	// sent, and edit while it waits, with the rule before it as the way back.
	ask := func(t *testing.T, h *heldCall, mode, approve string) {
		h.publish(t, askRule("hold-push", fmt.Sprintf("tools: [mcp.call]\n      apps: [%s]\n      toolNames: {allow: [\"git_push\"]}", h.server), mode, h.block(approve, policy.ClassHold)))
	}
	was := func(mode, approve string) func(*testing.T, *heldCall) {
		return func(t *testing.T, h *heldCall) { ask(t, h, mode, approve) }
	}
	edit := func(mode, approve, wasMode, wasApprove string) func(*testing.T, *heldCall) func(*testing.T) {
		return func(t *testing.T, h *heldCall) func(*testing.T) {
			ask(t, h, mode, approve)
			return func(t *testing.T) { ask(t, h, wasMode, wasApprove) }
		}
	}
	// sponsor makes the user named name the sponsor of the fixture's user.
	sponsor := func(t *testing.T, h *heldCall, name string) {
		if _, err := h.r.app.store.Users().UpdateFields(context.Background(), h.user.ID, store.UserFields{Sponsor: &name}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return []recheckRow{
		{name: "nothing changed", rule: "hold-push",
			// Any read of the session's row fails, so the push runs only
			// when the check reads none.
			change: func(*testing.T, *heldCall) func(*testing.T) { faults.arm("sessions", pgDown); return nil }},
		{name: "the role removed", want: recheckChangedText,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.unassign(t, h.role)
				return func(t *testing.T) { h.assign(t, h.role, nil) }
			}},
		{name: "the role removed and assigned again", rule: "hold-push",
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.unassign(t, h.role)
				h.assign(t, h.role, nil)
				return nil
			}},
		{name: "the role replaced by another that grants the tool", role: "-spare", rule: "hold-push",
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.toSpare(t)
				return nil
			}},
		{name: "the role replaced by one that an old rule denies", want: recheckChangedText, role: "-spare", rule: "no-spare", set: "-spare",
			before: func(t *testing.T, h *heldCall) { h.splitSpare(t, denyRule("no-spare", h.server, "spare may not push")) },
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.toSpare(t); return nil }},
		{name: "the role replaced by one that another old rule holds", want: recheckChangedText, again: againNotSent,
			before: func(t *testing.T, h *heldCall) {
				h.splitSpare(t, recheckRules("hold-spare", h.server, "git-approvers"))
			},
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.toSpare(t); return nil }},
		{name: "an unrelated role added", rule: "hold-push",
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.assign(t, other, nil); return nil }},
		{name: "the window of the role ended", want: recheckChangedText,
			before: func(t *testing.T, h *heldCall) {
				h.unassign(t, h.role)
				to := clk.now().Add(30 * time.Minute)
				h.assign(t, h.role, &to)
				h.checkIn(t)
			},
			change: func(*testing.T, *heldCall) func(*testing.T) {
				clk.advance(time.Hour)
				return func(*testing.T) { clk.advance(-time.Hour) }
			}},
		{name: "the subject dropped with nothing changed", rule: "hold-push",
			change: func(_ *testing.T, h *heldCall) func(*testing.T) {
				h.r.app.subjects.drop(h.s.claims.Session)
				return nil
			}},
		{name: "the session ended, which only the store knows", want: recheckChangedText, again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.endSession(t)
				h.r.app.subjects.drop(h.s.claims.Session)
				return nil
			}},
		{name: "the user disabled, which only the store knows", want: recheckChangedText, again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				disabled := store.UserDisabled
				if _, err := h.r.app.store.Users().UpdateFields(context.Background(), h.user.ID, store.UserFields{Status: &disabled}, nil); err != nil {
					t.Fatal(err)
				}
				h.r.app.subjects.drop(h.s.claims.Session)
				return nil
			}},
		{name: "the time of the token passed", rule: "hold-push",
			change: func(t *testing.T, _ *heldCall) func(*testing.T) { pass(t); return nil }},
		{name: "the time of the token passed and the session ended", want: recheckChangedText, again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.endSession(t); pass(t); return nil }},
		{name: "the time of the token passed and the store fails", want: recheckUnreadText, again: againRuns, fault: true,
			change: func(t *testing.T, _ *heldCall) func(*testing.T) {
				pass(t)
				faults.arm("sessions", pgDown)
				return nil
			}},
		{name: "the Entra agent id changed", want: recheckChangedText, again: againRuns,
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.entraID(t, uuid.NewString()); return nil }},
		{name: "the tool dropped from the access row", want: recheckChangedText,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.bind(t, h.role, `["git_fetch"]`, every)
				return func(t *testing.T) { h.bind(t, h.role, `["*"]`, every) }
			}},
		{name: "the object dropped from the cover", want: recheckChangedText,
			before: func(t *testing.T, h *heldCall) { h.bind(t, h.role, `["*"]`, covers("101", "Strazahq/pay-api")) },
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.bind(t, h.role, `["*"]`, covers("102", "Strazahq/pay-web"))
				return func(t *testing.T) { h.bind(t, h.role, `["*"]`, covers("101", "Strazahq/pay-api")) }
			}},
		{name: "the cover narrowed to the object", rule: "hold-push",
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.bind(t, h.role, `["*"]`, covers("101", "Strazahq/pay-api"))
				return nil
			}},
		{name: "a new deny rule", want: recheckDeniedText, rule: "freeze", set: "-freeze", reason: "git pushes are frozen until Monday.",
			change: deny("git pushes are frozen until Monday")},
		{name: "a new deny rule whose reason names Straza and ends itself", want: recheckDeniedText, rule: "freeze", set: "-freeze", reason: "no pushes today!",
			change: deny("Straza: no pushes today!")},
		{name: "a new deny rule with no reason", want: recheckDeniedText, rule: "freeze", set: "-freeze", reason: "blocked by policy rule %s-freeze/freeze.",
			change: deny("")},
		{name: "the rule now asks a classifier, which passes the push", rule: "judge-push",
			change: rules(func(h *heldCall) string { return classifyRule(h.server) })},
		{name: "the rule now asks a classifier, which does not answer", want: recheckDeniedText, rule: "judge-push", fault: true,
			reason: "classifier unavailable for a classify-gated action. Denied.",
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				cls.down.Store(true)
				restore := rules(func(h *heldCall) string { return classifyRule(h.server) })(t, h)
				return func(t *testing.T) { cls.down.Store(false); restore(t) }
			}},
		{name: "the rule replaced by another that asks", want: recheckOtherText, rule: "hold-push-2", again: againNotSent,
			change: rules(func(h *heldCall) string { return recheckRules("hold-push-2", h.server, "git-approvers") })},
		{name: "the rule asks other approvers", rule: "hold-push",
			change: rules(func(h *heldCall) string { return recheckRules("hold-push", h.server, "git-approvers, other-approvers") })},
		{name: "the rule asks other approvers instead", want: recheckOtherText, rule: "hold-push", again: againNotSent,
			change: edit("approve", "roles: [other-approvers]", "approve", "roles: [git-approvers]")},
		{name: "the rule asks for a confirmation instead", rule: "hold-push",
			change: edit("confirm", "", "approve", "roles: [git-approvers]")},
		{name: "the rule asks an approver and no confirmation", own: true, want: recheckOtherText, rule: "hold-push", again: againNotSent,
			before: was("confirm", ""),
			change: edit("approve", "roles: [git-approvers]", "confirm", "")},
		{name: "the rule takes selfApproval away", own: true, want: recheckOtherText, rule: "hold-push", again: againNotSent,
			before: was("approve", "roles: [%s], selfApproval: true"),
			change: edit("approve", "roles: [%s]", "approve", "roles: [%s], selfApproval: true")},
		{name: "the rule asks a role instead of the sponsor", want: recheckOtherText, rule: "hold-push", again: againNotSent,
			before: func(t *testing.T, h *heldCall) {
				sponsor(t, h, h.r.approver.Username)
				ask(t, h, "approve", "deciders: [sponsor]")
			},
			change: edit("approve", "roles: [other-approvers]", "approve", "deciders: [sponsor]")},
		{name: "the person who approved is disabled", want: recheckGiverText, rule: "hold-push", again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) { return h.r.disable(t, h.r.approver.ID) }},
		{name: "the person who approved is disabled and enabled again", rule: "hold-push",
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.r.disable(t, h.r.approver.ID)(t); return nil }},
		{name: "the person who approved is locked", want: recheckGiverText, rule: "hold-push", again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) { return h.r.lock(t, h.r.approver.ID) }},
		{name: "the person who approved is disabled, and the rule asks for a confirmation instead", want: recheckGiverText, rule: "hold-push", again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				restore := edit("confirm", "", "approve", "roles: [git-approvers]")(t, h)
				enable := h.r.disable(t, h.r.approver.ID)
				return func(t *testing.T) { enable(t); restore(t) }
			}},
		{name: "the person who approved is disabled, and an unrelated policy is published", want: recheckGiverText, rule: "hold-push", again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				catActivate(t, h.r.app, h.name+"-unrelated", recheckSet(h.name+"-unrelated", "somebody-else", recheckRules("hold", "elsewhere", "git-approvers")))
				return h.r.disable(t, h.r.approver.ID)
			}},
		{name: "the sponsor who approved is replaced", want: recheckGiverText, rule: "hold-push", again: againNotSent,
			before: func(t *testing.T, h *heldCall) {
				sponsor(t, h, h.r.approver.Username)
				ask(t, h, "approve", "deciders: [sponsor]")
			},
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				sponsor(t, h, "kim")
				return func(t *testing.T) { sponsor(t, h, h.r.approver.Username) }
			}},
		{name: "the person who confirmed for want of a sponsor has one now", own: true, want: recheckGiverText, rule: "hold-push", again: againNotSent,
			before: was("approve", "deciders: [sponsor]"),
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				sponsor(t, h, h.r.approver.Username)
				return func(t *testing.T) { sponsor(t, h, "") }
			}},
		{name: "the rule removed", rule: "",
			change: rules(func(h *heldCall) string { return recheckRules("hold-elsewhere", "elsewhere", "git-approvers") })},
		{name: "an unrelated policy published", rule: "hold-push",
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				catActivate(t, h.r.app, h.name+"-unrelated", recheckSet(h.name+"-unrelated", "somebody-else", recheckRules("hold", "elsewhere", "git-approvers")))
				return nil
			}},
		{name: "the server removed", server: true, want: recheckChangedText,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				if _, err := h.r.app.manager.Remove(context.Background(), h.server); err != nil {
					t.Fatal(err)
				}
				// A publish drops the access rows of a server it removes.
				h.r.loadAccess(t)
				return nil
			}},
		{name: "the store fails while the subject is read again", want: recheckUnreadText, again: againRuns, fault: true,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.r.app.subjects.drop(h.s.claims.Session)
				faults.arm("sessions", pgDown)
				return nil
			}},
		{name: "the repo made again under another id", door: "/v1/grants", want: recheckChangedText, again: againRuns,
			before: func(_ *testing.T, h *heldCall) { h.repo = "Strazahq/site" },
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.relist(t, h.repo, "903"); return nil }},
		{name: "the repo made again under another id, on a role of every repo", door: "/mcp", rule: "hold-push",
			before: func(_ *testing.T, h *heldCall) { h.repo = "Strazahq/site" },
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.relist(t, h.repo, "904"); return nil }},
		{name: "the address of the git server changed", door: "/v1/grants", server: true, want: recheckChangedText, again: againRuns,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.reinstall(t, func(doc string) string { return strings.Replace(doc, "url: https://", "url: https://new-", 1) })
				return nil
			}},
		{name: "the push of the git server mapped to another tool", door: "/v1/grants", server: true, want: recheckChangedText, again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.reinstall(t, func(doc string) string { return strings.Replace(doc, "push: git_push}", "push: git_fetch}", 1) })
				return nil
			}},
	}
}

// withinRe reads the time an approval can still be used out of
// recheckUnreadText.
var withinRe = regexp.MustCompile(`send the same call again within (\d+) seconds\. If`)

// sentence answers the row's refusal for the approval id, with the denying
// reason or the time left that got, the answer, names.
func (tc recheckRow) sentence(t *testing.T, h *heldCall, id, got string) string {
	t.Helper()
	switch tc.want {
	case recheckDeniedText:
		reason := tc.reason
		if strings.Contains(reason, "%s") {
			reason = fmt.Sprintf(reason, h.name)
		}
		return fmt.Sprintf(tc.want, id, reason)
	case recheckUnreadText:
		m := withinRe.FindStringSubmatch(got)
		if m == nil {
			return fmt.Sprintf(tc.want, id, "60 seconds")
		}
		if n, _ := strconv.Atoi(m[1]); n < 1 || n > 60 {
			t.Errorf("the refusal gives the approval %d seconds, want 1 to 60", n)
		}
		return fmt.Sprintf(tc.want, id, m[1]+" seconds")
	}
	return fmt.Sprintf(tc.want, id)
}

// run sends the row's push at door, lands the change while it waits, has it
// approved and checks the answer, the one record, the approval and what
// reached the server.
func (tc recheckRow) run(t *testing.T, h *heldCall, door recheckDoor, faults *faultStore) {
	t.Helper()
	r := h.r
	defer faults.disarm()
	if tc.before != nil {
		tc.before(t, h)
	}
	up := r.upstreams[h.server]
	ran := up.calls()
	id, answer := h.sendHeld(t, door)
	restore := tc.change(t, h)
	counted := failClosedCounter(t, r.app, "gateway")
	h.decideAs(t, id, r.approver.ID, tc.own)
	got := <-answer
	faults.disarm()
	if n := failClosedCounter(t, r.app, "gateway") - counted; (n != 0) != tc.fault {
		t.Errorf("the check counted %v faults of the server, want one = %v", n, tc.fault)
	}
	recs := h.pushRecords(t)
	if len(recs) != 1 {
		t.Fatalf("%d records, want one: %v", len(recs), recs)
	}
	d := recs[0]
	if d["user"] != h.user.ID || d["session"] != h.s.claims.Session || d["event"] != door.event || d["app"] != h.server || d["toolName"] != "git_push" {
		t.Errorf("record = %s, want the %s of git_push on %s by %s", recordText(d), door.event, h.server, h.user.ID)
	}
	used := r.approvalRow(t, id)
	if tc.want == "" {
		if !got.ran || used.ConsumedAt == nil {
			t.Fatalf("answer = %+v, approval used at %v, want the push to run on the approval", got, used.ConsumedAt)
		}
		if d["effect"] != "allow" || d["role"] != h.name+tc.role || d["ruleId"] != tc.rule {
			t.Errorf("record = %s, want the allow of rule %q through the role %s", recordText(d), tc.rule, h.name+tc.role)
		}
		return
	}
	want, status := tc.sentence(t, h, id, got.text), 200
	if door.event == "grant" {
		status = 403
	}
	if got.ran || got.status != status || got.text != want {
		t.Fatalf("answer = %+v\nwant %d %q", got, status, want)
	}
	rule := cmp.Or(tc.rule, "hold-push")
	if d["effect"] != "deny" || d["reason"] != want || d["ruleId"] != rule || d["setName"] != h.name+tc.set || d["role"] != h.name+tc.role || d["grant"] != nil {
		t.Errorf("record = %s\nwant the deny under %s of %s for the role %s with the reason %q", recordText(d), rule, h.name+tc.set, h.name+tc.role, want)
	}
	if now := r.app.snapshots.Current().ID; tc.rule != "" && d["snapshot"] != now {
		t.Errorf("record = %s, want the snapshot that holds the rule, %s", recordText(d), now)
	}
	if used.State != "approved" || used.ConsumedAt != nil || used.RuleID != "hold-push" || used.SetName != h.name {
		t.Errorf("approval = %s of %s/%s used at %v, want an approved one of %s/hold-push that is unused", used.State, used.SetName, used.RuleID, used.ConsumedAt, h.name)
	}
	if n := up.calls() - ran; n != 0 {
		t.Errorf("the refused push sent %d calls to the server", n)
	}
	tc.sendAgain(t, h, door, id, restore)
}

// sendAgain sends a refused push again inside the approval's window. While
// the change stands, the push is decided afresh and answers as tc.again
// says. Once restore gave the access back it runs on the approval the
// refusal left. None of them opens a new request.
func (tc recheckRow) sendAgain(t *testing.T, h *heldCall, door recheckDoor, id string, restore func(*testing.T)) {
	t.Helper()
	if tc.again != againNotSent {
		h.checkIn(t)
		got := door.send(t, h)
		if got.ran != (tc.again == againRuns) || strings.Contains(got.text, "was granted") {
			t.Errorf("sent again, the push answered %+v, want a fresh decision that lets it run = %v", got, tc.again == againRuns)
		}
	}
	if restore != nil {
		restore(t)
		h.checkIn(t)
		if got := door.send(t, h); !got.ran {
			t.Errorf("with the access back, the push answered %+v, want it to run on the approval %s", got, id)
		}
	}
	if n := h.r.approvalsOf(t, h.s); n != 1 {
		t.Errorf("the push opened %d approvals, want the one", n)
	}
	if used := h.r.approvalRow(t, id).ConsumedAt != nil; used != (tc.again == againRuns || restore != nil) {
		t.Errorf("the approval %s is used = %v after the push was sent again", id, used)
	}
}

// TestHeldCallChecksAccessAgain pins the check of access a held call passes
// once a person approves it, on /mcp, on a server's own endpoint and on the
// git grant route: a call whose access or policy changed while it waited is
// refused with one deny record, sends nothing and leaves its approval
// unused, and a call that is still allowed runs under the role and the rule
// that allow it now.
func TestHeldCallChecksAccessAgain(t *testing.T) {
	t.Parallel()
	clk, faults, cls := &ghClock{}, &faultStore{}, &switchClassifier{}
	r := newGrantRig(t, grantRigOpts{wrap: faultWrap(faults), pre: func(a *App) { a.subjects.now, a.classifier = clk.now, cls }})
	other, err := r.app.store.Roles().GetByName(context.Background(), "other")
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range recheckRows(clk, faults, cls, other) {
		for j, door := range recheckDoors {
			if tc.door != "" && tc.door != door.name {
				continue
			}
			t.Run(tc.name+" on "+door.name, func(t *testing.T) {
				name, server, host := fmt.Sprintf("held-%d-%d", i, j), "ghapp", "https://github.com"
				if tc.server {
					server = fmt.Sprintf("git%d%d", i, j)
					host = "https://" + server + ".example.com"
					r.installGitServer(t, server, host, "{fetch: git_fetch, push: git_push}")
				}
				tc.run(t, newHeldCall(t, r, name, server, host), door, faults)
			})
		}
	}
}

// TestHeldCallUnderThePolicyFilter pins the check with the catalog's policy
// filter on, the default, which hides a tool that the policy denies. A newer
// policy that denies the held call answers its reason all the same. A deny
// under the policy the call was held by, a role that is gone and a tool that
// is hidden while the policy allows the call read as a changed access. A
// rule that went leaves the tool open.
func TestHeldCallUnderThePolicyFilter(t *testing.T) {
	t.Parallel()
	faults := &faultStore{}
	r := newGrantRig(t, grantRigOpts{wrap: faultWrap(faults), filter: true})
	for i, tc := range []recheckRow{
		{name: "nothing changed", rule: "hold-push", change: func(*testing.T, *heldCall) func(*testing.T) { return nil }},
		{name: "a new deny rule", want: recheckDeniedText, rule: "freeze", set: "-freeze", reason: "git pushes are frozen.",
			change: func(t *testing.T, h *heldCall) func(*testing.T) { return h.denyPush(t, "git pushes are frozen") }},
		{name: "a new deny rule with no reason", want: recheckDeniedText, rule: "freeze", set: "-freeze", reason: "blocked by policy rule %s-freeze/freeze.",
			change: func(t *testing.T, h *heldCall) func(*testing.T) { return h.denyPush(t, "") }},
		{name: "a new deny rule after the role was removed", want: recheckChangedText,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				allow := h.denyPush(t, "git pushes are frozen")
				h.unassign(t, h.role)
				return func(t *testing.T) { allow(t); h.assign(t, h.role, nil) }
			}},
		{name: "the role replaced by one that an old rule denies", want: recheckChangedText, role: "-spare", rule: "no-spare", set: "-spare",
			before: func(t *testing.T, h *heldCall) { h.splitSpare(t, denyRule("no-spare", h.server, "spare may not push")) },
			change: func(t *testing.T, h *heldCall) func(*testing.T) { h.toSpare(t); return nil }},
		{name: "the tool hidden under a newer policy that allows the call", want: recheckChangedText,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				catActivate(t, h.r.app, h.name+"-unrelated", recheckSet(h.name+"-unrelated", "somebody-else", recheckRules("hold", "elsewhere", "git-approvers")))
				h.hidePush(t, true)
				return func(t *testing.T) { h.hidePush(t, false) }
			}},
		{name: "the rule replaced by another that asks", want: recheckOtherText, rule: "hold-push-2", again: againNotSent,
			change: func(t *testing.T, h *heldCall) func(*testing.T) {
				h.publish(t, recheckRules("hold-push-2", h.server, "git-approvers"))
				return func(t *testing.T) { h.publish(t, recheckRules("hold-push", h.server, "git-approvers")) }
			}},
		{name: "the rule removed", rule: "", change: func(t *testing.T, h *heldCall) func(*testing.T) {
			h.publish(t, recheckRules("hold-elsewhere", "elsewhere", "git-approvers"))
			return nil
		}},
	} {
		for j, door := range recheckDoors {
			t.Run(tc.name+" on "+door.name, func(t *testing.T) {
				tc.run(t, newHeldCall(t, r, fmt.Sprintf("filt-%d-%d", i, j), "ghapp", "https://github.com"), door, faults)
			})
		}
	}
}

// TestHeldCallMeetsARoleChange pins the race of an approval and the removal
// of the role: each of 50 held calls either runs on its approval or is
// refused with the sentence of a changed access and an approval left
// unused, and leaves one record that says which.
func TestHeldCallMeetsARoleChange(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{})
	ran := 0
	for i := range 50 {
		door := recheckDoors[i%len(recheckDoors)]
		h := newHeldCall(t, r, fmt.Sprintf("race-%d", i), "ghapp", "https://github.com")
		sent := r.up.calls()
		id, answer := h.sendHeld(t, door)
		start, removed := make(chan struct{}), make(chan struct{})
		lead := time.Duration(i%10-3) * 3 * time.Millisecond
		go func() {
			defer close(removed)
			<-start
			time.Sleep(lead)
			h.unassign(t, h.role)
		}()
		close(start)
		time.Sleep(-lead)
		gone := false
		select {
		case <-removed:
			gone = true
		default:
		}
		r.decide(t, id, "approved")
		got := <-answer
		<-removed
		if gone && got.ran {
			t.Errorf("run %d ran, and the role was gone before the approval", i)
		}
		used, recs := r.approvalRow(t, id).ConsumedAt != nil, h.pushRecords(t)
		if len(recs) != 1 {
			t.Fatalf("run %d left %d records, want one: %v", i, len(recs), recs)
		}
		effect, reason := "allow", ""
		if !got.ran {
			effect, reason = "deny", fmt.Sprintf(recheckChangedText, id)
			if n := r.up.calls() - sent; n != 0 {
				t.Errorf("run %d was refused and sent %d calls to the server", i, n)
			}
		} else {
			ran++
		}
		if got.text != reason || used != got.ran || recs[0]["effect"] != effect || (reason != "" && recs[0]["reason"] != reason) {
			t.Errorf("run %d answered %+v with the approval used = %v and the record %s", i, got, used, recordText(recs[0]))
		}
	}
	t.Logf("%d of 50 held calls ran before the role change", ran)
}
