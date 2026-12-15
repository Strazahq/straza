package spine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/store"
)

// chainBatch bounds one chain-writer batch: fetched from JetStream together,
// deduped together, appended as one transaction. The batch lifts the
// writer's ceiling from one set of DB round trips per event to one per BATCH.
// Linearity is the store's job (advisory lock), not the consumer's.
const chainBatch = 64

// AuditConsumer drains straza.audit.> into the hash-chained audit_log
// in batches. Single-writer linearity is enforced by the STORE
// (AppendChained: Postgres advisory lock / SQLite single connection), not by
// a one-in-flight consumer window, so multiple pods may fetch and append
// concurrently, each batch atomic; duplicates (at-least-once redelivery) are
// filtered inside the same transaction.
type AuditConsumer struct {
	store store.Store
	bus   *events.Bus
	log   *slog.Logger
	now   func() time.Time

	// failedSince is the start of the current run of failures by the clock
	// now, zero while none runs. It lives here and not in Run, because the
	// server calls Run again after each stop. Run writes it and Ping reads
	// it, both under failMu.
	failMu      sync.Mutex
	failedSince time.Time
}

// chainFailAfter is how long the consumer may fail without writing a record
// to the chain before Ping fails.
const chainFailAfter = 30 * time.Second

// errChainFailing is Ping's error. /readyz never shows it, and the readiness
// log line points at the consumer's own lines, which name the cause.
var errChainFailing = errors.New("audit consumer: it has failed for 30 seconds without writing a record to the chain")

// NewAuditConsumer builds the consumer.
func NewAuditConsumer(st store.Store, bus *events.Bus, log *slog.Logger) *AuditConsumer {
	return &AuditConsumer{store: st, bus: bus, log: log, now: time.Now}
}

// Ping is the chain writer's readiness check. It fails when the consumer's
// run of failures began 30 seconds or more ago by the consumer's clock. It
// reads memory only, so a probe makes no database read and no bus call for
// it. It is safe to call from any goroutine.
func (c *AuditConsumer) Ping(context.Context) error {
	now := c.now()
	c.failMu.Lock()
	defer c.failMu.Unlock()
	if !c.failedSince.IsZero() && now.Sub(c.failedSince) >= chainFailAfter {
		return errChainFailing
	}
	return nil
}

// SetClock replaces the consumer's clock, which Ping and the run of failures
// read. Tests use it to move the time of a strazad they booted, and they call
// it before Run.
func (c *AuditConsumer) SetClock(now func() time.Time) { c.now = now }

// record notes for Ping how a step of Run ended: an error starts the run of
// failures when none runs, and nil ends it. A written batch ends it, and an
// empty fetch ends it only as idle says.
func (c *AuditConsumer) record(err error) {
	c.failMu.Lock()
	defer c.failMu.Unlock()
	if err == nil {
		c.failedSince = time.Time{}
		return
	}
	if c.failedSince.IsZero() {
		c.failedSince = c.now()
	}
}

// idle notes for Ping a fetch that ended with no error and no message. It
// ends the run of failures only when the durable consumer holds no record
// anywhere, neither waiting nor delivered and unacknowledged. Pods share the
// consumer, so while chain writes fail on all of them, the pod that holds no
// record sees empty fetches and must not count them as work. It asks Info
// only while a run is active, so a healthy idle consumer makes no extra
// call, and an Info error leaves the run as it is.
func (c *AuditConsumer) idle(ctx context.Context, cons jetstream.Consumer) {
	c.failMu.Lock()
	failing := !c.failedSince.IsZero()
	c.failMu.Unlock()
	if !failing {
		return
	}
	info, err := cons.Info(ctx)
	if err != nil || info.NumPending != 0 || info.NumAckPending != 0 {
		return
	}
	c.record(nil)
}

// Run consumes the audit stream until ctx is done, and then returns nil. It
// returns an error when the bind of its durable consumer fails, when a fetch
// fails, and when a fetch answers an error and no message, as it does once
// the stream or the consumer is deleted. The server then starts Run again
// after a pause, and the new run binds the consumer anew.
func (c *AuditConsumer) Run(ctx context.Context) (err error) {
	// Every error return starts the run of failures that Ping reads, unless
	// ctx ended, because a stop is no failure.
	defer func() {
		if err != nil && ctx.Err() == nil {
			c.record(err)
		}
	}()
	cons, err := c.bus.AuditConsumer(ctx)
	if err != nil {
		return fmt.Errorf("spine: audit consumer: %w", err)
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		batch, err := cons.Fetch(chainBatch, jetstream.FetchMaxWait(2*time.Second))
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("spine: audit fetch: %w", err)
		}
		var msgs []jetstream.Msg
		for m := range batch.Messages() {
			msgs = append(msgs, m)
		}
		if err := batch.Error(); err != nil {
			if len(msgs) == 0 {
				// A deleted stream or consumer answers every fetch at once
				// with an error and no message, so the loop would spin.
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("spine: audit fetch: %w", err)
			}
			// Partial delivery (e.g. missed heartbeat): chain what arrived,
			// the rest redelivers.
			c.log.Warn("audit: fetch", "err", err)
		}
		if len(msgs) == 0 {
			c.idle(ctx, cons)
			continue
		}
		events := make([]store.ChainEvent, len(msgs))
		for i, m := range msgs {
			// An empty id is the defensive untracked path: chained, never
			// deduped (all Straza producers set an id).
			events[i] = store.ChainEvent{CEID: extractCEID(m.Data()), CE: chainForm(m.Data())}
		}
		if _, err := c.store.Audit().AppendChained(ctx, events, audit.Genesis, audit.Link); err != nil {
			if ctx.Err() == nil {
				c.record(err)
			}
			c.log.Warn("audit: append batch", "err", err)
			for _, m := range msgs {
				_ = m.Nak() // atomic batch: nothing landed; redeliver, dedupe converges
			}
			continue
		}
		c.record(nil)
		for _, m := range msgs {
			_ = m.Ack()
		}
	}
}

// chainForm returns the bytes the chain stores (spec/events rev 16): capture
// events (straza.audit.prompt/reply) are chained CONTENT-FREE (data.content
// removed, data.contentBytes added beside the client's full-content
// contentHash), so the append-only chain witnesses the conversation by hash
// and size while the text itself lives only in retention-bounded stores.
// Anything unparseable, or any other type, is chained verbatim.
func chainForm(data []byte) string {
	var ce map[string]any
	if json.Unmarshal(data, &ce) != nil {
		return string(data)
	}
	t, _ := ce["type"].(string)
	if t != "straza.audit.prompt" && t != "straza.audit.reply" {
		return string(data)
	}
	d, ok := ce["data"].(map[string]any)
	if !ok {
		return string(data)
	}
	content, ok := d["content"].(string)
	if !ok {
		return string(data)
	}
	delete(d, "content")
	d["contentBytes"] = len(content)
	out, err := json.Marshal(ce)
	if err != nil {
		return string(data)
	}
	return string(out)
}

func extractCEID(data []byte) string {
	var env struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(data, &env) != nil {
		return ""
	}
	return env.ID
}
