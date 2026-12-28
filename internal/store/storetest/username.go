package storetest

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"
)

// StoreUsername gives the user id the username username in the SQLite
// database at path, past the store, which refuses a name another user has in
// another upper and lower case. An older strazad stored such pairs, and a
// test that needs one makes it here.
func StoreUsername(tb testing.TB, path, id, username string) {
	tb.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(path))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE users SET username = ? WHERE id = ?`, username, id); err != nil {
		tb.Fatal(err)
	}
}
