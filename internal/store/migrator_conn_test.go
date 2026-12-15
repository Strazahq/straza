package store

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// TestMigrationsHoldNoConnection pins, with the pool's statistics, that a
// run of the migrations gives its connection back however it ends, ten times
// over, on both dialects. golang-migrate's Postgres driver kept one for the
// life of the store, and the SQLite store has one connection only, so a run
// that kept it would stop every query after it. On Postgres the run's
// advisory lock is free afterwards as well.
func TestMigrationsHoldNoConnection(t *testing.T) {
	ctx := context.Background()
	stopped, stop := context.WithCancel(ctx)
	stop()
	cases := []struct {
		name string
		// run starts with the database at migration 2 of 3.
		run func(t *testing.T, sq *sqlStore)
	}{
		{"Migrate to the newest migration", func(t *testing.T, sq *sqlStore) {
			if err := sq.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"MigrateTo up", func(t *testing.T, sq *sqlStore) {
			if _, err := sq.MigrateTo(ctx, 3); err != nil {
				t.Fatal(err)
			}
		}},
		{"MigrateTo down", func(t *testing.T, sq *sqlStore) {
			if _, err := sq.MigrateTo(ctx, 1); err != nil {
				t.Fatal(err)
			}
		}},
		{"MigrateTo to where the database is", func(t *testing.T, sq *sqlStore) {
			if _, err := sq.MigrateTo(ctx, 2); !errors.Is(err, ErrSchemaUnchanged) {
				t.Fatalf("MigrateTo(2) = %v, want ErrSchemaUnchanged", err)
			}
		}},
		{"SchemaCurrent", func(t *testing.T, sq *sqlStore) {
			if err := sq.SchemaCurrent(ctx); err == nil {
				t.Fatal("SchemaCurrent found migration 2 of 3 current")
			}
		}},
		{"a mark the tables settle", func(t *testing.T, sq *sqlStore) {
			setSchemaRow(t, sq, "dirty", true)
			if err := sq.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"a mark the tables cannot settle", func(t *testing.T, sq *sqlStore) {
			setSchemaRow(t, sq, "dirty", true)
			if _, err := sq.db.ExecContext(ctx, "ALTER TABLE step_1 ADD COLUMN extra TEXT"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := sq.db.ExecContext(ctx, "ALTER TABLE step_1 DROP COLUMN extra"); err != nil {
					t.Fatal(err)
				}
				setSchemaRow(t, sq, "dirty", false)
			}()
			if sq.Migrate(ctx) == nil {
				t.Fatal("Migrate started on a mark its tables cannot settle")
			}
		}},
		{"a step that fails", func(t *testing.T, sq *sqlStore) {
			sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2), "INSERT INTO no_such_table (id) VALUES (1);")
			if sq.Migrate(ctx) == nil {
				t.Fatal("Migrate ran a step that fails")
			}
		}},
		{"a stop before the run", func(t *testing.T, sq *sqlStore) {
			if sq.Migrate(stopped) == nil {
				t.Fatal("Migrate ran after a stop")
			}
		}},
	}
	forEachEmptyStore(t, func(t *testing.T, sq *sqlStore) {
		var key int64
		if sq.d == dialectPostgres {
			var database, schema string
			if err := sq.db.QueryRowContext(ctx, `SELECT current_database(), current_schema()`).Scan(&database, &schema); err != nil {
				t.Fatal(err)
			}
			key = advisoryLockID(database, schema, "schema_migrations")
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				for range 10 {
					sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2), goodStep(3))
					if err := sq.Migrate(ctx); err != nil {
						t.Fatal(err)
					}
					if _, err := sq.MigrateTo(ctx, 2); err != nil {
						t.Fatal(err)
					}
					tc.run(t, sq)
				}
				if got := sq.db.Stats().InUse; got != 0 {
					t.Errorf("after ten runs the pool has %d connections in use, want 0", got)
				}
				if sq.d == dialectPostgres && lockHeld(t, sq.db, key) {
					t.Error("the advisory lock is held after the runs")
				}
			})
		}
	})
}

// TestConcurrentMigrateOnOneStore pins that two Migrate calls at once on one
// store both succeed, and a schema read beside them, because the store lets
// one migration run at a time.
func TestConcurrentMigrateOnOneStore(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		var (
			mu     sync.Mutex
			failed int
			first  error
		)
		note := func(err error) {
			mu.Lock()
			defer mu.Unlock()
			failed++
			if first == nil {
				first = err
			}
		}
		for range 3 {
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := s.(interface{ SchemaCurrent(context.Context) error }).SchemaCurrent(ctx); err != nil {
					note(err)
				}
			}()
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := s.Migrate(ctx); err != nil {
						note(err)
					}
				}()
			}
			wg.Wait()
		}
		if failed > 0 {
			t.Fatalf("%d of 6 concurrent Migrate calls and 3 schema reads failed, first: %v", failed, first)
		}
	})
}
