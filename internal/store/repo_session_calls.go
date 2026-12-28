package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// callChunk bounds the rows of one insert of Apply, 5 parameters each,
	// and the ids that a statement names when their number has no bound of
	// its own.
	callChunk = 1000
	// callSessionBytes bounds the session of a stored call. A session id of
	// strazad has 36 bytes, so a longer one is no recorded session.
	callSessionBytes = 256
)

// sessionCallPruneBatch bounds one DELETE of Prune, as
// conversationPurgeBatch does for the turns. It is a var so tests can shrink
// it.
var sessionCallPruneBatch = 10_000

type sessionCallRepo struct{ s *sqlStore }

func (r sessionCallRepo) Cursor(ctx context.Context) (int64, bool, error) {
	var seq int64
	err := r.s.queryRow(ctx, `SELECT seq FROM session_calls_cursor WHERE id = 1`).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return seq, err == nil, r.s.mapErr(err)
}

func (r sessionCallRepo) Start(ctx context.Context, seq int64) error {
	_, err := r.s.exec(ctx, `INSERT INTO session_calls_cursor (id, seq, updated_at) VALUES (1, $1, $2)
		ON CONFLICT (id) DO NOTHING`, seq, r.s.tArg(now()))
	return err
}

func (r sessionCallRepo) Stop(ctx context.Context) error {
	_, err := r.s.exec(ctx, `DELETE FROM session_calls_cursor`)
	return err
}

func (r sessionCallRepo) Stored(ctx context.Context, after, to int64) ([]int64, error) {
	calls, err := r.made(ctx, `SELECT seq, at FROM session_calls WHERE seq > $1 AND seq <= $2 ORDER BY seq`, after, to)
	seqs := make([]int64, len(calls))
	for i, c := range calls {
		seqs[i] = c.Seq
	}
	return seqs, err
}

func (r sessionCallRepo) Waiting(ctx context.Context, since time.Time) ([]SessionCall, error) {
	rows, err := r.s.query(ctx, `SELECT seq, session_id, at, outcome, rule FROM session_calls
		WHERE rule <> '' AND at >= $1`, r.s.tArg(since))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SessionCall
	for rows.Next() {
		var c SessionCall
		var at scanTime
		if err := rows.Scan(&c.Seq, &c.SessionID, &at, &c.Outcome, &c.Rule); err != nil {
			return nil, err
		}
		c.At = at.t
		out = append(out, c)
	}
	// The order is taken here, because with it in the query sqlite walks every
	// call by seq instead of the few that wait by their index.
	slices.SortFunc(out, func(a, b SessionCall) int { return cmp.Compare(a.Seq, b.Seq) })
	return out, r.s.mapErr(rows.Err())
}

// callCounts are the three counts of a conversation, or a change to them.
type callCounts struct{ calls, denied, approvals int }

// add counts one call of outcome n times. A record that is no call counts
// nothing.
func (c *callCounts) add(outcome string, n int) {
	if outcome == "" {
		return
	}
	c.calls += n
	switch outcome {
	case CallDenied:
		c.denied += n
	case CallApproval:
		c.approvals += n
	}
}

func (r sessionCallRepo) Apply(ctx context.Context, from, to int64, calls []SessionCall, answered []int64) error {
	calls = storableCalls(calls)
	return r.s.tx(ctx, func(tx *sql.Tx) error {
		if err := r.s.boundIdle(ctx, tx); err != nil {
			return err
		}
		// The cursor moves first. Its row lock on Postgres holds a second
		// writer from the same seq until this one ends, and that writer
		// then matches no row.
		res, err := tx.ExecContext(ctx, r.s.q(`UPDATE session_calls_cursor SET seq = $1, updated_at = $2 WHERE id = 1 AND seq = $3`),
			to, r.s.tArg(now()), from)
		if err != nil {
			return r.s.mapErr(err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrCallCursorMoved
		}
		changes := map[string]*callCounts{} // by session
		change := func(session, outcome string, n int) {
			if changes[session] == nil {
				changes[session] = &callCounts{}
			}
			changes[session].add(outcome, n)
		}
		for page := range slices.Chunk(calls, callChunk) {
			if err := r.insert(ctx, tx, page, change); err != nil {
				return err
			}
		}
		// An answered request is no call any more, because the decision that
		// answered it is the call. It takes its own count back.
		for seqs := range slices.Chunk(answered, callChunk) {
			var b binder
			query := `UPDATE session_calls SET outcome = '', rule = '' WHERE rule <> '' AND seq IN ` + in(&b, seqs) + ` RETURNING session_id`
			sessions, err := r.s.texts(ctx, tx, query, b.args...)
			if err != nil {
				return err
			}
			for _, session := range sessions {
				change(session, CallApproval, -1)
			}
		}
		return r.addCounts(ctx, tx, changes)
	})
}

// storableCalls answers the calls that a conversation can hold. A session id
// that is empty, too long for its index or not text to Postgres is dropped
// with its record, because no recorded session has it and one odd record must
// not stop the job. A rule loses its zero bytes for the same reason.
func storableCalls(calls []SessionCall) []SessionCall {
	var out []SessionCall
	for _, c := range calls {
		if c.SessionID == "" || len(c.SessionID) > callSessionBytes || !utf8.ValidString(c.SessionID) || strings.Contains(c.SessionID, "\x00") {
			continue
		}
		c.Rule = strings.ReplaceAll(strings.ToValidUTF8(c.Rule, "\uFFFD"), "\x00", "")
		out = append(out, c)
	}
	return out
}

// insert stores calls and passes each one that was not stored before to
// change, so a page read again counts nothing twice.
func (r sessionCallRepo) insert(ctx context.Context, tx *sql.Tx, calls []SessionCall, change func(session, outcome string, n int)) error {
	var b binder
	values := make([]string, len(calls))
	for i, c := range calls {
		values[i] = in(&b, []any{c.Seq, c.SessionID, r.s.tArg(c.At), c.Outcome, c.Rule})
	}
	rows, err := tx.QueryContext(ctx, r.s.q(`INSERT INTO session_calls (seq, session_id, at, outcome, rule) VALUES `+
		strings.Join(values, ", ")+` ON CONFLICT (seq) DO NOTHING RETURNING session_id, outcome`), b.args...)
	if err != nil {
		return r.s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var session, outcome string
		if err := rows.Scan(&session, &outcome); err != nil {
			return err
		}
		change(session, outcome, 1)
	}
	return r.s.mapErr(rows.Err())
}

// addCounts adds the changes of each session to its conversation. A session
// that is in none is skipped, because filing it asks for a recount.
func (r sessionCallRepo) addCounts(ctx context.Context, tx *sql.Tx, changes map[string]*callCounts) error {
	var sessions []string
	for session, c := range changes {
		if *c != (callCounts{}) {
			sessions = append(sessions, session)
		}
	}
	slices.Sort(sessions)
	sums := map[string]*callCounts{} // by conversation
	for some := range slices.Chunk(sessions, callChunk) {
		if err := r.sumByConversation(ctx, tx, some, changes, sums); err != nil {
			return err
		}
	}
	var ids []string
	for id := range sums {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, r.s.q(`UPDATE conversations SET calls = calls + $1, denied = denied + $2, approvals = approvals + $3 WHERE id = $4`),
			sums[id].calls, sums[id].denied, sums[id].approvals, id); err != nil {
			return r.s.mapErr(err)
		}
	}
	return nil
}

// sumByConversation adds the changes of sessions to sums under the
// conversation of each.
func (r sessionCallRepo) sumByConversation(ctx context.Context, tx *sql.Tx, sessions []string, changes, sums map[string]*callCounts) error {
	var b binder
	query := `SELECT session_id, conversation_id FROM conversation_sessions WHERE conversation_id <> '' AND session_id IN ` + in(&b, sessions)
	rows, err := tx.QueryContext(ctx, r.s.q(query), b.args...)
	if err != nil {
		return r.s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var session, id string
		if err := rows.Scan(&session, &id); err != nil {
			return err
		}
		if sums[id] == nil {
			sums[id] = &callCounts{}
		}
		c := changes[session]
		sums[id].calls, sums[id].denied, sums[id].approvals = sums[id].calls+c.calls, sums[id].denied+c.denied, sums[id].approvals+c.approvals
	}
	return r.s.mapErr(rows.Err())
}

func (r sessionCallRepo) Recount(ctx context.Context, limit int) (int, error) {
	n := 0
	err := r.s.tx(ctx, func(tx *sql.Tx) error {
		if err := r.s.boundIdle(ctx, tx); err != nil {
			return err
		}
		// The locks come before the count: the cursor's row keeps every Apply
		// and Prune out, and a conversation's row keeps out whoever files a
		// session into it. The count is a later statement, so it sees what each
		// of them committed before the lock. Whoever waits for the lock adds to
		// the count, or asks for another one, after this commits.
		if held, err := r.holdCursor(ctx, tx); err != nil || !held {
			return err
		}
		query := `SELECT id FROM conversations WHERE recount ORDER BY id LIMIT $1`
		if r.s.d == dialectPostgres {
			// A conversation that another transaction holds keeps its mark and
			// waits for the next pass. Waiting for it here could deadlock with
			// a transaction that files sessions into several of these.
			query += ` FOR UPDATE SKIP LOCKED`
		}
		ids, err := r.s.texts(ctx, tx, query, limit)
		if err != nil || len(ids) == 0 {
			return err
		}
		var b binder
		count := `UPDATE conversations SET recount = FALSE, (calls, denied, approvals) =
			(SELECT COUNT(*), COUNT(CASE WHEN k.outcome = '` + CallDenied + `' THEN 1 END), COUNT(CASE WHEN k.outcome = '` + CallApproval + `' THEN 1 END)
				FROM conversation_sessions cs JOIN session_calls k ON k.session_id = cs.session_id
				WHERE cs.conversation_id = conversations.id AND k.outcome <> '')
			WHERE id IN ` + in(&b, ids)
		if _, err := tx.ExecContext(ctx, r.s.q(count), b.args...); err != nil {
			return r.s.mapErr(err)
		}
		n = len(ids)
		return nil
	})
	return n, err
}

// holdCursor takes the row of the cursor for the rest of tx, and answers
// false when there is none.
func (r sessionCallRepo) holdCursor(ctx context.Context, tx *sql.Tx) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE session_calls_cursor SET updated_at = updated_at WHERE id = 1`)
	if err != nil {
		return false, r.s.mapErr(err)
	}
	n, err := res.RowsAffected()
	return n != 0, err
}

func (r sessionCallRepo) Records(ctx context.Context, conversationID string, from, to time.Time, after int64, limit int) ([]AuditRecord, error) {
	var b binder
	// The seqs are read whole before they are sorted, and the records after
	// them by seq, so Postgres never walks the audit log for the few records
	// of one conversation.
	query := `WITH k AS MATERIALIZED (SELECT c.seq, c.at FROM conversation_sessions cs JOIN session_calls c ON c.session_id = cs.session_id
		WHERE cs.conversation_id = ` + b.ph(conversationID) + ` AND c.seq > ` + b.ph(after)
	if !from.IsZero() {
		query += ` AND c.at >= ` + b.ph(r.s.tArg(from))
	}
	if !to.IsZero() {
		query += ` AND c.at < ` + b.ph(r.s.tArg(to))
	}
	query += `) SELECT seq, at FROM k ORDER BY seq LIMIT ` + b.ph(limit)
	calls, err := r.made(ctx, query, b.args...)
	if err != nil || len(calls) == 0 {
		return nil, err
	}
	seqs, at := make([]int64, len(calls)), make(map[int64]time.Time, len(calls))
	for i, c := range calls {
		seqs[i], at[c.Seq] = c.Seq, c.At
	}
	var by binder
	records, err := auditRepo(r).listQuery(ctx, `SELECT `+auditCols+` FROM audit_log WHERE seq IN `+in(&by, seqs)+` ORDER BY seq`, by.args...)
	for i := range records {
		records[i].CallAt = at[records[i].Seq]
	}
	return records, err
}

// made answers the calls that query reads, a seq and a time each.
func (r sessionCallRepo) made(ctx context.Context, query string, args ...any) ([]SessionCall, error) {
	rows, err := r.s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SessionCall
	for rows.Next() {
		var c SessionCall
		var at scanTime
		if err := rows.Scan(&c.Seq, &at); err != nil {
			return nil, err
		}
		c.At = at.t
		out = append(out, c)
	}
	return out, r.s.mapErr(rows.Err())
}

func (r sessionCallRepo) Prune(ctx context.Context, before time.Time) (int64, error) {
	var last int64
	err := r.s.queryRow(ctx, `SELECT seq FROM audit_log WHERE created_at < $1 ORDER BY created_at DESC, seq DESC LIMIT 1`, r.s.tArg(before)).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, r.s.mapErr(err)
	}
	var total int64
	for n := sessionCallPruneBatch; n == sessionCallPruneBatch; total += int64(n) {
		err := r.s.tx(ctx, func(tx *sql.Tx) error {
			if err := r.s.boundIdle(ctx, tx); err != nil {
				return err
			}
			// A Recount beside this would still see the calls that go, and
			// end the mark of a conversation that is filed meanwhile.
			if _, err := r.holdCursor(ctx, tx); err != nil {
				return err
			}
			sessions, err := r.s.texts(ctx, tx, `DELETE FROM session_calls WHERE seq IN
				(SELECT seq FROM session_calls WHERE seq <= $1 ORDER BY seq LIMIT $2) RETURNING session_id`, last, sessionCallPruneBatch)
			if err != nil {
				return err
			}
			n = len(sessions)
			return r.askRecount(ctx, tx, distinct(sessions))
		})
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// askRecount asks for a recount of the conversations of sessions, which lost
// calls. The rows are taken in the order of their ids, as a batch of turns
// takes them.
func (r sessionCallRepo) askRecount(ctx context.Context, tx *sql.Tx, sessions []string) error {
	if len(sessions) == 0 {
		return nil
	}
	var b binder
	ids, err := r.s.texts(ctx, tx, `SELECT conversation_id FROM conversation_sessions WHERE session_id IN `+in(&b, sessions), b.args...)
	if err != nil {
		return err
	}
	if ids = distinct(ids); len(ids) == 0 {
		return nil
	}
	if err := conversationRepo(r).lockRows(ctx, tx, "conversations", "id", ids); err != nil {
		return err
	}
	var c binder
	_, err = tx.ExecContext(ctx, r.s.q(`UPDATE conversations SET recount = TRUE WHERE NOT recount AND id IN `+in(&c, ids)), c.args...)
	return r.s.mapErr(err)
}
