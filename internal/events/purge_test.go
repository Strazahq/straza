package events

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// TestPurgeCaptured pins which messages of the audit stream the retention of
// recorded text takes: the prompts and replies that arrived before the
// cutoff and that the audit chain has taken, and no record of another kind.
func TestPurgeCaptured(t *testing.T) {
	t.Parallel()
	const (
		before = "before every message"
		middle = "between the third message and the fourth"
		after  = "after every message"
	)
	// The messages 1 to 6 are prompt, reply and tool, twice.
	tests := []struct {
		name    string
		send    int
		cutoff  string
		chained int // how many messages the chain has taken, -1 without its consumer
		gone    int
		left    []uint64
	}{
		{"the old prompt and reply go", 6, middle, 6, 2, []uint64{3, 4, 5, 6}},
		{"nothing arrived since", 6, after, 6, 4, []uint64{3, 6}},
		{"everything is younger", 6, before, 6, 0, []uint64{1, 2, 3, 4, 5, 6}},
		{"a reply that the chain has not taken stays", 6, after, 1, 1, []uint64{2, 3, 4, 5, 6}},
		{"the chain has taken nothing", 6, after, 0, 0, []uint64{1, 2, 3, 4, 5, 6}},
		{"the chain never started", 6, after, -1, 0, []uint64{1, 2, 3, 4, 5, 6}},
		{"an empty stream", 0, after, 0, 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, ctx := startTestBus(t), t.Context()
			at := map[string]time.Time{}
			mark := func(name string) {
				time.Sleep(5 * time.Millisecond)
				at[name] = time.Now()
				time.Sleep(5 * time.Millisecond)
			}
			mark(before)
			for i := range tt.send {
				if i == 3 {
					mark(middle)
				}
				if err := b.Publish(ctx, "straza.audit."+[]string{"prompt", "reply", "tool"}[i%3], []byte(`{}`)); err != nil {
					t.Fatal(err)
				}
			}
			mark(after)
			if tt.chained >= 0 {
				chain, err := b.AuditConsumer(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for range tt.chained {
					m, err := chain.Next(jetstream.FetchMaxWait(5 * time.Second))
					if err != nil {
						t.Fatal(err)
					}
					if err := m.DoubleAck(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}

			if n, err := b.PurgeCaptured(ctx, at[tt.cutoff]); err != nil || n != tt.gone {
				t.Fatalf("PurgeCaptured = %d, %v, want %d", n, err, tt.gone)
			}

			s, err := b.js.Stream(ctx, "STRAZA_AUDIT")
			if err != nil {
				t.Fatal(err)
			}
			var left []uint64
			for seq := uint64(1); seq <= 6; seq++ {
				_, err := s.GetMsg(ctx, seq)
				if err == nil {
					left = append(left, seq)
				} else if !errors.Is(err, jetstream.ErrMsgNotFound) {
					t.Fatal(err)
				}
			}
			if !slices.Equal(left, tt.left) {
				t.Errorf("the messages %v are left, want %v", left, tt.left)
			}
			consumers := s.CachedInfo().State.Consumers
			if want := min(1, tt.chained+1); consumers != want {
				t.Errorf("the stream holds %d consumers, want %d: the purge leaves none of its own", consumers, want)
			}
		})
	}
}

// TestPurgeCapturedLeavesTheBacklog pins that a consumer with a backlog
// still gets every message that the purge left: the turns consumer the
// replies and prompts, and a sink that names its subjects the other records
// too. A purge of a whole subject would move both of them forward.
func TestPurgeCapturedLeavesTheBacklog(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		after []string // the messages after the cutoff, by kind
	}{
		{"replies before the next prompt", []string{"reply", "tool", "prompt", "reply", "tool"}},
		{"no prompt is left", []string{"reply", "tool", "reply"}},
		{"no reply is left", []string{"prompt", "tool", "prompt"}},
		{"no recording is left", []string{"tool", "tool"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, ctx := startTestBus(t), t.Context()
			turns, err := b.ConversationConsumer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sink, err := b.SinkConsumer(ctx, "STRAZA_AUDIT", "sink", []string{"straza.audit.prompt", "straza.audit.reply", "straza.audit.tool"})
			if err != nil {
				t.Fatal(err)
			}
			chain, err := b.AuditConsumer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			publish := func(kinds ...string) {
				for _, kind := range kinds {
					if err := b.Publish(ctx, "straza.audit."+kind, []byte(`{}`)); err != nil {
						t.Fatal(err)
					}
				}
			}
			publish("prompt", "reply")
			time.Sleep(5 * time.Millisecond)
			cutoff := time.Now()
			time.Sleep(5 * time.Millisecond)
			publish(tt.after...)
			// next takes n messages of c and acknowledges them.
			next := func(c jetstream.Consumer, n int) (kinds []string) {
				for range n {
					m, err := c.Next(jetstream.FetchMaxWait(2 * time.Second))
					if err != nil {
						return append(kinds, err.Error())
					}
					if err := m.DoubleAck(ctx); err != nil {
						t.Fatal(err)
					}
					kinds = append(kinds, strings.TrimPrefix(m.Subject(), "straza.audit."))
				}
				return kinds
			}
			next(chain, 2+len(tt.after))

			if n, err := b.PurgeCaptured(ctx, cutoff); err != nil || n != 2 {
				t.Fatalf("PurgeCaptured = %d, %v, want 2", n, err)
			}

			if got := next(sink, len(tt.after)); !slices.Equal(got, tt.after) {
				t.Errorf("the sink got %v, want %v", got, tt.after)
			}
			want := slices.DeleteFunc(slices.Clone(tt.after), func(kind string) bool { return kind == "tool" })
			if got := next(turns, len(want)); !slices.Equal(got, want) {
				t.Errorf("the turns consumer got %v, want %v", got, want)
			}
		})
	}
}
