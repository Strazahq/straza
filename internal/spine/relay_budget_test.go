package spine

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// budgetOutbox is an in-memory outbox whose DrainClaimed claims and
// publishes rows in order as the store's does. It counts the bulk claims, so
// a bulk pass that the budget held back shows as a pass with no claim.
type budgetOutbox struct {
	store.OutboxRepo
	rows       []store.OutboxEvent
	bulkClaims int
}

func (o *budgetOutbox) DrainClaimed(_ context.Context, controlOnly bool, limit int, publish func(store.OutboxEvent) error) (int, []store.OutboxEvent, error) {
	if !controlOnly {
		o.bulkClaims++
	}
	n := 0
	for i := range o.rows {
		e := &o.rows[i]
		if e.Published || (controlOnly && strings.HasPrefix(e.Subject, "straza.audit.")) {
			continue
		}
		if n == limit {
			break
		}
		if err := publish(*e); err != nil {
			return n, nil, err
		}
		e.Published = true
		n++
	}
	return n, nil, nil
}

// add appends count bulk rows of size bytes each, numbered from the rows
// already held, so the bus's record of subjects shows their order.
func (o *budgetOutbox) add(count, size int) {
	ce := strings.Repeat("x", size)
	for range count {
		o.rows = append(o.rows, store.OutboxEvent{Subject: fmt.Sprintf("straza.audit.r%05d", len(o.rows)), CE: ce})
	}
}

type budgetStore struct {
	store.Store
	out *budgetOutbox
}

func (s budgetStore) Outbox() store.OutboxRepo { return s.out }

// budgetRelay builds a relay over an in-memory outbox with rate bytes a
// second, a clock the test moves and a log the test reads.
func budgetRelay(rate int64) (*Relay, *budgetOutbox, *fakeBus, *time.Time, *bytes.Buffer) {
	out := &budgetOutbox{}
	bus := &fakeBus{}
	var log bytes.Buffer
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewRelay(budgetStore{out: out}, bus, slog.New(slog.NewTextHandler(&log, nil)), nil, rate)
	r.now = func() time.Time { return now }
	return r, out, bus, &now, &log
}

const holdBackWarn = "The relay is holding audit records back, because more bytes arrived than its budget for one second. " +
	"They wait in the database, are chained in order, and none is lost. " +
	"Until it catches up, audit uploads get 429 and the clients send them again. " +
	"The budget is one fiftieth of Go's memory limit, or 8 MiB a second without one, " +
	"so a higher memory limit on strazad's container or a GOMEMLIMIT setting raises it. " +
	"If the fleet did not grow, look at the newest audit records for a session that uploads large ones."

// holdBackLines counts the relay's Warn lines for a bulk pass held back,
// each with the budget rate.
func holdBackLines(t *testing.T, log *bytes.Buffer, rate int64) int {
	t.Helper()
	n := 0
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.Contains(line, holdBackWarn) {
			if !strings.Contains(line, "level=WARN") || !strings.Contains(line, fmt.Sprintf("budgetBytesPerSecond=%d", rate)) {
				t.Fatalf("hold-back line is not a Warn with budgetBytesPerSecond=%d: %s", rate, line)
			}
			n++
		}
	}
	return n
}

// TestRelayBudget pins the bulk pass's byte budget, step by step on a clock
// the test moves: ordinary load publishes with no pass held back, a pass
// over budget holds the next bulk passes back until the clock earned the
// bytes again and then goes on in order, Held says so after every pass, and
// the Warn comes at most once a minute however many passes are held back.
func TestRelayBudget(t *testing.T) {
	type step struct {
		advance       time.Duration
		wantPublished int
		wantWarns     int
		wantHeld      bool
	}
	tests := []struct {
		name       string
		rate       int64
		rows, size int
		// clockStep moves the clock on each read, so a long drain spends time.
		clockStep  time.Duration
		steps      []step
		wantClaims int
	}{
		{
			name: "ordinary load is not held back", rate: RelayBudget(math.MaxInt64),
			rows: 12000, size: 700, clockStep: 5 * time.Millisecond,
			steps:      []step{{0, 12000, 0, false}},
			wantClaims: 94,
		},
		{
			name: "big rows are held back and then go on in order", rate: 1 << 20,
			rows: 300, size: 256 << 10,
			steps: []step{
				{0, 128, 1, true},                 // one batch takes the bucket 31 MiB below zero, and the pass ends with a Warn
				{0, 128, 1, true},                 // the same instant: held back, no second Warn
				{30 * time.Second, 128, 1, true},  // 1 MiB still owed
				{time.Second, 128, 1, true},       // the bucket at exactly zero still holds back
				{time.Millisecond, 256, 1, true},  // above zero: the next batch in order, then held back within the Warn's minute
				{60 * time.Second, 300, 1, false}, // the bucket is full again and the rest publishes with no hold
			},
			wantClaims: 3,
		},
		{
			name: "the Warn comes at most once a minute", rate: 1000,
			rows: 128, size: 700, // 89,600 bytes: the bucket owes 88.6 seconds
			steps: []step{
				{0, 128, 1, true},
				{time.Second, 128, 1, true},
				{time.Second, 128, 1, true},
				{57 * time.Second, 128, 1, true},
				{time.Second, 128, 2, true}, // a minute after the first Warn, still owed
				{time.Second, 128, 2, true},
			},
			wantClaims: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, out, bus, now, log := budgetRelay(tt.rate)
			if tt.clockStep > 0 {
				r.now = func() time.Time { *now = now.Add(tt.clockStep); return *now }
			}
			out.add(tt.rows, tt.size)
			for i, s := range tt.steps {
				*now = now.Add(s.advance)
				r.drain(context.Background())
				got := bus.subjects()
				if len(got) != s.wantPublished {
					t.Fatalf("step %d: published %d rows, want %d", i, len(got), s.wantPublished)
				}
				if n := holdBackLines(t, log, tt.rate); n != s.wantWarns {
					t.Fatalf("step %d: %d hold-back Warn lines, want %d:\n%s", i, n, s.wantWarns, log.String())
				}
				if r.Held() != s.wantHeld {
					t.Fatalf("step %d: Held() = %v, want %v", i, r.Held(), s.wantHeld)
				}
			}
			for i, subj := range bus.subjects() {
				if want := fmt.Sprintf("straza.audit.r%05d", i); subj != want {
					t.Fatalf("publish order[%d] = %s, want %s", i, subj, want)
				}
			}
			if out.bulkClaims != tt.wantClaims {
				t.Fatalf("bulk claims = %d, want %d", out.bulkClaims, tt.wantClaims)
			}
		})
	}
}

// TestRelayBudgetSparesControl pins that control rows are never held back
// and never charged. A revocation and a policy change publish while the
// bucket is far below zero, the bucket owes as much after them as before,
// and the bulk row queued with them waits. A control row that the bulk pass
// claims costs nothing either, and only the audit row beside it is charged.
func TestRelayBudgetSparesControl(t *testing.T) {
	t.Run("the control pass while the bucket is below zero", func(t *testing.T) {
		r, out, bus, _, log := budgetRelay(1 << 20)
		out.add(128, 256<<10)
		r.drain(context.Background())
		owed := r.tokens
		if owed >= 0 || !r.Held() {
			t.Fatalf("bucket = %d and Held() = %v after a pass of 32 MiB, want below zero and held", owed, r.Held())
		}

		out.rows = append(out.rows,
			store.OutboxEvent{Subject: "straza.audit.tool", CE: `{"id":"bulk"}`},
			store.OutboxEvent{Subject: "straza.revocation.session", CE: `{"id":"rev"}`},
			store.OutboxEvent{Subject: "straza.policy.updated", CE: `{"id":"pol"}`},
		)
		r.drain(context.Background())
		got := bus.subjects()
		if len(got) != 130 || got[128] != "straza.revocation.session" || got[129] != "straza.policy.updated" {
			t.Fatalf("published after the control pass: %v, want the revocation and the policy change only", got[128:])
		}
		if r.tokens != owed {
			t.Fatalf("bucket = %d after the control pass, want %d: control rows are never charged", r.tokens, owed)
		}
		if n := holdBackLines(t, log, 1<<20); n != 1 {
			t.Fatalf("%d hold-back Warn lines, want 1", n)
		}
	})
	t.Run("a control row the bulk pass claims", func(t *testing.T) {
		r, out, bus, _, _ := budgetRelay(1 << 20)
		audit := `{"id":"bulk","data":"` + strings.Repeat("x", 1000) + `"}`
		out.rows = append(out.rows,
			store.OutboxEvent{Subject: "straza.revocation.session", CE: `{"id":"rev"}`},
			store.OutboxEvent{Subject: "straza.audit.tool", CE: audit},
		)
		r.drainPass(context.Background(), false)
		if got := bus.subjects(); len(got) != 2 {
			t.Fatalf("the bulk pass published %v, want the revocation and the audit row", got)
		}
		if want := int64(1<<20 - len(audit)); r.tokens != want {
			t.Fatalf("bucket = %d after the bulk pass, want %d: only the audit row is charged", r.tokens, want)
		}
	})
}

// TestRelayBudgetClock pins the bucket's refill on an injected clock: it
// earns the rate per second, holds at most one second of rate, ignores a
// clock that jumps backward, and neither overflows nor overfills after a
// long idle.
func TestRelayBudgetClock(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	type step struct {
		at     time.Duration // from t0
		want   int64
		wantOK bool
	}
	tests := []struct {
		name  string
		rate  int64
		fresh bool  // a relay as NewRelay built it, with no refill yet
		start int64 // the bucket at t0 otherwise
		steps []step
	}{
		{name: "a fresh relay starts with one second of budget", rate: 1 << 20, fresh: true,
			steps: []step{{0, 1 << 20, true}}},
		{name: "half a second earns half the rate", rate: 1 << 20,
			steps: []step{{500 * time.Millisecond, 512 << 10, true}}},
		{name: "the bucket holds at most one second of rate", rate: 1 << 20,
			steps: []step{{10 * time.Second, 1 << 20, true}}},
		{name: "a bucket at zero holds back", rate: 1 << 20,
			steps: []step{{0, 0, false}}},
		{name: "a clock that jumps backward adds and removes nothing", rate: 1 << 20, start: -1000,
			steps: []step{{-10 * time.Second, -1000, false}, {-9 * time.Second, (1 << 20) - 1000, true}}},
		{name: "a long idle in debt stops at one second of rate", rate: 1 << 20, start: -(1 << 40),
			steps: []step{{1000 * time.Hour, 1 << 20, true}}},
		{name: "the largest idle at the largest rate does not overflow", rate: math.MaxInt64 / 50, start: -(1 << 40),
			steps: []step{{time.Duration(math.MaxInt64), math.MaxInt64 / 50, true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _, _, _, _ := budgetRelay(tt.rate)
			if !tt.fresh {
				r.tokens, r.last = tt.start, t0
			}
			for i, s := range tt.steps {
				ok := r.refill(t0.Add(s.at))
				if r.tokens != s.want || ok != s.wantOK {
					t.Fatalf("step %d: bucket = %d, %v, want %d, %v", i, r.tokens, ok, s.want, s.wantOK)
				}
			}
		})
	}
}

// TestRelayBudgetForLimit pins the relay's budget for Go's memory limit.
func TestRelayBudgetForLimit(t *testing.T) {
	tests := []struct {
		name    string
		goLimit int64
		want    int64
	}{
		{"no limit", math.MaxInt64, 8 << 20},
		{"409 MiB, four fifths of 512 MiB", (512 << 20) / 5 * 4, (512 << 20) / 5 * 4 / 50},
		{"3.2 GiB, four fifths of 4 GiB", (4 << 30) / 5 * 4, (4 << 30) / 5 * 4 / 50},
		{"a tiny limit", 10 << 20, 1 << 20},
		{"a limit of zero", 0, 1 << 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RelayBudget(tt.goLimit); got != tt.want {
				t.Fatalf("RelayBudget(%d) = %d, want %d", tt.goLimit, got, tt.want)
			}
		})
	}
}
