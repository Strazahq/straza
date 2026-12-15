package store

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The child drain is told it is the child, and how many rows of what size
// to drain, by these variables.
const (
	tempChildEnv     = "STRAZA_TEST_SQLITE_TEMP_CHILD"
	tempChildRowsEnv = "STRAZA_TEST_SQLITE_TEMP_ROWS"
	tempChildSizeEnv = "STRAZA_TEST_SQLITE_TEMP_SIZE"
)

// TestSQLiteDrainWithoutHostTemp pins that the outbox drain needs no temp
// folder of the host. Each drain runs in a child of this test binary under
// sandbox-exec, with TMPDIR and SQLITE_TMPDIR on a missing path and every
// folder sqlite falls back to closed for writing, as on the image, which
// has no /tmp. The drain marks its batch published in one statement inside
// its transaction, and sqlite keeps that statement's journal in memory up
// to 64 KiB, about 16 pages: 28 rows of 10 KB stay inside, 29 spill, and
// at 1 KB 43 spill. A spilled journal needs a temp file, and without a
// folder for it the drain fails with disk I/O error (6410), which is
// SQLITE_IOERR_GETTEMPPATH.
func TestSQLiteDrainWithoutHostTemp(t *testing.T) {
	if os.Getenv(tempChildEnv) == "1" {
		drainWithoutHostTemp(t)
		return
	}
	sbx, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skip("sandbox-exec is missing, and it is what takes the host temp folders away")
	}
	if out, err := exec.Command(sbx, "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput(); err != nil {
		t.Skipf("sandbox-exec cannot apply a profile here: %v %s", err, out)
	}
	cases := []struct {
		name       string
		rows, size int
	}{
		{name: "20 rows of 10 KB stay inside the journal in memory", rows: 20, size: 10_000},
		{name: "40 rows of 10 KB spill the journal", rows: 40, size: 10_000},
		{name: "a full batch of 128 rows of 1 KB spills the journal", rows: 128, size: 1_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The profile names real paths, and t.TempDir can sit behind
			// the /var symlink.
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(base, "data")
			cwd := filepath.Join(base, "cwd")
			for _, d := range []string{data, cwd} {
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(data, "straza.db")
			seedSQLite(t, path)
			// The last rule that matches wins, so the data folder stays
			// writable even when t.TempDir lies under /private/tmp.
			writable := fmt.Sprintf("(subpath %q)", data)
			args := []string{os.Args[0], "-test.run=^TestSQLiteDrainWithoutHostTemp$", "-test.count=1"}
			// A binary built for coverage writes its data as it exits, into
			// the folder -test.gocoverdir names or else into a new folder
			// under TMPDIR, which is missing in the child. So the child gets
			// the coverage folder go test gave this run, which sqlite never
			// looks in, and its coverage counts too.
			if cover := flag.Lookup("test.gocoverdir").Value.String(); cover != "" {
				resolved, err := filepath.EvalSymlinks(cover)
				if err != nil {
					t.Fatal(err)
				}
				writable += fmt.Sprintf(" (subpath %q)", resolved)
				args = append(args, "-test.gocoverdir="+cover)
			}
			profile := fmt.Sprintf(`(version 1)(allow default)`+
				`(deny file-write* (subpath "/private/tmp") (subpath "/private/var/tmp") (subpath %q))`+
				`(allow file-write* %s)`, cwd, writable)
			cmd := exec.Command(sbx, append([]string{"-p", profile}, args...)...)
			missing := filepath.Join(base, "missing")
			cmd.Env = append(os.Environ(),
				tempChildEnv+"=1",
				tempChildRowsEnv+"="+strconv.Itoa(c.rows),
				tempChildSizeEnv+"="+strconv.Itoa(c.size),
				"TMPDIR="+missing,
				"SQLITE_TMPDIR="+missing)
			cmd.Dir = cwd
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("drain without a host temp folder: %v\n%s", err, out)
			}
		})
	}
}

// drainWithoutHostTemp is the child. It runs in the cwd folder beside the
// data folder. It first proves that none of the folders sqlite looks in for
// a temp file is usable, then inserts its rows and drains them in one batch
// of 128, the relay's batch.
func drainWithoutHostTemp(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(wd), "data", "straza.db")
	for _, dir := range []string{os.Getenv("SQLITE_TMPDIR"), os.Getenv("TMPDIR"), "/var/tmp", "/usr/tmp", "/tmp", "."} {
		if unix.Access(dir, unix.W_OK|unix.X_OK) == nil {
			t.Fatalf("%s is usable for temp files, so this drain proves nothing", dir)
		}
	}
	rows, err := strconv.Atoi(os.Getenv(tempChildRowsEnv))
	if err != nil {
		t.Fatal(err)
	}
	size, err := strconv.Atoi(os.Getenv(tempChildSizeEnv))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := openSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for i := range rows {
		ce := `{"id":"` + strconv.Itoa(i) + `","pad":"` + strings.Repeat("x", size) + `"}`
		if _, err := s.Outbox().Insert(ctx, OutboxEvent{Subject: "straza.audit.tool", CE: ce}); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	seen := 0
	n, aside, err := s.Outbox().DrainClaimed(ctx, false, 128, func(OutboxEvent) error {
		seen++
		return nil
	})
	if err != nil || n != rows || seen != rows || len(aside) != 0 {
		t.Fatalf("drain = (%d, %d set aside, %v) after %d publishes, want all %d rows published", n, len(aside), err, seen, rows)
	}
	if left, err := s.Outbox().CountUnpublished(ctx, rows+1); err != nil || left != 0 {
		t.Fatalf("unpublished after the drain = (%d, %v), want 0", left, err)
	}
}
