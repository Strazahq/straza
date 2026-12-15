package store

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
)

// waitSentence is the Info line of a migrator that finds the lock taken.
const waitSentence = "INFO another strazad is migrating this database, so this one waits for it"

// postgresLockStores opens n stores on one new schema of the test database,
// each with the steps in ups, and answers them with a session of the test's
// own on a pool of its own and the schema's advisory lock key.
func postgresLockStores(t *testing.T, n int, ups ...string) ([]*sqlStore, *sql.Conn, int64) {
	t.Helper()
	dsn, schema := freshPostgresSchema(t)
	var stores []*sqlStore
	for range n {
		s, err := Open(config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: dsn}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		sq := s.(*sqlStore)
		sq.migrations = stepsFS(sq.migrationsDir, nil, ups...)
		stores = append(stores, sq)
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var database string
	if err := conn.QueryRowContext(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	return stores, conn, advisoryLockID(database, schema, "schema_migrations")
}

// lockHeld reports whether any session holds the advisory lock key.
func lockHeld(t *testing.T, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, key int64) bool {
	t.Helper()
	var n int
	if err := q.QueryRowContext(context.Background(),
		`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND classid::bigint = 0 AND objid::bigint = $1 AND objsubid = 1`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// TestSecondMigratorWaits pins the Postgres lock of a migration: Migrate
// and MigrateTo take the advisory lock that golang-migrate took, under the
// same key, before they read the version. A migrator that finds it taken
// logs that once at Info and waits, bounded by its context only, and a run
// that ends leaves the lock free and no connection taken.
func TestSecondMigratorWaits(t *testing.T) {
	ctx := context.Background()
	t.Run("a session of an older strazad holds the lock", func(t *testing.T) {
		for _, run := range []struct {
			name string
			fn   func(sq *sqlStore) error
		}{
			{"Migrate", func(sq *sqlStore) error { return sq.Migrate(ctx) }},
			{"MigrateTo", func(sq *sqlStore) error { _, err := sq.MigrateTo(ctx, 2); return err }},
		} {
			t.Run(run.name, func(t *testing.T) {
				stores, holder, key := postgresLockStores(t, 1, goodStep(1))
				sq := stores[0]
				if err := sq.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				sq.migrations = stepsFS(sq.migrationsDir, nil, goodStep(1), goodStep(2))
				if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
					t.Fatal(err)
				}
				h := &logLines{}
				SetLogger(sq, slog.New(h))
				done := make(chan error, 1)
				go func() { done <- run.fn(sq) }()
				h.waitFor(t, waitSentence)
				select {
				case err := <-done:
					t.Fatalf("%s returned %v while the lock was held", run.name, err)
				case <-time.After(300 * time.Millisecond):
				}
				if v, _ := schemaVersion(t, sq); v != 1 {
					t.Fatalf("the waiting %s moved the database to %d", run.name, v)
				}
				if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatalf("%s after the lock was freed: %v", run.name, err)
				}
				want := []string{waitSentence, "INFO applying migration 2 of 2"}
				if got := h.got(); !slices.Equal(got, want) {
					t.Errorf("logged %q, want %q", got, want)
				}
				if v, dirty := schemaVersion(t, sq); v != 2 || dirty {
					t.Errorf("the database is at %d dirty=%v, want 2 clean", v, dirty)
				}
				if lockHeld(t, holder, key) {
					t.Error("the lock is still held after the run")
				}
			})
		}
	})

	t.Run("two stores start together", func(t *testing.T) {
		// Step 2 of the first store waits for a gate the test holds, so the
		// second store starts while the first one migrates.
		gate := `SELECT pg_advisory_lock(7400001); SELECT pg_advisory_unlock(7400001); ` + goodStep(2)
		stores, holder, key := postgresLockStores(t, 2, goodStep(1), gate)
		first, second := stores[0], stores[1]
		if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock(7400001)`); err != nil {
			t.Fatal(err)
		}
		firstLog, secondLog := &logLines{}, &logLines{}
		SetLogger(first, slog.New(firstLog))
		SetLogger(second, slog.New(secondLog))
		firstDone := make(chan error, 1)
		go func() { firstDone <- first.Migrate(ctx) }()
		firstLog.waitFor(t, "INFO applying migration 2 of 2")
		secondDone := make(chan error, 1)
		go func() { secondDone <- second.Migrate(ctx) }()
		secondLog.waitFor(t, waitSentence)
		if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_unlock(7400001)`); err != nil {
			t.Fatal(err)
		}
		if err := <-firstDone; err != nil {
			t.Errorf("the first store: %v", err)
		}
		if err := <-secondDone; err != nil {
			t.Errorf("the second store: %v", err)
		}
		if got, want := firstLog.got(), []string{"INFO applying migration 1 of 2", "INFO applying migration 2 of 2"}; !slices.Equal(got, want) {
			t.Errorf("the first store logged %q, want %q", got, want)
		}
		if got, want := secondLog.got(), []string{waitSentence}; !slices.Equal(got, want) {
			t.Errorf("the second store logged %q, want %q", got, want)
		}
		if v, dirty := schemaVersion(t, first); v != 2 || dirty {
			t.Errorf("the database is at %d dirty=%v, want 2 clean", v, dirty)
		}
		for i, sq := range stores {
			if n := sq.db.Stats().InUse; n != 0 {
				t.Errorf("store %d holds %d connections after its run, want 0", i+1, n)
			}
		}
		if lockHeld(t, holder, key) {
			t.Error("the lock is still held after both runs")
		}
	})

	t.Run("a stop while it waits", func(t *testing.T) {
		stores, holder, key := postgresLockStores(t, 1, goodStep(1))
		sq := stores[0]
		if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
			t.Fatal(err)
		}
		h := &logLines{}
		SetLogger(sq, slog.New(h))
		stop, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- sq.Migrate(stop) }()
		h.waitFor(t, waitSentence)
		cancel()
		const want = "strazad was asked to stop before it migrated the database, so nothing changed"
		if err := <-done; err == nil || err.Error() != want {
			t.Fatalf("Migrate = %v, want %q", err, want)
		}
		if got := tables(t, sq); len(got) != 0 {
			t.Errorf("the stopped run left the tables %q", got)
		}
		if n := sq.db.Stats().InUse; n != 0 {
			t.Errorf("the stopped run holds %d connections, want 0", n)
		}
		if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
			t.Fatal(err)
		}
		if lockHeld(t, holder, key) {
			t.Error("the stopped run holds the lock")
		}
	})
}
