package store

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

// TestReleaseStoresSettleAMark puts a dirty mark on the store each public
// release wrote, as that release's own engine left one when it was killed,
// and runs the head's Migrate. A mark at the release's newest migration sits
// on tables that already hold it, a mark at the migration after it sits on
// tables that do not, and a mark at the migration before it sits on tables
// whose down step did not run, so every way of settling is tried on tables
// an older binary made. Migration 47 changes only rows, so the tables of
// 2.3.0, which ends at 47, fit 46 and 47 alike, and a mark at either is
// refused. This binary has no migration 36, so a mark there on 1.1.2 is
// refused too, and so is a mark past the head on the store of a release
// that ends at the head.
func TestReleaseStoresSettleAMark(t *testing.T) {
	head := headMigration(t)
	refused := map[[2]int64]string{
		{47, 47}: "changes only rows",
		{47, 46}: "changes only rows",
		{37, 36}: "this strazad has no migration 36",
	}
	for _, rs := range releaseStores {
		cases := []struct {
			name string
			mark int64
			line string
		}{
			{"mark at its newest migration", rs.migration, "so strazad cleared the mark and went on"},
			{"mark at the migration after it", rs.migration + 1, fmt.Sprintf("so strazad set the database back to migration %d and went on", rs.migration)},
			{"mark at the migration before it", rs.migration - 1, fmt.Sprintf("so strazad set the database to migration %d and went on", rs.migration)},
		}
		dir := filepath.Join("testdata", "releases", rs.release)
		m := readReleaseManifest(t, dir)
		for _, dialect := range []string{"sqlite", "postgres"} {
			raw := readGzip(t, filepath.Join(dir, m.Stores[dialect].File))
			for _, c := range cases {
				t.Run(rs.release+"/"+dialect+"/"+c.name, func(t *testing.T) {
					s := restoreReleaseStore(t, dialect, rs.release, raw)
					if _, err := s.db.Exec(s.q(`UPDATE schema_migrations SET version = $1, dirty = $2`), c.mark, true); err != nil {
						t.Fatalf("set the mark: %v", err)
					}
					var log bytes.Buffer
					SetLogger(s, slog.New(slog.NewTextHandler(&log, nil)))
					err := s.Migrate(context.Background())
					want, ok := refused[[2]int64{rs.migration, c.mark}]
					if c.mark > head {
						want, ok = fmt.Sprintf("this strazad has no migration %d", c.mark), true
					}
					if ok {
						if err == nil || !strings.Contains(err.Error(), want) {
							t.Fatalf("Migrate with a mark at migration %d answered %v, want a refusal that says %q", c.mark, err, want)
						}
						return
					}
					if err != nil {
						t.Fatalf("Migrate with a mark at migration %d: %v", c.mark, err)
					}
					if v, dirty := releaseStoreVersion(t, s); v != head || dirty {
						t.Fatalf("after Migrate the store is at migration %d, dirty %v, want %d and clean", v, dirty, head)
					}
					if !strings.Contains(log.String(), c.line) {
						t.Errorf("the log does not say %q:\n%s", c.line, log.String())
					}
				})
			}
		}
	}
}
