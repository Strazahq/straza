package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestTimeArgWidth pins what tArg hands each driver. sqlite gets UTC text
// with exactly nine fraction digits, so every time it stores has one width.
// Postgres gets the time.Time itself in UTC, to the nanosecond.
func TestTimeArgWidth(t *testing.T) {
	second := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		at   time.Time
		text string
	}{
		{"a whole second", second, "2026-12-05T10:00:00.000000000Z"},
		{"a fraction that ends in zeros", second.Add(120 * time.Millisecond), "2026-12-05T10:00:00.120000000Z"},
		{"a microsecond, as now truncates", second.Add(123457 * time.Microsecond), "2026-12-05T10:00:00.123457000Z"},
		{"a nanosecond a caller passed", second.Add(123456789 * time.Nanosecond), "2026-12-05T10:00:00.123456789Z"},
		{"a time in another zone is written in UTC", second.Add(500 * time.Millisecond).In(time.FixedZone("UTC+2", 2*60*60)), "2026-12-05T10:00:00.500000000Z"},
		{"the zero time, the users list's never-seen value", time.Time{}, "0001-01-01T00:00:00.000000000Z"},
	}
	lite := &sqlStore{d: dialectSQLite}
	pg := &sqlStore{d: dialectPostgres}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := lite.tArg(tc.at); got != tc.text {
				t.Errorf("sqlite tArg = %#v, want %q", got, tc.text)
			}
			got, ok := pg.tArg(tc.at).(time.Time)
			if !ok || !got.Equal(tc.at) || got.Location() != time.UTC || got.Nanosecond() != tc.at.Nanosecond() {
				t.Errorf("postgres tArg = %#v, want the time.Time %v in UTC", pg.tArg(tc.at), tc.at.UTC())
			}
		})
	}
}

// putOutbox writes one unpublished outbox row with created_at spelled out,
// because Insert stamps the clock itself. A time.Time goes through tArg, as
// Insert writes it, and a string is stored as it is.
func putOutbox(t *testing.T, s Store, id string, createdAt any) {
	t.Helper()
	sq := s.(*sqlStore)
	if at, ok := createdAt.(time.Time); ok {
		createdAt = sq.tArg(at)
	}
	if _, err := sq.exec(context.Background(), `INSERT INTO events_outbox (id, subject, ce, published, attempts, created_at)
		VALUES ($1, $2, $3, FALSE, 0, $4)`, id, "straza.audit.tool", `{"id":"`+id+`"}`, createdAt); err != nil {
		t.Fatalf("insert %s at %v: %v", id, createdAt, err)
	}
}

// outboxOrder reads the whole outbox oldest first through ListUnpublished
// and newest first through ListRecent, both ordered by created_at, and
// fails the test unless each lists want in its direction.
func outboxOrder(t *testing.T, s Store, want []string) {
	t.Helper()
	ctx := context.Background()
	ids := func(rows []OutboxEvent) string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return strings.Join(out, ",")
	}
	reversed := make([]string, len(want))
	for i, id := range want {
		reversed[len(want)-1-i] = id
	}
	oldest, err := s.Outbox().ListUnpublished(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(oldest); got != strings.Join(want, ",") {
		t.Errorf("ListUnpublished = %s, want %s", got, strings.Join(want, ","))
	}
	newest, err := s.Outbox().ListRecent(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(newest); got != strings.Join(reversed, ",") {
		t.Errorf("ListRecent = %s, want %s", got, strings.Join(reversed, ","))
	}
}

// TestOutboxTimeOrderInsideOneSecond pins that rows written inside one
// second list in time order both ways. Each case writes the rows latest
// first, so the insert order cannot put them right. Without the trailing
// zeros, the text of each fraction in the first case is the start of the
// text of the next later one.
func TestOutboxTimeOrderInsideOneSecond(t *testing.T) {
	second := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		at   []time.Duration // offsets from second, earliest first
	}{
		{"fractions of .1, .12, .12345 and .123457", []time.Duration{100 * time.Millisecond, 120 * time.Millisecond, 123450 * time.Microsecond, 123457 * time.Microsecond}},
		{"a whole second before a fraction of it", []time.Duration{0, 500 * time.Millisecond}},
		{"a microsecond before a nanosecond a caller passed", []time.Duration{123450 * time.Microsecond, 123456100 * time.Nanosecond}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				want := make([]string, len(tc.at))
				for i := range tc.at {
					want[i] = "row-" + string(rune('a'+i))
				}
				for i := len(tc.at) - 1; i >= 0; i-- {
					putOutbox(t, s, want[i], second.Add(tc.at[i]))
				}
				outboxOrder(t, s, want)
			})
		})
	}
}

// TestSessionsKeysetWalkInsideOneSecond pins a keyset walk under the
// last_seen sort whose page boundaries fall inside one second: every
// session comes back exactly once, in time order, and two sessions seen at
// one instant newest id first. The cursor carries the value as the server
// mints it, RFC3339Nano text, and the store writes it through tArg.
func TestSessionsKeysetWalkInsideOneSecond(t *testing.T) {
	second := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	seen := []time.Duration{
		-time.Second + 999999*time.Microsecond,
		0,
		100 * time.Millisecond,
		120 * time.Millisecond,
		120 * time.Millisecond,
		123450 * time.Microsecond,
		123457 * time.Microsecond,
		time.Second,
	}
	cases := []struct {
		name string
		size int
		asc  bool
	}{
		{"pages of one, newest first", 1, false},
		{"pages of one, oldest first", 1, true},
		{"pages of two, newest first", 2, false},
		{"pages of two, oldest first", 2, true},
		{"pages of three, newest first", 3, false},
		{"pages of three, oldest first", 3, true},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		u, err := s.Users().Create(ctx, User{Username: "kim", Status: UserActive})
		if err != nil {
			t.Fatal(err)
		}
		// Sessions are created latest seen first, so their ids, which
		// follow creation, run against the time order.
		at := map[string]time.Time{}
		for i := len(seen) - 1; i >= 0; i-- {
			ses, err := s.Sessions().Create(ctx, Session{UserID: u.ID, HarnessName: "h", HarnessVersion: "1"})
			if err != nil {
				t.Fatal(err)
			}
			at[ses.ID] = second.Add(seen[i])
			if err := s.Sessions().Touch(ctx, ses.ID, at[ses.ID]); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var all []Session
				c := Cursor{}
				for range len(seen) + 1 {
					page, err := s.Sessions().Page(ctx, SessionFilter{UserID: u.ID}, Sort{Key: "last_seen", Asc: tc.asc}, c, tc.size)
					if err != nil {
						t.Fatal(err)
					}
					all = append(all, page...)
					if len(page) < tc.size {
						break
					}
					last := page[len(page)-1]
					c = Cursor{Value: last.LastSeen.UTC().Format(time.RFC3339Nano), ID: last.ID}
				}
				once := map[string]int{}
				for _, x := range all {
					once[x.ID]++
				}
				if len(all) != len(seen) || len(once) != len(seen) {
					t.Fatalf("walked %d rows over %d ids, want %d once each", len(all), len(once), len(seen))
				}
				for i, x := range all {
					if !x.LastSeen.Equal(at[x.ID]) {
						t.Errorf("row %d reads last_seen %s, want %s", i, x.LastSeen.Format(time.RFC3339Nano), at[x.ID].Format(time.RFC3339Nano))
					}
				}
				for i := 1; i < len(all); i++ {
					a, b := at[all[i-1].ID], at[all[i].ID]
					cmp := a.Compare(b)
					if (tc.asc && cmp > 0) || (!tc.asc && cmp < 0) || (cmp == 0 && all[i-1].ID < all[i].ID) {
						t.Errorf("row %d at %s before row %d at %s breaks the order", i-1, a.Format(time.RFC3339Nano), i, b.Format(time.RFC3339Nano))
					}
				}
			})
		}
	})
}

// TestOldTimeTextBesideNewRows pins that a row an older strazad wrote, its
// time as RFC3339Nano text without trailing zeros, lists in time order
// beside rows in tArg's nine-digit text of other seconds. Two texts of
// different seconds differ first in the seconds, whatever their widths.
// Inside a second that holds both forms, an old text sorts after a new text
// whose fraction starts with the old one's digits, so for created times,
// which an older strazad wrote before every new row, only the second of the
// upgrade can list out of order.
func TestOldTimeTextBesideNewRows(t *testing.T) {
	second := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	type row struct {
		old bool
		at  time.Duration // offset from second
	}
	cases := []struct {
		name string
		rows []row // earliest first
	}{
		{"old rows of earlier seconds before new rows", []row{{true, -2 * time.Second}, {true, -time.Second + 120*time.Millisecond}, {false, 100 * time.Millisecond}, {false, 123457 * time.Microsecond}, {false, time.Second}}},
		{"an old fraction between new rows of the seconds around it", []row{{false, -time.Second + 500*time.Millisecond}, {true, 120 * time.Millisecond}, {false, time.Second + 100*time.Millisecond}}},
		{"an old whole second between new rows of the seconds around it", []row{{false, -time.Second + 999999*time.Microsecond}, {true, 0}, {false, time.Second}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				want := make([]string, len(tc.rows))
				for i := len(tc.rows) - 1; i >= 0; i-- {
					r := tc.rows[i]
					want[i] = "new-" + string(rune('a'+i))
					var createdAt any = second.Add(r.at)
					if r.old {
						want[i] = "old-" + string(rune('a'+i))
						createdAt = second.Add(r.at).Format(time.RFC3339Nano)
					}
					putOutbox(t, s, want[i], createdAt)
				}
				outboxOrder(t, s, want)
			})
		})
	}
}

// TestOutboxInsertThenBatchOrder pins the order of one row from Insert
// followed by two from InsertBatch, listed and drained oldest first. A run
// meets the case where the order can break only by chance, so the single
// row's created_at is moved, through tArg as Insert writes it, to an instant
// before the batch inside the batch's second whose text without trailing
// zeros starts the batch rows' text. The move can land on the batch's
// microsecond, a tie on Postgres, which keeps microseconds only, so the test
// runs on sqlite alone.
func TestOutboxInsertThenBatchOrder(t *testing.T) {
	cases := []struct {
		name  string
		round time.Duration
	}{
		{"the single row on the batch's whole second", time.Second},
		{"the single row on the batch's tenth of a second", 100 * time.Millisecond},
		{"the single row on the batch's ten microseconds", 10 * time.Microsecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ctx := context.Background()
				sq := s.(*sqlStore)
				if sq.d != dialectSQLite {
					t.Skip("the moved row can tie the batch on Postgres")
				}
				one, err := s.Outbox().Insert(ctx, OutboxEvent{Subject: "straza.audit.tool", CE: `{"id":"ce-1"}`})
				if err != nil {
					t.Fatal(err)
				}
				batch := []OutboxEvent{
					{Subject: "straza.audit.tool", CE: `{"id":"ce-2"}`},
					{Subject: "straza.audit.tool", CE: `{"id":"ce-3"}`},
				}
				if _, err := s.Outbox().InsertBatch(ctx, batch); err != nil {
					t.Fatal(err)
				}
				at := batch[0].CreatedAt.Truncate(tc.round)
				if _, err := sq.exec(ctx, `UPDATE events_outbox SET created_at = $1 WHERE id = $2`, sq.tArg(at), one.ID); err != nil {
					t.Fatal(err)
				}
				want := []string{one.ID, batch[0].ID, batch[1].ID}
				outboxOrder(t, s, want)
				var drained []string
				if _, _, err := s.Outbox().DrainClaimed(ctx, false, 10, func(e OutboxEvent) error {
					drained = append(drained, e.ID)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if strings.Join(drained, ",") != strings.Join(want, ",") {
					t.Errorf("DrainClaimed published %v, want %v", drained, want)
				}
			})
		})
	}
}
