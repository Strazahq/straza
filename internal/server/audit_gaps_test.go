package server

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestAuditGapsRepair pins the repair itself: records that the bus confirmed
// and lost before the chain consumer took them are in audit_log exactly once
// after two passes, at the end of an intact chain, and a pass that finds
// nothing says nothing.
func TestAuditGapsRepair(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		lose func(t *testing.T, r *gapRig)
		sent int
		want []string
	}{
		{"no message is lost", func(*testing.T, *gapRig) {}, 0, []string{"a", "b", "c", "d", "e"}},
		{"some messages", func(t *testing.T, r *gapRig) { r.lose(t, "b", "e") }, 2, []string{"a", "c", "d", "b", "e"}},
		{"every message", func(t *testing.T, r *gapRig) { r.lose(t) }, 5, []string{"a", "b", "c", "d", "e"}},
		{"the whole stream, made again", func(t *testing.T, r *gapRig) { r.remake(t) }, 5, []string{"a", "b", "c", "d", "e"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			forEachGapRig(t, func(t *testing.T, r *gapRig) {
				r.insert(t, "a", "b", "c", "d", "e")
				r.publish(t)
				tt.lose(t, r)
				r.chain(t)

				now := r.pass(t, 3*time.Minute)
				if tt.sent == 0 {
					r.wantLog(t)
				} else {
					r.wantLog(t, resentLine(tt.sent))
					if mark, found := r.mark(t); found && !mark.At.Before(now.Add(-auditGapAge)) {
						t.Errorf("the mark %v passed the rows that were sent again", mark)
					}
				}
				r.publish(t)
				r.chain(t)
				now = r.pass(t, 8*time.Minute)

				r.wantLog(t)
				r.wantCounts(t, float64(tt.sent), 0)
				if got := r.chained(t); !slices.Equal(got, tt.want) {
					t.Errorf("audit_log holds %q, want %q", got, tt.want)
				}
				if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).Truncate(time.Microsecond)) {
					t.Errorf("the mark stands at %v, want two minutes before the pass, %v", mark.At, now.Add(-auditGapAge))
				}
			})
		})
	}
}

// TestAuditGapsChainBehind pins that a chain consumer that is late is no
// loss: nothing is sent again, the mark stays and the log says nothing.
func TestAuditGapsChainBehind(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		prep func(t *testing.T, r *gapRig)
	}{
		{"the consumer is stopped", func(*testing.T, *gapRig) {}},
		{"the consumer does not exist", func(t *testing.T, r *gapRig) {
			if err := r.js.DeleteConsumer(t.Context(), "STRAZA_AUDIT", "audit-chain"); err != nil {
				t.Fatal(err)
			}
		}},
		{"the stream does not exist", func(t *testing.T, r *gapRig) {
			if err := r.js.DeleteStream(t.Context(), "STRAZA_AUDIT"); err != nil {
				t.Fatal(err)
			}
		}},
		{"the consumer cannot write", func(t *testing.T, r *gapRig) {
			c, err := r.app.bus.AuditConsumer(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for range 3 { // as AuditConsumer.Run does when AppendChained fails
				m, err := c.Next(jetstream.FetchMaxWait(5 * time.Second))
				if err != nil {
					t.Fatal(err)
				}
				if err := m.Nak(); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			r.gaps.wait = 300 * time.Millisecond
			r.insert(t, "a", "b")
			r.publish(t)
			before := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
			r.setMark(t, before)
			tt.prep(t, r)
			for i := range 4 {
				if r.gaps.pass(t.Context(), time.Now().Add(time.Duration(3+5*i)*time.Minute)) {
					t.Error("the pass asks for the next one at once, though the chain has to catch up first")
				}
			}
			r.wantLog(t)
			r.wantCounts(t, 0, 0)
			if got := r.unpublished(t); len(got) != 0 {
				t.Errorf("the pass sent %q again, want nothing", got)
			}
			if mark, _ := r.mark(t); !mark.At.Equal(before) {
				t.Errorf("the mark moved to %v, want it at %v", mark, before)
			}
		})
	}
}

// TestAuditGapsWaitingRow pins that the mark never passes an audit row that
// the relay still has to send, so a record that waited out an outage of the
// bus and was lost after it is still found. A row that was set aside is
// never sent, so it holds nothing back.
func TestAuditGapsWaitingRow(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insert(t, "a")
		r.publish(t)
		r.chain(t)
		r.insert(t, "late")

		// The bus is down for two passes, so the row waits.
		for _, at := range []time.Duration{5 * time.Minute, 10 * time.Minute} {
			r.pass(t, at)
			if mark, found := r.mark(t); !found || !mark.At.Before(r.createdAt(t, "late")) || mark.At.Before(r.createdAt(t, "a")) {
				t.Errorf("%v: the mark is %v, want it between the row that is chained and the one that waits", at, mark)
			}
		}
		// Then the relay sends it, and the bus loses it.
		r.publish(t)
		r.lose(t, "late")
		r.pass(t, 15*time.Minute)
		r.wantLog(t, resentLine(1))
		if got := r.unpublished(t); !slices.Equal(got, []string{"late"}) {
			t.Errorf("the rows that wait are %q, want the lost one", got)
		}

		if _, _, err := r.app.store.Outbox().DrainClaimed(t.Context(), false, 10, func(store.OutboxEvent) error { return store.ErrUnpublishable }); err != nil {
			t.Fatal(err)
		}
		now := r.pass(t, 20*time.Minute)
		if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).Truncate(time.Microsecond)) {
			t.Errorf("the mark is %v behind a row that was set aside, want two minutes before the pass", mark)
		}
		r.wantLog(t)
	})
}

// TestAuditGapsGivesUp pins the end of the tries: a record that was sent
// again three times and is still missing leaves one Error line and one lost
// record, and the mark goes on. A pass that runs while the record still
// waits for the relay is no try.
func TestAuditGapsGivesUp(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insert(t, "a", "never", "z")
		r.publish(t)
		r.lose(t, "never")
		r.chain(t)
		at := 3 * time.Minute
		for try := 1; try <= 3; try++ {
			r.pass(t, at)
			r.wantLog(t, resentLine(1))
			for range 4 { // the relay cannot publish for four passes
				at += time.Minute
				r.pass(t, at)
			}
			r.wantLog(t)
			if mark, _ := r.mark(t); !mark.At.Before(r.createdAt(t, "z")) {
				t.Errorf("try %d: the mark %v passed the row that was sent again", try, mark)
			}
			r.publish(t)
			r.lose(t, "never")
			at += time.Minute
		}
		r.wantCounts(t, 3, 0)

		now := r.pass(t, at)
		r.wantLog(t, gaveUpLine("never"))
		r.wantCounts(t, 3, 1)
		if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).Truncate(time.Microsecond)) {
			t.Errorf("the mark is %v, want it past the row that was given up", mark)
		}
		r.pass(t, at+5*time.Minute)
		r.wantLog(t)
		r.wantCounts(t, 3, 1)
		if got := r.chained(t); !slices.Equal(got, []string{"a", "z"}) {
			t.Errorf("audit_log holds %q", got)
		}
		if len(r.gaps.tries) != 0 {
			t.Errorf("%d tries stay in memory after the mark passed their rows", len(r.gaps.tries))
		}
	})
}

// TestAuditGapsHeldMark pins a pass over several batches with losses in more
// than one: it goes on through all of them, counts and logs them once, and
// stores a mark before the first row it sent again. A row given up behind
// that mark is read again and leaves no second line.
func TestAuditGapsHeldMark(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	r.gaps.batch = 2
	r.insert(t, "a", "b", "c", "d", "e", "f", "g")
	r.publish(t)
	r.lose(t, "c", "d", "g")
	r.chain(t)
	r.gaps.tries["g"] = gapTry{at: r.createdAt(t, "g"), sent: auditGapTries}

	r.pass(t, 3*time.Minute)
	r.wantLog(t, gaveUpLine("g"), resentLine(2))
	r.wantCounts(t, 2, 1)
	if got := r.unpublished(t); !slices.Equal(got, []string{"c", "d"}) {
		t.Errorf("the pass sent %q again, want c and d", got)
	}
	mark, _ := r.mark(t)
	if mark.At.Before(r.createdAt(t, "b")) || mark.At.After(r.createdAt(t, "c")) || mark.ID >= "c" {
		t.Errorf("the mark is %+v, want it after b and before c", mark)
	}

	r.publish(t)
	r.lose(t, "c")
	r.chain(t)
	r.pass(t, 8*time.Minute)
	r.wantLog(t, resentLine(1))
	r.wantCounts(t, 3, 1)
	r.publish(t)
	r.chain(t)
	r.pass(t, 13*time.Minute)
	r.wantLog(t)
	if got := r.chained(t); !slices.Equal(got, []string{"a", "b", "e", "f", "d", "c"}) {
		t.Errorf("audit_log holds %q", got)
	}
}

// TestAuditGapsFaults pins that a pass that the database or the bus ends
// leaves the mark and one Warn line, and that one that a stop ends leaves
// no line.
func TestAuditGapsFaults(t *testing.T) {
	t.Parallel()
	before := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
	tests := []struct {
		name string
		run  func(t *testing.T, r *gapRig)
		want []string
	}{
		{"the bus does not answer", func(t *testing.T, r *gapRig) {
			r.app.bus.Close()
			r.pass(t, 3*time.Minute)
		}, []string{compareFailedLine}},
		{"the mark does not read", func(t *testing.T, r *gapRig) {
			if err := r.app.store.Settings().Set(t.Context(), auditGapMarkKey, "not a mark"); err != nil {
				t.Fatal(err)
			}
			r.pass(t, 3*time.Minute)
			r.setMark(t, before)
		}, []string{compareFailedLine}},
		{"the time of the pass is up", func(t *testing.T, r *gapRig) {
			ctx, cancel := context.WithTimeout(t.Context(), 0)
			defer cancel()
			r.gaps.pass(ctx, time.Now().Add(3*time.Minute))
		}, []string{compareFailedLine}},
		{"strazad stops", func(t *testing.T, r *gapRig) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			r.gaps.pass(ctx, time.Now().Add(3*time.Minute))
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			r.insert(t, "a")
			r.publish(t)
			r.lose(t)
			r.setMark(t, before)
			tt.run(t, r)
			r.wantLog(t, tt.want...)
			r.wantCounts(t, 0, 0)
			if mark, _ := r.mark(t); !mark.At.Equal(before) {
				t.Errorf("the mark moved from %v to %v", before, mark)
			}
			if got := r.unpublished(t); len(got) != 0 {
				t.Errorf("the pass sent %q again", got)
			}
		})
	}
	t.Run("the database is closed", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, config.DriverSQLite)
		if err := r.app.store.Close(); err != nil {
			t.Fatal(err)
		}
		r.pass(t, 3*time.Minute)
		r.wantLog(t, compareFailedLine)
	})
}

// TestAuditGapsTwoReplicas pins that of two replicas on one database only
// the holder of the lease compares, and that the other goes on from the
// mark that the first one stored: it does not send again the record that the
// first one gave up, as one that starts from the beginning would.
func TestAuditGapsTwoReplicas(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverPostgres)
	r.insert(t, "given up", "b")
	r.publish(t)
	r.lose(t, "given up")
	r.chain(t)
	r.gaps.tries["given up"] = gapTry{at: r.createdAt(t, "given up"), sent: auditGapTries}
	second := r.app.newAuditGaps()
	second.holder = "strazad/b"
	r.release(t)
	t0 := time.Now().Add(auditGapAge) // so that the mark lands before the row c below
	pass := func(gaps *auditGaps, now time.Time) bool {
		return leasedPass(t.Context(), r.app.store.Leases(), leaseAuditGaps, gaps.holder, now, auditGapEvery,
			func(ctx context.Context) { gaps.pass(ctx, now) })
	}
	if !pass(r.gaps, t0) {
		t.Fatal("the first replica did not run")
	}
	r.wantLog(t, gaveUpLine("given up"))
	first, _ := r.mark(t)
	if pass(second, t0.Add(time.Minute)) {
		t.Error("the second replica ran beside the holder of the lease")
	}

	// The first replica dies, and its lease ends.
	r.insert(t, "c")
	r.publish(t)
	r.lose(t, "c")
	if !pass(second, t0.Add(auditGapEvery+leaseSlack+time.Second)) {
		t.Fatal("the second replica did not take over")
	}
	r.wantLog(t, resentLine(1))
	if got := r.unpublished(t); !slices.Equal(got, []string{"c"}) {
		t.Errorf("the second replica sent %q again, want c", got)
	}
	if mark, _ := r.mark(t); mark.At.Before(first.At) {
		t.Errorf("the second replica stored %v, before the mark %v of the first", mark, first)
	}
}

// TestRetentionKeepsWhatWasNotCompared pins that the retention deletes no
// published row before a pass found its record in audit_log: nothing before
// the first pass, and a lost record only once it was sent again and chained.
func TestRetentionKeepsWhatWasNotCompared(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		rows := func() []string {
			t.Helper()
			got, err := r.app.store.Outbox().ListRecent(t.Context(), 100)
			if err != nil {
				t.Fatal(err)
			}
			names := []string{}
			for _, e := range got {
				names = append(names, e.ID)
			}
			slices.Sort(names)
			return names
		}
		r.insert(t, "a", "lost", "z")
		r.publish(t)
		r.lose(t, "lost")
		r.chain(t)
		// The cutoff lies days after every row, so only the mark keeps them.
		prune := func() {
			t.Helper()
			if _, err := r.app.pruneOutbox(t.Context(), time.Now().Add(72*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}

		prune()
		if got := rows(); !slices.Equal(got, []string{"a", "lost", "z"}) {
			t.Errorf("before the first pass the retention left %q, want every row", got)
		}
		r.pass(t, 73*time.Hour)
		r.publish(t)
		prune()
		if got := rows(); !slices.Equal(got, []string{"lost", "z"}) {
			t.Errorf("the retention left %q, want the lost record and what follows it", got)
		}
		r.chain(t)
		r.pass(t, 74*time.Hour)
		prune()
		if got := rows(); len(got) != 0 {
			t.Errorf("the retention left %q after every record was chained", got)
		}
		if got := r.chained(t); !slices.Equal(got, []string{"a", "z", "lost"}) {
			t.Errorf("audit_log holds %q", got)
		}

		// A row younger than the cutoff stays, however far the mark is.
		r.insert(t, "young")
		r.publish(t)
		if n, err := r.app.pruneOutbox(t.Context(), time.Now().Add(-48*time.Hour)); err != nil || n != 0 {
			t.Errorf("the retention deleted %d rows younger than its cutoff, %v", n, err)
		}
	})
}

// TestAuditGapsLateRecord pins that a record which the chain consumer takes
// while the pass waits for it is not sent again.
func TestAuditGapsLateRecord(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insert(t, "a", "b", "c")
		r.publish(t)
		now := time.Now().Add(3 * time.Minute)
		done := make(chan struct{})
		go func() { defer close(done); r.gaps.pass(t.Context(), now) }()
		time.Sleep(500 * time.Millisecond)
		r.chain(t)
		<-done
		r.wantLog(t)
		r.wantCounts(t, 0, 0)
		if got := r.unpublished(t); len(got) != 0 {
			t.Errorf("the pass sent %q again, want nothing", got)
		}
		if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).Truncate(time.Microsecond)) {
			t.Errorf("the mark is %v, want two minutes before the pass", mark)
		}
	})
}

// TestAuditGapsLongOutbox pins that a pass whose time is up ends after the
// batch it is in, stores how far it came, asks for the next one at once and
// says nothing, so the passes after it get through an outbox that is too
// large for one.
func TestAuditGapsLongOutbox(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	r.insert(t, "a", "b", "c", "d", "e")
	r.publish(t)
	r.chain(t)
	r.gaps.batch, r.gaps.longest = 2, 0
	for _, want := range []string{"b", "d"} {
		if !r.gaps.pass(t.Context(), time.Now().Add(3*time.Minute)) {
			t.Errorf("the pass that ended at row %s does not say that rows are left", want)
		}
		if mark, _ := r.mark(t); mark.ID != want || !mark.At.Equal(r.createdAt(t, want)) {
			t.Errorf("the mark is %+v, want it at row %s", mark, want)
		}
	}
	now := time.Now().Add(3 * time.Minute)
	if r.gaps.pass(t.Context(), now) {
		t.Error("the pass that reached the end says that rows are left")
	}
	if mark, _ := r.mark(t); !mark.At.Equal(now.Add(-auditGapAge).Truncate(time.Microsecond)) {
		t.Errorf("the mark is %+v after the last batch, want two minutes before the pass", mark)
	}
	r.wantLog(t)
}
