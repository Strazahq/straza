package approval

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/server/ratelimit"
	"github.com/strazahq/straza/internal/store"
)

// TestRequestAfterItsClassChanged pins a request that is still open when the
// rule goes from a hold to a ticket or back, on both databases: it does not
// fit the rule any more, so it is closed like any other outdated one, also a
// ticket that another session of the person opened, and the new request has
// the class of the rule and runs the call once it is approved. A denial or
// an approval that lands as the old one is closed is of the other class, so
// it does not answer the call either.
func TestRequestAfterItsClassChanged(t *testing.T) {
	ctx := context.Background()
	rule := ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers"}}}
	for _, driver := range []string{config.DriverSQLite, config.DriverPostgres} {
		for _, tc := range []struct {
			name, was, now, session, verdict string
		}{
			{"a hold becomes a ticket", policy.ClassHold, policy.ClassTicket, "s-1", ""},
			{"a ticket becomes a hold", policy.ClassTicket, policy.ClassHold, "s-1", ""},
			{"a ticket of another session becomes a hold", policy.ClassTicket, policy.ClassHold, "s-2", ""},
			{"a hold becomes a ticket as it is denied", policy.ClassHold, policy.ClassTicket, "s-1", "denied"},
			{"a ticket becomes a hold as it is approved", policy.ClassTicket, policy.ClassHold, "s-1", "approved"},
		} {
			t.Run(driver+"/"+tc.name, func(t *testing.T) {
				c := newCluster(t, driver, newFakeBus())
				first := rule.ask(c.nova.ID, tc.was, "sha256:k1")
				first.SessionID = tc.session
				old, err := c.a.Request(ctx, first)
				if err != nil {
					t.Fatal(err)
				}
				if tc.verdict != "" {
					c.b.st = &hookedStore{Store: c.b.st, onClose: func() {
						if _, err := c.a.Decide(ctx, old.ID, tc.verdict, c.kim.ID, "console", "", ""); err != nil {
							t.Errorf("Decide: %v", err)
						}
					}}
				}
				if err := c.b.Routable(ctx, rule.ask(c.nova.ID, tc.now, "sha256:k1")); err != nil {
					t.Errorf("Routable = %v, want nil", err)
				}
				next, err := c.b.Request(ctx, rule.ask(c.nova.ID, tc.now, "sha256:k1"))
				if err != nil || next.ID == old.ID || next.Class != tc.now {
					t.Fatalf("the call got %s, a %s, %v, want a new %s", next.ID, next.Class, err, tc.now)
				}
				if again, err := c.a.Request(ctx, rule.ask(c.nova.ID, tc.now, "sha256:k1")); err != nil || again.ID != next.ID {
					t.Errorf("the call sent again got %s, %v, want the open request %s", again.ID, err, next.ID)
				}
				state := closedEarly
				if tc.verdict != "" {
					state = tc.verdict
				}
				if recs := phases(t, c.st); recs[old.ID+"/resolution/"+state] != 1 || recs[next.ID+"/request/pending"] != 1 || len(recs) != 3 {
					t.Errorf("records = %v, want the first request %s and the new one asked", recs, state)
				}
				if _, err := c.a.Decide(ctx, next.ID, "approved", c.kim.ID, "console", "", ""); err != nil {
					t.Fatal(err)
				}
				var used Record
				var ok bool
				if tc.now == policy.ClassTicket {
					used, ok, err = c.b.ConsumeGrant(ctx, c.nova.ID, "guardrails", "r-1", "sha256:k1", "s-1", rule.spec, false)
				} else {
					used, ok, err = c.b.ConsumeHold(ctx, c.nova.ID, "s-1", "guardrails", "r-1", "sha256:k1", rule.spec, false)
				}
				if err != nil || !ok || used.ID != next.ID {
					t.Errorf("use = %s, %v, %v, want the new approval %s", used.ID, ok, err, next.ID)
				}
			})
		}
	}
}

// TestARequestSaysWhyItExpired pins what tells a request that was closed
// from one that ran out: it ended before its own time, on the record and in
// the reason of its resolution. A sponsor who came with a sync closes one as
// an edit does, because the rule then asks somebody else, and a request that
// is closed after its time ran out ran out.
func TestARequestSaysWhyItExpired(t *testing.T) {
	ctx := context.Background()
	leads, security, bare := ruleShape{spec: policy.ApproveSpec{Roles: []string{"leads"}}}, ruleShape{spec: policy.ApproveSpec{Roles: []string{"security"}}}, ruleShape{}
	for _, tc := range []struct {
		name  string
		was   ruleShape
		end   func(t *testing.T, h *harness, nova string)
		early bool
	}{
		{"the rule was edited", leads, func(t *testing.T, h *harness, nova string) {
			if _, err := h.svc.Request(ctx, security.ask(nova, policy.ClassHold, "sha256:k1")); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"the rule stayed, and the requester has a sponsor now", bare, func(t *testing.T, h *harness, nova string) {
			sponsor := "anna"
			if _, err := h.st.Users().UpdateFields(ctx, nova, store.UserFields{Sponsor: &sponsor}, nil); err != nil {
				t.Fatal(err)
			}
			if next, err := h.svc.Request(ctx, bare.ask(nova, policy.ClassHold, "sha256:k1")); err != nil || len(next.ApproverUsers) != 1 {
				t.Fatalf("the call got a request for %v, %v, want one for anna", next.ApproverUsers, err)
			}
		}, true},
		{"nobody decided in time", leads, func(t *testing.T, h *harness, _ string) {
			h.svc.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
			h.svc.sweepExpired(ctx)
		}, false},
		{"the rule was edited after the time ran out", leads, func(t *testing.T, h *harness, nova string) {
			h.svc.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
			if _, err := h.svc.Request(ctx, security.ask(nova, policy.ClassHold, "sha256:k1")); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			nova := ruleWorld(t, h, "")["nova"]
			old, err := h.svc.Request(ctx, tc.was.ask(nova, policy.ClassHold, "sha256:k1"))
			if err != nil {
				t.Fatal(err)
			}
			tc.end(t, h, nova)
			after, err := h.svc.Get(ctx, old.ID)
			if err != nil || after.State != StateExpired || after.ClosedEarly() != tc.early {
				t.Errorf("the request is %s, closed early = %v, %v, want expired and %v", after.State, after.ClosedEarly(), err, tc.early)
			}
			want := map[bool]string{true: closedEarly, false: "expired"}[tc.early]
			if recs := phases(t, h.st); recs[old.ID+"/resolution/"+want] != 1 {
				t.Errorf("records = %v, want the resolution %q", recs, want)
			}
		})
	}
}

// TestUnchangedRuleRunsItsApproval holds every shape of a rule against
// itself, for each kind of sponsor and both classes: the same call sent
// again joins its open request, and whoever Decide lets approve it gave an
// approval that runs the call.
func TestUnchangedRuleRunsItsApproval(t *testing.T) {
	ctx := context.Background()
	for _, sponsor := range []string{"anna", "", "nova", "ghost", "idle", "bot"} {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(fmt.Sprintf("sponsor %q/%s", sponsor, class), func(t *testing.T) {
				h := newHarness(t)
				ids := ruleWorld(t, h, sponsor)
				ran := 0
				for i, shape := range ruleShapes() {
					for _, by := range []string{"nova", "kim", "sam", "root", "anna", "bob"} {
						h.svc.rate = ratelimit.New()
						in := shape.ask(ids["nova"], class, fmt.Sprintf("sha256:%d-%s", i, by))
						rec, err := h.svc.Request(ctx, in)
						var un *UnroutableError
						if errors.As(err, &un) {
							continue
						}
						if err != nil {
							t.Fatal(err)
						}
						if again, err := h.svc.Request(ctx, in); err != nil || again.ID != rec.ID {
							t.Fatalf("%s: the same call got %s, %v, want the open request %s", shape.name, again.ID, err, rec.ID)
						}
						device := map[bool]string{true: "dev-1"}[by == "nova"]
						if _, err := h.svc.Decide(ctx, rec.ID, "approved", ids[by], "console", "", device); err != nil {
							continue // the rule does not ask this person
						}
						var ok bool
						if class == policy.ClassTicket {
							_, ok, err = h.svc.ConsumeGrant(ctx, ids["nova"], in.SetName, in.RuleID, in.ArgvHash, "s-1", in.Spec, in.Confirm)
						} else {
							_, ok, err = h.svc.ConsumeHold(ctx, ids["nova"], "s-1", in.SetName, in.RuleID, in.ArgvHash, in.Spec, in.Confirm)
						}
						if err != nil || !ok {
							t.Errorf("%s, approved by %s: use = %v, %v, want the call to run", shape.name, by, ok, err)
						}
						ran++
					}
				}
				if ran < 10 {
					t.Errorf("%d approvals were given, want at least 10, or the test shows nothing", ran)
				}
			})
		}
	}
}

// TestOldApprovalAfterALaterDenial pins that the newest decision on a call
// holds. An approval that a changed rule left unused does not run the call
// once the new approvers denied it, also when the rule is put back inside
// the approval's window, and the denial goes on to block the call.
func TestOldApprovalAfterALaterDenial(t *testing.T) {
	ctx := context.Background()
	leads, security := ruleShape{spec: policy.ApproveSpec{Roles: []string{"leads"}}}, ruleShape{spec: policy.ApproveSpec{Roles: []string{"security"}}}
	for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
		t.Run(class, func(t *testing.T) {
			h := newHarness(t)
			ids := ruleWorld(t, h, "")
			// SQLite compares two decisions by the millisecond.
			clock := time.Now()
			h.svc.now = func() time.Time { clock = clock.Add(10 * time.Millisecond); return clock }
			decide := func(shape ruleShape, by, verdict string) string {
				rec, err := h.svc.Request(ctx, shape.ask(ids["nova"], class, "sha256:k1"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.svc.Decide(ctx, rec.ID, verdict, ids[by], "console", "", ""); err != nil {
					t.Fatal(err)
				}
				return rec.ID
			}
			use := func() (Record, bool, error) {
				if class == policy.ClassTicket {
					return h.svc.ConsumeGrant(ctx, ids["nova"], "guardrails", "r-1", "sha256:k1", "s-1", leads.spec, false)
				}
				return h.svc.ConsumeHold(ctx, ids["nova"], "s-1", "guardrails", "r-1", "sha256:k1", leads.spec, false)
			}
			denied := func() (Record, bool, error) {
				if class == policy.ClassTicket {
					return h.svc.DeniedTicketWithinWindow(ctx, ids["nova"], "guardrails", "r-1", "sha256:k1")
				}
				return h.svc.DeniedHoldWithinWindow(ctx, ids["nova"], "s-1", "guardrails", "r-1", "sha256:k1")
			}
			decide(leads, "kim", "approved")
			no := decide(security, "sam", "denied")
			if used, ok, err := use(); ok || err != nil {
				t.Errorf("use = %s, %v, %v, want the call not to run after the denial %s", used.ID, ok, err, no)
			}
			if rec, ok, err := denied(); err != nil || !ok || rec.ID != no {
				t.Errorf("the standing denial = %s, %v, %v, want %s", rec.ID, ok, err, no)
			}
			yes := decide(leads, "kim", "approved")
			if used, ok, err := use(); err != nil || !ok || used.ID != yes {
				t.Errorf("use = %s, %v, %v, want the approval %s that followed the denial", used.ID, ok, err, yes)
			}
		})
	}
}
