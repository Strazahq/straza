package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestFailedCommitEndsTheTransaction makes the COMMIT of a run's SQLite
// transaction fail, with a deferred foreign key that does not hold, and
// shows that the transaction is closed afterwards: the row is gone and the
// connection begins another transaction. SQLite leaves a transaction open
// when its COMMIT fails so, and a connection given back to the pool like
// that would refuse every later begin.
func TestFailedCommitEndsTheTransaction(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "commit.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, q := range []string{
		`CREATE TABLE parent (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE child (parent INTEGER REFERENCES parent (id) DEFERRABLE INITIALLY DEFERRED)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	r := &migrationRun{s: &sqlStore{d: dialectSQLite}, conn: conn}
	tx, err := r.beginWrite(ctx, sql.LevelDefault)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO child (parent) VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("the COMMIT succeeded, want it refused for the foreign key")
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("the connection cannot begin after the failed COMMIT, so the transaction is still open: %v", err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM child`).Scan(&n); err != nil || n != 0 {
		t.Errorf("child holds %d rows after the failed COMMIT (%v), want 0", n, err)
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}
