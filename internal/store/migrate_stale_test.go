package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/strazahq/straza/internal/config"
)

// twoStores opens two stores of dialect d on one empty database.
func twoStores(t *testing.T, d dialect) (*sqlStore, *sqlStore) {
	t.Helper()
	cfg := config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(t.TempDir(), "two.db")}}
	if d == dialectPostgres {
		dsn, _ := freshPostgresSchema(t)
		cfg = config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: dsn}}
	}
	var out []*sqlStore
	for range 2 {
		s, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		out = append(out, s.(*sqlStore))
	}
	return out[0], out[1]
}

// TestStepRefusesAVersionItDidNotRead pins on both dialects that a step,
// and the write that settles a mark, find the version row inside their own
// transaction as the run read it, or roll back and say that another
// strazad works on the database. A second store moves the row between the
// run's read and its write: on SQLite with its own MigrateTo, which no lock
// holds apart from the run, and on Postgres with a write that takes no
// advisory lock.
func TestStepRefusesAVersionItDidNotRead(t *testing.T) {
	ctx := context.Background()
	moved := func(what string) string {
		return "the database moved to another migration while this run worked, so " + what + " was rolled back, and nothing is half done. " +
			"Another strazad or another strazad migrate works on this database. Stop it, then start strazad or run the command again"
	}
	write := func(q string) func(t *testing.T, other *sqlStore) {
		return func(t *testing.T, other *sqlStore) {
			t.Helper()
			if _, err := other.db.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name string
		// mark has the run read a mark at 2 and settle it, else it applies
		// step 3 from the 2 it read. move is what the other store does.
		mark bool
		move func(t *testing.T, other *sqlStore)
		want string
		// version is the row afterwards, 0 for none, and dirty its mark.
		version int64
		dirty   bool
		tables  []string
	}{
		{
			name: "another store moved the database down",
			move: func(t *testing.T, other *sqlStore) {
				t.Helper()
				if other.d == dialectPostgres {
					write("DROP TABLE step_2; UPDATE schema_migrations SET version = 1")(t, other)
					return
				}
				if v, err := other.MigrateTo(ctx, 1); err != nil || v != 1 {
					t.Fatalf("the other store's MigrateTo(1) = %d, %v", v, err)
				}
			},
			want: moved("migration 3"), version: 1, tables: []string{"schema_migrations", "step_1"},
		},
		{
			name: "another process moved the database up", move: write("CREATE TABLE step_3 (id INTEGER PRIMARY KEY); UPDATE schema_migrations SET version = 3"),
			want: moved("migration 3"), version: 3, tables: []string{"schema_migrations", "step_1", "step_2", "step_3"},
		},
		{
			name: "another process marked the row dirty", move: write("UPDATE schema_migrations SET dirty = true"),
			want: moved("migration 3"), version: 2, dirty: true, tables: []string{"schema_migrations", "step_1", "step_2"},
		},
		{
			name: "another process removed the row", move: write("DELETE FROM schema_migrations"),
			want: moved("migration 3"), tables: []string{"schema_migrations", "step_1", "step_2"},
		},
		{
			name:    "nothing moved",
			version: 3, tables: []string{"schema_migrations", "step_1", "step_2", "step_3"},
		},
		{
			name: "a mark that another process cleared", mark: true, move: write("UPDATE schema_migrations SET dirty = false"),
			want: moved("the settling of the mark at migration 2"), version: 2, tables: []string{"schema_migrations", "step_1", "step_2"},
		},
		{
			name: "a mark that another process moved", mark: true, move: write("UPDATE schema_migrations SET version = 1"),
			want: moved("the settling of the mark at migration 2"), version: 1, dirty: true, tables: []string{"schema_migrations", "step_1", "step_2"},
		},
		{
			name: "a mark that nothing moved", mark: true,
			version: 2, tables: []string{"schema_migrations", "step_1", "step_2"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, d dialect) {
				run, other := twoStores(t, d)
				run.migrations = stepsFS(run.migrationsDir, nil, goodStep(1), goodStep(2))
				if err := run.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				if tc.mark {
					markDirty(t, run, 2)
				}
				for _, sq := range []*sqlStore{run, other} {
					sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2), goodStep(3))
				}
				steps, err := run.steps()
				if err != nil {
					t.Fatal(err)
				}
				r, err := run.beginMigration(ctx, steps)
				if err != nil {
					t.Fatal(err)
				}
				st, err := run.readVersion(ctx, r.conn, r.schema)
				if err != nil {
					t.Fatal(r.end(ctx, err))
				}
				if tc.move != nil {
					tc.move(t, other)
				}
				if tc.mark {
					_, err = r.settle(ctx, st, true)
				} else {
					_, err = r.up(ctx, st, 3)
				}
				err = r.end(ctx, err)
				switch {
				case tc.want == "" && err != nil:
					t.Fatalf("the run = %v, want nil", err)
				case tc.want != "" && (err == nil || err.Error() != tc.want):
					t.Fatalf("the run = %v, want %q", err, tc.want)
				}
				if v, dirty, ok := versionRow(t, other); v != tc.version || dirty != tc.dirty || ok != (tc.version != 0) {
					t.Errorf("the row is %d dirty=%v present=%v, want %d dirty=%v", v, dirty, ok, tc.version, tc.dirty)
				}
				if got := tables(t, other); !slices.Equal(got, tc.tables) {
					t.Errorf("the database holds the tables %q, want %q", got, tc.tables)
				}
				for _, sq := range []*sqlStore{run, other} {
					if n := sq.db.Stats().InUse; n != 0 {
						t.Errorf("a store holds %d connections after the run, want 0", n)
					}
				}
				noProbeLeft(t, other)
			})
		})
	}
}
