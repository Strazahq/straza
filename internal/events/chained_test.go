package events

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// TestAuditChained pins when the bus says that the chain consumer has taken
// everything on the audit stream, which is what lets the comparison call a
// record lost and not late.
func TestAuditChained(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		send     int
		take     int // messages the consumer fetched, -1 without a consumer
		ack      int // how many of them it acknowledged
		remove   uint64
		noStream bool
		want     bool
	}{
		{name: "an empty stream", want: true},
		{name: "everything taken", send: 3, take: 3, ack: 3, want: true},
		{name: "a message that nobody fetched", send: 3, take: 2, ack: 2},
		{name: "a message that waits for its ack", send: 3, take: 3, ack: 2},
		{name: "nothing fetched", send: 1},
		{name: "the last message deleted before it was taken", send: 3, take: 2, ack: 2, remove: 3, want: true},
		{name: "no consumer", send: 1, take: -1},
		{name: "no consumer on an empty stream", take: -1},
		{name: "no stream", take: -1, noStream: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, ctx := startTestBus(t), t.Context()
			for range tt.send {
				if err := b.Publish(ctx, "straza.audit.tool", []byte(`{}`)); err != nil {
					t.Fatal(err)
				}
			}
			if tt.take >= 0 {
				chain, err := b.AuditConsumer(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for i := range tt.take {
					m, err := chain.Next(jetstream.FetchMaxWait(5 * time.Second))
					if err != nil {
						t.Fatal(err)
					}
					if i < tt.ack {
						if err := m.DoubleAck(ctx); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if tt.remove > 0 {
				s, err := b.js.Stream(ctx, "STRAZA_AUDIT")
				if err != nil {
					t.Fatal(err)
				}
				if err := s.DeleteMsg(ctx, tt.remove); err != nil {
					t.Fatal(err)
				}
			}
			if tt.noStream {
				if err := b.js.DeleteStream(ctx, "STRAZA_AUDIT"); err != nil {
					t.Fatal(err)
				}
			}
			for _, wait := range []time.Duration{0, 300 * time.Millisecond} {
				if got, err := b.AuditChained(ctx, wait); err != nil || got != tt.want {
					t.Errorf("AuditChained with a wait of %v = %v, %v, want %v", wait, got, err, tt.want)
				}
			}
		})
	}
}

// TestAuditChainedWaits pins that the question waits for a consumer that is
// still working, and that it asks about the messages of the moment of the
// call, so a busy stream that never runs dry still gets its yes.
func TestAuditChainedWaits(t *testing.T) {
	t.Parallel()
	b, ctx := startTestBus(t), t.Context()
	chain, err := b.AuditConsumer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	send := func() {
		if err := b.Publish(ctx, "straza.audit.tool", []byte(`{}`)); err != nil {
			t.Error(err)
		}
	}
	send()
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(300 * time.Millisecond)
		send() // arrives after the call, and is never taken
		m, err := chain.Next(jetstream.FetchMaxWait(5 * time.Second))
		if err != nil {
			t.Error(err)
			return
		}
		if err := m.DoubleAck(ctx); err != nil {
			t.Error(err)
		}
	}()
	if got, err := b.AuditChained(ctx, 20*time.Second); err != nil || !got {
		t.Errorf("AuditChained = %v, %v, want a yes once the first message was taken", got, err)
	}
	<-done
}

// TestAuditChainedFaults pins that a bus that does not answer is an error
// and no answer, and that a caller that stops is not kept waiting.
func TestAuditChainedFaults(t *testing.T) {
	t.Parallel()
	b := startTestBus(t)
	if _, err := b.AuditConsumer(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(t.Context(), "straza.audit.tool", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	if got, err := b.AuditChained(ctx, time.Minute); got || !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 20*time.Second {
		t.Errorf("AuditChained past its caller's end = %v, %v after %v, want the end of the context at once", got, err, time.Since(began))
	}
	b.Close()
	if got, err := b.AuditChained(t.Context(), 100*time.Millisecond); got || err == nil {
		t.Errorf("AuditChained on a closed bus = %v, %v, want an error", got, err)
	}
}

// TestAuditChainedLosesTheBus pins what the question answers when the ground
// goes from under it while it waits for a consumer that is behind: an error
// when the connection closes, and a no when the stream is deleted.
func TestAuditChainedLosesTheBus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		lose  func(b *Bus) error
		fails bool
	}{
		{"the connection closes", func(b *Bus) error { b.nc.Close(); return nil }, true},
		{"the stream is deleted", func(b *Bus) error { return b.js.DeleteStream(context.Background(), "STRAZA_AUDIT") }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := startTestBus(t)
			if _, err := b.AuditConsumer(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := b.Publish(t.Context(), "straza.audit.tool", []byte(`{}`)); err != nil {
				t.Fatal(err)
			}
			lost := make(chan error, 1)
			go func() { time.Sleep(300 * time.Millisecond); lost <- tt.lose(b) }()
			began := time.Now()
			got, err := b.AuditChained(t.Context(), time.Minute)
			if got || (err != nil) != tt.fails || time.Since(began) > 20*time.Second {
				t.Errorf("AuditChained = %v, %v after %v, want no, and an error: %v", got, err, time.Since(began), tt.fails)
			}
			if err := <-lost; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestAuditChainedRightAfterPublish pins that a message which the bus
// confirmed and the chain consumer has not fetched is not chained, however
// soon after the publish the question comes. NATS confirms a publish before
// it tells its consumers of the message, so for a moment the consumer reports
// nothing pending and nothing waiting for an ack. That moment comes about
// once in 2,000 rounds.
func TestAuditChainedRightAfterPublish(t *testing.T) {
	t.Parallel()
	b, ctx := startTestBus(t), t.Context()
	chain, err := b.AuditConsumer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for round := range 10_000 {
		if err := b.Publish(ctx, "straza.audit.tool", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		got, err := b.AuditChained(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got {
			t.Fatalf("round %d: AuditChained = true while the newest confirmed message was not fetched", round)
		}
		m, err := chain.Next(jetstream.FetchMaxWait(5 * time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
