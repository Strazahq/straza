package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
)

// TestAuditTypeFilter pins AuditFilter.Type: an exact comparison with the
// stored ce_type, applied before the limit in both read orders, so a page
// is a page of matches however many records of other types came after.
// It composes with the effect filter, matches no prefix and no look-alike,
// and skips a record that is not filed yet.
func TestAuditTypeFilter(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		link := func(prevHash, ce string) string { return audit.Link(prevHash, ce) }
		var events []ChainEvent
		add := func(id, ce string) { events = append(events, ChainEvent{CEID: id, CE: ce}) }
		add("t-admin-1", `{"id":"t-admin-1","type":"straza.audit.admin","data":{"action":"policy.create"}}`)
		add("t-admin-2", `{"id":"t-admin-2","type":"straza.audit.admin","data":{"action":"roles.assign","effect":"allow"}}`)
		add("t-look", `{"id":"t-look","Type":"straza.audit.admin","type":"straza.audit.tool"}`)
		for i := 0; i < 50; i++ {
			add(fmt.Sprintf("t-tool-%d", i), fmt.Sprintf(`{"id":"t-tool-%d","type":"straza.audit.tool","data":{"effect":"deny"}}`, i))
		}
		if n, err := s.Audit().AppendChained(ctx, events, audit.Genesis, link); err != nil || n != len(events) {
			t.Fatalf("AppendChained = %d, %v", n, err)
		}
		writeUnfiled(t, sq, "t-old", `{"id":"t-old","type":"straza.audit.admin"}`)

		ids := func(recs []AuditRecord) string {
			var out []string
			for _, r := range recs {
				var id string
				if i := strings.Index(r.CE, `"id":"`); i >= 0 {
					id = r.CE[i+6:]
					id = id[:strings.Index(id, `"`)]
				}
				out = append(out, id)
			}
			return strings.Join(out, ",")
		}
		tests := []struct {
			name string
			read func() ([]AuditRecord, error)
			want string
		}{
			{"newest first, past 50 newer records of another type", func() ([]AuditRecord, error) {
				return s.Audit().ListRecentFiltered(ctx, AuditFilter{Type: "straza.audit.admin"}, 2)
			}, "t-admin-2,t-admin-1"},
			{"oldest first, a page of matches", func() ([]AuditRecord, error) {
				return s.Audit().ListFiltered(ctx, AuditFilter{Type: "straza.audit.admin"}, 0, 1)
			}, "t-admin-1"},
			{"the cursor walks matches", func() ([]AuditRecord, error) {
				first, err := s.Audit().ListFiltered(ctx, AuditFilter{Type: "straza.audit.admin"}, 0, 1)
				if err != nil || len(first) != 1 {
					return nil, fmt.Errorf("first page = %d rows, %v", len(first), err)
				}
				return s.Audit().ListFiltered(ctx, AuditFilter{Type: "straza.audit.admin"}, first[0].Seq, 10)
			}, "t-admin-2"},
			{"with an effect", func() ([]AuditRecord, error) {
				return s.Audit().ListRecentFiltered(ctx, AuditFilter{Type: "straza.audit.admin", Effect: "allow"}, 10)
			}, "t-admin-2"},
			{"a prefix matches nothing", func() ([]AuditRecord, error) {
				return s.Audit().ListRecentFiltered(ctx, AuditFilter{Type: "straza.audit.adm"}, 10)
			}, ""},
			{"the look-alike key Type does not count", func() ([]AuditRecord, error) {
				recs, err := s.Audit().ListRecentFiltered(ctx, AuditFilter{Type: "straza.audit.tool"}, 100)
				if err != nil {
					return nil, err
				}
				for _, r := range recs {
					if strings.Contains(r.CE, `"id":"t-look"`) {
						return []AuditRecord{r}, nil
					}
				}
				return nil, nil
			}, "t-look"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				recs, err := tt.read()
				if err != nil {
					t.Fatal(err)
				}
				if got := ids(recs); got != tt.want {
					t.Errorf("got %q, want %q", got, tt.want)
				}
			})
		}
	})
}

// TestAuditFirstSeqSince pins the start of the decision window: the
// smallest seq written at or after since, 0 when there is none. A record a
// fraction of a second into a whole-second bound counts, the sqlite case
// where created_at is RFC3339Nano text and an unpadded bound compares
// greater than it. A record with a smaller seq and a later clock starts the
// window, as one from a pod whose clock runs ahead does.
func TestAuditFirstSeqSince(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		hour := time.Now().UTC().Truncate(time.Hour)
		since := hour.Add(-23 * time.Hour)

		if got, err := s.Audit().FirstSeqSince(ctx, since); err != nil || got != 0 {
			t.Fatalf("FirstSeqSince on an empty table = %d, %v; want 0", got, err)
		}
		write := func(id string, at time.Time) int64 {
			t.Helper()
			var seq int64
			if err := sq.queryRow(ctx, `INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at)
				VALUES ($1, $2, $3, $4, $5) RETURNING seq`,
				id, `{"id":"`+id+`"}`, "", "h-"+id, sq.tArg(at)).Scan(&seq); err != nil {
				t.Fatalf("insert %s at %s: %v", id, at, err)
			}
			return seq
		}
		write("fs-old", since.Add(-time.Hour))
		ahead := write("fs-ahead", since.Add(5*time.Hour))
		write("fs-edge", since)
		frac := write("fs-frac", since.Add(10*time.Hour+250*time.Millisecond))
		write("fs-whole", since.Add(10*time.Hour))
		late := write("fs-late", hour)

		tests := []struct {
			name  string
			since time.Time
			want  int64
		}{
			{"a record with a smaller seq and a later clock starts the window", since, ahead},
			{"a bound past that record starts at the next one written after it", since.Add(6 * time.Hour), frac},
			{"a record a fraction into a whole-second bound counts", since.Add(10 * time.Hour), frac},
			{"a bound past both records of one second starts at the next", since.Add(10*time.Hour + time.Second), late},
			{"no record at or after the bound", hour.Add(time.Minute), 0},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := s.Audit().FirstSeqSince(ctx, tt.since)
				if err != nil {
					t.Fatal(err)
				}
				if got != tt.want {
					t.Errorf("FirstSeqSince(%s) = %d, want %d", tt.since.Format(time.RFC3339Nano), got, tt.want)
				}
			})
		}
	})
}

// TestAuditTypePlans pins that the reads this table serves the console use
// an index on a table of 20,000 records after ANALYZE: the newest-first read
// of a rare type, the smallest seq of a window that holds the newest 1
// percent, the first ListSince page countDecisions asks for from that seq,
// and the filing read when every record is filed. On Postgres no plan may
// hold a Seq Scan on audit_log, and on sqlite every plan must SEARCH it
// rather than SCAN it. The type and window reads must name their index,
// because a walk of the primary key with a filter is no scan to EXPLAIN and
// still reads every older record.
func TestAuditTypePlans(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		const rows, perInsert = 20000, 500
		base := time.Now().UTC().Add(-rows * time.Second).Truncate(time.Second)
		for start := 0; start < rows; start += perInsert {
			var values []string
			var args []any
			for i := start; i < start+perInsert; i++ {
				ceType := "straza.audit.tool"
				if i%1000 == 0 {
					ceType = "straza.audit.admin"
				}
				n := len(args)
				values = append(values, fmt.Sprintf("($%d, $%d, $%d, $%d, $%d, $%d)", n+1, n+2, n+3, n+4, n+5, n+6))
				id := fmt.Sprintf("plan-%05d", i)
				args = append(args, id, `{"id":"`+id+`","type":"`+ceType+`"}`, "", "h-"+id,
					sq.tArg(base.Add(time.Duration(i)*time.Second)), ceType)
			}
			if _, err := sq.exec(ctx, `INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at, ce_type) VALUES `+
				strings.Join(values, ", "), args...); err != nil {
				t.Fatalf("insert rows from %d: %v", start, err)
			}
		}
		analyze := `ANALYZE`
		if sq.d == dialectPostgres {
			analyze = `ANALYZE audit_log`
		}
		if _, err := sq.exec(ctx, analyze); err != nil {
			t.Fatalf("%s: %v", analyze, err)
		}
		since := base.Add((rows - rows/100) * time.Second)
		first, err := s.Audit().FirstSeqSince(ctx, since)
		if err != nil || first == 0 {
			t.Fatalf("FirstSeqSince = %d, %v; want the seq of the record written at the window's start", first, err)
		}

		plans := []struct {
			name, query, index string
			args               []any
		}{
			{"the newest-first read of a rare type",
				`SELECT ` + auditCols + ` FROM audit_log WHERE ce_type = $1 ORDER BY seq DESC LIMIT $2`,
				"idx_audit_type_seq", []any{"straza.audit.admin", 200}},
			{"the smallest seq of a window holding the newest 1 percent", auditFirstSeqSQL,
				"idx_audit_created_seq", []any{sq.sinceArg(since)}},
			{"the first ListSince page countDecisions asks for",
				`SELECT ` + auditCols + ` FROM audit_log WHERE seq > $1 AND created_at >= $2 ORDER BY seq LIMIT $3`,
				"", []any{first - 1, sq.sinceArg(since), 1000}},
			{"the filing read when every record is filed", auditUnfiledSQL,
				"idx_audit_type_seq", []any{500}},
		}
		for _, p := range plans {
			t.Run(p.name, func(t *testing.T) {
				explain := `EXPLAIN `
				if sq.d == dialectSQLite {
					explain = `EXPLAIN QUERY PLAN `
				}
				lines := planLines(t, sq, explain+p.query, p.args...)
				plan := strings.Join(lines, "\n")
				t.Logf("%s", plan)
				if sq.d == dialectPostgres {
					if strings.Contains(plan, "Seq Scan on audit_log") {
						t.Errorf("the plan reads every record:\n%s", plan)
					}
				} else {
					searched := false
					for _, l := range lines {
						if strings.HasPrefix(l, "SCAN audit_log") {
							t.Errorf("the plan reads every record:\n%s", plan)
						}
						searched = searched || strings.HasPrefix(l, "SEARCH audit_log")
					}
					if !searched {
						t.Errorf("the plan does not search audit_log by a key:\n%s", plan)
					}
				}
				if p.index != "" && !strings.Contains(plan, p.index) {
					t.Errorf("the plan does not use %s:\n%s", p.index, plan)
				}
				// An index walked from end to end carries no condition.
				if p.index != "" && sq.d == dialectPostgres && !strings.Contains(plan, "Index Cond:") {
					t.Errorf("the plan walks %s without a condition:\n%s", p.index, plan)
				}
			})
		}
	})
}

// planLines runs an EXPLAIN and answers the text of each plan line, the
// last column of each row on both drivers.
func planLines(t *testing.T, sq *sqlStore, query string, args ...any) []string {
	t.Helper()
	rows, err := sq.query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		switch v := vals[len(vals)-1].(type) {
		case string:
			out = append(out, v)
		case []byte:
			out = append(out, string(v))
		default:
			out = append(out, fmt.Sprint(v))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestFirstSeqSinceAtTheBound pins that a record written exactly at the
// window start is the first of the window, on a whole second and on a
// fraction.
func TestFirstSeqSinceAtTheBound(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		hour := time.Now().UTC().Truncate(time.Hour).Add(-5 * time.Hour)
		write := func(id string, at time.Time) int64 {
			var seq int64
			if err := sq.queryRow(ctx, `INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at) VALUES ($1, $2, $3, $4, $5) RETURNING seq`,
				id, `{"id":"`+id+`"}`, "", "h", sq.tArg(at)).Scan(&seq); err != nil {
				t.Fatal(err)
			}
			return seq
		}
		write("b-old", hour.Add(-time.Minute))
		whole := write("b-whole", hour)
		frac := write("b-frac", hour.Add(time.Hour+250*time.Millisecond))
		write("b-late", hour.Add(2*time.Hour))
		for _, c := range []struct {
			since time.Time
			want  int64
		}{{hour, whole}, {hour.Add(time.Hour + 250*time.Millisecond), frac}} {
			if got, err := s.Audit().FirstSeqSince(ctx, c.since); err != nil || got != c.want {
				t.Errorf("FirstSeqSince(%s) = %d, %v; want %d, the record written exactly then", c.since.Format(time.RFC3339Nano), got, err, c.want)
			}
		}
	})
}
