package approval

import (
	"context"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// TestApprovalBindsPolicySet pins the policy set on every later use of an
// approval. Two sets each hold a rule r-1 with approvers of their own.
// Nova's call under set-a raises the first record, set-a's approver decides
// it or leaves it pending, and then the same call comes again under one of
// the two sets. Under set-a everything is as before: the approval runs the
// call once, the denial blocks it and a request joins the pending record.
// Under set-b the call neither uses the approval nor meets the denial, and
// its request opens a record of its own that only set-b's approver decides,
// while set-a's approval still runs a call of set-a.
func TestApprovalBindsPolicySet(t *testing.T) {
	ctx := context.Background()
	const key = "sha256:k1"
	rows := []struct {
		name                          string
		class                         string
		verdict                       string // "" leaves the first record pending
		callSet                       string
		wantUse, wantDenied, wantJoin bool
	}{
		{"a ticket's grant runs a call of its own set once", policy.ClassTicket, "approved", "set-a", true, false, false},
		{"a ticket's grant does not run a call of another set", policy.ClassTicket, "approved", "set-b", false, false, false},
		{"a ticket's denial blocks a call of its own set", policy.ClassTicket, "denied", "set-a", false, true, false},
		{"a ticket's denial does not block a call of another set", policy.ClassTicket, "denied", "set-b", false, false, false},
		{"a request joins the pending ticket of its own set", policy.ClassTicket, "", "set-a", false, false, true},
		{"a request under another set opens its own ticket", policy.ClassTicket, "", "set-b", false, false, false},
		{"a hold's approval runs a call of its own set once", policy.ClassHold, "approved", "set-a", true, false, false},
		{"a hold's approval does not run a call of another set", policy.ClassHold, "approved", "set-b", false, false, false},
		{"a hold's denial blocks a call of its own set", policy.ClassHold, "denied", "set-a", false, true, false},
		{"a hold's denial does not block a call of another set", policy.ClassHold, "denied", "set-b", false, false, false},
		{"a request joins the pending hold of its own set", policy.ClassHold, "", "set-a", false, false, true},
		{"a request under another set opens its own hold", policy.ClassHold, "", "set-b", false, false, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			nova := h.seedUser(t, "nova")
			approvers := map[string]string{
				"set-a": h.seedUser(t, "kim", "approvers-a").ID,
				"set-b": h.seedUser(t, "lea", "approvers-b").ID,
			}
			in := func(set string) RequestInput {
				spec := policy.ApproveSpec{Class: row.class, Roles: []string{"approvers-" + set[len(set)-1:]}}
				if row.class == policy.ClassTicket {
					spec.TicketTTLSeconds, spec.GrantTTLSeconds, spec.Bind = 86400, 3600, policy.BindFingerprint
				} else {
					spec.TimeoutSeconds, spec.RetryTTLSeconds = 90, 60
				}
				return RequestInput{SessionID: "s-1", UserID: nova.ID, Username: "nova", RuleID: "r-1",
					SetName: set, ArgvHash: key, Lane: "hook", Summary: "mcp.call midpoint:disable_user", Spec: spec}
			}
			use := func(set string) (Record, bool, error) {
				if row.class == policy.ClassTicket {
					return h.svc.ConsumeGrant(ctx, nova.ID, set, "r-1", key, "s-2", in(set).Spec, false)
				}
				return h.svc.ConsumeHold(ctx, nova.ID, "s-1", set, "r-1", key, in(set).Spec, false)
			}
			deniedFinal := func(set string) (Record, bool, error) {
				if row.class == policy.ClassTicket {
					return h.svc.DeniedTicketWithinWindow(ctx, nova.ID, set, "r-1", key)
				}
				return h.svc.DeniedHoldWithinWindow(ctx, nova.ID, "s-1", set, "r-1", key)
			}

			first, err := h.svc.Request(ctx, in("set-a"))
			if err != nil {
				t.Fatalf("Request under set-a: %v", err)
			}
			if row.verdict != "" {
				if _, err := h.svc.Decide(ctx, first.ID, row.verdict, approvers["set-a"], "console", "", ""); err != nil {
					t.Fatalf("Decide: %v", err)
				}
			}

			rec, denied, err := deniedFinal(row.callSet)
			if err != nil || denied != row.wantDenied || (denied && rec.ID != first.ID) {
				t.Errorf("deny-final under %s = %s, %v, %v, want %v", row.callSet, rec.ID, denied, err, row.wantDenied)
			}
			rec, used, err := use(row.callSet)
			if err != nil || used != row.wantUse || (used && rec.ID != first.ID) {
				t.Errorf("use under %s = %s, %v, %v, want %v", row.callSet, rec.ID, used, err, row.wantUse)
			}
			if used {
				if _, again, err := use(row.callSet); again || err != nil {
					t.Errorf("second use under %s = %v, %v, want nothing", row.callSet, again, err)
				}
			}
			if row.verdict == "approved" && row.callSet != "set-a" {
				if rec, ok, err := use("set-a"); !ok || err != nil || rec.ID != first.ID {
					t.Errorf("use under set-a after the miss = %s, %v, %v, want the approval %s", rec.ID, ok, err, first.ID)
				}
			}

			second, err := h.svc.Request(ctx, in(row.callSet))
			if err != nil {
				t.Fatalf("Request under %s: %v", row.callSet, err)
			}
			if joined := second.ID == first.ID; joined != row.wantJoin {
				t.Fatalf("Request under %s joined the first record = %v, want %v", row.callSet, joined, row.wantJoin)
			}
			if row.verdict != "" || row.wantJoin {
				return
			}
			// Both records wait, and each is listed for its own rule only to
			// the approver of its own set.
			if second.SetName != "set-b" || second.RuleID != "r-1" {
				t.Errorf("second record = set %q rule %q, want set-b r-1", second.SetName, second.RuleID)
			}
			for set, want := range map[string]Record{"set-a": first, "set-b": second} {
				listed, err := h.svc.DecidableRows(ctx, approvers[set])
				if err != nil {
					t.Fatalf("DecidableRows of the %s approver: %v", set, err)
				}
				if len(listed) != 1 || listed[0].ID != want.ID || listed[0].SetName != set || listed[0].RuleID != "r-1" {
					t.Errorf("the %s approver lists %+v, want only %s of %s r-1", set, listed, want.ID, set)
				}
			}
		})
	}
}
