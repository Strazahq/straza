package events

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// AuditChained says whether the audit chain has taken every message that the
// audit stream held at the moment of the call, and waits up to wait for it.
// A message counts as taken once the chain consumer acknowledged it, which
// it does after the record is in the database. False means that the consumer
// is behind, or that it or the stream does not exist. An error means that
// the bus did not answer or that ctx ended.
func (b *Bus) AuditChained(ctx context.Context, wait time.Duration) (bool, error) {
	end := time.Now().Add(wait)
	// The bound of the requests lies past end, so a bus that answers late is
	// a consumer that is behind and one that never answers is an error.
	ctx, cancel := context.WithDeadline(ctx, end.Add(5*time.Second))
	defer cancel()
	stream, err := b.js.Stream(ctx, "STRAZA_AUDIT")
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("events: audit stream: %w", err)
	}
	last := stream.CachedInfo().State.LastSeq
	for idle := false; ; {
		chain, err := stream.Consumer(ctx, auditChainConsumer)
		if errors.Is(err, jetstream.ErrConsumerNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("events: audit chain consumer: %w", err)
		}
		// The floor stays below last when the last messages were deleted
		// before the consumer took them, and then it has nothing left to do.
		// NATS confirms a publish a moment before it tells the consumer of
		// the message, though, so nothing to do counts only when a second
		// answer says it too, also past the end of the wait.
		info := chain.CachedInfo()
		nothing := info.NumPending == 0 && info.NumAckPending == 0
		if info.AckFloor.Stream >= last || (nothing && idle) {
			return true, nil
		}
		if !nothing && !time.Now().Before(end) {
			return false, nil
		}
		idle = nothing
		time.Sleep(100 * time.Millisecond) // and the next request notices an ended ctx
	}
}
