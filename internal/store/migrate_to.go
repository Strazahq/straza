package store

import (
	"context"
	"errors"
	"fmt"
)

// ErrSchemaUnchanged reports that MigrateTo found the database at the
// version it was asked for, so it moved nothing.
var ErrSchemaUnchanged = errors.New("store: the database is at that migration already")

// MigrateTo moves the schema up or down to version with the embedded
// migrations and answers the version it ends at. It moves up any distance
// and down one migration per call, and refuses a version further down
// before anything runs, because each down step can drop tables and the
// rows they hold. It refuses a version above the newest embedded migration.
// A mark that an older release left is settled from the tables first, or
// refused. It also refuses a version below the first migration, a database
// with no migration applied, and a database older than the first migration
// or ahead of the newest. A database already at version answers version and
// ErrSchemaUnchanged. A step that fails is rolled back, and MigrateTo
// answers the migration the database is at. A step down writes the audit
// record of SetStepDownRecord in its transaction, and a step up writes
// none. On Postgres ctx bounds the wait for another process's migration,
// and the steps run to their end.
func (s *sqlStore) MigrateTo(ctx context.Context, version uint) (uint, error) {
	s.migrating.Lock()
	defer s.migrating.Unlock()
	steps, err := s.steps()
	if err != nil {
		return 0, err
	}
	first, head := steps[0].version, steps[len(steps)-1].version
	switch {
	case version > head:
		return 0, fmt.Errorf("this strazad knows migrations up to %d, so it cannot move the database to %d. "+
			"Run the command with a strazad release that has migration %d", head, version, version)
	case version < first && first == head:
		return 0, fmt.Errorf("this strazad has no migration %d. Its only migration is %d, so there is no older version to move the database to", version, head)
	case version < first:
		return 0, fmt.Errorf("this strazad has no migration %d. Its migrations run from %d to %d, so name one of those", version, first, head)
	}
	r, err := s.beginMigration(ctx, steps)
	if err != nil {
		return 0, err
	}
	at, err := r.moveTo(ctx, version)
	return at, r.end(ctx, err)
}

// moveTo is the run of MigrateTo on the connection r holds. A mark it
// settles counts as a change, so a database the settling leaves at version
// answers no ErrSchemaUnchanged.
func (r *migrationRun) moveTo(ctx context.Context, version uint) (uint, error) {
	first, head := r.steps[0].version, r.steps[len(r.steps)-1].version
	// The command runs every step it set out to run, so after the lock
	// nothing reads a stop request.
	run := context.WithoutCancel(ctx)
	cur, err := r.s.readVersion(run, r.conn, r.schema)
	var unreadable *versionTableError
	switch {
	case errors.As(err, &unreadable):
		return 0, unreadable.refusal(false)
	case err != nil:
		return 0, fmt.Errorf("store: read the migration version: %w", err)
	}
	settled := cur.applied && cur.dirty
	if settled {
		if cur, err = r.settle(run, cur, false); err != nil {
			return cur.version, err
		}
	}
	switch {
	case !cur.applied:
		// A path or a DSN that names another database opens as an empty
		// one, and building a schema there would leave the real one as it
		// was while the command reported success.
		return 0, errors.New("the database has no Straza migration applied, so there is nothing to move. " +
			"Give the command the same --config, --profile, --data-dir and --store-dsn that strazad serve runs with")
	case cur.version < first:
		return cur.version, belowFirstRefusal(cur.version, first)
	case cur.version > head:
		return cur.version, fmt.Errorf("the database is at migration %d, and this strazad knows migrations up to %d, so it cannot move it. "+
			"Run the command with a strazad release that has migration %d", cur.version, head, cur.version)
	case cur.version == version && settled:
		return cur.version, nil
	case cur.version == version:
		return cur.version, ErrSchemaUnchanged
	case version+1 < cur.version:
		return cur.version, fmt.Errorf("the database is at migration %d, and the command moves it down one migration per run, "+
			"because each down step can drop tables and the rows they hold. Next run strazad migrate --to %d, with the other flags as they were",
			cur.version, cur.version-1)
	}
	if version > cur.version {
		cur, err = r.up(run, cur, version)
	} else {
		cur, err = r.down(run, cur)
	}
	return cur.version, err
}

// SchemaCurrent answers nil when the database is at the newest migration
// this binary embeds. Otherwise it answers the sentence that says where the
// database is and what to run first, for a database whose version it
// cannot read, with no migration applied, marked dirty, older than the
// first migration, behind the newest or ahead of it. It moves nothing, so
// a command that writes rows can refuse a schema its queries were not
// written for. It creates nothing, and it waits for a migration that runs on
// the same store.
func (s *sqlStore) SchemaCurrent(ctx context.Context) error {
	s.migrating.Lock()
	defer s.migrating.Unlock()
	first, head, err := s.migrationRange()
	if err != nil {
		return err
	}
	const unread = "the command could not read the migration version of the database (%w), so nothing changed. " +
		"Check that the database is reachable and that its user may read it, then run the command again"
	schema := ""
	if s.d == dialectPostgres {
		if _, schema, err = postgresNames(ctx, s.db); err != nil {
			return fmt.Errorf(unread, err)
		}
	}
	st, err := s.readVersion(ctx, s.db, schema)
	cur := st.version
	var unreadable *versionTableError
	switch {
	case errors.As(err, &unreadable):
		return unreadable.refusal(false)
	case err != nil:
		return fmt.Errorf(unread, err)
	case !st.applied:
		return errors.New("the database has no Straza migration applied, because strazad serve has not booted on it yet, so nothing changed. " +
			"If this is the right database, start strazad serve once with these settings, then run the command again. " +
			"If it is not, give the command the same --config, --profile, --data-dir and --store-dsn that strazad serve runs with")
	case st.dirty:
		return fmt.Errorf("the database is marked dirty at migration %d, so nothing changed. "+
			"One start of strazad serve with these settings clears the mark when the tables show where the database stands. Then run the command again", cur)
	case cur < first:
		return fmt.Errorf("the database is at migration %d, and this strazad's migrations start at %d, so nothing changed. "+
			"Upgrade the database with an earlier strazad release whose migrations reach %d, then run strazad migrate --to %d with this release and run the command again",
			cur, first, first, head)
	case cur > head:
		return fmt.Errorf("the database is at migration %d, and this strazad knows migrations up to %d, so nothing changed. "+
			"Run the command with a strazad release that has migration %d", cur, head, cur)
	case cur < head:
		return fmt.Errorf("the database is at migration %d, and this strazad expects migration %d, so nothing changed. "+
			"Run strazad migrate --to %d with the same flags first, then run the command again", cur, head, head)
	}
	return nil
}

// belowFirstRefusal words a database older than the first embedded
// migration, which only an earlier release can upgrade.
func belowFirstRefusal(cur, first uint) error {
	return fmt.Errorf("the database is at migration %d, and this strazad's migrations start at %d, so it cannot upgrade it. "+
		"Upgrade the database with an earlier strazad release whose migrations reach %d, then start this one", cur, first, first)
}

// migrationRange answers the first and the newest migration this binary
// embeds for the store's driver.
func (s *sqlStore) migrationRange() (first, head uint, err error) {
	steps, err := s.steps()
	if err != nil {
		return 0, 0, err
	}
	return steps[0].version, steps[len(steps)-1].version, nil
}
