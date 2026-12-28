package server

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// disable turns the account of the user id off in the store, and answers
// what turns it on again, which the end of the test does too.
func (r *grantRig) disable(t *testing.T, id string) func(*testing.T) {
	t.Helper()
	set := func(t *testing.T, status string) {
		t.Helper()
		if _, err := r.app.store.Users().UpdateFields(context.Background(), id, store.UserFields{Status: &status}, nil); err != nil {
			t.Fatal(err)
		}
	}
	set(t, store.UserDisabled)
	t.Cleanup(func() { set(t, store.UserActive) })
	return func(t *testing.T) { set(t, store.UserActive) }
}

// lock locks the user id as the lock route does, which leaves the status of
// the account alone, and answers what lifts the lock, which the end of the
// test does too.
func (r *grantRig) lock(t *testing.T, id string) func(*testing.T) {
	t.Helper()
	r.app.userRevokedCtx(context.Background(), id, "a stolen phone", store.RevocationOriginAdmin)
	t.Cleanup(func() { r.app.denylist.allowUser(id) })
	return func(*testing.T) { r.app.denylist.allowUser(id) }
}

// personRig is one test of a person who changes after the call of h asked:
// ann, who is asked first, and ben, whom only the change brings in.
type personRig struct {
	h        *heldCall
	ann, ben store.User
}

// sponsor names name the sponsor of the person who asks.
func (p *personRig) sponsor(t *testing.T, name string) {
	t.Helper()
	if _, err := p.h.r.app.store.Users().UpdateFields(context.Background(), p.h.user.ID, store.UserFields{Sponsor: &name}, nil); err != nil {
		t.Fatal(err)
	}
}

// personChange is a change of a person under a rule that stays as it is.
type personChange struct {
	name string
	// approve is the approve block of the rule, and by who approves the new
	// request the change leads to: ann, ben or the person who asks. "" says
	// that nobody can, so the call is refused with refused in its answer and
	// opens none.
	approve, by, refused string
	// change makes the change and answers what takes it back.
	change func(t *testing.T, p *personRig) func(*testing.T)
}

// byRole and bySponsor are the approve blocks of the changes: ann holds
// git-approvers, or she is the sponsor of the person who asks.
const byRole, bySponsor = "roles: [git-approvers]", "deciders: [sponsor]"

// sponsorChanges are the changes of a sponsor: another one, none, and the
// one who was asked without an account that can decide.
func sponsorChanges() []personChange {
	to := func(name func(p *personRig) string) func(t *testing.T, p *personRig) func(*testing.T) {
		return func(t *testing.T, p *personRig) func(*testing.T) {
			p.sponsor(t, name(p))
			return func(t *testing.T) { p.sponsor(t, p.ann.Username) }
		}
	}
	return []personChange{
		{"the sponsor replaced", bySponsor, "ben", "", to(func(p *personRig) string { return p.ben.Username })},
		{"the sponsor removed", bySponsor, "own", "", to(func(*personRig) string { return "" })},
		{"the sponsor replaced by somebody unknown", bySponsor, "", "left-the-company", to(func(*personRig) string { return "left-the-company" })},
		{"the sponsor disabled", bySponsor, "", "is not an active user", func(t *testing.T, p *personRig) func(*testing.T) { return p.h.r.disable(t, p.ann.ID) }},
		{"the sponsor locked", bySponsor, "", "is locked", func(t *testing.T, p *personRig) func(*testing.T) { return p.h.r.lock(t, p.ann.ID) }},
	}
}

// eachPersonChange runs f for every change on every lane, with a hold and
// with a ticket, on both databases.
func eachPersonChange(t *testing.T, changes []personChange, f func(t *testing.T, tc personChange, lane useLane, class string, p *personRig)) {
	ctx := context.Background()
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			t.Parallel()
			opts := grantRigOpts{pre: func(a *App) { a.cfg.Approval.GatewayHoldSeconds = 1 }}
			if driver == "postgres" {
				opts.postgres = freshPostgresDSN(t)
			}
			r := newGrantRig(t, opts)
			for i, tc := range changes {
				for j, lane := range useLanes() {
					for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
						t.Run(tc.name+" on "+lane.name+" with a "+class, func(t *testing.T) {
							t.Parallel()
							name := fmt.Sprintf("person-%d-%d-%s", i, j, class)
							p := &personRig{h: newHeldCall(t, r, name, "ghapp", "https://github.com")}
							for _, who := range []*store.User{&p.ann, &p.ben} {
								var err error
								if *who, err = r.app.store.Users().Create(ctx, store.User{Username: name + map[bool]string{true: "-ann", false: "-ben"}[who == &p.ann]}); err != nil {
									t.Fatal(err)
								}
								grantRole(t, r.app, who.ID, "git-approvers")
							}
							if tc.approve == bySponsor {
								p.sponsor(t, p.ann.Username)
							}
							p.h.publish(t, lane.rules(p.h, "approve", p.h.block(tc.approve, class)))
							p.h.opens(t, lane)
							f(t, tc, lane, class, p)
						})
					}
				}
			}
		})
	}
}

// decideNext approves the request id as the one the change leads to.
func (tc personChange) decideNext(t *testing.T, p *personRig, id string) {
	t.Helper()
	p.h.decideAs(t, id, map[string]string{"ann": p.ann.ID, "ben": p.ben.ID}[tc.by], tc.by == "own")
}

// TestApprovalMeetsAChangedPerson pins the use of an approval on every lane
// after the person who gave it was disabled, locked or replaced as the
// sponsor, with nothing edited in the rule. It stays unused with no record
// of a use, and the call asks again. Once the change is taken back the
// approval runs the call.
func TestApprovalMeetsAChangedPerson(t *testing.T) {
	t.Parallel()
	changes := append(sponsorChanges(),
		personChange{"the approver disabled", byRole, "ben", "", func(t *testing.T, p *personRig) func(*testing.T) { return p.h.r.disable(t, p.ann.ID) }},
		personChange{"the approver locked", byRole, "ben", "", func(t *testing.T, p *personRig) func(*testing.T) { return p.h.r.lock(t, p.ann.ID) }},
	)
	eachPersonChange(t, changes, func(t *testing.T, tc personChange, lane useLane, class string, p *personRig) {
		h := p.h
		old := h.requests(t)[0]
		h.decideAs(t, old.ID, p.ann.ID, false)
		back := tc.change(t, p)
		before := h.sessionRecords(t, lane.audit)
		got := lane.send(t, h)
		if got.ran || !strings.Contains(got.text, tc.refused) {
			t.Fatalf("the call answered %+v, want it not to run and to say %q", got, tc.refused)
		}
		wantRecords := 1
		if class == policy.ClassHold && !lane.open && tc.by != "" {
			wantRecords = 0 // the open hold of a git grant, which its last request records
		}
		if n := h.sessionRecords(t, lane.audit) - before; n != wantRecords {
			t.Errorf("the call left %d records, want %d", n, wantRecords)
		}
		rows := h.requests(t)
		if rows[0].State != "approved" || rows[0].ConsumedAt != nil || h.r.approvalPhases(t, old.ID)["consumed approved"] != 0 {
			t.Errorf("the approval is %s used at %v, want it left unused", rows[0].State, rows[0].ConsumedAt)
		}
		used := 0
		if tc.by == "" {
			if len(rows) != 1 {
				t.Fatalf("requests = %+v, want no new one", rows)
			}
			back(t)
		} else {
			if len(rows) != 2 || rows[1].State != "pending" {
				t.Fatalf("requests = %+v, want a new one", rows)
			}
			tc.decideNext(t, p, rows[1].ID)
			used = 1
		}
		if got := lane.send(t, h); !got.ran {
			t.Fatalf("the call answered %+v, want it to run", got)
		}
		if rows = h.requests(t); rows[used].ConsumedAt == nil {
			t.Errorf("requests = %+v, want the call to have run on the approval %s", rows, rows[used].ID)
		}
		if used == 1 {
			back(t)
			if got := lane.send(t, h); !got.ran || h.requests(t)[0].ConsumedAt == nil {
				t.Errorf("with the change taken back the call answered %+v, want it to run on the first approval", got)
			}
		}
	})
}

// TestOpenRequestMeetsAReplacedSponsor pins an open request on every lane
// after the person who asks got another sponsor, or the sponsor's account was
// disabled or locked. The same call closes it, with one record, and asks whom the rule
// asks now, and the former sponsor decides it no more. When nobody can decide
// for the sponsor of now, the call is refused and leaves the request, which
// goes on once the sponsor of before is back.
func TestOpenRequestMeetsAReplacedSponsor(t *testing.T) {
	t.Parallel()
	eachPersonChange(t, sponsorChanges(), func(t *testing.T, tc personChange, lane useLane, _ string, p *personRig) {
		h := p.h
		old := h.requests(t)[0]
		back := tc.change(t, p)
		if got := lane.send(t, h); got.ran || !strings.Contains(got.text, tc.refused) {
			t.Fatalf("the second call answered %+v, want it not to run and to say %q", got, tc.refused)
		}
		rows := h.requests(t)
		if tc.by == "" {
			back(t)
			if got := lane.send(t, h); got.ran || len(h.requests(t)) != 1 {
				t.Fatalf("with the sponsor put back the call answered %+v, want it on the first request", got)
			}
			h.decideAs(t, old.ID, p.ann.ID, false)
		} else {
			if len(rows) != 2 || rows[0].State != "expired" || rows[1].State != "pending" {
				t.Fatalf("requests = %+v, want the first one closed and a new one open", rows)
			}
			if got := h.r.approvalPhases(t, old.ID); fmt.Sprint(got) != fmt.Sprint(map[string]int{"request pending": 1, "resolution expired, the rule or its deciders changed": 1}) {
				t.Errorf("the closed request has the records %v", got)
			}
			for _, id := range []string{old.ID, rows[1].ID} {
				if _, err := h.r.app.approval.Decide(context.Background(), id, "approved", p.ann.ID, "console", "", ""); err == nil {
					t.Errorf("the former sponsor approved the request %s", id)
				}
			}
			tc.decideNext(t, p, rows[1].ID)
		}
		if got := lane.send(t, h); !got.ran {
			t.Errorf("after the approval the call answered %+v, want it to run", got)
		}
	})
}
