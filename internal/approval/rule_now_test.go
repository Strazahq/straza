package approval

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// ruleShape is one shape an approve or a confirm rule can have.
type ruleShape struct {
	name    string
	spec    policy.ApproveSpec
	confirm bool
}

// ruleShapes are the rules an approval is held against, in the order of the
// letters of a ruleRow.
func ruleShapes() []ruleShape {
	sponsor := []string{policy.DeciderSponsor}
	return []ruleShape{
		{"confirm", policy.ApproveSpec{}, true},
		{"nothing named, which asks the sponsor", policy.ApproveSpec{}, false},
		{"the sponsor", policy.ApproveSpec{Deciders: sponsor}, false},
		{"the sponsor or the requester", policy.ApproveSpec{Deciders: sponsor, SelfApproval: true}, false},
		{"leads", policy.ApproveSpec{Roles: []string{"leads"}}, false},
		{"leads and security", policy.ApproveSpec{Roles: []string{"security", "leads"}}, false},
		{"security", policy.ApproveSpec{Roles: []string{"security"}}, false},
		{"leads or the requester", policy.ApproveSpec{Roles: []string{"leads"}, SelfApproval: true}, false},
		{"security or the requester", policy.ApproveSpec{Roles: []string{"security"}, SelfApproval: true}, false},
		{"the requester alone, which leaves the admin role", policy.ApproveSpec{SelfApproval: true}, false},
		{"security or the sponsor", policy.ApproveSpec{Roles: []string{"security"}, Deciders: sponsor}, false},
		{"the admin role", policy.ApproveSpec{Roles: []string{AdminFallbackRole}}, false},
		{"security, the sponsor or the requester", policy.ApproveSpec{Roles: []string{"security"}, Deciders: sponsor, SelfApproval: true}, false},
	}
}

// ruleWorld is the people of the rule tests: nova asks and holds leads, kim
// holds leads, sam security and root the admin role. anna and bob hold
// nothing, and ex lost every role since. off and shut held leads: the
// account of off is disabled, and an administrator locked shut. idle is not
// active and bot is an agent, so neither can decide as a sponsor. nova's
// sponsor is the world's.
func ruleWorld(t *testing.T, h *harness, sponsor string) map[string]string {
	t.Helper()
	ids := map[string]string{"gone": "u-gone"}
	for name, roles := range map[string][]string{
		"kim": {"leads"}, "sam": {"security"}, "root": {AdminFallbackRole}, "anna": nil, "bob": nil, "ex": nil, "shut": {"leads"},
	} {
		ids[name] = h.seedUser(t, name, roles...).ID
	}
	for _, u := range []store.User{
		{Username: "nova", Sponsor: sponsor}, {Username: "idle", Status: store.UserDisabled}, {Username: "off", Status: store.UserDisabled},
		{Username: "bot", UserType: store.UserTypeAgent},
	} {
		u.Email = u.Username + "@x.io"
		row, err := h.st.Users().Create(context.Background(), u)
		if err != nil {
			t.Fatal(err)
		}
		ids[u.Username] = row.ID
	}
	leads := []store.Role{{ID: "role-leads", Name: "leads"}}
	h.resolver.roles[ids["nova"]], h.resolver.roles[ids["off"]] = leads, leads
	h.svc.UserBlocked = func(id string) bool { return id == ids["shut"] }
	return ids
}

// ruleRow is one approval as its request stored it, and whether it counts
// under each of ruleShapes: y or a dash, in that order.
type ruleRow struct {
	name         string
	mode         string // "" reads as approve
	roles, users []string
	self         bool
	by           string
	want         string
}

// record is the row's approval among the people ids.
func (r ruleRow) record(ids map[string]string) Record {
	return Record{ID: "rec-1", UserID: ids["nova"], Username: "nova", Mode: r.mode, ApproverRoles: r.roles, ApproverUsers: r.users,
		SelfApproval: r.self, State: StateApproved, DecidedBy: ids[r.by], DecidedByName: r.by}
}

// TestCounts holds every kind of stored approval against every shape of the
// rule as it is now, for a requester with a sponsor, with none, who is their
// own, with one who cannot decide, and with one that was replaced since. A
// rule that asks a sponsor who cannot decide, names no role and lets the
// requester decide leaves the request to the admin role, as deciders does.
// A person whose account is disabled, locked or gone since gave an approval
// that counts under no rule. The letters of want follow ruleShapes.
func TestCounts(t *testing.T) {
	leads, both, admin := []string{"leads"}, []string{"leads", "security"}, []string{AdminFallbackRole}
	anna, nova := []string{"anna"}, []string{"nova"}
	confirm := policy.ModeConfirm
	// nobody holds for each sponsor who cannot decide.
	nobody := []ruleRow{
		{"the requester confirmed", confirm, nil, nil, false, "nova", "y------y-----"},
		{"an admin approved a pool of nobody", "approve", nil, nil, true, "root", "y--y-----y-y-"},
		{"an admin who lost the role since approved a pool of nobody", "approve", nil, nil, true, "ex", "y--y-----y-y-"},
		{"an admin approved for the admin role", "approve", admin, nil, false, "root", "y--y-----y-y-"},
		{"an admin approved as a lead of that time", "approve", leads, nil, false, "root", "y--yyy-y-y-y-"},
		{"a lead approved", "approve", leads, nil, false, "kim", "y---yy-y-----"},
		{"the requester approved a pool of nobody", "approve", nil, nil, true, "nova", "y--y---y-y---"},
		{"the sponsor of that time approved", "approve", nil, anna, false, "anna", "y------------"},
		{"the sponsor of that time approved for leads and the sponsor", "approve", leads, anna, false, "anna", "y------------"},
		{"an admin approved for the admin role and the sponsor of that time", "approve", admin, anna, false, "root", "y--y-----y-y-"},
	}
	for _, world := range []struct {
		name, sponsor string
		rows          []ruleRow
	}{
		{"the sponsor is anna", "anna", []ruleRow{
			{"the requester confirmed", confirm, nil, nil, false, "nova", "y------y-----"},
			{"a lead approved", "approve", leads, nil, false, "kim", "y---yy-y-----"},
			{"a lead approved a row with no mode", "", leads, nil, false, "kim", "y---yy-y-----"},
			{"a lead who lost the role since approved", "approve", leads, nil, false, "ex", "y---yy-y-----"},
			{"a lead who is not known any more approved", "approve", leads, nil, false, "gone", "-------------"},
			{"a lead whose account is disabled since approved", "approve", leads, nil, false, "off", "-------------"},
			{"a lead who is locked since approved", "approve", leads, nil, false, "shut", "-------------"},
			{"a lead who is locked since approved for leads and the sponsor", "approve", leads, anna, false, "shut", "-------------"},
			{"the requester approved their own as a lead", "approve", leads, nil, true, "nova", "y------y-----"},
			{"a lead approved where the requester could", "approve", leads, nil, true, "kim", "y---yy-y-----"},
			{"security approved for leads and security", "approve", both, nil, false, "sam", "y----yy-y-y-y"},
			{"a lead approved for leads and security", "approve", both, nil, false, "kim", "y---yy-y-----"},
			{"a lead who lost the role since approved for leads and security", "approve", both, nil, false, "ex", "y----y-------"},
			{"a lead who is not known any more approved for leads and security", "approve", both, nil, false, "gone", "-------------"},
			{"the sponsor approved", "approve", nil, anna, false, "anna", "yyyy------y-y"},
			{"the sponsor approved for leads and the sponsor", "approve", leads, anna, false, "anna", "yyyy------y-y"},
			{"a lead approved for leads and the sponsor", "approve", leads, anna, false, "kim", "y---yy-y-----"},
			{"a lead who lost the role since approved for leads and the sponsor", "approve", leads, anna, false, "ex", "y------------"},
			{"an admin approved for the admin role", "approve", admin, nil, false, "root", "y--------y-y-"},
			{"an admin approved a pool of nobody", "approve", nil, nil, true, "root", "y--------y-y-"},
			{"an admin approved an older pool of nobody", "approve", nil, nil, false, "root", "y--------y-y-"},
			{"the requester approved a pool of nobody", "approve", nil, nil, true, "nova", "y------y-y---"},
			{"the requester approved as their own sponsor, whom anna replaced", "approve", nil, nova, true, "nova", "y------y-----"},
		}},
		{"there is no sponsor", "", []ruleRow{
			{"the requester confirmed", confirm, nil, nil, false, "nova", "yyyy---y-----"},
			{"a lead approved", "approve", leads, nil, false, "kim", "y---yy-y-----"},
			{"an admin approved a pool of nobody", "approve", nil, nil, true, "root", "y--------y-y-"},
			{"the sponsor of that time approved", "approve", nil, anna, false, "anna", "y------------"},
			{"the sponsor of that time approved for leads and the sponsor", "approve", leads, anna, false, "anna", "y------------"},
			{"the requester approved their own as a lead", "approve", leads, nil, true, "nova", "yyyy---y-----"},
		}},
		{"the requester is their own sponsor", "nova", []ruleRow{
			{"the requester confirmed", confirm, nil, nil, false, "nova", "y--y---y----y"},
			{"the requester approved as their sponsor", "approve", nil, nova, true, "nova", "y--y---y----y"},
			{"a lead approved", "approve", leads, nil, false, "kim", "y---yy-y-----"},
		}},
		{"Straza does not know the sponsor", "ghost", nobody},
		{"the sponsor is not active", "idle", nobody},
		{"the sponsor is an agent", "bot", nobody},
		{"bob replaced anna as the sponsor", "bob", []ruleRow{
			{"anna approved as the sponsor", "approve", nil, anna, false, "anna", "y------------"},
			{"anna approved for leads and the sponsor", "approve", leads, anna, false, "anna", "y------------"},
			{"a lead approved for leads and anna", "approve", leads, anna, false, "kim", "y---yy-y-----"},
			{"a lead who lost the role since approved for leads and anna", "approve", leads, anna, false, "ex", "y------------"},
			{"bob approved as a lead of that time", "approve", leads, nil, false, "bob", "yyyyyy-y--y-y"},
		}},
	} {
		t.Run(world.name, func(t *testing.T) {
			h := newHarness(t)
			ids := ruleWorld(t, h, world.sponsor)
			for _, row := range world.rows {
				got := ""
				for _, now := range ruleShapes() {
					ok, err := h.svc.Counts(context.Background(), row.record(ids), now.spec, now.confirm)
					if err != nil {
						t.Fatalf("%s, held against %s: %v", row.name, now.name, err)
					}
					got += map[bool]string{true: "y", false: "-"}[ok]
				}
				if got != row.want {
					t.Errorf("%s\n got %s\nwant %s", row.name, got, row.want)
				}
			}
		})
	}
}

// userFaults is a store whose read of the user id, or of the user name,
// fails, and downResolver a resolver that fails every read of roles.
type userFaults struct {
	store.Store
	id, name string
}

type userFaultRepo struct {
	store.UserRepo
	id, name string
}

func (f userFaults) Users() store.UserRepo { return userFaultRepo{f.Store.Users(), f.id, f.name} }

func (r userFaultRepo) GetByID(ctx context.Context, id string) (store.User, error) {
	if id == r.id {
		return store.User{}, pgDown
	}
	return r.UserRepo.GetByID(ctx, id)
}

func (r userFaultRepo) GetByUsername(ctx context.Context, name string) (store.User, error) {
	if name == r.name {
		return store.User{}, pgDown
	}
	return r.UserRepo.GetByUsername(ctx, name)
}

type downResolver struct{}

func (downResolver) ResolveRoles(context.Context, string, time.Time) ([]store.Role, error) {
	return nil, pgDown
}

// readCount counts the reads of a user by id in a store.
type readCount struct {
	store.Store
	reads *int
}

type readCountUsers struct {
	store.UserRepo
	reads *int
}

func (c readCount) Users() store.UserRepo { return readCountUsers{c.Store.Users(), c.reads} }

func (r readCountUsers) GetByID(ctx context.Context, id string) (store.User, error) {
	*r.reads++
	return r.UserRepo.GetByID(ctx, id)
}

// TestCountsReadsTheAccountsAlone pins the cost of an approval whose pool
// the rule still holds: one read of the account that decided, one more of
// the requester when the record names their sponsor, and no read of a role,
// so a person who lost the role since still gave a good approval.
func TestCountsReadsTheAccountsAlone(t *testing.T) {
	leads, anna := []string{"leads"}, []string{"anna"}
	sponsor := []string{policy.DeciderSponsor}
	h := newHarness(t)
	ids, reads := ruleWorld(t, h, "anna"), 0
	h.svc.resolver, h.svc.st = downResolver{}, readCount{h.st, &reads}
	for _, tc := range []struct {
		name    string
		row     ruleRow
		spec    policy.ApproveSpec
		confirm bool
		want    int
	}{
		{"roles", ruleRow{roles: leads, by: "ex"}, policy.ApproveSpec{Roles: leads}, false, 1},
		{"roles, and one more now", ruleRow{roles: leads, by: "ex"}, policy.ApproveSpec{Roles: []string{"leads", "security"}}, false, 1},
		{"roles, and the sponsor too now", ruleRow{roles: leads, by: "ex"}, policy.ApproveSpec{Roles: leads, Deciders: sponsor}, false, 1},
		{"the sponsor", ruleRow{users: anna, by: "anna"}, policy.ApproveSpec{Deciders: sponsor}, false, 2},
		{"the sponsor of a rule that names nobody", ruleRow{users: anna, by: "anna"}, policy.ApproveSpec{}, false, 2},
		{"roles and the sponsor", ruleRow{roles: leads, users: anna, by: "anna"}, policy.ApproveSpec{Roles: leads, Deciders: sponsor}, false, 2},
		{"the requester as an approver", ruleRow{roles: leads, self: true, by: "nova"}, policy.ApproveSpec{Roles: leads, SelfApproval: true}, false, 1},
		{"a confirmation", ruleRow{mode: policy.ModeConfirm, by: "nova"}, policy.ApproveSpec{}, true, 1},
		{"an approver, for a rule that asks the requester now", ruleRow{roles: leads, by: "ex"}, policy.ApproveSpec{}, true, 1},
		{"the admin role", ruleRow{self: true, by: "ex"}, policy.ApproveSpec{SelfApproval: true}, false, 1},
	} {
		reads = 0
		ok, err := h.svc.Counts(context.Background(), tc.row.record(ids), tc.spec, tc.confirm)
		if err != nil || !ok || reads != tc.want {
			t.Errorf("%s = %v, %v after %d reads of a user, want an approval that counts after %d", tc.name, ok, err, reads, tc.want)
		}
	}
}

// TestCountsFailsWhenTheStoreDoes pins that a read the check needs and the
// store does not answer is an error and never an answer, for each of the
// reads: the requester and the sponsor who say whom the rule asks, the
// decider, and the decider's roles.
func TestCountsFailsWhenTheStoreDoes(t *testing.T) {
	leads, security, sponsor := []string{"leads"}, []string{"security"}, []string{policy.DeciderSponsor}
	for _, tc := range []struct {
		name string
		row  ruleRow
		spec policy.ApproveSpec
		// failID and failName are whose row fails, and noRoles fails the
		// read of the roles.
		failID, failName string
		noRoles          bool
	}{
		{"the account that decided, under an unchanged rule", ruleRow{roles: leads, by: "kim"}, policy.ApproveSpec{Roles: leads}, "kim", "", false},
		{"the requester, whose sponsor decided", ruleRow{users: []string{"anna"}, by: "anna"}, policy.ApproveSpec{Deciders: sponsor}, "nova", "", false},
		{"the requester, for their own confirmation", ruleRow{mode: policy.ModeConfirm, by: "nova"}, policy.ApproveSpec{}, "nova", "", false},
		{"the sponsor, for the requester's own confirmation", ruleRow{mode: policy.ModeConfirm, by: "nova"}, policy.ApproveSpec{}, "", "anna", false},
		{"the requester, for a lead's approval", ruleRow{roles: leads, by: "kim"}, policy.ApproveSpec{Deciders: sponsor}, "nova", "", false},
		{"the sponsor, for a lead's approval", ruleRow{roles: leads, by: "kim"}, policy.ApproveSpec{Deciders: sponsor}, "", "anna", false},
		{"the decider, whom the sponsor's name is held against", ruleRow{roles: leads, users: []string{"anna"}, by: "anna"}, policy.ApproveSpec{Deciders: sponsor}, "anna", "", false},
		{"the roles of the decider", ruleRow{roles: leads, by: "kim"}, policy.ApproveSpec{Roles: security}, "", "", true},
		{"the roles of the decider, for a rule that also asks the sponsor", ruleRow{roles: leads, by: "kim"}, policy.ApproveSpec{Roles: security, Deciders: sponsor}, "", "", true},
		{"the roles of the requester, who confirmed", ruleRow{mode: policy.ModeConfirm, by: "nova"}, policy.ApproveSpec{Roles: leads, SelfApproval: true}, "", "", true},
		{"the sponsor, for an admin's approval of a pool of nobody", ruleRow{self: true, by: "root"}, policy.ApproveSpec{Deciders: sponsor, SelfApproval: true}, "", "anna", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ids := ruleWorld(t, h, "anna")
			if _, err := h.svc.Counts(context.Background(), tc.row.record(ids), tc.spec, false); err != nil {
				t.Fatalf("with the store up: %v", err)
			}
			h.svc.st = userFaults{h.st, ids[tc.failID], tc.failName}
			if tc.noRoles {
				h.svc.resolver = downResolver{}
			}
			if ok, err := h.svc.Counts(context.Background(), tc.row.record(ids), tc.spec, false); ok || !errors.Is(err, pgDown) {
				t.Errorf("Counts = %v, %v, want the store's error", ok, err)
			}
		})
	}
}

// seedApproved stores an approved, unused approval of the call sha256:k1 of
// the person userID, decided by decider in the pool roles, usable for
// another left.
func (h *harness) seedApproved(t *testing.T, class, userID, decider string, roles []string, left time.Duration) string {
	t.Helper()
	now := time.Now().UTC()
	until := now.Add(left)
	row, err := h.st.Approvals().Insert(context.Background(), store.Approval{
		SessionID: "s-1", UserID: userID, Username: "nova", RuleID: "r-1", SetName: "guardrails", ArgvHash: "sha256:k1",
		Lane: "hook", Class: class, State: string(StateApproved), ApproverRoles: roles, DecidedBy: decider, DecidedByName: "someone",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour), DecidedAt: &now, GrantExpiresAt: &until,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row.ID
}

// TestUseWalksToTheFirstThatCounts pins the use of a retry and of a ticket
// when a changed rule left approvals behind: the ones the rule does not
// accept stay unused and write no record, the one that ends first among the
// others runs the call once, and one behind the fiftieth is not looked at.
func TestUseWalksToTheFirstThatCounts(t *testing.T) {
	ctx := context.Background()
	was, now := []string{"leads"}, policy.ApproveSpec{Roles: []string{"security"}}
	for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
		for _, tc := range []struct {
			name string
			// old is how many approvals of the old approvers end before the
			// good ones, and good how many of those there are.
			old, good int
			want      bool
		}{
			{"one of the old approvers alone", 1, 0, false},
			{"an old one in front of two good ones", 1, 2, true},
			{"49 old ones in front of a good one", 49, 1, true},
			{"50 old ones in front of a good one", 50, 1, false},
		} {
			t.Run(class+"/"+tc.name, func(t *testing.T) {
				h := newHarness(t)
				ids := ruleWorld(t, h, "")
				var want string
				for i := tc.good; i > 0; i-- {
					want = h.seedApproved(t, class, ids["nova"], ids["sam"], now.Roles, time.Hour+time.Duration(i)*time.Minute)
				}
				for i := range tc.old {
					h.seedApproved(t, class, ids["nova"], ids["kim"], was, time.Duration(i+1)*time.Minute)
				}
				use := func() (Record, bool, error) {
					if class == policy.ClassTicket {
						return h.svc.ConsumeGrant(ctx, ids["nova"], "guardrails", "r-1", "sha256:k1", "s-1", now, false)
					}
					return h.svc.ConsumeHold(ctx, ids["nova"], "s-1", "guardrails", "r-1", "sha256:k1", now, false)
				}
				got, ok, err := use()
				if err != nil || ok != tc.want || (tc.want && got.ID != want) {
					t.Fatalf("use = %s, %v, %v, want %q", got.ID, ok, err, want)
				}
				uses, rows := consumedRecords(t, h.st), h.listAll(t)
				used := 0
				for _, r := range rows {
					if r.ConsumedAt != nil {
						used++
					}
				}
				if n := map[bool]int{true: 1}[tc.want]; len(uses) != n || used != n || (n == 1 && uses[0]["approvalId"] != want) {
					t.Errorf("%d approvals are used, with the records %v, want %d", used, uses, n)
				}
			})
		}
	}
}

// TestUseFailsWhenTheRuleCannotBeRead pins fail-closed at the use step: when
// the store cannot say whether an approval still counts, the use is an error,
// also with a good approval behind it, and nothing is used.
func TestUseFailsWhenTheRuleCannotBeRead(t *testing.T) {
	ctx := context.Background()
	now := policy.ApproveSpec{Roles: []string{"security"}}
	for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
		t.Run(class, func(t *testing.T) {
			h := newHarness(t)
			ids := ruleWorld(t, h, "")
			h.seedApproved(t, class, ids["nova"], ids["kim"], []string{"leads"}, time.Minute)
			h.seedApproved(t, class, ids["nova"], ids["sam"], now.Roles, time.Hour)
			h.svc.resolver = downResolver{}
			var ok bool
			var err error
			if class == policy.ClassTicket {
				_, ok, err = h.svc.ConsumeGrant(ctx, ids["nova"], "guardrails", "r-1", "sha256:k1", "s-1", now, false)
			} else {
				_, ok, err = h.svc.ConsumeHold(ctx, ids["nova"], "s-1", "guardrails", "r-1", "sha256:k1", now, false)
			}
			if ok || !errors.Is(err, pgDown) {
				t.Fatalf("use = %v, %v, want the store's error", ok, err)
			}
			for _, r := range h.listAll(t) {
				if r.ConsumedAt != nil {
					t.Errorf("the approval %s is used", r.ID)
				}
			}
			if n := len(consumedRecords(t, h.st)); n != 0 {
				t.Errorf("consumed records = %d, want 0", n)
			}
		})
	}
}
