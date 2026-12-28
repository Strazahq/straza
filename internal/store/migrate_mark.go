package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// probeSchema is the schema the Postgres probe builds the tables of the
// candidate migrations in, inside a transaction that is rolled back.
const probeSchema = "straza_migration_probe"

// picture is what the tables of a database look like: one entry for each
// table, index, view and trigger by name, which holds its definition, with
// a table's columns and constraints. schema_migrations and its index are
// left out.
type picture map[string]string

// matches reports whether live looks like ref: every object ref names is in
// live as ref has it, and no object that only one of others names is in
// live. An object of live that none of them names is not looked at, so a
// table someone else put in the database blocks nothing.
func (live picture) matches(ref picture, others ...picture) bool {
	for k, v := range ref {
		if got, ok := live[k]; !ok || got != v {
			return false
		}
	}
	for _, other := range others {
		for k := range other {
			if _, inRef := ref[k]; inRef {
				continue
			}
			if _, inLive := live[k]; inLive {
				return false
			}
		}
	}
	return true
}

// rowsQueryer is a pool, a connection or a transaction.
type rowsQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// sqlitePicture reads the picture of a SQLite database from sqlite_master.
// The text of a table's CREATE statement holds its columns with type,
// nullability and default, and its constraints, and the text of an index
// its columns. An index SQLite makes for a constraint has no text and
// follows from its table's.
func sqlitePicture(ctx context.Context, q rowsQueryer) (picture, error) {
	return collectPicture(ctx, q, `SELECT type || ' ' || name, tbl_name || ': ' || sql FROM sqlite_master
		WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' AND tbl_name <> 'schema_migrations'`)
}

// postgresPicture reads the picture of the Postgres schema from the
// catalogs: for each table its columns with type, nullability, default and
// identity, and its constraints, and each index with its definition. The
// catalog functions name other objects as the search path sees them, so
// the caller sets the search path to schema alone.
func postgresPicture(ctx context.Context, q rowsQueryer, schema string) (picture, error) {
	return collectPicture(ctx, q, `
SELECT 'table ' || c.relname, 'column ' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
	|| CASE WHEN a.attnotnull THEN ' not null' ELSE '' END
	|| coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
	|| CASE WHEN a.attidentity <> '' THEN ' identity ' || a.attidentity::text ELSE '' END
	|| CASE WHEN a.attgenerated <> '' THEN ' generated ' || a.attgenerated::text ELSE '' END
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
WHERE n.nspname = $1 AND c.relkind IN ('r', 'p') AND c.relname <> 'schema_migrations'
UNION ALL
SELECT 'table ' || c.relname, 'constraint ' || con.conname || ' ' || pg_get_constraintdef(con.oid)
FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relname <> 'schema_migrations'
UNION ALL
SELECT 'index ' || i.relname, t.relname || ': ' || replace(pg_get_indexdef(i.oid), ' ON ' || quote_ident(n.nspname) || '.', ' ON ')
FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_class t ON t.oid = x.indrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
WHERE n.nspname = $1 AND t.relname <> 'schema_migrations'`, schema)
}

// collectPicture runs query, whose rows are an object and one line of it,
// and answers each object with its lines sorted, whitespace folded.
func collectPicture(ctx context.Context, q rowsQueryer, query string, args ...any) (picture, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	lines := map[string][]string{}
	for rows.Next() {
		var key, line string
		if err := rows.Scan(&key, &line); err != nil {
			return nil, err
		}
		lines[key] = append(lines[key], strings.Join(strings.Fields(line), " "))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	p := picture{}
	for k, ls := range lines {
		slices.Sort(ls)
		p[k] = strings.Join(ls, "\n")
	}
	return p, nil
}

// probe answers the picture of the live database and the pictures the
// embedded files build from the step i-1 to the newest: before the step at
// i first, empty when i is the first, then after each step. On
// SQLite they are built in a database in memory of the probe's own. On
// Postgres they are built in probeSchema inside a transaction on the run's
// connection, with the search path set for that transaction only, and the
// transaction is rolled back whatever happens.
func (r *migrationRun) probe(ctx context.Context, i int) (live picture, pics []picture, err error) {
	if r.s.d == dialectSQLite {
		if live, err = sqlitePicture(ctx, r.conn); err != nil {
			return nil, nil, err
		}
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = db.Close() }()
		db.SetMaxOpenConns(1) // one connection is one database in memory
		pics, err = r.buildPictures(ctx, db, i, func() (picture, error) { return sqlitePicture(ctx, db) })
		return live, pics, err
	}
	tx, err := r.conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+quoteIdent(r.schema)); err != nil {
		return nil, nil, err
	}
	if live, err = postgresPicture(ctx, tx, r.schema); err != nil {
		return nil, nil, err
	}
	for _, q := range []string{"CREATE SCHEMA " + quoteIdent(probeSchema), "SET LOCAL search_path TO " + quoteIdent(probeSchema)} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return nil, nil, err
		}
	}
	pics, err = r.buildPictures(ctx, tx, i, func() (picture, error) { return postgresPicture(ctx, tx, probeSchema) })
	return live, pics, err
}

// buildPictures runs the up files of the steps before index i through db
// and takes a picture, then runs each step from i to the newest and takes a
// picture after each.
func (r *migrationRun) buildPictures(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, i int, take func() (picture, error)) ([]picture, error) {
	run := func(st migrationStep) error {
		body, err := fs.ReadFile(r.s.migrations, r.s.migrationsDir+"/"+st.up)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(body)) == "" {
			return nil
		}
		if _, err := db.ExecContext(ctx, string(body)); err != nil {
			return fmt.Errorf("migration %d: %w", st.version, err)
		}
		return nil
	}
	for _, st := range r.steps[:i] {
		if err := run(st); err != nil {
			return nil, err
		}
	}
	var pics []picture
	for j := i; ; j++ {
		p, err := take()
		if err != nil {
			return nil, err
		}
		pics = append(pics, p)
		if j == len(r.steps) {
			return pics, nil
		}
		if err := run(r.steps[j]); err != nil {
			return nil, err
		}
	}
}

// markWords holds the words of a mark at a migration that its sentences
// share, for a start of strazad or for the migrate command.
type markWords struct {
	n                      uint
	outcome, cannot, again string
}

const restoreBackup = "Restore the backup taken before the upgrade"

// label names the migration a candidate stands for.
func label(st schemaState) string {
	if !st.applied {
		return "a database with no migration applied"
	}
	return fmt.Sprintf("migration %d", st.version)
}

// span names the migrations of the candidates that have one, as in "the
// migrations 42 to 44", or "migration 37" for one alone.
func span(cands []schemaState) string {
	var nums []uint
	for _, c := range cands {
		if c.applied {
			nums = append(nums, c.version)
		}
	}
	if nums[0] == nums[len(nums)-1] {
		return fmt.Sprintf("migration %d", nums[0])
	}
	return fmt.Sprintf("the migrations %d to %d", nums[0], nums[len(nums)-1])
}

// noneMatched words tables that match none of the candidates.
func (w markWords) noneMatched(cands []schemaState) error {
	none := ""
	if !cands[0].applied {
		none = " or " + label(cands[0])
	}
	return fmt.Errorf("the database is marked dirty at migration %d, and its tables match none of %s%s, so %s. %s",
		w.n, span(cands), none, w.outcome, restoreBackup)
}

// fitAlike words tables that two or more candidates fit alike, because the
// steps between them change only rows.
func (w markWords) fitAlike(matched []schemaState) error {
	var names []string
	for _, m := range matched {
		if m.applied {
			names = append(names, fmt.Sprint(m.version))
		}
	}
	alike := "migrations " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	why := "the step between them changes only rows"
	switch {
	case !matched[0].applied:
		alike = label(matched[0]) + " and migration " + strings.Join(names, " and ")
	case len(matched) > 2:
		why = "the steps between them change only rows"
	}
	return fmt.Errorf("the database is marked dirty at migration %d, and its tables fit %s alike, because %s, "+
		"so strazad cannot tell where the database stands and %s. %s", w.n, alike, why, w.cannot, restoreBackup)
}

// choose answers the candidates whose pictures, in pics by the same index,
// the live picture matches.
func choose(live picture, cands []schemaState, pics []picture) []schemaState {
	var matched []schemaState
	for j := range cands {
		others := slices.Delete(slices.Clone(pics), j, j+1)
		if live.matches(pics[j], others...) {
			matched = append(matched, cands[j])
		}
	}
	return matched
}

// settle decides from the tables where a database that an older release
// marked dirty at st.version stands, writes that version clean, logs it at
// Warn and answers it. A mark at N is left by the up step of N, so the
// database is at N-1 or N, by the down step from N+1, so it is at N or N+1,
// or by a process of a release whose lock covered one process, after
// another ran up to that release's head. So every migration from N-1 to the
// newest is a candidate, and the run settles only when the live tables
// match exactly one. It refuses a mark at a migration this binary has no
// file for, a probe it cannot build, tables that match no candidate, tables
// that fit two alike, and a mark another process moved before the write.
// onStart words the refusal for a start of strazad, else for a command.
func (r *migrationRun) settle(ctx context.Context, st schemaState, onStart bool) (schemaState, error) {
	w := markWords{n: st.version, outcome: "nothing changed", cannot: "nothing changed", again: "run the command again"}
	if onStart {
		w.outcome, w.cannot, w.again = "strazad did not start", "did not start", "start strazad again"
	}
	i, err := r.index(w.n)
	if err != nil {
		return st, fmt.Errorf("the database is marked dirty at migration %d, and this strazad has no migration %d, "+
			"so strazad cannot tell where the database stands and %s. %s", w.n, w.n, w.cannot, restoreBackup)
	}
	cands := []schemaState{{table: true}}
	if i > 0 {
		cands[0] = schemaState{table: true, applied: true, version: r.steps[i-1].version}
	}
	for _, step := range r.steps[i:] {
		cands = append(cands, schemaState{table: true, applied: true, version: step.version})
	}
	live, pics, err := r.probe(ctx, i)
	if err != nil {
		return st, fmt.Errorf("the database is marked dirty at migration %d, and strazad could not build the tables of %s to compare with it (%w), so %s. "+
			"%s, or fix what the error names and %s", w.n, span(cands), err, w.outcome, restoreBackup, w.again)
	}
	matched := choose(live, cands, pics)
	switch {
	case len(matched) == 0:
		return st, w.noneMatched(cands)
	case len(matched) > 1:
		return st, w.fitAlike(matched)
	}
	at := matched[0]
	warn := fmt.Sprintf("an earlier strazad left the database marked dirty at migration %d. Its tables match %s, ", w.n, label(at))
	switch {
	case !at.applied:
		warn += "so strazad removed the mark and went on"
	case at.version == w.n:
		warn += "so strazad cleared the mark and went on"
	case at.version < w.n:
		warn += fmt.Sprintf("so strazad set the database back to migration %d and went on", at.version)
	default:
		warn += fmt.Sprintf("so strazad set the database to migration %d and went on", at.version)
	}
	tx, err := r.beginWrite(ctx, sql.LevelDefault)
	if err != nil {
		return st, fmt.Errorf("store: clear the mark of migration %d: %w", w.n, err)
	}
	defer func() { _ = tx.Rollback() }()
	err = r.stillAt(ctx, tx, st)
	if errors.Is(err, errMoved) {
		return st, movedRefusal(fmt.Sprintf("the settling of the mark at migration %d", w.n))
	}
	if err == nil {
		err = r.writeVersion(ctx, tx, false, at)
	}
	if err != nil {
		return st, fmt.Errorf("store: clear the mark of migration %d: %w", w.n, err)
	}
	if err := tx.Commit(); err != nil {
		return st, fmt.Errorf("store: clear the mark of migration %d: %w", w.n, err)
	}
	r.s.logger().Warn(warn)
	return at, nil
}
