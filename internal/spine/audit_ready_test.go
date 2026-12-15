package spine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/store"
)

// chainFaultStore is a store whose chain writes go through chainFaultRepo.
type chainFaultStore struct {
	store.Store
	repo *chainFaultRepo
}

func (s chainFaultStore) Audit() store.AuditRepo { return s.repo }

// chainFaultRepo makes each chain write announce itself on entered and then
// wait until the test lets it go on proceed, so the test knows that every
// write before it ended and the consumer recorded how, and that the batch of
// the waiting write was fetched. A write that goes on fails while fail is
// set, and a write whose context ends while it waits fails with ctx's error.
type chainFaultRepo struct {
	store.AuditRepo
	fail    atomic.Bool
	entered chan struct{}
	proceed chan struct{}
}

func (r *chainFaultRepo) AppendChained(ctx context.Context, events []store.ChainEvent, genesis string, link func(prevHash, ce string) string) (int, error) {
	select {
	case r.entered <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	select {
	case <-r.proceed:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if r.fail.Load() {
		return 0, errors.New("disk I/O error")
	}
	return r.AuditRepo.AppendChained(ctx, events, genesis, link)
}

// chainRig runs one AuditConsumer on a bus of its own, on a clock the test
// moves, and makes each event the consumer's failure state reads.
type chainRig struct {
	t      *testing.T
	ctx    context.Context
	bus    *events.Bus
	js     jetstream.JetStream
	repo   *chainFaultRepo
	cons   *AuditConsumer
	log    *lockedBuffer
	offset atomic.Int64
	stop   context.CancelFunc
	done   chan error
	sent   int
	// waiting is set while a chain write waits on proceed.
	waiting bool
}

func newChainRig(t *testing.T, t0 time.Time) *chainRig {
	bus, js, ctx := startSpineBusJS(t)
	r := &chainRig{t: t, ctx: ctx, bus: bus, js: js, log: &lockedBuffer{}}
	r.repo = &chainFaultRepo{AuditRepo: newRelayStore(t).Audit(), entered: make(chan struct{}), proceed: make(chan struct{})}
	r.cons = NewAuditConsumer(chainFaultStore{repo: r.repo}, bus, slog.New(slog.NewTextHandler(r.log, nil)))
	r.cons.SetClock(func() time.Time { return t0.Add(time.Duration(r.offset.Load())) })
	t.Cleanup(func() {
		if r.done != nil {
			r.stop()
			<-r.done
		}
	})
	return r
}

// start runs the consumer in the background unless it runs.
func (r *chainRig) start() {
	if r.done != nil {
		return
	}
	var runCtx context.Context
	runCtx, r.stop = context.WithCancel(r.ctx)
	r.done = make(chan error, 1)
	go func() { r.done <- r.cons.Run(runCtx) }()
}

// wait answers how the background run ended, at most 10 seconds later.
func (r *chainRig) wait() error {
	r.t.Helper()
	err := waitRun(r.t, r.done, r.log)
	r.done = nil
	return err
}

// fetching starts the consumer and waits until it is bound and fetches.
func (r *chainRig) fetching() {
	r.t.Helper()
	r.start()
	waitFetching(r.t, r.ctx, r.js, "audit-chain")
}

// publish sends the next audit record.
func (r *chainRig) publish() {
	r.t.Helper()
	r.sent++
	ce := fmt.Sprintf(`{"id":"ce-%d","type":"straza.audit.tool"}`, r.sent)
	if err := r.bus.Publish(r.ctx, "straza.audit.tool", []byte(ce)); err != nil {
		r.t.Fatal(err)
	}
}

// enter waits until a chain write starts and waits on proceed.
func (r *chainRig) enter() {
	r.t.Helper()
	select {
	case <-r.repo.entered:
		r.waiting = true
	case <-time.After(15 * time.Second):
		r.t.Fatal("the consumer did not write to the chain")
	}
}

// write lets one chain write go on and waits until the next one starts, so
// the consumer has recorded how the first one ended.
func (r *chainRig) write() {
	r.t.Helper()
	if !r.waiting {
		r.enter()
	}
	select {
	case r.repo.proceed <- struct{}{}:
		r.waiting = false
	case <-time.After(15 * time.Second):
		r.t.Fatal("the chain write did not take proceed")
	}
	r.enter()
}

// runFails checks that the background run ended at an error that holds want.
func (r *chainRig) runFails(want string) {
	r.t.Helper()
	if err := r.wait(); err == nil || !strings.Contains(err.Error(), want) {
		r.t.Fatalf("Run answered %v, want an error with %q", err, want)
	}
}

// The events of the consumer's failure state.
var (
	bindFails = func(r *chainRig) {
		if err := r.js.DeleteStream(r.ctx, "STRAZA_AUDIT"); err != nil {
			r.t.Fatal(err)
		}
		if err := r.cons.Run(r.ctx); !errors.Is(err, jetstream.ErrStreamNotFound) {
			r.t.Fatalf("Run answered %v, want the bind's stream not found", err)
		}
	}
	fetchFails = func(r *chainRig) {
		r.fetching()
		r.bus.Close()
		r.runFails("spine: audit fetch: nats: connection closed")
	}
	batchFails = func(r *chainRig) {
		r.fetching()
		if err := r.js.DeleteConsumer(r.ctx, "STRAZA_AUDIT", "audit-chain"); err != nil {
			r.t.Fatal(err)
		}
		r.runFails("spine: audit fetch: ")
	}
	appendFails = func(r *chainRig) {
		r.repo.fail.Store(true)
		r.start()
		r.publish()
		r.write()
	}
	appendFailsAgain = func(r *chainRig) { r.write() }
	// appendWorks publishes while a write waits, so the record lands in the
	// next batch, whose write shows that the one before it ended.
	appendWorks = func(r *chainRig) {
		r.repo.fail.Store(false)
		r.publish()
		r.write()
	}
	idleFetch = func(r *chainRig) {
		r.start()
		waitFor(r.t, 10*time.Second, "a fetch with no message", func() bool { return r.cons.Ping(r.ctx) == nil })
	}
	ctxStop = func(r *chainRig) {
		r.fetching()
		r.stop()
		if err := r.wait(); err != nil {
			r.t.Fatalf("Run answered %v after its context ended, want nil", err)
		}
	}
	bindAfterCtx = func(r *chainRig) {
		ctx, cancel := context.WithCancel(r.ctx)
		cancel()
		if err := r.cons.Run(ctx); err == nil {
			r.t.Fatal("Run with an ended context answered nil, want the bind's error")
		}
	}
	appendCutByCtx = func(r *chainRig) {
		r.start()
		r.publish()
		r.enter()
		r.stop()
		if err := r.wait(); err != nil {
			r.t.Fatalf("Run answered %v after its context ended, want nil", err)
		}
	}
)

// chainStep is one event at a time of the consumer's clock, and whether Ping
// answers ready after it. A step with no event only moves the clock.
type chainStep struct {
	at    time.Duration
	event func(*chainRig)
	ready bool
}

// TestAuditConsumerReady pins the chain writer's readiness check on a clock
// the test moves: a failed bind, a failed fetch, a fetch with an error and no
// message and a failed chain write each start a run of failures, a written
// record ends it, and so does a fetch with no error and no message while no
// record waits, Ping fails once the run is 30 seconds old and not at 29, a
// second failure leaves the start where it was, and a stop because the
// context ended starts none. TestAuditConsumerEmptyFetch pins the empty
// fetch while a record waits.
func TestAuditConsumerReady(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		steps []chainStep
	}{
		{"a failed bind starts a run", []chainStep{
			{0, bindFails, true}, {29 * time.Second, nil, true}, {30 * time.Second, nil, false}}},
		{"a failed fetch starts a run", []chainStep{
			{0, fetchFails, true}, {29 * time.Second, nil, true}, {30 * time.Second, nil, false}}},
		{"a fetch with an error and no message starts a run", []chainStep{
			{0, batchFails, true}, {29 * time.Second, nil, true}, {30 * time.Second, nil, false}}},
		{"a failed chain write starts a run", []chainStep{
			{0, appendFails, true}, {29 * time.Second, nil, true}, {30 * time.Second, nil, false}}},
		{"a second failure leaves the start where it was", []chainStep{
			{0, appendFails, true}, {20 * time.Second, appendFailsAgain, true},
			{29 * time.Second, nil, true}, {30 * time.Second, nil, false}}},
		{"a written record ends the run", []chainStep{
			{0, appendFails, true}, {31 * time.Second, nil, false}, {31 * time.Second, appendWorks, true}}},
		{"a fetch with no error and no message ends the run while no record waits", []chainStep{
			{0, batchFails, true}, {31 * time.Second, nil, false}, {31 * time.Second, idleFetch, true}}},
		{"a failure after the end starts a new run", []chainStep{
			{0, appendFails, true}, {10 * time.Second, appendWorks, true}, {11 * time.Second, appendFails, true},
			{40 * time.Second, nil, true}, {41 * time.Second, nil, false}}},
		{"a stop because the context ended starts none", []chainStep{
			{0, ctxStop, true}, {31 * time.Second, nil, true}}},
		{"a bind that fails because the context ended starts none", []chainStep{
			{0, bindAfterCtx, true}, {31 * time.Second, nil, true}}},
		{"a chain write that a stop cuts off starts none", []chainStep{
			{0, appendCutByCtx, true}, {31 * time.Second, nil, true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newChainRig(t, t0)
			for i, s := range tt.steps {
				r.offset.Store(int64(s.at))
				if s.event != nil {
					s.event(r)
				}
				if err := r.cons.Ping(r.ctx); (err == nil) != s.ready {
					t.Fatalf("step %d at %v: Ping answered %v, want ready %v", i, s.at, err, s.ready)
				}
			}
		})
	}
}

// TestAuditConsumerPingText pins Ping's error text, which /readyz never shows.
func TestAuditConsumerPingText(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	r := newChainRig(t, t0)
	appendFails(r)
	r.offset.Store(int64(30 * time.Second))
	const want = "audit consumer: it has failed for 30 seconds without writing a record to the chain"
	if err := r.cons.Ping(r.ctx); err == nil || err.Error() != want {
		t.Fatalf("Ping answered %v, want %q", err, want)
	}
}

// TestAuditConsumerEmptyFetch pins what a fetch with no error and no message
// does to a run of failures. While a second handle on the durable consumer
// holds a record without acknowledging it, as a second pod whose chain
// writes fail does, empty fetches leave the run as it is, so Ping fails past
// 30 seconds. Once that record is acknowledged, or when none waits at all,
// the next empty fetch ends the run.
func TestAuditConsumerEmptyFetch(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		// held makes a second handle hold one record unacknowledged.
		held bool
		// pulls is how many pull requests of the consumer the test waits
		// for: each one after the first means a fetch before it ended.
		pulls int
	}{
		{"a record that a second pod holds keeps the run through two empty fetches", true, 3},
		{"one empty fetch ends the run while no record waits", false, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newChainRig(t, t0)
			if _, err := r.bus.AuditConsumer(r.ctx); err != nil {
				t.Fatal(err)
			}
			var held jetstream.Msg
			if tt.held {
				r.publish()
				second, err := r.js.Consumer(r.ctx, "STRAZA_AUDIT", "audit-chain")
				if err != nil {
					t.Fatal(err)
				}
				batch, err := second.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
				if err != nil {
					t.Fatal(err)
				}
				for m := range batch.Messages() {
					held = m
				}
				if held == nil {
					t.Fatalf("the second handle got no record: %v", batch.Error())
				}
			}
			// Each fetch of the durable consumer is one request on this
			// subject, and the second handle has made its own already.
			pulls := make(chan struct{}, 64)
			sub, err := r.js.Conn().Subscribe("$JS.API.CONSUMER.MSG.NEXT.STRAZA_AUDIT.audit-chain", func(*nats.Msg) {
				pulls <- struct{}{}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })

			r.cons.record(errors.New("disk I/O error"))
			r.offset.Store(int64(31 * time.Second))
			r.start()
			for i := range tt.pulls {
				select {
				case <-pulls:
				case <-time.After(15 * time.Second):
					t.Fatalf("the consumer made %d fetches, want %d", i, tt.pulls)
				}
			}
			if err := r.cons.Ping(r.ctx); (err == nil) == tt.held {
				t.Fatalf("after %d empty fetches Ping answered %v, want ready %v", tt.pulls-1, err, !tt.held)
			}
			if !tt.held {
				return
			}
			if err := held.DoubleAck(r.ctx); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 10*time.Second, "the run to end after the held record was acknowledged", func() bool {
				return r.cons.Ping(r.ctx) == nil
			})
		})
	}
}
