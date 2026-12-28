package store

import (
	"context"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

// StepDown is what one step down of the migrations took from the database,
// read from the rows before and after it. From and To are the migrations it
// left and reached. Removed holds, for each table that lost rows, how many.
// Apps and Roles are the names that went from those two tables, and
// Approvals the ids of the requests that were pending before the step and
// are not after it, each list sorted.
type StepDown struct {
	From, To               uint
	Removed                map[string]int64
	Apps, Roles, Approvals []string
}

// SetStepDownRecord gives st the function that makes the audit record of a
// step down, when Open made st. Each step down then writes the event the
// function answers to the outbox in the step's own transaction, so neither
// lands without the other, and the relay of whichever strazad starts on the
// database next publishes it. The function runs inside the transaction and
// must read no store. A store given none writes no record, which only tests
// want.
func SetStepDownRecord(st Store, record func(StepDown) (OutboxEvent, error)) {
	if s, ok := st.(*sqlStore); ok {
		s.migrating.Lock()
		defer s.migrating.Unlock()
		s.stepDown = record
	}
}

// uncounted are the tables the record of a step down leaves out: the audit
// trail, the outbox, the sessions, and the recorded turns with the summary
// of each session. Each can hold millions of rows, so that counting it
// twice would hold a step up, and no step down deletes a row of one or
// drops one.
var uncounted = []string{"audit_log", "events_outbox", "sessions", "conversation_turns", "conversation_sessions"}

// countedIfNamed are the conversations and the calls of the sessions, which
// grow as large, but which the undo of migration 58 drops. A step counts one
// only when its down file names it. No foreign key leads from either to
// another table, so no other delete reaches their rows. Every other table is
// counted in each step, because a foreign key can reach it unnamed.
var countedIfNamed = []string{"conversations", "session_calls"}

// madeTableRe finds the name of each table a migration file makes, under
// the name it is made with or renamed to.
var madeTableRe = regexp.MustCompile(`(?i)\b(?:CREATE TABLE(?: IF NOT EXISTS)?|RENAME TO)\s+"?(\w+)`)

// wordRe finds each word of a migration file, a table's whole name among
// them.
var wordRe = regexp.MustCompile(`\w+`)

// holdings is what the database holds at one moment of a step: the rows of
// each counted table, the names in apps and in roles, and the ids of the
// pending approval requests.
type holdings struct {
	rows                 map[string]int64
	apps, roles, pending []string
}

// madeTables answers through q the tables of the database that a migration
// made, sorted. A table someone else put in the database is left alone,
// because strazad may have no right to read or lock it and no step touches
// it.
func (r *migrationRun) madeTables(ctx context.Context, q querier) ([]string, error) {
	made := map[string]bool{}
	for _, st := range r.steps {
		up, err := fs.ReadFile(r.s.migrations, r.s.migrationsDir+"/"+st.up)
		if err != nil {
			return nil, err
		}
		for _, m := range madeTableRe.FindAllStringSubmatch(string(up), -1) {
			made[m[1]] = true
		}
	}
	query, args := `SELECT name FROM sqlite_master WHERE type = 'table'`, []any(nil)
	if r.s.d == dialectPostgres {
		query, args = `SELECT table_name FROM information_schema.tables WHERE table_schema = $1`, []any{r.schema}
	}
	live, err := r.s.texts(ctx, q, query, args...)
	live = slices.DeleteFunc(live, func(t string) bool { return !made[t] })
	slices.Sort(live)
	return live, err
}

// countedTables answers the tables that a step with the down file body
// counts.
func (r *migrationRun) countedTables(ctx context.Context, tx writeTx, body string) ([]string, error) {
	named := wordRe.FindAllString(body, -1)
	live, err := r.madeTables(ctx, tx)
	return slices.DeleteFunc(live, func(t string) bool {
		return slices.Contains(uncounted, t) || slices.Contains(countedIfNamed, t) && !slices.Contains(named, t)
	}), err
}

// namedTables answers the tables of the database that the down file body
// names, in a statement or in a comment. It reads on the run's connection
// outside of a transaction, because the read would fix the snapshot of the
// step's own.
func (r *migrationRun) namedTables(ctx context.Context, body string) ([]string, error) {
	named := wordRe.FindAllString(body, -1)
	live, err := r.madeTables(ctx, r.conn)
	return slices.DeleteFunc(live, func(t string) bool { return !slices.Contains(named, t) }), err
}

// lockNamed closes tables to every other writer until tx, a transaction of
// Postgres that has read nothing yet, ends. A down file deletes the rows an
// older strazad would misread, such as a device that waits for its approval,
// and it does not see a row that another writer adds after the first read of
// tx. With the tables closed before that read there is no such row. Readers
// go on, until the file itself alters a table. No table locks nothing.
func lockNamed(ctx context.Context, tx writeTx, tables []string) error {
	if len(tables) == 0 {
		return nil
	}
	quoted := make([]string, len(tables))
	for i, t := range tables {
		quoted[i] = quoteIdent(t)
	}
	_, err := tx.ExecContext(ctx, "LOCK TABLE "+strings.Join(quoted, ", ")+" IN SHARE ROW EXCLUSIVE MODE")
	return err
}

// holdings reads through tx what the tables that a step with the down file
// body counts hold now. A table that is not there holds nothing.
func (r *migrationRun) holdings(ctx context.Context, tx writeTx, body string) (holdings, error) {
	h := holdings{rows: map[string]int64{}}
	live, err := r.countedTables(ctx, tx, body)
	if err != nil {
		return h, err
	}
	for _, table := range live {
		var n int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+quoteIdent(table)).Scan(&n); err != nil { // #nosec G202 -- a table name of the embedded migrations, quoted
			return h, err
		}
		h.rows[table] = n
	}
	for _, list := range []struct {
		table, query string
		into         *[]string
	}{
		{"apps", `SELECT name FROM apps`, &h.apps},
		{"roles", `SELECT name FROM roles`, &h.roles},
		{"approvals", `SELECT id FROM approvals WHERE state = 'pending'`, &h.pending},
	} {
		if _, ok := h.rows[list.table]; !ok {
			continue
		}
		if *list.into, err = r.s.texts(ctx, tx, list.query); err != nil {
			return h, err
		}
	}
	return h, nil
}

// writeStepDown writes, inside tx, the record of the step from from to next
// with the down file body, which found before in the database. The record
// says what the step itself removed, so it is bounded inside the
// transaction.
func (r *migrationRun) writeStepDown(ctx context.Context, tx writeTx, body string, from, next schemaState, before holdings) error {
	after, err := r.holdings(ctx, tx, body)
	if err != nil {
		return err
	}
	d := StepDown{From: from.version, To: next.version, Removed: map[string]int64{},
		Apps: missing(before.apps, after.apps), Roles: missing(before.roles, after.roles), Approvals: missing(before.pending, after.pending)}
	for table, n := range before.rows {
		if gone := n - after.rows[table]; gone > 0 {
			d.Removed[table] = gone
		}
	}
	ev, err := r.s.stepDown(d)
	if err != nil {
		return err
	}
	ev.CE = boundRecord(ev.CE)
	return r.s.insertOutboxTx(ctx, tx, ev)
}

// missing answers the texts of before that after does not hold, sorted.
func missing(before, after []string) []string {
	held := make(map[string]bool, len(after))
	for _, v := range after {
		held[v] = true
	}
	gone := slices.DeleteFunc(slices.Clone(before), func(v string) bool { return held[v] })
	slices.Sort(gone)
	if len(gone) == 0 {
		return nil
	}
	return gone
}
