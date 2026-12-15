package spine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/strazahq/straza/internal/store"
)

// readyOutbox is an in-memory outbox whose DrainClaimed answers as the
// store's does: it claims rows in order, a publish error ends the batch and
// the rows published before it are marked, a row the bus can never carry is
// set aside, and a mark that fails answers no rows and the error, so the
// rows of that batch stay unpublished although the bus took them.
type readyOutbox struct {
	store.OutboxRepo
	rows      []store.OutboxEvent
	markFails bool
}

func (o *readyOutbox) DrainClaimed(_ context.Context, controlOnly bool, limit int, publish func(store.OutboxEvent) error) (int, []store.OutboxEvent, error) {
	var ok, aside []int
	var pubErr error
	claimed := 0
	for i, e := range o.rows {
		if e.Published || e.Attempts < 0 || (controlOnly && strings.HasPrefix(e.Subject, "straza.audit.")) {
			continue
		}
		if claimed == limit {
			break
		}
		claimed++
		err := publish(e)
		if errors.Is(err, store.ErrUnpublishable) {
			aside = append(aside, i)
			continue
		}
		if err != nil {
			pubErr = err
			break
		}
		ok = append(ok, i)
	}
	if len(ok)+len(aside) == 0 {
		return 0, nil, pubErr
	}
	if o.markFails {
		return 0, nil, errors.New("disk I/O error")
	}
	var set []store.OutboxEvent
	for _, i := range aside {
		o.rows[i].Attempts = -1
		set = append(set, o.rows[i])
	}
	for _, i := range ok {
		o.rows[i].Published = true
	}
	return len(ok), set, pubErr
}

type readyStore struct {
	store.Store
	out *readyOutbox
}

func (s readyStore) Outbox() store.OutboxRepo { return s.out }

// readyBus answers each publish as the current step says: it refuses every
// publish while down, takes only the first take publishes of a drain when
// take is above zero, refuses the subjects that start with refuse, and
// refuses those that start with tooLarge as over its max payload. during
// runs before each publish, so a test can move the clock within a pass.
type readyBus struct {
	down             bool
	take, taken      int
	refuse, tooLarge string
	during           func()
	publishes        int
}

func (b *readyBus) Publish(_ context.Context, subject string, _ []byte) error {
	if b.during != nil {
		b.during()
	}
	switch {
	case b.tooLarge != "" && strings.HasPrefix(subject, b.tooLarge):
		return nats.ErrMaxPayload
	case b.down, b.refuse != "" && strings.HasPrefix(subject, b.refuse), b.take > 0 && b.taken == b.take:
		return errors.New("nats: no response from stream")
	}
	b.taken++
	b.publishes++
	return nil
}

func (b *readyBus) MaxPayload() int64 { return 1 << 20 }

// readyStep is one drain of the relay: the clock when it starts, the rows
// queued before it, what the bus and the mark do in it, and whether the
// relay's check answers ready after it.
type readyStep struct {
	at        time.Duration
	queue     []string
	down      bool
	take      int
	refuse    string
	tooLarge  string
	markFails bool
	// elsewhere marks every queued row published before the drain, as
	// another replica that drained them does.
	elsewhere bool
	// tick moves the clock on each publish, and the check must answer ready
	// at each of them.
	tick time.Duration
	want bool
}

// TestRelayReady pins the relay's readiness check on a clock the test moves:
// a lane that fails on every pass for 30 seconds without marking a row turns
// it, a lane that marks a row or ends a pass with no error turns it back, a
// long pass is never timed, a pass the budget holds back neither starts nor
// ends a run of failures, and a row the bus takes but the store never marks
// counts as failed.
func TestRelayReady(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	audit3 := []string{"straza.audit.tool", "straza.audit.prompt", "straza.audit.reply"}
	tests := []struct {
		name     string
		rate     int64
		size     int
		steps    []readyStep
		wantHeld bool
		// wantPublishes is the least number of publishes the bus took.
		wantPublishes int
	}{
		{
			name: "a pass that runs 50 seconds with no error stays ready",
			steps: []readyStep{
				{at: 0, queue: repeat("straza.audit.tool", 50), tick: time.Second, want: true},
				{at: 51 * time.Second, want: true},
			},
			wantPublishes: 50,
		},
		{
			name: "every publish fails for 31 seconds",
			steps: []readyStep{
				{at: 0, queue: append(audit3, "straza.revocation.session"), down: true, want: true},
				{at: 29 * time.Second, down: true, want: true},
				{at: 30 * time.Second, down: true, want: false},
				{at: 31 * time.Second, down: true, want: false},
			},
		},
		{
			name: "every mark fails for 31 seconds",
			steps: []readyStep{
				{at: 0, queue: audit3, markFails: true, want: true},
				{at: 15 * time.Second, markFails: true, want: true},
				{at: 31 * time.Second, markFails: true, want: false},
			},
			wantPublishes: 9,
		},
		{
			name: "a row the bus always refuses as too large, beside rows that succeed, stays ready",
			steps: []readyStep{
				{at: 0, queue: []string{"straza.audit.tool", "straza.audit.big", "straza.audit.tool"}, tooLarge: "straza.audit.big", want: true},
				{at: 15 * time.Second, queue: []string{"straza.audit.big", "straza.audit.tool"}, tooLarge: "straza.audit.big", want: true},
				{at: 31 * time.Second, queue: []string{"straza.audit.tool", "straza.audit.big"}, tooLarge: "straza.audit.big", want: true},
				{at: 61 * time.Second, queue: []string{"straza.audit.big"}, tooLarge: "straza.audit.big", want: true},
			},
			wantPublishes: 4,
		},
		{
			name: "a bus that refuses one publish in each pass, after rows that succeed, stays ready",
			steps: []readyStep{
				{at: 0, queue: audit3, take: 2, want: true},
				{at: 15 * time.Second, queue: audit3, take: 2, want: true},
				{at: 31 * time.Second, queue: audit3, take: 2, want: true},
				{at: 61 * time.Second, queue: audit3, take: 2, want: true},
			},
			wantPublishes: 8,
		},
		{
			name: "a row that always fails at the head of its lane holds the rows behind it",
			steps: []readyStep{
				{at: 0, queue: []string{"straza.audit.bad", "straza.audit.tool"}, refuse: "straza.audit.bad", want: true},
				{at: 15 * time.Second, queue: []string{"straza.audit.tool"}, refuse: "straza.audit.bad", want: true},
				{at: 31 * time.Second, queue: []string{"straza.audit.tool"}, refuse: "straza.audit.bad", want: false},
			},
		},
		{
			name: "the control lane healthy while the bulk lane fails for 31 seconds",
			steps: []readyStep{
				{at: 0, queue: []string{"straza.audit.tool", "straza.revocation.session"}, refuse: "straza.audit.", want: true},
				{at: 15 * time.Second, queue: []string{"straza.policy.updated"}, refuse: "straza.audit.", want: true},
				{at: 31 * time.Second, queue: []string{"straza.revocation.session"}, refuse: "straza.audit.", want: false},
			},
			wantPublishes: 3,
		},
		{
			name: "a pass that the budget holds back for 31 seconds stays ready",
			rate: 1000, size: 700, // 128 rows of 700 bytes: the bucket owes 88.6 seconds
			steps: []readyStep{
				{at: 0, queue: repeat("straza.audit.tool", 128), want: true},
				{at: 15 * time.Second, queue: audit3, want: true},
				{at: 31 * time.Second, queue: audit3, want: true},
				{at: 61 * time.Second, queue: audit3, want: true},
			},
			wantHeld:      true,
			wantPublishes: 128,
		},
		{
			// Each failed batch costs 16 MiB of an 8 MiB budget, so every
			// other pass is held back, and a pass held back leaves the run.
			name: "every mark fails for 31 seconds with rows of 128 KiB, while the budget holds back every other pass",
			rate: 8 << 20, size: 128 << 10,
			steps: append([]readyStep{{at: 0, queue: repeat("straza.audit.prompt", 128), markFails: true, want: true}},
				eachSecond(1, 31, readyStep{markFails: true}, 30*time.Second)...),
			wantHeld:      true,
			wantPublishes: 16 * 128,
		},
		{
			name: "after a 503, the first marked row turns it back",
			steps: []readyStep{
				{at: 0, queue: audit3, down: true, want: true},
				{at: 31 * time.Second, down: true, want: false},
				{at: 32 * time.Second, take: 1, want: true},
			},
			wantPublishes: 1,
		},
		{
			name: "after a 503, the first clean pass turns it back",
			steps: []readyStep{
				{at: 0, queue: audit3, down: true, want: true},
				{at: 31 * time.Second, down: true, want: false},
				{at: 32 * time.Second, want: true},
			},
			wantPublishes: 3,
		},
		{
			name: "after a 503, a pass that finds no row turns it back, as when another replica published them",
			steps: []readyStep{
				{at: 0, queue: audit3, down: true, want: true},
				{at: 31 * time.Second, down: true, want: false},
				{at: 32 * time.Second, elsewhere: true, down: true, want: true},
			},
		},
		{
			name: "after a 503, a pass that sets every row aside turns it back",
			steps: []readyStep{
				{at: 0, queue: []string{"straza.audit.big"}, down: true, want: true},
				{at: 31 * time.Second, down: true, want: false},
				{at: 32 * time.Second, tooLarge: "straza.audit.big", want: true},
			},
		},
		{
			name: "after a 503, rows the bus takes and the store never marks keep it",
			steps: []readyStep{
				{at: 0, queue: audit3, down: true, want: true},
				{at: 31 * time.Second, down: true, want: false},
				{at: 32 * time.Second, markFails: true, want: false},
				{at: 90 * time.Second, markFails: true, want: false},
			},
			wantPublishes: 6,
		},
		{
			name: "a lane that recovers and fails again starts a new run of failures",
			steps: []readyStep{
				{at: 0, queue: audit3, down: true, want: true},
				{at: 20 * time.Second, down: true, want: true},
				{at: 21 * time.Second, want: true},
				{at: 22 * time.Second, queue: audit3, down: true, want: true},
				{at: 51 * time.Second, down: true, want: true},
				{at: 52 * time.Second, down: true, want: false},
			},
			wantPublishes: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rate := tt.rate
			if rate == 0 {
				rate = RelayBudget(math.MaxInt64)
			}
			size := max(tt.size, 16)
			out := &readyOutbox{}
			bus := &readyBus{}
			r := NewRelay(readyStore{out: out}, bus, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, rate)
			now := t0
			r.now = func() time.Time { return now }
			ctx := context.Background()
			for i, s := range tt.steps {
				now = t0.Add(s.at)
				if s.elsewhere {
					for j := range out.rows {
						out.rows[j].Published = true
					}
				}
				for _, subj := range s.queue {
					out.rows = append(out.rows, store.OutboxEvent{Subject: subj, CE: strings.Repeat("x", size)})
				}
				out.markFails = s.markFails
				bus.down, bus.take, bus.taken, bus.refuse, bus.tooLarge, bus.during = s.down, s.take, 0, s.refuse, s.tooLarge, nil
				var notReadyDuring int
				if s.tick > 0 {
					bus.during = func() {
						now = now.Add(s.tick)
						if r.Ping(ctx) != nil {
							notReadyDuring++
						}
					}
				}
				r.drain(ctx)
				if notReadyDuring > 0 {
					t.Fatalf("step %d: the check failed %d times during a pass with no error", i, notReadyDuring)
				}
				if got := r.Ping(ctx) == nil; got != s.want {
					t.Fatalf("step %d at %v: ready = %v, want %v (check: %v)", i, s.at, got, s.want, r.Ping(ctx))
				}
			}
			if r.Held() != tt.wantHeld {
				t.Fatalf("Held() = %v, want %v", r.Held(), tt.wantHeld)
			}
			if bus.publishes < tt.wantPublishes {
				t.Fatalf("the bus took %d publishes, want at least %d", bus.publishes, tt.wantPublishes)
			}
		})
	}
}

// eachSecond answers step s once a second from second first to second last,
// ready before readyUntil and not ready from then on.
func eachSecond(first, last int, s readyStep, readyUntil time.Duration) []readyStep {
	var out []readyStep
	for sec := first; sec <= last; sec++ {
		s.at = time.Duration(sec) * time.Second
		s.want = s.at < readyUntil
		out = append(out, s)
	}
	return out
}

// repeat answers n copies of subject.
func repeat(subject string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = subject
	}
	return out
}
