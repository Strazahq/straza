package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"
)

// TestApprovalLookupsBindSet pins the policy set on every lookup of an
// approval by its key, on both drivers. Rule ids are unique only inside one
// policy set, so each row is raised under set-a's rule r-1 and looked up
// once under set-a, where it is found, and once under set-b's rule r-1,
// where it is not.
func TestApprovalLookupsBindSet(t *testing.T) {
	type find func(ctx context.Context, r ApprovalRepo, a Approval, set string, now time.Time) (Approval, error)
	rows := []struct {
		name        string
		class       string
		state       string
		grantWindow bool
		find        find
	}{
		{"a ticket's grant", "ticket", "approved", true, func(ctx context.Context, r ApprovalRepo, a Approval, set string, now time.Time) (Approval, error) {
			return soonest(r.FindConsumableGrants(ctx, a.UserID, set, a.RuleID, a.ArgvHash, now, 1))
		}},
		{"a pending ticket", "ticket", "pending", false, func(ctx context.Context, r ApprovalRepo, a Approval, set string, _ time.Time) (Approval, error) {
			return r.FindOpenTicketByUser(ctx, a.UserID, set, a.RuleID, a.ArgvHash)
		}},
		{"a ticket's final deny", "ticket", "denied", false, func(ctx context.Context, r ApprovalRepo, a Approval, set string, _ time.Time) (Approval, error) {
			return r.FindLatestTicketByKey(ctx, a.UserID, set, a.RuleID, a.ArgvHash)
		}},
		{"a hold's approval", "hold", "approved", true, func(ctx context.Context, r ApprovalRepo, a Approval, set string, now time.Time) (Approval, error) {
			return soonest(r.FindConsumableHolds(ctx, a.UserID, a.SessionID, set, a.RuleID, a.ArgvHash, now, 1))
		}},
		{"a pending hold", "hold", "pending", false, func(ctx context.Context, r ApprovalRepo, a Approval, set string, _ time.Time) (Approval, error) {
			return r.FindPendingByKey(ctx, a.SessionID, set, a.RuleID, a.ArgvHash)
		}},
		{"a hold's final deny", "hold", "denied", false, func(ctx context.Context, r ApprovalRepo, a Approval, set string, _ time.Time) (Approval, error) {
			return r.FindLatestHoldByKey(ctx, a.UserID, a.SessionID, set, a.RuleID, a.ArgvHash)
		}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Microsecond)
		ahead := now.Add(time.Hour)
		for i, row := range rows {
			for _, look := range []struct {
				set  string
				want bool
			}{{"set-a", true}, {"set-b", false}} {
				t.Run(row.name+" looked up under "+look.set, func(t *testing.T) {
					a := Approval{SessionID: "s-1", UserID: "u-kim", RuleID: "r-1", SetName: "set-a",
						ArgvHash: fmt.Sprintf("v2:call:sha256:set-%02d-%s", i, look.set), Class: row.class,
						State: row.state, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
					if row.grantWindow {
						a.GrantExpiresAt = &ahead
					}
					in, err := s.Approvals().Insert(ctx, a)
					if err != nil {
						t.Fatalf("Insert: %v", err)
					}
					got, err := row.find(ctx, s.Approvals(), a, look.set, now)
					switch {
					case look.want && (err != nil || got.ID != in.ID):
						t.Fatalf("lookup = %s, %v, want the row %s", got.ID, err, in.ID)
					case !look.want && !errors.Is(err, ErrNotFound):
						t.Fatalf("lookup = %s (set %q), %v, want ErrNotFound", got.ID, got.SetName, err)
					}
				})
			}
		}
	})
}

// TestPendingIndexesKeepSetsApart pins both unique indexes on pending rows
// with the set in them: a pending ticket of one user, rule id and key, or a
// pending hold of one session, rule id and key, may wait once in each
// policy set, and a second one in the same set is refused.
func TestPendingIndexesKeepSetsApart(t *testing.T) {
	rows := []struct {
		name         string
		class        string
		second       func(a *Approval)
		wantConflict bool
	}{
		{"a pending ticket under another set's rule of the same id", "ticket", func(a *Approval) { a.SetName = "set-b" }, false},
		{"a pending ticket in the same set from another session", "ticket", func(a *Approval) { a.SessionID = "s-2" }, true},
		{"a pending hold under another set's rule of the same id", "hold", func(a *Approval) { a.SetName = "set-b" }, false},
		{"a pending hold in the same set and session", "hold", func(a *Approval) {}, true},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Microsecond)
		for i, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				first := Approval{SessionID: "s-1", UserID: "u-kim", RuleID: "r-1", SetName: "set-a",
					ArgvHash: fmt.Sprintf("v2:call:sha256:twin-%02d", i), Class: row.class, State: "pending",
					CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
				if _, err := s.Approvals().Insert(ctx, first); err != nil {
					t.Fatalf("Insert the first: %v", err)
				}
				second := first
				row.second(&second)
				_, err := s.Approvals().Insert(ctx, second)
				if got := errors.Is(err, ErrConflict); got != row.wantConflict || (!got && err != nil) {
					t.Fatalf("Insert the second = %v, want a conflict: %v", err, row.wantConflict)
				}
			})
		}
	})
}

// TestApprovalSetMigration pins migration 53 on both drivers. Rows as the
// code writes them, each with its set name, are written below 53 and are
// found under their set after the move up. Below 53 a pending twin in
// another set is refused, at 53 it may wait, and the move down restores
// that refusal. A move down over pending twins expires all but the newest
// of each group and never leaves the database marked dirty.
func TestApprovalSetMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 53 {
			t.Fatalf("newest migration = %d, want 53 or later", head)
		}
		down := func(t *testing.T) {
			t.Helper()
			for v := head; v >= 53; v-- {
				if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
					t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
				}
			}
		}
		up := func(t *testing.T) {
			t.Helper()
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(head) = %d, %v", got, err)
			}
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		ahead := now.Add(time.Hour)
		r := s.Approvals()
		rows := []struct {
			name string
			row  Approval
			find func(a Approval, set string) (Approval, error)
		}{
			{"a ticket's grant", Approval{Class: "ticket", State: "approved", GrantExpiresAt: &ahead}, func(a Approval, set string) (Approval, error) {
				return soonest(r.FindConsumableGrants(ctx, a.UserID, set, a.RuleID, a.ArgvHash, now, 1))
			}},
			{"a pending ticket", Approval{Class: "ticket", State: "pending"}, func(a Approval, set string) (Approval, error) {
				return r.FindOpenTicketByUser(ctx, a.UserID, set, a.RuleID, a.ArgvHash)
			}},
			{"a ticket's final deny", Approval{Class: "ticket", State: "denied"}, func(a Approval, set string) (Approval, error) {
				return r.FindLatestTicketByKey(ctx, a.UserID, set, a.RuleID, a.ArgvHash)
			}},
			{"a hold's approval", Approval{Class: "hold", State: "approved", GrantExpiresAt: &ahead}, func(a Approval, set string) (Approval, error) {
				return soonest(r.FindConsumableHolds(ctx, a.UserID, a.SessionID, set, a.RuleID, a.ArgvHash, now, 1))
			}},
			{"a pending hold", Approval{Class: "hold", State: "pending"}, func(a Approval, set string) (Approval, error) {
				return r.FindPendingByKey(ctx, a.SessionID, set, a.RuleID, a.ArgvHash)
			}},
			{"a hold's final deny", Approval{Class: "hold", State: "denied"}, func(a Approval, set string) (Approval, error) {
				return r.FindLatestHoldByKey(ctx, a.UserID, a.SessionID, set, a.RuleID, a.ArgvHash)
			}},
		}

		down(t)
		written := make([]Approval, len(rows))
		for i, row := range rows {
			a := row.row
			a.SessionID, a.UserID, a.Username, a.RuleID, a.SetName = "s-1", "u-kim", "kim", "r-1", "set-a"
			a.ArgvHash, a.Lane, a.CreatedAt, a.ExpiresAt = fmt.Sprintf("v2:call:sha256:mig-%02d", i), "hook", now, now.Add(24*time.Hour)
			in, err := r.Insert(ctx, a)
			if err != nil {
				t.Fatalf("below 53, Insert %s: %v", row.name, err)
			}
			written[i] = in
		}
		twin := written[1]
		twin.ID, twin.SessionID, twin.SetName = "", "s-2", "set-b"
		if _, err := r.Insert(ctx, twin); !errors.Is(err, ErrConflict) {
			t.Fatalf("below 53, a pending ticket twin in another set = %v, want ErrConflict", err)
		}

		up(t)
		for i, row := range rows {
			if got, err := row.find(written[i], "set-a"); err != nil || got.ID != written[i].ID {
				t.Errorf("at 53, %s under its own set = %s, %v, want the row %s", row.name, got.ID, err, written[i].ID)
			}
			if got, err := row.find(written[i], "set-b"); !errors.Is(err, ErrNotFound) {
				t.Errorf("at 53, %s under another set = %s, %v, want ErrNotFound", row.name, got.ID, err)
			}
		}
		in, err := r.Insert(ctx, twin)
		if err != nil {
			t.Fatalf("at 53, a pending ticket twin in another set = %v, want it written", err)
		}

		if won, err := r.MarkDecided(ctx, in.ID, "denied", "u-appr", "Ada", "console", now, nil, "", ""); err != nil || !won {
			t.Fatalf("MarkDecided the twin = %v, %v", won, err)
		}
		down(t)
		if _, err := r.Insert(ctx, twin); !errors.Is(err, ErrConflict) {
			t.Errorf("after the move down, a pending ticket twin in another set = %v, want ErrConflict", err)
		}
		up(t)

		// Pending twins, rows with the same key columns of a baseline index
		// and another set, are written at 53. The move down sets each one
		// that has a newer twin to expired and changes no other row, so the
		// step succeeds and the database is at 52 and not dirty. The move up
		// again, as strazad runs it at start, finds the newest twin pending
		// under its own set. Each row is on a key of its own.
		at := now.Add(-time.Hour).Truncate(time.Millisecond)
		type seed struct {
			class, session, user, set string
			later                     time.Duration // created_at after at
		}
		twinRows := []struct {
			name        string
			seeds       []seed
			wantPending []bool
		}{
			{"two pending tickets that differ only in their set",
				[]seed{{"ticket", "s-1", "u-kim", "set-a", 0}, {"ticket", "s-2", "u-kim", "set-b", time.Millisecond}},
				[]bool{false, true}},
			{"two pending holds that differ only in their set",
				[]seed{{"hold", "s-1", "u-kim", "set-a", 0}, {"hold", "s-1", "u-kim", "set-b", time.Millisecond}},
				[]bool{false, true}},
			{"three twins leave one pending",
				[]seed{{"ticket", "s-1", "u-kim", "set-a", 0}, {"ticket", "s-2", "u-kim", "set-b", time.Millisecond},
					{"ticket", "s-3", "u-kim", "set-c", 2 * time.Millisecond}},
				[]bool{false, false, true}},
			{"a hold and a ticket of one session that differ only in their set",
				[]seed{{"hold", "s-1", "u-kim", "set-a", 0}, {"ticket", "s-1", "u-kim", "set-b", time.Millisecond}},
				[]bool{false, true}},
			{"two twins of the same time keep the later id pending",
				[]seed{{"ticket", "s-1", "u-kim", "set-a", 0}, {"ticket", "s-2", "u-kim", "set-b", 0}},
				[]bool{false, true}},
			{"a database with no twins moves down with no row changed",
				[]seed{{"ticket", "s-1", "u-kim", "set-a", 0}, {"ticket", "s-2", "u-other", "set-b", time.Millisecond},
					{"hold", "s-3", "u-kim", "set-a", 0}, {"hold", "s-4", "u-kim", "set-b", time.Millisecond}},
				[]bool{true, true, true, true}},
		}
		table := func(t *testing.T) map[string]Approval {
			t.Helper()
			all, err := r.List(ctx, "")
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			out := map[string]Approval{}
			for _, a := range all {
				out[a.ID] = a
			}
			return out
		}
		for i, row := range twinRows {
			t.Run(row.name, func(t *testing.T) {
				ins := make([]Approval, len(row.seeds))
				for k, sd := range row.seeds {
					in, err := r.Insert(ctx, Approval{SessionID: sd.session, UserID: sd.user, Username: "kim", RuleID: "r-1",
						SetName: sd.set, ArgvHash: fmt.Sprintf("v2:call:sha256:twin-%02d", i), Class: sd.class,
						State: "pending", Lane: "hook", CreatedAt: at.Add(sd.later), ExpiresAt: now.Add(time.Hour)})
					if err != nil {
						t.Fatalf("at 53, Insert seed %d: %v", k, err)
					}
					ins[k] = in
				}
				before := table(t)
				down(t)
				if v, dirty := schemaVersion(t, sq); v != 52 || dirty {
					t.Fatalf("after the move down the database is at %d, dirty %v, want 52 and not dirty", v, dirty)
				}
				after := table(t)
				for id, want := range before {
					for k, in := range ins {
						if in.ID == id && !row.wantPending[k] {
							want.State = "expired"
						}
					}
					if got := after[id]; !reflect.DeepEqual(got, want) {
						t.Errorf("after the move down row %s = %+v, want %+v", id, got, want)
					}
				}
				if err := s.Migrate(ctx); err != nil {
					t.Fatalf("Migrate after the move down, as strazad runs it at start = %v", err)
				}
				for k, in := range ins {
					if !row.wantPending[k] {
						continue
					}
					var got Approval
					var err error
					if in.Class == "ticket" {
						got, err = r.FindOpenTicketByUser(ctx, in.UserID, in.SetName, in.RuleID, in.ArgvHash)
					} else {
						got, err = r.FindPendingByKey(ctx, in.SessionID, in.SetName, in.RuleID, in.ArgvHash)
					}
					if err != nil || got.ID != in.ID || got.State != "pending" {
						t.Errorf("after the move up seed %d under its own set = %s/%s, %v, want the pending row %s", k, got.ID, got.State, err, in.ID)
					}
				}
			})
		}
	})
}

// legacyConsumableGrant is FindConsumableGrants as it read before the set
// joined its key: the requester, the rule id and the key alone.
func legacyConsumableGrant(ctx context.Context, sq *sqlStore, userID, ruleID, argvHash string, now time.Time) (Approval, error) {
	return scanApproval(sq.queryRow(ctx, `SELECT `+approvalCols+` FROM approvals
		WHERE user_id = $1 AND argv_hash = $2 AND class = 'ticket' AND state = 'approved'
		  AND rule_id = $3
		  AND consumed_at IS NULL AND `+sq.timeAfter("grant_expires_at", "$4")+`
		ORDER BY grant_expires_at LIMIT 1`,
		userID, argvHash, ruleID, sq.tArg(now)))
}

// TestFindConsumableGrantNarrowsTheLegacyLookup draws a few thousand random
// lookups of requester, key, rule id and set name over a pool of random
// grants, and holds the grant lookup against the lookup without the set.
// The grant found is always of the asked set. Where the lookup without the
// set finds none, it finds none either. Where that lookup finds a grant of
// the asked set, it finds the same grant. The seed is fixed, so a failure
// repeats.
func TestFindConsumableGrantNarrowsTheLegacyLookup(t *testing.T) {
	users := []string{"u-1", "u-2", "u-3", "u-4"}
	keys := []string{"v2:call:sha256:k1", "v2:call:sha256:k2", "v2:call:sha256:k3", "v2:call:sha256:k4", "v2:call:sha256:k5"}
	rules := []string{"r-1", "r-2", "r-3"}
	sets := []string{"set-a", "set-b", "set-c"}
	states := []string{"approved", "approved", "approved", "denied", "expired"}
	const grants, lookups = 120, 3000
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		rng := rand.New(rand.NewPCG(585, 29))
		pick := func(from []string) string { return from[rng.IntN(len(from))] }
		now := time.Now().UTC().Truncate(time.Microsecond)
		for i := range grants {
			// Distinct deadlines, some already past, so the soonest grant is
			// one row and a tie never decides the comparison.
			exp := now.Add(time.Duration(i-grants/5) * time.Second)
			a := Approval{SessionID: fmt.Sprintf("s-%d", i), UserID: pick(users), RuleID: pick(rules),
				SetName: pick(sets), ArgvHash: pick(keys), Class: "ticket", State: pick(states),
				CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour), GrantExpiresAt: &exp}
			if rng.IntN(8) == 0 {
				a.Class = "hold"
			}
			if rng.IntN(6) == 0 {
				used := now.Add(-time.Second)
				a.ConsumedAt, a.ConsumedBy = &used, "s-used"
			}
			if _, err := s.Approvals().Insert(ctx, a); err != nil {
				t.Fatalf("Insert grant %d: %v", i, err)
			}
		}
		var same, otherSet, none int
		for i := range lookups {
			user, key, rule, set := pick(users), pick(keys), pick(rules), pick(sets)
			old, oldErr := legacyConsumableGrant(ctx, sq, user, rule, key, now)
			got, err := soonest(s.Approvals().FindConsumableGrants(ctx, user, set, rule, key, now, 1))
			if oldErr != nil && !errors.Is(oldErr, ErrNotFound) || err != nil && !errors.Is(err, ErrNotFound) {
				t.Fatalf("lookup %d: legacy %v, new %v", i, oldErr, err)
			}
			switch {
			case err == nil && (got.UserID != user || got.ArgvHash != key || got.RuleID != rule || got.SetName != set):
				t.Fatalf("lookup %d of %s %s %s %s found the grant of %s %s %s %s", i, user, key, rule, set,
					got.UserID, got.ArgvHash, got.RuleID, got.SetName)
			case errors.Is(oldErr, ErrNotFound):
				none++
				if err == nil {
					t.Fatalf("lookup %d of %s %s %s %s found %s where the lookup without the set finds none", i, user, key, rule, set, got.ID)
				}
			case old.SetName == set:
				same++
				if err != nil || got.ID != old.ID {
					t.Fatalf("lookup %d of %s %s %s %s = %s, %v, want the grant %s of the same set", i, user, key, rule, set, got.ID, err, old.ID)
				}
			default:
				otherSet++
			}
		}
		if same == 0 || otherSet == 0 || none == 0 {
			t.Fatalf("the draw missed a case: same set %d, other set %d, none %d", same, otherSet, none)
		}
		t.Logf("%d lookups: %d in the same set, %d in another set, %d with no grant", lookups, same, otherSet, none)
	})
}
