package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

// olderHourlyWrites are the two statements with which a strazad of an older
// release writes the cursor of the hourly count: Start and Apply as release
// 2.5.0 sends them.
var olderHourlyWrites = map[string]string{
	"start": `INSERT INTO audit_hourly_cursor (id, seq, holds, updated_at) VALUES (1, $1, '', $2)
		ON CONFLICT (id) DO NOTHING`,
	"apply": `UPDATE audit_hourly_cursor SET seq = $1, holds = $2, updated_at = $3
			WHERE id = 1 AND seq = $4`,
}

// TestAuditHourlyRefusesAnOlderWriter pins on both stores that a strazad of
// an older release, which counts no approved requests by tool, can neither
// make the cursor nor move it, before this release has made it and after.
// Its reads answer, and this release counts on as if it were alone.
func TestAuditHourlyRefusesAnOlderWriter(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		h := s.AuditHourly()
		at := sq.tArg(now())
		refused := func(when string) {
			t.Helper()
			if _, err := sq.exec(ctx, olderHourlyWrites["start"], 0, at); err == nil {
				t.Errorf("%s an older release made the cursor", when)
			}
			for _, from := range []int64{0, 5, 9} {
				res, err := sq.exec(ctx, olderHourlyWrites["apply"], from+7, "[]", at, from)
				if err != nil {
					continue
				}
				if n, err := res.RowsAffected(); err != nil || n != 0 {
					t.Errorf("%s an older release moved the cursor from %d: %d rows, %v", when, from, n, err)
				}
			}
		}
		refused("before the first count")
		if c, err := h.Cursor(ctx); err != nil || c.Found {
			t.Fatalf("Cursor = %+v, %v; want none", c, err)
		}
		if err := h.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		refused("at the start")
		if err := h.Apply(ctx, 0, 5, []HourlyDelta{hd("approved", 0, "ghapp", "pr_merge", "approved", 1, 5)}, ""); err != nil {
			t.Fatal(err)
		}
		refused("after a page")
		if err := h.Apply(ctx, 5, 9, nil, "[]"); err != nil {
			t.Fatal(err)
		}
		refused("after a page that counted nothing")
		var seq int64
		if err := sq.queryRow(ctx, `SELECT seq FROM audit_hourly_cursor WHERE id = 1`).Scan(&seq); err != nil || seq != 9 {
			t.Errorf("an older release reads the cursor at %d, %v; want 9", seq, err)
		}
		if got, _ := hourlyDump(t, s); !reflect.DeepEqual(got, []string{"approved +0 ghapp/pr_merge approved n=1 last=5"}) {
			t.Errorf("rows = %v", got)
		}
	})
}

// TestAuditHourlyApprovedMigration pins migration 59 on both stores. The
// move up empties a table that an older release counted, so the hours are
// counted again with their approved requests. The move down keeps every
// other count, the position and the open holds, and an older release counts
// on from there.
func TestAuditHourlyApprovedMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 59 {
			t.Fatalf("newest migration = %d, want 59 or later", head)
		}
		h := s.AuditHourly()
		down := func() {
			t.Helper()
			for v := head; v >= 59; v-- {
				if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
					t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
				}
			}
		}
		up := func() {
			t.Helper()
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(%d) = %d, %v", head, got, err)
			}
			if rows, _ := hourlyDump(t, s); len(rows) != 0 {
				t.Errorf("after the move up the table holds %v, want it empty", rows)
			}
			if c, err := h.Cursor(ctx); err != nil || c.Found {
				t.Errorf("after the move up Cursor = %+v, %v; want none", c, err)
			}
		}
		if err := h.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := h.Apply(ctx, 0, 7, []HourlyDelta{
			hd("call", 0, "a", "t", "denied", 2, 4),
			hd("approval", 0, "", "", "approved", 3, 7),
			hd("approved", 0, "a", "t", "approved", 2, 7),
			hd("approved.rest", 0, "", "", "approved", 1, 6),
		}, `[{"id":"h"}]`); err != nil {
			t.Fatal(err)
		}
		want := []string{"approval +0 / approved n=3 last=7", "call +0 a/t denied n=2 last=4", "total +0 / denied n=2 last=4"}

		down()
		if got, _ := hourlyDump(t, s); !reflect.DeepEqual(got, want) {
			t.Errorf("rows after the move down:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if c, err := h.Cursor(ctx); err != nil || !c.Found || c.Seq != 7 || c.Holds != `[{"id":"h"}]` {
			t.Errorf("cursor after the move down = %+v, %v; want it at 7 with its holds", c, err)
		}
		if res, err := sq.exec(ctx, olderHourlyWrites["apply"], 9, "[]", sq.tArg(now()), 7); err != nil {
			t.Errorf("the older release does not count on: %v", err)
		} else if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Errorf("the older release moved %d cursors, %v; want 1", n, err)
		}
		up()

		// An older release that never made the cursor leaves none behind.
		down()
		if _, err := sq.exec(ctx, olderHourlyWrites["start"], 3, sq.tArg(now())); err != nil {
			t.Fatalf("the older release does not start its count: %v", err)
		}
		up()
	})
}

// TestAuditHourlyApproved pins the approved requests by tool: they are
// counted in rows of their own kind and in no total, they share the cap on
// the names of an hour, and the read answers the tools by count and then by
// name, each with the newest record, and leaves requests without a name out.
func TestAuditHourlyApproved(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		h := s.AuditHourly()
		if err := h.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := h.Apply(ctx, 0, 40, append(hourlyFill("call", 3, 500),
			hd("approved", -1, "ghapp", "pr_merge", "approved", 9, 1),
			hd("approved", 0, "ghapp", "pr_merge", "approved", 1, 10),
			hd("approved", 0, "", "shell.exec", "approved", 2, 12),
			hd("approved", 1, "ghapp", "pr_merge", "approved", 1, 20),
			hd("approved", 1, "erp", "pay_invoice", "approved", 3, 21),
			hd("approved", 1, "", "", "approved", 8, 22),
			hd("call", 1, "ghapp", "pr_merge", "denied", 4, 23),
			hd("approved", 3, "ghapp", "pr_merge", "approved", 5, 40),
		), ""); err != nil {
			t.Fatal(err)
		}
		var zero time.Time
		for _, tt := range []struct {
			name         string
			since, until time.Time
			limit        int
			want         []HourlyGroup
			cut          bool
		}{
			{"the hours of a window", hourAt(0), hourAt(2), 5, []HourlyGroup{
				{App: "erp", Tool: "pay_invoice", Outcome: "approved", N: 3, LastSeq: 21},
				{App: "", Tool: "shell.exec", Outcome: "approved", N: 2, LastSeq: 12},
				{App: "ghapp", Tool: "pr_merge", Outcome: "approved", N: 2, LastSeq: 20},
			}, false},
			{"at most the limit", hourAt(0), hourAt(2), 1, []HourlyGroup{{App: "erp", Tool: "pay_invoice", Outcome: "approved", N: 3, LastSeq: 21}}, false},
			{"a window with none", hourAt(5), zero, 5, nil, false},
			{"a name past the cap of its hour has no row", hourAt(2), zero, 5, nil, true},
		} {
			got, err := h.Approved(ctx, tt.since, tt.until, tt.limit)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%s: Approved = %+v, %v; want %+v", tt.name, got, err, tt.want)
			}
			if cut, err := h.NamesCut(ctx, tt.since, tt.until); err != nil || cut != tt.cut {
				t.Errorf("%s: NamesCut = %v, %v; want %v", tt.name, cut, err, tt.cut)
			}
		}
		if totals, err := h.Sums(ctx, "total", hourAt(0), hourAt(2)); err != nil || !reflect.DeepEqual(totals, map[string]int64{"denied": 4}) {
			t.Errorf("totals = %v, %v; want the denied calls alone", totals, err)
		}
		if stopped, err := h.Stopped(ctx, hourAt(0), hourAt(2), 5); err != nil || len(stopped) != 1 || stopped[0].Outcome != "denied" {
			t.Errorf("Stopped = %+v, %v; want the denied calls alone", stopped, err)
		}
	})
}
