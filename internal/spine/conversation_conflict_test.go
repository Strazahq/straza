package spine

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// racingStore stands in for a second pod that lands the turn id first: the
// first insert that holds id lands that turn through the real store and
// then answers a duplicate key, as an insert that lost the race does, and
// the next conflicts-1 inserts that hold id answer a duplicate key too.
// calls counts every insert that holds id.
type racingStore struct {
	store.Store
	id        string
	conflicts atomic.Int32
	calls     atomic.Int32
}

func (r *racingStore) Conversations() store.ConversationRepo {
	return racingRepo{ConversationRepo: r.Store.Conversations(), r: r}
}

type racingRepo struct {
	store.ConversationRepo
	r *racingStore
}

func (r racingRepo) InsertBatch(ctx context.Context, turns []store.ConversationTurn) (int, error) {
	for _, t := range turns {
		if t.CEID != r.r.id {
			continue
		}
		r.r.calls.Add(1)
		left := r.r.conflicts.Add(-1)
		if left < 0 {
			break
		}
		if r.r.calls.Load() == 1 {
			if _, err := r.ConversationRepo.InsertBatch(ctx, []store.ConversationTurn{t}); err != nil {
				return 0, err
			}
		}
		return 0, fmt.Errorf("%w: UNIQUE constraint failed: conversation_turns.ce_id", store.ErrConflict)
	}
	return r.ConversationRepo.InsertBatch(ctx, turns)
}

// TestConversationConsumerConflict pins what the conversation consumer does
// with a batch the store refuses on a duplicate key: it lands the batch one
// turn at a time. A turn without an id whose key the read model already
// holds is terminated with one Warn, so it cannot block the turns behind
// it, and a turn with an id is handed back and lands through the dedupe of
// its redelivery. Either way nothing stays unacknowledged.
func TestConversationConsumerConflict(t *testing.T) {
	tests := []struct {
		name string
		// ids and contents are the captured prompts, in stream order.
		ids, contents []string
		// race makes a second pod land this id first, "" for none.
		race string
		// want is the content of every turn that lands, sorted.
		want      []string
		wantWarns int
	}{
		{name: "two turns without an id and one behind them",
			ids: []string{"", "", "cap-behind"}, contents: []string{"first empty", "second empty", "behind"},
			want: []string{"behind", "first empty"}, wantWarns: 1},
		{name: "a turn with an id that a second pod landed first",
			ids: []string{"cap-1", "cap-race"}, contents: []string{"one", "race"}, race: "cap-race",
			want: []string{"one", "race"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bus, ctx := startSpineBus(t)
			racing := &racingStore{Store: newRelayStore(t), id: tt.race}
			racing.conflicts.Store(2)
			st := racing.Store
			if tt.race != "" {
				st = racing
			}
			for i, id := range tt.ids {
				if err := bus.Publish(ctx, "straza.audit.prompt", captureCE(id, tt.contents[i])); err != nil {
					t.Fatal(err)
				}
			}
			var logs lockedBuffer
			cons := NewConversationConsumer(st, bus, slog.New(slog.NewTextHandler(&logs, nil)), nil)
			runCtx, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- cons.Run(runCtx) }()

			jsCons, err := bus.ConversationConsumer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			var waiting uint64
			settled := func() bool {
				turns, err := racing.Store.Conversations().ListBySession(ctx, "sess-1", 0)
				if err != nil {
					t.Fatal(err)
				}
				got = got[:0]
				for _, tn := range turns {
					got = append(got, tn.Content)
				}
				slices.Sort(got)
				info, err := jsCons.Info(ctx)
				if err != nil {
					t.Fatal(err)
				}
				waiting = uint64(info.NumAckPending) + info.NumPending
				return slices.Equal(got, tt.want) && waiting == 0 && (tt.race == "" || racing.calls.Load() >= 3)
			}
			deadline := time.Now().Add(20 * time.Second)
			for !settled() {
				if time.Now().After(deadline) {
					t.Fatalf("turns %q with %d records unacknowledged and %d inserts of the raced turn, want %q, none and 3:\n%.2000s",
						got, waiting, racing.calls.Load(), tt.want, logs.String())
				}
				time.Sleep(100 * time.Millisecond)
			}
			stop()
			if err := <-done; err != nil {
				t.Fatalf("Run: %v", err)
			}
			var warns []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, "conversation: turn refused by the store and dropped from transcripts; the audit chain keeps it") {
					warns = append(warns, line)
				}
			}
			if len(warns) != tt.wantWarns {
				t.Fatalf("%d refused-turn lines, want %d:\n%s", len(warns), tt.wantWarns, logs.String())
			}
			for _, w := range warns {
				if !strings.Contains(w, `ce=""`) || !strings.Contains(w, "session=sess-1") || !strings.Contains(w, "err=") {
					t.Fatalf("the refused-turn line lacks its attributes: %s", w)
				}
			}
		})
	}
}
