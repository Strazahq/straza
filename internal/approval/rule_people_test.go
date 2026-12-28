package approval

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// useCall uses the approval of nova's call sha256:k1 on s under the rule
// now, as a retry of a hold or as a ticket.
func (c *cluster) useCall(s *Service, class string, now ruleShape) (Record, bool, error) {
	ctx := context.Background()
	if class == policy.ClassTicket {
		return s.ConsumeGrant(ctx, c.nova.ID, "guardrails", "r-1", "sha256:k1", "s-1", now.spec, now.confirm)
	}
	return s.ConsumeHold(ctx, c.nova.ID, "s-1", "guardrails", "r-1", "sha256:k1", now.spec, now.confirm)
}

// set updates the fields of the user id.
func (c *cluster) set(t *testing.T, id string, fields store.UserFields) {
	t.Helper()
	if _, err := c.st.Users().UpdateFields(context.Background(), id, fields, nil); err != nil {
		t.Fatal(err)
	}
}

// eachPeopleCase runs f on both databases with a hold and with a ticket, on
// two replicas of its own. anna is a person who holds no role.
func eachPeopleCase(t *testing.T, name string, f func(t *testing.T, c *cluster, class string, anna store.User)) {
	for _, driver := range []string{config.DriverSQLite, config.DriverPostgres} {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(driver+"/"+class+"/"+name, func(t *testing.T) {
				c := newCluster(t, driver, newFakeBus())
				anna, err := c.st.Users().Create(context.Background(), store.User{Username: "anna", Email: "anna@x.io"})
				if err != nil {
					t.Fatal(err)
				}
				f(t, c, class, anna)
			})
		}
	}
}

// TestALockedPersonsApprovalIsNotUsed pins that an approval ends with the
// account of the person who gave it, whatever the rule did. It stays unused
// with no record while the account is disabled, locked or gone, the same
// call opens a new request, and it runs the call again once the account is
// back.
func TestALockedPersonsApprovalIsNotUsed(t *testing.T) {
	ctx := context.Background()
	disabled, active := store.UserDisabled, store.UserActive
	role, sponsor, confirm := ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers"}}}, ruleShape{}, ruleShape{confirm: true}
	disable := func(t *testing.T, c *cluster, id string) func() {
		c.set(t, id, store.UserFields{Status: &disabled})
		return func() { c.set(t, id, store.UserFields{Status: &active}) }
	}
	lock := func(_ *testing.T, c *cluster, id string) func() {
		locked := true
		c.b.UserBlocked = func(user string) bool { return locked && user == id }
		return func() { locked = false }
	}
	remove := func(t *testing.T, c *cluster, id string) func() {
		if _, err := c.st.Users().SoftDelete(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	for _, tc := range []struct {
		name     string
		was, now ruleShape
		by       string // kim holds the role, anna is the sponsor, nova asks
		end      func(t *testing.T, c *cluster, id string) (back func())
	}{
		{"the approver disabled", role, role, "kim", disable},
		{"the approver locked", role, role, "kim", lock},
		{"the approver deleted", role, role, "kim", remove},
		{"the approver disabled, and the rule asks one more role", role, ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers", "leads"}}}, "kim", disable},
		{"the approver disabled, and the rule asks the requester now", role, confirm, "kim", disable},
		{"the sponsor disabled, and the rule asks a role too", sponsor, ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers"}, Deciders: []string{policy.DeciderSponsor}}}, "anna", disable},
		{"the requester who confirmed locked", confirm, confirm, "nova", lock},
	} {
		eachPeopleCase(t, tc.name, func(t *testing.T, c *cluster, class string, anna store.User) {
			c.set(t, c.nova.ID, store.UserFields{Sponsor: &anna.Username})
			by := map[string]string{"kim": c.kim.ID, "anna": anna.ID, "nova": c.nova.ID}[tc.by]
			old, err := c.a.Request(ctx, tc.was.ask(c.nova.ID, class, "sha256:k1"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.a.Decide(ctx, old.ID, "approved", by, "phone", "", "dev-1"); err != nil {
				t.Fatal(err)
			}
			back := tc.end(t, c, by)
			if used, ok, err := c.useCall(c.b, class, tc.now); ok || err != nil {
				t.Fatalf("use = %s, %v, %v, want the approval left unused", used.ID, ok, err)
			}
			next, err := c.b.Request(ctx, tc.now.ask(c.nova.ID, class, "sha256:k1"))
			if err != nil || next.ID == old.ID || next.State != StatePending {
				t.Fatalf("the call got %s, %s, %v, want a new request", next.ID, next.State, err)
			}
			recs := phases(t, c.st)
			if recs[old.ID+"/consumed/approved"] != 0 || recs[next.ID+"/request/pending"] != 1 {
				t.Errorf("records = %v, want no use of the approval and one new request", recs)
			}
			if back == nil {
				return
			}
			back()
			if used, ok, err := c.useCall(c.b, class, tc.now); err != nil || !ok || used.ID != old.ID {
				t.Errorf("with the account back, use = %s, %v, %v, want the approval %s", used.ID, ok, err, old.ID)
			}
		})
	}
}

// TestNoApprovalCountsForNoRule pins the empty record, which a call that
// needed no approval has when its rule begins to ask: nobody decided it, so
// it counts for no rule, also not for one that asks the caller alone.
func TestNoApprovalCountsForNoRule(t *testing.T) {
	eachPeopleCase(t, "no approval", func(t *testing.T, c *cluster, class string, _ store.User) {
		for name, now := range map[string]ruleShape{
			"a role":           {spec: policy.ApproveSpec{Class: class, Roles: []string{"sec-approvers"}}},
			"the sponsor":      {spec: policy.ApproveSpec{Class: class}},
			"the caller":       {spec: policy.ApproveSpec{Class: class}, confirm: true},
			"the caller's own": {spec: policy.ApproveSpec{Class: class, SelfApproval: true}},
		} {
			if counts, err := c.a.Counts(context.Background(), Record{}, now.spec, now.confirm); counts || err != nil {
				t.Errorf("a rule that asks %s counts no approval as one: %v %v", name, counts, err)
			}
		}
	})
}

// TestAReplacedSponsorDecidesNoMore pins a request and an approval that
// name the requester's sponsor after the requester got another one, or
// none. The next call closes the open request and asks who the rule asks
// now, and what the former sponsor approved stays unused. A new sponsor who
// cannot decide refuses the call and closes nothing, and a sponsor who is
// put back goes on as before.
func TestAReplacedSponsorDecidesNoMore(t *testing.T) {
	ctx := context.Background()
	asks := []ruleShape{
		{"nothing named, which asks the sponsor", policy.ApproveSpec{}, false},
		{"the sponsor", policy.ApproveSpec{Deciders: []string{policy.DeciderSponsor}}, false},
	}
	for _, rule := range asks {
		for _, tc := range []struct {
			name, to string
			// unroutable says that nobody can decide for the new sponsor, and
			// next is who decides the new request.
			unroutable bool
			next       string
		}{
			{"replaced", "bert", false, "bert"},
			{"replaced by somebody Straza does not know", "ghost", true, ""},
			{"replaced by somebody whose account is disabled", "idle", true, ""},
			{"removed", "", false, "nova"},
		} {
			for _, approved := range []bool{false, true} {
				name := map[bool]string{false: "an open request, ", true: "an approval, "}[approved] + rule.name + ", " + tc.name
				eachPeopleCase(t, name, func(t *testing.T, c *cluster, class string, anna store.User) {
					ids := map[string]string{"nova": c.nova.ID}
					for _, u := range []store.User{{Username: "bert"}, {Username: "idle", Status: store.UserDisabled}} {
						u.Email = u.Username + "@x.io"
						row, err := c.st.Users().Create(ctx, u)
						if err != nil {
							t.Fatal(err)
						}
						ids[u.Username] = row.ID
					}
					c.set(t, c.nova.ID, store.UserFields{Sponsor: &anna.Username})
					ask := rule.ask(c.nova.ID, class, "sha256:k1")
					old, err := c.a.Request(ctx, ask)
					if err != nil || len(old.ApproverUsers) != 1 {
						t.Fatalf("the request asks %v, %v, want anna", old.ApproverUsers, err)
					}
					if approved {
						if _, err := c.a.Decide(ctx, old.ID, "approved", anna.ID, "console", "", ""); err != nil {
							t.Fatal(err)
						}
					}
					c.set(t, c.nova.ID, store.UserFields{Sponsor: &tc.to})
					if used, ok, err := c.useCall(c.b, class, rule); ok || err != nil {
						t.Fatalf("use = %s, %v, %v, want nothing to use", used.ID, ok, err)
					}
					next, err := c.b.Request(ctx, ask)
					left := map[bool]State{false: StatePending, true: StateApproved}[approved]
					if tc.unroutable {
						var un *UnroutableError
						if !errors.As(err, &un) {
							t.Fatalf("the call got %s, %v, want a refusal that nobody can decide", next.ID, err)
						}
					} else {
						if err != nil || next.ID == old.ID || next.State != StatePending {
							t.Fatalf("the call got %s, %s, %v, want a new request", next.ID, next.State, err)
						}
						if !approved {
							left = StateExpired
						}
						if _, err := c.a.Decide(ctx, next.ID, "approved", ids[tc.next], "phone", "", "dev-1"); err != nil {
							t.Fatalf("%s decides the new request: %v", tc.next, err)
						}
						if used, ok, err := c.useCall(c.b, class, rule); err != nil || !ok || used.ID != next.ID {
							t.Errorf("use = %s, %v, %v, want the new approval %s", used.ID, ok, err, next.ID)
						}
					}
					if after, err := c.a.Get(ctx, old.ID); err != nil || after.State != left || after.ConsumedAt != nil {
						t.Errorf("anna's request is %s used at %v, %v, want %s and unused", after.State, after.ConsumedAt, err, left)
					}
					if recs := phases(t, c.st); left == StateExpired && recs[old.ID+"/resolution/"+closedEarly] != 1 {
						t.Errorf("records = %v, want the one close of anna's request", recs)
					}
					if !tc.unroutable {
						return
					}
					c.set(t, c.nova.ID, store.UserFields{Sponsor: &anna.Username})
					if approved {
						if used, ok, err := c.useCall(c.b, class, rule); err != nil || !ok || used.ID != old.ID {
							t.Errorf("with anna put back, use = %s, %v, %v, want her approval %s", used.ID, ok, err, old.ID)
						}
					} else if again, err := c.b.Request(ctx, ask); err != nil || again.ID != old.ID {
						t.Errorf("with anna put back, the call got %s, %v, want her request %s", again.ID, err, old.ID)
					}
				})
			}
		}
	}
}

// TestARoleHoldersApprovalOutlivesTheSponsor pins an approval under a rule of
// a role and the sponsor. What a role holder approved runs the call after the
// requester got another sponsor and the holder's role ran out, because the
// sponsor had no part in it. What the sponsor approved does not, also when
// the sponsor has another username by then and somebody else has the old one.
// A rule that no longer asks the sponsor needs a holder of its role now.
func TestARoleHoldersApprovalOutlivesTheSponsor(t *testing.T) {
	ctx := context.Background()
	rule := ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers"}, Deciders: []string{policy.DeciderSponsor}}}
	narrowed := ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers"}}}
	for _, tc := range []struct {
		name, by string
		now      ruleShape
		// renamed says that anna got another username and a new person her
		// old one, change that the sponsor is replaced, and end that the
		// role ran out.
		renamed, change, end bool
		counts               bool
	}{
		{"the role ran out", "kim", rule, false, false, true, true},
		{"the sponsor was replaced", "kim", rule, false, true, false, true},
		{"the sponsor was replaced and the role ran out", "kim", rule, false, true, true, true},
		{"the sponsor was renamed and replaced and the role ran out", "kim", rule, true, true, true, true},
		{"the rule drops the sponsor", "kim", narrowed, false, false, false, true},
		{"the rule drops the sponsor and the role ran out", "kim", narrowed, false, false, true, false},
		{"the sponsor gave it and was replaced", "anna", rule, false, true, false, false},
		{"the sponsor gave it and was renamed", "anna", rule, true, false, false, true},
		{"the sponsor gave it and was renamed and replaced", "anna", rule, true, true, false, false},
		{"the sponsor gave it and was renamed, and the rule drops the sponsor", "anna", narrowed, true, false, false, false},
	} {
		eachPeopleCase(t, tc.name, func(t *testing.T, c *cluster, class string, anna store.User) {
			if _, err := c.st.Users().Create(ctx, store.User{Username: "bert", Email: "bert@x.io"}); err != nil {
				t.Fatal(err)
			}
			c.set(t, c.nova.ID, store.UserFields{Sponsor: &anna.Username})
			old, err := c.a.Request(ctx, rule.ask(c.nova.ID, class, "sha256:k1"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.a.Decide(ctx, old.ID, "approved", map[string]string{"kim": c.kim.ID, "anna": anna.ID}[tc.by], "console", "", ""); err != nil {
				t.Fatal(err)
			}
			if tc.renamed {
				if _, _, err := c.st.Users().Rename(ctx, anna.ID, "anna-new"); err != nil {
					t.Fatal(err)
				}
				if _, err := c.st.Users().Create(ctx, store.User{Username: "anna", Email: "anna2@x.io"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.change {
				bert := "bert"
				c.set(t, c.nova.ID, store.UserFields{Sponsor: &bert})
			}
			if tc.end {
				delete(c.res.roles, c.kim.ID)
			}
			if used, ok, err := c.useCall(c.b, class, tc.now); err != nil || ok != tc.counts || ok && used.ID != old.ID {
				t.Errorf("use = %s, %v, %v, want %v of the approval %s", used.ID, ok, err, tc.counts, old.ID)
			}
		})
	}
}

// TestADisabledSponsorIsNotWaitedFor pins an open request that asks the
// sponsor, once nobody reads it because that account was disabled, locked or
// deleted. The next call is refused with the reason, as a call without a
// request is, and the request stays open for a sponsor who comes back. A
// request that a role holder can decide too is waited on as before. A rule
// that lets the requester decide beside the sponsor leaves the admin role
// while no sponsor can, so the next call closes the request that only the
// sponsor could decide and asks the administrators.
func TestADisabledSponsorIsNotWaitedFor(t *testing.T) {
	ctx := context.Background()
	disabled, active := store.UserDisabled, store.UserActive
	sponsor := []string{policy.DeciderSponsor}
	for _, tc := range []struct {
		name string
		rule ruleShape
		// end is what happens to the sponsor's account, and next what the
		// next call gets: "refused" with why in the reason, "joined" for the
		// open request or "new" for one that asks the administrators.
		end, next, why string
	}{
		{"nothing named, which asks the sponsor", ruleShape{}, "disabled", "refused", `sponsor "anna" is not an active user`},
		{"the sponsor", ruleShape{spec: policy.ApproveSpec{Deciders: sponsor}}, "disabled", "refused", `sponsor "anna" is not an active user`},
		{"the sponsor, whose account is locked", ruleShape{spec: policy.ApproveSpec{Deciders: sponsor}}, "locked", "refused", `sponsor "anna" is locked`},
		{"the sponsor, whose account is deleted", ruleShape{spec: policy.ApproveSpec{Deciders: sponsor}}, "deleted", "refused", `sponsor "anna" is not known to Straza`},
		{"the sponsor and a role", ruleShape{spec: policy.ApproveSpec{Deciders: sponsor, Roles: []string{"sec-approvers"}}}, "disabled", "joined", ""},
		{"the locked sponsor and a role", ruleShape{spec: policy.ApproveSpec{Deciders: sponsor, Roles: []string{"sec-approvers"}}}, "locked", "joined", ""},
		{"the sponsor and the requester", ruleShape{spec: policy.ApproveSpec{Deciders: sponsor, SelfApproval: true}}, "disabled", "new", ""},
		{"the locked sponsor and the requester", ruleShape{spec: policy.ApproveSpec{Deciders: sponsor, SelfApproval: true}}, "locked", "new", ""},
	} {
		eachPeopleCase(t, tc.name, func(t *testing.T, c *cluster, class string, anna store.User) {
			c.set(t, c.nova.ID, store.UserFields{Sponsor: &anna.Username})
			ask := tc.rule.ask(c.nova.ID, class, "sha256:k1")
			old, err := c.a.Request(ctx, ask)
			if err != nil || len(old.ApproverUsers) != 1 {
				t.Fatalf("the request asks %v, %v, want anna", old.ApproverUsers, err)
			}
			locked := tc.end == "locked"
			c.b.UserBlocked = func(user string) bool { return locked && user == anna.ID }
			switch tc.end {
			case "deleted":
				if _, err := c.st.Users().SoftDelete(ctx, anna.ID, nil); err != nil {
					t.Fatal(err)
				}
			case "disabled":
				c.set(t, anna.ID, store.UserFields{Status: &disabled})
			}
			routable := c.b.Routable(ctx, ask)
			next, err := c.b.Request(ctx, ask)
			switch tc.next {
			case "joined":
				if err != nil || routable != nil || next.ID != old.ID {
					t.Errorf("the call got %s, %v and Routable %v, want the open request %s", next.ID, err, routable, old.ID)
				}
				return
			case "new":
				if err != nil || routable != nil || next.ID == old.ID || len(next.ApproverUsers) != 0 {
					t.Fatalf("the call got %s for %v, %v and Routable %v, want a new request for the administrators", next.ID, next.ApproverUsers, err, routable)
				}
				c.res.roles[c.kim.ID] = []store.Role{{ID: "role-admin", Name: AdminFallbackRole}}
				if _, err := c.b.Decide(ctx, next.ID, "approved", c.kim.ID, "console", "", ""); err != nil {
					t.Fatalf("an administrator decides the new request: %v", err)
				}
				if used, ok, err := c.useCall(c.b, class, tc.rule); err != nil || !ok || used.ID != next.ID {
					t.Errorf("use = %s, %v, %v, want the administrator's approval %s", used.ID, ok, err, next.ID)
				}
				return
			}
			var un, asked *UnroutableError
			if !errors.As(err, &un) || !errors.As(routable, &asked) || un.Cause != asked.Cause || !strings.HasPrefix(un.Cause, tc.why) {
				t.Fatalf("the call got %s, %v and Routable %v, want the same refusal, that %s", next.ID, err, routable, tc.why)
			}
			if after, err := c.a.Get(ctx, old.ID); err != nil || after.State != StatePending {
				t.Errorf("the request is %s, %v, want it still open", after.State, err)
			}
			if tc.end == "deleted" {
				return
			}
			locked = false
			c.set(t, anna.ID, store.UserFields{Status: &active})
			if again, err := c.b.Request(ctx, ask); err != nil || again.ID != old.ID {
				t.Errorf("with anna's account back the call got %s, %v, want her request %s", again.ID, err, old.ID)
			}
		})
	}
}

// TestARuleThatAsksTheCallerAlone pins a rule that goes from approvers to a
// confirmation. The next call closes a request that is still open, and the
// caller decides the new one, which the approver of before cannot. An
// approval that lands as the request is closed answers the call.
func TestARuleThatAsksTheCallerAlone(t *testing.T) {
	ctx := context.Background()
	was, now := ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers"}}}, ruleShape{confirm: true}
	for _, approved := range []bool{false, true} {
		eachPeopleCase(t, map[bool]string{false: "nobody decided", true: "approved as it is closed"}[approved], func(t *testing.T, c *cluster, class string, _ store.User) {
			old, err := c.a.Request(ctx, was.ask(c.nova.ID, class, "sha256:k1"))
			if err != nil {
				t.Fatal(err)
			}
			if approved {
				c.b.st = &hookedStore{Store: c.b.st, onClose: func() {
					if _, err := c.a.Decide(ctx, old.ID, "approved", c.kim.ID, "console", "", ""); err != nil {
						t.Errorf("Decide: %v", err)
					}
				}}
			}
			next, err := c.b.Request(ctx, now.ask(c.nova.ID, class, "sha256:k1"))
			if err != nil {
				t.Fatal(err)
			}
			if approved {
				if next.ID != old.ID || next.State != StateApproved {
					t.Fatalf("the call got %s, %s, want the approval %s", next.ID, next.State, old.ID)
				}
			} else {
				if next.ID == old.ID || next.Mode != policy.ModeConfirm {
					t.Fatalf("the call got %s, a %s, want a request to confirm", next.ID, next.Mode)
				}
				if _, err := c.a.Decide(ctx, next.ID, "approved", c.kim.ID, "console", "", ""); !errors.Is(err, ErrNotRequester) {
					t.Errorf("the approver's decision = %v, want ErrNotRequester", err)
				}
				if _, err := c.a.Decide(ctx, next.ID, "approved", c.nova.ID, "phone", "", "dev-1"); err != nil {
					t.Fatalf("the caller's own decision: %v", err)
				}
				if recs := phases(t, c.st); recs[old.ID+"/resolution/"+closedEarly] != 1 {
					t.Errorf("records = %v, want the one close of the first request", recs)
				}
			}
			if used, ok, err := c.useCall(c.b, class, now); err != nil || !ok || used.ID != next.ID {
				t.Errorf("use = %s, %v, %v, want the approval %s", used.ID, ok, err, next.ID)
			}
		})
	}
}
