package store

import (
	"context"
	"database/sql"
	"strconv"
	"time"
)

// txLockIdle is how long a transaction that holds an advisory lock or
// claimed outbox rows may be silent before Postgres ends its session. A pod
// whose node lost power or network never closes its session, and Postgres
// would keep the session, its lock and its rows until TCP gives up, which
// takes from 15 minutes to over two hours, while every other pod waits for
// the lock or skips the rows. It is a var so tests can shrink it.
var txLockIdle = time.Minute

// idleBoundSQL sets the bound for the transaction it runs in, from the text
// of idleBound as $1. Every transaction that needs the bound selects it.
//
// The bound is idle_in_transaction_session_timeout. A running statement does
// not use it up, so neither a long write nor the wait for a lock is cut. The
// setting is gone from the pooled connection after the transaction, so it
// ends none that did not ask for it. A caller that works between two
// statements, as DrainClaimed does, keeps that work below it.
const idleBoundSQL = `set_config('idle_in_transaction_session_timeout', $1, true)`

// idleBound answers txLockIdle as Postgres reads a duration.
func idleBound() string { return strconv.FormatInt(txLockIdle.Milliseconds(), 10) + "ms" }

// boundIdle has Postgres end tx's session once tx is silent for txLockIdle.
// sqlite's one connection runs one transaction at a time and needs no bound.
func (s *sqlStore) boundIdle(ctx context.Context, tx *sql.Tx) error {
	if s.d != dialectPostgres {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SELECT `+idleBoundSQL, idleBound())
	return err
}

// lockTx takes the advisory lock key inside tx on Postgres. The bound comes
// before the lock in one statement, so no session holds the lock without it.
// sqlite's one connection already runs one transaction at a time.
func (s *sqlStore) lockTx(ctx context.Context, tx *sql.Tx, key int64) error {
	if s.d != dialectPostgres {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SELECT `+idleBoundSQL+`, pg_advisory_xact_lock($2)`, idleBound(), key)
	return err
}
