package store

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// TestApprovalInsertWritesItsEvents pins that a new approval stands with its
// events or not at all: an insert writes each once, one that loses to a
// pending row of the same call writes none, and one whose event the outbox
// refuses stores no row. The id the caller set is kept, so a caller that
// lost the answer can read the row again.
func TestApprovalInsertWritesItsEvents(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		if _, err := s.Outbox().Insert(ctx, OutboxEvent{ID: "taken", Subject: "x.taken", CE: "{}"}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, id, hash string
			events         []OutboxEvent
			err            error
		}{
			{"an event the outbox refuses", "apr-refused", "h-1", []OutboxEvent{{Subject: "x.first", CE: "{}"}, {ID: "taken", Subject: "x.second", CE: "{}"}}, ErrConflict},
			{"a new approval", "apr-new", "h-1", []OutboxEvent{{Subject: "x.new", CE: "{}"}}, nil},
			{"a second approval of the same call", "apr-late", "h-1", []OutboxEvent{{Subject: "x.late", CE: "{}"}}, ErrConflict},
			{"an approval without events", "apr-plain", "h-2", nil, nil},
		} {
			want := outboxSubjects(t, s)
			if tc.err == nil {
				for _, e := range tc.events {
					want = append(want, e.Subject)
				}
			}
			row, err := s.Approvals().Insert(ctx, Approval{ID: tc.id, SessionID: "s-1", UserID: "u-kim", RuleID: "r", ArgvHash: tc.hash, CreatedAt: now(), ExpiresAt: now()}, tc.events...)
			if !errors.Is(err, tc.err) || (tc.err == nil && row.ID != tc.id) {
				t.Errorf("%s: Insert = %q, %v, want %q, %v", tc.name, row.ID, err, tc.id, tc.err)
			}
			if _, readErr := s.Approvals().GetByID(ctx, tc.id); errors.Is(readErr, ErrNotFound) != (tc.err != nil) {
				t.Errorf("%s: the read = %v, want a row only without an error", tc.name, readErr)
			}
			if got := outboxSubjects(t, s); !slices.Equal(got, want) {
				t.Errorf("%s: the outbox holds %v, want %v", tc.name, got, want)
			}
		}
		row, err := s.Approvals().Insert(ctx, Approval{SessionID: "s-2", UserID: "u-kim", RuleID: "r", ArgvHash: "h-1", CreatedAt: now(), ExpiresAt: now()})
		if err != nil || row.ID == "" {
			t.Errorf("an insert without an id = %q, %v, want one made for it", row.ID, err)
		}
	})
}
