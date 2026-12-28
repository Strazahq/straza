package store

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// versionTable records the version of the schema in one row. Its name, its
// DDL for each dialect and its row are those golang-migrate v4.19.1 wrote
// (database/sqlite/sqlite.go and database/pgx/v5/pgx.go, ensureVersionTable
// and SetVersion), because older releases read the table. On Postgres it
// lives in the connection's current schema.
const (
	versionTable     = "schema_migrations"
	sqliteVersionDDL = `CREATE TABLE IF NOT EXISTS schema_migrations (version uint64,dirty bool);
  CREATE UNIQUE INDEX IF NOT EXISTS version_unique ON schema_migrations (version);`
	postgresVersionDDL = `CREATE TABLE IF NOT EXISTS %s (version bigint not null primary key, dirty boolean not null)`
)

// advisoryLockID answers the key of the Postgres advisory lock that guards
// the migrations of one database, schema and version table. It computes
// golang-migrate v4.19.1's GenerateAdvisoryLockId (database/util.go), so a
// strazad of an older release and this one wait for each other.
func advisoryLockID(database, schema, table string) int64 {
	const salt uint32 = 1486364155
	return int64(crc32.ChecksumIEEE([]byte(schema+"\x00"+table+"\x00"+database)) * salt)
}

// quoteIdent quotes a Postgres identifier as golang-migrate v4.19.1 quotes it.
func quoteIdent(name string) string {
	if end := strings.IndexByte(name, 0); end > -1 {
		name = name[:end]
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// migrationStep is one migration of the store's dialect: its version and
// the names of its up and its down file.
type migrationStep struct {
	version  uint
	up, down string
}

// stepFileRe is golang-migrate's pattern of a migration file name, as in
// 000037_baseline.up.sql.
var stepFileRe = regexp.MustCompile(`^([0-9]+)_(.*)\.(down|up)\.(.*)$`)

// steps answers the migrations of the store's dialect sorted by version. It
// skips a file whose name does not match, and refuses two files for one
// version and direction and a version that lacks its up or its down file.
func (s *sqlStore) steps() ([]migrationStep, error) {
	entries, err := fs.ReadDir(s.migrations, s.migrationsDir)
	if err != nil {
		return nil, fmt.Errorf("store: load embedded migrations: %w", err)
	}
	found := map[uint]*migrationStep{}
	for _, e := range entries {
		m := stepFileRe.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		n, err := strconv.ParseUint(m[1], 10, 63) // 63 bits, so the version row's bigint holds it
		if err != nil {
			return nil, fmt.Errorf("store: migration file %s: %w", e.Name(), err)
		}
		st := found[uint(n)]
		if st == nil {
			st = &migrationStep{version: uint(n)}
			found[uint(n)] = st
		}
		file := &st.up
		if m[3] == "down" {
			file = &st.down
		}
		if *file != "" {
			return nil, fmt.Errorf("store: migration %d has two %s files, %s and %s", n, m[3], *file, e.Name())
		}
		*file = e.Name()
	}
	steps := make([]migrationStep, 0, len(found))
	for _, st := range found {
		if st.up == "" || st.down == "" {
			return nil, fmt.Errorf("store: migration %d lacks its up or its down file", st.version)
		}
		steps = append(steps, *st)
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("store: no migration files in %s", s.migrationsDir)
	}
	slices.SortFunc(steps, func(a, b migrationStep) int { return cmp.Compare(a.version, b.version) })
	return steps, nil
}

// schemaState is what the version table says: whether it exists, whether
// it records a migration, which one, and whether that one is marked dirty.
type schemaState struct {
	table, applied, dirty bool
	version               uint
}

// at words where the database stands for the sentences of a run.
func (st schemaState) at() string {
	if !st.applied {
		return "has no migration applied"
	}
	return fmt.Sprintf("is at migration %d", st.version)
}

// queryer is a pool, a connection or a transaction.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// postgresNames answers the database and the current schema of the
// connection, where older releases keep the version table.
func postgresNames(ctx context.Context, q queryer) (database, schema string, err error) {
	var sch sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT current_database(), current_schema()`).Scan(&database, &sch); err != nil {
		return "", "", err
	}
	if sch.String == "" {
		return "", "", errors.New("store: the database connection has no current schema")
	}
	return database, sch.String, nil
}

// versionTableName answers the version table as a query names it: in the
// schema on Postgres, and as it is on SQLite.
func (s *sqlStore) versionTableName(schema string) string {
	if s.d == dialectPostgres {
		return quoteIdent(schema) + "." + quoteIdent(versionTable)
	}
	return versionTable
}

// migrationRun is one run of the migrations on a connection of its own. On
// Postgres the connection holds the advisory lock from before the version
// is read until the run ends. On SQLite it has foreign key enforcement off.
type migrationRun struct {
	s      *sqlStore
	conn   *sql.Conn
	steps  []migrationStep
	schema string // the current schema on Postgres
	lockID int64
	locked bool
	// broken is set when a commit did not come back, so the connection is
	// closed and not given back.
	broken bool
}

// errStoppedBefore ends a run that was asked to stop before its first step.
var errStoppedBefore = errors.New("strazad was asked to stop before it migrated the database, so nothing changed")

// connectRefusal words a Postgres database that refused the connection.
func connectRefusal(err error) error {
	return fmt.Errorf("the connection to the database failed (%w), so nothing changed. "+
		"Check that Postgres runs, that store.dsn names it and that its user and password are right, then start strazad or run the command again", err)
}

// beginMigration takes the connection of a run. On Postgres it then takes
// the advisory lock. When another session holds it, it logs that once and
// waits, bounded by ctx only. On SQLite it turns foreign key enforcement
// off, as the SQLite manual prescribes for a change that rebuilds a table
// (lang_altertable.html), because with enforcement on a DROP TABLE of a
// parent such as roles deletes through every child. The pragma does
// nothing inside a transaction, so it brackets the run, and each step
// checks the keys before it commits.
func (s *sqlStore) beginMigration(ctx context.Context, steps []migrationStep) (*migrationRun, error) {
	if ctx.Err() != nil {
		return nil, errStoppedBefore
	}
	conn, err := s.db.Conn(ctx)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, errStoppedBefore
	case err != nil && s.d == dialectPostgres:
		return nil, connectRefusal(err)
	case err != nil:
		return nil, fmt.Errorf("store: open the database for the migration: %w", err)
	}
	r := &migrationRun{s: s, conn: conn, steps: steps}
	if err := r.prepare(ctx); err != nil {
		return nil, r.end(ctx, err)
	}
	return r, nil
}

// prepare takes the lock on Postgres and turns enforcement off on SQLite.
// Only the wait for the lock reads ctx.
func (r *migrationRun) prepare(ctx context.Context) error {
	work := context.WithoutCancel(ctx)
	if r.s.d == dialectSQLite {
		if _, err := r.conn.ExecContext(work, "PRAGMA foreign_keys = OFF"); err != nil {
			return fmt.Errorf("store: migrate: foreign_keys off: %w", err)
		}
		var on int
		if err := r.conn.QueryRowContext(work, "PRAGMA foreign_keys").Scan(&on); err != nil || on != 0 {
			return fmt.Errorf("store: migrate: foreign-key enforcement still on (%d, %v); refusing to rebuild under cascade", on, err)
		}
		return nil
	}
	database, schema, err := postgresNames(work, r.conn)
	if err != nil {
		return fmt.Errorf("store: read the database and schema of the migration: %w", err)
	}
	r.schema, r.lockID = schema, advisoryLockID(database, schema, versionTable)
	var free bool
	if err := r.conn.QueryRowContext(work, `SELECT pg_try_advisory_lock($1)`, r.lockID).Scan(&free); err != nil {
		return fmt.Errorf("store: take the migration lock: %w", err)
	}
	if !free {
		r.s.logger().Info("another strazad is migrating this database, so this one waits for it")
		if _, err := r.conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, r.lockID); err != nil {
			if ctx.Err() != nil {
				return errStoppedBefore
			}
			return fmt.Errorf("store: take the migration lock: %w", err)
		}
	}
	r.locked = true
	return nil
}

// end gives the connection back to the pool, with the lock released on
// Postgres and enforcement on again on SQLite, and answers runErr, the
// run's own error. A connection that cannot be given back so is closed,
// which on Postgres also ends any lock it holds, and when the run went
// well, end answers what failed.
func (r *migrationRun) end(ctx context.Context, runErr error) error {
	ctx = context.WithoutCancel(ctx)
	drop := func(any) error { return driver.ErrBadConn }
	var err error
	switch {
	case r.broken, r.s.d == dialectPostgres && !r.locked:
		// A commit that did not come back, or a lock request that failed
		// and may still have been granted, leaves the connection in a state
		// nobody knows, so it is not given back. The run says why.
		_ = r.conn.Raw(drop)
		return runErr
	case r.s.d == dialectSQLite:
		if _, e := r.conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); e != nil {
			err = fmt.Errorf("store: migrate: foreign_keys on: %w", e)
		}
	default:
		var released bool
		if e := r.conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, r.lockID).Scan(&released); e != nil || !released {
			err = fmt.Errorf("store: release the migration lock (%v, released %v)", e, released)
		}
	}
	if err != nil {
		_ = r.conn.Raw(drop)
	} else {
		err = r.conn.Close()
	}
	if runErr != nil {
		return runErr
	}
	return err
}

// index answers the position of the step of version v.
func (r *migrationRun) index(v uint) (int, error) {
	i, ok := slices.BinarySearchFunc(r.steps, v, func(st migrationStep, v uint) int { return cmp.Compare(st.version, v) })
	if !ok {
		return 0, fmt.Errorf("store: the database is at migration %d, and this strazad has no migration %d", v, v)
	}
	return i, nil
}

// commitError is the error of a step's COMMIT, after which it is not known
// whether the step landed.
type commitError struct{ err error }

func (e commitError) Error() string { return e.err.Error() }
func (e commitError) Unwrap() error { return e.err }

// stepError words the step of migration version that failed on its way
// from st to next, undo for a down step. A step that failed before its
// commit, or whose COMMIT Postgres answered with an error, was rolled
// back, and so was one whose COMMIT failed on SQLite, which has no
// connection that can break. Any other failed commit on Postgres leaves the
// step landed or not, so the run closes its connection and says that the
// database is at one of the two. A down step that Postgres turned away as a
// serialization failure or a deadlock met another writer.
func (r *migrationRun) stepError(version uint, undo bool, st, next schemaState, err error) error {
	var ce commitError
	var pgErr *pgconn.PgError
	answered := errors.As(err, &pgErr) && cmp.Or(pgErr.SeverityUnlocalized, pgErr.Severity) == "ERROR"
	what := fmt.Sprintf("migration %d", version)
	if undo {
		what = "the undo of " + what
	}
	if errors.Is(err, errMoved) {
		return movedRefusal(what)
	}
	if undo && isBusy(err) {
		return fmt.Errorf("%s failed and was rolled back, so the database %s: a strazad still writes to this database. "+
			"Stop every replica, then run the command again", what, st.at())
	}
	// A COMMIT that fails on SQLite did not land but can leave the
	// transaction open, so that connection is closed too, which rolls it back.
	r.broken = errors.As(err, &ce) && (r.s.d == dialectSQLite || !answered)
	if r.broken && r.s.d == dialectPostgres {
		return fmt.Errorf("the connection to the database broke while %s was committed (%w), so the database %s, and nothing is half done. "+
			"The next start of strazad, or the next run of the command, goes on from where the database stands", what, ce.err, eitherAt(st, next))
	}
	return fmt.Errorf("%s failed and was rolled back, so the database %s: %w. "+
		"Start strazad or run the command again when the cause is gone. If the error stays, restore the backup taken before the upgrade", what, st.at(), err)
}

// eitherAt words a database that is at a or at b.
func eitherAt(a, b schemaState) string {
	if a.applied && b.applied {
		return fmt.Sprintf("is at migration %d or %d", min(a.version, b.version), max(a.version, b.version))
	}
	if !a.applied {
		a, b = b, a
	}
	return fmt.Sprintf("is at migration %d or has no migration applied", a.version)
}

// up applies the steps above st up to target, each in a transaction of its
// own, and answers where the database is after them. Before each step it
// reads stop, and once that is done it ends with a sentence that says where
// the database is. The steps themselves run to their end.
func (r *migrationRun) up(stop context.Context, st schemaState, target uint) (schemaState, error) {
	i := 0
	if st.applied {
		at, err := r.index(st.version)
		if err != nil {
			return st, err
		}
		i = at + 1
	}
	ctx := context.WithoutCancel(stop)
	for ; i < len(r.steps) && r.steps[i].version <= target; i++ {
		if stop.Err() != nil {
			return st, fmt.Errorf("strazad was asked to stop while it migrated the database, so the database %s now. The next start goes on from there", st.at())
		}
		next := schemaState{table: true, applied: true, version: r.steps[i].version}
		r.s.logger().Info(fmt.Sprintf("applying migration %d of %d", next.version, target))
		if err := r.step(ctx, r.steps[i].up, st, next); err != nil {
			return st, r.stepError(next.version, false, st, next, err)
		}
		st = next
	}
	return st, nil
}

// down undoes the step st is at in one transaction and answers where the
// database is after it: at the step before, or at none below the first.
func (r *migrationRun) down(ctx context.Context, st schemaState) (schemaState, error) {
	i, err := r.index(st.version)
	if err != nil {
		return st, err
	}
	next := schemaState{table: true}
	if i > 0 {
		next.applied, next.version = true, r.steps[i-1].version
	}
	r.s.logger().Info(fmt.Sprintf("undoing migration %d", st.version))
	if err := r.step(ctx, r.steps[i].down, st, next); err != nil {
		return st, r.stepError(st.version, true, st, next, err)
	}
	return next, nil
}

// step runs one migration file and records next as the version, clean, in
// one transaction, and creates the version table when from has none. On
// SQLite the foreign keys are checked before the commit, so a step that
// leaves a row pointing to no row is rolled back like a file that failed.
// A step down of a store that SetStepDownRecord gave a function also writes
// its audit record there, and one that cannot be written rolls it back. On
// Postgres a step down reads one snapshot from its first read on, so its
// record tells nothing that another writer did meanwhile, and lockNamed
// goes before that read. A step up reads what is committed, because it runs
// beside older replicas that write. A failed COMMIT answers a commitError.
func (r *migrationRun) step(ctx context.Context, file string, from, next schemaState) error {
	body, err := fs.ReadFile(r.s.migrations, r.s.migrationsDir+"/"+file)
	if err != nil {
		return err
	}
	level, undo := sql.LevelDefault, next.version < from.version
	var named []string
	if undo && r.s.d == dialectPostgres {
		level = sql.LevelRepeatableRead
		if named, err = r.namedTables(ctx, string(body)); err != nil {
			return err
		}
	}
	tx, err := r.beginWrite(ctx, level)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockNamed(ctx, tx, named); err != nil {
		return err
	}
	if err := r.stillAt(ctx, tx, from); err != nil {
		return err
	}
	const unrecorded = "its audit record could not be written: %w"
	recorded := undo && r.s.stepDown != nil
	var before holdings
	if recorded {
		if before, err = r.holdings(ctx, tx, string(body)); err != nil {
			return fmt.Errorf(unrecorded, err)
		}
	}
	if strings.TrimSpace(string(body)) != "" {
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			return err
		}
	}
	if err := r.writeVersion(ctx, tx, !from.table, next); err != nil {
		return err
	}
	if r.s.d == dialectSQLite {
		if err := foreignKeysHold(ctx, tx); err != nil {
			return err
		}
	}
	if recorded {
		if err := r.writeStepDown(ctx, tx, string(body), from, next, before); err != nil {
			return fmt.Errorf(unrecorded, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return commitError{err}
	}
	return nil
}

// writeVersion records next as the version through tx, clean: one row, or
// none for a database with no migration applied. It creates the version
// table first when create is set.
func (r *migrationRun) writeVersion(ctx context.Context, tx writeTx, create bool, next schemaState) error {
	// The schema's name goes into the SQL as it is, quoted, so the insert
	// names its placeholders for each dialect and does not go through q.
	table := r.s.versionTableName(r.schema)
	ddl, insert := sqliteVersionDDL, "INSERT INTO "+table+" (version, dirty) VALUES (?, ?)" // #nosec G202 -- a constant table name, quoted, in the connection's own schema
	if r.s.d == dialectPostgres {
		ddl, insert = fmt.Sprintf(postgresVersionDDL, table), "INSERT INTO "+table+" (version, dirty) VALUES ($1, $2)" // #nosec G202 -- as above
	}
	var stmts []string
	if create {
		stmts = append(stmts, ddl)
	}
	for _, q := range append(stmts, "DELETE FROM "+table) {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if !next.applied {
		return nil
	}
	_, err := tx.ExecContext(ctx, insert, int64(next.version), false) // #nosec G115 -- steps parses the number in 63 bits
	return err
}

// foreignKeysHold answers an error that names the first row PRAGMA
// foreign_key_check finds pointing to no row.
func foreignKeysHold(ctx context.Context, tx writeTx) error {
	row, err := danglingRow(ctx, tx)
	if err != nil {
		return fmt.Errorf("foreign key check: %w", err)
	}
	if row != "" {
		return fmt.Errorf("foreign key check failed: %s", row)
	}
	return nil
}

// foreignKeysAtStart refuses a SQLite database with a row that points to
// no row. A start that applies a step has checked inside the step, so it
// runs only when no step ran.
func (r *migrationRun) foreignKeysAtStart(ctx context.Context) error {
	row, err := danglingRow(ctx, r.conn)
	if err != nil {
		return fmt.Errorf("store: check the foreign keys: %w", err)
	}
	if row != "" {
		return fmt.Errorf("the database holds a row that points to no row: %s, so strazad did not start. "+
			"Restore the last backup taken before the damage", row)
	}
	return nil
}

// danglingRow words the first row PRAGMA foreign_key_check finds pointing
// to no row, "" when there is none.
func danglingRow(ctx context.Context, q rowsQueryer) (string, error) {
	rows, err := q.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return "", rows.Err()
	}
	var table, rowid, parent, fkid any
	if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
		return "", err
	}
	if rowid == nil {
		return fmt.Sprintf("a row of table %v points to no row of %v", table, parent), nil
	}
	return fmt.Sprintf("row %v of table %v points to no row of %v", rowid, table, parent), nil
}

// SetLogger gives st the logger its migrations write their Info lines to,
// when Open made st. A store given none logs nothing.
func SetLogger(st Store, log *slog.Logger) {
	if s, ok := st.(*sqlStore); ok {
		s.migrating.Lock()
		defer s.migrating.Unlock()
		s.log = log
	}
}

// logger answers the store's logger, or one that drops every line.
func (s *sqlStore) logger() *slog.Logger {
	if s.log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.log
}
