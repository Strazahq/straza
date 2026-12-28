package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestSnapshotReplaceActive pins the one transaction of a snapshot that
// takes the place of the active one: the snapshot, its activation and its
// events land together, or, when another snapshot is active by then, none is
// or an event cannot be written, nothing does.
func TestSnapshotReplaceActive(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		db := s.(*sqlStore).db
		if _, err := s.Snapshots().Create(ctx, Snapshot{ID: "snap-a", SignerKeyID: "k1", Blob: []byte("a")}); err != nil {
			t.Fatal(err)
		}
		state := func() (active, snaps, events string) {
			t.Helper()
			read := func(q string) string {
				rows, err := db.QueryContext(ctx, q)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = rows.Close() }()
				var ids []string
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						t.Fatal(err)
					}
					ids = append(ids, id)
				}
				return strings.Join(ids, ",")
			}
			return read(`SELECT id FROM snapshots WHERE active = TRUE ORDER BY id`), read(`SELECT id FROM snapshots ORDER BY id`),
				read(`SELECT subject FROM events_outbox ORDER BY created_at, id`)
		}
		two := []OutboxEvent{{Subject: "straza.policy.updated", CE: `{"n":1}`}, {Subject: "straza.audit.admin", CE: `{"n":2}`}}
		cases := []struct {
			name   string
			active string // the active snapshot before the call, "" for none
			id     string
			from   string
			events []OutboxEvent
			want   error
			fails  bool // an error that is not ErrConflict
			after  string
			snaps  string
			wrote  string
		}{
			{name: "the active snapshot is from", active: "snap-a", id: "snap-b", from: "snap-a", events: two,
				after: "snap-b", snaps: "snap-a,snap-b", wrote: "straza.policy.updated,straza.audit.admin"},
			{name: "another snapshot is active", active: "snap-b", id: "snap-c", from: "snap-a", events: two, want: ErrConflict, after: "snap-b", snaps: "snap-a,snap-b"},
			{name: "no snapshot is active", id: "snap-c", from: "snap-a", events: two, want: ErrConflict, snaps: "snap-a,snap-b"},
			{name: "an event that cannot be written", active: "snap-a", id: "snap-c", from: "snap-a",
				events: []OutboxEvent{{ID: "twice", Subject: "straza.policy.updated", CE: `{}`}, {ID: "twice", Subject: "straza.audit.admin", CE: `{}`}}, fails: true, after: "snap-a", snaps: "snap-a,snap-b"},
			{name: "the snapshot is stored already", active: "snap-a", id: "snap-b", from: "snap-a", events: two,
				after: "snap-b", snaps: "snap-a,snap-b", wrote: "straza.policy.updated,straza.audit.admin"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if tc.active == "" {
					if _, err := db.ExecContext(ctx, `UPDATE snapshots SET active = FALSE`); err != nil {
						t.Fatal(err)
					}
				} else if err := s.Snapshots().SetActive(ctx, tc.active); err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, `DELETE FROM events_outbox`); err != nil {
					t.Fatal(err)
				}
				err := s.Snapshots().ReplaceActive(ctx, Snapshot{ID: tc.id, SignerKeyID: "k1", Blob: []byte("blob")}, tc.from, tc.events)
				switch {
				case tc.fails && (err == nil || errors.Is(err, ErrNotFound)):
					t.Fatalf("ReplaceActive = %v, want the failed insert", err)
				case !tc.fails && !errors.Is(err, tc.want):
					t.Fatalf("ReplaceActive = %v, want %v", err, tc.want)
				}
				active, snaps, events := state()
				if active != tc.after || snaps != tc.snaps || events != tc.wrote {
					t.Errorf("active %q snapshots %q events %q, want %q, %q and %q", active, snaps, events, tc.after, tc.snaps, tc.wrote)
				}
			})
		}
		if got, err := s.Snapshots().GetByID(ctx, "snap-b"); err != nil || got.SignerKeyID != "k1" || string(got.Blob) != "blob" || got.Size != 4 || got.CreatedAt.IsZero() {
			t.Errorf("stored snapshot %+v, %v, want its key, blob, size and time", got, err)
		}

		// Two replicas that boot at once replace the same snapshot. One lands
		// with its events and the other sees a conflict and writes nothing.
		for i := range 10 {
			if err := s.Snapshots().SetActive(ctx, "snap-a"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `DELETE FROM events_outbox`); err != nil {
				t.Fatal(err)
			}
			errs := make([]error, 2)
			var wg sync.WaitGroup
			for n := range errs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs[n] = s.Snapshots().ReplaceActive(ctx, Snapshot{ID: "race-" + strconv.Itoa(i) + "-" + strconv.Itoa(n), SignerKeyID: "k1", Blob: []byte("r")}, "snap-a", two)
				}()
			}
			wg.Wait()
			if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), ErrConflict) {
				t.Fatalf("round %d: %v and %v, want one to land and one conflict", i, errs[0], errs[1])
			}
			if active, _, events := state(); !strings.HasPrefix(active, "race-"+strconv.Itoa(i)) || strings.Contains(active, ",") || events != "straza.policy.updated,straza.audit.admin" {
				t.Fatalf("round %d: active %q events %q, want the winner alone with its two events", i, active, events)
			}
		}
	})
}
