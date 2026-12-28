package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// seedOutbox queues one row for each subject, in order, and answers their
// ids.
func seedOutbox(t *testing.T, s Store, subjects ...string) []string {
	t.Helper()
	events := make([]OutboxEvent, len(subjects))
	for i, subject := range subjects {
		events[i] = OutboxEvent{Subject: subject, CE: fmt.Sprintf(`{"id":"row-%d"}`, i)}
	}
	if n, err := s.Outbox().InsertBatch(context.Background(), events); n != len(events) || err != nil {
		t.Fatalf("InsertBatch = %d, %v", n, err)
	}
	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	return ids
}

// wantPublished fails the test unless exactly the rows of ids are marked
// published.
func wantPublished(t *testing.T, s Store, ids []string) {
	t.Helper()
	rows, err := s.Outbox().ListRecent(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range rows {
		if e.Published {
			got = append(got, e.ID)
		}
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(ids))
	if !slices.Equal(got, want) {
		t.Errorf("the rows marked published are %v, want %v", got, want)
	}
}

// TestSilentDrainGivesItsRowsBack pins that a pod that goes silent while it
// holds claimed rows, as one whose node died does, keeps them no longer than
// txLockIdle. Another pod then drains each of them once, and the silent
// pass, should it wake up, marks nothing.
func TestSilentDrainGivesItsRowsBack(t *testing.T) {
	const limit = 2 * time.Second
	shortenTxLockIdle(t, limit)
	cases := []struct {
		name     string
		control  bool
		subjects []string
		// claimed are the positions in subjects of the rows the pass holds.
		claimed []int
	}{
		{"a pass over every row", false, []string{"straza.audit.tool", "straza.revocation.session", "straza.audit.mcp"}, []int{0, 1, 2}},
		{"a control pass", true, []string{"straza.audit.tool", "straza.revocation.session", "straza.policy.updated"}, []int{1, 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forPostgres(t, func(t *testing.T, s Store, _ *sqlStore) {
				ctx := context.Background()
				ids := seedOutbox(t, s, tc.subjects...)
				var want []string
				for _, i := range tc.claimed {
					want = append(want, ids[i])
				}
				inside, wake := make(chan struct{}, len(ids)), make(chan struct{})
				silent := make(chan counted, 1)
				go func() {
					n, _, err := s.Outbox().DrainClaimed(ctx, tc.control, 10, func(OutboxEvent) error {
						inside <- struct{}{}
						<-wake
						return nil
					})
					silent <- counted{n, err}
				}()
				<-inside

				var got []string
				drain := func() int {
					t.Helper()
					n, _, err := s.Outbox().DrainClaimed(ctx, tc.control, 10, func(e OutboxEvent) error {
						got = append(got, e.ID)
						return nil
					})
					if err != nil {
						t.Fatalf("the other pod's drain: %v", err)
					}
					return n
				}
				if n := drain(); n != 0 {
					t.Fatalf("the other pod drained %d rows while the silent one held them, want 0", n)
				}
				marked := 0
				for deadline := time.Now().Add(limit + 10*time.Second); marked < len(want) && time.Now().Before(deadline); {
					marked += drain()
					time.Sleep(20 * time.Millisecond)
				}
				if marked != len(want) || !slices.Equal(got, want) {
					t.Errorf("the other pod marked %d rows and published %v, want each of %v once and in order", marked, got, want)
				}
				close(wake)
				if late := <-silent; late.n != 0 || late.err == nil {
					t.Errorf("the silent pass answered %d, %v; want no row and the error of its ended session", late.n, late.err)
				}
				wantPublished(t, s, want)
			})
		})
	}
}

// TestSlowDrainEndsItsPassEarly pins that a pass is never cut by its own
// bound. On Postgres it ends once its transaction was silent for half of
// txLockIdle: it marks what it published, answers no error and leaves the
// rest to the next pass, so every row is published once and in order
// although all of them together take longer than the bound. A pass on sqlite
// has no bound and publishes every row it claimed.
func TestSlowDrainEndsItsPassEarly(t *testing.T) {
	const limit = time.Second
	shortenTxLockIdle(t, limit)
	audit, control := "straza.audit.tool", "straza.revocation.session"
	cases := []struct {
		name     string
		control  bool
		subjects []string
		each     time.Duration
		// aside is the position of a row the bus can never carry, -1 for none.
		aside int
		// want are the positions of the rows that publish, in order.
		want []int
	}{
		{"a bulk pass", false, []string{audit, audit, control, audit, audit, audit}, 300 * time.Millisecond, -1, []int{0, 1, 2, 3, 4, 5}},
		{"a control pass leaves the audit rows alone", true, []string{control, audit, control, control, control, control}, 300 * time.Millisecond, -1, []int{0, 2, 3, 4, 5}},
		{"each publish alone takes more than half the bound", false, []string{audit, audit, audit}, 600 * time.Millisecond, -1, []int{0, 1, 2}},
		{"a row set aside takes its time too", false, []string{audit, audit, audit, audit, audit}, 300 * time.Millisecond, 1, []int{0, 2, 3, 4}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ids := seedOutbox(t, s, tc.subjects...)
				var want, got []string
				for _, i := range tc.want {
					want = append(want, ids[i])
				}
				rows := len(want)
				if tc.aside >= 0 {
					rows++
				}
				var passes []int
				aside := 0
				for {
					n, gone, err := s.Outbox().DrainClaimed(context.Background(), tc.control, 10, func(e OutboxEvent) error {
						time.Sleep(tc.each)
						if tc.aside >= 0 && e.ID == ids[tc.aside] {
							return fmt.Errorf("%w: maximum payload exceeded", ErrUnpublishable)
						}
						got = append(got, e.ID)
						return nil
					})
					if err != nil {
						t.Fatalf("pass %d answered %v after %d rows", len(passes)+1, err, len(got))
					}
					if n+len(gone) == 0 {
						break
					}
					passes = append(passes, n+len(gone))
					aside += len(gone)
				}
				if early := len(passes) > 1; early != (s.(*sqlStore).d == dialectPostgres) {
					t.Errorf("the %d rows took passes of %v rows, want more than one pass on Postgres alone", rows, passes)
				}
				if !slices.Equal(got, want) {
					t.Errorf("published %v, want each of %v once and in order", got, want)
				}
				if aside != rows-len(want) {
					t.Errorf("%d rows were set aside, want %d", aside, rows-len(want))
				}
				wantPublished(t, s, want)
			})
		})
	}
}

// TestSlowDrainKeepsThePublishError pins that a publish error still ends a
// slow pass as its error, with the rows before it marked.
func TestSlowDrainKeepsThePublishError(t *testing.T) {
	shortenTxLockIdle(t, time.Second)
	forEachStore(t, func(t *testing.T, s Store) {
		ids := seedOutbox(t, s, "straza.audit.tool", "straza.audit.tool", "straza.audit.tool")
		down := errors.New("the bus is down")
		n, _, err := s.Outbox().DrainClaimed(context.Background(), false, 10, func(e OutboxEvent) error {
			if e.ID == ids[1] {
				time.Sleep(600 * time.Millisecond)
				return down
			}
			return nil
		})
		if n != 1 || !errors.Is(err, down) {
			t.Errorf("DrainClaimed = %d, %v; want 1 row and the publish error", n, err)
		}
		wantPublished(t, s, ids[:1])
	})
}
