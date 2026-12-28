package spine

import (
	"bytes"
	"context"
	"log/slog"
	"math"
	"slices"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// earlyOutbox is a budgetOutbox whose passes each end after two rows, as
// the store's do while the bus answers slowly.
type earlyOutbox struct{ *budgetOutbox }

func (o earlyOutbox) DrainClaimed(ctx context.Context, controlOnly bool, _ int, publish func(store.OutboxEvent) error) (int, []store.OutboxEvent, error) {
	return o.budgetOutbox.DrainClaimed(ctx, controlOnly, 2, publish)
}

type earlyStore struct {
	store.Store
	out earlyOutbox
}

func (s earlyStore) Outbox() store.OutboxRepo { return s.out }

// TestRelayGoesOnAfterAnEarlyPass pins what the relay does when a pass ends
// before its batch is full. The control lane goes on at once until no
// control row is left, so a revocation never waits behind audit records. The
// bulk lane goes on at the next tick, after the control lane had its turn.
func TestRelayGoesOnAfterAnEarlyPass(t *testing.T) {
	var log bytes.Buffer
	bus := &fakeBus{}
	out := earlyOutbox{&budgetOutbox{}}
	for _, subject := range []string{"straza.audit.a1", "straza.audit.a2", "straza.audit.a3",
		"straza.revocation.r1", "straza.revocation.r2", "straza.revocation.r3", "straza.policy.p1", "straza.revocation.r4"} {
		out.rows = append(out.rows, store.OutboxEvent{Subject: subject, CE: `{}`})
	}
	r := NewRelay(earlyStore{out: out}, bus, slog.New(slog.NewTextHandler(&log, nil)), nil, RelayBudget(math.MaxInt64))
	want := []string{"straza.revocation.r1", "straza.revocation.r2", "straza.revocation.r3", "straza.policy.p1", "straza.revocation.r4",
		"straza.audit.a1", "straza.audit.a2"}
	r.drain(context.Background())
	if got := bus.subjects(); !slices.Equal(got, want) {
		t.Fatalf("the first tick published %v, want %v", got, want)
	}
	out.rows = append(out.rows, store.OutboxEvent{Subject: "straza.revocation.r5", CE: `{}`})
	r.drain(context.Background())
	want = append(want, "straza.revocation.r5", "straza.audit.a3")
	if got := bus.subjects(); !slices.Equal(got, want) {
		t.Fatalf("after the second tick the bus holds %v, want %v", got, want)
	}
	if log.Len() != 0 {
		t.Errorf("early passes logged:\n%s", log.String())
	}
}
