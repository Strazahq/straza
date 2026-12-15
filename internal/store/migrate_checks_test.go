package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

// danglingChild writes the row 1 of step_child that points to the parent
// 99, which does not exist, with enforcement off on the store's one SQLite
// connection for the write.
func danglingChild(t *testing.T, sq *sqlStore) {
	t.Helper()
	conn, err := sq.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, q := range []string{"PRAGMA foreign_keys = OFF", "INSERT INTO step_child (id, parent) VALUES (1, 99)", "PRAGMA foreign_keys = ON"} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
}

// TestStartChecksTheForeignKeys pins on SQLite that a start with no step to
// apply checks the foreign keys once, as releases up to 2.4.0 did at every
// start, and refuses a database with a row that points to no row. A start
// that applies a step refuses the same row through the check inside the
// step, and the migrate command checks nothing more than its steps.
func TestStartChecksTheForeignKeys(t *testing.T) {
	const parentChild = "CREATE TABLE step_parent (id INTEGER PRIMARY KEY); " +
		"CREATE TABLE step_child (id INTEGER PRIMARY KEY, parent INTEGER REFERENCES step_parent (id));"
	const refused = "the database holds a row that points to no row: row 1 of table step_child points to no row of step_parent, " +
		"so strazad did not start. Restore the last backup taken before the damage"
	ctx := context.Background()
	cases := []struct {
		name string
		// at is the step the database is at, dangling writes the row, and
		// mark marks the database dirty at it.
		at             int
		dangling, mark bool
		run            func(sq *sqlStore) error
		want           string
		version        int64
	}{
		{
			name: "a row that points to no row, at the newest migration", at: 2, dangling: true,
			want: refused, version: 2,
		},
		{
			name: "the same database without that row", at: 2,
			version: 2,
		},
		{
			name: "the same row with a step to apply", at: 1, dangling: true,
			want: "migration 2 failed and was rolled back, so the database is at migration 1: " +
				"foreign key check failed: row 1 of table step_child points to no row of step_parent. " +
				"Start strazad or run the command again when the cause is gone. If the error stays, restore the backup taken before the upgrade",
			version: 1,
		},
		{
			name: "the same row under a mark the tables clear", at: 2, dangling: true, mark: true,
			want: refused, version: 2,
		},
		{
			name: "the same row on the migrate command", at: 2, dangling: true,
			run: func(sq *sqlStore) error {
				if _, err := sq.MigrateTo(ctx, 2); !errors.Is(err, ErrSchemaUnchanged) {
					return err
				}
				return nil
			},
			version: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sq := emptyStore(t, dialectSQLite)
			ups := []string{parentChild, goodStep(2)}
			sq.migrations = stepsFS(sq.migrationsDir, nil, ups[:tc.at]...)
			if err := sq.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.dangling {
				danglingChild(t, sq)
			}
			if tc.mark {
				markDirty(t, sq, int64(tc.at))
			}
			sq.migrations = stepsFS(sq.migrationsDir, nil, ups...)
			run := tc.run
			if run == nil {
				run = func(sq *sqlStore) error { return sq.Migrate(ctx) }
			}
			err := run(sq)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("the run = %v, want nil", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("the run = %v, want %q", err, tc.want)
			}
			if v, dirty, _ := versionRow(t, sq); v != tc.version || dirty {
				t.Errorf("the row is %d dirty=%v, want %d clean", v, dirty, tc.version)
			}
			if n := sq.db.Stats().InUse; n != 0 {
				t.Errorf("the run holds %d connections, want 0", n)
			}
		})
	}
}

// TestVersionTableMustHoldOneVersion pins that a table schema_migrations
// that holds anything but no row or one row with a number of zero or more is
// refused by every reader on both dialects, with what it holds, and that
// nothing is settled or written then.
func TestVersionTableMustHoldOneVersion(t *testing.T) {
	ctx := context.Background()
	states := []struct {
		name, rows, holds string
		sqliteOnly        bool
	}{
		{"two rows", "(1, false), (2, false)", "2 rows, with the versions 1 and 2", false},
		{"two rows, one marked dirty", "(1, false), (2, true)", "2 rows, with the versions 1 and 2", false},
		{"a negative version", "(-1, false)", "one row with the version -1", false},
		{"a negative version marked dirty", "(-1, true)", "one row with the version -1", false},
		{"no version", "(NULL, false)", "one row with the version NULL", true},
		{"a version that is not a number", "('two', false)", "one row with the version two", true},
		{"no dirty mark", "(2, NULL)", "one row with the dirty mark NULL", true},
		{"a dirty mark that is no flag", "(2, 2)", "one row with the dirty mark 2", true},
	}
	runs := []struct {
		name    string
		onStart bool
		run     func(sq *sqlStore) error
	}{
		{"Migrate", true, func(sq *sqlStore) error { return sq.Migrate(ctx) }},
		{"MigrateTo", false, func(sq *sqlStore) error { _, err := sq.MigrateTo(ctx, 2); return err }},
		{"SchemaCurrent", false, func(sq *sqlStore) error { return sq.SchemaCurrent(ctx) }},
	}
	rowsOf := func(t *testing.T, sq *sqlStore) []string {
		t.Helper()
		rows, err := sq.db.QueryContext(ctx, `SELECT coalesce(CAST(version AS TEXT), 'NULL') || ' ' || coalesce(CAST(dirty AS TEXT), 'NULL') FROM schema_migrations`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		slices.Sort(out)
		return out
	}
	for _, st := range states {
		for _, rn := range runs {
			t.Run(st.name+"/"+rn.name, func(t *testing.T) {
				forEachDialect(t, func(t *testing.T, d dialect) {
					if st.sqliteOnly && d != dialectSQLite {
						t.Skip("Postgres refuses this row")
					}
					sq := emptyStore(t, d)
					sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2))
					if err := sq.Migrate(ctx); err != nil {
						t.Fatal(err)
					}
					for _, q := range []string{"DELETE FROM schema_migrations", "INSERT INTO schema_migrations (version, dirty) VALUES " + st.rows} {
						if _, err := sq.db.ExecContext(ctx, q); err != nil {
							t.Fatal(err)
						}
					}
					sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2), goodStep(3))
					before := rowsOf(t, sq)
					h := &logLines{}
					SetLogger(sq, slog.New(h))
					ending := "nothing changed"
					if rn.onStart {
						ending = "did not start"
					}
					want := "the table schema_migrations does not hold one migration version: it holds " + st.holds +
						", so strazad cannot tell where the database stands and " + ending + ". Restore the backup taken before the upgrade"
					if err := rn.run(sq); err == nil || err.Error() != want {
						t.Fatalf("%s = %v, want %q", rn.name, err, want)
					}
					if got := rowsOf(t, sq); !slices.Equal(got, before) {
						t.Errorf("the refusal changed the rows from %q to %q", before, got)
					}
					if got := h.got(); len(got) != 0 {
						t.Errorf("the refusal logged %q", got)
					}
					if got := tables(t, sq); slices.Contains(got, "step_3") || !strings.Contains(strings.Join(got, " "), "step_2") {
						t.Errorf("the refusal changed the tables to %q", got)
					}
					noProbeLeft(t, sq)
				})
			})
		}
	}
}

// TestDirtyMarkReadsTheFormsOfAFlag pins on SQLite which values of the
// column dirty a reader takes: the numbers 0 and 1 and the texts that
// strconv.ParseBool reads, as a hand fix typed in a sqlite3 shell older than
// 3.23 stores 'false', which the older releases read the same. A clean value
// lets the start go on and a dirty one is settled. Any other value is
// refused with what the table holds.
func TestDirtyMarkReadsTheFormsOfAFlag(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		value   string
		dirty   bool
		refused string
	}{
		{value: "0"}, {value: "1", dirty: true},
		{value: "'false'"}, {value: "'true'", dirty: true},
		{value: "'f'"}, {value: "'t'", dirty: true},
		{value: "'0'"}, {value: "'1'", dirty: true},
		{value: "2", refused: "2"},
		{value: "'maybe'", refused: "maybe"},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			sq := emptyStore(t, dialectSQLite)
			sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2))
			if err := sq.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := sq.db.ExecContext(ctx, "UPDATE schema_migrations SET dirty = "+tc.value); err != nil {
				t.Fatal(err)
			}
			sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2), goodStep(3))
			h := &logLines{}
			SetLogger(sq, slog.New(h))
			err := sq.Migrate(ctx)
			if tc.refused != "" {
				want := "the table schema_migrations does not hold one migration version: it holds one row with the dirty mark " + tc.refused +
					", so strazad cannot tell where the database stands and did not start. Restore the backup taken before the upgrade"
				if err == nil || err.Error() != want {
					t.Fatalf("Migrate = %v, want %q", err, want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Migrate with dirty = %s: %v", tc.value, err)
			}
			if v, dirty, _ := versionRow(t, sq); v != 3 || dirty {
				t.Errorf("the row is %d dirty=%v, want 3 clean", v, dirty)
			}
			cleared := "WARN an earlier strazad left the database marked dirty at migration 2. Its tables match migration 2, so strazad cleared the mark and went on"
			if got := h.got(); len(got) == 0 || (got[0] == cleared) != tc.dirty {
				t.Errorf("logged %q, want the cleared line only when the value is dirty", got)
			}
		})
	}
}
