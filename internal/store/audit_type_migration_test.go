package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/strazahq/straza/internal/audit"
)

// writeUnfiled appends ces to the chain with the columns an older server
// writes, so ce_type stays NULL where the column exists. It reads the head
// and links each record with audit.Link, as AppendChained does.
func writeUnfiled(t *testing.T, sq *sqlStore, prefix string, ces ...string) {
	t.Helper()
	ctx := context.Background()
	prev := audit.Genesis
	var last string
	if err := sq.queryRow(ctx, `SELECT hash FROM audit_log ORDER BY seq DESC LIMIT 1`).Scan(&last); err == nil {
		prev = last
	}
	for i, ce := range ces {
		hash := audit.Link(prev, ce)
		if _, err := sq.exec(ctx, `INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at) VALUES ($1, $2, $3, $4, $5)`,
			fmt.Sprintf("%s-%d", prefix, i), ce, prev, hash, sq.tArg(now())); err != nil {
			t.Fatalf("insert %s-%d with the columns of an older server: %v", prefix, i, err)
		}
		prev = hash
	}
}

// chainIntact verifies every row of audit_log from the genesis with
// audit.Verify. It reads with the columns every migration has, so it works
// below and above migration 51.
func chainIntact(t *testing.T, sq *sqlStore, stage string) int {
	t.Helper()
	rows, err := sq.query(context.Background(), `SELECT seq, ce, prev_hash, hash FROM audit_log ORDER BY seq`)
	if err != nil {
		t.Fatalf("%s: read the chain: %v", stage, err)
	}
	defer func() { _ = rows.Close() }()
	var recs []audit.Record
	for rows.Next() {
		var r audit.Record
		if err := rows.Scan(&r.Seq, &r.CE, &r.PrevHash, &r.Hash); err != nil {
			t.Fatalf("%s: scan the chain: %v", stage, err)
		}
		recs = append(recs, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the chain: %v", stage, err)
	}
	if ok, broken := audit.Verify(recs, audit.Genesis); !ok {
		t.Fatalf("%s: the chain breaks at seq %d", stage, broken)
	}
	return len(recs)
}

// unfiled counts the records whose ce_type is NULL.
func unfiled(t *testing.T, sq *sqlStore) int {
	t.Helper()
	var n int
	if err := sq.queryRow(context.Background(), `SELECT COUNT(*) FROM audit_log WHERE ce_type IS NULL`).Scan(&n); err != nil {
		t.Fatalf("count the unfiled records: %v", err)
	}
	return n
}

// filedAsText checks that every record is filed under audit.TypeOf of its
// text, read through the repo's own scan.
func filedAsText(t *testing.T, s Store, stage string) {
	t.Helper()
	recs, err := s.Audit().List(context.Background(), 0, 100000)
	if err != nil {
		t.Fatalf("%s: List: %v", stage, err)
	}
	for _, r := range recs {
		want := audit.TypeOf(r.CE)
		if r.CEType == nil || *r.CEType != want {
			t.Errorf("%s: record %d is filed under %v, want %q from its text %s", stage, r.Seq, r.CEType, want, r.CE)
		}
	}
}

// TestAuditTypeMigration pins migration 51 on both drivers over a table that
// holds records: one with a type key inside data before the top-level one,
// one whose text carries a \u0000 escape, which Postgres refuses to cast to
// JSON, one that is not JSON and one with no type. The chain verifies
// before the move up, after it, after filing and after the move down. The
// move up leaves every record unfiled, filing files each under the type of
// its text, a second run files nothing, the move down drops the column and
// the move up again leaves the records to be filed once more.
func TestAuditTypeMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 51 {
			t.Fatalf("newest migration = %d, want 51 or later", head)
		}
		down := func() {
			t.Helper()
			for v := head; v >= 51; v-- {
				if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
					t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
				}
			}
		}
		up := func() {
			t.Helper()
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(head) = %d, %v", got, err)
			}
		}
		ces := []string{
			`{"data":{"action":"policy.create","type":"straza.audit.tool"},"id":"m-1","type":"straza.audit.admin"}`,
			`{"data":{"command":"printf a\u0000b"},"id":"m-2","type":"straza.audit.tool"}`,
			`this record is not JSON`,
			`{"data":{"action":"user.killed"},"id":"m-4","type":"straza.audit.identity"}`,
			`{"id":"m-5"}`,
		}
		file := func(stage string, want int) {
			t.Helper()
			n, err := s.Audit().FileTypes(ctx)
			if err != nil || n != want {
				t.Fatalf("%s: FileTypes = %d, %v; want %d", stage, n, err, want)
			}
		}

		down()
		writeUnfiled(t, sq, "m", ces...)
		if n := chainIntact(t, sq, "below 51"); n != len(ces) {
			t.Fatalf("below 51 the chain holds %d records, want %d", n, len(ces))
		}

		up()
		chainIntact(t, sq, "after the move up")
		if n := unfiled(t, sq); n != len(ces) {
			t.Errorf("after the move up %d records are unfiled, want all %d", n, len(ces))
		}
		file("the first filing", len(ces))
		chainIntact(t, sq, "after filing")
		filedAsText(t, s, "after filing")
		file("a second filing", 0)

		down()
		chainIntact(t, sq, "after the move down")
		var gone *string
		if err := sq.queryRow(ctx, `SELECT ce_type FROM audit_log LIMIT 1`).Scan(&gone); err == nil {
			t.Errorf("after the move down ce_type still reads %v, want the column gone", gone)
		}

		up()
		if n := unfiled(t, sq); n != len(ces) {
			t.Errorf("after the move up again %d records are unfiled, want all %d", n, len(ces))
		}
		file("the filing after the move up again", len(ces))
		filedAsText(t, s, "after the move up again")
	})
}

// TestAuditTypeFiling pins where records get their type: both inserts file
// the record they write, the start's filing files every record an older
// server left unfiled, in batches, and answers how many, and each chain
// append files up to 500 unfiled records before its own insert, so a record
// an older pod writes during a rolling upgrade joins the typed reads
// without a restart.
func TestAuditTypeFiling(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		link := func(prevHash, ce string) string { return audit.Link(prevHash, ce) }
		appendOne := func(id, ce string) {
			t.Helper()
			if n, err := s.Audit().AppendChained(ctx, []ChainEvent{{CEID: id, CE: ce}}, audit.Genesis, link); err != nil || n != 1 {
				t.Fatalf("AppendChained(%s) = %d, %v", id, n, err)
			}
		}
		unfiledCE := func(i int) string {
			return fmt.Sprintf(`{"id":"old-%d","type":"straza.audit.tool","data":{"type":"x"}}`, i)
		}
		olds := func(prefix string, n int) {
			ces := make([]string, n)
			for i := range ces {
				ces[i] = unfiledCE(i)
			}
			writeUnfiled(t, sq, prefix, ces...)
		}

		steps := []struct {
			name    string
			run     func()
			unfiled int
		}{
			{"AppendChained files the records it writes", func() {
				appendOne("new-1", `{"id":"new-1","type":"straza.audit.admin"}`)
			}, 0},
			{"Append files the record it writes", func() {
				last, err := s.Audit().Last(ctx)
				if err != nil {
					t.Fatal(err)
				}
				ce := `{"id":"new-2","type":"straza.audit.identity"}`
				rec, err := s.Audit().Append(ctx, "new-2", ce, last.Hash, audit.Link(last.Hash, ce))
				if err != nil || rec.CEType == nil || *rec.CEType != "straza.audit.identity" {
					t.Fatalf("Append = %+v, %v; want it filed under straza.audit.identity", rec, err)
				}
			}, 0},
			{"a record an older server writes after the start stays unfiled", func() {
				olds("a", 1)
			}, 1},
			{"the next AppendChained files it", func() {
				appendOne("new-3", `{"id":"new-3","type":"straza.audit.mcp"}`)
			}, 0},
			{"an older server writes 520 records", func() {
				olds("b", 520)
			}, 520},
			{"one AppendChained files 500 of them", func() {
				appendOne("new-4", `{"id":"new-4","type":"straza.audit.tool"}`)
			}, 20},
			{"the next one files the rest", func() {
				appendOne("new-5", `{"id":"new-5","type":"straza.audit.tool"}`)
			}, 0},
			{"an older server writes 2345 records while this one is down", func() {
				olds("c", 2345)
			}, 2345},
			{"the start files them in batches and answers how many", func() {
				if n, err := s.Audit().FileTypes(ctx); err != nil || n != 2345 {
					t.Fatalf("FileTypes = %d, %v; want 2345", n, err)
				}
			}, 0},
			{"a second start files none", func() {
				if n, err := s.Audit().FileTypes(ctx); err != nil || n != 0 {
					t.Fatalf("FileTypes again = %d, %v; want 0", n, err)
				}
			}, 0},
		}
		for _, st := range steps {
			st.run()
			if n := unfiled(t, sq); n != st.unfiled {
				t.Errorf("%s: %d records are unfiled, want %d", st.name, n, st.unfiled)
			}
		}
		chainIntact(t, sq, "after filing")
		filedAsText(t, s, "after filing")
	})
}
