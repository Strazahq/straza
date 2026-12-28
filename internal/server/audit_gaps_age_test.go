package server

import (
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
)

// comparedAge answers straza_audit_compared_age_seconds as a scrape reads it,
// and false when the scrape does not hold it.
func (r *gapRig) comparedAge(t *testing.T) (time.Duration, bool) {
	t.Helper()
	families, err := r.app.metrics.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "straza_audit_compared_age_seconds" {
			return time.Duration(f.GetMetric()[0].GetGauge().GetValue() * float64(time.Second)), true
		}
	}
	return 0, false
}

// compareLateLine is the line about a comparison that is age behind.
func compareLateLine(age string) string {
	return "WARN strazad has not been able to compare the audit records it sent with the audit log for " + age +
		". Either records still wait for NATS, or the audit log is behind. " +
		"Until then strazad keeps the copies in events_outbox, so that table grows. " +
		"If this line repeats, check that NATS answers and the load on Postgres."
}

// TestAuditGapsAge pins the two signs of a comparison that falls behind: the
// gauge, which grows between two passes on its own, and the Warn line once the
// age passes an hour, at most once an hour.
func TestAuditGapsAge(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		mark time.Duration // how old the stored mark is at the first pass, 0 for none
	}{
		{"a mark that stays", 50 * time.Minute},
		{"nothing compared yet", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			r.gaps.wait = 0
			r.insert(t, "a")
			r.publish(t) // and no chain consumer runs, so the chain is behind
			if _, found := r.comparedAge(t); found {
				t.Error("the age is exported before the first pass")
			}
			first := time.Now().Add(3 * time.Minute)
			if tt.mark > 0 {
				r.setMark(t, first.Add(-tt.mark))
			}
			at := func(age time.Duration) { r.gaps.pass(t.Context(), first.Add(age-tt.mark)) }
			at(tt.mark)
			at(59 * time.Minute)
			r.wantLog(t)
			at(65 * time.Minute)
			r.wantLog(t, compareLateLine("1h5m0s"))
			at(70 * time.Minute)
			at(124 * time.Minute)
			r.wantLog(t)
			at(125*time.Minute + 20*time.Second)
			r.wantLog(t, compareLateLine("2h5m0s"))

			// The scrape reads the age against the clock, which stands at the
			// start of the test for the pass times above.
			want := max(0, tt.mark-3*time.Minute)
			if age, found := r.comparedAge(t); !found || age < want || age > want+time.Minute {
				t.Errorf("the exported age is %v, %v, want about %v", age, found, want)
			}
			r.chain(t)
			r.pass(t, 0)
			if age, _ := r.comparedAge(t); age < auditGapAge || age > auditGapAge+time.Minute {
				t.Errorf("the age after the chain caught up is %v, want two minutes", age)
			}
			r.wantLog(t)
		})
	}
}

// TestAuditGapsAgeNeedsTheLease pins that only the replica that has the lease
// exports the age, so one that lost it leaves no old value on its scrape.
func TestAuditGapsAgeNeedsTheLease(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	now := time.Now()
	r.release(t)
	steps := []struct {
		name, holder string
		after        time.Duration
		want         bool
	}{
		{"the first turn", "strazad/a", 0, true},
		{"another replica has the lease", "strazad/b", time.Minute, false},
		{"the lease again", "strazad/a", 2 * time.Minute, true},
	}
	for _, st := range steps {
		r.gaps.holder = st.holder
		r.gaps.turn(t.Context(), now.Add(st.after))
		if _, found := r.comparedAge(t); found != st.want {
			t.Errorf("%s: the age is exported = %v, want %v", st.name, found, st.want)
		}
	}
}

// TestAuditGapsAgeOfAnOldLoss pins that a pass which found an old loss and
// sent it again says that alone: the mark is old because of the loss, and
// neither NATS nor the chain is behind.
func TestAuditGapsAgeOfAnOldLoss(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	r.insert(t, "old", "b")
	r.publish(t)
	r.lose(t, "old")
	r.chain(t)
	r.pass(t, 47*time.Hour)
	r.wantLog(t, resentLine(1))
}

// TestAuditGapsFirstPass pins that the first pass of a replica does not log
// the age of the mark. At a start a record of long ago may still wait for the
// relay, for example after an upgrade or a long stop, and the pass ends
// before it, although the relay sends it a moment later. The second pass logs
// the age when the record still waits. A replica that got the lease only an
// hour after its start logs it at once, because the comparison had that hour.
// The gauge is exported from the first pass on in every case.
func TestAuditGapsFirstPass(t *testing.T) {
	t.Parallel()
	const old = 47*time.Hour + 50*time.Minute
	tests := []struct {
		name string
		due  time.Duration // how long the replica runs at its first pass
		sent bool          // whether the relay sends the record after that pass
		// first and second are the lines of the two passes.
		first, second []string
	}{
		{"the relay sends the record", 0, true, nil, nil},
		{"the record still waits", 0, false, nil, []string{compareLateLine("47h55m0s")}},
		{"a first pass just under an hour after the start", time.Hour - time.Second, false, nil, []string{compareLateLine("47h55m0s")}},
		{"a first pass an hour after the start", time.Hour, false, []string{compareLateLine("47h50m0s")}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			r.insert(t, "old")
			first := time.Now().Add(old)
			r.gaps.started = first.Add(-tt.due)
			r.gaps.pass(t.Context(), first)
			r.wantLog(t, tt.first...)
			if _, found := r.comparedAge(t); !found {
				t.Error("the age is not exported after the first pass")
			}
			if tt.sent {
				r.publish(t)
				r.chain(t)
			}
			r.gaps.pass(t.Context(), first.Add(auditGapEvery))
			r.wantLog(t, tt.second...)
		})
	}
}
