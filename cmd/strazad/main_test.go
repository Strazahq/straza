package main

import (
	"os"
	"strings"
	"testing"
)

// TestCommandsRefuseAPostgresDSNOnSQLite pins that every command that loads
// the config refuses a Postgres address the sqlite driver would read as a
// file path, as a URL or in the keyword form and with white space around
// it, before it creates anything, and quotes no part of the address. The
// migrate command is pinned the same way in its own test.
func TestCommandsRefuseAPostgresDSNOnSQLite(t *testing.T) {
	for _, name := range []string{"STRAZA_CONFIG", "STRAZA_PROFILE", "STRAZA_DATA_DIR", "STRAZA_STORE_DRIVER", "STRAZA_STORE_DSN"} {
		t.Setenv(name, "")
	}
	const want = "store.dsn is a Postgres address, but store.driver is not postgres, so strazad would create a SQLite file under that name. " +
		"Set store.driver to postgres, or set store.dsn to a file path. An earlier strazad that ran with these settings kept its data in such a file, and \"Upgrade from 2.4.0 to 2.5.0\" in the upgrade guide says how to keep it."
	const url = "pguser:not-a-real-password@db.internal:5432/pgdb?sslmode=disable"
	const keywords = "host=db.internal port=5432 user=pguser password=not-a-real-password dbname=pgdb"
	dsns := []struct{ name, dsn string }{
		{"a postgres URL", "postgres://" + url},
		{"a postgres URL with a space before it", " postgres://" + url},
		{"a postgresql URL with a space before it", " postgresql://" + url},
		{"a postgres URL with a tab before it", "\tpostgres://" + url},
		{"a postgresql URL with a tab before it", "\tpostgresql://" + url},
		{"a postgres URL with a line break after it", "postgres://" + url + "\n"},
		{"a postgresql URL with a line break after it", "postgresql://" + url + "\n"},
		{"the keyword form", keywords},
		{"the keyword form with a space before it", " " + keywords},
	}
	commands := []struct {
		name string
		args []string
	}{
		{"serve", []string{"serve"}},
		{"break-glass set-password", []string{"break-glass", "set-password"}},
		{"reseal-signing-keys", []string{"reseal-signing-keys", "--new-kek-file", "secret.key.new"}},
	}
	for _, cmd := range commands {
		for _, d := range dsns {
			t.Run(cmd.name+" with "+d.name, func(t *testing.T) {
				dir := t.TempDir()
				t.Chdir(dir)
				out, err := runStrazad(t, append(append([]string{}, cmd.args...), "--store-dsn", d.dsn)...)
				if err == nil || err.Error() != want {
					t.Fatalf("%s = %v, printed %q, want %q", cmd.name, err, out, want)
				}
				for _, part := range []string{"pguser", "not-a-real-password", "db.internal"} {
					if strings.Contains(err.Error()+out, part) {
						t.Errorf("the command printed %q of the DSN: %q %q", part, out, err)
					}
				}
				left, rerr := os.ReadDir(dir)
				if rerr != nil {
					t.Fatal(rerr)
				}
				for _, e := range left {
					t.Errorf("the command left %q in its working directory", e.Name())
				}
			})
		}
	}
}
