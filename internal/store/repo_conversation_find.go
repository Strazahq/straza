package store

import (
	"context"
	"slices"
	"strings"
	"time"
)

// This file reads the turns of the recorded conversations: a search over
// all of them, and the pages of one.

// findTurnsPerHit bounds a page of Find: it reads this many matching turns
// for each conversation asked for.
const findTurnsPerHit = 20

// A search by text reads the turns in slices, the newest first: findSlice
// turns, then twice as many, up to findSliceMost. It starts no slice once
// findBudget has passed. They are vars so tests can shrink them.
var (
	findSlice     = 2_000
	findSliceMost = 64_000
	findBudget    = 10 * time.Second
)

// turnKey names a stored turn.
type turnKey struct {
	id, conversation string
	at               scanTime
	bytes            int // of its inline text
}

func (k turnKey) cursor() Cursor { return Cursor{Value: k.at.t.Format(time.RFC3339Nano), ID: k.id} }

// beside renders the condition that a turn t lies on one side of the turn
// that c names, in the order of t.at and t.id, and nothing for an empty c.
func (r conversationRepo) beside(c Cursor, side string, b *binder) (string, error) {
	if c.ID == "" {
		return "", nil
	}
	at, err := time.Parse(time.RFC3339Nano, c.Value)
	if err != nil {
		return "", ErrBadCursor
	}
	place := ` AND (t.at, t.id)` + side
	if r.s.d == dialectSQLite {
		// An older strazad stored the time as shorter text, which is not the
		// text of the same time today. The place is the text that the turn
		// has, or the turn would come again on every next page.
		place += `(COALESCE((SELECT o.at FROM conversation_turns o WHERE o.id = ` + b.ph(c.ID) + `), ` + b.ph(r.s.tArg(at)) + `)`
	} else {
		place += `(` + b.ph(at)
	}
	return place + `, ` + b.ph(c.ID) + `)`, nil
}

// turnKeys reads a query that answers id, time, conversation and bytes of
// inline text of turns.
func (r conversationRepo) turnKeys(ctx context.Context, query string, args ...any) ([]turnKey, error) {
	rows, err := r.s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []turnKey
	for rows.Next() {
		var k turnKey
		if err := rows.Scan(&k.id, &k.at, &k.conversation, &k.bytes); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, r.s.mapErr(rows.Err())
}

// turnsOf reads the turns that keys name, in the order of keys. A turn that
// was purged since is left out.
func (r conversationRepo) turnsOf(ctx context.Context, keys []turnKey) ([]ConversationTurn, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	at := map[string]int{}
	ids := make([]string, len(keys))
	for i, k := range keys {
		ids[i], at[k.id] = k.id, i
	}
	var b binder
	query := `SELECT id, ce_id, session_id, user_id, kind, mode, content, truncated, content_hash, agent_type, agent_id, answer_at, body_external, body_hash, at
		FROM conversation_turns WHERE id IN ` + in(&b, ids)
	turns, err := r.list(ctx, query, b.args...)
	slices.SortFunc(turns, func(a, b ConversationTurn) int { return at[a.ID] - at[b.ID] })
	return turns, err
}

// findPage is a page of Find while it is read.
type findPage struct {
	limit int
	turns int // that matched
	hits  []turnKey
	seen  map[string]bool // the conversations of hits
}

// left says how many more matching turns the page takes, and 0 when it is
// full.
func (p *findPage) left() int {
	if len(p.hits) == p.limit {
		return 0
	}
	return findTurnsPerHit*p.limit - p.turns
}

// take adds matching turns, the newest first, to a page that is not full. It
// answers where the next page starts when the page is full before the last.
func (p *findPage) take(keys []turnKey) Cursor {
	for i, k := range keys {
		if p.left() == 0 {
			return keys[i-1].cursor()
		}
		p.turns++
		if !p.seen[k.conversation] {
			p.seen[k.conversation] = true
			p.hits = append(p.hits, k)
		}
	}
	return Cursor{}
}

// Find reads only Substring and ContentHash of q: f names the user and limit
// the size of the page.
func (r conversationRepo) Find(ctx context.Context, f ConversationFilter, q ConversationSearch, c Cursor, limit int) ([]ConversationHit, Cursor, error) {
	if err := checkWords(f); err != nil {
		return nil, Cursor{}, err
	}
	if q.Substring+q.ContentHash == "" || limit <= 0 {
		return nil, Cursor{}, nil
	}
	page := &findPage{limit: limit, seen: map[string]bool{}}
	var next Cursor
	var err error
	if q.Substring != "" {
		next, err = r.findText(ctx, f, q, c, page)
	} else {
		var keys []turnKey
		keys, err = r.matches(ctx, f, q, c, Cursor{}, page.left()+1)
		next = page.take(keys)
	}
	if err != nil {
		return nil, Cursor{}, err
	}
	found, err := r.hits(ctx, page.hits)
	return found, next, err
}

// findText fills page with the turns behind c that hold the text of q, slice
// by slice. One statement over all turns would join every match of a
// frequent text before it took the newest, and would answer nothing for a
// rare one until it had read them all.
func (r conversationRepo) findText(ctx context.Context, f ConversationFilter, q ConversationSearch, c Cursor, page *findPage) (Cursor, error) {
	began := time.Now()
	for n := findSlice; ; n = min(2*n, findSliceMost) {
		end, err := r.sliceEnd(ctx, f, c, n)
		if err != nil {
			return Cursor{}, err
		}
		keys, err := r.matches(ctx, f, q, c, end, page.left()+1)
		if err != nil {
			return Cursor{}, err
		}
		if next := page.take(keys); next.ID != "" {
			return next, nil
		}
		// Without an end the slice was the last one. Else the next page goes
		// on behind the last turn that was read, whether it matched or not.
		if end.ID == "" || page.left() == 0 || time.Since(began) >= findBudget {
			return end, nil
		}
		c = end
	}
}

// turnTerms renders the conditions of f on the turn t. A search by text also
// names the user on the turn, whose index then finds that user's turns.
func (r conversationRepo) turnTerms(f ConversationFilter, text bool, b *binder) string {
	w := ""
	if !f.Since.IsZero() {
		w += ` AND t.at >= ` + b.ph(r.s.tArg(f.Since))
	}
	if text && f.UserID != "" {
		w += ` AND t.user_id = ` + b.ph(f.UserID)
	}
	return w
}

// sliceEnd answers the last of the n turns behind c that a search by text
// under f reads next, and the empty cursor when no turn follows them.
func (r conversationRepo) sliceEnd(ctx context.Context, f ConversationFilter, c Cursor, n int) (Cursor, error) {
	var b binder
	query := `SELECT t.id, t.at, '', 0 FROM conversation_turns t WHERE TRUE` + r.turnTerms(f, true, &b)
	after, err := r.beside(c, ` < `, &b)
	if err != nil {
		return Cursor{}, err
	}
	query += after + ` ORDER BY t.at DESC, t.id DESC LIMIT 2 OFFSET ` + b.ph(n-1)
	keys, err := r.turnKeys(ctx, query, b.args...)
	if err != nil || len(keys) < 2 {
		return Cursor{}, err
	}
	return keys[0].cursor(), nil
}

// matches answers up to limit turns that match q in a conversation under f,
// the newest first: those behind c and, unless end is empty, down to the
// turn that end names.
func (r conversationRepo) matches(ctx context.Context, f ConversationFilter, q ConversationSearch, c, end Cursor, limit int) ([]turnKey, error) {
	var b binder
	var match []string
	if q.Substring != "" {
		match = append(match, holds("t.content", q.Substring, &b))
	}
	if q.ContentHash != "" {
		match = append(match, `t.content_hash = `+b.ph(q.ContentHash))
	}
	query := `SELECT t.id, t.at, v.id, 0 FROM conversation_turns t JOIN conversation_sessions cs ON cs.session_id = t.session_id
		JOIN conversations v ON v.id = cs.conversation_id LEFT JOIN users u ON u.id = v.user_id
		WHERE (` + strings.Join(match, ` OR `) + `)` + r.turnTerms(f, q.Substring != "", &b)
	for _, place := range []struct {
		at   Cursor
		side string
	}{{c, ` < `}, {end, ` >= `}} {
		bound, err := r.beside(place.at, place.side, &b)
		if err != nil {
			return nil, err
		}
		query += bound
	}
	query += ` AND ` + hadRow[f.Had] + r.rowTerms(f, &b) + r.userTerms(f, &b) + ` ORDER BY t.at DESC, t.id DESC LIMIT ` + b.ph(limit)
	return r.turnKeys(ctx, query, b.args...)
}

// hits reads the turns and the conversations of a page of Find.
func (r conversationRepo) hits(ctx context.Context, keys []turnKey) ([]ConversationHit, error) {
	turns, err := r.turnsOf(ctx, keys)
	if err != nil || len(turns) == 0 {
		return nil, err
	}
	conversationOf := map[string]string{}
	ids := make([]string, len(keys))
	for i, k := range keys {
		ids[i], conversationOf[k.id] = k.conversation, k.conversation
	}
	var b binder
	pick := `SELECT id FROM conversations WHERE id IN ` + in(&b, ids)
	rows, err := r.rows(ctx, pick, `v.id`, b.args...)
	if err != nil {
		return nil, err
	}
	byID := map[string]Conversation{}
	for _, c := range rows {
		byID[c.ID] = c
	}
	var out []ConversationHit
	for _, t := range turns {
		if c, ok := byID[conversationOf[t.ID]]; ok {
			out = append(out, ConversationHit{Conversation: c, Turn: t})
		}
	}
	return out, nil
}

func (r conversationRepo) Turns(ctx context.Context, conversationID string, c Cursor, limit int) ([]ConversationTurn, Cursor, time.Time, error) {
	if limit <= 0 {
		return nil, Cursor{}, time.Time{}, nil
	}
	var b binder
	query := `WITH k AS MATERIALIZED (SELECT t.id, t.at FROM conversation_sessions cs JOIN conversation_turns t ON t.session_id = cs.session_id
		WHERE cs.conversation_id = ` + b.ph(conversationID)
	after, err := r.beside(c, ` > `, &b)
	if err != nil {
		return nil, Cursor{}, time.Time{}, err
	}
	// k is read whole before it is sorted. Without that Postgres may walk all
	// recorded turns by their time to find the few of this conversation.
	query += after + `), p AS MATERIALIZED (SELECT id, at FROM k ORDER BY at, id LIMIT ` + b.ph(limit+1) + `)
		SELECT p.id, p.at, '', octet_length(t.content) FROM p JOIN conversation_turns t ON t.id = p.id ORDER BY p.at, p.id`
	keys, err := r.turnKeys(ctx, query, b.args...)
	if err != nil {
		return nil, Cursor{}, time.Time{}, err
	}
	n, bytes := 0, 0
	for n < min(limit, len(keys)) && bytes < ConversationPageBytes {
		bytes += keys[n].bytes
		n++
	}
	var next Cursor
	var until time.Time
	if n < len(keys) {
		next, until = keys[n-1].cursor(), keys[n].at.t
	}
	turns, err := r.turnsOf(ctx, keys[:n])
	return turns, next, until, err
}
