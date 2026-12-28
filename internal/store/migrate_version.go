package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// versionTableError is a table schema_migrations that holds neither no row
// nor one row with a migration of zero or more and a dirty mark, with the
// words for what it holds.
type versionTableError struct{ holds string }

func (e *versionTableError) Error() string { return e.refusal(false).Error() }

// refusal words the table for a start of strazad, or for a command.
func (e *versionTableError) refusal(onStart bool) error {
	ending := "nothing changed"
	if onStart {
		ending = "did not start"
	}
	return fmt.Errorf("the table schema_migrations does not hold one migration version: it holds %s, "+
		"so strazad cannot tell where the database stands and %s. %s", e.holds, ending, restoreBackup)
}

// readVersion reads the version table through q, in schema on Postgres. It
// creates nothing: a missing table or one without a row records no
// migration. More than one row, or a row whose version is not a number of
// zero or more or whose dirty mark is not a flag, answers a
// *versionTableError, because no reader can tell from it where the
// database stands.
func (s *sqlStore) readVersion(ctx context.Context, q queryer, schema string) (schemaState, error) {
	exists, args := `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = $1`, []any{versionTable}
	if s.d == dialectPostgres {
		exists, args = `SELECT count(*) FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2`, []any{schema, versionTable}
	}
	var n int
	err := q.QueryRowContext(ctx, s.q(exists), args...).Scan(&n)
	if err != nil || n == 0 {
		return schemaState{}, err
	}
	table := s.versionTableName(schema)
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		return schemaState{}, err
	}
	st := schemaState{table: true}
	if n == 0 {
		return st, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT version, dirty FROM `+table+` ORDER BY version LIMIT 5`)
	if err != nil {
		return schemaState{}, err
	}
	defer func() { _ = rows.Close() }()
	var version, dirty any
	var versions []string
	for rows.Next() {
		if err := rows.Scan(&version, &dirty); err != nil {
			return schemaState{}, err
		}
		versions = append(versions, shown(version))
	}
	if err := rows.Err(); err != nil {
		return schemaState{}, err
	}
	if n > 1 {
		which := "with the versions"
		if n > len(versions) {
			which = "among them the versions"
		}
		last := len(versions) - 1
		return st, &versionTableError{fmt.Sprintf("%d rows, %s %s and %s", n, which, strings.Join(versions[:last], ", "), versions[last])}
	}
	v, ok := version.(int64)
	if !ok || v < 0 {
		return st, &versionTableError{"one row with the version " + shown(version)}
	}
	if st.dirty, ok = dirtyMark(dirty); !ok {
		return st, &versionTableError{"one row with the dirty mark " + shown(dirty)}
	}
	st.applied, st.version = true, uint(v)
	return st, nil
}

// dirtyMark reads a dirty mark: a boolean, the number 0 or 1, or a text
// that strconv.ParseBool reads, as a sqlite3 shell older than 3.23 stores
// 'false' typed by hand, which older releases read through database/sql the
// same.
func dirtyMark(v any) (dirty, ok bool) {
	switch v := v.(type) {
	case bool:
		return v, true
	case int64:
		return v == 1, v == 0 || v == 1
	case string, []byte:
		b, err := strconv.ParseBool(shown(v))
		return b, err == nil
	}
	return false, false
}

// shown words a value read from the version table, NULL for none.
func shown(v any) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return string(v)
	}
	return fmt.Sprint(v)
}

// errMoved is a version row that is no longer what the run read.
var errMoved = errors.New("store: the version row moved")

// movedRefusal words a step, or the settling of a mark, that found the
// version row moved by another process and was rolled back.
func movedRefusal(what string) error {
	return fmt.Errorf("the database moved to another migration while this run worked, so %s was rolled back, and nothing is half done. "+
		"Another strazad or another strazad migrate works on this database. Stop it, then start strazad or run the command again", what)
}

// stillAt answers errMoved unless the version row, read inside tx, is still
// from: the same migration with the same mark, or no row for none. A write
// after it then cannot overwrite a version this run did not read. On
// Postgres the table is locked against other writers until tx ends first,
// so the row cannot move between the read and the write. On SQLite tx holds
// the write lock from its begin, which beginWrite takes.
func (r *migrationRun) stillAt(ctx context.Context, tx writeTx, from schemaState) error {
	if r.s.d == dialectPostgres && from.table {
		if _, err := tx.ExecContext(ctx, "LOCK TABLE "+r.s.versionTableName(r.schema)+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	now, err := r.s.readVersion(ctx, tx, r.schema)
	var unreadable *versionTableError
	switch {
	case errors.As(err, &unreadable):
		return errMoved
	case err != nil:
		return err
	case now.applied != from.applied || now.version != from.version || now.dirty != from.dirty:
		return errMoved
	}
	return nil
}

// writeTx is the transaction of a step or of the settling of a mark.
type writeTx interface {
	queryer
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	Commit() error
	Rollback() error
}

// beginWrite opens the transaction of a step, or of the settling of a
// mark, on the run's connection. On SQLite it is BEGIN IMMEDIATE, which
// takes the write lock first and waits for another writer up to the busy
// timeout, so the read of the version after it sees what that writer left
// and the write cannot fail on a stale snapshot. database/sql begins only
// deferred transactions, and the store's other transactions keep that, so
// the run's own connection runs the statements of this one. Postgres takes
// a transaction of database/sql at the isolation level.
func (r *migrationRun) beginWrite(ctx context.Context, level sql.IsolationLevel) (writeTx, error) {
	if r.s.d == dialectPostgres {
		return r.conn.BeginTx(ctx, &sql.TxOptions{Isolation: level})
	}
	if _, err := r.conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}
	return &immediateTx{Conn: r.conn, ctx: ctx}, nil
}

// immediateTx is a SQLite transaction that BEGIN IMMEDIATE opened on the
// run's connection.
type immediateTx struct {
	*sql.Conn
	ctx  context.Context
	done bool
}

// Commit ends the transaction. A COMMIT that fails can leave it open, so a
// ROLLBACK follows it, and the transaction is closed whatever the COMMIT
// left. The answer is the COMMIT's own error.
func (t *immediateTx) Commit() error {
	t.done = true
	_, err := t.ExecContext(t.ctx, "COMMIT")
	if err != nil {
		_, _ = t.ExecContext(t.ctx, "ROLLBACK")
	}
	return err
}

// Rollback ends the transaction when it is still open.
func (t *immediateTx) Rollback() error {
	if t.done {
		return sql.ErrTxDone
	}
	t.done = true
	_, err := t.ExecContext(t.ctx, "ROLLBACK")
	return err
}
