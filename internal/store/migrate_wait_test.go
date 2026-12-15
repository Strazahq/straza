package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
)

// TestStepWaitsForAnotherWriter pins on SQLite that a step, and the write
// that settles a mark, wait for another connection's write transaction, up to
// the busy timeout: the step takes the write lock before it reads. A writer
// that only holds the database lets the step land after it. A writer that
// moves the version while the step waits ends the run with the sentence of a
// moved database, not with a busy error.
func TestStepWaitsForAnotherWriter(t *testing.T) {
	ctx := context.Background()
	const moved = "the database moved to another migration while this run worked, so %s was rolled back, and nothing is half done. " +
		"Another strazad or another strazad migrate works on this database. Stop it, then start strazad or run the command again"
	cases := []struct {
		name string
		// at is the step the database is at, mark marks it dirty there,
		// and run is what the store runs while the writer holds on.
		at   int
		mark bool
		run  func(sq *sqlStore) error
		// writes is what the writer commits, "" for a writer that only
		// holds the database and rolls back.
		writes string
		// waitFor is the log line after which the run waits, "" when the
		// run logs none before its write.
		waitFor string
		want    string
		version int64
		dirty   bool
	}{
		{
			name: "Migrate applies a step", at: 1,
			run:     func(sq *sqlStore) error { return sq.Migrate(ctx) },
			waitFor: "INFO applying migration 2 of 3", version: 3,
		},
		{
			name: "MigrateTo applies a step", at: 1,
			run:     func(sq *sqlStore) error { _, err := sq.MigrateTo(ctx, 2); return err },
			waitFor: "INFO applying migration 2 of 2", version: 2,
		},
		{
			name: "MigrateTo undoes a step", at: 2,
			run:     func(sq *sqlStore) error { _, err := sq.MigrateTo(ctx, 1); return err },
			waitFor: "INFO undoing migration 2", version: 1,
		},
		{
			name: "Migrate settles a mark", at: 3, mark: true,
			run:     func(sq *sqlStore) error { return sq.Migrate(ctx) },
			version: 3,
		},
		{
			name: "Migrate meets a writer that moves the version", at: 1,
			run:     func(sq *sqlStore) error { return sq.Migrate(ctx) },
			writes:  "UPDATE schema_migrations SET dirty = 1",
			waitFor: "INFO applying migration 2 of 3",
			want:    "migration 2", version: 1, dirty: true,
		},
		{
			name: "MigrateTo meets a writer that moves the version", at: 2,
			run:     func(sq *sqlStore) error { _, err := sq.MigrateTo(ctx, 1); return err },
			writes:  "UPDATE schema_migrations SET version = 3",
			waitFor: "INFO undoing migration 2",
			want:    "the undo of migration 2", version: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wait.db")
			s, err := Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: path}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			sq := s.(*sqlStore)
			ups := []string{goodStep(1), goodStep(2), goodStep(3)}
			sq.migrations = stepsFS(sq.migrationsDir, nil, ups[:tc.at]...)
			if err := sq.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.mark {
				markDirty(t, sq, int64(tc.at))
			}
			sq.migrations = stepsFS(sq.migrationsDir, nil, ups...)

			// The writer is another connection to the file, as a running
			// break-glass or reseal is, inside a write transaction.
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			writer, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Close() })
			if _, err := writer.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
			if tc.writes != "" {
				if _, err := writer.ExecContext(ctx, tc.writes); err != nil {
					t.Fatal(err)
				}
			}
			h := &logLines{}
			SetLogger(sq, slog.New(h))
			done := make(chan error, 1)
			go func() { done <- tc.run(sq) }()
			if tc.waitFor != "" {
				h.waitFor(t, tc.waitFor)
			}
			select {
			case err := <-done:
				t.Fatalf("the run ended while the writer held the database: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			end := "ROLLBACK"
			if tc.writes != "" {
				end = "COMMIT"
			}
			if _, err := writer.ExecContext(ctx, end); err != nil {
				t.Fatal(err)
			}
			err = <-done
			want := ""
			if tc.want != "" {
				want = fmt.Sprintf(moved, tc.want)
			}
			switch {
			case want == "" && err != nil:
				t.Fatalf("the run after the writer = %v, want nil", err)
			case want != "" && (err == nil || err.Error() != want):
				t.Fatalf("the run after the writer = %v, want %q", err, want)
			}
			if v, dirty, _ := versionRow(t, sq); v != tc.version || dirty != tc.dirty {
				t.Errorf("the row is %d dirty=%v, want %d dirty=%v", v, dirty, tc.version, tc.dirty)
			}
		})
	}
}
