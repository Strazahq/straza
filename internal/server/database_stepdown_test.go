package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// stepDownNames answers n names, name-000 first.
func stepDownNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("name-%03d", i)
	}
	return out
}

// eventData decodes the envelope of ce after the envelope validator accepted
// it, and answers its data.
func eventData(t *testing.T, ce string) (source, id string, data map[string]any) {
	t.Helper()
	if err := events.Validate([]byte(ce)); err != nil {
		t.Fatalf("the envelope validator refuses the record: %v: %s", err, ce)
	}
	var env struct {
		Source string         `json:"source"`
		ID     string         `json:"id"`
		Data   map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(ce), &env); err != nil {
		t.Fatal(err)
	}
	return env.Source, env.ID, env.Data
}

// TestDatabaseStepDownEvent pins the record of a step down: its fields, no
// actor, a removed that is there also when nothing went, each list only
// when it holds something and with at most 100 entries, and the full counts
// beside a cut list, that of the ended requests in approvalsEnded.
func TestDatabaseStepDownEvent(t *testing.T) {
	t.Parallel()
	const reason = "run on the server host with strazad migrate --to"
	list := func(n int) []any {
		out := make([]any, n)
		for i, name := range stepDownNames(n) {
			out[i] = name
		}
		return out
	}
	cases := []struct {
		name string
		step store.StepDown
		want map[string]any
	}{
		{
			name: "a step that deleted nothing",
			step: store.StepDown{From: 56, To: 55, Removed: map[string]int64{}},
			want: map[string]any{"action": "database.step-down", "from": 56.0, "to": 55.0, "reason": reason, "removed": map[string]any{}},
		},
		{
			name: "a step that deleted servers and ended requests",
			step: store.StepDown{From: 54, To: 53, Removed: map[string]int64{"apps": 1, "roles": 1, "credentials": 3},
				Apps: []string{"pay-api"}, Roles: []string{"mcp-admin-pay-api"}, Approvals: []string{"a-1", "a-2"}},
			want: map[string]any{"action": "database.step-down", "from": 54.0, "to": 53.0, "reason": reason,
				"removed": map[string]any{"apps": 1.0, "roles": 1.0, "credentials": 3.0},
				"apps":    []any{"pay-api"}, "roles": []any{"mcp-admin-pay-api"}, "approvals": []any{"a-1", "a-2"}, "approvalsEnded": 2.0},
		},
		{
			name: "lists of exactly 100 and of more",
			step: store.StepDown{From: 54, To: 53, Removed: map[string]int64{"apps": 100, "roles": 101},
				Apps: stepDownNames(100), Roles: stepDownNames(101), Approvals: stepDownNames(250)},
			want: map[string]any{"action": "database.step-down", "from": 54.0, "to": 53.0, "reason": reason,
				"removed": map[string]any{"apps": 100.0, "roles": 101.0}, "apps": list(100), "roles": list(100), "approvals": list(100), "approvalsEnded": 250.0},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev, err := DatabaseStepDownEvent(tc.step)
			if err != nil {
				t.Fatal(err)
			}
			source, _, data := eventData(t, ev.CE)
			if ev.Subject != "straza.audit.admin" || !hostSource.MatchString(source) {
				t.Errorf("the event is on %q from %q, want straza.audit.admin from a strazad/<uuid>", ev.Subject, source)
			}
			if !reflect.DeepEqual(data, tc.want) {
				t.Errorf("data = %v, want %v", data, tc.want)
			}
		})
	}
}

// capturedBus is an event bus that keeps what the relay publishes.
type capturedBus struct {
	mu   sync.Mutex
	seen map[string][]string // the messages of each subject
}

func (b *capturedBus) Publish(_ context.Context, subject string, data []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen[subject] = append(b.seen[subject], string(data))
	return nil
}

func (b *capturedBus) MaxPayload() int64 { return 1 << 20 }

func (b *capturedBus) on(subject string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.seen[subject]...)
}

// TestStepDownRecordsWaitForTheNextStrazad pins that the records of the
// steps down to the schema of release 2.5.0 wait unpublished in the outbox
// of that schema, and that the relay, which reads the same columns of
// events_outbox there as that release's does, publishes each of them once,
// oldest first, on the database as the steps left it.
func TestStepDownRecordsWaitForTheNextStrazad(t *testing.T) {
	t.Parallel()
	const older = 55 // the newest migration of release 2.5.0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := bootStore(t)
	store.SetStepDownRecord(st, DatabaseStepDownEvent)
	moveSchemaDown(t, st.(interface {
		MigrateTo(ctx context.Context, version uint) (uint, error)
	}), older)
	waiting, err := st.Outbox().ListUnpublished(ctx, 100)
	steps := len(waiting)
	if err != nil || steps < 3 {
		t.Fatalf("the way down left %d waiting records, %v; want one for each of at least 3 steps", steps, err)
	}

	bus := &capturedBus{seen: map[string][]string{}}
	relay := spine.NewRelay(st, bus, slog.New(slog.DiscardHandler), nil, spine.RelayBudget(math.MaxInt64))
	done := make(chan struct{})
	go func() { defer close(done); relay.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(10 * time.Second)
	for len(bus.on("straza.audit.admin")) < steps && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	got := bus.on("straza.audit.admin")
	if len(got) != steps {
		t.Fatalf("the relay published %d records, want %d", len(got), steps)
	}
	ids := map[string]bool{}
	for i, ce := range got {
		_, id, data := eventData(t, ce)
		ids[id] = true
		if to := float64(older + steps - 1 - i); data["action"] != "database.step-down" || data["from"] != to+1 || data["to"] != to {
			t.Errorf("record %d = %v, want the step from %v to %v", i, data, to+1, to)
		}
	}
	if len(ids) != steps {
		t.Errorf("%d event ids for %d records, want one each", len(ids), steps)
	}
	for time.Now().Before(deadline) {
		if waiting, err = st.Outbox().ListUnpublished(ctx, 100); err == nil && len(waiting) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || len(waiting) != 0 {
		t.Errorf("%d records still wait, %v; want none", len(waiting), err)
	}
}
