package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type dialect int

const (
	dialectSQLite dialect = iota
	dialectPostgres
)

// sqlStore implements Store for both engines over database/sql. Only opening,
// migrations, and a few type encodings differ per dialect.
type sqlStore struct {
	db            *sql.DB
	d             dialect
	migrations    fs.FS  // the embedded migrations, or a test's own steps
	migrationsDir string // subdir of migrations
	log           *slog.Logger
	// migrating lets one migration run at a time on this store, so that
	// a run on Postgres waits for the advisory lock, and logs that it does,
	// only when another process holds it.
	migrating sync.Mutex
	// stepDown makes the audit record of a step down, nil for none.
	stepDown func(StepDown) (OutboxEvent, error)
}

var placeholderRe = regexp.MustCompile(`\$(\d+)`)

// q prepares a query for the dialect. The corpus is written with $1..$n used
// exactly once each, in ascending order (validated here), so the sqlite
// rewrite to ? is semantics-preserving.
func (s *sqlStore) q(query string) string {
	matches := placeholderRe.FindAllStringSubmatch(query, -1)
	for i, m := range matches {
		n, err := strconv.Atoi(m[1])
		if err != nil || n != i+1 {
			panic(fmt.Sprintf("store: query placeholders must be $1..$n in order, got %s in %q", m[0], query))
		}
	}
	if s.d == dialectSQLite {
		return placeholderRe.ReplaceAllString(query, "?")
	}
	return query
}

func (s *sqlStore) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	res, err := s.db.ExecContext(ctx, s.q(query), args...)
	return res, s.mapErr(err)
}

func (s *sqlStore) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	rows, err := s.db.QueryContext(ctx, s.q(query), args...)
	return rows, s.mapErr(err)
}

func (s *sqlStore) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.q(query), args...)
}

// mapErr converts driver-specific failures to sentinel errors.
func (s *sqlStore) mapErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	// modernc.org/sqlite: "constraint failed: UNIQUE constraint failed: ..."
	// pgx: SQLSTATE 23505 (unique_violation) appears in the message text.
	if strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "SQLSTATE 23505") {
		return fmt.Errorf("%w: %s", ErrConflict, msg)
	}
	// pgx: SQLSTATE class 22 (data exception, e.g. 22021 invalid byte
	// sequence) and 54000 (a value too long for its index entry). SQLite
	// stores the same bytes silently, so it never maps.
	if strings.Contains(msg, "SQLSTATE 22") || strings.Contains(msg, "SQLSTATE 54000") {
		return fmt.Errorf("%w: %s", ErrInvalidData, msg)
	}
	return err
}

// scanErr normalizes row-scan errors.
func scanErr(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// mustAffect converts a 0-rows-affected write into ErrNotFound.
func mustAffect(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// newID returns a UUIDv7 (time-ordered PKs).
func newID() string {
	id, err := uuid.NewV7()
	if err != nil {
		// NewV7 fails only if crypto/rand does; treat as unrecoverable.
		panic(fmt.Sprintf("store: uuidv7: %v", err))
	}
	return id.String()
}

// now returns the canonical write timestamp: UTC, microsecond precision (the
// common denominator between TIMESTAMPTZ and RFC3339 text round-trips).
func now() time.Time {
	return time.Now().UTC().Truncate(time.Microsecond)
}

// tArg encodes a time for the dialect: RFC3339 text in sqlite, native
// TIMESTAMPTZ in postgres. The sqlite text is UTC with all nine fraction
// digits, as in "10:00:00.120000000Z", so it is fixed width and sorts as
// time. A row an older strazad wrote keeps its RFC3339Nano text, which
// drops trailing zeros, so inside one second it can sort after a later
// row: "10:00:00Z" sorts after "10:00:00.500000000Z". The approval expiry
// and use window, the purge of spent proofs, the due and claim times of
// objects and the lease expiry compare through timeAfter, and the store's
// other time predicates compare the text.
func (s *sqlStore) tArg(t time.Time) any {
	if s.d == dialectSQLite {
		return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	}
	return t.UTC()
}

// timeAfter returns the SQL predicate "left > right" with both sides compared
// as points in time. On sqlite both sides go through julianday(), which reads
// the stored text in any width and rounds it to the nearest millisecond.
// Rounding never reverses the order of two times, so a left at or before
// right never passes, and a left that rounds to right's millisecond fails
// closed. A NULL or unparsable side yields NULL, which matches no row.
// Postgres compares TIMESTAMPTZ natively, to the microsecond.
func (s *sqlStore) timeAfter(left, right string) string {
	if s.d == dialectSQLite {
		return "julianday(" + left + ") > julianday(" + right + ")"
	}
	return left + " > " + right
}

func (s *sqlStore) tArgPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return s.tArg(*t)
}

// scanTime scans a non-null timestamp from either engine.
type scanTime struct{ t time.Time }

// Scan implements sql.Scanner accepting time.Time (pgx) or text (sqlite).
func (st *scanTime) Scan(v any) error {
	switch x := v.(type) {
	case time.Time:
		st.t = x.UTC()
		return nil
	case string:
		t, err := time.Parse(time.RFC3339Nano, x)
		if err != nil {
			return fmt.Errorf("store: parse time %q: %w", x, err)
		}
		st.t = t.UTC()
		return nil
	case []byte:
		return st.Scan(string(x))
	default:
		return fmt.Errorf("store: cannot scan %T into time", v)
	}
}

// scanTimePtr scans a nullable timestamp.
type scanTimePtr struct{ t *time.Time }

// Scan implements sql.Scanner.
func (st *scanTimePtr) Scan(v any) error {
	if v == nil {
		st.t = nil
		return nil
	}
	var inner scanTime
	if err := inner.Scan(v); err != nil {
		return err
	}
	st.t = &inner.t
	return nil
}

func (s *sqlStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *sqlStore) Close() error {
	return s.db.Close()
}

// Migrate applies all pending embedded migrations, each in a transaction of
// its own with its version row, and logs each at Info. A mark that an older
// release left is settled from the tables first, or refused. It refuses a
// database older than the first embedded migration, which no step here
// upgrades, and a database ahead of the newest embedded migration, each
// with the migration and the next step. A step that fails is rolled back.
// On SQLite a run that applies no step checks the foreign keys once and
// refuses a row that points to no row. ctx bounds the wait for another
// process's migration on Postgres, and a stop request ends the run after
// the step that runs.
func (s *sqlStore) Migrate(ctx context.Context) error {
	s.migrating.Lock()
	defer s.migrating.Unlock()
	steps, err := s.steps()
	if err != nil {
		return err
	}
	r, err := s.beginMigration(ctx, steps)
	if err != nil {
		return err
	}
	return r.end(ctx, r.migrate(ctx))
}

// migrate is the run of Migrate on the connection r holds.
func (r *migrationRun) migrate(ctx context.Context) error {
	first, head := r.steps[0].version, r.steps[len(r.steps)-1].version
	work := context.WithoutCancel(ctx)
	st, err := r.s.readVersion(work, r.conn, r.schema)
	var unreadable *versionTableError
	switch {
	case errors.As(err, &unreadable):
		return unreadable.refusal(true)
	case err != nil:
		return fmt.Errorf("store: read the migration version: %w", err)
	}
	if st.dirty {
		if st, err = r.settle(work, st, true); err != nil {
			return err
		}
	}
	switch {
	case st.applied && st.version < first:
		return belowFirstRefusal(st.version, first)
	case st.applied && st.version > head:
		return fmt.Errorf("the database is at migration %d, and this strazad knows migrations up to %d, so it did not start. "+
			"Start a strazad release that has migration %d. Or, to go back to this release, "+
			"first move the database down to migration %d with that newer release: strazad migrate --to moves it one migration per run",
			st.version, head, st.version, head)
	}
	after, err := r.up(ctx, st, head)
	if err != nil || after != st || r.s.d != dialectSQLite {
		return err
	}
	return r.foreignKeysAtStart(work)
}

// migrateDown reverts all migrations. Test-harness only; deliberately not on
// the Store interface.
func (s *sqlStore) migrateDown() error {
	s.migrating.Lock()
	defer s.migrating.Unlock()
	ctx := context.Background()
	steps, err := s.steps()
	if err != nil {
		return err
	}
	r, err := s.beginMigration(ctx, steps)
	if err != nil {
		return err
	}
	st, err := s.readVersion(ctx, r.conn, r.schema)
	for err == nil && st.applied && !st.dirty {
		st, err = r.down(ctx, st)
	}
	if err == nil && st.dirty {
		err = fmt.Errorf("store: the database is marked dirty at migration %d", st.version)
	}
	return r.end(ctx, err)
}

// Repo accessors: every repo is a view over the same sqlStore.

func (s *sqlStore) Users() UserRepo                 { return userRepo{s} }
func (s *sqlStore) Roles() RoleRepo                 { return roleRepo{s} }
func (s *sqlStore) Devices() DeviceRepo             { return deviceRepo{s} }
func (s *sqlStore) Sessions() SessionRepo           { return sessionRepo{s} }
func (s *sqlStore) Apps() AppRepo                   { return appRepo{s} }
func (s *sqlStore) ToolBindings() ToolBindingRepo   { return toolBindingRepo{s} }
func (s *sqlStore) Credentials() CredentialRepo     { return credentialRepo{s} }
func (s *sqlStore) Policies() PolicyRepo            { return policyRepo{s} }
func (s *sqlStore) Snapshots() SnapshotRepo         { return snapshotRepo{s} }
func (s *sqlStore) Outbox() OutboxRepo              { return outboxRepo{s} }
func (s *sqlStore) Audit() AuditRepo                { return auditRepo{s} }
func (s *sqlStore) Conversations() ConversationRepo { return conversationRepo{s} }
func (s *sqlStore) Approvals() ApprovalRepo         { return approvalRepo{s} }
func (s *sqlStore) Approvers() ApproverRepo         { return approverRepo{s} }
func (s *sqlStore) Drafts() DraftRepo               { return draftRepo{s} }
func (s *sqlStore) Revocations() RevocationRepo     { return revocationRepo{s} }
func (s *sqlStore) SigningKeys() SigningKeyRepo     { return signingKeyRepo{s} }
func (s *sqlStore) Settings() SettingsRepo          { return settingsRepo{s} }

func (s *sqlStore) AttestationHashes() AttestationRepo     { return attestationRepo{s} }
func (s *sqlStore) ConversationList() ConversationListRepo { return conversationRepo{s} }
func (s *sqlStore) SessionCalls() SessionCallRepo          { return sessionCallRepo{s} }
