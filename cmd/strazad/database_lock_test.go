package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// lockRun is what a row of the lock tests works with: the database a test
// made and its migration, its folder as written and with its links
// resolved, which the sentences name, and an empty folder elsewhere for
// links.
type lockRun struct {
	path, dir, resolved, other string
	head                       int
}

// folderListing answers the names in dir, sorted, so a test can tell
// whether a command created or removed anything there.
func folderListing(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

// holdDatabase takes the lock of the database at path as a running strazad
// serve holds it and keeps it until the test ends.
func holdDatabase(t *testing.T, path string) {
	t.Helper()
	_, release, err := store.LockDatabase(path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// linkTo makes name a symbolic link to target, which need not exist.
func linkTo(t *testing.T, target, name string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link on Windows needs a privilege the test does not assume")
	}
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// unixWording skips a row whose reason in parentheses is worded by Unix.
func unixWording(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the reason the row pins is worded by Unix")
	}
}

// newLockRun makes a migrated database and an empty folder elsewhere, and
// moves the test into an empty working directory, which answers it too.
func newLockRun(t *testing.T) (lockRun, string) {
	t.Helper()
	t.Setenv("GOMEMLIMIT", "off")
	path, head := migratedStore(t)
	dir := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	t.Chdir(cwd)
	return lockRun{path: path, dir: dir, resolved: resolved, other: t.TempDir(), head: head}, cwd
}

// TestDatabaseLockRefuses pins the refusals of serve and migrate on a
// SQLite database another strazad holds, a serve or a migrate that found no
// lock file, under any spelling of its path, or whose lock file the
// operating system will not open or this user may not read, in the words for
// the data folder and for a database store.dsn names, and the migrate
// refusals of a --to that is not a number and of a database file the
// command may not open. Each says what failed, why and what to do, and
// leaves the folders, the database and the working directory as they were.
func TestDatabaseLockRefuses(t *testing.T) {
	serveHeldData := func(folder string) string {
		return "another strazad process is running on the data folder " + folder + ", so this one did not start. " +
			"Stop the other process, or give this one a data folder of its own with --data-dir"
	}
	serveHeld := func(database string) string {
		return "another strazad process is running on the database " + database + ", so this one did not start. " +
			"Stop the other process, or point this one at a database of its own with store.dsn"
	}
	migrateHeldData := func(folder string) string {
		return "strazad is running on the data folder " + folder + ", and this command moves the database only while strazad is stopped. " +
			"Stop strazad, then run the command again"
	}
	migrateHeld := func(database string) string {
		return "strazad is running on the database " + database + ", and this command moves the database only while strazad is stopped. " +
			"Stop strazad, then run the command again"
	}
	serveLock := func(folder, reason string) string {
		return "strazad cannot take the lock file straza.db.strazad.lock in the " + folder + " (" + reason + "), so it did not start. " +
			"Make sure that the user strazad runs as can create and write the file straza.db.strazad.lock in that folder and that the file system supports file locks, then start strazad again"
	}
	migrateLock := func(folder, reason string) string {
		return "strazad cannot take the lock file straza.db.strazad.lock in the " + folder + " (" + reason + "), so nothing changed. " +
			"Make sure that the user the command runs as can create and write the file straza.db.strazad.lock in that folder and that the file system supports file locks, then run the command again"
	}
	notANumber := func(value string) string {
		return "the value " + strconv.Quote(value) + " of --to is not a migration number, so nothing changed. " +
			"Give --to the number of the migration to move the database to. The upgrade notes of each strazad release name its newest migration"
	}
	serve := func(args ...string) []string { return append([]string{"serve", "--listen", "127.0.0.1:0"}, args...) }
	migrate := func(r lockRun, args ...string) []string {
		return append([]string{"migrate", "--to", strconv.Itoa(r.head - 1)}, args...)
	}
	held := func(t *testing.T, r lockRun) { holdDatabase(t, r.path) }
	// The spellings of one database a second process can be given.
	spelled := func(r lockRun) string {
		return r.dir + string(filepath.Separator) + "." + string(filepath.Separator) + "straza.db"
	}
	linkedFile := func(t *testing.T, r lockRun) {
		holdDatabase(t, r.path)
		linkTo(t, r.path, filepath.Join(r.other, "straza.db"))
	}
	linkedFolder := func(t *testing.T, r lockRun) {
		holdDatabase(t, r.path)
		linkTo(t, r.dir, filepath.Join(r.other, "linked"))
	}
	linkedNotYet := func(t *testing.T, r lockRun) {
		holdDatabase(t, filepath.Join(r.dir, "new.db"))
		linkTo(t, filepath.Join(r.dir, "new.db"), filepath.Join(r.other, "straza.db"))
	}
	unlockable := func(t *testing.T, r lockRun) {
		unixWording(t)
		if err := os.Mkdir(filepath.Join(r.dir, "straza.db"+store.DatabaseLockSuffix), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// migrating takes the lock as a running strazad migrate holds it, on a
	// database that had no lock file before.
	migrating := func(t *testing.T, r lockRun) {
		if _, err := os.Stat(r.path + store.DatabaseLockSuffix); !os.IsNotExist(err) {
			t.Fatalf("the database has a lock file before the first migrate: %v", err)
		}
		release, _, _, err := lockDatabase(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: r.path}}, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}
	unreadable := func(t *testing.T, r lockRun) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("the owner's mode bits bind only a user other than root on Unix")
		}
		_, release, err := store.LockDatabase(r.path, true)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if err := os.Chmod(r.path+store.DatabaseLockSuffix, 0); err != nil {
			t.Fatal(err)
		}
	}
	readable := func(r lockRun) { _ = os.Chmod(r.path+store.DatabaseLockSuffix, 0o644) }
	cases := []struct {
		name string
		// prepare readies the folders before their contents are listed.
		prepare func(t *testing.T, r lockRun)
		// undo puts back what prepare changed before the database is read.
		undo func(r lockRun)
		args func(r lockRun) []string
		want func(r lockRun) string
	}{
		{
			name: "serve on a data folder another strazad holds", prepare: held,
			args: func(r lockRun) []string { return serve("--data-dir", r.dir) },
			want: func(r lockRun) string { return serveHeldData(r.resolved) },
		},
		{
			name: "serve with only --store-dsn on a database another strazad holds", prepare: held,
			args: func(r lockRun) []string { return serve("--store-dsn", r.path) },
			want: func(r lockRun) string { return serveHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "a second serve with another --data-dir and the same --store-dsn",
			prepare: func(t *testing.T, r lockRun) {
				first := config.Config{DataDir: filepath.Join(r.other, "first"), Store: config.Store{Driver: config.DriverSQLite, DSN: r.path}}
				release, _, _, err := lockDatabase(first, true)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(release)
			},
			args: func(r lockRun) []string {
				return serve("--data-dir", filepath.Join(r.other, "second"), "--store-dsn", r.path)
			},
			want: func(r lockRun) string { return serveHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "serve on a held database under another spelling", prepare: held,
			args: func(r lockRun) []string { return serve("--store-dsn", spelled(r)) },
			want: func(r lockRun) string { return serveHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "serve on a link from another folder to a held database", prepare: linkedFile,
			args: func(r lockRun) []string { return serve("--store-dsn", filepath.Join(r.other, "straza.db")) },
			want: func(r lockRun) string { return serveHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "serve on a held database through a linked folder", prepare: linkedFolder,
			args: func(r lockRun) []string { return serve("--store-dsn", filepath.Join(r.other, "linked", "straza.db")) },
			want: func(r lockRun) string { return serveHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "serve on a link to a held database not made yet", prepare: linkedNotYet,
			args: func(r lockRun) []string { return serve("--store-dsn", filepath.Join(r.other, "straza.db")) },
			want: func(r lockRun) string { return serveHeld(filepath.Join(r.resolved, "new.db")) },
		},
		{
			name: "serve while a migrate works on a database that had no lock file", prepare: migrating,
			args: func(r lockRun) []string { return serve("--store-dsn", r.path) },
			want: func(r lockRun) string { return serveHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "a second migrate while a first works on a database that had no lock file", prepare: migrating,
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", r.path) },
			want: func(r lockRun) string { return migrateHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "serve on a lock file this user may not read", prepare: unreadable, undo: readable,
			args: func(r lockRun) []string { return serve("--store-dsn", r.path) },
			want: func(r lockRun) string { return serveLock("database folder "+r.resolved, "permission denied") },
		},
		{
			name: "migrate on a lock file this user may not read", prepare: unreadable, undo: readable,
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", r.path) },
			want: func(r lockRun) string { return migrateLock("database folder "+r.resolved, "permission denied") },
		},
		{
			name: "migrate on a data folder strazad serve holds", prepare: held,
			args: func(r lockRun) []string { return migrate(r, "--data-dir", r.dir) },
			want: func(r lockRun) string { return migrateHeldData(r.resolved) },
		},
		{
			name: "migrate with only --store-dsn on a database strazad serve holds", prepare: held,
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", r.path) },
			want: func(r lockRun) string { return migrateHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "migrate on a held database under another spelling", prepare: held,
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", spelled(r)) },
			want: func(r lockRun) string { return migrateHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "migrate on a link from another folder to a held database", prepare: linkedFile,
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", filepath.Join(r.other, "straza.db")) },
			want: func(r lockRun) string { return migrateHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "migrate on a held database through a linked folder", prepare: linkedFolder,
			args: func(r lockRun) []string {
				return migrate(r, "--store-dsn", filepath.Join(r.other, "linked", "straza.db"))
			},
			want: func(r lockRun) string { return migrateHeld(filepath.Join(r.resolved, "straza.db")) },
		},
		{
			name: "migrate on a link to a held database not made yet", prepare: linkedNotYet,
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", filepath.Join(r.other, "straza.db")) },
			want: func(lockRun) string {
				return "the store driver is sqlite, and no database file exists where the store settings point, so nothing changed. " +
					"Give the command the same --config, --profile, --data-dir and --store-dsn that strazad serve runs with"
			},
		},
		{
			name: "serve on a data folder whose lock it cannot take", prepare: unlockable,
			args: func(r lockRun) []string { return serve("--data-dir", r.dir) },
			want: func(r lockRun) string { return serveLock("data folder "+r.resolved, "is a directory") },
		},
		{
			name: "serve with --store-dsn on a database whose lock it cannot take", prepare: unlockable,
			args: func(r lockRun) []string { return serve("--store-dsn", r.path) },
			want: func(r lockRun) string { return serveLock("database folder "+r.resolved, "is a directory") },
		},
		{
			name: "serve on a data folder that is a file",
			prepare: func(t *testing.T, _ lockRun) {
				unixWording(t)
			},
			args: func(r lockRun) []string { return serve("--data-dir", r.path) },
			want: func(r lockRun) string {
				return serveLock("data folder "+filepath.Join(r.resolved, "straza.db"), "not a directory")
			},
		},
		{
			name: "migrate on a data folder whose lock it cannot take", prepare: unlockable,
			args: func(r lockRun) []string { return migrate(r, "--data-dir", r.dir) },
			want: func(r lockRun) string { return migrateLock("data folder "+r.resolved, "is a directory") },
		},
		{
			name: "migrate with --store-dsn on a database whose lock it cannot take", prepare: unlockable,
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", r.path) },
			want: func(r lockRun) string { return migrateLock("database folder "+r.resolved, "is a directory") },
		},
		{
			name: "a --to that is a word",
			args: func(r lockRun) []string { return []string{"migrate", "--to", "latest", "--data-dir", r.dir} },
			want: func(lockRun) string { return notANumber("latest") },
		},
		{
			name: "a --to below zero",
			args: func(r lockRun) []string { return []string{"migrate", "--to=-1", "--data-dir", r.dir} },
			want: func(lockRun) string { return notANumber("-1") },
		},
		{
			name: "an empty --to",
			args: func(r lockRun) []string { return []string{"migrate", "--to=", "--data-dir", r.dir} },
			want: func(lockRun) string { return notANumber("") },
		},
		{
			name: "a --to past the largest number",
			args: func(r lockRun) []string {
				return []string{"migrate", "--to", "18446744073709551616", "--data-dir", r.dir}
			},
			want: func(lockRun) string { return notANumber("18446744073709551616") },
		},
		{
			name: "migrate's other flag errors keep the root's wording",
			args: func(r lockRun) []string { return []string{"migrate", "--version", "--data-dir", r.dir} },
			want: func(lockRun) string { return "unknown flag: --version. Run `strazad version` to print the version" },
		},
		{
			name: "a database file this user may not open",
			prepare: func(t *testing.T, r lockRun) {
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("the owner's mode bits bind only a user other than root on Unix")
				}
				if err := os.Chmod(r.path, 0o200); err != nil {
					t.Fatal(err)
				}
			},
			undo: func(r lockRun) { _ = os.Chmod(r.path, 0o600) },
			args: func(r lockRun) []string { return migrate(r, "--data-dir", r.dir) },
			want: func(lockRun) string {
				return "the store driver is sqlite, and this user may not open the database file where the store settings point for reading and writing, so nothing changed. " +
					"Run the command as the user strazad serve runs as, or give this user read and write access to that file"
			},
		},
		{
			name: "a folder where the database file should be",
			args: func(r lockRun) []string { return migrate(r, "--store-dsn", r.dir, "--data-dir", r.dir) },
			want: func(lockRun) string {
				return "the store driver is sqlite, and the database file where the store settings point cannot be read (is a directory), so nothing changed. " +
					"Give the command the same --config, --profile, --data-dir and --store-dsn that strazad serve runs with"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, cwd := newLockRun(t)
			if tc.prepare != nil {
				tc.prepare(t, r)
			}
			before, beforeOther := folderListing(t, r.dir), folderListing(t, r.other)
			out, err := runStrazad(t, tc.args(r)...)
			if tc.undo != nil {
				tc.undo(r)
			}
			if err == nil {
				t.Fatalf("the command succeeded and printed %q, want a refusal", out)
			}
			if want := tc.want(r); err.Error() != want {
				t.Errorf("refusal\n %q\nwant\n %q", err, want)
			}
			if after := folderListing(t, r.dir); !slices.Equal(after, before) {
				t.Errorf("the database folder holds %q after the refusal, want %q", after, before)
			}
			if after := folderListing(t, r.other); !slices.Equal(after, beforeOther) {
				t.Errorf("the other folder holds %q after the refusal, want %q", after, beforeOther)
			}
			if left := folderListing(t, cwd); len(left) != 0 {
				t.Errorf("the command left %q in its working directory", left)
			}
			if got := schemaVersionAt(t, r.path); got != r.head {
				t.Errorf("the refused command moved the database to migration %d, want %d", got, r.head)
			}
		})
	}
}

// TestDatabaseLockOnlyWhereItBelongs pins where the lock file lies after a
// command and where none is made. serve and migrate both make it beside the
// database, 0644, and free it when they end, and both take a lock file this
// user may only read, as one that root made for strazad migrate is to the
// service user. A second database in the folder of a held one runs beside
// it, break-glass set-password works beside a strazad serve that holds the
// database, and serve and migrate on Postgres make no lock file and no
// folder. No command leaves anything in its working directory, such as a
// folder named data: the lock file lies beside the database only.
func TestDatabaseLockOnlyWhereItBelongs(t *testing.T) {
	const unreachable = "postgres://straza@127.0.0.1:1/straza?sslmode=disable"
	atHead := func(r lockRun) string {
		return "The database is at migration " + strconv.Itoa(r.head) + " already. Nothing changed.\n"
	}
	// readOnlyLockFile makes the lock file of the database at path as serve
	// would, frees it and leaves it readable only, as a file another user
	// made looks to this one. It is writable again when the test ends.
	readOnlyLockFile := func(t *testing.T, path string) {
		resolved, release, err := store.LockDatabase(path, true)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if err := os.Chmod(resolved+store.DatabaseLockSuffix, 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(resolved+store.DatabaseLockSuffix, 0o644) })
	}
	// folderDatabase puts a folder where the database file should be, which
	// stops serve at the store, after the lock and before anything else
	// starts, and answers its path.
	folderDatabase := func(t *testing.T, r lockRun) string {
		path := filepath.Join(r.dir, "folder.db")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const storeStopped = "store: create sqlite"
	cases := []struct {
		name string
		args func(t *testing.T, r lockRun) []string
		// want is the start of what the command prints on standard output,
		// or "" when the command fails, and then errHas is a part of its
		// error.
		want   func(r lockRun) string
		errHas string
		// db is the database whose lock file the row checks afterwards, or
		// nil, and lockFile says whether that file exists then. A file that
		// exists has mode, 0644 when zero, and is free for the next command.
		db       func(r lockRun) string
		lockFile bool
		mode     os.FileMode
	}{
		{
			name: "migrate on a database with no lock file",
			args: func(_ *testing.T, r lockRun) []string {
				return []string{"migrate", "--to", strconv.Itoa(r.head), "--store-dsn", r.path}
			},
			want:     atHead,
			db:       func(r lockRun) string { return filepath.Join(r.resolved, "straza.db") },
			lockFile: true,
		},
		{
			name: "migrate on a lock file no one holds",
			args: func(t *testing.T, r lockRun) []string {
				_, release, err := store.LockDatabase(r.path, true)
				if err != nil {
					t.Fatal(err)
				}
				release()
				return []string{"migrate", "--to", strconv.Itoa(r.head), "--store-dsn", r.path}
			},
			want:     atHead,
			db:       func(r lockRun) string { return filepath.Join(r.resolved, "straza.db") },
			lockFile: true,
		},
		{
			name: "migrate on a lock file this user may only read",
			args: func(t *testing.T, r lockRun) []string {
				readOnlyLockFile(t, r.path)
				return []string{"migrate", "--to", strconv.Itoa(r.head), "--store-dsn", r.path}
			},
			want:     atHead,
			db:       func(r lockRun) string { return filepath.Join(r.resolved, "straza.db") },
			lockFile: true,
			mode:     0o444,
		},
		{
			name: "serve makes the lock file beside the database it opens",
			args: func(t *testing.T, r lockRun) []string {
				return []string{"serve", "--store-dsn", folderDatabase(t, r), "--listen", "127.0.0.1:0"}
			},
			want:     func(lockRun) string { return "" },
			errHas:   storeStopped,
			db:       func(r lockRun) string { return filepath.Join(r.resolved, "folder.db") },
			lockFile: true,
		},
		{
			name: "serve on a lock file this user may only read",
			args: func(t *testing.T, r lockRun) []string {
				path := folderDatabase(t, r)
				readOnlyLockFile(t, path)
				return []string{"serve", "--store-dsn", path, "--listen", "127.0.0.1:0"}
			},
			want:     func(lockRun) string { return "" },
			errHas:   storeStopped,
			db:       func(r lockRun) string { return filepath.Join(r.resolved, "folder.db") },
			lockFile: true,
			mode:     0o444,
		},
		{
			name: "migrate on a second database in the folder of a held one",
			args: func(t *testing.T, r lockRun) []string {
				holdDatabase(t, r.path)
				second := filepath.Join(r.dir, "second.db")
				storetest.SeedSQLite(t, second)
				st, err := store.Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: second}})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = st.Close() }()
				if err := st.Migrate(context.Background()); err != nil {
					t.Fatal(err)
				}
				return []string{"migrate", "--to", strconv.Itoa(r.head), "--store-dsn", second}
			},
			want:     atHead,
			db:       func(r lockRun) string { return filepath.Join(r.resolved, "second.db") },
			lockFile: true,
		},
		{
			name: "break-glass set-password beside a held lock",
			args: func(t *testing.T, r lockRun) []string {
				holdDatabase(t, r.path)
				addBreakGlass(t, r.path, "")
				t.Setenv("STRAZA_STORE_DRIVER", "sqlite")
				return []string{"break-glass", "set-password", "--profile", "enterprise", "--data-dir", r.dir}
			},
			want: func(lockRun) string { return "New break-glass password: " },
		},
		{
			name: "migrate on Postgres",
			args: func(_ *testing.T, r lockRun) []string {
				return []string{"migrate", "--to", strconv.Itoa(r.head), "--profile", "enterprise",
					"--store-dsn", unreachable, "--data-dir", filepath.Join(r.dir, "pg")}
			},
			want: func(lockRun) string { return "" },
			db:   func(r lockRun) string { return filepath.Join(r.resolved, "straza.db") },
		},
		{
			name: "serve on Postgres",
			args: func(_ *testing.T, r lockRun) []string {
				return []string{"serve", "--profile", "enterprise", "--store-dsn", "postgres://straza@127.0.0.1:1/straza?sslmode=unknown",
					"--data-dir", filepath.Join(r.dir, "pg"), "--listen", "127.0.0.1:0"}
			},
			want: func(lockRun) string { return "" },
			db:   func(r lockRun) string { return filepath.Join(r.resolved, "straza.db") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, cwd := newLockRun(t)
			out, _, err := runStrazadSplit(t, tc.args(t, r)...)
			if left := folderListing(t, cwd); len(left) != 0 {
				t.Errorf("the command left %q in its working directory", left)
			}
			if _, statErr := os.Stat(filepath.Join(r.dir, "pg")); !os.IsNotExist(statErr) {
				t.Errorf("the command made the data folder of the Postgres rows: %v", statErr)
			}
			switch want := tc.want(r); {
			case want == "" && err == nil:
				t.Fatalf("the command succeeded and printed %q, want it to fail", out)
			case want == "" && !strings.Contains(err.Error(), tc.errHas):
				t.Errorf("the command failed with %q, want it to fail with %q", err, tc.errHas)
			case want != "" && err != nil:
				t.Fatalf("the command failed: %v", err)
			case want != "" && (len(out) < len(want) || out[:len(want)] != want):
				t.Errorf("printed %q, want %q", out, want)
			}
			if tc.db == nil {
				return
			}
			db := tc.db(r)
			fi, statErr := os.Stat(db + store.DatabaseLockSuffix)
			if !tc.lockFile {
				if !os.IsNotExist(statErr) {
					t.Errorf("a lock file lies beside the database after the command: %v", statErr)
				}
				return
			}
			if statErr != nil {
				t.Fatalf("no lock file beside the database: %v", statErr)
			}
			mode := tc.mode
			if mode == 0 {
				mode = 0o644
			}
			if runtime.GOOS != "windows" && fi.Mode().Perm() != mode {
				t.Errorf("the lock file has mode %v, want %v", fi.Mode().Perm(), mode)
			}
			_, release, err := store.LockDatabase(db, false)
			if err != nil {
				t.Fatalf("the lock beside the database is still held after the command: %v", err)
			}
			release()
		})
	}
}

// TestMigrateHoldsTheLockForItsRun pins that migrate on a database with no
// lock file makes the file, keeps the lock while it works and frees it when
// it ends. A write transaction the test holds stalls the command's step in
// SQLite's wait for a busy database, and the lock is tried then.
func TestMigrateHoldsTheLockForItsRun(t *testing.T) {
	r, cwd := newLockRun(t)
	ctx := context.Background()
	db, err := sql.Open("sqlite", r.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := runStrazadSplit(t, "migrate", "--to", strconv.Itoa(r.head-1), "--store-dsn", r.path)
		done <- err
	}()
	// The command takes the lock at once and then waits up to five seconds
	// for the transaction, so a second holder is tried in between.
	time.Sleep(time.Second)
	_, release, lockErr := store.LockDatabase(r.path, true)
	if lockErr == nil {
		release()
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("migrate failed: %v", err)
	}
	if !errors.Is(lockErr, store.ErrDatabaseLocked) {
		t.Errorf("a serve's lock while migrate worked = %v, want ErrDatabaseLocked", lockErr)
	}
	if got := schemaVersionAt(t, r.path); got != r.head-1 {
		t.Errorf("the database is at migration %d, want %d", got, r.head-1)
	}
	_, release, err = store.LockDatabase(r.path, false)
	if err != nil {
		t.Fatalf("the lock is still held after migrate ended: %v", err)
	}
	release()
	if left := folderListing(t, cwd); len(left) != 0 {
		t.Errorf("the command left %q in its working directory", left)
	}
}
