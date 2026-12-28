package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// noDeviceEvents is the record function of a delete that writes no event.
func noDeviceEvents(ApproverDevice) ([]OutboxEvent, error) { return nil, nil }

// TestApproverDeleteWritesItsEvents pins that an approver device goes with
// its events or not at all: a delete writes each once, one whose event the
// outbox refuses leaves the row and writes none, and one that finds no row
// answers ErrNotFound and writes none.
func TestApproverDeleteWritesItsEvents(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		if _, err := s.Outbox().Insert(ctx, OutboxEvent{ID: "taken", Subject: "x.taken", CE: "{}"}); err != nil {
			t.Fatal(err)
		}
		id := insertStateDevice(t, s, "u-kim", "phone", ApproverAllowed, now())
		for _, tc := range []struct {
			name   string
			events []OutboxEvent
			err    error
			gone   bool
		}{
			{"an event the outbox refuses", []OutboxEvent{{Subject: "x.first", CE: "{}"}, {ID: "taken", Subject: "x.second", CE: "{}"}}, ErrConflict, false},
			{"a delete", []OutboxEvent{{Subject: "x.gone", CE: "{}"}, {Subject: "y.gone", CE: "{}"}}, nil, true},
			{"a second delete", []OutboxEvent{{Subject: "x.late", CE: "{}"}}, ErrNotFound, true},
			{"a delete without events that finds no row", nil, ErrNotFound, true},
		} {
			want := outboxSubjects(t, s)
			if tc.err == nil {
				for _, e := range tc.events {
					want = append(want, e.Subject)
				}
			}
			if err := s.Approvers().DeleteDevice(ctx, id, tc.events...); !errors.Is(err, tc.err) {
				t.Errorf("%s: DeleteDevice = %v, want %v", tc.name, err, tc.err)
			}
			if _, err := s.Approvers().GetDevice(ctx, id); errors.Is(err, ErrNotFound) != tc.gone {
				t.Errorf("%s: the read = %v, want gone %v", tc.name, err, tc.gone)
			}
			if got := outboxSubjects(t, s); !slices.Equal(got, want) {
				t.Errorf("%s: the outbox holds %v, want %v", tc.name, got, want)
			}
		}
	})
}

// TestDeleteWaitingWritesEachRowsEvents pins the two deletes of waiting
// devices: each row goes with the events made of it, one whose events are
// refused or cannot be made stays and holds no other back, and one that an
// answer moved after it was read stays without an event.
func TestDeleteWaitingWritesEachRowsEvents(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		remove func(r ApproverRepo, record func(ApproverDevice) ([]OutboxEvent, error)) ([]ApproverDevice, error)
	}{
		{"before a cutoff", func(r ApproverRepo, record func(ApproverDevice) ([]OutboxEvent, error)) ([]ApproverDevice, error) {
			return r.DeleteWaitingBefore(context.Background(), at.Add(time.Hour), record)
		}},
		{"of one person", func(r ApproverRepo, record func(ApproverDevice) ([]OutboxEvent, error)) ([]ApproverDevice, error) {
			return r.DeleteWaitingOf(context.Background(), "u-kim", record)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ctx := context.Background()
				if _, err := s.Outbox().Insert(ctx, OutboxEvent{ID: "taken", Subject: "x.taken", CE: "{}"}); err != nil {
					t.Fatal(err)
				}
				unmade := errors.New("the record cannot be made")
				for i, name := range []string{"refused", "waits", "unmade", "allowed meanwhile", "ended"} {
					state := ApproverPending
					if name == "ended" {
						state = ApproverEnded
					}
					insertStateDevice(t, s, "u-kim", name, state, at.Add(time.Duration(i)*time.Second))
				}
				before := outboxSubjects(t, s)
				gone, err := tc.remove(s.Approvers(), func(d ApproverDevice) ([]OutboxEvent, error) {
					ev := OutboxEvent{Subject: "x." + d.Name, CE: "{}"}
					switch d.Name {
					case "refused":
						return []OutboxEvent{ev, {ID: "taken", Subject: "x.second", CE: "{}"}}, nil
					case "unmade":
						return nil, unmade
					case "allowed meanwhile":
						if won, err := s.Approvers().SetDeviceState(ctx, d.ID, ApproverPending, ApproverAllowed); !won || err != nil {
							t.Errorf("the answer that crosses = %v, %v", won, err)
						}
					case "ended":
						return nil, nil
					}
					return []OutboxEvent{ev}, nil
				})
				if !errors.Is(err, ErrConflict) || !errors.Is(err, unmade) {
					t.Errorf("the delete = %v, want both failures", err)
				}
				var names []string
				for _, d := range gone {
					names = append(names, d.Name+" "+d.State)
				}
				slices.Sort(names)
				if got := strings.Join(names, ","); got != "ended ended,waits pending" {
					t.Errorf("the delete answered %q, want the waiting and the ended row", got)
				}
				if names := deviceNames(t, s, "u-kim"); !slices.Equal(names, []string{"refused", "unmade", "allowed meanwhile"}) {
					t.Errorf("the delete left %q", names)
				}
				if got := outboxSubjects(t, s); !slices.Equal(got, append(before, "x.waits")) {
					t.Errorf("the outbox holds %v, want one event of the row that went", got)
				}
			})
		})
	}
}
