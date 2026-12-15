package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// migratedStore writes a sqlite database migrated to the newest embedded
// migration and answers its path and that migration's version. It clears
// the environment the config loader reads, so that the shell running the
// test cannot point the command at another database.
func migratedStore(t *testing.T) (string, int) {
	t.Helper()
	for _, name := range []string{"STRAZA_CONFIG", "STRAZA_PROFILE", "STRAZA_DATA_DIR", "STRAZA_STORE_DRIVER", "STRAZA_STORE_DSN"} {
		t.Setenv(name, "")
	}
	path := filepath.Join(t.TempDir(), "straza.db")
	storetest.SeedSQLite(t, path)
	st, err := store.Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: path}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return path, schemaVersionAt(t, path)
}

// schemaVersionAt reads the migration version recorded in the sqlite
// database at path.
func schemaVersionAt(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var v int
	if err := db.QueryRow(`SELECT version FROM schema_migrations`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// runStrazad runs the strazad root command with args and answers what it
// printed and its error.
func runStrazad(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := rootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

// runStrazadSplit runs the strazad root command with args and answers what
// it printed on standard output, what it printed on standard error, and its
// error.
func runStrazadSplit(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	root := rootCmd()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), errOut.String(), err
}

// TestMigrateCommandLogsToStandardError pins that the command logs each
// step and a settled mark on standard error, as serve logs them, and that
// standard output keeps the command's own sentences.
func TestMigrateCommandLogsToStandardError(t *testing.T) {
	cases := []struct {
		name string
		// prepare runs the command or SQL that leaves the database as the
		// case needs, and to is the --to of the run.
		prepare func(t *testing.T, path string, head int)
		to      func(head int) int
		out     func(at int) string
		logged  func(head int) string
	}{
		{
			name: "a step down",
			to:   func(head int) int { return head - 1 },
			out: func(at int) string {
				return "The database is at migration " + strconv.Itoa(at) + " now. To go further back, run strazad migrate --to " + strconv.Itoa(at-1) +
					". To stay here, start the strazad release whose newest migration is " + strconv.Itoa(at) + ".\n"
			},
			logged: func(head int) string { return `"level":"INFO","msg":"undoing migration ` + strconv.Itoa(head) + `"` },
		},
		{
			name: "a step up",
			prepare: func(t *testing.T, path string, head int) {
				if _, _, err := runStrazadSplit(t, "migrate", "--store-dsn", path, "--to", strconv.Itoa(head-1)); err != nil {
					t.Fatal(err)
				}
			},
			to: func(head int) int { return head },
			out: func(at int) string {
				return "The database is at migration " + strconv.Itoa(at) + " now. To go further back, run strazad migrate --to " + strconv.Itoa(at-1) +
					". To stay here, start the strazad release whose newest migration is " + strconv.Itoa(at) + ".\n"
			},
			logged: func(head int) string {
				return `"level":"INFO","msg":"applying migration ` + strconv.Itoa(head) + " of " + strconv.Itoa(head) + `"`
			},
		},
		{
			name: "a mark the tables settle",
			prepare: func(t *testing.T, path string, _ int) {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				if _, err := db.Exec(`UPDATE schema_migrations SET dirty = 1`); err != nil {
					t.Fatal(err)
				}
			},
			to: func(head int) int { return head },
			out: func(at int) string {
				return "The database is at migration " + strconv.Itoa(at) + " now. To go further back, run strazad migrate --to " + strconv.Itoa(at-1) +
					". To stay here, start the strazad release whose newest migration is " + strconv.Itoa(at) + ".\n"
			},
			logged: func(head int) string {
				return `"level":"WARN","msg":"an earlier strazad left the database marked dirty at migration ` + strconv.Itoa(head) +
					". Its tables match migration " + strconv.Itoa(head) + `, so strazad cleared the mark and went on"`
			},
		},
		{
			name: "nothing to do",
			to:   func(head int) int { return head },
			out: func(at int) string {
				return "The database is at migration " + strconv.Itoa(at) + " already. Nothing changed.\n"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, head := migratedStore(t)
			if tc.prepare != nil {
				tc.prepare(t, path, head)
			}
			at := tc.to(head)
			out, errOut, err := runStrazadSplit(t, "migrate", "--store-dsn", path, "--to", strconv.Itoa(at))
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if want := tc.out(at); out != want {
				t.Errorf("standard output %q, want %q", out, want)
			}
			switch {
			case tc.logged == nil && errOut != "":
				t.Errorf("standard error %q, want nothing", errOut)
			case tc.logged != nil && !strings.Contains(errOut, tc.logged(head)):
				t.Errorf("standard error %q lacks %q", errOut, tc.logged(head))
			}
		})
	}
}

// TestMigrateCommandAnswersTheMigrationItFinds pins what the command
// prints for a database already at the version it names, through each way
// serve finds its database: the --store-dsn flag, the config file and
// --data-dir. A command that looked at any other database would refuse,
// because that one holds no migration. The moves between the embedded
// migrations themselves are pinned in the store's tests.
func TestMigrateCommandAnswersTheMigrationItFinds(t *testing.T) {
	cases := []struct {
		name string
		args func(t *testing.T, path string) []string
	}{
		{name: "the --store-dsn flag", args: func(_ *testing.T, path string) []string { return []string{"--store-dsn", path} }},
		{name: "the config file", args: func(t *testing.T, path string) []string {
			file := filepath.Join(t.TempDir(), "straza.yaml")
			if err := os.WriteFile(file, []byte("store:\n  driver: sqlite\n  dsn: "+path+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"--config", file}
		}},
		{name: "serve's --data-dir", args: func(_ *testing.T, path string) []string { return []string{"--data-dir", filepath.Dir(path)} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, head := migratedStore(t)
			at := strconv.Itoa(head)
			out, err := runStrazad(t, append([]string{"migrate", "--to", at}, tc.args(t, path)...)...)
			if err != nil {
				t.Fatalf("migrate failed: %v", err)
			}
			if want := "The database is at migration " + at + " already. Nothing changed.\n"; out != want {
				t.Errorf("printed %q, want %q", out, want)
			}
			if got := schemaVersionAt(t, path); got != head {
				t.Errorf("the database is at migration %d, want %d", got, head)
			}
		})
	}
}

// TestMigrateCommandRefuses pins the command's refusals: each says what
// failed and what to do, and leaves the database where it was.
func TestMigrateCommandRefuses(t *testing.T) {
	cases := []struct {
		name    string
		args    func(head int) []string
		prepare func(t *testing.T, path string)
		want    func(head int) string
	}{
		{
			name: "no version",
			args: func(int) []string { return nil },
			want: func(int) string {
				return "the command needs --to <version>, the migration to move the database to. " +
					"The upgrade notes of each strazad release name its newest migration"
			},
		},
		{
			name: "a version above the newest migration",
			args: func(head int) []string { return []string{"--to", strconv.Itoa(head + 1)} },
			want: func(head int) string {
				return "this strazad knows migrations up to " + strconv.Itoa(head) + ", so it cannot move the database to " +
					strconv.Itoa(head+1) + ". Run the command with a strazad release that has migration " + strconv.Itoa(head+1)
			},
		},
		{
			name: "a version below the first migration",
			args: func(int) []string { return []string{"--to", "36"} },
			want: func(head int) string {
				return "this strazad has no migration 36. Its migrations run from 37 to " + strconv.Itoa(head) + ", so name one of those"
			},
		},
		{
			// A column of a table every migration has was added by hand, so
			// the tables match no migration the mark can stand for.
			name: "a database marked dirty whose tables match no migration",
			args: func(head int) []string { return []string{"--to", strconv.Itoa(head)} },
			prepare: func(t *testing.T, path string) {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				for _, q := range []string{`UPDATE schema_migrations SET dirty = 1`, `ALTER TABLE users ADD COLUMN extra TEXT`} {
					if _, err := db.Exec(q); err != nil {
						t.Fatal(err)
					}
				}
			},
			want: func(head int) string {
				return "the database is marked dirty at migration " + strconv.Itoa(head) + ", and its tables match none of the migrations " +
					strconv.Itoa(head-1) + " to " + strconv.Itoa(head) + ", so nothing changed. Restore the backup taken before the upgrade"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, head := migratedStore(t)
			if tc.prepare != nil {
				tc.prepare(t, path)
			}
			out, err := runStrazad(t, append([]string{"migrate", "--store-dsn", path}, tc.args(head)...)...)
			if err == nil {
				t.Fatalf("migrate succeeded and printed %q, want a refusal", out)
			}
			if want := tc.want(head); !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q lacks %q", err, want)
			}
			if got := schemaVersionAt(t, path); got != head {
				t.Errorf("the refused command moved the database to migration %d, want %d", got, head)
			}
		})
	}
}

// TestMigrateCommandCreatesNothingAndNamesNoPassword pins the command's
// refusals when the store settings point at no database: it creates no
// directory and no file, and no sentence it prints carries the password a
// DSN holds, also when the sqlite driver reads a Postgres DSN as a path.
func TestMigrateCommandCreatesNothingAndNamesNoPassword(t *testing.T) {
	const dsn = "postgres://straza:s3cret@127.0.0.1:1/straza?sslmode=disable"
	cases := []struct {
		name string
		args func(dir string) []string
		want string
	}{
		{
			name: "a Postgres DSN read by the sqlite driver",
			args: func(string) []string { return []string{"--store-dsn", dsn} },
			want: "store.dsn is a Postgres address, but store.driver is not postgres, so strazad would create a SQLite file under that name. " +
				"Set store.driver to postgres, or set store.dsn to a file path. An earlier strazad that ran with these settings kept its data in such a file, and \"Upgrade from 2.4.0 to 2.5.0\" in the upgrade guide says how to keep it.",
		},
		{
			name: "a mistyped sqlite path",
			args: func(dir string) []string { return []string{"--store-dsn", filepath.Join(dir, "typo", "straza.db")} },
			want: "the store driver is sqlite, and no database file exists where the store settings point, so nothing changed",
		},
		{
			name: "a Postgres DSN with serve's --profile",
			args: func(string) []string { return []string{"--profile", "enterprise", "--store-dsn", dsn} },
			want: "), so nothing changed. Check that Postgres runs, that store.dsn names it and that its user and password are right, " +
				"then start strazad or run the command again",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, head := migratedStore(t)
			dir := t.TempDir()
			t.Chdir(dir)
			out, err := runStrazad(t, append([]string{"migrate", "--to", strconv.Itoa(head)}, tc.args(dir)...)...)
			if err == nil {
				t.Fatalf("migrate succeeded and printed %q, want a refusal", out)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal %q lacks %q", err, tc.want)
			}
			if strings.Contains(err.Error()+out, "s3cret") {
				t.Errorf("the command printed the DSN's password: %q %q", out, err)
			}
			left, rerr := os.ReadDir(dir)
			if rerr != nil {
				t.Fatal(rerr)
			}
			for _, e := range left {
				t.Errorf("the command left %s in its working directory", e.Name())
			}
		})
	}
}

// TestMigrateCommandOpensSealedSeeds pins the rollback to a strazad that
// reads only raw signing seeds: the step that moves the database to that
// release's newest migration stores every session and snapshot seed raw
// again. Without the KEK it says so, creates no key file and leaves the seeds
// sealed, and a second run with the KEK back finishes the step.
func TestMigrateCommandOpensSealedSeeds(t *testing.T) {
	path, head := migratedStore(t)
	if head != rawSeedSchema+1 {
		t.Skipf("the newest migration is %d, so one step down does not reach migration %d", head, rawSeedSchema)
	}
	dir := filepath.Dir(path)
	kekFile := filepath.Join(dir, "secret.key")
	kek, err := secrets.LoadOrCreateKEK(kekFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: path}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authn.NewTokenService(ctx, st.SigningKeys(), kek, "https://straza.local", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := authn.NewSnapshotKeys(ctx, st.SigningKeys(), kek); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	rawSeeds := func() int {
		t.Helper()
		st, err := store.Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: path}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		raw := 0
		for _, purpose := range []string{store.KeyPurposeSession, store.KeyPurposeSnapshot} {
			recs, err := st.SigningKeys().ListByPurpose(ctx, purpose)
			if err != nil {
				t.Fatal(err)
			}
			for _, rec := range recs {
				if len(rec.PrivateKey) == ed25519.SeedSize {
					raw++
				}
			}
		}
		return raw
	}
	target := strconv.Itoa(rawSeedSchema)

	out, err := runStrazad(t, "migrate", "--to", strconv.Itoa(head), "--data-dir", dir)
	if err != nil || rawSeeds() != 0 {
		t.Fatalf("a run that stays at the newest migration: %q, %v, %d raw seeds, want the seeds sealed", out, err, rawSeeds())
	}

	held := kekFile + ".held"
	if err := os.Rename(kekFile, held); err != nil {
		t.Fatal(err)
	}
	_, err = runStrazad(t, "migrate", "--to", target, "--data-dir", dir)
	if err == nil {
		t.Fatal("the step down without the KEK succeeded")
	}
	for _, want := range []string{"is at migration " + target + " now", "still sealed", "secret.key", "run the command again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	if _, statErr := os.Stat(kekFile); !os.IsNotExist(statErr) {
		t.Error("the command created a key file")
	}
	if got := rawSeeds(); got != 0 {
		t.Errorf("%d seeds are raw after the refused step, want 0", got)
	}

	if err := os.Rename(held, kekFile); err != nil {
		t.Fatal(err)
	}
	out, err = runStrazad(t, "migrate", "--to", target, "--data-dir", dir)
	if err != nil {
		t.Fatalf("the second run with the KEK back: %v", err)
	}
	want := "The database is at migration " + target + " already.\n" +
		"Opened 2 signing keys, because a strazad for migration " + target + " or below cannot read sealed ones.\n"
	if out != want {
		t.Errorf("printed %q, want %q", out, want)
	}
	if got := rawSeeds(); got != 2 {
		t.Errorf("%d seeds are raw after the step, want 2", got)
	}
	if got := schemaVersionAt(t, path); got != rawSeedSchema {
		t.Errorf("the database is at migration %d, want %d", got, rawSeedSchema)
	}
}
