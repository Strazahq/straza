package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// soonest is the first candidate of a lookup of approvals to use, or
// ErrNotFound for none, for a test that asks about one row.
func soonest(rows []Approval, err error) (Approval, error) {
	if err != nil {
		return Approval{}, err
	}
	if len(rows) == 0 {
		return Approval{}, ErrNotFound
	}
	return rows[0], nil
}

// TestFindConsumableOrderAndLimit pins the candidates of both lookups on
// both drivers: every live approval of the key, the soonest deadline first,
// whatever the order they were written in, and never more than the limit.
func TestFindConsumableOrderAndLimit(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		for _, class := range []string{"hold", "ticket"} {
			byMinute := map[int]string{}
			for _, minutes := range []int{3, 1, -1, 4, 2} {
				deadline := now.Add(time.Duration(minutes) * time.Minute)
				row, err := s.Approvals().Insert(ctx, Approval{
					SessionID: "s-1", UserID: "u-kim", RuleID: "r-1", ArgvHash: "k-" + class, Class: class,
					State: "approved", CreatedAt: now, ExpiresAt: now.Add(time.Hour), GrantExpiresAt: &deadline,
				})
				if err != nil {
					t.Fatalf("Insert: %v", err)
				}
				byMinute[minutes] = row.ID
			}
			for _, tc := range []struct {
				limit int
				want  []int
			}{{50, []int{1, 2, 3, 4}}, {4, []int{1, 2, 3, 4}}, {2, []int{1, 2}}, {1, []int{1}}} {
				t.Run(fmt.Sprintf("%s with a limit of %d", class, tc.limit), func(t *testing.T) {
					var rows []Approval
					var err error
					if class == "hold" {
						rows, err = s.Approvals().FindConsumableHolds(ctx, "u-kim", "s-1", "", "r-1", "k-"+class, now, tc.limit)
					} else {
						rows, err = s.Approvals().FindConsumableGrants(ctx, "u-kim", "", "r-1", "k-"+class, now, tc.limit)
					}
					var got, want []string
					for _, row := range rows {
						got = append(got, row.ID)
					}
					for _, minutes := range tc.want {
						want = append(want, byMinute[minutes])
					}
					if err != nil || !slices.Equal(got, want) {
						t.Errorf("candidates = %v, %v, want %v", got, err, want)
					}
				})
			}
		}
	})
}

// TestClosePending pins the close of an open request before its time on both
// drivers: a pending row becomes expired with the time it was closed at and
// leaves both unique indexes on pending rows, so the same call can open a new
// one, a second close loses, and a row somebody decided keeps its decision.
func TestClosePending(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		closed := now.Add(time.Second)
		for _, class := range []string{"hold", "ticket"} {
			t.Run(class, func(t *testing.T) {
				in := Approval{SessionID: "s-1", UserID: "u-kim", RuleID: "r-1", ArgvHash: "k-" + class, Class: class,
					CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
				row, err := s.Approvals().Insert(ctx, in)
				if err != nil {
					t.Fatalf("Insert: %v", err)
				}
				for i, want := range []bool{true, false} {
					if won, err := s.Approvals().ClosePending(ctx, row.ID, closed); err != nil || won != want {
						t.Fatalf("close %d = %v, %v, want %v", i, won, err, want)
					}
				}
				after, err := s.Approvals().GetByID(ctx, row.ID)
				if err != nil || after.State != "expired" || after.DecidedAt == nil || !after.DecidedAt.Equal(closed) || after.DecidedBy != "" {
					t.Errorf("closed row = %+v, %v, want expired at %v with no decider", after, err, closed)
				}
				again, err := s.Approvals().Insert(ctx, in)
				if err != nil {
					t.Fatalf("Insert after the close: %v", err)
				}
				if won, err := s.Approvals().MarkDecided(ctx, again.ID, "denied", "u-ada", "ada", "console", now, nil, "", ""); err != nil || !won {
					t.Fatalf("MarkDecided = %v, %v", won, err)
				}
				if won, err := s.Approvals().ClosePending(ctx, again.ID, closed); won || err != nil {
					t.Errorf("close of a decided row = %v, %v, want false", won, err)
				}
				if after, _ := s.Approvals().GetByID(ctx, again.ID); after.State != "denied" || after.DecidedBy != "u-ada" {
					t.Errorf("decided row after the close = %s by %s, want the denial by u-ada", after.State, after.DecidedBy)
				}
			})
		}
	})
}

// TestFindConsumableSkipsWhatADenialFollowed pins that an approval which a
// person's later denial of the same call followed is no candidate on either
// driver, whether the denial's window is still open or not. A hold's denial
// is its session's and a ticket's the person's, as the denials that block a
// call are, and a denial before the approval, or of another person, call,
// rule or set, changes nothing.
func TestFindConsumableSkipsWhatADenialFollowed(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		approved, until := now.Add(-10*time.Minute), now.Add(time.Hour)
		for i, tc := range []struct {
			name string
			edit func(d *Approval) // edits the denial, which follows the approval by a minute
			// hold and ticket say whether the approval of that class is a
			// candidate still.
			hold, ticket bool
		}{
			{"a later denial of a hold in the session", func(d *Approval) { d.Class = "hold" }, false, false},
			{"a later denial of a ticket", func(d *Approval) { d.Class = "ticket" }, false, false},
			{"a later denial whose window ended", func(d *Approval) { d.Class = "ticket"; d.ExpiresAt = now.Add(-time.Minute) }, false, false},
			{"a later denial of a hold in another session", func(d *Approval) { d.Class, d.SessionID = "hold", "s-2" }, true, false},
			{"a later denial of a ticket in another session", func(d *Approval) { d.Class, d.SessionID = "ticket", "s-2" }, false, false},
			{"an earlier denial", func(d *Approval) { at := approved.Add(-time.Minute); d.Class, d.DecidedAt = "ticket", &at }, true, true},
			{"a later request that expired", func(d *Approval) { d.Class, d.State = "ticket", "expired" }, true, true},
			{"a later denial of another person", func(d *Approval) { d.Class, d.UserID = "ticket", "u-ada" }, true, true},
			{"a later denial of another call", func(d *Approval) { d.Class, d.ArgvHash = "ticket", d.ArgvHash+"-other" }, true, true},
			{"a later denial of another rule", func(d *Approval) { d.Class, d.RuleID = "ticket", "r-2" }, true, true},
			{"a later denial of another set", func(d *Approval) { d.Class, d.SetName = "ticket", "set-b" }, true, true},
		} {
			for _, class := range []string{"hold", "ticket"} {
				t.Run(tc.name+", for a "+class, func(t *testing.T) {
					key := fmt.Sprintf("k-%d-%s", i, class)
					row := Approval{SessionID: "s-1", UserID: "u-kim", RuleID: "r-1", SetName: "set-a", ArgvHash: key, Class: class,
						State: "approved", CreatedAt: approved, ExpiresAt: until, DecidedAt: &approved, GrantExpiresAt: &until}
					if _, err := s.Approvals().Insert(ctx, row); err != nil {
						t.Fatalf("Insert: %v", err)
					}
					later := approved.Add(time.Minute)
					denial := row
					denial.State, denial.DecidedAt, denial.GrantExpiresAt = "denied", &later, nil
					tc.edit(&denial)
					if _, err := s.Approvals().Insert(ctx, denial); err != nil {
						t.Fatalf("Insert the denial: %v", err)
					}
					want := tc.hold
					find := func() ([]Approval, error) {
						return s.Approvals().FindConsumableHolds(ctx, "u-kim", "s-1", "set-a", "r-1", key, now, 50)
					}
					if class == "ticket" {
						want = tc.ticket
						find = func() ([]Approval, error) {
							return s.Approvals().FindConsumableGrants(ctx, "u-kim", "set-a", "r-1", key, now, 50)
						}
					}
					if rows, err := find(); err != nil || (len(rows) == 1) != want {
						t.Errorf("%d candidates, %v, want one = %v", len(rows), err, want)
					}
				})
			}
		}
	})
}
