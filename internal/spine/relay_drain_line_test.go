package spine

import (
	"bytes"
	"context"
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// TestRelayDrainLineNamesTheRecord pins what an operator reads on the line
// that the readiness sentences point at: the record the bus did not take,
// by id and subject, beside the bus's own error. A record that is set aside
// as too large keeps its own line and writes no drain line.
func TestRelayDrainLineNamesTheRecord(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		bus     *readyBus
		subject string
		want    []string
		drain   bool
		stopped bool
	}{
		{"the bus is down", &readyBus{down: true}, "straza.audit.tool",
			[]string{"relay: drain", "rec-1", "straza.audit.tool", "nats: no response from stream"}, true, false},
		{"the bus is down while strazad stops", &readyBus{down: true}, "straza.audit.tool", nil, false, true},
		{"the bus refuses one subject for good", &readyBus{refuse: "straza.audit.poison"}, "straza.audit.poison",
			[]string{"relay: drain", "rec-1", "straza.audit.poison", "nats: no response from stream"}, true, false},
		{"a record too large for the bus is set aside", &readyBus{tooLarge: "straza.audit.big"}, "straza.audit.big", nil, false, false},
		{"the bus takes the record", &readyBus{}, "straza.audit.tool", nil, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var log bytes.Buffer
			out := &readyOutbox{rows: []store.OutboxEvent{{ID: "rec-1", Subject: tt.subject, CE: "{}"}}}
			r := NewRelay(readyStore{out: out}, tt.bus, slog.New(slog.NewTextHandler(&log, nil)), nil, RelayBudget(math.MaxInt64))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.stopped {
				cancel()
			}
			r.drainPass(ctx, false)
			line := ""
			for _, l := range strings.Split(log.String(), "\n") {
				if strings.Contains(l, "relay: drain") {
					line = l
				}
			}
			if (line != "") != tt.drain {
				t.Fatalf("drain line = %q, want one: %v", line, tt.drain)
			}
			for _, w := range tt.want {
				if !strings.Contains(line, w) {
					t.Errorf("the drain line lacks %q: %s", w, line)
				}
			}
		})
	}
}
