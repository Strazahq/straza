package store

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
)

// forPostgres is forEachStore for a test of the advisory locks, which only
// Postgres takes. sqlite's one connection runs one transaction at a time.
func forPostgres(t *testing.T, fn func(t *testing.T, s Store, sq *sqlStore)) {
	t.Helper()
	forEachStore(t, func(t *testing.T, s Store) {
		sq := s.(*sqlStore)
		if sq.d != dialectPostgres {
			t.Skip("sqlite takes no advisory lock")
		}
		fn(t, s, sq)
	})
}

// shortenTxLockIdle sets for one test how long the holder of a lock may be
// silent.
func shortenTxLockIdle(t *testing.T, limit time.Duration) {
	t.Helper()
	old := txLockIdle
	txLockIdle = limit
	t.Cleanup(func() { txLockIdle = old })
}

// beginTx opens the transaction of another session, which the test rolls
// back at its end when it still stands.
func beginTx(t *testing.T, sq *sqlStore) *sql.Tx {
	t.Helper()
	tx, err := sq.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

// counted is what a store call that counts records answered.
type counted struct {
	n   int
	err error
}

// chainOne starts an append of one record under id and answers where its
// result arrives.
func chainOne(s Store, id string) <-chan counted {
	done := make(chan counted, 1)
	go func() {
		n, err := s.Audit().AppendChained(context.Background(),
			[]ChainEvent{{CEID: id, CE: `{"id":"` + id + `","type":"straza.audit.tool"}`}}, audit.Genesis, audit.Link)
		done <- counted{n, err}
	}()
	return done
}

// wantCounted waits up to 20 seconds for the result of a store call and
// fails the test unless it answered want without an error.
func wantCounted(t *testing.T, what string, done <-chan counted, want int) {
	t.Helper()
	select {
	case got := <-done:
		if got.n != want || got.err != nil {
			t.Fatalf("%s = %d, %v; want %d", what, got.n, got.err, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("%s did not answer within 20 seconds", what)
	}
}

// TestFileTypesTakesTheChainLockOnlyToFile pins what a start does while
// another session holds the chain's lock, as the session of a pod whose node
// died does. With no record to file it answers 0 at once. With one it waits
// for the lock and then files the record. The holder takes the lock with no
// limit, as an older strazad does.
func TestFileTypesTakesTheChainLockOnlyToFile(t *testing.T) {
	filed := func(t *testing.T, s Store, _ *sqlStore) {
		wantCounted(t, "AppendChained", chainOne(s, "filed"), 1)
	}
	old := func(t *testing.T, _ Store, sq *sqlStore) {
		writeUnfiled(t, sq, "old", `{"id":"old-0","type":"straza.audit.tool"}`)
	}
	cases := []struct {
		name  string
		seed  func(t *testing.T, s Store, sq *sqlStore)
		waits bool
		want  int
	}{
		{"an empty chain", func(*testing.T, Store, *sqlStore) {}, false, 0},
		{"every record has a type", filed, false, 0},
		{"the only record has no type", old, true, 1},
		{"a record without a type behind one with a type", func(t *testing.T, s Store, sq *sqlStore) {
			filed(t, s, sq)
			old(t, s, sq)
		}, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forPostgres(t, func(t *testing.T, s Store, sq *sqlStore) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				tc.seed(t, s, sq)
				holder := beginTx(t, sq)
				if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, auditChainLockKey); err != nil {
					t.Fatal(err)
				}
				done := make(chan counted, 1)
				go func() {
					n, err := s.Audit().FileTypes(ctx)
					done <- counted{n, err}
				}()
				if tc.waits {
					waitForLockWait(t, s, `l.locktype = 'advisory'`)
					if err := holder.Commit(); err != nil {
						t.Fatal(err)
					}
				}
				wantCounted(t, "FileTypes", done, tc.want)
				if n := unfiled(t, sq); n != 0 {
					t.Errorf("%d records have no type, want 0", n)
				}
			})
		})
	}
}

// TestSilentLockHolderLosesTheLock pins that a holder that goes silent
// inside its transaction, as a pod whose node died does, keeps neither lock
// for longer than txLockIdle: Postgres ends its session, and the writer that
// waited goes on.
func TestSilentLockHolderLosesTheLock(t *testing.T) {
	shortenTxLockIdle(t, time.Second)
	cases := []struct {
		name string
		hold func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error
		// wait starts the store call that waits for the lock and answers 1
		// once it has done its work.
		wait func(t *testing.T, s Store, sq *sqlStore) <-chan counted
	}{
		{"an append waits for the chain lock", func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error { return sq.lockChain(ctx, tx) },
			func(_ *testing.T, s Store, _ *sqlStore) <-chan counted { return chainOne(s, "next") }},
		{"the filing of a start waits for the chain lock", func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error { return sq.lockChain(ctx, tx) },
			func(t *testing.T, s Store, sq *sqlStore) <-chan counted {
				writeUnfiled(t, sq, "old", `{"id":"old-0","type":"straza.audit.tool"}`)
				done := make(chan counted, 1)
				go func() {
					n, err := s.Audit().FileTypes(context.Background())
					done <- counted{n, err}
				}()
				return done
			}},
		{"a settle waits for the publish lock", func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error { return draftRepo{sq}.publishLock(ctx, tx) },
			func(t *testing.T, s Store, _ *sqlStore) <-chan counted {
				settle := savedEdit(t, s)
				done := make(chan counted, 1)
				go func() {
					ok, err := s.Drafts().SettlePolicy(context.Background(), settle)
					n := 0
					if ok {
						n = 1
					}
					done <- counted{n, err}
				}()
				return done
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forPostgres(t, func(t *testing.T, s Store, sq *sqlStore) {
				ctx := context.Background()
				holder := beginTx(t, sq)
				if err := tc.hold(ctx, sq, holder); err != nil {
					t.Fatal(err)
				}
				done := tc.wait(t, s, sq)
				waitForLockWait(t, s, `l.locktype = 'advisory'`)
				wantCounted(t, "the call that waited", done, 1)
				if _, err := holder.ExecContext(ctx, `SELECT 1`); err == nil {
					t.Error("the silent holder's session still answers, want it ended")
				}
			})
		})
	}
}

// TestLongStatementKeepsTheLock pins that txLockIdle bounds silence and not
// work: neither a write that runs longer than it nor a wait for the lock
// that lasts longer ends the append.
func TestLongStatementKeepsTheLock(t *testing.T) {
	const limit = time.Second
	shortenTxLockIdle(t, limit)
	cases := []struct {
		name string
		// block makes one statement of the append wait until the
		// transaction of the other session commits.
		block func(ctx context.Context, sq *sqlStore, other *sql.Tx) error
		lock  string
	}{
		{"the insert runs longer", func(ctx context.Context, _ *sqlStore, other *sql.Tx) error {
			_, err := other.ExecContext(ctx, `LOCK TABLE audit_log IN SHARE MODE`)
			return err
		}, `l.locktype = 'relation'`},
		{"the wait for the lock lasts longer", func(ctx context.Context, _ *sqlStore, other *sql.Tx) error {
			_, err := other.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, auditChainLockKey)
			return err
		}, `l.locktype = 'advisory'`},
		{"the holder it waits for runs a long statement", func(ctx context.Context, sq *sqlStore, other *sql.Tx) error {
			return sq.lockChain(ctx, other)
		}, `l.locktype = 'advisory'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forPostgres(t, func(t *testing.T, s Store, sq *sqlStore) {
				ctx := context.Background()
				other := beginTx(t, sq)
				if err := tc.block(ctx, sq, other); err != nil {
					t.Fatal(err)
				}
				done := chainOne(s, "long")
				waitForLockWait(t, s, tc.lock)
				if _, err := other.ExecContext(ctx, `SELECT pg_sleep($1)`, (2 * limit).Seconds()); err != nil {
					t.Fatalf("the other session's long statement: %v", err)
				}
				if err := other.Commit(); err != nil {
					t.Fatal(err)
				}
				wantCounted(t, "AppendChained", done, 1)
			})
		})
	}
}

// TestLockSettingEndsWithTheTransaction pins that the limit holds for the
// transaction that takes a lock, or for a drain's, which takes none, and
// leaves the pooled connection as it was, on a commit and on a rollback.
func TestLockSettingEndsWithTheTransaction(t *testing.T) {
	locks := map[string]func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error{
		"chain":   func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error { return sq.lockChain(ctx, tx) },
		"publish": func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error { return draftRepo{sq}.publishLock(ctx, tx) },
		"no":      func(ctx context.Context, sq *sqlStore, tx *sql.Tx) error { return sq.boundIdle(ctx, tx) },
	}
	ends := map[string]func(*sql.Tx) error{"commit": (*sql.Tx).Commit, "rollback": (*sql.Tx).Rollback}
	forPostgres(t, func(t *testing.T, _ Store, sq *sqlStore) {
		ctx := context.Background()
		conn, err := sq.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		type session struct {
			pid   int
			limit string
		}
		read := func(q interface {
			QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
		}) session {
			t.Helper()
			var s session
			if err := q.QueryRowContext(ctx, `SELECT pg_backend_pid(), current_setting('idle_in_transaction_session_timeout')`).Scan(&s.pid, &s.limit); err != nil {
				t.Fatal(err)
			}
			return s
		}
		for lockName, lock := range locks {
			for endName, end := range ends {
				before := read(conn)
				tx, err := conn.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := lock(ctx, sq, tx); err != nil {
					t.Fatal(err)
				}
				if got, want := read(tx), (session{before.pid, "1min"}); got != want {
					t.Errorf("%s lock: inside the transaction the session reads %+v, want %+v", lockName, got, want)
				}
				if err := end(tx); err != nil {
					t.Fatal(err)
				}
				if after := read(conn); after != before {
					t.Errorf("%s lock: after the %s the session reads %+v, want %+v as before", lockName, endName, after, before)
				}
			}
		}
	})
}
