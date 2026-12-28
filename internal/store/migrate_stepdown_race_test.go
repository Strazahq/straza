package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/strazahq/straza/internal/config"
)

// stepGate is the key of the advisory lock a gated step waits at, once it
// has read the database and before the rest of its file runs.
const stepGate = 7357

// gatedStore answers a Postgres store of a schema of its own at the second
// of two test migrations above the embedded ones, with the roles developer
// and writer, the person u-1 and the pending request asked. The test is
// skipped without a Postgres.
func gatedStore(t *testing.T) (sq *sqlStore, top uint, asked string) {
	t.Helper()
	dsn, _ := freshPostgresSchema(t)
	s, err := Open(config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: dsn}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	sq = s.(*sqlStore)
	top = withStepsAbove(t, sq) + 2
	if _, err := sq.MigrateTo(context.Background(), top); err != nil {
		t.Fatal(err)
	}
	seedUserIDs(t, s, "u-1")
	seedRoles(t, s, "developer", "writer")
	return sq, top, seedApproval(t, s, "hold", "pending", "set-a", "v2:call:sha256:one", now())
}

// gateFile makes the up or the down file of version, as suffix names it,
// wait at stepGate and then run body, or its own text when body is empty.
func gateFile(t *testing.T, sq *sqlStore, version uint, suffix, body string) {
	t.Helper()
	files := sq.migrations.(fstest.MapFS)
	found, err := fs.Glob(files, fmt.Sprintf("%s/%06d_*.%s.sql", sq.migrationsDir, version, suffix))
	if err != nil || len(found) != 1 {
		t.Fatalf("the %s files of migration %d are %q, %v; want one", suffix, version, found, err)
	}
	file := files[found[0]]
	plain := file.Data
	t.Cleanup(func() {
		file.Data = plain
		SetStepDownRecord(sq, nil)
	})
	if body == "" {
		body = string(plain)
	}
	file.Data = fmt.Appendf(nil, "SELECT pg_advisory_xact_lock(%d);\n%s", stepGate, body)
}

// waitForLock waits until a session waits for a lock that where describes in
// the terms of pg_locks.
func waitForLock(t *testing.T, sq *sqlStore, where string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var n int
		if err := sq.db.QueryRow(`SELECT count(*) FROM pg_locks WHERE NOT granted AND ` + where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
	}
	t.Fatalf("no session came to wait for a lock with %s", where)
}

// runGated moves sq to version, runs meanwhile while the step waits at
// stepGate, lets the step go on and answers how it ended. A meanwhile that
// ends the test lets the step end first, so that the cleanup does not wait
// for it.
func runGated(t *testing.T, sq *sqlStore, version uint, meanwhile func()) (err error) {
	t.Helper()
	ctx := context.Background()
	gate, err := sq.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	if _, err := gate.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, stepGate); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := sq.MigrateTo(ctx, version); done <- err }()
	defer func() {
		if _, e := gate.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, stepGate); e != nil {
			t.Error(e)
		}
		err = <-done
	}()
	waitForLock(t, sq, fmt.Sprintf(`locktype = 'advisory' AND objid::bigint = %d`, stepGate))
	meanwhile()
	return nil
}

// TestStepDownBesideAReplicaThatWrites pins on Postgres what a step down
// does when a strazad that was not stopped writes to a table the down file
// does not name. The record tells nothing of a write to rows the step does
// not touch. A write the step cannot pass, or a lock each waits for of the
// other, fails the step with the sentence that says to stop every replica,
// and nothing of the step and no record stays. The next run goes through.
func TestStepDownBesideAReplicaThatWrites(t *testing.T) {
	cases := []struct {
		name, down string
		meanwhile  func(t *testing.T, sq *sqlStore, asked string)
		refused    bool
		// removed is what the record of the run that goes through tells.
		removed map[string]int64
	}{
		{
			name: "rows the step does not touch",
			meanwhile: func(t *testing.T, sq *sqlStore, asked string) {
				execSQL(t, sq, `DELETE FROM roles WHERE name = 'writer'`)
				execSQL(t, sq, `UPDATE approvals SET state = 'approved' WHERE id = $1`, asked)
				seedRoles(t, sq, "late")
			},
			removed: map[string]int64{},
		},
		{
			name: "a new row under one the step deletes", down: `DELETE FROM users;`, refused: true,
			meanwhile: func(t *testing.T, sq *sqlStore, _ string) {
				if _, err := sq.Devices().Create(context.Background(), Device{UserID: "u-1", Name: "laptop"}); err != nil {
					t.Fatal(err)
				}
			},
			removed: map[string]int64{"users": 1, "devices": 1},
		},
		{
			name: "a replica that read a table and then writes to it", down: `ALTER TABLE roles ADD COLUMN extra text;`, refused: true,
			meanwhile: func(t *testing.T, sq *sqlStore, _ string) {
				ctx := context.Background()
				replica, err := sq.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				// Postgres ends a transaction whose own wait lasts longer than
				// its deadlock_timeout, so the replica's never does.
				if _, err := replica.ExecContext(ctx, `SET LOCAL deadlock_timeout = '1h'; SELECT count(*) FROM roles`); err != nil {
					t.Fatal(err)
				}
				ended := make(chan error, 1)
				go func() {
					_, err := replica.ExecContext(ctx, `UPDATE roles SET description = 'new words'`)
					_ = replica.Rollback()
					ended <- err
				}()
				t.Cleanup(func() {
					if err := <-ended; err != nil {
						t.Errorf("the replica's write ended with %v, want the step to give way", err)
					}
				})
				waitForLock(t, sq, `mode = 'RowExclusiveLock' AND relation = 'roles'::regclass`)
			},
			removed: map[string]int64{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sq, top, asked := gatedStore(t)
			gateFile(t, sq, top, "down", fmt.Sprintf("DROP TABLE step_%d; %s", top, tc.down))
			recs := &stepRecords{}
			SetStepDownRecord(sq, recs.event)
			err := runGated(t, sq, top-1, func() { tc.meanwhile(t, sq, asked) })
			if tc.refused {
				want := fmt.Sprintf("the undo of migration %d failed and was rolled back, so the database is at migration %d: "+
					"a strazad still writes to this database. Stop every replica, then run the command again", top, top)
				if err == nil || err.Error() != want {
					t.Fatalf("the step answered\n%v\nwant\n%s", err, want)
				}
				if v, dirty := schemaVersion(t, sq); v != top || dirty || !hasStepTable(t, sq, top) || len(outboxRows(t, sq)) != 0 {
					t.Errorf("after the refusal the database is at %d dirty=%v with the records %q, want %d clean, its table and no record",
						v, dirty, outboxRows(t, sq), top)
				}
				recs.got = nil
				err = runGated(t, sq, top-1, func() {})
			}
			if err != nil {
				t.Fatalf("the step with no replica in its way: %v", err)
			}
			want := []StepDown{{From: top, To: top - 1, Removed: tc.removed}}
			if !reflect.DeepEqual(recs.got, want) || len(outboxRows(t, sq)) != 1 {
				t.Errorf("the record tells %+v in %d rows, want one of %+v", recs.got, len(outboxRows(t, sq)), want)
			}
		})
	}
}

// TestReplicaWaitsForAStepDown pins on Postgres a write that a strazad which
// was not stopped sends, while a step down runs, to a table its down file
// names. The write waits until the step ends. After it, a write in the form
// of the newer schema fails, and one that the older schema knows as well
// lands there and means the same. So no row stays that the step was there to
// take away, such as a device that waits for its approval, and the record
// tells of the step alone.
func TestReplicaWaitsForAStepDown(t *testing.T) {
	const missingColumn, checkViolation = "42703", "23514"
	exec := func(query string) func(ctx context.Context, sq *sqlStore) error {
		return func(ctx context.Context, sq *sqlStore) error { _, err := sq.exec(ctx, query); return err }
	}
	keyed := func(name string) Device {
		return Device{UserID: "u-1", Name: name, KeyThumbprint: "thumbprint of " + name}
	}
	cases := []struct {
		name string
		// from is the step undone, 0 for a test migration with the down
		// file down.
		from uint
		down string
		seed func(t *testing.T, sq *sqlStore)
		// write is the replica's write, which waits for a lock on table and
		// ends with the SQLSTATE code, or lands when code is empty.
		write       func(ctx context.Context, sq *sqlStore) error
		table, code string
		// left is what the query reads after both ended.
		query   string
		left    []string
		removed map[string]int64
		roles   []string
	}{
		{
			name: "a change to a row the step deletes", down: `DELETE FROM roles;`, table: "roles",
			write: exec(`UPDATE roles SET description = 'new words' WHERE name = 'writer'`),
			query: `SELECT name FROM roles`, removed: map[string]int64{"roles": 2}, roles: []string{"developer", "writer"},
		},
		{
			name: "the deletion of a row the step deletes", down: `DELETE FROM roles;`, table: "roles",
			write: exec(`DELETE FROM roles WHERE name = 'writer'`),
			query: `SELECT name FROM roles`, removed: map[string]int64{"roles": 2}, roles: []string{"developer", "writer"},
		},
		{
			name: "a new row that the older schema knows", down: `DELETE FROM roles;`, table: "roles",
			write: func(ctx context.Context, sq *sqlStore) error {
				_, err := sq.Roles().Create(ctx, Role{Name: "late"})
				return err
			},
			query: `SELECT name FROM roles`, left: []string{"late"}, removed: map[string]int64{"roles": 2}, roles: []string{"developer", "writer"},
		},
		{
			name: "57, a new device that waits for its approval", from: 57, table: "approver_devices", code: missingColumn,
			seed: func(t *testing.T, sq *sqlStore) {
				insertStateDevice(t, sq, "u-1", "allowed phone", ApproverAllowed, now())
				insertStateDevice(t, sq, "u-1", "waiting phone", ApproverPending, now())
			},
			write: func(ctx context.Context, sq *sqlStore) error {
				_, err := sq.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-1", Name: "late phone", Platform: "android", State: ApproverPending, CreatedAt: now()})
				return err
			},
			query: `SELECT name FROM approver_devices`, left: []string{"allowed phone"}, removed: map[string]int64{"approver_devices": 1},
		},
		{
			name: "57, the approval of a waiting device", from: 57, table: "approver_devices", code: missingColumn,
			seed: func(t *testing.T, sq *sqlStore) {
				insertStateDevice(t, sq, "u-1", "waiting phone", ApproverPending, now())
			},
			write: exec(`UPDATE approver_devices SET state = 'allowed' WHERE state = 'pending'`),
			query: `SELECT name FROM approver_devices`, removed: map[string]int64{"approver_devices": 1},
		},
		{
			name: "55, a new secret of the kind service_token", from: 55, table: "credentials", code: checkViolation,
			seed: func(t *testing.T, sq *sqlStore) { seedServers(t, sq, "demo") },
			write: exec(`INSERT INTO credentials (id, app_id, scope, owner_id, kind, enc_payload, created_at)
				SELECT 'c-late', id, 'app', id, 'service_token', '\x00', now() FROM apps`),
			query: `SELECT id FROM credentials`, removed: map[string]int64{},
		},
		{
			name: "54, a new REST server", from: 54, table: "roles", code: checkViolation,
			write: func(ctx context.Context, sq *sqlStore) error {
				_, err := sq.Apps().Create(ctx, App{Name: "late-api", RuntimeKind: "rest"})
				return err
			},
			query: `SELECT name FROM apps UNION ALL SELECT name FROM roles WHERE name LIKE 'mcp-admin-%'`, removed: map[string]int64{},
		},
		{
			name: "40, a new device that is bound to a key", from: 40, table: "devices", code: missingColumn,
			seed: func(t *testing.T, sq *sqlStore) {
				for _, d := range []Device{keyed("bound laptop"), {UserID: "u-1", Name: "plain laptop"}} {
					if _, err := sq.Devices().Create(context.Background(), d); err != nil {
						t.Fatal(err)
					}
				}
			},
			write: func(ctx context.Context, sq *sqlStore) error {
				_, err := sq.Devices().Create(ctx, keyed("late laptop"))
				return err
			},
			query: `SELECT name FROM devices`, left: []string{"plain laptop"}, removed: map[string]int64{"devices": 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			sq, from, _ := gatedStore(t)
			if tc.from != 0 {
				from = tc.from
			}
			stepTo(t, sq, from)
			if tc.seed != nil {
				tc.seed(t, sq)
			}
			gateFile(t, sq, from, "down", tc.down)
			recs := &stepRecords{}
			SetStepDownRecord(sq, recs.event)
			wrote := make(chan error, 1)
			if err := runGated(t, sq, from-1, func() {
				go func() { wrote <- tc.write(ctx, sq) }()
				waitForLock(t, sq, fmt.Sprintf(`mode = 'RowExclusiveLock' AND relation = '%s'::regclass`, tc.table))
			}); err != nil {
				t.Fatalf("the step beside a replica that waits: %v", err)
			}
			err := <-wrote
			var pgErr *pgconn.PgError
			switch {
			case tc.code == "" && err != nil:
				t.Errorf("the replica's write ended with %v, want it to land", err)
			case tc.code != "" && (!errors.As(err, &pgErr) || pgErr.Code != tc.code):
				t.Errorf("the replica's write ended with %v, want the SQLSTATE %s", err, tc.code)
			}
			left, err := sq.texts(ctx, sq.db, tc.query)
			if err != nil || !slices.Equal(left, tc.left) {
				t.Errorf("%s reads %q, %v after both; want %q", tc.query, left, err, tc.left)
			}
			want := []StepDown{{From: from, To: from - 1, Removed: tc.removed, Roles: tc.roles}}
			if !reflect.DeepEqual(recs.got, want) {
				t.Errorf("the record tells %+v, want %+v", recs.got, want)
			}
		})
	}
}

// TestStepDownTakesARowUnderWay pins on Postgres that a step down waits for
// a write that is under way when it starts and then sees its row, because
// it closes the tables before it first reads: a device that waits for its
// approval, stored in a transaction that commits after the step began, is
// deleted and counted.
func TestStepDownTakesARowUnderWay(t *testing.T) {
	ctx := context.Background()
	sq, _, _ := gatedStore(t)
	stepTo(t, sq, 57)
	replica, err := sq.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = replica.Rollback() }()
	if _, err := replica.ExecContext(ctx, `INSERT INTO approver_devices (id, user_id, name, platform, state, created_at)
		VALUES ('d-1', 'u-1', 'late phone', 'android', 'pending', now())`); err != nil {
		t.Fatal(err)
	}
	recs := &stepRecords{}
	SetStepDownRecord(sq, recs.event)
	done := make(chan error, 1)
	go func() { _, err := sq.MigrateTo(ctx, 56); done <- err }()
	waitForLock(t, sq, `mode = 'ShareRowExclusiveLock' AND relation = 'approver_devices'::regclass`)
	if err := replica.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the step after the write it waited for: %v", err)
	}
	left, err := sq.texts(ctx, sq.db, `SELECT name FROM approver_devices`)
	want := []StepDown{{From: 57, To: 56, Removed: map[string]int64{"approver_devices": 1}}}
	if err != nil || len(left) != 0 || !reflect.DeepEqual(recs.got, want) {
		t.Errorf("the devices %q stay, %v, and the record tells %+v; want none and %+v", left, err, recs.got, want)
	}
}

// TestStepDownLocksWhatItsFileNames pins on Postgres which tables a step
// down closes to writers before its file runs: those of the migrations that
// the file names, in a statement or a comment, and beside them the version
// table alone. A name that no table has and a table no migration made close
// nothing. A reader of a closed table goes on.
func TestStepDownLocksWhatItsFileNames(t *testing.T) {
	cases := []struct {
		name, down string
		locked     []string
	}{
		{"no name", `SELECT 1;`, nil},
		{"a name that no table has", "-- The table no_such_table went before.\nSELECT 1;", nil},
		{"a table no migration made", `DELETE FROM someone_elses;`, nil},
		{"tables in a statement and in a comment", "-- A role keeps its users.\nDELETE FROM roles;", []string{"roles", "users"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			sq, top, _ := gatedStore(t)
			execSQL(t, sq, `CREATE TABLE someone_elses (id integer)`)
			gateFile(t, sq, top, "down", tc.down)
			SetStepDownRecord(sq, (&stepRecords{}).event)
			if err := runGated(t, sq, top-1, func() {
				got, err := sq.texts(ctx, sq.db, `SELECT c.relname::text FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
					WHERE l.granted AND l.mode = 'ShareRowExclusiveLock' AND c.relnamespace = current_schema()::regnamespace ORDER BY 1`)
				want := slices.Sorted(slices.Values(append([]string{versionTable}, tc.locked...)))
				if err != nil || !slices.Equal(got, want) {
					t.Errorf("the step holds %q closed, %v; want %q", got, err, want)
				}
				read, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				for _, table := range append([]string{"someone_elses"}, tc.locked...) {
					if _, err := sq.texts(read, sq.db, `SELECT count(*)::text FROM `+table); err != nil {
						t.Errorf("a reader of %s while the step runs: %v", table, err)
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestStepUpTakesWhatAReplicaWrote pins on Postgres that a step up reads what
// is committed when each statement starts and closes no table, since it runs
// in a rolling upgrade while older replicas write: a row that one changes in
// the meantime does not wait and does not fail the step, and the step works
// on the changed row.
func TestStepUpTakesWhatAReplicaWrote(t *testing.T) {
	sq, top, _ := gatedStore(t)
	stepTo(t, sq, top-1)
	gateFile(t, sq, top, "up", fmt.Sprintf(`UPDATE roles SET description = description || ', moved'; CREATE TABLE step_%d (id integer);`, top))
	if err := runGated(t, sq, top, func() {
		execSQL(t, sq, `UPDATE roles SET description = 'new words' WHERE name = 'writer'`)
	}); err != nil {
		t.Fatalf("the step up beside a replica that writes: %v", err)
	}
	got, err := sq.texts(context.Background(), sq.db, `SELECT description FROM roles WHERE name IN ('developer', 'writer') ORDER BY name`)
	if want := []string{", moved", "new words, moved"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the roles read %q, %v after the step up, want %q", got, err, want)
	}
}

// TestStepDownDoesNotReadUnnamedLargeTables pins on Postgres that a step
// down whose file names neither of the tables of countedIfNamed goes through
// while another session keeps every reader out of both.
func TestStepDownDoesNotReadUnnamedLargeTables(t *testing.T) {
	ctx := context.Background()
	sq, top, _ := gatedStore(t)
	closed, err := sq.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := closed.ExecContext(ctx, `LOCK TABLE `+strings.Join(countedIfNamed, ", ")+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	SetStepDownRecord(sq, (&stepRecords{}).event)
	done := make(chan error, 1)
	go func() { _, err := sq.MigrateTo(ctx, top-1); done <- err }()
	select {
	case err = <-done:
		_ = closed.Rollback()
	case <-time.After(20 * time.Second):
		_ = closed.Rollback()
		t.Errorf("the step waited for a table its file does not name, and ended with %v once it could be read", <-done)
	}
	if err != nil {
		t.Errorf("the step answered %v", err)
	}
}
