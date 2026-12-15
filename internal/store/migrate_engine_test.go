package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/strazahq/straza/internal/config"
)

// logLines is a slog handler that keeps the level and the message of each
// line, and calls on with each message when on is set.
type logLines struct {
	mu    sync.Mutex
	lines []string
	on    func(msg string)
}

func (l *logLines) Enabled(context.Context, slog.Level) bool { return true }
func (l *logLines) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *logLines) WithGroup(string) slog.Handler            { return l }

func (l *logLines) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	l.lines = append(l.lines, r.Level.String()+" "+r.Message)
	on := l.on
	l.mu.Unlock()
	if on != nil {
		on(r.Message)
	}
	return nil
}

// got answers the lines logged so far.
func (l *logLines) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// waitFor waits up to ten seconds until a line equal to want was logged.
func (l *logLines) waitFor(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if slices.Contains(l.got(), want) {
			return
		}
	}
	t.Fatalf("no line %q within ten seconds, got %q", want, l.got())
}

// stepsFS answers migrations numbered from 1 in dir, one for each up file
// in ups. The down file of step n drops the table step_n, unless downs
// names another for that step.
func stepsFS(dir string, downs map[int]string, ups ...string) fstest.MapFS {
	files := fstest.MapFS{}
	for i, up := range ups {
		n := i + 1
		down, ok := downs[n]
		if !ok {
			down = fmt.Sprintf("DROP TABLE step_%d;", n)
		}
		name := fmt.Sprintf("%s/%06d_step", dir, n)
		files[name+".up.sql"] = &fstest.MapFile{Data: []byte(up)}
		files[name+".down.sql"] = &fstest.MapFile{Data: []byte(down)}
	}
	return files
}

// goodStep answers an up file that creates the table step_n.
func goodStep(n int) string {
	return fmt.Sprintf("CREATE TABLE step_%d (id INTEGER PRIMARY KEY);", n)
}

// freshPostgresSchema answers a DSN of the test database whose search_path
// is a new empty schema, which the cleanup drops, or skips without one. A
// schema of its own keeps a test off the tables the other store tests share,
// and gives it an advisory lock key of its own.
func freshPostgresSchema(t *testing.T) (dsn, schema string) {
	t.Helper()
	base := os.Getenv("STRAZA_TEST_POSTGRES_DSN")
	if base == "" {
		t.Skip("STRAZA_TEST_POSTGRES_DSN not set")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	schema = fmt.Sprintf("engine_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE") })
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String(), schema
}

// forEachEmptyStore runs fn on an empty store of each dialect on hand: a new
// SQLite file, and with STRAZA_TEST_POSTGRES_DSN a new schema of its own.
func forEachEmptyStore(t *testing.T, fn func(t *testing.T, sq *sqlStore)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		s, err := Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(t.TempDir(), "empty.db")}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		fn(t, s.(*sqlStore))
	})
	t.Run("postgres", func(t *testing.T) {
		dsn, _ := freshPostgresSchema(t)
		s, err := Open(config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: dsn}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		fn(t, s.(*sqlStore))
	})
}

// tables answers the names of the tables in the store's database, or in
// its current schema on Postgres.
func tables(t *testing.T, sq *sqlStore) []string {
	t.Helper()
	query := `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`
	if sq.d == dialectPostgres {
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() ORDER BY table_name`
	}
	rows, err := sq.db.QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

// TestAdvisoryLockIDIsTheLibrarys pins the advisory lock key against the
// numbers golang-migrate v4.19.1's GenerateAdvisoryLockId answered for the
// same made-up database, schema and table, so that a strazad of an older
// release and this one keep waiting for each other.
func TestAdvisoryLockIDIsTheLibrarys(t *testing.T) {
	for _, tc := range []struct {
		database, schema, table string
		want                    int64
	}{
		{"straza", "public", "schema_migrations", 2768836982},
		{"acme_prod", "tenant_a", "schema_migrations", 3334462097},
		{"lane_test", "audit", "migrations_log", 2080912631},
	} {
		if got := advisoryLockID(tc.database, tc.schema, tc.table); got != tc.want {
			t.Errorf("advisoryLockID(%q, %q, %q) = %d, want %d", tc.database, tc.schema, tc.table, got, tc.want)
		}
	}
}

// TestStepsReadTheMigrationFiles pins how the engine reads the files of a
// dialect: sorted by number, a name of another form skipped, and a set of
// files that does not make whole steps refused before anything runs.
func TestStepsReadTheMigrationFiles(t *testing.T) {
	file := func(data string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(data)} }
	cases := []struct {
		name  string
		files fstest.MapFS
		want  []migrationStep
		err   string
	}{
		{
			name: "steps out of order and a file of another form",
			files: fstest.MapFS{
				"m/000040_b.up.sql": file(""), "m/000040_b.down.sql": file(""),
				"m/000038_a.up.sql": file(""), "m/000038_a.down.sql": file(""),
				"m/README.md": file(""),
			},
			want: []migrationStep{{38, "000038_a.up.sql", "000038_a.down.sql"}, {40, "000040_b.up.sql", "000040_b.down.sql"}},
		},
		{
			name:  "a step without its down file",
			files: fstest.MapFS{"m/000038_a.up.sql": file("")},
			err:   "store: migration 38 lacks its up or its down file",
		},
		{
			name: "two up files for one step",
			files: fstest.MapFS{
				"m/000038_a.up.sql": file(""), "m/000038_b.up.sql": file(""), "m/000038_a.down.sql": file(""),
			},
			err: "store: migration 38 has two up files, 000038_a.up.sql and 000038_b.up.sql",
		},
		{
			name:  "no migration file",
			files: fstest.MapFS{"m/README.md": file("")},
			err:   "store: no migration files in m",
		},
		{
			name:  "a number too large for the version row",
			files: fstest.MapFS{"m/9223372036854775808_a.up.sql": file(""), "m/9223372036854775808_a.down.sql": file("")},
			err:   "store: migration file 9223372036854775808_a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sq := &sqlStore{migrations: tc.files, migrationsDir: "m"}
			got, err := sq.steps()
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("steps() = %v, %v; want the refusal %q", got, err, tc.err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("steps() = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// TestVersionTableKeepsTheLibrarysForm pins the table schema_migrations as
// golang-migrate v4.19.1 wrote it on each dialect, its DDL and its one row,
// because an older release reads it. The wanted lines were read from a
// table that the library itself made.
func TestVersionTableKeepsTheLibrarysForm(t *testing.T) {
	want := map[dialect][]string{
		dialectSQLite: {
			"index version_unique: CREATE UNIQUE INDEX version_unique ON schema_migrations (version)",
			"table schema_migrations: CREATE TABLE schema_migrations (version uint64,dirty bool)",
			"row: integer integer 2 0",
			"rows: 1",
		},
		dialectPostgres: {
			"column 1: version bigint NO",
			"column 2: dirty boolean NO",
			"constraint schema_migrations_pkey: PRIMARY KEY (version)",
			"index schema_migrations_pkey: CREATE UNIQUE INDEX schema_migrations_pkey ON {schema}.schema_migrations USING btree (version)",
			"row: bigint boolean 2 false",
			"rows: 1",
		},
	}
	forEachEmptyStore(t, func(t *testing.T, sq *sqlStore) {
		ctx := context.Background()
		sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2))
		if err := sq.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var got []string
		line := func(query string, scan func(*sql.Rows) (string, error)) {
			rows, err := sq.db.QueryContext(ctx, query)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				l, err := scan(rows)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, l)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
		}
		var schema string
		if sq.d == dialectSQLite {
			line(`SELECT type, name, sql FROM sqlite_master WHERE tbl_name = 'schema_migrations' ORDER BY type, name`, func(r *sql.Rows) (string, error) {
				var typ, name, ddl string
				err := r.Scan(&typ, &name, &ddl)
				return typ + " " + name + ": " + ddl, err
			})
			line(`SELECT typeof(version), typeof(dirty), version, dirty FROM schema_migrations`, func(r *sql.Rows) (string, error) {
				var tv, td string
				var v, d int64
				err := r.Scan(&tv, &td, &v, &d)
				return fmt.Sprintf("row: %s %s %d %d", tv, td, v, d), err
			})
		} else {
			if err := sq.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
				t.Fatal(err)
			}
			line(`SELECT ordinal_position, column_name, data_type, is_nullable FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = 'schema_migrations' ORDER BY ordinal_position`, func(r *sql.Rows) (string, error) {
				var pos int
				var name, typ, null string
				err := r.Scan(&pos, &name, &typ, &null)
				return fmt.Sprintf("column %d: %s %s %s", pos, name, typ, null), err
			})
			line(`SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint
				WHERE conrelid = to_regclass(quote_ident(current_schema()) || '.schema_migrations') ORDER BY conname`, func(r *sql.Rows) (string, error) {
				var name, def string
				err := r.Scan(&name, &def)
				return "constraint " + name + ": " + def, err
			})
			line(`SELECT indexname, indexdef FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'schema_migrations' ORDER BY indexname`, func(r *sql.Rows) (string, error) {
				var name, def string
				err := r.Scan(&name, &def)
				return "index " + name + ": " + def, err
			})
			line(`SELECT pg_typeof(version)::text, pg_typeof(dirty)::text, version, dirty FROM schema_migrations`, func(r *sql.Rows) (string, error) {
				var tv, td string
				var v int64
				var d bool
				err := r.Scan(&tv, &td, &v, &d)
				return fmt.Sprintf("row: %s %s %d %v", tv, td, v, d), err
			})
		}
		line(`SELECT count(*) FROM schema_migrations`, func(r *sql.Rows) (string, error) {
			var n int
			err := r.Scan(&n)
			return fmt.Sprintf("rows: %d", n), err
		})
		var wantLines []string
		for _, w := range want[sq.d] {
			wantLines = append(wantLines, strings.ReplaceAll(w, "{schema}", schema))
		}
		if !slices.Equal(got, wantLines) {
			t.Errorf("schema_migrations reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantLines, "\n"))
		}
	})
}

// TestReadingTheVersionCreatesNothing pins that a refusal of an empty
// database leaves it empty on both dialects: the readers of the version
// create no table schema_migrations.
func TestReadingTheVersionCreatesNothing(t *testing.T) {
	cases := []struct {
		name string
		read func(sq *sqlStore) error
		want string
	}{
		{
			name: "MigrateTo",
			read: func(sq *sqlStore) error {
				_, head, err := sq.migrationRange()
				if err != nil {
					return err
				}
				_, err = sq.MigrateTo(context.Background(), head)
				return err
			},
			want: "the database has no Straza migration applied, so there is nothing to move",
		},
		{
			name: "SchemaCurrent",
			read: func(sq *sqlStore) error { return sq.SchemaCurrent(context.Background()) },
			want: "the database has no Straza migration applied, because strazad serve has not booted on it yet, so nothing changed",
		},
	}
	forEachEmptyStore(t, func(t *testing.T, sq *sqlStore) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.read(sq)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%s on an empty database = %v, want the refusal %q", tc.name, err, tc.want)
				}
				if got := tables(t, sq); len(got) != 0 {
					t.Errorf("%s left the tables %q in an empty database", tc.name, got)
				}
			})
		}
	})
}

// TestFailedStepRollsBack pins that a step that fails is rolled back whole on
// both dialects, the file with the version row, and that the error names the
// step, the migration the database is at and the database's error.
// MigrateTo answers that migration, and nothing is marked dirty. The
// foreign key rows are the case where MigrateTo answered a version the
// database was not at: on SQLite the key check fails after the file ran.
func TestFailedStepRollsBack(t *testing.T) {
	const (
		failsAfterCreate = "CREATE TABLE step_3 (id INTEGER PRIMARY KEY); INSERT INTO no_such_table (id) VALUES (1);"
		danglingKey      = "CREATE TABLE step_parent (id INTEGER PRIMARY KEY); " +
			"CREATE TABLE step_child (id INTEGER PRIMARY KEY, parent INTEGER REFERENCES step_parent (id)); " +
			"INSERT INTO step_child (id, parent) VALUES (1, 99);"
	)
	missingTable := map[dialect]string{dialectSQLite: "no such table: no_such_table", dialectPostgres: `relation "no_such_table" does not exist`}
	migrate := func(sq *sqlStore) (uint, error) { return 0, sq.Migrate(context.Background()) }
	moveTo := func(v uint) func(sq *sqlStore) (uint, error) {
		return func(sq *sqlStore) (uint, error) { return sq.MigrateTo(context.Background(), v) }
	}
	cases := []struct {
		name string
		// at is the step the database is moved to before the run, 0 for none.
		at    int
		ups   []string
		downs map[int]string
		run   func(sq *sqlStore) (uint, error)
		// answer is what MigrateTo answers, and atAfter where the database
		// stands after the run, 0 for no migration applied.
		answer, atAfter uint
		want            string
		dbErr           map[dialect]string
		gone, kept      []string
	}{
		{
			name: "a statement that fails after a table was made, at start", at: 1,
			ups: []string{goodStep(1), goodStep(2), failsAfterCreate}, run: migrate, atAfter: 2,
			want:  "migration 3 failed and was rolled back, so the database is at migration 2: ",
			dbErr: missingTable, gone: []string{"step_3"}, kept: []string{"step_1", "step_2"},
		},
		{
			name: "a statement that fails after a table was made, moved up two steps", at: 1,
			ups: []string{goodStep(1), goodStep(2), failsAfterCreate}, run: moveTo(3), answer: 2, atAfter: 2,
			want:  "migration 3 failed and was rolled back, so the database is at migration 2: ",
			dbErr: missingTable, gone: []string{"step_3"}, kept: []string{"step_1", "step_2"},
		},
		{
			name: "a foreign key that points to no row, at start", at: 1,
			ups: []string{goodStep(1), goodStep(2), danglingKey}, run: migrate, atAfter: 2,
			want: "migration 3 failed and was rolled back, so the database is at migration 2: ",
			dbErr: map[dialect]string{
				dialectSQLite:   "foreign key check failed: row 1 of table step_child points to no row of step_parent",
				dialectPostgres: "violates foreign key constraint",
			},
			gone: []string{"step_parent", "step_child"}, kept: []string{"step_2"},
		},
		{
			name: "a foreign key that points to no row, moved up two steps", at: 1,
			ups: []string{goodStep(1), goodStep(2), danglingKey}, run: moveTo(3), answer: 2, atAfter: 2,
			want: "migration 3 failed and was rolled back, so the database is at migration 2: ",
			dbErr: map[dialect]string{
				dialectSQLite:   "foreign key check failed: row 1 of table step_child points to no row of step_parent",
				dialectPostgres: "violates foreign key constraint",
			},
			gone: []string{"step_parent", "step_child"}, kept: []string{"step_2"},
		},
		{
			name: "a down step that fails", at: 2,
			ups: []string{goodStep(1), goodStep(2)}, downs: map[int]string{2: "DROP TABLE step_2; DROP TABLE no_such_table;"},
			run: moveTo(1), answer: 2, atAfter: 2,
			want:  "the undo of migration 2 failed and was rolled back, so the database is at migration 2: ",
			dbErr: map[dialect]string{dialectSQLite: "no such table: no_such_table", dialectPostgres: `table "no_such_table" does not exist`},
			kept:  []string{"step_1", "step_2"},
		},
		{
			name: "the first migration on an empty database",
			ups:  []string{failsAfterCreate}, run: migrate,
			want:  "migration 1 failed and was rolled back, so the database has no migration applied: ",
			dbErr: missingTable, gone: []string{"step_3", "schema_migrations"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachEmptyStore(t, func(t *testing.T, sq *sqlStore) {
				if tc.at > 0 {
					sq.migrations = stepsFS(sq.migrationsDir, nil, tc.ups[:tc.at]...)
					if err := sq.Migrate(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				sq.migrations = stepsFS(sq.migrationsDir, tc.downs, tc.ups...)
				answer, err := tc.run(sq)
				if err == nil {
					t.Fatal("the run succeeded, want the failed step")
				}
				for _, w := range []string{tc.want, tc.dbErr[sq.d], ". Start strazad or run the command again when the cause is gone. " +
					"If the error stays, restore the backup taken before the upgrade"} {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q lacks %q", err, w)
					}
				}
				if answer != tc.answer {
					t.Errorf("the run answered migration %d, want %d", answer, tc.answer)
				}
				have := tables(t, sq)
				if tc.atAfter > 0 {
					if v, dirty := schemaVersion(t, sq); v != tc.atAfter || dirty {
						t.Errorf("the database is at %d dirty=%v, want %d clean", v, dirty, tc.atAfter)
					}
				}
				for _, g := range tc.gone {
					if slices.Contains(have, g) {
						t.Errorf("the failed step left the table %s", g)
					}
				}
				for _, k := range tc.kept {
					if !slices.Contains(have, k) {
						t.Errorf("the table %s of a step that held is gone", k)
					}
				}
			})
		})
	}
}

// TestRunRefusesAMigrationWithoutItsFile pins on both dialects that a run
// refuses a database at a migration between the first and the newest that
// this binary has no file for, and moves nothing, as golang-migrate did.
func TestRunRefusesAMigrationWithoutItsFile(t *testing.T) {
	cases := []struct {
		name string
		run  func(sq *sqlStore) error
	}{
		{"Migrate", func(sq *sqlStore) error { return sq.Migrate(context.Background()) }},
		{"MigrateTo up", func(sq *sqlStore) error { _, err := sq.MigrateTo(context.Background(), 3); return err }},
		{"MigrateTo down", func(sq *sqlStore) error { _, err := sq.MigrateTo(context.Background(), 1); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachEmptyStore(t, func(t *testing.T, sq *sqlStore) {
				sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2))
				if err := sq.Migrate(context.Background()); err != nil {
					t.Fatal(err)
				}
				gap := stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2), goodStep(3))
				delete(gap, sq.migrationsDir+"/000002_step.up.sql")
				delete(gap, sq.migrationsDir+"/000002_step.down.sql")
				sq.migrations = gap
				const want = "store: the database is at migration 2, and this strazad has no migration 2"
				if err := tc.run(sq); err == nil || err.Error() != want {
					t.Fatalf("%s = %v, want %q", tc.name, err, want)
				}
				if v, dirty := schemaVersion(t, sq); v != 2 || dirty {
					t.Errorf("the refused run left the database at %d dirty=%v, want 2 clean", v, dirty)
				}
			})
		})
	}
}

// TestBrokenCommitLeavesTheOutcomeOpen pins on Postgres the sentence of a
// step whose COMMIT does not come back: the connection broke while the step
// was committed, so the step may or may not have landed, and nothing says
// it was rolled back. A deferred trigger ends the step's own session at
// its commit. The run keeps no connection and no lock.
func TestBrokenCommitLeavesTheOutcomeOpen(t *testing.T) {
	const breaks = `CREATE TABLE step_2 (id INTEGER PRIMARY KEY);
CREATE FUNCTION step_2_break() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NULL; END $$;
CREATE CONSTRAINT TRIGGER step_2_break AFTER INSERT ON step_2 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION step_2_break();
INSERT INTO step_2 (id) VALUES (1);`
	cases := []struct {
		name string
		run  func(sq *sqlStore) (uint, error)
		// answer is what MigrateTo answers: the migration last known.
		answer uint
	}{
		{"Migrate", func(sq *sqlStore) (uint, error) { return 0, sq.Migrate(context.Background()) }, 0},
		{"MigrateTo", toVersion(2), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sq := emptyStore(t, dialectPostgres)
			ctx := context.Background()
			sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1))
			if err := sq.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			var database, schema string
			if err := sq.db.QueryRowContext(ctx, `SELECT current_database(), current_schema()`).Scan(&database, &schema); err != nil {
				t.Fatal(err)
			}
			sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), breaks)
			answer, err := tc.run(sq)
			if err == nil {
				t.Fatal("the run succeeded, want the broken commit")
			}
			for _, w := range []string{
				"the connection to the database broke while migration 2 was committed (",
				"), so the database is at migration 1 or 2, and nothing is half done. " +
					"The next start of strazad, or the next run of the command, goes on from where the database stands",
			} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "rolled back") || strings.Contains(err.Error(), "migration lock") {
				t.Errorf("error %q says more than the run knows", err)
			}
			if answer != tc.answer {
				t.Errorf("the run answered %d, want %d", answer, tc.answer)
			}
			if v, dirty := schemaVersion(t, sq); (v != 1 && v != 2) || dirty {
				t.Errorf("the database is at %d dirty=%v, want 1 or 2 clean", v, dirty)
			}
			if n := sq.db.Stats().InUse; n != 0 {
				t.Errorf("the run holds %d connections, want 0", n)
			}
			if lockHeld(t, sq.db, advisoryLockID(database, schema, "schema_migrations")) {
				t.Error("the run's lock is still held")
			}
		})
	}
}

// TestFailedCommitOnSQLiteIsRolledBack pins the sentence of a step whose
// COMMIT fails on SQLite. The database is in the process, so a commit that
// answers an error did not land, and the sentence says rolled back and
// names no connection. The run closes the connection, which rolls back a
// transaction that the failed commit left open.
func TestFailedCommitOnSQLiteIsRolledBack(t *testing.T) {
	r := &migrationRun{s: &sqlStore{d: dialectSQLite}}
	from := schemaState{table: true, applied: true, version: 52}
	next := schemaState{table: true, applied: true, version: 53}
	err := r.stepError(53, false, from, next, commitError{fmt.Errorf("database or disk is full")})
	const want = "migration 53 failed and was rolled back, so the database is at migration 52: database or disk is full. " +
		"Start strazad or run the command again when the cause is gone. If the error stays, restore the backup taken before the upgrade"
	if err.Error() != want {
		t.Errorf("stepError answered\n%q\nwant\n%q", err, want)
	}
	if !r.broken {
		t.Error("the run gives its connection back, want it closed, because the transaction can still be open")
	}
}

// TestMigrateStopsBetweenSteps pins that Migrate reads its context between
// two steps on both dialects: a stop during a step lets that step finish and
// ends the run with a sentence that says where the database is, and the
// next run goes on from there.
func TestMigrateStopsBetweenSteps(t *testing.T) {
	cases := []struct {
		name string
		// cancelOn is the log line on which the test asks Migrate to stop,
		// and "" asks before Migrate starts.
		cancelOn string
		want     string
		at       uint
	}{
		{
			name:     "a stop during the first of two steps",
			cancelOn: "INFO applying migration 2 of 3",
			want:     "strazad was asked to stop while it migrated the database, so the database is at migration 2 now. The next start goes on from there",
			at:       2,
		},
		{
			name:     "a stop during the last step",
			cancelOn: "INFO applying migration 3 of 3",
			at:       3,
		},
		{
			name: "a stop before the run",
			want: "strazad was asked to stop before it migrated the database, so nothing changed",
			at:   1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachEmptyStore(t, func(t *testing.T, sq *sqlStore) {
				sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1))
				if err := sq.Migrate(context.Background()); err != nil {
					t.Fatal(err)
				}
				sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2), goodStep(3))
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				h := &logLines{}
				if tc.cancelOn == "" {
					cancel()
				} else {
					h.on = func(msg string) {
						if "INFO "+msg == tc.cancelOn {
							cancel()
						}
					}
				}
				SetLogger(sq, slog.New(h))
				err := sq.Migrate(ctx)
				switch {
				case tc.want == "" && err != nil:
					t.Fatalf("Migrate = %v, want nil", err)
				case tc.want != "" && (err == nil || err.Error() != tc.want):
					t.Fatalf("Migrate = %v, want %q", err, tc.want)
				}
				if v, dirty := schemaVersion(t, sq); v != tc.at || dirty {
					t.Fatalf("the database is at %d dirty=%v, want %d clean", v, dirty, tc.at)
				}
				if err := sq.Migrate(context.Background()); err != nil {
					t.Fatalf("the next Migrate: %v", err)
				}
				if v, dirty := schemaVersion(t, sq); v != 3 || dirty {
					t.Errorf("the next Migrate left the database at %d dirty=%v, want 3 clean", v, dirty)
				}
			})
		})
	}
}

// TestMigrationLogsEachStep pins the Info line of each step on both
// dialects, through the logger SetLogger hands the store.
func TestMigrationLogsEachStep(t *testing.T) {
	cases := []struct {
		name string
		at   int
		run  func(sq *sqlStore) error
		want []string
	}{
		{
			name: "Migrate from 1 to 3", at: 1,
			run:  func(sq *sqlStore) error { return sq.Migrate(context.Background()) },
			want: []string{"INFO applying migration 2 of 3", "INFO applying migration 3 of 3"},
		},
		{
			name: "Migrate on an empty database", at: 0,
			run:  func(sq *sqlStore) error { return sq.Migrate(context.Background()) },
			want: []string{"INFO applying migration 1 of 3", "INFO applying migration 2 of 3", "INFO applying migration 3 of 3"},
		},
		{
			name: "Migrate at the newest migration", at: 3,
			run: func(sq *sqlStore) error { return sq.Migrate(context.Background()) },
		},
		{
			name: "MigrateTo up from 1 to 2", at: 1,
			run:  func(sq *sqlStore) error { _, err := sq.MigrateTo(context.Background(), 2); return err },
			want: []string{"INFO applying migration 2 of 2"},
		},
		{
			name: "MigrateTo down from 3 to 2", at: 3,
			run:  func(sq *sqlStore) error { _, err := sq.MigrateTo(context.Background(), 2); return err },
			want: []string{"INFO undoing migration 3"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachEmptyStore(t, func(t *testing.T, sq *sqlStore) {
				ups := []string{goodStep(1), goodStep(2), goodStep(3)}
				if tc.at > 0 {
					sq.migrations = stepsFS(sq.migrationsDir, nil, ups[:tc.at]...)
					if err := sq.Migrate(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				sq.migrations = stepsFS(sq.migrationsDir, nil, ups...)
				h := &logLines{}
				SetLogger(sq, slog.New(h))
				if err := tc.run(sq); err != nil {
					t.Fatal(err)
				}
				if got := h.got(); !slices.Equal(got, tc.want) {
					t.Errorf("logged %q, want %q", got, tc.want)
				}
			})
		})
	}
}

// TestConnectRefusalSaysWhatToDo pins the sentence for a Postgres database
// that refuses the connection, in place of the driver's bare text, and that
// it carries no password. It needs no database: nothing listens on port 1.
func TestConnectRefusalSaysWhatToDo(t *testing.T) {
	const dsn = "postgres://straza:notapassword@127.0.0.1:1/straza?sslmode=disable"
	cases := []struct {
		name string
		run  func(sq *sqlStore) error
	}{
		{"Migrate", func(sq *sqlStore) error { return sq.Migrate(context.Background()) }},
		{"MigrateTo", func(sq *sqlStore) error {
			_, head, err := sq.migrationRange()
			if err != nil {
				return err
			}
			_, err = sq.MigrateTo(context.Background(), head)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Open(config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: dsn}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			err = tc.run(s.(*sqlStore))
			if err == nil {
				t.Fatal("the run succeeded against a database that is not there")
			}
			for _, w := range []string{
				"the connection to the database failed (",
				"), so nothing changed. Check that Postgres runs, that store.dsn names it and that its user and password are right, then start strazad or run the command again",
			} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
			for _, raw := range []string{"init migration driver", "notapassword"} {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("error %q carries %q", err, raw)
				}
			}
		})
	}
}
