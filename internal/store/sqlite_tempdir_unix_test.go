//go:build unix

package store

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestSQLiteOpenLeavesHostTemp pins that on a host with a usable temp
// folder the store adds nothing: no folder beside the database and no
// temp_store_directory, so the host and an operator's SQLITE_TMPDIR or
// TMPDIR decide where sqlite's temp files go.
func TestSQLiteOpenLeavesHostTemp(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	path := filepath.Join(t.TempDir(), "straza.db")
	st, err := openSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, err := os.Stat(path + "-tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temp folder: %v, want none beside the database", err)
	}
	if got := sqliteTempDirectory(t, st.(*sqlStore).db); got != "" {
		t.Errorf("sqlite temp folder = %q, want none set", got)
	}
}

// TestSQLiteTempPragma pins when the store names a temp folder of its own:
// only when none of the folders sqlite tries is usable. Then it makes
// <path>-tmp owner-only and its DSN part names that folder to sqlite, and a
// file in the folder's place refuses the open. Candidates are given by
// kind. TestSQLiteDrainWithoutHostTemp proves the drain then runs with
// every host temp folder taken away.
func TestSQLiteTempPragma(t *testing.T) {
	mkTmp := func(t *testing.T, tmp string) {
		if err := os.Mkdir(tmp, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fileTmp := func(t *testing.T, tmp string) {
		if err := os.WriteFile(tmp, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name    string
		dir     string
		dirs    []string
		before  func(t *testing.T, tmp string)
		wantOwn bool
		wantErr bool
	}{
		{name: "a usable folder after an unset and a missing one", dir: "data", dirs: []string{"", "missing", "usable"}},
		{name: "the working folder as the last resort", dir: "data", dirs: []string{"missing", "."}},
		{name: "a file is no folder", dir: "data", dirs: []string{"file"}, wantOwn: true},
		{name: "a folder the process may not write", dir: "data", dirs: []string{"readonly"}, wantOwn: true},
		{name: "none usable, a new data folder", dir: "data", dirs: []string{"", "missing"}, wantOwn: true},
		{name: "none usable, a data folder with a space and a quote", dir: "it's data", dirs: []string{"missing"}, wantOwn: true},
		{name: "none usable, a data folder with URL characters", dir: "a&b+c%41#d", dirs: []string{"missing"}, wantOwn: true},
		{name: "none usable, a folder left by an earlier start", dir: "data", dirs: []string{"missing"}, before: mkTmp, wantOwn: true},
		{name: "none usable, a file where the folder goes", dir: "data", dirs: []string{"missing"}, before: fileTmp, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if slices.Contains(c.dirs, "readonly") && os.Geteuid() == 0 {
				t.Skip("root may write any folder")
			}
			base := t.TempDir()
			t.Chdir(base)
			kinds := map[string]string{"": "", ".": "."}
			for _, k := range []string{"missing", "usable", "readonly", "file"} {
				kinds[k] = filepath.Join(base, k)
			}
			if err := os.Mkdir(kinds["usable"], 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(kinds["readonly"], 0o500); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(kinds["file"], nil, 0o600); err != nil {
				t.Fatal(err)
			}
			var dirs []string
			for _, k := range c.dirs {
				dirs = append(dirs, kinds[k])
			}
			path := filepath.Join(base, c.dir, "straza.db")
			tmp := path + "-tmp"
			if c.before != nil {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				c.before(t, tmp)
			}

			part, err := sqliteTempPragma(path, dirs)
			if c.wantErr {
				if err == nil || !strings.Contains(err.Error(), tmp) {
					t.Fatalf("err = %v, want an error that names the file in the temp folder's place", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !c.wantOwn {
				if part != "" {
					t.Errorf("DSN part = %q, want none", part)
				}
				if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("temp folder: %v, want none beside the database", err)
				}
				return
			}
			fi, err := os.Stat(tmp)
			if err != nil || !fi.IsDir() {
				t.Fatalf("temp folder %s: %v, want a folder", filepath.Base(tmp), err)
			}
			if got := fi.Mode().Perm(); got != 0o700 {
				t.Errorf("temp folder mode = %v, want drwx------", got)
			}
			db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(path))+"?"+strings.TrimPrefix(part, "&"))
			if err != nil {
				t.Fatal(err)
			}
			// The setting holds for the process, so the row clears it
			// before t.TempDir removes the folder.
			t.Cleanup(func() {
				if _, err := db.Exec(`PRAGMA temp_store_directory = ''`); err != nil {
					t.Error(err)
				}
				_ = db.Close()
			})
			if got := sqliteTempDirectory(t, db); got != tmp {
				t.Errorf("sqlite temp folder = %q, want %q", got, tmp)
			}
		})
	}
}

// sqliteTempDirectory reads the temp folder sqlite holds for the process,
// "" when none is set, which sqlite answers with no row.
func sqliteTempDirectory(t *testing.T, db *sql.DB) string {
	t.Helper()
	var got sql.NullString
	if err := db.QueryRow(`PRAGMA temp_store_directory`).Scan(&got); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return got.String
}
