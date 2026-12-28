package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// HourlyNamesPerHour is how many rows of the kinds call, catalog, result and
// approved one hour of audit_hourly holds. Apply counts a new name past it
// in the kind's ".rest" row of the hour.
const HourlyNamesPerHour = 500

// ErrHourlyCursorMoved is Apply's answer when the cursor row is missing or
// not at the seq the batch starts from. Apply wrote nothing.
var ErrHourlyCursorMoved = errors.New("store: the hourly audit cursor is not at the seq the batch starts from")

const (
	// hourlyNameBytes bounds an app or a tool name. Postgres refuses a
	// primary key entry over about 2,704 bytes, and a tool name an agent
	// sent can be as long as an approval summary.
	hourlyNameBytes = 256
	// hourlyWordBytes bounds a kind or an outcome, server words that still
	// arrive from a caller.
	hourlyWordBytes = 64
	// hourlyChunk bounds the rows of one upsert statement, 7 parameters
	// each, far inside the parameter limits of both stores.
	hourlyChunk = 1000
)

// hourlyCapped are the kinds whose names an hour holds HourlyNamesPerHour of.
var hourlyCapped = map[string]bool{"call": true, "catalog": true, "result": true, "approved": true}

type auditHourlyRepo struct{ s *sqlStore }

// AuditHourly answers the hourly audit count repo over the same sqlStore.
func (s *sqlStore) AuditHourly() AuditHourlyRepo { return auditHourlyRepo{s} }

// hourArg encodes an hour of audit_hourly. sqlite keeps hour as text in
// sinceArg's fixed-width layout, so text order is time order for every row
// and every bound, an hour-aligned one included.
func (r auditHourlyRepo) hourArg(t time.Time) any { return r.s.sinceArg(t) }

func (r auditHourlyRepo) Cursor(ctx context.Context) (HourlyCursor, error) {
	var c HourlyCursor
	var at scanTime
	err := r.s.queryRow(ctx, `SELECT seq, holds, updated_at FROM audit_hourly_cursor WHERE id = 1`).Scan(&c.Seq, &c.Holds, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return HourlyCursor{}, nil
	}
	if err != nil {
		return HourlyCursor{}, r.s.mapErr(err)
	}
	c.UpdatedAt, c.Found = at.t, true
	return c, nil
}

func (r auditHourlyRepo) Position(ctx context.Context) (HourlyCursor, error) {
	var c HourlyCursor
	var at scanTime
	err := r.s.queryRow(ctx, `SELECT seq, updated_at FROM audit_hourly_cursor WHERE id = 1`).Scan(&c.Seq, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return HourlyCursor{}, nil
	}
	if err != nil {
		return HourlyCursor{}, r.s.mapErr(err)
	}
	c.UpdatedAt, c.Found = at.t, true
	return c, nil
}

func (r auditHourlyRepo) Start(ctx context.Context, seq int64) error {
	_, err := r.s.exec(ctx, `INSERT INTO audit_hourly_cursor (id, seq, holds, updated_at, approved_seq) VALUES (1, $1, '', $2, $3)
		ON CONFLICT (id) DO NOTHING`, seq, r.s.tArg(now()), seq)
	return err
}

func (r auditHourlyRepo) Apply(ctx context.Context, from, to int64, deltas []HourlyDelta, holds string) error {
	var in hourlyFold
	for _, d := range deltas {
		in.add(cleanHourly(d))
	}
	hours := r.cappedHours(in.rows)
	return r.s.tx(ctx, func(tx *sql.Tx) error {
		// The cursor moves first. Its row lock on Postgres holds a second
		// writer from the same seq until this one ends, and that writer
		// then matches no row. approved_seq moves with seq, which the
		// database demands, so a strazad of a release that counts no
		// approved requests by tool cannot move the cursor.
		res, err := tx.ExecContext(ctx, r.s.q(`UPDATE audit_hourly_cursor SET seq = $1, holds = $2, updated_at = $3, approved_seq = $4
			WHERE id = 1 AND seq = $5`), to, strings.ReplaceAll(holds, "\x00", ""), r.s.tArg(now()), to, from)
		if err != nil {
			return r.s.mapErr(err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrHourlyCursorMoved
		}
		names, err := r.names(ctx, tx, hours)
		if err != nil {
			return err
		}
		if err := r.upsert(ctx, tx, capHourly(in.rows, names)); err != nil {
			return err
		}
		// A row of a capped kind at zero counts nothing, so it is deleted
		// and its name no longer takes a place under the cap.
		if len(hours) == 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, r.s.q(`DELETE FROM audit_hourly
			WHERE kind IN ('call', 'catalog', 'result', 'approved') AND n = 0 AND hour IN (`+hourList(len(hours))+`)`), hours...)
		return r.s.mapErr(err)
	})
}

// cappedHours answers the hours the deltas of the capped kinds touch, each
// once, encoded as hourArg encodes them.
func (r auditHourlyRepo) cappedHours(in []HourlyDelta) []any {
	var hours []any
	seen := map[int64]bool{}
	for _, d := range in {
		if !hourlyCapped[d.Kind] || seen[d.Hour.UnixNano()] {
			continue
		}
		seen[d.Hour.UnixNano()] = true
		hours = append(hours, r.hourArg(d.Hour))
	}
	return hours
}

// hourList answers the placeholders $1 to $n, joined by commas.
func hourList(n int) string {
	ph := make([]string, n)
	for i := range ph {
		ph[i] = "$" + strconv.Itoa(i+1)
	}
	return strings.Join(ph, ", ")
}

// names reads the keys of the capped kinds that exist in hours.
func (r auditHourlyRepo) names(ctx context.Context, tx *sql.Tx, hours []any) (map[hourlyKey]bool, error) {
	names := map[hourlyKey]bool{}
	if len(hours) == 0 {
		return names, nil
	}
	rows, err := tx.QueryContext(ctx, r.s.q(`SELECT kind, hour, app, tool, outcome FROM audit_hourly
		WHERE kind IN ('call', 'catalog', 'result', 'approved') AND hour IN (`+hourList(len(hours))+`)`), hours...)
	if err != nil {
		return nil, r.s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var d HourlyDelta
		var hour scanTime
		if err := rows.Scan(&d.Kind, &hour, &d.App, &d.Tool, &d.Outcome); err != nil {
			return nil, err
		}
		d.Hour = hour.t
		names[keyOfHourly(d)] = true
	}
	return names, rows.Err()
}

// capHourly answers the rows Apply adds: each delta under its own key, or
// under its kind's ".rest" key when its name is new in an hour that holds
// HourlyNamesPerHour names, and the totals of the call and catalog deltas.
// A delta below zero of a new name takes the ".rest" key whatever the hour
// holds, because the count it moves away is in that row, and a delta of
// zero of a new name is dropped. Deltas are taken in order, so the first
// new names of an hour get rows.
func capHourly(in []HourlyDelta, names map[hourlyKey]bool) []HourlyDelta {
	held := map[int64]int{}
	for k := range names {
		held[k.hour]++
	}
	var out hourlyFold
	for _, d := range in {
		h := d.Hour.UnixNano()
		switch {
		case !hourlyCapped[d.Kind] || names[keyOfHourly(d)]:
			out.add(d)
		case d.N == 0:
			continue
		case d.N > 0 && held[h] < HourlyNamesPerHour:
			held[h]++
			out.add(d)
		default:
			rest := d
			rest.Kind, rest.App, rest.Tool = d.Kind+".rest", "", ""
			out.add(rest)
		}
		total := HourlyDelta{Kind: "total", Hour: d.Hour, Outcome: d.Outcome, N: d.N, LastSeq: d.LastSeq}
		switch d.Kind {
		case "call":
			out.add(total)
		case "catalog":
			total.Outcome = "catalog"
			out.add(total)
		}
	}
	return out.rows
}

// upsert adds rows to audit_hourly, keeping the greater last_seq of a row
// that exists. rows hold each key once, which Postgres requires of one
// statement's conflicts.
func (r auditHourlyRepo) upsert(ctx context.Context, tx *sql.Tx, rows []HourlyDelta) error {
	for at := 0; at < len(rows); at += hourlyChunk {
		end := min(at+hourlyChunk, len(rows))
		values := make([]string, 0, end-at)
		args := make([]any, 0, (end-at)*7)
		for i, d := range rows[at:end] {
			b := i * 7
			values = append(values, fmt.Sprintf("($%d, $%d, $%d, $%d, $%d, $%d, $%d)", b+1, b+2, b+3, b+4, b+5, b+6, b+7))
			args = append(args, d.Kind, r.hourArg(d.Hour), d.App, d.Tool, d.Outcome, d.N, d.LastSeq)
		}
		if _, err := tx.ExecContext(ctx, r.s.q(`INSERT INTO audit_hourly (kind, hour, app, tool, outcome, n, last_seq) VALUES `+
			strings.Join(values, ", ")+` ON CONFLICT (kind, hour, app, tool, outcome) DO UPDATE SET n = audit_hourly.n + excluded.n,
			last_seq = CASE WHEN excluded.last_seq > audit_hourly.last_seq THEN excluded.last_seq ELSE audit_hourly.last_seq END`),
			args...); err != nil {
			return r.s.mapErr(err)
		}
	}
	return nil
}

// hourlyKey is the primary key of a row of audit_hourly, with the hour in
// Unix nanoseconds, so two encodings of one instant are one key.
type hourlyKey struct {
	kind               string
	hour               int64
	app, tool, outcome string
}

func keyOfHourly(d HourlyDelta) hourlyKey {
	return hourlyKey{d.Kind, d.Hour.UnixNano(), d.App, d.Tool, d.Outcome}
}

// hourlyFold holds deltas in the order their keys first came, one per key:
// a delta whose key it holds adds its N and keeps the greater LastSeq.
type hourlyFold struct {
	at   map[hourlyKey]int
	rows []HourlyDelta
}

func (f *hourlyFold) add(d HourlyDelta) {
	k := keyOfHourly(d)
	if i, ok := f.at[k]; ok {
		f.rows[i].N += d.N
		f.rows[i].LastSeq = max(f.rows[i].LastSeq, d.LastSeq)
		return
	}
	if f.at == nil {
		f.at = map[hourlyKey]int{}
	}
	f.at[k] = len(f.rows)
	f.rows = append(f.rows, d)
}

// cleanHourly makes a delta's words storable as key columns on both
// stores, so one record with an odd name never stops the count.
func cleanHourly(d HourlyDelta) HourlyDelta {
	d.Kind = cleanHourlyWord(d.Kind, hourlyWordBytes)
	d.App = cleanHourlyWord(d.App, hourlyNameBytes)
	d.Tool = cleanHourlyWord(d.Tool, hourlyNameBytes)
	d.Outcome = cleanHourlyWord(d.Outcome, hourlyWordBytes)
	d.Hour = d.Hour.UTC()
	return d
}

// HourlyName answers name as audit_hourly keeps an app or a tool, by the
// rule of cleanHourlyWord.
func HourlyName(name string) string { return cleanHourlyWord(name, hourlyNameBytes) }

// cleanHourlyWord replaces invalid UTF-8 with U+FFFD, removes NUL bytes,
// which Postgres refuses in text, and cuts s to at most limit bytes on a
// rune boundary. A cut word is a copy, so it does not keep the long one in
// memory.
func cleanHourlyWord(s string, limit int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", "")
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.Clone(s[:cut])
}

func (r auditHourlyRepo) Prune(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.s.exec(ctx, `DELETE FROM audit_hourly WHERE hour < $1`, r.hourArg(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (r auditHourlyRepo) Totals(ctx context.Context, since time.Time) ([]HourlyRow, error) {
	rows, err := r.s.query(ctx, `SELECT hour, outcome, n FROM audit_hourly
		WHERE kind = 'total' AND hour >= $1 ORDER BY hour, outcome`, r.hourArg(since))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []HourlyRow
	for rows.Next() {
		var row HourlyRow
		var hour scanTime
		if err := rows.Scan(&hour, &row.Outcome, &row.N); err != nil {
			return nil, err
		}
		row.Hour = hour.t
		out = append(out, row)
	}
	return out, rows.Err()
}

// hoursIn answers the condition of a read on the hours at or after since
// and, unless until is zero, before until, with its arguments added to
// args.
func (r auditHourlyRepo) hoursIn(args []any, since, until time.Time) (string, []any) {
	args = append(args, r.hourArg(since))
	cond := ` AND hour >= $` + strconv.Itoa(len(args))
	if !until.IsZero() {
		args = append(args, r.hourArg(until))
		cond += ` AND hour < $` + strconv.Itoa(len(args))
	}
	return cond, args
}

func (r auditHourlyRepo) Sums(ctx context.Context, kind string, since, until time.Time) (map[string]int64, error) {
	cond, args := r.hoursIn([]any{kind}, since, until)
	rows, err := r.s.query(ctx, `SELECT outcome, CAST(SUM(n) AS BIGINT) FROM audit_hourly WHERE kind = $1`+cond+` GROUP BY outcome`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var outcome string
		var n int64
		if err := rows.Scan(&outcome, &n); err != nil {
			return nil, err
		}
		out[outcome] = n
	}
	return out, rows.Err()
}

func (r auditHourlyRepo) Stopped(ctx context.Context, since, until time.Time, limit int) ([]HourlyGroup, error) {
	return r.groups(ctx, `kind = 'call' AND outcome IN ('denied', 'approval')`, since, until, limit)
}

func (r auditHourlyRepo) Approved(ctx context.Context, since, until time.Time, limit int) ([]HourlyGroup, error) {
	return r.groups(ctx, `kind = 'approved' AND (app <> '' OR tool <> '')`, since, until, limit)
}

// groups answers the rows that match by app, tool and outcome, as Stopped
// orders and bounds them.
func (r auditHourlyRepo) groups(ctx context.Context, match string, since, until time.Time, limit int) ([]HourlyGroup, error) {
	cond, args := r.hoursIn(nil, since, until)
	args = append(args, limit)
	// A group names the newest record of its rows above zero, as the walk
	// does: a row whose calls all moved away names a record not counted in
	// the group.
	rows, err := r.s.query(ctx, `SELECT app, tool, outcome, CAST(SUM(n) AS BIGINT) AS sum_n,
			MAX(CASE WHEN n > 0 THEN last_seq ELSE 0 END) FROM audit_hourly
		WHERE `+match+cond+`
		GROUP BY app, tool, outcome HAVING SUM(n) > 0
		ORDER BY sum_n DESC, app, tool, outcome LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []HourlyGroup
	for rows.Next() {
		var g HourlyGroup
		if err := rows.Scan(&g.App, &g.Tool, &g.Outcome, &g.N, &g.LastSeq); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (r auditHourlyRepo) Servers(ctx context.Context, since, until time.Time, limit int) ([]HourlyServer, error) {
	cond, args := r.hoursIn(nil, since, until)
	args = append(args, limit)
	rows, err := r.s.query(ctx, `SELECT app,
			CAST(SUM(CASE WHEN kind = 'call' THEN n ELSE 0 END) AS BIGINT) AS calls,
			CAST(SUM(CASE WHEN kind = 'call' AND outcome = 'denied' THEN n ELSE 0 END) AS BIGINT),
			CAST(SUM(CASE WHEN kind = 'result' AND outcome IN ('error', 'timeout', 'tool_error') THEN n ELSE 0 END) AS BIGINT)
		FROM audit_hourly WHERE kind IN ('call', 'result')`+cond+`
		GROUP BY app HAVING SUM(CASE WHEN kind = 'call' THEN n ELSE 0 END) > 0
		ORDER BY calls DESC, app LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []HourlyServer
	for rows.Next() {
		var sv HourlyServer
		if err := rows.Scan(&sv.App, &sv.Calls, &sv.Denied, &sv.Failed); err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, rows.Err()
}

func (r auditHourlyRepo) NamesCut(ctx context.Context, since, until time.Time) (bool, error) {
	var one int
	cond, args := r.hoursIn(nil, since, until)
	err := r.s.queryRow(ctx, `SELECT 1 FROM audit_hourly WHERE kind IN ('call.rest', 'catalog.rest', 'result.rest', 'approved.rest')`+cond+` LIMIT 1`, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, r.s.mapErr(err)
}
