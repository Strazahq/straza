package spine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/events"
)

// DeadLetterRecord is one parked delivery: self-describing (which sink,
// which stream and subject, how many attempts, why) and carrying the
// CloudEvent verbatim, so a replay needs nothing but the record.
type DeadLetterRecord struct {
	Sink     string          `json:"sink"`
	Stream   string          `json:"stream"`
	Subject  string          `json:"subject"`
	Seq      uint64          `json:"seq"`
	Attempts uint64          `json:"attempts"`
	Reason   string          `json:"reason"`
	ParkedAt time.Time       `json:"parked_at"`
	CE       json.RawMessage `json:"ce"`
}

// newDeadLetterRecord builds the record for one source message. Event
// payloads are CloudEvents JSON; a non-JSON payload (never produced by the
// relay, guarded anyway) is carried as a JSON string.
func newDeadLetterRecord(sink, stream, subject string, seq, attempts uint64, reason string, ce []byte) DeadLetterRecord {
	rec := DeadLetterRecord{Sink: sink, Stream: stream, Subject: subject, Seq: seq,
		Attempts: attempts, Reason: reason, ParkedAt: time.Now().UTC()}
	if json.Valid(ce) {
		rec.CE = json.RawMessage(ce)
	} else {
		quoted, _ := json.Marshal(string(ce))
		rec.CE = quoted
	}
	return rec
}

// Payload returns the event bytes to deliver.
func (r DeadLetterRecord) Payload() []byte {
	if len(r.CE) > 0 && r.CE[0] == '"' {
		var s string
		if err := json.Unmarshal(r.CE, &s); err == nil {
			return []byte(s)
		}
	}
	return []byte(r.CE)
}

// DeadLetterKey is the lane key for a sink name (its durable-safe form).
func DeadLetterKey(sinkName string) string { return sanitizeDurable(sinkName) }

// SinkMetrics is the observer the runner and the replayer report to (the
// server wires Prometheus counters; nil is allowed).
type SinkMetrics interface {
	SinkParked(sink string)
	SinkDuplicate(sink string)
	SinkReplayed(sink string)
}

// ReplayResult is one replay call's outcome.
type ReplayResult struct {
	// Replayed is how many parked events the sink accepted (and which left
	// the lane).
	Replayed int `json:"replayed"`
	// Remaining is how many records the sink still holds in the lane after
	// this call.
	Remaining int `json:"remaining"`
	// Stopped names the failure that ended the replay early; empty when the
	// call ran to its limit or emptied the lane.
	Stopped string `json:"stopped,omitempty"`
}

// replayMaxPerCall bounds one replay call so the admin request that drives
// it stays short; operators loop (the response says what remains).
const replayMaxPerCall = 1000

// ReplayBusWait is the longest a replay waits for one answer of the event
// bus. The NATS client keeps a request while its server is away, so without
// a bound the replay would hang and go on once the server is back.
const ReplayBusWait = 10 * time.Second

// ErrReplayBusSilent ends a replay whose event bus gave no answer for
// ReplayBusWait.
var ErrReplayBusSilent = fmt.Errorf("the event bus did not answer for %s", ReplayBusWait)

// askBus runs ask, one question to the event bus, for at most ReplayBusWait.
// Its error wraps ErrReplayBusSilent when that time ran out, and not when the
// time of ctx ended first.
func askBus(ctx context.Context, ask func(context.Context) error) error {
	asked, cancel := context.WithTimeoutCause(ctx, ReplayBusWait, ErrReplayBusSilent)
	defer cancel()
	err := ask(asked)
	if err != nil && errors.Is(context.Cause(asked), ErrReplayBusSilent) {
		return fmt.Errorf("%w: %w", ErrReplayBusSilent, err)
	}
	return err
}

// ReplaySink re-delivers sink's parked events oldest first, deleting each
// from the lane as the receiver accepts it (a 409 counts: the receiver has
// it), and stops at the first failure, leaving that record and everything
// behind it parked. Nothing is re-parked and nothing is dropped. A bus that
// stops answering ends it with ErrReplayBusSilent.
func ReplaySink(ctx context.Context, bus *events.Bus, sink Sink, limit int, obs SinkMetrics) (ReplayResult, error) {
	var res ReplayResult
	if limit <= 0 || limit > replayMaxPerCall {
		limit = replayMaxPerCall
	}
	key := DeadLetterKey(sink.Name())
	var cons jetstream.Consumer
	if err := askBus(ctx, func(ctx context.Context) (err error) {
		cons, err = bus.DeadLetterConsumer(ctx, key)
		return err
	}); err != nil {
		return res, fmt.Errorf("replay %s: %w", sink.Name(), err)
	}
	finish := func() (ReplayResult, error) {
		err := askBus(ctx, func(ctx context.Context) error {
			n, err := bus.DeadLetterCount(ctx, key)
			res.Remaining = int(n) // #nosec G115 -- a lane count, never near overflow
			return err
		})
		return res, err
	}
	for res.Replayed < limit {
		want := limit - res.Replayed
		if want > 50 {
			want = 50
		}
		batch, err := cons.Fetch(want, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			return res, fmt.Errorf("replay %s: fetch: %w", sink.Name(), err)
		}
		got := 0
		for m := range batch.Messages() {
			got++
			var rec DeadLetterRecord
			if err := json.Unmarshal(m.Data(), &rec); err != nil {
				res.Stopped = fmt.Sprintf("parked record unreadable: %v", err)
				return finish()
			}
			md, err := m.Metadata()
			if err != nil {
				return res, fmt.Errorf("replay %s: metadata: %w", sink.Name(), err)
			}
			derr := sink.Deliver(ctx, rec.Subject, rec.Payload())
			switch classify(derr) {
			case classDelivered, classDuplicate:
				if err := askBus(ctx, func(ctx context.Context) error {
					return bus.DeleteDeadLetter(ctx, md.Sequence.Stream)
				}); err != nil {
					return res, err
				}
				_ = m.Ack()
				res.Replayed++
				if obs != nil {
					obs.SinkReplayed(sink.Name())
				}
			default:
				res.Stopped = derr.Error()
				return finish()
			}
		}
		if err := batch.Error(); err != nil {
			return res, fmt.Errorf("replay %s: batch: %w", sink.Name(), err)
		}
		if got == 0 {
			break // lane empty
		}
	}
	return finish()
}

// saidAt answers when the recorded text of a parked event was said, by the
// rule of the turns, so a parked copy ends with its turn. A time that cannot
// be right gives way to the time of the parking.
func (r DeadLetterRecord) saidAt() time.Time {
	var ce struct {
		Time time.Time `json:"time"`
	}
	_ = json.Unmarshal(r.CE, &ce) // no time leaves the zero time, which ClientTime replaces
	return events.ClientTime(ce.Time, r.ParkedAt)
}

// PurgeCapturedDeadLetters deletes the parked prompts and replies that were
// said before cutoff, whatever sink refused them, and answers how many.
// Every other parked event waits for its replay.
func PurgeCapturedDeadLetters(ctx context.Context, bus *events.Bus, cutoff time.Time) (int, error) {
	return bus.PurgeDeadLetters(ctx, func(data []byte) bool {
		var rec DeadLetterRecord
		return json.Unmarshal(data, &rec) == nil && events.Captured(rec.Subject) && rec.saidAt().Before(cutoff)
	})
}
