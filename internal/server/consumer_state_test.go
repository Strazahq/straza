package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/spine"
)

const (
	auditUnreadableLine = "The audit consumer cannot start, because NATS cannot read the position it saved for it. " +
		"Records wait in the stream STRAZA_AUDIT and none is lost. " +
		"Make sure that the NATS volume has free space, then move the folder streams/STRAZA_AUDIT/obs/audit-chain away from it. " +
		"strazad then makes the consumer again by itself and skips the records that it has already."
	conversationUnreadableLine = "The conversation consumer cannot start, because NATS cannot read the position it saved for it. " +
		"Recorded prompts and replies wait in the stream STRAZA_AUDIT and none is lost. " +
		"Make sure that the NATS volume has free space, then move the folder streams/STRAZA_AUDIT/obs/conversation-turns away from it. " +
		"strazad then makes the consumer again by itself and skips the ones that it has already."
)

// TestConsumerLine pins which errors of a consumer get the line about its
// saved position, and that every other one gets the general line.
func TestConsumerLine(t *testing.T) {
	t.Parallel()
	const store = "error creating store for consumer"
	tests := []struct {
		name       string
		err        error
		unreadable bool
	}{
		{"the position does not read", &jetstream.APIError{Code: 500, ErrorCode: 10012, Description: store}, true},
		{"another fault of the create", &jetstream.APIError{Code: 500, ErrorCode: 10012, Description: "consumer is closed"}, false},
		{"another code", &jetstream.APIError{Code: 500, ErrorCode: 10104, Description: store}, false},
		{"the stream is gone", jetstream.ErrStreamNotFound, false},
		{"the same words without a code", errors.New(store), false},
	}
	for _, tt := range tests {
		want := "stopped"
		if tt.unreadable {
			want = "unreadable"
		}
		if got := consumerLine("stopped", "unreadable")(fmt.Errorf("spine: audit consumer: %w", tt.err)); got != want {
			t.Errorf("%s: %q, want %q", tt.name, got, want)
		}
	}
}

// TestConsumerHealsFromADamagedPosition pins what the two lines promise. A
// NATS server starts with a damaged state file of the consumer, strazad says
// so, and once the folder is away the consumer goes on, without a restart
// and with nothing missing or twice.
func TestConsumerHealsFromADamagedPosition(t *testing.T) {
	t.Parallel()
	tests := []struct {
		folder, line string
		insert       func(r *gapRig, t *testing.T, names ...string)
		run          func(r *gapRig) func(context.Context)
		stored       func(r *gapRig, t *testing.T) []string
	}{
		{"audit-chain", auditUnreadableLine, (*gapRig).insert,
			func(r *gapRig) func(context.Context) {
				r.app.auditCons = spine.NewAuditConsumer(r.app.store, r.app.bus, r.app.log)
				return r.app.runAuditConsumer
			}, (*gapRig).chained},
		{"conversation-turns", conversationUnreadableLine, (*gapRig).insertPrompt,
			func(r *gapRig) func(context.Context) {
				r.app.turnsCons = spine.NewConversationConsumer(r.app.store, r.app.bus, r.app.log, nil)
				return r.app.runConversationConsumer
			}, func(r *gapRig, t *testing.T) []string {
				turns, err := r.app.store.Conversations().ListBySession(t.Context(), "s", 0)
				if err != nil {
					t.Fatal(err)
				}
				var texts []string
				for _, turn := range turns {
					texts = append(texts, turn.Content)
				}
				return texts
			}},
	}
	for _, tt := range tests {
		t.Run(tt.folder, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			run := tt.run(r)
			has := func(n int) func() bool { return func() bool { return len(tt.stored(r, t)) >= n } }
			tt.insert(r, t, "a", "b")
			r.publish(t)
			r.until(t, "the first two", run, has(2))
			tt.insert(r, t, "c")
			r.publish(t)

			port := r.nats.Addr().(*net.TCPAddr).Port
			r.nats.Shutdown()
			r.nats.WaitForShutdown()
			folder := filepath.Join(r.dir, "jetstream", "$G", "streams", "STRAZA_AUDIT", "obs", tt.folder)
			state := filepath.Join(folder, "o.dat")
			if _, err := os.Stat(state); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(state, []byte("not one!"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.startNATS(t, port)

			moved := false
			r.until(t, "the repair", run, func() bool {
				if !moved && strings.Contains(r.logs.String(), tt.line) {
					if err := os.Rename(folder, filepath.Join(t.TempDir(), tt.folder)); err != nil {
						t.Error(err)
					}
					moved = true
				}
				return moved && has(3)()
			})
			tt.insert(r, t, "d")
			r.publish(t)
			r.until(t, "the one after the repair", run, has(4))
			time.Sleep(100 * time.Millisecond)
			if got := tt.stored(r, t); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
				t.Errorf("strazad holds %q, want each once", got)
			}
		})
	}
}
