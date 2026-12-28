package events

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// PurgeCaptured deletes the recorded prompts and replies that reached the
// audit stream before cutoff, answers how many, and leaves every other audit
// record to the age of the stream. One that the audit chain has not taken
// yet stays, so no recording goes without its record. A sink that takes
// recorded text and was down since then misses it.
func (b *Bus) PurgeCaptured(ctx context.Context, cutoff time.Time) (int, error) {
	chain, err := b.js.Consumer(ctx, "STRAZA_AUDIT", auditChainConsumer)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("events: audit chain consumer: %w", err)
	}
	chained := chain.CachedInfo().AckFloor.Stream
	n, err := b.deleteEach(ctx, "STRAZA_AUDIT", jetstream.ConsumerConfig{FilterSubjects: capturedSubjects, HeadersOnly: true},
		func(_ jetstream.Msg, md *jetstream.MsgMetadata) (due, more bool) {
			due = md.Timestamp.Before(cutoff) && md.Sequence.Stream <= chained
			return due, due
		})
	if err != nil {
		return n, fmt.Errorf("events: purge recorded text: %w", err)
	}
	return n, nil
}

// PurgeDeadLetters deletes the parked records that take picks, whatever sink
// they were meant for, and answers how many.
func (b *Bus) PurgeDeadLetters(ctx context.Context, take func(data []byte) bool) (int, error) {
	n, err := b.deleteEach(ctx, deadLetterStream, jetstream.ConsumerConfig{},
		func(m jetstream.Msg, _ *jetstream.MsgMetadata) (due, more bool) { return take(m.Data()), true })
	if err != nil {
		return n, fmt.Errorf("events: purge dead-letters: %w", err)
	}
	return n, nil
}

// deleteEach reads the messages of stream that cfg picks, oldest first, and
// deletes those that judge calls due, until judge says that no later one is.
// It answers how many it deleted. It never purges a subject, because a purge
// moves every consumer that names the subject past what it has not read yet.
func (b *Bus) deleteEach(ctx context.Context, stream string, cfg jetstream.ConsumerConfig, judge func(jetstream.Msg, *jetstream.MsgMetadata) (due, more bool)) (int, error) {
	s, err := b.js.Stream(ctx, stream)
	if err != nil {
		return 0, err
	}
	cfg.AckPolicy, cfg.DeliverPolicy, cfg.InactiveThreshold = jetstream.AckNonePolicy, jetstream.DeliverAllPolicy, 30*time.Second
	c, err := s.CreateConsumer(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer func() { _ = s.DeleteConsumer(ctx, c.CachedInfo().Name) }()
	for n := 0; ; {
		batch, err := c.FetchNoWait(100)
		if err != nil {
			return n, err
		}
		got := 0
		for m := range batch.Messages() {
			got++
			md, err := m.Metadata()
			if err != nil {
				return n, err
			}
			due, more := judge(m, md)
			if !more {
				return n, nil
			}
			if !due {
				continue
			}
			err = s.DeleteMsg(ctx, md.Sequence.Stream)
			if errors.Is(err, jetstream.ErrMsgDeleteUnsuccessful) {
				continue // a replay or another pod took it, or the next pass does
			}
			if err != nil {
				return n, err
			}
			n++
		}
		if err := batch.Error(); err != nil {
			return n, err
		}
		if got == 0 {
			return n, nil
		}
	}
}
