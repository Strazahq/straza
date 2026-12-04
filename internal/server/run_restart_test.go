package server

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestRestartConsumer pins that the audit and the conversation consumer
// start again after an error. A consumer that fails n times and then runs
// until shutdown is started n+1 times, and each stop is one Error line with
// the error and the pause before the next start. The pause doubles while it
// is under thirty times the first pause, as one second grows to 32 seconds
// in production, and the loop ends cleanly when ctx ends.
func TestRestartConsumer(t *testing.T) {
	const audit = "The audit consumer stopped at an error and is started again. Its records wait in the stream and none is lost. " +
		"If this line repeats, check that NATS is reachable. Where NATS runs inside strazad, restart strazad."
	tests := []struct {
		name         string
		msg          string
		want         string
		fails        int32
		wantBackoffs []string
	}{
		{"audit consumer", auditConsumerStopped, audit, 2, []string{"1ms", "2ms"}},
		{"conversation consumer", conversationConsumerStopped,
			"The conversation consumer stopped at an error and is started again. Its prompts and replies wait in the stream and none is lost. " +
				"If this line repeats, check that NATS is reachable. Where NATS runs inside strazad, restart strazad.",
			2, []string{"1ms", "2ms"}},
		{"the pause grows and stops growing at the cap", auditConsumerStopped, audit, 8,
			[]string{"1ms", "2ms", "4ms", "8ms", "16ms", "32ms", "32ms", "32ms"}},
	}
	backoff := regexp.MustCompile(` backoff=(\S+)`)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.msg != tt.want {
				t.Fatalf("message = %q, want %q", tt.msg, tt.want)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var log bytes.Buffer
			var starts atomic.Int32
			last := make(chan struct{})
			run := func(ctx context.Context) error {
				n := starts.Add(1)
				if n <= tt.fails {
					return errors.New("nats: connection closed")
				}
				if n == tt.fails+1 {
					close(last)
				}
				<-ctx.Done()
				return nil
			}
			done := make(chan struct{})
			go func() {
				restartConsumer(ctx, slog.New(slog.NewTextHandler(&log, nil)), tt.msg, time.Millisecond, run)
				close(done)
			}()
			select {
			case <-last:
			case <-time.After(5 * time.Second):
				t.Fatalf("the consumer started %d times, want %d", starts.Load(), tt.fails+1)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the loop did not end after ctx ended")
			}
			if n := starts.Load(); n != tt.fails+1 {
				t.Fatalf("the consumer started %d times, want %d", n, tt.fails+1)
			}
			var backoffs []string
			for _, line := range strings.Split(log.String(), "\n") {
				if line == "" {
					continue
				}
				m := backoff.FindStringSubmatch(line)
				if !strings.Contains(line, "level=ERROR") || !strings.Contains(line, tt.want) ||
					!strings.Contains(line, `err="nats: connection closed"`) || m == nil {
					t.Fatalf("unexpected line: %s", line)
				}
				backoffs = append(backoffs, m[1])
			}
			if !slices.Equal(backoffs, tt.wantBackoffs) {
				t.Fatalf("logged pauses %v, want %v:\n%s", backoffs, tt.wantBackoffs, log.String())
			}
		})
	}
}

// TestRestartConsumerPauses pins that the loop waits the pause between a
// stop and the next start, and that ctx ending during the pause ends the
// loop without another start.
func TestRestartConsumerPauses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var starts atomic.Int32
	started := make(chan struct{}, 1)
	run := func(context.Context) error {
		starts.Add(1)
		started <- struct{}{}
		return errors.New("nats: connection closed")
	}
	done := make(chan struct{})
	go func() {
		restartConsumer(ctx, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), auditConsumerStopped, time.Hour, run)
		close(done)
	}()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not end when ctx ended during the pause")
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("the consumer started %d times, want 1", n)
	}
}
