package store

import (
	"context"
	"testing"
)

// TestCountUnpublishedCountsWhatTheRelayTries pins that the backlog count,
// which closes the ingest gate, holds only the rows a drain still claims. A
// row that was set aside waits for an operator and not for the relay, so it
// does not count, and it stays in the table.
func TestCountUnpublishedCountsWhatTheRelayTries(t *testing.T) {
	const waiting, retried, aside, published = "waiting", "retried", "aside", "published"
	cases := []struct {
		name string
		rows []string
		ceil int
		want int
	}{
		{"no row", nil, 10, 0},
		{"one set aside and one waiting", []string{aside, waiting}, 10, 1},
		{"only rows set aside", []string{aside, aside}, 10, 0},
		{"a row that failed before still waits", []string{retried}, 10, 1},
		{"a published row", []string{published, waiting}, 10, 1},
		{"rows set aside do not use up the ceiling", []string{aside, aside, waiting, waiting}, 2, 2},
		{"the count stops at the ceiling", []string{waiting, waiting, waiting}, 2, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ctx := context.Background()
				for _, kind := range tc.rows {
					e, err := s.Outbox().Insert(ctx, OutboxEvent{Subject: "straza.audit.tool", CE: `{"id":"` + kind + `"}`})
					if err != nil {
						t.Fatal(err)
					}
					switch kind {
					case retried:
						err = s.Outbox().IncAttempts(ctx, e.ID)
					case aside:
						_, err = s.(*sqlStore).exec(ctx, `UPDATE events_outbox SET attempts = $1 WHERE id = $2`, outboxSetAside, e.ID)
					case published:
						err = s.Outbox().MarkPublished(ctx, []string{e.ID})
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				if n, err := s.Outbox().CountUnpublished(ctx, tc.ceil); n != tc.want || err != nil {
					t.Errorf("CountUnpublished(%d) = %d, %v; want %d", tc.ceil, n, err, tc.want)
				}
				if left, err := s.Outbox().ListRecent(ctx, 100); len(left) != len(tc.rows) || err != nil {
					t.Errorf("the outbox holds %d rows, %v; want all %d", len(left), err, len(tc.rows))
				}
			})
		})
	}
}
