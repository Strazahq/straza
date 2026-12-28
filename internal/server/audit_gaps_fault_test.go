package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// faultyStore is a store in which the one method that fail names answers an
// error and does nothing.
type faultyStore struct {
	store.Store
	fail string
}

type faultyOutbox struct {
	store.OutboxRepo
	fail string
}

type faultyLeases struct {
	store.LeaseRepo
	fail string
}

func (s faultyStore) Outbox() store.OutboxRepo { return faultyOutbox{s.Store.Outbox(), s.fail} }
func (s faultyStore) Leases() store.LeaseRepo  { return faultyLeases{s.Store.Leases(), s.fail} }

var errFault = errors.New("a fault of the database")

func (o faultyOutbox) UnchainedAfter(ctx context.Context, after store.OutboxMark, until time.Time, limit int) (store.UnchainedPage, error) {
	if o.fail == "UnchainedAfter" {
		return store.UnchainedPage{}, errFault
	}
	return o.OutboxRepo.UnchainedAfter(ctx, after, until, limit)
}

func (o faultyOutbox) MarkUnpublished(ctx context.Context, ids []string) (int, error) {
	if o.fail == "MarkUnpublished" {
		return 0, errFault
	}
	return o.OutboxRepo.MarkUnpublished(ctx, ids)
}

func (o faultyOutbox) OldestWaitingAudit(ctx context.Context) (time.Time, error) {
	if o.fail == "OldestWaitingAudit" {
		return time.Time{}, errFault
	}
	return o.OutboxRepo.OldestWaitingAudit(ctx)
}

func (l faultyLeases) SetWhileHeld(ctx context.Context, name, holder, key, value string) (bool, error) {
	if l.fail == "SetWhileHeld" {
		return false, errFault
	}
	return l.LeaseRepo.SetWhileHeld(ctx, name, holder, key, value)
}

// TestAuditGapsStoreFaults pins that each read and write of a pass that
// fails ends it with the Warn line and leaves the mark, so the next pass
// finds the loss.
func TestAuditGapsStoreFaults(t *testing.T) {
	t.Parallel()
	before := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
	ahead := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Microsecond)
	tests := []struct {
		name, fail string
		mark       time.Time
		want       []string
	}{
		{"the rows do not read", "UnchainedAfter", before, []string{compareFailedLine}},
		{"the oldest row that waits does not read", "OldestWaitingAudit", before, []string{compareFailedLine}},
		{"the rows cannot be marked", "MarkUnpublished", before, []string{compareFailedLine}},
		{"the mark cannot be stored", "SetWhileHeld", before, []string{resentLine(1), compareFailedLine}},
		{"a mark from a clock that ran ahead cannot be taken back", "SetWhileHeld", ahead, []string{compareFailedLine}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			r.insert(t, "a")
			r.publish(t)
			r.lose(t)
			r.setMark(t, tt.mark)
			sound := r.app.store
			r.app.store = faultyStore{sound, tt.fail}
			r.pass(t, 3*time.Minute)
			r.wantLog(t, tt.want...)
			if mark, _ := r.mark(t); !mark.At.Equal(tt.mark) {
				t.Errorf("the mark moved from %v to %v", tt.mark, mark)
			}

			r.app.store = sound
			r.publish(t)
			r.lose(t)
			r.pass(t, 8*time.Minute)
			r.wantLog(t, resentLine(1))
		})
	}
}

// TestAuditGapsNothingMissing pins that a pass which misses no record asks
// the bus nothing, so it moves its mark also while NATS is away.
func TestAuditGapsNothingMissing(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	r.insert(t, "a")
	r.publish(t)
	r.chain(t)
	r.app.bus.Close()
	now := r.pass(t, 3*time.Minute)
	r.wantLog(t)
	if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).UTC().Truncate(time.Microsecond)) {
		t.Errorf("the mark is %v, want two minutes before the pass", mark)
	}
}

// TestAuditGapsOldestLoss pins that the mark waits at the oldest of the rows
// it sent again, in whichever order the database answers them.
func TestAuditGapsOldestLoss(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insert(t, "m", "z", "a")
		r.publish(t)
		r.lose(t)
		r.pass(t, 3*time.Minute)
		r.wantLog(t, resentLine(3))
		if mark, _ := r.mark(t); !mark.At.Equal(r.createdAt(t, "m")) || mark.ID != "" {
			t.Errorf("the mark is %+v, want it before the row m of %v", mark, r.createdAt(t, "m"))
		}
	})
}

// TestAuditGapsYoungRowBesideAWaitingOne pins that a row that waits for the
// relay does not let a pass read the rows of the last two minutes.
func TestAuditGapsYoungRowBesideAWaitingOne(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	r.insert(t, "a")
	r.publish(t)
	r.lose(t)
	r.insert(t, "waits")
	r.pass(t, time.Minute)
	r.wantLog(t)
}

// TestAuditGapsUnreadableMark pins that a mark which does not read leaves
// the age as the last pass exported it, logs no age and stops the retention
// of events_outbox with an error.
func TestAuditGapsUnreadableMark(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	if err := r.app.store.Settings().Set(t.Context(), auditGapMarkKey, "not a mark"); err != nil {
		t.Fatal(err)
	}
	r.app.metrics.AuditCompared(time.Now().Add(-30 * time.Minute))
	r.gaps.since = time.Now().Add(-3 * time.Hour)
	r.pass(t, 0)
	r.wantLog(t, compareFailedLine)
	if age, found := r.comparedAge(t); !found || age < 30*time.Minute || age > 31*time.Minute {
		t.Errorf("the exported age is %v, %v, want the 30 minutes of the last pass", age, found)
	}
	if n, err := r.app.pruneOutbox(t.Context(), time.Now()); err == nil || n != 0 {
		t.Errorf("the retention deleted %d rows, %v, want an error", n, err)
	}
}

// TestRunAuditGaps pins that strazad runs a pass at its start, and gives the
// lease up when it stops, so another replica compares at once.
func TestRunAuditGaps(t *testing.T) {
	t.Parallel()
	app, cfg, st, _, ctx, cancel := spoolApp(t)
	done := runUntilStopped(t, app, ctx)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if mark, err := storedOutboxMark(t.Context(), st.Settings()); err == nil && !mark.At.IsZero() {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no pass stored its mark within 20 s of the start")
		}
	}
	cancel()
	waitStopped(t, done)
	reopened, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	now := time.Now()
	if held, err := reopened.Leases().Acquire(t.Context(), leaseAuditGaps, "strazad/b", now, now.Add(time.Minute)); err != nil || !held {
		t.Errorf("another replica gets the lease after the stop = %v, %v", held, err)
	}
}
