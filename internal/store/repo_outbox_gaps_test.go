package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
)

// gapRow is one row of events_outbox that a test seeds. Its created_at is
// at seconds after gapBase.
type gapRow struct {
	name    string // the row's id
	subject string // straza.audit.tool when empty
	ce      string // {"id":"ce-<name>"} when empty
	at      int
	state   string // published when empty, waiting or aside
	chained string // the text of its record in audit_log, "same" for the row's own, none when empty
	// lag is how long after the row its record was appended by the clock of
	// the replica that appended it. Zero leaves it years before the row.
	lag time.Duration
}

var gapBase = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

func gapAt(seconds int) time.Time { return gapBase.Add(time.Duration(seconds) * time.Second) }

// seedGaps writes rows to events_outbox, and to audit_log under the id that
// the chain consumer reads.
func seedGaps(t *testing.T, s Store, rows []gapRow) {
	t.Helper()
	ctx, sq := context.Background(), s.(*sqlStore)
	for _, r := range rows {
		if r.subject == "" {
			r.subject = "straza.audit.tool"
		}
		if r.ce == "" {
			r.ce = `{"id":"ce-` + r.name + `","type":"` + r.subject + `"}`
		}
		e, err := s.Outbox().Insert(ctx, OutboxEvent{ID: r.name, Subject: r.subject, CE: r.ce})
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		attempts := 0
		if r.state == "aside" {
			attempts = outboxSetAside
		}
		if _, err := sq.exec(ctx, `UPDATE events_outbox SET created_at = $1, published = $2, attempts = $3 WHERE id = $4`,
			sq.tArg(gapAt(r.at)), r.state == "", attempts, r.name); err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		if r.chained == "" {
			continue
		}
		text := r.chained
		if text == "same" {
			text = e.CE
		}
		if _, err := s.Audit().AppendChained(ctx, []ChainEvent{{CEID: audit.IDOf([]byte(e.CE)), CE: text}}, audit.Genesis, audit.Link); err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		if r.lag != 0 {
			if _, err := sq.exec(ctx, `UPDATE audit_log SET created_at = $1 WHERE ce_id = $2`, sq.tArg(gapAt(r.at).Add(r.lag)), ceIDKey(audit.IDOf([]byte(e.CE)))); err != nil {
				t.Fatalf("%s: %v", r.name, err)
			}
		}
	}
}

func gapIDs(rows []UnchainedRow) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

// TestUnchained pins which row of events_outbox counts as lost by the event
// bus: a published audit row whose record id is not in audit_log. The read
// after a mark and the read of given ids must agree on every row.
func TestUnchained(t *testing.T) {
	long := strings.Repeat("i", 300)
	tests := []struct {
		row     gapRow
		missing bool
	}{
		{gapRow{name: "chained", chained: "same"}, false},
		{gapRow{name: "not chained"}, true},
		{gapRow{name: "waiting", state: "waiting"}, false},
		{gapRow{name: "set aside", state: "aside"}, false},
		{gapRow{name: "a policy event", subject: "straza.policy.updated"}, false},
		{gapRow{name: "a revocation", subject: "straza.revocation.user"}, false},
		{gapRow{name: "an app event", subject: "straza.apps.updated"}, false},
		{gapRow{name: "an identity event", subject: "straza.identity.updated"}, false},
		{gapRow{name: "an identity record", subject: "straza.audit.identity"}, true},
		{gapRow{name: "a long id, chained", ce: `{"id":"` + long + `a"}`, chained: "same"}, false},
		{gapRow{name: "a long id, not chained", ce: `{"id":"` + long + `b"}`}, true},
		{gapRow{name: "no id", ce: `{"type":"straza.audit.tool"}`}, false},
		{gapRow{name: "an id that is a number", ce: `{"id":7}`}, false},
		{gapRow{name: "no JSON", ce: `not a record`}, false},
		{gapRow{name: "a prompt, chained without its text", subject: "straza.audit.prompt",
			ce:      `{"id":"ce-p","type":"straza.audit.prompt","data":{"content":"hello"}}`,
			chained: `{"data":{"contentBytes":5},"id":"ce-p","type":"straza.audit.prompt"}`}, false},
		{gapRow{name: "a prompt, not chained", subject: "straza.audit.prompt",
			ce: `{"id":"ce-q","type":"straza.audit.prompt","data":{"content":"hello"}}`}, true},
		{gapRow{name: "an id with a NUL, chained", ce: `{"id":"a\u0000b"}`, chained: "same"}, false},
		{gapRow{name: "an id with a NUL, not chained", ce: `{"id":"a\u0000c"}`}, true},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		var all, want []string
		for i, tt := range tests {
			tt.row.at = i
			seedGaps(t, s, []gapRow{tt.row})
			all = append(all, tt.row.name)
			if tt.missing {
				want = append(want, tt.row.name)
			}
		}

		page, err := s.Outbox().UnchainedAfter(ctx, OutboxMark{}, gapAt(len(tests)), 1000)
		if err != nil {
			t.Fatal(err)
		}
		if got := gapIDs(page.Rows); !slices.Equal(got, want) {
			t.Errorf("UnchainedAfter = %q, want %q", got, want)
		}
		if last := (OutboxMark{At: gapAt(len(tests) - 1), ID: tests[len(tests)-1].row.name}); !page.Last.At.Equal(last.At) || page.Last.ID != last.ID || page.More {
			t.Errorf("UnchainedAfter read up to %+v, more %v, want %+v and no more", page.Last, page.More, last)
		}

		rows, err := s.Outbox().Unchained(ctx, append(all, "no such row"))
		if err != nil {
			t.Fatal(err)
		}
		got := gapIDs(rows)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("Unchained = %q, want %q", got, want)
		}
		for _, r := range rows {
			if r.ID == "a prompt, not chained" && (r.Subject != "straza.audit.prompt" || !r.CreatedAt.Equal(gapAt(15))) {
				t.Errorf("the row of the prompt answers subject %q and time %v", r.Subject, r.CreatedAt)
			}
		}
		if rows, err := s.Outbox().Unchained(ctx, nil); err != nil || len(rows) != 0 {
			t.Errorf("Unchained of no ids = %v, %v, want nothing", rows, err)
		}
	})
}

// TestUnchainedAfterWalk pins the walk by pages: it takes the rows by
// created_at and then by id, reads each row once, also where a page ends
// between rows of one created_at, and stops at the upper bound.
func TestUnchainedAfterWalk(t *testing.T) {
	seed := []gapRow{
		{name: "e", at: 2}, {name: "a", at: 5}, {name: "d", at: 1}, {name: "c", at: 2}, {name: "b", at: 2},
		{name: "f", at: 2, chained: "same"}, {name: "g", at: 2, subject: "straza.policy.updated"},
		{name: "h", at: 6}, {name: "i", at: 7},
	}
	tests := []struct {
		name  string
		after OutboxMark
		until int
		limit int
		pages []string // the missing rows of each page, then + when it says that more may follow
		last  OutboxMark
	}{
		{"one page", OutboxMark{}, 6, 100, []string{"d b c e a h"}, OutboxMark{gapAt(6), "h"}},
		{"pages of two", OutboxMark{}, 6, 2, []string{"d b+", "c e+", "a+", "h"}, OutboxMark{gapAt(6), "h"}},
		{"a page that ends at the last row", OutboxMark{gapAt(2), "f"}, 6, 2, []string{"a h+", ""}, OutboxMark{gapAt(6), "h"}},
		{"after a mark between equal times", OutboxMark{gapAt(2), "b"}, 6, 100, []string{"c e a h"}, OutboxMark{gapAt(6), "h"}},
		{"after a mark without an id", OutboxMark{gapAt(2), ""}, 6, 100, []string{"b c e a h"}, OutboxMark{gapAt(6), "h"}},
		{"after a mark that no row has", OutboxMark{gapAt(3), "zz"}, 6, 100, []string{"a h"}, OutboxMark{gapAt(6), "h"}},
		{"an upper bound before a row", OutboxMark{}, 1, 100, []string{"d"}, OutboxMark{gapAt(1), "d"}},
		{"an upper bound before the mark", OutboxMark{gapAt(6), "h"}, 2, 100, []string{""}, OutboxMark{gapAt(6), "h"}},
		{"nothing after the mark", OutboxMark{gapAt(7), "i"}, 9, 100, []string{""}, OutboxMark{gapAt(7), "i"}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		seedGaps(t, s, seed)
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				at := tt.after
				var pages []string
				for len(pages) < 10 {
					page, err := s.Outbox().UnchainedAfter(context.Background(), at, gapAt(tt.until), tt.limit)
					if err != nil {
						t.Fatal(err)
					}
					at = page.Last
					ids := strings.Join(gapIDs(page.Rows), " ")
					if !page.More {
						pages = append(pages, ids)
						break
					}
					pages = append(pages, ids+"+")
				}
				if !slices.Equal(pages, tt.pages) {
					t.Errorf("the pages hold %q, want %q", pages, tt.pages)
				}
				if !at.At.Equal(tt.last.At) || at.ID != tt.last.ID {
					t.Errorf("the walk ended at %+v, want %+v", at, tt.last)
				}
			})
		}
	})
}

// TestUnchainedAfterBytes pins that a page ends once the texts it read reach
// auditPageBytes, counted in bytes, and that a larger row still gets a page,
// so a batch of large rows neither stands whole in memory nor holds the one
// connection of SQLite.
func TestUnchainedAfterBytes(t *testing.T) {
	most := auditPageBytes
	t.Cleanup(func() { auditPageBytes = most })
	auditPageBytes = 1000
	sized := func(name string, at, bytes int) gapRow {
		ce := `{"id":"ce-` + name + `","p":"`
		return gapRow{name: name, at: at, ce: ce + strings.Repeat("x", bytes-len(ce)-2) + `"}`}
	}
	wide := gapRow{name: "w", at: 4, ce: `{"id":"ce-w","p":"` + strings.Repeat("é", 500) + `"}`} // over 1000 bytes, 518 characters
	tests := []struct {
		name  string
		rows  []gapRow
		limit int
		pages []string
	}{
		{"all of them fit", []gapRow{sized("a", 1, 400), sized("b", 2, 400)}, 10, []string{"a b"}},
		{"the row that reaches the limit ends the page", []gapRow{sized("a", 1, 400), sized("b", 2, 600), sized("c", 3, 400)}, 10, []string{"a b+", "c"}},
		{"a row over the limit alone", []gapRow{sized("a", 1, 5000), sized("b", 2, 5000), sized("c", 3, 100)}, 10, []string{"a+", "b+", "c"}},
		{"a row over the limit behind a small one", []gapRow{sized("a", 1, 100), sized("b", 2, 5000), sized("c", 3, 100)}, 10, []string{"a b+", "c"}},
		{"bytes and not characters", []gapRow{wide, sized("x", 5, 100)}, 10, []string{"w+", "x"}},
		{"the count of rows ends the page first", []gapRow{sized("a", 1, 100), sized("b", 2, 100), sized("c", 3, 100)}, 2, []string{"a b+", "c"}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if _, err := s.(*sqlStore).exec(context.Background(), `DELETE FROM events_outbox`); err != nil {
					t.Fatal(err)
				}
				seedGaps(t, s, tt.rows)
				var pages []string
				for at := (OutboxMark{}); len(pages) < 10; {
					page, err := s.Outbox().UnchainedAfter(context.Background(), at, gapAt(100), tt.limit)
					if err != nil {
						t.Fatal(err)
					}
					at = page.Last
					if ids := strings.Join(gapIDs(page.Rows), " "); page.More {
						pages = append(pages, ids+"+")
					} else {
						pages = append(pages, ids)
						break
					}
				}
				if !slices.Equal(pages, tt.pages) {
					t.Errorf("the pages hold %q, want %q", pages, tt.pages)
				}
			})
		}
	})
}

// TestUnchainedAfterRowBetweenTheReads pins that a page which says that no
// row follows has read every row up to the bound, also when a row is
// published between the read of the sizes and the read of the texts.
func TestUnchainedAfterRowBetweenTheReads(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx, sq := context.Background(), s.(*sqlStore)
		seedGaps(t, s, []gapRow{{name: "a", at: 1}, {name: "b", at: 2}, {name: "c", at: 3}, {name: "d", at: 4}, {name: "z", at: 5}})
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			for published := false; ; published = !published {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := sq.exec(ctx, `UPDATE events_outbox SET published = $1 WHERE id = 'c'`, published); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		defer func() { close(stop); <-done }()
		pages := 0
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); pages++ {
			page, err := s.Outbox().UnchainedAfter(ctx, OutboxMark{}, gapAt(9), 100)
			if err != nil {
				t.Fatal(err)
			}
			if !page.More && page.Last.ID != "z" {
				t.Fatalf("page %d ended at row %s and says that no row follows, so a pass moves its mark past z without having read it", pages, page.Last.ID)
			}
		}
	})
}

// TestUnchainedFaults pins that a read which fails on the way is an error
// and never a page without missing rows, on which a pass would move its mark.
func TestUnchainedFaults(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx, sq := context.Background(), s.(*sqlStore)
		seedGaps(t, s, []gapRow{{name: "a"}})
		read := func(what string) {
			t.Helper()
			if page, err := s.Outbox().UnchainedAfter(ctx, OutboxMark{}, gapAt(100), 10); err == nil {
				t.Errorf("%s: UnchainedAfter = %+v without an error", what, page)
			}
		}
		exec := func(q string) {
			t.Helper()
			if _, err := sq.exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if sq.d == dialectSQLite { // where a time is text
			exec(`UPDATE events_outbox SET created_at = '2030-01-01 garbled'`)
			read("a row whose time does not read")
			exec(`UPDATE events_outbox SET created_at = '2030-01-01T12:00:00.000000000Z'`)
		}
		exec(`ALTER TABLE audit_log RENAME TO audit_log_gone`)
		read("no audit_log")
		if rows, err := s.Outbox().Unchained(ctx, []string{"a"}); err == nil {
			t.Errorf("no audit_log: Unchained = %v without an error", rows)
		}
		exec(`ALTER TABLE audit_log_gone RENAME TO audit_log`)
		exec(`ALTER TABLE events_outbox RENAME TO events_outbox_gone`)
		defer exec(`ALTER TABLE events_outbox_gone RENAME TO events_outbox`)
		read("no events_outbox")
		if rows, err := s.Outbox().Unchained(ctx, []string{"a"}); err == nil {
			t.Errorf("no events_outbox: Unchained = %v without an error", rows)
		}
		if n, err := s.Outbox().MarkUnpublished(ctx, []string{"a"}); err == nil {
			t.Errorf("no events_outbox: MarkUnpublished = %d without an error", n)
		}
		if at, err := s.Outbox().OldestWaitingAudit(ctx); err == nil {
			t.Errorf("no events_outbox: OldestWaitingAudit = %v without an error", at)
		}
		// A division by zero is an error of Postgres and no number for SQLite,
		// and only a query that reaches a row computes it.
		exec(`CREATE VIEW events_outbox AS SELECT id, subject, CAST(1/(attempts-attempts) AS TEXT) AS ce, published, created_at, attempts FROM events_outbox_gone`)
		defer exec(`DROP VIEW events_outbox`)
		read("a text whose size cannot be read")
	})
}

// TestAppendedNear pins which records the read by time finds, and that a row
// it does not find is looked up by its id and never called missing for it: a
// record appended late, one stamped by a clock that is behind, and one that
// lies past the most ids the read takes.
func TestAppendedNear(t *testing.T) {
	tests := []struct {
		name    string
		rows    []gapRow
		ids     int // the most ids the read takes, 0 for as many as the rule says
		near    []string
		missing []string
	}{
		{"appended within the slack", []gapRow{{name: "a", chained: "same", lag: time.Second}, {name: "b", at: 2, chained: "same", lag: chainLag}}, 0,
			[]string{"a", "b"}, []string{}},
		{"appended after the slack", []gapRow{{name: "a", chained: "same", lag: chainLag + time.Second}}, 0, []string{}, []string{}},
		{"appended after the slack of its row and within that of the batch", []gapRow{{name: "a", chained: "same", lag: chainLag + time.Second}, {name: "b", at: 2}}, 0,
			[]string{"a"}, []string{"b"}},
		{"stamped by a clock that is behind", []gapRow{{name: "a", chained: "same", lag: -time.Second}, {name: "b", at: 5, chained: "same", lag: -time.Second}}, 0,
			[]string{"b"}, []string{}},
		{"not appended at all", []gapRow{{name: "a"}, {name: "b", at: 1, chained: "same", lag: time.Second}}, 0, []string{"b"}, []string{"a"}},
		{"more ids than the read takes", []gapRow{{name: "a", chained: "same", lag: time.Second}, {name: "b", chained: "same", lag: 2 * time.Second},
			{name: "c", chained: "same", lag: 3 * time.Second}, {name: "d"}}, 2, []string{"a", "b"}, []string{"d"}},
		{"a long id", []gapRow{{name: "a", ce: `{"id":"` + strings.Repeat("i", 300) + `"}`, chained: "same", lag: time.Second}}, 0, []string{"a"}, []string{}},
		{"rows without an id", []gapRow{{name: "a", ce: `{}`, chained: "same"}}, 0, []string{}, []string{}},
	}
	most := auditWindowIDs
	t.Cleanup(func() { auditWindowIDs = most })
	forEachStore(t, func(t *testing.T, s Store) {
		ctx, sq := context.Background(), s.(*sqlStore)
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				for _, table := range []string{"events_outbox", "audit_log"} {
					if _, err := sq.exec(ctx, `DELETE FROM `+table); err != nil {
						t.Fatal(err)
					}
				}
				auditWindowIDs = most
				if tt.ids > 0 {
					auditWindowIDs = tt.ids
				}
				seedGaps(t, s, tt.rows)
				repo := outboxRepo{sq}
				batch, _, err := repo.readKeys(ctx, unchainedAfterSQL, sq.tArg(time.Time{}), sq.tArg(time.Time{}), "", sq.tArg(gapAt(100)), 1000)
				if err != nil {
					t.Fatal(err)
				}
				chained, err := repo.appendedNear(ctx, batch)
				if err != nil {
					t.Fatal(err)
				}
				near := []string{}
				for _, row := range batch {
					if chained[row.key] {
						near = append(near, row.ID)
					}
				}
				if !slices.Equal(near, tt.near) || len(chained) != len(tt.near) {
					t.Errorf("the read by time found %q in %d ids, want %q", near, len(chained), tt.near)
				}
				page, err := repo.UnchainedAfter(ctx, OutboxMark{}, gapAt(100), 1000)
				if err != nil {
					t.Fatal(err)
				}
				if got := gapIDs(page.Rows); !slices.Equal(got, tt.missing) {
					t.Errorf("the missing rows are %q, want %q", got, tt.missing)
				}
			})
		}
	})
}

// TestMarkUnpublished pins that a published row goes back to the relay with
// its attempts as they were, and that a row that waits or was set aside
// stays as it is.
func TestMarkUnpublished(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		seedGaps(t, s, []gapRow{{name: "a"}, {name: "b", at: 1}, {name: "other", at: 2}, {name: "waiting", at: 3, state: "waiting"}, {name: "aside", at: 4, state: "aside"}})
		if err := s.Outbox().IncAttempts(ctx, "b"); err != nil {
			t.Fatal(err)
		}
		n, err := s.Outbox().MarkUnpublished(ctx, []string{"a", "b", "waiting", "aside", "no such row"})
		if err != nil || n != 2 {
			t.Fatalf("MarkUnpublished = %d, %v, want the 2 published rows", n, err)
		}
		rows, err := s.Outbox().ListUnpublished(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range rows {
			got = append(got, fmt.Sprintf("%s %d", e.ID, e.Attempts))
		}
		if want := []string{"a 0", "b 1", "waiting 0", "aside -1"}; !slices.Equal(got, want) {
			t.Errorf("the unpublished rows and their attempts are %q, want %q", got, want)
		}
		if n, err := s.Outbox().MarkUnpublished(ctx, nil); err != nil || n != 0 {
			t.Errorf("MarkUnpublished of no ids = %d, %v, want nothing", n, err)
		}
	})
}

// TestOldestWaitingAudit pins which row holds the comparison back: the
// oldest audit row that a drain still claims.
func TestOldestWaitingAudit(t *testing.T) {
	tests := []struct {
		name string
		rows []gapRow
		want time.Time
	}{
		{"an empty outbox", nil, time.Time{}},
		{"only published rows", []gapRow{{name: "a", at: 1}}, time.Time{}},
		{"a row set aside", []gapRow{{name: "a", at: 1, state: "aside"}}, time.Time{}},
		{"a policy event that waits", []gapRow{{name: "a", at: 1, state: "waiting", subject: "straza.policy.updated"}}, time.Time{}},
		{"the oldest of the waiting rows", []gapRow{
			{name: "a", at: 1}, {name: "b", at: 2, state: "aside"}, {name: "c", at: 3, state: "waiting", subject: "straza.policy.updated"},
			{name: "d", at: 5, state: "waiting"}, {name: "e", at: 4, state: "waiting", subject: "straza.audit.prompt"}, {name: "f", at: 6}}, gapAt(4)},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		sq := s.(*sqlStore)
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if _, err := sq.exec(context.Background(), `DELETE FROM events_outbox`); err != nil {
					t.Fatal(err)
				}
				seedGaps(t, s, tt.rows)
				if got, err := s.Outbox().OldestWaitingAudit(context.Background()); err != nil || !got.Equal(tt.want) {
					t.Errorf("OldestWaitingAudit = %v, %v, want %v", got, err, tt.want)
				}
			})
		}
	})
}

// TestOutboxGapPlans pins that the reads of a pass search an index: both
// reads of events_outbox by published and created_at, so a pass over nothing
// new costs next to nothing however many rows the outbox keeps, the read of
// audit_log by time, and the lookup of the ids by the id, however long the
// audit log and the list are.
func TestOutboxGapPlans(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx, sq := context.Background(), s.(*sqlStore)
		const rows = 5000
		events := make([]OutboxEvent, rows)
		for i := range events {
			events[i] = OutboxEvent{ID: fmt.Sprintf("row-%05d", i), Subject: "straza.audit.tool", CE: fmt.Sprintf(`{"id":"ce-%d","data":{"tool":"shell.exec"}}`, i)}
		}
		if _, err := s.Outbox().InsertBatch(ctx, events); err != nil {
			t.Fatal(err)
		}
		// 100,000 records, ten a second from gapBase on.
		series, stamp := `generate_series(1, 100000) i`, `timestamptz '2030-01-01T12:00:00Z' + i * interval '100 milliseconds'`
		analyze := []string{`ANALYZE events_outbox`, `ANALYZE audit_log`}
		if sq.d == dialectSQLite {
			series = `(WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100000) SELECT i FROM n) AS s`
			stamp = `strftime('%Y-%m-%dT%H:%M:%S', '2030-01-01T12:00:00', (i / 10) || ' seconds') || printf('.%d00000000Z', i % 10)`
			analyze = []string{`ANALYZE`}
		}
		for _, q := range append([]string{
			`UPDATE events_outbox SET published = TRUE WHERE id < 'row-04990'`,
			`INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at) SELECT 'ce-' || i, '{}', '', '', ` + stamp + ` FROM ` + series,
		}, analyze...) {
			if _, err := sq.exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}

		type plan struct {
			name, query, index string
			args               []any
		}
		late := sq.tArg(events[rows-200].CreatedAt)
		plans := []plan{
			{"the rows after a mark near the end", unchainedAfterSQL, "idx_outbox_unpublished", []any{late, late, "row", sq.tArg(time.Now()), 1000}},
			{"the sizes of the rows after a mark", unchainedSizesSQL, "idx_outbox_unpublished", []any{late, late, "row", sq.tArg(time.Now()), 1000}},
			{"the oldest row that waits", oldestWaitingAuditSQL, "idx_outbox_unpublished", nil},
			{"the ids appended in a time", appendedNearSQL, "idx_audit_created_seq", []any{sq.tArg(gapAt(1000)), sq.tArg(gapAt(1006)), auditWindowIDs}},
		}
		for _, n := range []int{1, 64, 101, 200} {
			var b binder
			keys := make([]string, n)
			for i := range keys {
				keys[i] = fmt.Sprintf("ce-%d", i*90)
			}
			plans = append(plans, plan{fmt.Sprintf("the lookup of %d ids", n), chainedIDsSQL(in(&b, keys)), "idx_audit_ce_id", b.args})
		}
		for _, p := range plans {
			t.Run(p.name, func(t *testing.T) {
				explain := `EXPLAIN `
				if sq.d == dialectSQLite {
					explain = `EXPLAIN QUERY PLAN `
				}
				got := strings.Join(planLines(t, sq, explain+p.query, p.args...), "\n")
				if !strings.Contains(got, p.index) || strings.Contains(got, "Seq Scan") || strings.Contains(got, "SCAN ") {
					t.Errorf("the plan does not search %s:\n%.2000s", p.index, got)
				}
			})
		}
	})
}
