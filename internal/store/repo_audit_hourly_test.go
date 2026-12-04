package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// hourlyBase is the hour the hourly tests count around. Rows are named by
// their offset from it in hours.
var hourlyBase = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func hourAt(off int) time.Time { return hourlyBase.Add(time.Duration(off) * time.Hour) }

func hd(kind string, off int, app, tool, outcome string, n, last int64) HourlyDelta {
	return HourlyDelta{Kind: kind, Hour: hourAt(off), App: app, Tool: tool, Outcome: outcome, N: n, LastSeq: last}
}

// hourlyFill answers count deltas of kind call in hour off, each a new name
// of the app fill with outcome allowed and N 1.
func hourlyFill(kind string, off, count int) []HourlyDelta {
	out := make([]HourlyDelta, count)
	for i := range out {
		out[i] = hd(kind, off, "fill", fmt.Sprintf("t%03d", i), "allowed", 1, int64(i+1))
	}
	return out
}

// hourlyDump reads every row of audit_hourly as "kind +off app/tool
// outcome n=N last=L", sorted. Rows of the app fill are left out and
// counted per kind and hour offset instead.
func hourlyDump(t *testing.T, s Store) ([]string, map[string]int) {
	t.Helper()
	sq := s.(*sqlStore)
	rows, err := sq.query(context.Background(), `SELECT kind, hour, app, tool, outcome, n, last_seq FROM audit_hourly`)
	if err != nil {
		t.Fatalf("read audit_hourly: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	fill := map[string]int{}
	for rows.Next() {
		var kind, app, tool, outcome string
		var hour scanTime
		var n, last int64
		if err := rows.Scan(&kind, &hour, &app, &tool, &outcome, &n, &last); err != nil {
			t.Fatal(err)
		}
		off := int(hour.t.Sub(hourlyBase) / time.Hour)
		if app == "fill" {
			fill[fmt.Sprintf("%s %+d", kind, off)]++
			continue
		}
		out = append(out, fmt.Sprintf("%s %+d %s/%s %s n=%d last=%d", kind, off, app, tool, outcome, n, last))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out, fill
}

// TestAuditHourlyCursor pins the cursor row: absent until Start writes it
// with empty holds, and a second Start leaves it where it is. Position
// answers the row as Cursor does, without its holds.
func TestAuditHourlyCursor(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		h := s.AuditHourly()
		c, err := h.Cursor(ctx)
		if err != nil || c.Found {
			t.Fatalf("Cursor before Start = %+v, %v; want not found", c, err)
		}
		if p, err := h.Position(ctx); err != nil || p.Found {
			t.Fatalf("Position before Start = %+v, %v; want not found", p, err)
		}
		before := time.Now().UTC().Add(-time.Second)
		if err := h.Start(ctx, 10); err != nil {
			t.Fatalf("Start: %v", err)
		}
		c, err = h.Cursor(ctx)
		if err != nil || !c.Found || c.Seq != 10 || c.Holds != "" || c.UpdatedAt.Before(before) {
			t.Fatalf("Cursor after Start(10) = %+v, %v; want seq 10, empty holds, a fresh time", c, err)
		}
		if err := h.Start(ctx, 99); err != nil {
			t.Fatalf("second Start: %v", err)
		}
		if c2, err := h.Cursor(ctx); err != nil || c2.Seq != 10 || !c2.UpdatedAt.Equal(c.UpdatedAt) {
			t.Fatalf("Cursor after a second Start(99) = %+v, %v; want it unchanged at 10", c2, err)
		}
		holds := `[{"id":"h"}]`
		if err := h.Apply(ctx, 10, 12, nil, holds); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if c, err = h.Cursor(ctx); err != nil {
			t.Fatal(err)
		}
		for _, tt := range []struct {
			name string
			read func(context.Context) (HourlyCursor, error)
			want HourlyCursor
		}{
			{"Cursor", h.Cursor, HourlyCursor{Seq: 12, Holds: holds, UpdatedAt: c.UpdatedAt, Found: true}},
			{"Position", h.Position, HourlyCursor{Seq: 12, UpdatedAt: c.UpdatedAt, Found: true}},
		} {
			if got, err := tt.read(ctx); err != nil || got.Seq != tt.want.Seq || got.Holds != tt.want.Holds ||
				!got.UpdatedAt.Equal(tt.want.UpdatedAt) || got.Found != tt.want.Found {
				t.Errorf("%s after Apply = %+v, %v; want %+v", tt.name, got, err, tt.want)
			}
		}
	})
}

// TestAuditHourlyApply pins Apply: it moves the cursor from one seq to the
// next and writes the batch in one transaction, writes nothing when the
// cursor is elsewhere, adds N to a row and keeps its greater last_seq, caps
// the names of an hour, adds every call and catalog delta to the hour's
// totals, and cleans the names before any of that. A capped name the hour
// does not hold takes no row for a delta below zero or at zero, and a capped
// row the batch brings to zero is deleted, so it frees its name.
func TestAuditHourlyApply(t *testing.T) {
	type step struct {
		from, to int64
		deltas   []HourlyDelta
		holds    string
		wantErr  error
	}
	long := strings.Repeat("x", 5000)
	x255 := strings.Repeat("x", 255)
	x254 := strings.Repeat("x", 254)
	tests := []struct {
		name      string
		noStart   bool
		start     int64
		steps     []step
		want      []string
		wantFill  map[string]int
		wantSeq   int64
		wantHolds string
	}{
		{
			name:    "a cursor that moved writes nothing",
			start:   10,
			steps:   []step{{from: 5, to: 20, deltas: []HourlyDelta{hd("call", 0, "a", "t", "allowed", 1, 20)}, holds: "h", wantErr: ErrHourlyCursorMoved}},
			wantSeq: 10,
		},
		{
			name:    "no cursor row writes nothing",
			noStart: true,
			steps:   []step{{from: 0, to: 10, deltas: []HourlyDelta{hd("call", 0, "a", "t", "allowed", 1, 10)}, wantErr: ErrHourlyCursorMoved}},
		},
		{
			name: "a second Apply from the same seq fails",
			steps: []step{
				{from: 0, to: 10, deltas: []HourlyDelta{hd("call", 0, "a", "t", "allowed", 2, 10)}, holds: "h1"},
				{from: 0, to: 20, deltas: []HourlyDelta{hd("call", 0, "a", "t", "denied", 5, 20)}, holds: "h2", wantErr: ErrHourlyCursorMoved},
			},
			want:      []string{"call +0 a/t allowed n=2 last=10", "total +0 / allowed n=2 last=10"},
			wantSeq:   10,
			wantHolds: "h1",
		},
		{
			name:      "an empty batch moves the cursor and the holds",
			steps:     []step{{from: 0, to: 7, holds: `{"open":["a"]}`}},
			wantSeq:   7,
			wantHolds: `{"open":["a"]}`,
		},
		{
			name: "a negative delta subtracts and the greater last_seq stays",
			steps: []step{
				{from: 0, to: 5, deltas: []HourlyDelta{hd("call", 0, "a", "t", "allowed", 3, 5)}},
				{from: 5, to: 9, deltas: []HourlyDelta{hd("call", 0, "a", "t", "allowed", -2, 4)}},
			},
			want:    []string{"call +0 a/t allowed n=1 last=5", "total +0 / allowed n=1 last=5"},
			wantSeq: 9,
		},
		{
			name: "a batch that touches three hours",
			steps: []step{{from: 0, to: 30, deltas: []HourlyDelta{
				hd("call", 0, "a", "t", "allowed", 1, 10),
				hd("call", 1, "a", "t", "allowed", 2, 20),
				hd("call", 1, "a", "t", "denied", 3, 21),
				hd("result", 1, "a", "t", "error", 1, 22),
				hd("catalog", 2, "a", "", "listed", 4, 30),
			}}},
			want: []string{
				"call +0 a/t allowed n=1 last=10",
				"call +1 a/t allowed n=2 last=20",
				"call +1 a/t denied n=3 last=21",
				"catalog +2 a/ listed n=4 last=30",
				"result +1 a/t error n=1 last=22",
				"total +0 / allowed n=1 last=10",
				"total +1 / allowed n=2 last=20",
				"total +1 / denied n=3 last=21",
				"total +2 / catalog n=4 last=30",
			},
			wantSeq: 30,
		},
		{
			name:     "a batch of 501 new names in an empty hour admits 500 and counts the rest",
			steps:    []step{{from: 0, to: 600, deltas: append(hourlyFill("call", 0, 500), hd("call", 0, "late", "t", "allowed", 1, 600))}},
			want:     []string{"call.rest +0 / allowed n=1 last=600", "total +0 / allowed n=501 last=600"},
			wantFill: map[string]int{"call +0": 500},
			wantSeq:  600,
		},
		{
			name: "an hour at 500 names",
			steps: []step{
				{from: 0, to: 500, deltas: append(hourlyFill("call", 0, 499), hd("call", 0, "keep", "k", "allowed", 1, 500))},
				{from: 500, to: 700, deltas: []HourlyDelta{
					hd("call", 0, "keep", "k", "allowed", 2, 600),
					hd("call", 0, "new", "n1", "denied", 2, 601),
					hd("call", 0, "new", "n2", "denied", 3, 602),
					hd("catalog", 0, "new", "", "listed", 4, 603),
					hd("result", 0, "new", "n1", "error", 1, 604),
					hd("hold", 0, "new", "n1", "open", 1, 605),
					hd("call", 1, "new", "n1", "denied", 1, 606),
				}},
			},
			want: []string{
				"call +0 keep/k allowed n=3 last=600",
				"call +1 new/n1 denied n=1 last=606",
				"call.rest +0 / denied n=5 last=602",
				"catalog.rest +0 / listed n=4 last=603",
				"hold +0 new/n1 open n=1 last=605",
				"result.rest +0 / error n=1 last=604",
				"total +0 / allowed n=502 last=600",
				"total +0 / catalog n=4 last=603",
				"total +0 / denied n=5 last=602",
				"total +1 / denied n=1 last=606",
			},
			wantFill: map[string]int{"call +0": 499},
			wantSeq:  700,
		},
		{
			name: "the cap counts catalog and result names with call names",
			steps: []step{
				{from: 0, to: 1, deltas: append(append(hourlyFill("catalog", 0, 200), hourlyFill("result", 0, 200)...), hourlyFill("call", 0, 100)...)},
				{from: 1, to: 2, deltas: []HourlyDelta{hd("call", 0, "new", "n1", "allowed", 1, 2)}},
			},
			want: []string{
				"call.rest +0 / allowed n=1 last=2",
				"total +0 / allowed n=101 last=100",
				"total +0 / catalog n=200 last=200",
			},
			wantFill: map[string]int{"call +0": 100, "catalog +0": 200, "result +0": 200},
			wantSeq:  2,
		},
		{
			name: "rows of other kinds do not count toward the cap",
			steps: []step{
				{from: 0, to: 1, deltas: hourlyFill("hold", 0, 500)},
				{from: 1, to: 2, deltas: []HourlyDelta{hd("call", 0, "new", "n1", "allowed", 1, 2)}},
			},
			want:     []string{"call +0 new/n1 allowed n=1 last=2", "total +0 / allowed n=1 last=2"},
			wantFill: map[string]int{"hold +0": 500},
			wantSeq:  2,
		},
		{
			name: "a NUL in a name is removed",
			steps: []step{{from: 0, to: 1, deltas: []HourlyDelta{
				hd("call", 0, "a\x00pp", "to\x00ol", "allowed", 1, 1),
			}}},
			want:    []string{"call +0 app/tool allowed n=1 last=1", "total +0 / allowed n=1 last=1"},
			wantSeq: 1,
		},
		{
			name: "invalid UTF-8 in a name is replaced",
			steps: []step{{from: 0, to: 1, deltas: []HourlyDelta{
				hd("call", 0, "a\xffb", "t", "allowed", 1, 1),
			}}},
			want:    []string{"call +0 a�b/t allowed n=1 last=1", "total +0 / allowed n=1 last=1"},
			wantSeq: 1,
		},
		{
			name: "a name of 5000 bytes is cut to 256",
			steps: []step{{from: 0, to: 1, deltas: []HourlyDelta{
				hd("call", 0, "a", long, "allowed", 1, 1),
				hd("call", 0, long, "t", "allowed", 1, 1),
			}}},
			want: []string{
				"call +0 a/" + long[:256] + " allowed n=1 last=1",
				"call +0 " + long[:256] + "/t allowed n=1 last=1",
				"total +0 / allowed n=2 last=1",
			},
			wantSeq: 1,
		},
		{
			name: "a rune across the cut goes whole",
			steps: []step{{from: 0, to: 1, deltas: []HourlyDelta{
				hd("call", 0, "a", x255+"é", "allowed", 1, 1),
				hd("call", 0, "b", x254+"é", "allowed", 1, 1),
			}}},
			want: []string{
				"call +0 a/" + x255 + " allowed n=1 last=1",
				"call +0 b/" + x254 + "é allowed n=1 last=1",
				"total +0 / allowed n=2 last=1",
			},
			wantSeq: 1,
		},
		{
			name: "two names that collide after cleaning merge",
			steps: []step{{from: 0, to: 9, deltas: []HourlyDelta{
				hd("call", 0, "ab", "t", "allowed", 2, 9),
				hd("call", 0, "a\x00b", "t", "allowed", 3, 7),
				hd("call", 0, "c", long+"1", "allowed", 1, 4),
				hd("call", 0, "c", long+"2", "allowed", 1, 5),
			}}},
			want: []string{
				"call +0 ab/t allowed n=5 last=9",
				"call +0 c/" + long[:256] + " allowed n=2 last=5",
				"total +0 / allowed n=7 last=9",
			},
			wantSeq: 9,
		},
		{
			name: "names that merge count once toward the cap",
			steps: []step{
				{from: 0, to: 1, deltas: hourlyFill("call", 0, 499)},
				{from: 1, to: 2, deltas: []HourlyDelta{
					hd("call", 0, "ab", "t", "allowed", 1, 2),
					hd("call", 0, "a\x00b", "t", "allowed", 1, 2),
					hd("call", 0, "zz", "t", "allowed", 1, 2),
				}},
			},
			want: []string{
				"call +0 ab/t allowed n=2 last=2",
				"call.rest +0 / allowed n=1 last=2",
				"total +0 / allowed n=502 last=499",
			},
			wantFill: map[string]int{"call +0": 499},
			wantSeq:  2,
		},
		{
			name: "a kind and an outcome are cut to 64 bytes",
			steps: []step{{from: 0, to: 1, deltas: []HourlyDelta{
				hd(strings.Repeat("k", 100), 0, "a", "t", strings.Repeat("o", 50)+"\x00"+strings.Repeat("o", 50), 1, 1),
			}}},
			want:    []string{strings.Repeat("k", 64) + " +0 a/t " + strings.Repeat("o", 64) + " n=1 last=1"},
			wantSeq: 1,
		},
		{
			name:      "a NUL in the holds is removed",
			steps:     []step{{from: 0, to: 1, holds: `{"open":["a` + "\x00" + `b"]}`}},
			wantSeq:   1,
			wantHolds: `{"open":["ab"]}`,
		},
		{
			name: "a negative delta of a name the hour does not hold goes to the rest row of its kind",
			steps: []step{{from: 0, to: 1, deltas: []HourlyDelta{
				hd("call", 0, "a", "t", "approval", -1, 0),
				hd("result", 0, "a", "", "ok", -1, 0),
			}}},
			want:    []string{"call.rest +0 / approval n=-1 last=0", "result.rest +0 / ok n=-1 last=0", "total +0 / approval n=-1 last=0"},
			wantSeq: 1,
		},
		{
			name:    "a negative delta of a kind without a cap keeps its name",
			steps:   []step{{from: 0, to: 1, deltas: []HourlyDelta{hd("hold", 0, "a", "t", "open", -1, 0)}}},
			want:    []string{"hold +0 a/t open n=-1 last=0"},
			wantSeq: 1,
		},
		{
			name:    "a zero delta of a name the hour does not hold is dropped",
			steps:   []step{{from: 0, to: 1, deltas: []HourlyDelta{hd("call", 0, "a", "t", "approval", 0, 1)}}},
			wantSeq: 1,
		},
		{
			name: "a zero delta of a name the hour holds keeps the row and the newer last_seq",
			steps: []step{
				{from: 0, to: 1, deltas: []HourlyDelta{hd("call", 0, "a", "t", "approval", 1, 1)}},
				{from: 1, to: 9, deltas: []HourlyDelta{hd("call", 0, "a", "t", "approval", 0, 9)}},
			},
			want:    []string{"call +0 a/t approval n=1 last=9", "total +0 / approval n=1 last=9"},
			wantSeq: 9,
		},
		{
			name: "a row of a capped kind that a batch brings to zero is deleted",
			steps: []step{
				{from: 0, to: 1, deltas: []HourlyDelta{
					hd("call", 0, "a", "t", "approval", 1, 1),
					hd("catalog", 0, "a", "", "allowed", 1, 1),
					hd("call", 1, "b", "t", "approval", 1, 1),
				}},
				{from: 1, to: 2, deltas: []HourlyDelta{
					hd("call", 0, "a", "t", "approval", -1, 0),
					hd("catalog", 0, "a", "", "allowed", -1, 0),
					hd("call", 0, "a", "", "allowed", 1, 2),
				}},
			},
			want: []string{
				"call +0 a/ allowed n=1 last=2",
				"call +1 b/t approval n=1 last=1",
				"total +0 / allowed n=1 last=2",
				"total +0 / approval n=0 last=1",
				"total +0 / catalog n=0 last=1",
				"total +1 / approval n=1 last=1",
			},
			wantSeq: 2,
		},
		{
			name: "a name whose row went to zero frees its place under the cap",
			steps: []step{
				{from: 0, to: 1, deltas: append(hourlyFill("call", 0, 499), hd("call", 0, "x", "t", "approval", 1, 1))},
				{from: 1, to: 2, deltas: []HourlyDelta{hd("call", 0, "x", "t", "approval", -1, 0)}},
				{from: 2, to: 3, deltas: []HourlyDelta{hd("call", 0, "y", "t", "denied", 1, 3)}},
			},
			want: []string{
				"call +0 y/t denied n=1 last=3",
				"total +0 / allowed n=499 last=499",
				"total +0 / approval n=0 last=1",
				"total +0 / denied n=1 last=3",
			},
			wantFill: map[string]int{"call +0": 499},
			wantSeq:  3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ctx := context.Background()
				h := s.AuditHourly()
				if !tt.noStart {
					if err := h.Start(ctx, tt.start); err != nil {
						t.Fatalf("Start: %v", err)
					}
				}
				for i, st := range tt.steps {
					err := h.Apply(ctx, st.from, st.to, st.deltas, st.holds)
					if st.wantErr == nil && err != nil || st.wantErr != nil && !errors.Is(err, st.wantErr) {
						t.Fatalf("step %d: Apply(%d, %d) = %v, want %v", i, st.from, st.to, err, st.wantErr)
					}
				}
				got, fill := hourlyDump(t, s)
				if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
					t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
				}
				if want := tt.wantFill; len(want)+len(fill) > 0 && !reflect.DeepEqual(fill, want) {
					t.Errorf("rows of the app fill = %v, want %v", fill, want)
				}
				c, err := h.Cursor(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if c.Found == tt.noStart || c.Found && (c.Seq != tt.wantSeq || c.Holds != tt.wantHolds) {
					t.Errorf("cursor = %+v, want found %v at %d with holds %q", c, !tt.noStart, tt.wantSeq, tt.wantHolds)
				}
			})
		})
	}
}

// TestAuditHourlyPrune pins Prune: it deletes the rows of the hours before
// the bound, answers how many, and leaves the bound's hour and the cursor.
func TestAuditHourlyPrune(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		h := s.AuditHourly()
		if err := h.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := h.Apply(ctx, 0, 3, []HourlyDelta{
			hd("call", -2, "a", "t", "allowed", 1, 1),
			hd("result", -2, "a", "t", "ok", 1, 1),
			hd("call", -1, "a", "t", "allowed", 1, 2),
			hd("call", 0, "a", "t", "allowed", 1, 3),
		}, "h"); err != nil {
			t.Fatal(err)
		}
		n, err := h.Prune(ctx, hourAt(-1))
		if err != nil || n != 3 {
			t.Fatalf("Prune = %d, %v; want 3 rows", n, err)
		}
		got, _ := hourlyDump(t, s)
		want := []string{
			"call +0 a/t allowed n=1 last=3",
			"call -1 a/t allowed n=1 last=2",
			"total +0 / allowed n=1 last=3",
			"total -1 / allowed n=1 last=2",
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("rows after Prune:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if c, err := h.Cursor(ctx); err != nil || c.Seq != 3 || c.Holds != "h" {
			t.Errorf("cursor after Prune = %+v, %v; want it at 3", c, err)
		}
	})
}

// TestAuditHourlyReads pins the reads against a small fixture whose answers
// are counted by hand. The window starts at hour 0; hour -1 lies before it.
// A first batch writes the rows the fixture then brings below zero, as the
// count moves holds away from rows it wrote before.
func TestAuditHourlyReads(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		h := s.AuditHourly()
		if err := h.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := h.Apply(ctx, 0, 1, []HourlyDelta{
			hd("call", 1, "a2", "t9", "approval", 1, 0),
			hd("call", 1, "a5", "t5", "allowed", 2, 0),
			hd("call", -2, "a7", "t7", "denied", 1, 0),
		}, ""); err != nil {
			t.Fatal(err)
		}
		if err := h.Apply(ctx, 1, 32, []HourlyDelta{
			hd("call", -3, "a7", "t7", "denied", 2, 2),
			hd("call", -2, "a7", "t7", "denied", -2, 3),
			hd("call", -1, "a1", "t1", "denied", 7, 1),
			hd("call", 0, "a1", "t1", "allowed", 5, 10),
			hd("call", 0, "a1", "t1", "denied", 2, 11),
			hd("call", 0, "a2", "t9", "approval", 1, 12),
			hd("result", 0, "a1", "t1", "error", 1, 13),
			hd("catalog", 0, "a3", "", "listed", 4, 14),
			hd("call", 0, "a5", "t5", "allowed", 2, 15),
			hd("call", 0, "a9", "t3", "allowed", 1, 16),
			hd("call", 1, "a1", "t1", "denied", 3, 20),
			hd("call", 1, "a2", "t9", "approval", -2, 21),
			hd("result", 1, "a2", "t9", "timeout", 2, 22),
			hd("result", 1, "a1", "t1", "tool_error", 1, 23),
			hd("result", 1, "a1", "t1", "ok", 9, 24),
			hd("call", 1, "a5", "t5", "allowed", -4, 25),
			hd("result", 1, "a4", "t4", "error", 3, 26),
			hd("call", 2, "a2", "t8", "allowed", 4, 30),
			hd("call", 2, "a3", "t2", "denied", 1, 31),
			hd("call", 2, "a2", "t8", "denied", 1, 32),
		}, ""); err != nil {
			t.Fatal(err)
		}
		totals := func(since time.Time) (string, error) {
			rows, err := h.Totals(ctx, since)
			var out []string
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%+d %s %d", int(r.Hour.Sub(hourlyBase)/time.Hour), r.Outcome, r.N))
			}
			return strings.Join(out, ", "), err
		}
		sums := func(kind string, since, until time.Time) (string, error) {
			m, err := h.Sums(ctx, kind, since, until)
			if m == nil && err == nil {
				return "nil map", nil
			}
			var out []string
			for k, v := range m {
				out = append(out, fmt.Sprintf("%s %d", k, v))
			}
			sort.Strings(out)
			return strings.Join(out, ", "), err
		}
		stopped := func(since, until time.Time, limit int) (string, error) {
			rows, err := h.Stopped(ctx, since, until, limit)
			var out []string
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%s/%s %s %d last=%d", r.App, r.Tool, r.Outcome, r.N, r.LastSeq))
			}
			return strings.Join(out, ", "), err
		}
		servers := func(since, until time.Time, limit int) (string, error) {
			rows, err := h.Servers(ctx, since, until, limit)
			var out []string
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%s %d/%d/%d", r.App, r.Calls, r.Denied, r.Failed))
			}
			return strings.Join(out, ", "), err
		}
		cut := func(since, until time.Time) (string, error) {
			b, err := h.NamesCut(ctx, since, until)
			return fmt.Sprint(b), err
		}
		var zero time.Time
		halfPast := hourAt(0).Add(500 * time.Millisecond)
		tests := []struct {
			name string
			read func() (string, error)
			want string
		}{
			{"totals by hour", func() (string, error) { return totals(hourAt(0)) },
				"+0 allowed 8, +0 approval 1, +0 catalog 4, +0 denied 2, +1 allowed -2, +1 approval -1, +1 denied 3, +2 allowed 4, +2 denied 2"},
			{"totals from inside an hour leave that hour out", func() (string, error) { return totals(halfPast) },
				"+1 allowed -2, +1 approval -1, +1 denied 3, +2 allowed 4, +2 denied 2"},
			{"call sums without an upper bound", func() (string, error) { return sums("call", hourAt(0), zero) },
				"allowed 10, approval 0, denied 7"},
			{"call sums below an upper bound", func() (string, error) { return sums("call", hourAt(0), hourAt(2)) },
				"allowed 6, approval 0, denied 5"},
			{"call sums of the hour before the window", func() (string, error) { return sums("call", hourAt(-1), hourAt(0)) },
				"denied 7"},
			{"result sums", func() (string, error) { return sums("result", hourAt(0), zero) },
				"error 4, ok 9, timeout 2, tool_error 1"},
			{"sums of a kind with no rows", func() (string, error) { return sums("nothing", hourAt(-1), zero) }, ""},
			{"stopped leaves a zero sum out and orders by sum, then app", func() (string, error) { return stopped(hourAt(0), zero, 10) },
				"a1/t1 denied 5 last=20, a2/t8 denied 1 last=32, a3/t2 denied 1 last=31"},
			{"stopped under a limit", func() (string, error) { return stopped(hourAt(0), zero, 2) },
				"a1/t1 denied 5 last=20, a2/t8 denied 1 last=32"},
			{"stopped with the hour before the window", func() (string, error) { return stopped(hourAt(-1), zero, 1) },
				"a1/t1 denied 12 last=20"},
			{"stopped below an upper bound", func() (string, error) { return stopped(hourAt(0), hourAt(2), 10) },
				"a1/t1 denied 5 last=20"},
			{"stopped names the newest record of a row above zero", func() (string, error) { return stopped(hourAt(-3), hourAt(-1), 10) },
				"a7/t7 denied 1 last=2"},
			{"servers leave an app without calls out and order by calls, then app", func() (string, error) { return servers(hourAt(0), zero, 10) },
				"a1 10/5/2, a2 5/1/2, a3 1/1/0, a9 1/0/0"},
			{"servers under a limit", func() (string, error) { return servers(hourAt(0), zero, 2) }, "a1 10/5/2, a2 5/1/2"},
			{"servers of the last hour", func() (string, error) { return servers(hourAt(2), zero, 10) }, "a2 5/1/0, a3 1/1/0"},
			{"servers below an upper bound", func() (string, error) { return servers(hourAt(0), hourAt(2), 10) }, "a1 10/5/2, a9 1/0/0"},
			{"no names cut", func() (string, error) { return cut(hourAt(-1), zero) }, "false"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := tt.read()
				if err != nil {
					t.Fatal(err)
				}
				if got != tt.want {
					t.Errorf("got %q, want %q", got, tt.want)
				}
			})
		}

		if err := h.Apply(ctx, 32, 33, []HourlyDelta{hd("call.rest", -1, "", "", "allowed", 1, 33)}, ""); err != nil {
			t.Fatal(err)
		}
		for _, tt := range []struct {
			since, until time.Time
			want         string
		}{{hourAt(0), zero, "false"}, {hourAt(-1), zero, "true"}, {hourAt(-1), hourAt(0), "true"}, {hourAt(-2), hourAt(-1), "false"}} {
			if got, err := cut(tt.since, tt.until); err != nil || got != tt.want {
				t.Errorf("NamesCut(%v, %v) = %s, %v; want %s", tt.since, tt.until, got, err, tt.want)
			}
		}
	})
}

// TestAuditHourlyMigration pins migration 52 on both stores: the move down
// drops both tables with their rows, and the move up brings them back
// empty.
func TestAuditHourlyMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 52 {
			t.Fatalf("newest migration = %d, want 52 or later", head)
		}
		h := s.AuditHourly()
		if err := h.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := h.Apply(ctx, 0, 1, []HourlyDelta{hd("call", 0, "a", "t", "allowed", 1, 1)}, "h"); err != nil {
			t.Fatal(err)
		}
		for v := head; v >= 52; v-- {
			if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
				t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
			}
		}
		for _, table := range []string{"audit_hourly", "audit_hourly_cursor"} {
			var n int
			if err := sq.queryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err == nil {
				t.Errorf("below 52 the table %s still answers %d rows, want it gone", table, n)
			}
		}
		if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
			t.Fatalf("MigrateTo(head) = %d, %v", got, err)
		}
		if rows, _ := hourlyDump(t, s); len(rows) != 0 {
			t.Errorf("after the move up again the table holds %v, want it empty", rows)
		}
		if c, err := h.Cursor(ctx); err != nil || c.Found {
			t.Errorf("after the move up again Cursor = %+v, %v; want not found", c, err)
		}
	})
}
