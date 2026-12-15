package spine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/events"
)

// lockedBuffer is a log buffer that a running consumer writes while the test
// reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines counts the lines of the log.
func (b *lockedBuffer) lines() int { return strings.Count(b.String(), "\n") }

// goneLogLines is the most lines a consumer may log between the deletion and
// the end of its run. A loop that fetches again at once writes thousands.
const goneLogLines = 5

// waitFetching waits until the durable consumer on STRAZA_AUDIT has a pull
// request waiting, so the consumer that owns it is bound and fetches.
func waitFetching(t *testing.T, ctx context.Context, js jetstream.JetStream, durable string) {
	t.Helper()
	waitFor(t, 10*time.Second, durable+" fetching", func() bool {
		c, err := js.Consumer(ctx, "STRAZA_AUDIT", durable)
		if err != nil {
			return false
		}
		info, err := c.Info(ctx)
		return err == nil && info.NumWaiting > 0
	})
}

// waitRun waits for a Run that should end at once, at most 10 seconds.
func waitRun(t *testing.T, done <-chan error, log *lockedBuffer) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("Run did not return within 10 seconds, and its log holds %d lines:\n%.600s", log.lines(), log.String())
		return nil
	}
}

// goneRig is one fetch loop under test: its Run, a publish of one record it
// takes, and whether that record landed.
type goneRig struct {
	run     func(context.Context) error
	publish func(context.Context) error
	landed  func(context.Context) bool
}

// TestFetchLoopsEndOnADeletedConsumer pins that each of the three fetch loops
// ends its run when its durable consumer is deleted under it, as an
// operator's nats consumer rm does: Run returns an error within seconds and
// logs next to nothing rather than fetch again at once, and the next Run
// binds the consumer anew and takes the next record.
func TestFetchLoopsEndOnADeletedConsumer(t *testing.T) {
	tests := []struct {
		name    string
		durable string
		rig     func(t *testing.T, bus *events.Bus, log *slog.Logger) goneRig
	}{
		{name: "the audit consumer", durable: "audit-chain",
			rig: func(t *testing.T, bus *events.Bus, log *slog.Logger) goneRig {
				st := newRelayStore(t)
				return goneRig{
					run: NewAuditConsumer(st, bus, log).Run,
					publish: func(ctx context.Context) error {
						return bus.Publish(ctx, "straza.audit.tool", []byte(`{"id":"ce-after","type":"straza.audit.tool"}`))
					},
					landed: func(ctx context.Context) bool {
						recs, err := st.Audit().List(ctx, 0, 10)
						return err == nil && len(recs) == 1
					},
				}
			}},
		{name: "the conversation consumer", durable: "conversation-turns",
			rig: func(t *testing.T, bus *events.Bus, log *slog.Logger) goneRig {
				st := newRelayStore(t)
				return goneRig{
					run: NewConversationConsumer(st, bus, log, nil).Run,
					publish: func(ctx context.Context) error {
						return bus.Publish(ctx, "straza.audit.prompt", captureCE("cap-after", "after the deletion"))
					},
					landed: func(ctx context.Context) bool {
						turns, err := st.Conversations().ListBySession(ctx, "sess-1", 0)
						return err == nil && len(turns) == 1
					},
				}
			}},
		{name: "a batched sink", durable: "sink-gone",
			rig: func(t *testing.T, bus *events.Bus, log *slog.Logger) goneRig {
				var mu sync.Mutex
				var got string
				ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					mu.Lock()
					got += string(body)
					mu.Unlock()
				}))
				t.Cleanup(ts.Close)
				runner := NewSinkRunner(bus, NewWebhookSink("gone", ts.URL, nil, nil), "STRAZA_AUDIT", []string{"straza.audit.>"}, log)
				runner.Batch = 10
				return goneRig{
					run: runner.Run,
					publish: func(ctx context.Context) error {
						return bus.Publish(ctx, "straza.audit.tool", []byte(`{"id":"sink-after"}`))
					},
					landed: func(context.Context) bool {
						mu.Lock()
						defer mu.Unlock()
						return strings.Contains(got, `"sink-after"`)
					},
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bus, js, ctx := startSpineBusJS(t)
			var logs lockedBuffer
			r := tt.rig(t, bus, slog.New(slog.NewTextHandler(&logs, nil)))

			done := make(chan error, 1)
			go func() { done <- r.run(ctx) }()
			waitFetching(t, ctx, js, tt.durable)
			if err := js.DeleteConsumer(ctx, "STRAZA_AUDIT", tt.durable); err != nil {
				t.Fatal(err)
			}
			if err := waitRun(t, done, &logs); err == nil {
				t.Fatal("Run returned nil after its consumer was deleted, want an error")
			}
			if n := logs.lines(); n > goneLogLines {
				t.Fatalf("the log holds %d lines, want at most %d:\n%.2000s", n, goneLogLines, logs.String())
			}

			runCtx, stop := context.WithCancel(ctx)
			defer stop()
			go func() { done <- r.run(runCtx) }()
			if err := r.publish(ctx); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 20*time.Second, "the record published after the deletion", func() bool { return r.landed(ctx) })
			stop()
			if err := waitRun(t, done, &logs); err != nil {
				t.Fatalf("the second Run: %v", err)
			}
		})
	}
}

// TestAuditConsumerEndsOnADeletedStream pins that the audit consumer ends its
// run when its stream is deleted under it, and that the next Run fails at
// once at the bind with an error that says the stream is missing, because
// strazad makes its streams only when it starts.
func TestAuditConsumerEndsOnADeletedStream(t *testing.T) {
	t.Parallel()
	bus, js, ctx := startSpineBusJS(t)
	var logs lockedBuffer
	cons := NewAuditConsumer(newRelayStore(t), bus, slog.New(slog.NewTextHandler(&logs, nil)))

	done := make(chan error, 1)
	go func() { done <- cons.Run(ctx) }()
	waitFetching(t, ctx, js, "audit-chain")
	if err := js.DeleteStream(ctx, "STRAZA_AUDIT"); err != nil {
		t.Fatal(err)
	}
	if err := waitRun(t, done, &logs); err == nil {
		t.Fatal("Run returned nil after its stream was deleted, want an error")
	}
	if n := logs.lines(); n > goneLogLines {
		t.Fatalf("the log holds %d lines, want at most %d:\n%.2000s", n, goneLogLines, logs.String())
	}

	go func() { done <- cons.Run(ctx) }()
	err := waitRun(t, done, &logs)
	if !errors.Is(err, jetstream.ErrStreamNotFound) || !strings.Contains(err.Error(), "stream not found") {
		t.Fatalf("the next Run answered %v, want an error that says the stream is missing", err)
	}
}
