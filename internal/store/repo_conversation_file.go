package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file files the recorded sessions into conversations and keeps the
// conversations right when turns arrive or are purged.

const (
	// questionLen is the most bytes of a conversation's question.
	questionLen = 200
	// questionScan is how much of a prompt its question is taken from.
	questionScan = 1 << 10
	// fileBatch is how many sessions one transaction of File files.
	fileBatch = 100
)

// sessionActivity is what some turns of a session, or all of them, add to
// the session's summary and to its conversation.
type sessionActivity struct {
	session, userID string
	conversation    string // "" while the session is in none
	turns           int
	firstAt, lastAt time.Time
	preview         string
	// The first prompt of the main agent among the turns: askedAt is nil when
	// there is none, and question is "" when its text is not known.
	askedID  string
	question string
	askedAt  *time.Time
}

// ask takes t for the question of a when t is a prompt of the main agent and
// older than the one a holds.
func (a *sessionActivity) ask(t ConversationTurn) {
	if t.Kind != "prompt" || t.AgentType != "" || t.AgentID != "" || a.askedAt != nil && !t.At.Before(*a.askedAt) {
		return
	}
	a.askedID, a.question, a.askedAt = t.ID, questionOf(t.Content), &t.At
}

// questionOf answers a prompt as a conversation shows it: one line of at
// most questionLen bytes. Zero bytes, which Postgres refuses, are dropped,
// and so are the bytes of a character that a cut splits.
func questionOf(text string) string {
	head := strings.ToValidUTF8(text[:min(len(text), questionScan)], "")
	line := strings.Join(strings.Fields(strings.ReplaceAll(head, "\x00", "")), " ")
	return strings.TrimSpace(strings.ToValidUTF8(line[:min(len(line), questionLen)], ""))
}

// binder collects the arguments of a query in the order in which its
// placeholders are written.
type binder struct{ args []any }

func (b *binder) ph(v any) string {
	b.args = append(b.args, v)
	return "$" + strconv.Itoa(len(b.args))
}

// in answers the placeholders of all values as the list of an IN.
func in[T any](b *binder, values []T) string {
	ph := make([]string, len(values))
	for i, v := range values {
		ph[i] = b.ph(v)
	}
	return "(" + strings.Join(ph, ", ") + ")"
}

// querier is a database or a transaction on it.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// texts reads a query that answers one text column.
func (s *sqlStore) texts(ctx context.Context, db querier, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, s.q(query), args...)
	if err != nil {
		return nil, s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, s.mapErr(rows.Err())
}

// distinct answers the texts other than "", sorted and each once.
func distinct(in []string) []string {
	out := slices.DeleteFunc(slices.Clone(in), func(v string) bool { return v == "" })
	slices.Sort(out)
	return slices.Compact(out)
}

// summarize adds the turns of a to the summary of their session. It answers
// a with the session's conversation. For a session that has none yet and
// holds turns from before a, as after an upgrade, it answers all of them,
// so the session is filed with everything that is stored.
func (r conversationRepo) summarize(ctx context.Context, tx *sql.Tx, a sessionActivity) (sessionActivity, error) {
	all := a
	var first, last scanTime
	// The timestamp CASEs run in SQL so concurrent batches for the same
	// session cannot regress last_at (sqlite's text compare is imprecise only
	// within one second against a time an older strazad wrote as RFC3339Nano
	// text, matching the store's existing ORDER BY semantics).
	err := tx.QueryRowContext(ctx, r.s.q(`INSERT INTO conversation_sessions
		(session_id, user_id, turns, first_at, last_at, preview)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (session_id) DO UPDATE SET
			turns    = conversation_sessions.turns + excluded.turns,
			user_id  = CASE WHEN excluded.user_id <> '' THEN excluded.user_id ELSE conversation_sessions.user_id END,
			first_at = CASE WHEN excluded.first_at < conversation_sessions.first_at THEN excluded.first_at ELSE conversation_sessions.first_at END,
			last_at  = CASE WHEN excluded.last_at > conversation_sessions.last_at THEN excluded.last_at ELSE conversation_sessions.last_at END,
			preview  = CASE WHEN excluded.last_at >= conversation_sessions.last_at THEN excluded.preview ELSE conversation_sessions.preview END
		RETURNING conversation_id, user_id, turns, first_at, last_at, preview`),
		a.session, a.userID, a.turns, r.s.tArg(a.firstAt), r.s.tArg(a.lastAt), a.preview).
		Scan(&all.conversation, &all.userID, &all.turns, &first, &last, &all.preview)
	if err != nil {
		return a, r.s.mapErr(err)
	}
	if all.conversation != "" || all.turns == a.turns {
		a.conversation, a.userID = all.conversation, all.userID
		return a, nil
	}
	all.firstAt, all.lastAt = first.t, last.t
	return all, r.askStored(ctx, tx, &all)
}

// mainPrompts are the conditions on a turn t that can be a question.
const mainPrompts = `t.kind = 'prompt' AND t.agent_type = '' AND t.agent_id = ''`

// askStored sets the question of a to the oldest stored prompt of the main
// agent in its session. The text of an external one is known only when it is
// the prompt that a holds already, and else the question stays empty with
// its time set, so no later prompt takes its place.
func (r conversationRepo) askStored(ctx context.Context, tx *sql.Tx, a *sessionActivity) error {
	return r.askOldest(ctx, tx, a, `FROM conversation_turns t WHERE t.session_id = $1 AND `+mainPrompts, a.session)
}

// askOldest is askStored over the turns t that from names.
func (r conversationRepo) askOldest(ctx context.Context, tx *sql.Tx, a *sessionActivity, from string, args ...any) error {
	var id, head string
	var external bool
	var at scanTime
	// substr counts characters, so the head holds at least the bytes that
	// questionOf reads.
	err := tx.QueryRowContext(ctx, r.s.q(`SELECT t.id, t.at, t.body_external, substr(t.content, 1, `+strconv.Itoa(questionScan)+`) `+
		from+` ORDER BY t.at, t.id LIMIT 1`), args...).Scan(&id, &at, &external, &head)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.askedID, a.question, a.askedAt = "", "", nil
		return nil
	case err != nil:
		return r.s.mapErr(err)
	case id == a.askedID:
		return nil
	}
	a.askedID, a.question, a.askedAt = id, "", &at.t
	if !external {
		a.question = questionOf(head)
	}
	return nil
}

// mergeConversation is how the turns of a session change the row of its
// conversation. It follows the summary's rules, so two transactions in any
// order end the same. Only an older question replaces the one that is there.
const mergeConversation = `
	first_at = CASE WHEN excluded.first_at < conversations.first_at THEN excluded.first_at ELSE conversations.first_at END,
	last_at  = CASE WHEN excluded.last_at > conversations.last_at THEN excluded.last_at ELSE conversations.last_at END,
	preview  = CASE WHEN excluded.last_at >= conversations.last_at THEN excluded.preview ELSE conversations.preview END,
	question = CASE WHEN conversations.question_at IS NULL OR excluded.question_at < conversations.question_at
		THEN excluded.question ELSE conversations.question END,
	question_at = CASE WHEN conversations.question_at IS NULL OR excluded.question_at < conversations.question_at
		THEN excluded.question_at ELSE conversations.question_at END`

// sessionKey is what decides which conversation a session belongs to.
type sessionKey struct{ user, harness, host, claimed string }

// fileActivity adds acts to the conversations of their sessions and files
// the sessions that have none. The caller holds the summary rows of all of
// them. The rows of conversations are taken after those, the known ones in
// the order of their ids and the others in the order of their keys, so a
// deadlock with another batch or with the call follower is rare. The one
// that loses it is tried again.
func (r conversationRepo) fileActivity(ctx context.Context, tx *sql.Tx, acts []sessionActivity) error {
	var known, unfiled []sessionActivity
	for _, a := range acts {
		switch {
		case a.session == "": // no session, so no conversation
		case a.conversation != "":
			known = append(known, a)
		default:
			unfiled = append(unfiled, a)
		}
	}
	slices.SortStableFunc(known, func(a, b sessionActivity) int { return cmp.Compare(a.conversation, b.conversation) })
	for len(known) > 0 {
		var err error
		if known, err = r.mergeKnown(ctx, tx, known); err != nil {
			return err
		}
	}
	if len(unfiled) == 0 {
		return nil
	}
	keys, folders, err := r.sessionKeys(ctx, tx, unfiled)
	if err != nil {
		return err
	}
	slices.SortStableFunc(unfiled, func(a, b sessionActivity) int {
		x, y := keys[a.session], keys[b.session]
		return cmp.Or(cmp.Compare(x.user, y.user), cmp.Compare(x.harness, y.harness), cmp.Compare(x.host, y.host),
			cmp.Compare(x.claimed, y.claimed), a.firstAt.Compare(b.firstAt), cmp.Compare(a.session, b.session))
	})
	for _, a := range unfiled {
		key := keys[a.session]
		target := `(id)`
		if key.claimed != "" {
			target = `(user_id, harness, host, claimed) WHERE claimed <> ''`
		}
		// The counts of the conversation do not hold the calls that the
		// session made already, so it asks for a recount.
		var id string
		if err := tx.QueryRowContext(ctx, r.s.q(`INSERT INTO conversations
			(id, user_id, harness, host, folder, claimed, question, question_at, preview, first_at, last_at, recount)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, TRUE) ON CONFLICT `+target+` DO UPDATE SET
			folder = CASE WHEN conversations.folder = '' THEN excluded.folder ELSE conversations.folder END,
			recount = TRUE,`+mergeConversation+` RETURNING id`),
			a.session, key.user, key.harness, key.host, folders[a.session], key.claimed, a.question, r.s.tArgPtr(a.askedAt),
			a.preview, r.s.tArg(a.firstAt), r.s.tArg(a.lastAt)).Scan(&id); err != nil {
			return r.s.mapErr(err)
		}
		if _, err := tx.ExecContext(ctx, r.s.q(`UPDATE conversation_sessions SET conversation_id = $1 WHERE session_id = $2`), id, a.session); err != nil {
			return r.s.mapErr(err)
		}
	}
	return nil
}

// mergeKnown adds acts, sorted by their conversation, to the rows of their
// conversations in one statement. A statement changes a row once, so of the
// acts of one conversation it takes the first and answers the others.
func (r conversationRepo) mergeKnown(ctx context.Context, tx *sql.Tx, acts []sessionActivity) ([]sessionActivity, error) {
	var b binder
	var values []string
	var later []sessionActivity
	for i, a := range acts {
		if i > 0 && a.conversation == acts[i-1].conversation {
			later = append(later, a)
			continue
		}
		values = append(values, in(&b, []any{a.conversation, a.question, r.s.tArgPtr(a.askedAt), a.preview, r.s.tArg(a.firstAt), r.s.tArg(a.lastAt)}))
	}
	// The rows are there and the insert never happens, because a purge
	// deletes a conversation only with the last session that names it.
	_, err := tx.ExecContext(ctx, r.s.q(`INSERT INTO conversations (id, question, question_at, preview, first_at, last_at)
		VALUES `+strings.Join(values, ", ")+` ON CONFLICT (id) DO UPDATE SET`+mergeConversation), b.args...)
	return later, r.s.mapErr(err)
}

// sessionKeys reads the key and the folder of each session in acts from its
// row in sessions. The user is the row's and never the turn's, so a claimed
// id joins no two users. A session whose row is gone keeps the turn's user
// and nothing else.
func (r conversationRepo) sessionKeys(ctx context.Context, tx *sql.Tx, acts []sessionActivity) (map[string]sessionKey, map[string]string, error) {
	keys, folders := map[string]sessionKey{}, map[string]string{}
	ids := make([]string, len(acts))
	for i, a := range acts {
		ids[i], keys[a.session] = a.session, sessionKey{user: a.userID}
	}
	var b binder
	query := `SELECT id, user_id, harness_name, host, folder, conversation FROM sessions WHERE id IN ` + in(&b, ids)
	rows, err := tx.QueryContext(ctx, r.s.q(query), b.args...)
	if err != nil {
		return nil, nil, r.s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, folder string
		var key sessionKey
		if err := rows.Scan(&id, &key.user, &key.harness, &key.host, &folder, &key.claimed); err != nil {
			return nil, nil, err
		}
		keys[id], folders[id] = key, folder
	}
	return keys, folders, r.s.mapErr(rows.Err())
}

func (r conversationRepo) File(ctx context.Context, limit int) (int, error) {
	total := 0
	for total < limit {
		want, n := min(limit-total, fileBatch), 0
		err := r.s.tx(ctx, func(tx *sql.Tx) error {
			if err := r.s.boundIdle(ctx, tx); err != nil {
				return err
			}
			acts, err := r.unfiled(ctx, tx, want)
			if err != nil {
				return err
			}
			for i := range acts {
				if err := r.askStored(ctx, tx, &acts[i]); err != nil {
					return err
				}
			}
			n = len(acts)
			return r.fileActivity(ctx, tx, acts)
		})
		if err != nil {
			return total, err
		}
		if total += n; n < want {
			break
		}
	}
	return total, nil
}

// unfiled takes up to limit sessions that are in no conversation, the oldest
// first. On Postgres it locks their rows and skips those another transaction
// holds, which is filing them, so replicas share the work and none waits.
func (r conversationRepo) unfiled(ctx context.Context, tx *sql.Tx, limit int) ([]sessionActivity, error) {
	query := `SELECT session_id, user_id, first_at, last_at, preview FROM conversation_sessions
		WHERE conversation_id = '' AND session_id <> '' ORDER BY first_at, session_id LIMIT $1`
	if r.s.d == dialectPostgres {
		query += ` FOR UPDATE SKIP LOCKED`
	}
	rows, err := tx.QueryContext(ctx, r.s.q(query), limit)
	if err != nil {
		return nil, r.s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	var out []sessionActivity
	for rows.Next() {
		var a sessionActivity
		var first, last scanTime
		if err := rows.Scan(&a.session, &a.userID, &first, &last, &a.preview); err != nil {
			return nil, err
		}
		a.firstAt, a.lastAt = first.t, last.t
		out = append(out, a)
	}
	return out, r.s.mapErr(rows.Err())
}

// lockRows locks the rows of table that ids name, in the order of the ids.
// sqlite's one connection already runs one transaction at a time.
func (r conversationRepo) lockRows(ctx context.Context, tx *sql.Tx, table, idCol string, ids []string) error {
	if r.s.d != dialectPostgres {
		return nil
	}
	var b binder
	query := `SELECT ` + idCol + ` FROM ` + table + ` WHERE ` + idCol + ` IN ` + in(&b, ids) + ` ORDER BY ` + idCol + ` FOR UPDATE`
	_, err := r.s.texts(ctx, tx, query, b.args...)
	return err
}

// settlePurged brings the summaries of sessions, which lost turns to a purge
// before cutoff, and their conversations up to date. A session and a
// conversation with nothing left are deleted. last_at and preview describe
// the newest turn, which a purge by age never removes ahead of older ones.
// Each read runs after its rows are locked, so it sees the turns of every
// transaction that held them before.
func (r conversationRepo) settlePurged(ctx context.Context, tx *sql.Tx, sessions []string, cutoff time.Time) error {
	if len(sessions) == 0 {
		return nil
	}
	if err := r.lockRows(ctx, tx, "conversation_sessions", "session_id", sessions); err != nil {
		return err
	}
	const turnsOf = ` FROM conversation_turns t WHERE t.session_id = conversation_sessions.session_id`
	var b binder
	these := in(&b, sessions)
	gone, err := r.s.texts(ctx, tx, `DELETE FROM conversation_sessions WHERE session_id IN `+these+`
		AND NOT EXISTS (SELECT 1`+turnsOf+`) RETURNING conversation_id`, b.args...)
	if err != nil {
		return err
	}
	left, err := r.s.texts(ctx, tx, `UPDATE conversation_sessions SET turns = (SELECT COUNT(*)`+turnsOf+`),
		first_at = COALESCE((SELECT MIN(t.at)`+turnsOf+`), first_at)
		WHERE session_id IN `+these+` RETURNING conversation_id`, b.args...)
	if err != nil {
		return err
	}
	conversations := distinct(append(gone, left...))
	if len(conversations) == 0 {
		return nil
	}
	return r.settleConversations(ctx, tx, conversations, cutoff)
}

// settleConversations is settlePurged for the conversations themselves. The
// question is read again when its turn was before cutoff, so no text of a
// purged turn lives on in it.
func (r conversationRepo) settleConversations(ctx context.Context, tx *sql.Tx, ids []string, cutoff time.Time) error {
	if err := r.lockRows(ctx, tx, "conversations", "id", ids); err != nil {
		return err
	}
	var b binder
	these := in(&b, ids)
	if _, err := tx.ExecContext(ctx, r.s.q(`DELETE FROM conversations WHERE id IN `+these+`
		AND NOT EXISTS (SELECT 1 FROM conversation_sessions cs WHERE cs.conversation_id = conversations.id)`), b.args...); err != nil {
		return r.s.mapErr(err)
	}
	firsts, err := r.firstTurns(ctx, tx, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		first, ok := firsts[id]
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, r.s.q(`UPDATE conversations SET first_at = $1, recount = TRUE WHERE id = $2`), r.s.tArg(first), id); err != nil {
			return r.s.mapErr(err)
		}
	}
	old := `SELECT id FROM conversations WHERE id IN ` + these + ` AND question_at < ` + b.ph(r.s.tArg(cutoff))
	asked, err := r.s.texts(ctx, tx, old, b.args...)
	if err != nil {
		return err
	}
	for _, id := range asked {
		// The sessions are read first and named. A join of the two tables
		// reads every turn while Postgres has no statistics of
		// conversation_id, as after the upgrade that brings the column.
		sessions, err := r.s.texts(ctx, tx, `SELECT session_id FROM conversation_sessions WHERE conversation_id = $1`, id)
		if err != nil {
			return err
		}
		var a sessionActivity
		for some := range slices.Chunk(sessions, callChunk) {
			var of sessionActivity
			var c binder
			if err := r.askOldest(ctx, tx, &of, `FROM conversation_turns t WHERE t.session_id IN `+in(&c, some)+` AND `+mainPrompts, c.args...); err != nil {
				return err
			}
			if of.askedAt != nil && (a.askedAt == nil || of.askedAt.Before(*a.askedAt)) {
				a = of
			}
		}
		if _, err := tx.ExecContext(ctx, r.s.q(`UPDATE conversations SET question = $1, question_at = $2 WHERE id = $3`),
			a.question, r.s.tArgPtr(a.askedAt), id); err != nil {
			return r.s.mapErr(err)
		}
	}
	return nil
}

// firstTurns answers the time of the first turn of each conversation in ids
// that has a session.
func (r conversationRepo) firstTurns(ctx context.Context, tx *sql.Tx, ids []string) (map[string]time.Time, error) {
	var b binder
	query := `SELECT conversation_id, MIN(first_at) FROM conversation_sessions
		WHERE conversation_id IN ` + in(&b, ids) + ` GROUP BY conversation_id`
	rows, err := tx.QueryContext(ctx, r.s.q(query), b.args...)
	if err != nil {
		return nil, r.s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var first scanTime
		if err := rows.Scan(&id, &first); err != nil {
			return nil, err
		}
		out[id] = first.t
	}
	return out, r.s.mapErr(rows.Err())
}
