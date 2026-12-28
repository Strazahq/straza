package server

import (
	"context"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/strazahq/straza/internal/config"
)

// TestAuditGapsYoungRow pins that a pass leaves the rows of the last two
// minutes to the next one, and that a pass whose clock stands less than a
// minute behind that of the last one does not take the mark back.
func TestAuditGapsYoungRow(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	r.insert(t, "a")
	r.publish(t)
	r.lose(t, "a")
	r.pass(t, time.Minute)
	r.wantLog(t)
	if mark, _ := r.mark(t); !mark.At.Before(r.createdAt(t, "a")) {
		t.Errorf("the mark %v passed a row that is a minute old", mark)
	}
	r.pass(t, 3*time.Minute)
	r.wantLog(t, resentLine(1))

	r.publish(t)
	r.chain(t)
	r.pass(t, 10*time.Minute)
	far, _ := r.mark(t)
	r.pass(t, 9*time.Minute+10*time.Second)
	if mark, _ := r.mark(t); mark != far {
		t.Errorf("a pass with an earlier upper bound moved the mark from %v to %v", far, mark)
	}
}

// TestAuditGapsCutOff pins a pass that its deadline ends in the middle: the
// mark stands after the last batch it finished, no replica starts another
// pass before the lease ends, and the one that then holds it goes on from
// the mark and reads no batch again.
func TestAuditGapsCutOff(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insert(t, "a", "b", "c", "d", "e")
		r.publish(t)
		r.chain(t)
		r.release(t)
		reads := &gapReads{before: func(ctx context.Context, read int) {
			if read == 3 { // as the read of a database that stopped answering
				<-ctx.Done()
			}
		}}
		gaps := r.gapsOver(reads)
		gaps.batch = 2
		pass := func(holder string, now time.Time) bool {
			gaps.holder = holder
			return leasedPass(t.Context(), r.app.store.Leases(), leaseAuditGaps, holder, now, auditGapEvery, func(ctx context.Context) {
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				gaps.pass(ctx, now)
			})
		}
		t0 := time.Now().Add(3 * time.Minute)
		if !pass("strazad/a", t0) {
			t.Fatal("the first replica did not run")
		}
		if mark, _ := r.mark(t); mark.ID != "d" {
			t.Errorf("the mark of the pass that was cut off is %+v, want it at row d", mark)
		}
		r.wantLog(t, compareFailedLine)
		if pass("strazad/b", t0.Add(auditGapEvery)) {
			t.Error("another replica ran before the lease of the pass that was cut off ended")
		}
		reads.from, reads.before = nil, nil
		now := t0.Add(auditGapEvery + leaseSlack + time.Second)
		if !pass("strazad/b", now) {
			t.Fatal("the second replica did not take over")
		}
		if !slices.Equal(reads.from, []string{"d"}) {
			t.Errorf("the next pass read after the rows %q, want after d alone", reads.from)
		}
		if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).UTC().Truncate(time.Microsecond)) {
			t.Errorf("the next pass left the mark at %v", mark)
		}
		r.wantLog(t)
	})
}

// TestAuditGapsClockAhead pins that a pass whose clock ran a day ahead hides
// no loss after it: the mark it stored lies in the future, so the next pass
// starts from the beginning, and the retention deletes nothing before that
// pass got through.
func TestAuditGapsClockAhead(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insert(t, "a")
		r.publish(t)
		r.chain(t)
		r.pass(t, 24*time.Hour)
		if age, found := r.comparedAge(t); !found || age != 0 {
			t.Errorf("the exported age of a mark in the future is %v, %v, want zero", age, found)
		}

		// The clock is right again, and the chain is behind for one pass.
		r.insert(t, "lost", "b")
		r.publish(t)
		r.gaps.wait = 0
		r.pass(t, 3*time.Minute)
		if n, err := r.app.pruneOutbox(t.Context(), time.Now().Add(time.Hour)); err != nil || n != 0 {
			t.Errorf("the retention deleted %d rows that no pass has compared, %v", n, err)
		}
		r.wantLog(t)

		r.lose(t, "lost")
		r.chain(t)
		now := r.pass(t, 8*time.Minute)
		r.wantLog(t, resentLine(1))
		r.publish(t)
		r.chain(t)
		now = now.Add(5 * time.Minute)
		r.gaps.pass(t.Context(), now)
		if got := r.chained(t); !slices.Equal(got, []string{"a", "b", "lost"}) {
			t.Errorf("audit_log holds %q, want the lost record too", got)
		}
		if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).UTC().Truncate(time.Microsecond)) {
			t.Errorf("the mark is %v, want two minutes before the pass", mark)
		}
	})
}

// clockAhead answers a reading of a clock that stands d ahead. Like the
// readings of the right clock before and after it, it carries the reading of
// the monotonic clock, which nobody sets and which is right here too. The
// time package has no way to build such a time.
func clockAhead(t *testing.T, d time.Duration) time.Time {
	t.Helper()
	right := time.Now()
	now := right.Add(d) // moves both readings
	(*struct {
		wall uint64
		mono int64
		loc  *time.Location
	})(unsafe.Pointer(&now)).mono -= int64(d) //nolint:gosec // the layout of time.Time, checked below
	if now.Sub(right) != 0 || now.Round(0).Sub(right.Round(0)) != d {
		t.Fatalf("setup: a time that is %v ahead reads %v by the monotonic clock and %v by the other", d, now.Sub(right), now.Round(0).Sub(right.Round(0)))
	}
	return now
}

// TestAuditGapsClockAheadForOnePass pins that a pass whose clock ran some
// minutes ahead hides no loss after it. The mark it stored is no longer in
// the future at the next pass, when the clock is right again, and the row
// written in between lies before it.
func TestAuditGapsClockAheadForOnePass(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		ahead time.Duration
		fault bool // the first pass with the right clock cannot store its mark
	}{
		{"three minutes", 3 * time.Minute, false},
		{"five minutes", 5 * time.Minute, false},
		{"seven minutes", 7 * time.Minute, false},
		{"five minutes, and the database fails after it", 5 * time.Minute, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			r.insert(t, "a")
			r.publish(t)
			r.chain(t)
			r.gaps.pass(t.Context(), clockAhead(t, tt.ahead))

			// The clock is right again. A record is written, and NATS loses it.
			r.insert(t, "lost")
			r.publish(t)
			r.lose(t, "lost")
			r.chain(t)
			if tt.fault {
				sound := r.app.store
				r.app.store = faultyStore{sound, "SetWhileHeld"}
				r.pass(t, 5*time.Minute)
				r.wantLog(t, compareFailedLine)
				r.app.store = sound
			}
			r.pass(t, 5*time.Minute)
			r.wantLog(t, resentLine(1))
			if got := r.unpublished(t); !slices.Equal(got, []string{"lost"}) {
				t.Errorf("the pass sent %q again, want the lost record", got)
			}
		})
	}
}

// TestAuditGapsClockSetBackALittle pins that a clock that goes back by a few
// seconds, as one that is set by hand or by NTP may, does not make the next
// pass start from the beginning.
func TestAuditGapsClockSetBackALittle(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	r.insert(t, "a")
	r.publish(t)
	r.chain(t)
	r.gaps.pass(t.Context(), clockAhead(t, 4*time.Second))
	far, _ := r.mark(t)
	r.pass(t, 0)
	if mark, _ := r.mark(t); mark != far {
		t.Errorf("the pass after it moved the mark from %v to %v", far, mark)
	}
}

// TestAuditGapsLeaseGone pins that a pass which goes on after another
// replica took the lease stores no mark over that of the new holder, says
// nothing and takes its age off the metrics.
func TestAuditGapsLeaseGone(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insert(t, "a", "b", "c", "d", "e")
		r.publish(t)
		r.chain(t)
		held := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
		gaps := r.gapsOver(&gapReads{before: func(_ context.Context, read int) {
			if read != 2 {
				return
			}
			// The replica freezes past its lease, and another one takes over
			// and holds its mark before a row that it sent again.
			r.release(t)
			if ok, err := r.app.store.Leases().Acquire(t.Context(), leaseAuditGaps, "strazad/b", time.Now(), time.Now().Add(time.Hour)); err != nil || !ok {
				t.Error(ok, err)
			}
			r.setMark(t, held)
		}})
		gaps.batch = 2
		r.app.metrics.AuditCompared(time.Now()) // as the pass before left it
		if gaps.pass(t.Context(), time.Now().Add(3*time.Minute)) {
			t.Error("the pass without the lease asks for the next one at once")
		}
		if mark, _ := r.mark(t); !mark.At.Equal(held) {
			t.Errorf("the pass without the lease moved the mark from %v to %v", held, mark)
		}
		r.wantLog(t)
		if _, found := r.comparedAge(t); found {
			t.Error("the replica without the lease still exports the age")
		}
	})
}
