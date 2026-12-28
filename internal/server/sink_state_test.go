package server

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/spine"
)

// sinkStoppedLine is the line of every other error that stops a sink.
const sinkStoppedLine = "sink runner stopped; restarting"

// keepingSink is a sink that keeps the ids of the events it was sent.
type keepingSink struct {
	name string
	mu   sync.Mutex
	ids  []string
}

func (s *keepingSink) Name() string { return s.name }

func (s *keepingSink) Deliver(_ context.Context, _ string, ce []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = append(s.ids, audit.IDOf(ce))
	return nil
}

func (s *keepingSink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ids)
}

// TestSinkHealsFromADamagedPosition pins the line of a sink whose position
// NATS cannot read, for both streams a sink reads and for a name that NATS
// does not take as it is. A NATS server starts with a damaged state file of
// the sink's consumer. The line names the sink, its stream and the folder,
// and once that folder is away the sink goes on without a restart and sends
// everything again that the stream still holds.
func TestSinkHealsFromADamagedPosition(t *testing.T) {
	t.Parallel()
	tests := []struct{ sink, stream, subject, folder string }{
		{"siem", "STRAZA_AUDIT", "straza.audit.tool", "sink-siem"},
		{"siem", "STRAZA_EVENTS", "straza.policy.updated", "sink-siem"},
		{"SIEM eu/1.é", "STRAZA_AUDIT", "straza.audit.tool", "sink-SIEM-eu-1--"},
	}
	for _, tt := range tests {
		t.Run(tt.sink+" on "+tt.stream, func(t *testing.T) {
			t.Parallel()
			line := "The sink " + tt.sink + " cannot start, because NATS cannot read the position it saved for it. " +
				"Its events wait in the stream " + tt.stream + ". " +
				"Make sure that the NATS volume has free space, then move the folder streams/" + tt.stream + "/obs/" + tt.folder + " away from it. " +
				"strazad then makes the consumer again by itself, and the sink sends its receiver everything again that the stream still holds."
			r := newGapRig(t, config.DriverSQLite)
			sink := &keepingSink{name: tt.sink}
			runner := spine.NewSinkRunner(r.app.bus, sink, tt.stream, []string{tt.subject}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			run := func(ctx context.Context) { r.app.runSink(ctx, runner) }
			publish := func(id string) {
				t.Helper()
				if err := r.app.bus.Publish(t.Context(), tt.subject, []byte(`{"id":"`+id+`"}`)); err != nil {
					t.Fatal(err)
				}
			}
			publish("a")
			publish("b")
			// has answers whether the receiver got n events and none is left.
			has := func(n int) bool {
				if len(sink.got()) < n {
					return false
				}
				pending, inflight, err := runner.Backlog(t.Context())
				return err == nil && pending == 0 && inflight == 0
			}
			r.until(t, "the first two", run, func() bool { return has(2) })
			publish("c")
			r.wantLog(t)

			port := r.nats.Addr().(*net.TCPAddr).Port
			r.nats.Shutdown()
			r.nats.WaitForShutdown()
			folder := filepath.Join(r.dir, "jetstream", "$G", "streams", tt.stream, "obs", tt.folder)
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
				if !moved && strings.Contains(r.logs.String(), line) {
					if err := os.Rename(folder, filepath.Join(t.TempDir(), "moved")); err != nil {
						t.Error(err)
					}
					moved = true
				}
				return moved && has(5)
			})
			if got := sink.got(); !slices.Equal(got, []string{"a", "b", "a", "b", "c"}) {
				t.Errorf("the receiver got %q, want everything again that the stream holds", got)
			}
		})
	}
}

// TestSinkStoppedAtAnotherError pins that a sink which stops for any other
// reason keeps the general line, because moving a folder would not help.
func TestSinkStoppedAtAnotherError(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, config.DriverSQLite)
	runner := spine.NewSinkRunner(r.app.bus, &keepingSink{name: "siem"}, "STRAZA_GONE", []string{"straza.audit.>"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.until(t, "the line", func(ctx context.Context) { r.app.runSink(ctx, runner) }, func() bool { return r.logs.String() != "" })
	r.wantLog(t, "ERROR "+sinkStoppedLine)
}
