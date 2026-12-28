package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/strazahq/straza/internal/config"
)

// toVersion runs MigrateTo with version v.
func toVersion(v uint) func(sq *sqlStore) (uint, error) {
	return func(sq *sqlStore) (uint, error) { return sq.MigrateTo(context.Background(), v) }
}

// testPostgresDSN answers the address of the Postgres test database, or "".
func testPostgresDSN() string { return os.Getenv("STRAZA_TEST_POSTGRES_DSN") }

// emptyStore opens an empty store of dialect d: a new SQLite file, or a
// new schema of its own in the Postgres test database.
func emptyStore(t *testing.T, d dialect) *sqlStore {
	t.Helper()
	cfg := config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(t.TempDir(), "empty.db")}}
	if d == dialectPostgres {
		dsn, _ := freshPostgresSchema(t)
		cfg = config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: dsn}}
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s.(*sqlStore)
}

// forEachDialect runs fn once for SQLite and, with STRAZA_TEST_POSTGRES_DSN,
// once for Postgres.
func forEachDialect(t *testing.T, fn func(t *testing.T, d dialect)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { fn(t, dialectSQLite) })
	t.Run("postgres", func(t *testing.T) {
		if testPostgresDSN() == "" {
			t.Skip("STRAZA_TEST_POSTGRES_DSN not set")
		}
		fn(t, dialectPostgres)
	})
}

// embeddedUpTo answers the embedded migrations of sq's dialect up to and
// with version n.
func embeddedUpTo(t *testing.T, sq *sqlStore, n uint) fstest.MapFS {
	t.Helper()
	files := fstest.MapFS{}
	entries, err := fs.ReadDir(migrationsFS, sq.migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		var v uint
		if _, err := fmt.Sscanf(e.Name(), "%d_", &v); err != nil || v > n {
			continue
		}
		data, err := fs.ReadFile(migrationsFS, sq.migrationsDir+"/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		files[sq.migrationsDir+"/"+e.Name()] = &fstest.MapFile{Data: data}
	}
	return files
}

// markDirty writes the version row v, dirty, as an older release left it,
// and creates the version table when the database has none.
func markDirty(t *testing.T, sq *sqlStore, v int64) {
	t.Helper()
	ddl := sqliteVersionDDL
	if sq.d == dialectPostgres {
		ddl = fmt.Sprintf(postgresVersionDDL, versionTable)
	}
	for _, q := range []string{ddl, "DELETE FROM " + versionTable} {
		if _, err := sq.db.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sq.exec(context.Background(), "INSERT INTO "+versionTable+" (version, dirty) VALUES ($1, $2)", v, true); err != nil {
		t.Fatal(err)
	}
}

// versionRow reads the version row: its version and mark, and whether
// there is one.
func versionRow(t *testing.T, sq *sqlStore) (v int64, dirty, ok bool) {
	t.Helper()
	err := sq.queryRow(context.Background(), `SELECT version, dirty FROM schema_migrations`).Scan(&v, &dirty)
	if err == sql.ErrNoRows {
		return 0, false, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return v, dirty, true
}

// noProbeLeft fails the test when the Postgres probe schema outlived a run.
func noProbeLeft(t *testing.T, sq *sqlStore) {
	t.Helper()
	if sq.d != dialectPostgres {
		return
	}
	var n int
	if err := sq.db.QueryRowContext(context.Background(), `SELECT count(*) FROM pg_namespace WHERE nspname = $1`, probeSchema).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the probe schema %s is left in the database", probeSchema)
	}
}

// rowsOnlyMigrations are the embedded migrations whose tables look the same
// before and after them, because they change only rows, as the probe sees
// them on each dialect.
var rowsOnlyMigrations = map[dialect][]uint{
	dialectSQLite:   {47},
	dialectPostgres: {47},
}

// markRefused pins, on both dialects, the pairs of a mark at an embedded
// migration and the migration its tables are at that a run refuses. The
// candidates of a mark at N run from N-1 to the newest migration, so every
// mark from the first migration to 47 has 46 and 47 among them. Migration 47
// changes only rows, so tables at 46 or 47 fit both alike under each of
// those marks. Every other pair settles to the tables.
func markRefused(mark, tables uint) bool {
	return mark <= 47 && (tables == 46 || tables == 47)
}

const fitAlike4647 = "its tables fit migrations 46 and 47 alike, because the step between them changes only rows"

// settleOnce runs settle on sq as a start does and answers what it settled
// to, its log lines and its error.
func settleOnce(t *testing.T, sq *sqlStore, steps []migrationStep) (schemaState, []string, error) {
	t.Helper()
	ctx := context.Background()
	h := &logLines{}
	SetLogger(sq, slog.New(h))
	r, err := sq.beginMigration(ctx, steps)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sq.readVersion(ctx, r.conn, r.schema)
	if err != nil {
		t.Fatal(r.end(ctx, err))
	}
	at, err := r.settle(ctx, st, true)
	if endErr := r.end(ctx, nil); endErr != nil {
		t.Fatal(endErr)
	}
	return at, h.got(), err
}

// TestMarkOfEachMigrationSettles pins, on both dialects, what the tables
// decide for every mark at an embedded migration N on tables at every
// migration from N-1 to the newest: the database settles to the tables
// unless markRefused pins the pair. The probe builds every picture once,
// and each real database at a migration must look as the probe's picture
// of it. A run then settles the marks at the migration above the tables,
// at theirs and at the one below, end to end with its Warn line.
func TestMarkOfEachMigrationSettles(t *testing.T) {
	ctx := context.Background()
	forEachDialect(t, func(t *testing.T, d dialect) {
		base := emptyStore(t, d)
		steps, err := base.steps()
		if err != nil {
			t.Fatal(err)
		}
		r, err := base.beginMigration(ctx, steps)
		if err != nil {
			t.Fatal(err)
		}
		// pics[k] is the picture after the first k steps.
		_, pics, err := r.probe(ctx, 0)
		if err = r.end(ctx, err); err != nil {
			t.Fatalf("probe of every migration: %v", err)
		}
		var seenRowsOnly []uint
		for k := 1; k < len(pics); k++ {
			if maps.Equal(pics[k-1], pics[k]) {
				seenRowsOnly = append(seenRowsOnly, steps[k-1].version)
			}
		}
		if !slices.Equal(seenRowsOnly, rowsOnlyMigrations[d]) {
			t.Errorf("the migrations that change only rows are %v, the test pins %v", seenRowsOnly, rowsOnlyMigrations[d])
		}
		refusals := 0
		// State s is the index of the step the tables are at, -1 for none.
		for s := -1; s < len(steps); s++ {
			name := "no migration"
			state := schemaState{table: true}
			if s >= 0 {
				name = fmt.Sprint(steps[s].version)
				state.applied, state.version = true, steps[s].version
			}
			t.Run("tables at "+name, func(t *testing.T) {
				sq := emptyStore(t, d)
				if s >= 0 {
					sq.migrations = embeddedUpTo(t, sq, state.version)
					if err := sq.Migrate(ctx); err != nil {
						t.Fatal(err)
					}
					sq.migrations = migrationsFS
				}
				live := livePicture(t, sq)
				if !maps.Equal(live, pics[s+1]) {
					t.Errorf("the probe's picture of %s differs from a real database at it:\n%s", name, pictureDiff(live, pics[s+1]))
				}
				for m := 0; m <= s+1 && m < len(steps); m++ {
					mark := steps[m].version
					cands := []schemaState{{table: true}}
					if m > 0 {
						cands[0] = schemaState{table: true, applied: true, version: steps[m-1].version}
					}
					for _, st := range steps[m:] {
						cands = append(cands, schemaState{table: true, applied: true, version: st.version})
					}
					matched := choose(live, cands, pics[m:])
					if s >= 0 && markRefused(mark, state.version) {
						refusals++
						if len(matched) < 2 || !slices.Contains(matched, state) {
							t.Errorf("a mark at %d matches %+v, want the tables at %s among two or more", mark, matched, name)
						}
						continue
					}
					if len(matched) != 1 || matched[0] != state {
						t.Errorf("a mark at %d matches %+v, want only the tables at %s", mark, matched, name)
					}
				}
				for _, m := range []int{s + 1, s, s - 1} {
					if m < 0 || m >= len(steps) {
						continue
					}
					mark := steps[m].version
					t.Run(fmt.Sprintf("mark at %d", mark), func(t *testing.T) {
						markDirty(t, sq, int64(mark))
						at, logs, err := settleOnce(t, sq, steps)
						defer noProbeLeft(t, sq)
						if s >= 0 && markRefused(mark, state.version) {
							if err == nil || !strings.Contains(err.Error(), fitAlike4647) {
								t.Fatalf("settle = %v, want the refusal %q", err, fitAlike4647)
							}
							if v, dirty, _ := versionRow(t, sq); v != int64(mark) || !dirty {
								t.Errorf("the refusal left the row at %d dirty=%v, want the mark", v, dirty)
							}
							writeState(t, sq, state)
							return
						}
						if err != nil {
							t.Fatalf("settle of the mark at %d on tables at %s: %v", mark, name, err)
						}
						if at != state {
							t.Errorf("settle answered %+v, want %+v", at, state)
						}
						if v, dirty, ok := versionRow(t, sq); v != int64(state.version) || dirty || ok != state.applied {
							t.Errorf("the row is %d dirty=%v present=%v, want the tables' migration clean", v, dirty, ok)
						}
						if want := settledWarn(mark, state); len(logs) != 1 || logs[0] != want {
							t.Errorf("logged %q, want %q", logs, want)
						}
					})
				}
			})
		}
		if refusals != 22 {
			t.Errorf("the table met %d refused pairs, markRefused pins 22: the marks 37 to 47 on tables at 46 and at 47", refusals)
		}
	})
}

// livePicture reads the picture of sq's database, on Postgres in its
// schema, which the test's search path names alone.
func livePicture(t *testing.T, sq *sqlStore) picture {
	t.Helper()
	ctx := context.Background()
	if sq.d == dialectSQLite {
		p, err := sqlitePicture(ctx, sq.db)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	_, schema, err := postgresNames(ctx, sq.db)
	if err != nil {
		t.Fatal(err)
	}
	p, err := postgresPicture(ctx, sq.db, schema)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestFarMarkIsSettledToItsTables pins, on both dialects, the marks that two
// processes of an older release leave on one SQLite database when one ran to
// its head and the other then marked its first step: the mark sits below
// tables two or more migrations ahead. A run takes the tables for what they
// are, or refuses when they fit two migrations alike. It logs how long each
// run takes, the settling of a mark at 38 on the newest tables among them.
func TestFarMarkIsSettledToItsTables(t *testing.T) {
	ctx := context.Background()
	const alike = "the database is marked dirty at migration 44, and " + fitAlike4647 +
		", so strazad cannot tell where the database stands and did not start. Restore the backup taken before the upgrade"
	cases := []struct {
		mark, tablesAt uint
		want           string
		logs           []string
		// version is where the row ends, and dirty its mark.
		version uint
		dirty   bool
	}{
		{mark: 44, tablesAt: 46, want: alike, version: 44, dirty: true},
		{mark: 44, tablesAt: 47, want: alike, version: 44, dirty: true},
		{mark: 50, tablesAt: 52, version: 60, logs: []string{
			"WARN an earlier strazad left the database marked dirty at migration 50. Its tables match migration 52, so strazad set the database to migration 52 and went on",
			"INFO applying migration 53 of 60", "INFO applying migration 54 of 60", "INFO applying migration 55 of 60",
			"INFO applying migration 56 of 60", "INFO applying migration 57 of 60", "INFO applying migration 58 of 60", "INFO applying migration 59 of 60", "INFO applying migration 60 of 60",
		}},
		{mark: 38, tablesAt: 60, version: 60, logs: []string{
			"WARN an earlier strazad left the database marked dirty at migration 38. Its tables match migration 60, so strazad set the database to migration 60 and went on",
		}},
		{mark: 37, tablesAt: 48, version: 60},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("mark at %d, tables at %d", tc.mark, tc.tablesAt), func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, d dialect) {
				sq := emptyStore(t, d)
				sq.migrations = embeddedUpTo(t, sq, tc.tablesAt)
				if err := sq.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				sq.migrations = migrationsFS
				before := tables(t, sq)
				markDirty(t, sq, int64(tc.mark))
				h := &logLines{}
				SetLogger(sq, slog.New(h))
				began := time.Now()
				err := sq.Migrate(ctx)
				t.Logf("the run took %v", time.Since(began))
				switch {
				case tc.want == "" && err != nil:
					t.Fatalf("Migrate = %v, want nil", err)
				case tc.want != "" && (err == nil || err.Error() != tc.want):
					t.Fatalf("Migrate = %v, want %q", err, tc.want)
				}
				if v, dirty, _ := versionRow(t, sq); v != int64(tc.version) || dirty != tc.dirty {
					t.Errorf("the row is %d dirty=%v, want %d dirty=%v", v, dirty, tc.version, tc.dirty)
				}
				if tc.logs != nil && !slices.Equal(h.got(), tc.logs) {
					t.Errorf("logged %q, want %q", h.got(), tc.logs)
				}
				if tc.dirty && !slices.Equal(tables(t, sq), before) {
					t.Errorf("the refusal changed the tables from %q to %q", before, tables(t, sq))
				}
				noProbeLeft(t, sq)
			})
		})
	}
}

// writeState writes the version row of state, clean, or no row for none.
func writeState(t *testing.T, sq *sqlStore, state schemaState) {
	t.Helper()
	if _, err := sq.db.ExecContext(context.Background(), "DELETE FROM schema_migrations"); err != nil {
		t.Fatal(err)
	}
	if state.applied {
		if _, err := sq.exec(context.Background(), "INSERT INTO schema_migrations (version, dirty) VALUES ($1, $2)", int64(state.version), false); err != nil {
			t.Fatal(err)
		}
	}
}

// settledWarn is the Warn line of a mark at mark settled to state.
func settledWarn(mark uint, state schemaState) string {
	const head = "WARN an earlier strazad left the database marked dirty at migration %d. "
	switch {
	case !state.applied:
		return fmt.Sprintf(head+"Its tables match a database with no migration applied, so strazad removed the mark and went on", mark)
	case state.version == mark:
		return fmt.Sprintf(head+"Its tables match migration %d, so strazad cleared the mark and went on", mark, mark)
	case state.version < mark:
		return fmt.Sprintf(head+"Its tables match migration %d, so strazad set the database back to migration %d and went on", mark, state.version, state.version)
	}
	return fmt.Sprintf(head+"Its tables match migration %d, so strazad set the database to migration %d and went on", mark, state.version, state.version)
}

// pictureDiff words the entries two pictures disagree on.
func pictureDiff(a, b picture) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(a)) {
		if a[k] != b[k] {
			out = append(out, fmt.Sprintf("%s:\n  live  %q\n  probe %q", k, a[k], b[k]))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if _, ok := a[k]; !ok {
			out = append(out, fmt.Sprintf("%s: only in the probe", k))
		}
	}
	return strings.Join(out, "\n")
}

// TestDownStepMarkIsSettledToItsTables pins the marks that the down step of
// an older release leaves, on both dialects, through a start and through
// the migrate command: golang-migrate marks the target of a down step dirty
// before it runs the file, so `strazad migrate --to 51` of 2.4.0 that is
// stopped leaves the mark at 51 on tables at 52. The tables of 52 show their
// step, so the run takes them for what they are. The tables of 46 and 47 fit
// both alike, so a mark at 45 or 46 on them is refused.
func TestDownStepMarkIsSettledToItsTables(t *testing.T) {
	ctx := context.Background()
	alike := func(mark uint, ending string) string {
		return fmt.Sprintf("the database is marked dirty at migration %d, and "+fitAlike4647+
			", so strazad cannot tell where the database stands and %s. Restore the backup taken before the upgrade", mark, ending)
	}
	cases := []struct {
		tablesAt, mark uint
		command        bool
		want           string
		answer         uint
		logs           []string
		// version is where the row ends, and dirty its mark.
		version uint
		dirty   bool
	}{
		{tablesAt: 52, mark: 51, version: 60, logs: []string{
			"WARN an earlier strazad left the database marked dirty at migration 51. Its tables match migration 52, so strazad set the database to migration 52 and went on",
			"INFO applying migration 53 of 60", "INFO applying migration 54 of 60", "INFO applying migration 55 of 60",
			"INFO applying migration 56 of 60", "INFO applying migration 57 of 60", "INFO applying migration 58 of 60", "INFO applying migration 59 of 60", "INFO applying migration 60 of 60",
		}},
		{tablesAt: 52, mark: 51, command: true, answer: 51, version: 51, logs: []string{
			"WARN an earlier strazad left the database marked dirty at migration 51. Its tables match migration 52, so strazad set the database to migration 52 and went on",
			"INFO undoing migration 52",
		}},
		{tablesAt: 46, mark: 45, want: alike(45, "did not start"), version: 45, dirty: true},
		{tablesAt: 46, mark: 45, command: true, want: alike(45, "nothing changed"), answer: 45, version: 45, dirty: true},
		{tablesAt: 47, mark: 46, want: alike(46, "did not start"), version: 46, dirty: true},
		{tablesAt: 47, mark: 46, command: true, want: alike(46, "nothing changed"), answer: 46, version: 46, dirty: true},
		{tablesAt: 49, mark: 48, version: 60},
		{tablesAt: 49, mark: 48, command: true, answer: 48, version: 48},
	}
	for _, tc := range cases {
		path := "start"
		if tc.command {
			path = "migrate --to the mark"
		}
		t.Run(fmt.Sprintf("tables at %d, mark at %d, %s", tc.tablesAt, tc.mark, path), func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, d dialect) {
				sq := emptyStore(t, d)
				sq.migrations = embeddedUpTo(t, sq, tc.tablesAt)
				if err := sq.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				sq.migrations = migrationsFS
				before := tables(t, sq)
				markDirty(t, sq, int64(tc.mark))
				h := &logLines{}
				SetLogger(sq, slog.New(h))
				var answer uint
				var err error
				if tc.command {
					answer, err = sq.MigrateTo(ctx, tc.mark)
				} else {
					err = sq.Migrate(ctx)
				}
				switch {
				case tc.want == "" && err != nil:
					t.Fatalf("the run = %v, want nil", err)
				case tc.want != "" && (err == nil || err.Error() != tc.want):
					t.Fatalf("the run = %v, want %q", err, tc.want)
				}
				if answer != tc.answer {
					t.Errorf("the run answered %d, want %d", answer, tc.answer)
				}
				if v, dirty, _ := versionRow(t, sq); v != int64(tc.version) || dirty != tc.dirty {
					t.Errorf("the row is %d dirty=%v, want %d dirty=%v", v, dirty, tc.version, tc.dirty)
				}
				if tc.logs != nil && !slices.Equal(h.got(), tc.logs) {
					t.Errorf("logged %q, want %q", h.got(), tc.logs)
				}
				if tc.dirty && !slices.Equal(tables(t, sq), before) {
					t.Errorf("the refusal changed the tables from %q to %q", before, tables(t, sq))
				}
				noProbeLeft(t, sq)
			})
		})
	}
}

// TestMarkSettlesOrRefuses pins what a run does with a mark that an older
// release left, on both dialects, with five small migrations: the second
// adds a table, the third an index on it, the fourth changes only rows and
// the fifth adds a table. The rows that change a known table by hand each
// fail when the picture leaves out what they change.
func TestMarkSettlesOrRefuses(t *testing.T) {
	ctx := context.Background()
	defaultUps := []string{
		goodStep(1),
		"CREATE TABLE step_2 (id INTEGER PRIMARY KEY, name TEXT);",
		"CREATE INDEX step_2_name ON step_2 (name);",
		"UPDATE step_1 SET id = id;",
		goodStep(5),
	}
	defaultDowns := map[int]string{3: "DROP INDEX step_2_name;", 4: ""}
	const restore = "Restore the backup taken before the upgrade"
	const noneAt2 = "the database is marked dirty at migration 2, and its tables match none of the migrations 1 to 5, so strazad did not start. " + restore
	atTwo := []string{"schema_migrations", "step_1", "step_2"}
	atFive := []string{"schema_migrations", "step_1", "step_2", "step_5"}
	clearedAtTwo := []string{
		"WARN an earlier strazad left the database marked dirty at migration 2. Its tables match migration 2, so strazad cleared the mark and went on",
		"INFO applying migration 3 of 5", "INFO applying migration 4 of 5", "INFO applying migration 5 of 5",
	}
	cases := []struct {
		name string
		ups  []string
		// before runs on the empty database, at is the migration it is
		// moved to next, and prepare runs on it before the mark is set.
		before, prepare string
		at              uint
		mark            int64
		run             func(sq *sqlStore) (uint, error)
		answer          uint
		want            string
		logs            []string
		// version is the row after the run, 0 for none, and dirty its mark.
		version int64
		dirty   bool
		tables  []string
		// pgOnly runs the row on Postgres only, and behind puts a schema
		// that does not exist before the store's own on its search path.
		pgOnly, behind bool
	}{
		{
			name: "tables that match none, at start", at: 1, mark: 2,
			prepare: "CREATE TABLE step_2 (id INTEGER PRIMARY KEY);",
			want:    noneAt2, version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "tables that match none, on the migrate command", at: 1, mark: 2,
			prepare: "CREATE TABLE step_2 (id INTEGER PRIMARY KEY);", run: toVersion(5),
			answer: 2, want: "the database is marked dirty at migration 2, and its tables match none of the migrations 1 to 5, so nothing changed. " + restore,
			version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a table of someone else blocks nothing", at: 2, mark: 2,
			prepare: "CREATE TABLE someone_else (id INTEGER PRIMARY KEY); CREATE INDEX someone_else_id ON someone_else (id);",
			logs:    clearedAtTwo,
			version: 5, tables: []string{"schema_migrations", "someone_else", "step_1", "step_2", "step_5"},
		},
		{
			name: "a column added to a known table blocks", at: 2, mark: 2,
			prepare: "ALTER TABLE step_1 ADD COLUMN extra TEXT;",
			want:    noneAt2, version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a column of a known table of another type blocks", at: 2, mark: 2,
			prepare: "DROP TABLE step_2; CREATE TABLE step_2 (id INTEGER PRIMARY KEY, name INTEGER);",
			want:    noneAt2, version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a column of a known table that may not be null blocks", at: 2, mark: 2,
			prepare: "DROP TABLE step_2; CREATE TABLE step_2 (id INTEGER PRIMARY KEY, name TEXT NOT NULL);",
			want:    noneAt2, version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a column of a known table with a default blocks", at: 2, mark: 2,
			prepare: "DROP TABLE step_2; CREATE TABLE step_2 (id INTEGER PRIMARY KEY, name TEXT DEFAULT 'x');",
			want:    noneAt2, version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a column of a known table that is an identity blocks", at: 2, mark: 2, pgOnly: true,
			prepare: "DROP TABLE step_2; CREATE TABLE step_2 (id INTEGER GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, name TEXT);",
			want:    noneAt2, version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a column of a known table that is generated blocks", at: 2, mark: 2, pgOnly: true,
			ups:     []string{goodStep(1), "CREATE TABLE step_2 (id INTEGER PRIMARY KEY, name TEXT DEFAULT 'x');", "CREATE INDEX step_2_name ON step_2 (name);"},
			prepare: "DROP TABLE step_2; CREATE TABLE step_2 (id INTEGER PRIMARY KEY, name TEXT GENERATED ALWAYS AS ('x') STORED);",
			want:    "the database is marked dirty at migration 2, and its tables match none of the migrations 1 to 3, so strazad did not start. " + restore,
			version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a column added to a known table and dropped again blocks nothing", at: 2, mark: 2, pgOnly: true,
			prepare: "ALTER TABLE step_2 ADD COLUMN extra TEXT; ALTER TABLE step_2 DROP COLUMN extra;",
			logs:    clearedAtTwo, version: 5, tables: atFive,
		},
		{
			name: "an index of a migration's name on another table blocks", at: 2, mark: 2,
			prepare: "CREATE INDEX step_2_name ON step_1 (id);",
			want:    noneAt2, version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "a partitioned table a migration makes is compared", at: 1, mark: 2, pgOnly: true,
			ups: []string{goodStep(1), "CREATE TABLE step_2 (id INTEGER, name TEXT) PARTITION BY RANGE (id);"},
			logs: []string{
				"WARN an earlier strazad left the database marked dirty at migration 2. Its tables match migration 1, so strazad set the database back to migration 1 and went on",
				"INFO applying migration 2 of 2",
			},
			version: 2, tables: atTwo,
		},
		{
			name: "a store schema that is not first on the search path", at: 2, mark: 2, pgOnly: true, behind: true,
			logs: clearedAtTwo, version: 5, tables: atFive,
		},
		{
			name: "the first migration marked on an empty database", mark: 1,
			logs: []string{
				"WARN an earlier strazad left the database marked dirty at migration 1. Its tables match a database with no migration applied, so strazad removed the mark and went on",
				"INFO applying migration 1 of 5", "INFO applying migration 2 of 5", "INFO applying migration 3 of 5", "INFO applying migration 4 of 5", "INFO applying migration 5 of 5",
			},
			version: 5, tables: atFive,
		},
		{
			name: "the first migration marked on tables that match none", mark: 1,
			before: "CREATE TABLE step_1 (id INTEGER PRIMARY KEY, other TEXT);",
			want: "the database is marked dirty at migration 1, and its tables match none of the migrations 1 to 5 or a database with no migration applied, " +
				"so strazad did not start. " + restore,
			version: 1, dirty: true, tables: []string{"schema_migrations", "step_1"},
		},
		{
			name:   "the first migration marked, with a probe that cannot be built",
			ups:    []string{"CREATE INDEX step_1_on_theirs ON someone_else (id);"},
			before: "CREATE TABLE someone_else (id INTEGER PRIMARY KEY); CREATE INDEX step_1_on_theirs ON someone_else (id);", mark: 1,
			want:    "the database is marked dirty at migration 1, and strazad could not build the tables of migration 1 to compare with it (",
			version: 1, dirty: true, tables: []string{"schema_migrations", "someone_else"},
		},
		{
			name: "a mark above the migrations of this strazad, at start", at: 5, mark: 9,
			want:    "the database is marked dirty at migration 9, and this strazad has no migration 9, so strazad cannot tell where the database stands and did not start. " + restore,
			version: 9, dirty: true, tables: atFive,
		},
		{
			name: "a mark above the migrations of this strazad, on the migrate command", at: 5, mark: 9, run: toVersion(3),
			answer: 9, want: "the database is marked dirty at migration 9, and this strazad has no migration 9, so strazad cannot tell where the database stands and nothing changed. " + restore,
			version: 9, dirty: true, tables: atFive,
		},
		{
			name: "tables that fit two migrations, at start", at: 3, mark: 4,
			want: "the database is marked dirty at migration 4, and its tables fit migrations 3 and 4 alike, because the step between them changes only rows, " +
				"so strazad cannot tell where the database stands and did not start. " + restore,
			version: 4, dirty: true, tables: atTwo,
		},
		{
			name: "tables that fit two migrations, on the migrate command", at: 4, mark: 4, run: toVersion(5),
			answer: 4, want: "the database is marked dirty at migration 4, and its tables fit migrations 3 and 4 alike, because the step between them changes only rows, " +
				"so strazad cannot tell where the database stands and nothing changed. " + restore,
			version: 4, dirty: true, tables: atTwo,
		},
		{
			name: "a mark a down step left", at: 2, mark: 1,
			logs: []string{
				"WARN an earlier strazad left the database marked dirty at migration 1. Its tables match migration 2, so strazad set the database to migration 2 and went on",
				"INFO applying migration 3 of 5", "INFO applying migration 4 of 5", "INFO applying migration 5 of 5",
			},
			version: 5, tables: atFive,
		},
		{
			name: "a mark a down step left, on the migrate command", at: 2, mark: 1, run: toVersion(1), answer: 1,
			logs: []string{
				"WARN an earlier strazad left the database marked dirty at migration 1. Its tables match migration 2, so strazad set the database to migration 2 and went on",
				"INFO undoing migration 2",
			},
			version: 1, tables: []string{"schema_migrations", "step_1"},
		},
		{
			name: "a mark far below its tables", at: 5, mark: 1,
			logs: []string{
				"WARN an earlier strazad left the database marked dirty at migration 1. Its tables match migration 5, so strazad set the database to migration 5 and went on",
			},
			version: 5, tables: atFive,
		},
		{
			name: "a mark far below tables that fit two migrations", at: 3, mark: 1,
			want: "the database is marked dirty at migration 1, and its tables fit migrations 3 and 4 alike, because the step between them changes only rows, " +
				"so strazad cannot tell where the database stands and did not start. " + restore,
			version: 1, dirty: true, tables: atTwo,
		},
		{
			name:   "a probe that cannot be built, at start",
			ups:    []string{goodStep(1), "CREATE INDEX step_2_on_theirs ON someone_else (id);"},
			before: "CREATE TABLE someone_else (id INTEGER PRIMARY KEY);", at: 2, mark: 2,
			want:    "the database is marked dirty at migration 2, and strazad could not build the tables of the migrations 1 to 2 to compare with it (",
			version: 2, dirty: true, tables: []string{"schema_migrations", "someone_else", "step_1"},
		},
		{
			name:   "a probe that cannot be built, on the migrate command",
			ups:    []string{goodStep(1), "CREATE INDEX step_2_on_theirs ON someone_else (id);"},
			before: "CREATE TABLE someone_else (id INTEGER PRIMARY KEY);", at: 2, mark: 2, run: toVersion(1),
			answer: 2, want: "), so nothing changed. Restore the backup taken before the upgrade, or fix what the error names and run the command again",
			version: 2, dirty: true, tables: []string{"schema_migrations", "someone_else", "step_1"},
		},
		{
			name: "a probe schema that is there already", at: 2, mark: 2, pgOnly: true,
			before:  "CREATE SCHEMA " + probeSchema + ";",
			want:    "), so strazad did not start. Restore the backup taken before the upgrade, or fix what the error names and start strazad again",
			version: 2, dirty: true, tables: atTwo,
		},
		{
			name: "MigrateTo sets the mark back before its move", at: 1, mark: 2, run: toVersion(2), answer: 2,
			logs: []string{
				"WARN an earlier strazad left the database marked dirty at migration 2. Its tables match migration 1, so strazad set the database back to migration 1 and went on",
				"INFO applying migration 2 of 2",
			},
			version: 2, tables: atTwo,
		},
		{
			name: "MigrateTo clears the mark at the migration it was asked for", at: 2, mark: 2, run: toVersion(2), answer: 2,
			logs: []string{
				"WARN an earlier strazad left the database marked dirty at migration 2. Its tables match migration 2, so strazad cleared the mark and went on",
			},
			version: 2, tables: atTwo,
		},
		{
			name: "SchemaCurrent leaves the mark", at: 5, mark: 5,
			run: func(sq *sqlStore) (uint, error) { return 0, sq.SchemaCurrent(context.Background()) },
			want: "the database is marked dirty at migration 5, so nothing changed. " +
				"One start of strazad serve with these settings clears the mark when the tables show where the database stands. Then run the command again",
			version: 5, dirty: true, tables: atFive,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, d dialect) {
				if tc.pgOnly && d != dialectPostgres {
					t.Skip("a Postgres picture only")
				}
				sq := emptyStore(t, d)
				if tc.behind {
					sq = storeBehindAMissingSchema(t)
				}
				ups, downs := tc.ups, map[int]string(nil)
				if ups == nil {
					ups, downs = defaultUps, defaultDowns
				}
				if tc.before != "" {
					if _, err := sq.db.ExecContext(ctx, tc.before); err != nil {
						t.Fatal(err)
					}
					if d == dialectPostgres && strings.Contains(tc.before, probeSchema) {
						t.Cleanup(func() { _, _ = sq.db.ExecContext(ctx, "DROP SCHEMA IF EXISTS "+probeSchema) })
					}
				}
				if tc.at > 0 {
					sq.migrations = stepsFS(sq.migrationsDir, downs, ups[:tc.at]...)
					if err := sq.Migrate(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if tc.prepare != "" {
					if _, err := sq.db.ExecContext(ctx, tc.prepare); err != nil {
						t.Fatal(err)
					}
				}
				markDirty(t, sq, tc.mark)
				sq.migrations = stepsFS(sq.migrationsDir, downs, ups...)
				h := &logLines{}
				SetLogger(sq, slog.New(h))
				run := tc.run
				if run == nil {
					run = func(sq *sqlStore) (uint, error) { return 0, sq.Migrate(ctx) }
				}
				answer, err := run(sq)
				switch {
				case tc.want == "" && err != nil:
					t.Fatalf("the run = %v, want nil", err)
				case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
					t.Fatalf("the run = %v, want %q", err, tc.want)
				}
				if answer != tc.answer {
					t.Errorf("the run answered %d, want %d", answer, tc.answer)
				}
				if got := h.got(); !slices.Equal(got, tc.logs) {
					t.Errorf("logged %q, want %q", got, tc.logs)
				}
				if v, dirty, ok := versionRow(t, sq); v != tc.version || dirty != tc.dirty || ok != (tc.version != 0) {
					t.Errorf("the row is %d dirty=%v present=%v, want %d dirty=%v", v, dirty, ok, tc.version, tc.dirty)
				}
				if got := tables(t, sq); !slices.Equal(got, tc.tables) {
					t.Errorf("the database holds the tables %q, want %q", got, tc.tables)
				}
				if !strings.Contains(tc.before, probeSchema) {
					noProbeLeft(t, sq)
				}
			})
		})
	}
}

// storeBehindAMissingSchema opens an empty Postgres store whose search path
// names a schema that does not exist before the store's own, so the store's
// schema is not first on it.
func storeBehindAMissingSchema(t *testing.T) *sqlStore {
	t.Helper()
	dsn, schema := freshPostgresSchema(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", "straza_no_such_schema,"+schema)
	u.RawQuery = q.Encode()
	s, err := Open(config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: u.String()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s.(*sqlStore)
}
