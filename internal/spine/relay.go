// Package spine runs the event-spine background workers: the
// transactional-outbox relay (DB → JetStream, at-least-once) and the audit
// consumer (JetStream → hash-chained audit_log). Both are idempotent so a
// crash between "tx committed" and "published" loses nothing and duplicates
// nothing.
package spine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/strazahq/straza/internal/store"
)

// publisher is the Bus methods the relay uses, as an interface so tests
// can fail specific subjects (e.g. "the audit stream's disk is full").
type publisher interface {
	Publish(ctx context.Context, subject string, data []byte) error
	MaxPayload() int64
}

// Relay drains the events_outbox into JetStream: publish each event, then
// mark it published. A kill between publish and mark re-publishes on restart;
// consumers dedupe by CloudEvent id.
type Relay struct {
	store store.Store
	bus   publisher
	log   *slog.Logger
	tick  time.Duration
	batch int
	// setAside is called once for each row the relay sets aside.
	setAside func()

	// The bulk pass's byte budget, a token bucket that only Run's goroutine
	// touches: rate bytes a second, tokens held now, last refill and last
	// hold-back Warn by the clock now.
	rate     int64
	tokens   int64
	last     time.Time
	warnedAt time.Time
	now      func() time.Time
	// held is the outcome of the last budget check. Only Run's goroutine
	// writes it, and the upload route reads it through Held.
	held atomic.Bool

	wake chan struct{}
}

// NewRelay builds the outbox relay. bus is *events.Bus in production,
// setAside, which may be nil, counts each row the relay sets aside, and
// budget is the bulk pass's bytes a second (RelayBudget).
func NewRelay(st store.Store, bus publisher, log *slog.Logger, setAside func(), budget int64) *Relay {
	return &Relay{store: st, bus: bus, log: log, tick: time.Second, batch: 128, setAside: setAside,
		rate: budget, tokens: budget, now: time.Now, wake: make(chan struct{}, 1)}
}

// RelayBudget answers the relay's budget in bytes a second for audit and
// capture records, for Go's memory limit goLimit: 8 MiB when no limit is in
// effect (math.MaxInt64), otherwise one fiftieth of the limit, and never
// less than 1 MiB. The in-process bus keeps in memory what it was handed
// for some seconds, so a budget bound to the limit keeps that below it.
func RelayBudget(goLimit int64) int64 {
	if goLimit == math.MaxInt64 {
		return 8 << 20
	}
	return max(goLimit/50, 1<<20)
}

// Held reports whether the bulk pass is waiting for its budget, so the
// upload route can answer 429 until the relay caught up. It is safe to call
// from any goroutine.
func (r *Relay) Held() bool { return r.held.Load() }

// Nudge asks the relay to drain now (best-effort; never blocks).
func (r *Relay) Nudge() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run drains on a ticker (and on Nudge) until ctx is done.
func (r *Relay) Run(ctx context.Context) {
	t := time.NewTicker(r.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.drain(ctx)
		case <-r.wake:
			r.drain(ctx)
		}
	}
}

// drain publishes all currently-unpublished events in two passes: CONTROL
// events first (revocations, policy, identity, apps), then bulk
// audit/capture. A stalled or full audit stream must never head-of-line block
// the kill switch behind transcript turns. Cross-class FIFO is not
// load-bearing (the classes land on different streams with independent
// consumers), and order WITHIN each class is preserved.
func (r *Relay) drain(ctx context.Context) {
	r.drainPass(ctx, true)
	r.drainPass(ctx, false)
}

// drainPass drains one class through the store's claimed drain:
// claim, publish, mark: one transaction per batch, SKIP LOCKED on Postgres,
// so replicas take disjoint batches and share the work instead of
// re-publishing each other's rows. A publish failure ends the pass; the
// already-published rows are marked, the rest retry next tick. A row larger
// than the bus's maximum payload is the one failure no retry can heal, so
// it is set aside and the pass goes on (setAsideRow).
//
// The bulk pass spends the byte budget: it ends while the bucket is at or
// below zero, and each audit row it published costs its bytes. One batch may
// take the bucket far below zero, and later bulk passes wait until it
// refilled. Control rows cost nothing in either pass, and the control pass is
// never held back, so a revocation or a policy change is published while the
// budget is used up.
func (r *Relay) drainPass(ctx context.Context, controlOnly bool) {
	for {
		if !controlOnly {
			now := r.now()
			ok := r.refill(now)
			r.held.Store(!ok)
			if !ok {
				r.holdBack(now)
				return
			}
		}
		n, aside, err := r.store.Outbox().DrainClaimed(ctx, controlOnly, r.batch, func(e store.OutboxEvent) error {
			pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			err := r.bus.Publish(pubCtx, e.Subject, []byte(e.CE))
			if errors.Is(err, nats.ErrMaxPayload) {
				return fmt.Errorf("%w: %w", store.ErrUnpublishable, err)
			}
			if err == nil && strings.HasPrefix(e.Subject, "straza.audit.") {
				r.tokens -= int64(len(e.CE))
			}
			return err
		})
		for _, e := range aside {
			r.setAsideRow(e)
		}
		if err != nil {
			r.log.Warn("relay: drain", "control", controlOnly, "err", err)
			return
		}
		if n+len(aside) < r.batch {
			return // pass drained (or a claim raced another pod; next tick)
		}
	}
}

// refill adds to the bucket the rate for the time from the last refill to
// now, up to one second of rate, and reports whether the bucket is above
// zero. A clock that went backward adds nothing and moves the last refill
// to now. The sum runs in float64, so a long idle cannot overflow it.
func (r *Relay) refill(now time.Time) bool {
	if elapsed := now.Sub(r.last); elapsed > 0 {
		if earned := float64(r.rate) * elapsed.Seconds(); earned >= float64(r.rate-r.tokens) {
			r.tokens = r.rate
		} else {
			r.tokens += int64(earned)
		}
	}
	r.last = now
	return r.tokens > 0
}

// holdBack logs that the bulk pass held records back, at most once a minute.
func (r *Relay) holdBack(now time.Time) {
	if !r.warnedAt.IsZero() && now.Sub(r.warnedAt) < time.Minute {
		return
	}
	r.warnedAt = now
	r.log.Warn("The relay is holding audit records back, because more bytes arrived than its budget for one second. "+
		"They wait in the database, are chained in order, and none is lost. "+
		"Until it catches up, audit uploads get 429 and the clients send them again. "+
		"The budget is one fiftieth of Go's memory limit, or 8 MiB a second without one, "+
		"so a higher memory limit on strazad's container or a GOMEMLIMIT setting raises it. "+
		"If the fleet did not grow, look at the newest audit records for a session that uploads large ones.",
		"budgetBytesPerSecond", r.rate)
}

// setAsideRow counts and logs e, a row the drain set aside because the bus
// refused it as larger than its maximum payload. A bus outage never sets a
// row aside: it ends the pass, and the row is tried again on the next one.
func (r *Relay) setAsideRow(e store.OutboxEvent) {
	if r.setAside != nil {
		r.setAside()
	}
	r.log.Error("outbox row set aside: the event bus refused it as larger than its largest message, the max_payload attribute, "+
		"so the relay will never publish it and goes on with the next row. "+
		"The row stays in events_outbox, unpublished with attempts -1, and its record never reaches the audit chain or the sinks. "+
		"strazad cuts every record it writes to 256 KiB, so a max_payload below that is the likely cause: "+
		"raise max_payload on the NATS server to its 1 MiB default. Otherwise the row was written past strazad, "+
		"so read it by its id before you delete it, and report this line to the Straza project",
		"id", e.ID, "subject", e.Subject, "bytes", len(e.CE), "max_payload", r.bus.MaxPayload())
}
