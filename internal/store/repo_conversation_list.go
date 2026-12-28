package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file lists the conversations and the users who had them. A list
// reads the conversations table and never the turns or the calls.

// conversationsFrom is where a filtered read of conversations reads from. The
// user stays joined when it is deleted, and every column of u is NULL when
// the row is gone.
const conversationsFrom = ` FROM conversations v LEFT JOIN users u ON u.id = v.user_id`

// liveConversations answers the ids of the conversations with an active
// session. It starts from the active sessions, which are few.
const liveConversations = `SELECT cs.conversation_id FROM sessions s
	JOIN conversation_sessions cs ON cs.session_id = s.id WHERE s.status = '` + SessionActive + `'`

// rowTerms renders the conditions of f on the row v of conversations, each
// as ` AND ...`. f.Had is not among them, because a list of users takes it
// for the sums of a user.
func (r conversationRepo) rowTerms(f ConversationFilter, b *binder) string {
	w := ""
	if !f.Since.IsZero() {
		w += ` AND v.last_at >= ` + b.ph(r.s.tArg(f.Since))
	}
	for _, c := range []struct{ col, value string }{{"v.user_id", f.UserID}, {"v.harness", f.Harness}, {"v.host", f.Host}, {"v.folder", f.Folder}} {
		if c.value != "" {
			w += ` AND ` + c.col + ` = ` + b.ph(c.value)
		}
	}
	return w
}

// userTerms renders the conditions of f on the row u of users.
func (r conversationRepo) userTerms(f ConversationFilter, b *binder) string {
	w, kind := "", userRepo(r).kindSQL()
	if f.Kind != "" {
		w += ` AND ` + kind + ` = ` + b.ph(f.Kind)
	}
	if f.Sponsor != "" {
		w += ` AND u.sponsor = ` + b.ph(f.Sponsor)
	}
	if f.Swarm != "" {
		w += ` AND u.swarm_id = ` + b.ph(f.Swarm)
	}
	if f.None != "" {
		w += ` AND ` + noneTerms[f.None] + ` AND ` + kind + ` <> '` + UserKindPerson + `'`
	}
	switch {
	case f.Name != "" && f.Display:
		w += ` AND (` + holds("u.username", f.Name, b) + ` OR ` + holds("u.display", f.Name, b) + `)`
	case f.Name != "":
		w += ` AND ` + holds("u.username", f.Name, b)
	}
	return w
}

// holds says that col contains text, whatever the case of either. The
// database lowers both sides, so they agree on the letters beyond ASCII,
// which sqlite, and Postgres under the C locale, leave as they are.
func holds(col, text string, b *binder) string {
	return `lower(` + col + `) LIKE lower(` + b.ph("%"+likeEscape(text)+"%") + `) ESCAPE '\'`
}

// hadRow, on a conversation, and hadSum, on a user of userSums, are the
// condition behind each word of f.Had.
var (
	hadRow = map[string]string{"": "TRUE", HadLive: `v.id IN (` + liveConversations + `)`, HadDenied: "v.denied > 0", HadApproval: "v.approvals > 0"}
	hadSum = map[string]string{"": "TRUE", HadLive: "live", HadDenied: "denied > 0", HadApproval: "approvals > 0"}
)

// noneTerms is the condition behind each word of f.None.
var noneTerms = map[string]string{"sponsor": "u.sponsor = ''", "swarm": "u.swarm_id = ''", "sponsor,swarm": "u.sponsor = '' AND u.swarm_id = ''"}

// userFields and rowFields are the columns of the fields that Values takes.
// The first are also what Groups names.
var (
	userFields = map[string]string{"sponsor": "u.sponsor", "swarm": "u.swarm_id"}
	rowFields  = map[string]string{"harness": "v.harness", "host": "v.host", "folder": "v.folder"}
)

// checkWords refuses a filter whose Had or None is a word no read knows, so
// that a typing error never lists more than was asked for.
func checkWords(f ConversationFilter) error {
	if _, ok := hadRow[f.Had]; !ok {
		return fmt.Errorf("store: conversations have no %q to filter by", f.Had)
	}
	if _, ok := noneTerms[f.None]; !ok && f.None != "" {
		return fmt.Errorf("store: conversations cannot be filtered by having no %q", f.None)
	}
	return nil
}

// conversationTerms renders all of f over conversationsFrom.
func (r conversationRepo) conversationTerms(f ConversationFilter, b *binder) string {
	return ` WHERE ` + hadRow[f.Had] + r.rowTerms(f, b) + r.userTerms(f, b)
}

// rows reads the conversations whose ids pick answers in the column id, in
// the order of order, which names the columns of v.
func (r conversationRepo) rows(ctx context.Context, pick, order string, args ...any) ([]Conversation, error) {
	rows, err := r.s.query(ctx, `WITH p AS (`+pick+`)
		SELECT v.id, v.user_id, COALESCE(u.username, ''), `+userRepo(r).kindSQL()+`, COALESCE(u.sponsor, ''), COALESCE(u.swarm_id, ''),
			v.harness, v.host, v.folder, v.question, v.preview, v.first_at, v.last_at, v.calls, v.denied, v.approvals,
			EXISTS (SELECT 1 FROM conversation_sessions cs JOIN sessions s ON s.id = cs.session_id
				WHERE cs.conversation_id = v.id AND s.status = '`+SessionActive+`')
		FROM p JOIN conversations v ON v.id = p.id LEFT JOIN users u ON u.id = v.user_id ORDER BY `+order, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Conversation
	for rows.Next() {
		var c Conversation
		var first, last scanTime
		if err := rows.Scan(&c.ID, &c.UserID, &c.Username, &c.Kind, &c.Sponsor, &c.Swarm, &c.Harness, &c.Host, &c.Folder,
			&c.Question, &c.Preview, &first, &last, &c.Calls, &c.Denied, &c.Approvals, &c.Live); err != nil {
			return nil, err
		}
		c.FirstAt, c.LastAt = first.t, last.t
		out = append(out, c)
	}
	return out, r.s.mapErr(rows.Err())
}

// fewUsers is the most users that Page names one by one. It is a var so tests
// can read the same page both ways.
var fewUsers = 200

// fewUsersOf answers the users that f's conditions on the user keep when they
// are at most fewUsers, and else false. Page names them, because the database
// cannot tell that a kind is rare. It would walk all conversations by their
// time to find the few of it. The kind person also holds the users whose row
// is gone, so it is never answered.
func (r conversationRepo) fewUsersOf(ctx context.Context, f ConversationFilter) ([]string, bool, error) {
	if f.Kind == UserKindPerson || f.Kind+f.Sponsor+f.Swarm+f.None+f.Name == "" {
		return nil, false, nil
	}
	var b binder
	query := `SELECT u.id FROM users u WHERE TRUE` + r.userTerms(f, &b) + ` LIMIT ` + b.ph(fewUsers+1)
	ids, err := r.s.texts(ctx, r.s.db, query, b.args...)
	return ids, err == nil && len(ids) <= fewUsers, err
}

func (r conversationRepo) Page(ctx context.Context, f ConversationFilter, asc bool, c Cursor, limit int) ([]Conversation, error) {
	if err := checkWords(f); err != nil {
		return nil, err
	}
	// Both columns run in one direction, so one index serves both orders.
	behind, order := ` < `, `v.last_at DESC, v.id DESC`
	if asc {
		behind, order = ` > `, `v.last_at, v.id`
	}
	users, few, err := r.fewUsersOf(ctx, f)
	if err != nil || few && len(users) == 0 {
		return nil, err
	}
	var b binder
	pick := `SELECT v.id` + conversationsFrom
	if few {
		pick += ` WHERE ` + hadRow[f.Had] + r.rowTerms(f, &b) + ` AND v.user_id IN ` + in(&b, users)
	} else {
		pick += r.conversationTerms(f, &b)
	}
	if c.ID != "" {
		at, err := time.Parse(time.RFC3339Nano, c.Value)
		if err != nil {
			return nil, ErrBadCursor
		}
		pick += ` AND (v.last_at, v.id)` + behind + `(` + b.ph(r.s.tArg(at)) + `, ` + b.ph(c.ID) + `)`
	}
	pick += ` ORDER BY ` + order + ` LIMIT ` + b.ph(limit)
	return r.rows(ctx, pick, order, b.args...)
}

func (r conversationRepo) Counts(ctx context.Context, f ConversationFilter) (HadCounts, error) {
	f.Had = ""
	if err := checkWords(f); err != nil {
		return HadCounts{}, err
	}
	var b binder
	query := `SELECT COUNT(*)`
	for _, word := range []string{HadLive, HadDenied, HadApproval} {
		query += `, COUNT(CASE WHEN ` + hadRow[word] + ` THEN 1 END)`
	}
	query += conversationsFrom + r.conversationTerms(f, &b)
	var n HadCounts
	err := r.s.queryRow(ctx, query, b.args...).Scan(&n.All, &n.Live, &n.Denied, &n.Approval)
	return n, r.s.mapErr(err)
}

// userSums opens the statement of Users, UserCounts and Groups. Its table f
// has one row for each user with a conversation under the filter, with
// f.Had ignored: n conversations, the sums of their counts, the time of the
// newest, whether one is live, and who the user is. The conversations are
// grouped before any user is joined.
func (r conversationRepo) userSums(f ConversationFilter, b *binder) string {
	return `WITH r AS (SELECT v.user_id, COUNT(*) AS n, SUM(v.denied) AS denied, SUM(v.approvals) AS approvals,
			MAX(v.last_at) AS last_at FROM conversations v WHERE TRUE` + r.rowTerms(f, b) + ` GROUP BY v.user_id),
		f AS (SELECT r.user_id, r.n, r.denied, r.approvals, r.last_at,
			r.user_id IN (SELECT v.user_id FROM conversations v WHERE ` + hadRow[HadLive] + r.rowTerms(f, b) + `) AS live,
			COALESCE(u.username, '') AS username, ` + userRepo(r).kindSQL() + ` AS kind, COALESCE(u.sponsor, '') AS sponsor, COALESCE(u.swarm_id, '') AS swarm
			FROM r LEFT JOIN users u ON u.id = r.user_id WHERE TRUE` + r.userTerms(f, b) + `)`
}

// userSorts are the columns of userSums that Users orders by.
var userSorts = map[string]string{"": "last_at", "last": "last_at", "name": "username", "sponsor": "sponsor",
	"conversations": "n", "denied": "denied", "approvals": "approvals"}

// after renders the place behind c in the order of col, whose ties go to the
// newest activity and then to the higher user id.
func (r conversationRepo) after(col string, asc bool, c UserCursor, b *binder) (string, error) {
	behind := ` < `
	if asc {
		behind = ` > `
	}
	last := r.s.tArg(c.LastAt)
	if col == "last_at" {
		if _, err := time.Parse(time.RFC3339Nano, c.Value); err != nil {
			return "", ErrBadCursor
		}
		return ` AND (last_at` + behind + b.ph(last) + ` OR (last_at = ` + b.ph(last) + ` AND user_id < ` + b.ph(c.ID) + `))`, nil
	}
	var value any = c.Value
	if col != "username" && col != "sponsor" {
		n, err := strconv.ParseInt(c.Value, 10, 64)
		if err != nil {
			return "", ErrBadCursor
		}
		value = n
	}
	return ` AND (` + col + behind + b.ph(value) + ` OR (` + col + ` = ` + b.ph(value) +
		` AND (last_at < ` + b.ph(last) + ` OR (last_at = ` + b.ph(last) + ` AND user_id < ` + b.ph(c.ID) + `))))`, nil
}

func (r conversationRepo) Users(ctx context.Context, f ConversationFilter, srt Sort, c UserCursor, limit int) ([]ConversationUser, error) {
	if err := checkWords(f); err != nil {
		return nil, err
	}
	col, ok := userSorts[srt.Key]
	if !ok {
		return nil, ErrBadSort
	}
	var b binder
	query := r.userSums(f, &b) + ` SELECT user_id, username, kind, sponsor, swarm, n, denied, approvals, last_at, live FROM f WHERE ` + hadSum[f.Had]
	if c.ID != "" {
		after, err := r.after(col, srt.Asc, c, &b)
		if err != nil {
			return nil, err
		}
		query += after
	}
	query += ` ORDER BY ` + col
	if !srt.Asc {
		query += ` DESC`
	}
	if col != "last_at" {
		query += `, last_at DESC`
	}
	query += `, user_id DESC LIMIT ` + b.ph(limit)
	users, err := r.userRows(ctx, query, b.args...)
	if err != nil || len(users) == 0 {
		return users, err
	}
	return users, r.newest(ctx, f, users)
}

func (r conversationRepo) userRows(ctx context.Context, query string, args ...any) ([]ConversationUser, error) {
	rows, err := r.s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ConversationUser
	for rows.Next() {
		var u ConversationUser
		var last scanTime
		if err := rows.Scan(&u.UserID, &u.Username, &u.Kind, &u.Sponsor, &u.Swarm, &u.Conversations, &u.Denied, &u.Approvals, &last, &u.Live); err != nil {
			return nil, err
		}
		u.LastAt = last.t
		out = append(out, u)
	}
	return out, r.s.mapErr(rows.Err())
}

// newest sets Host, Hosts and Latest of the users of one page from their
// conversations under f. It reads them for these users alone, after the
// page is known.
func (r conversationRepo) newest(ctx context.Context, f ConversationFilter, users []ConversationUser) error {
	at := map[string]int{}
	var b binder
	query := `WITH w(user_id) AS (VALUES `
	for i, u := range users {
		at[u.UserID] = i
		if i > 0 {
			query += `, `
		}
		query += `(` + b.ph(u.UserID) + `)`
	}
	query += `), q AS MATERIALIZED (SELECT w.user_id,
			(SELECT v.id FROM conversations v WHERE v.user_id = w.user_id` + r.rowTerms(f, &b) + ` ORDER BY v.last_at DESC, v.id DESC LIMIT 1) AS newest,
			(SELECT COUNT(DISTINCT v.host) FROM conversations v WHERE v.user_id = w.user_id AND v.host <> ''` + r.rowTerms(f, &b) + `) AS hosts FROM w)
		SELECT q.user_id, q.hosts, v.host, v.question, v.preview FROM q JOIN conversations v ON v.id = q.newest`
	rows, err := r.s.query(ctx, query, b.args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, host, question, preview string
		var hosts int
		if err := rows.Scan(&id, &hosts, &host, &question, &preview); err != nil {
			return err
		}
		u := &users[at[id]]
		u.Host, u.Hosts, u.Latest = host, hosts, cmp.Or(question, preview)
	}
	return r.s.mapErr(rows.Err())
}

func (r conversationRepo) UserCounts(ctx context.Context, f ConversationFilter) (HadCounts, int, error) {
	if err := checkWords(f); err != nil {
		return HadCounts{}, 0, err
	}
	var b binder
	query := r.userSums(f, &b) + ` SELECT COUNT(*), COUNT(CASE WHEN live THEN 1 END), COUNT(CASE WHEN denied > 0 THEN 1 END),
		COUNT(CASE WHEN approvals > 0 THEN 1 END), CAST(COALESCE(SUM(CASE WHEN ` + hadSum[f.Had] + ` THEN n END), 0) AS BIGINT) FROM f`
	var n HadCounts
	var conversations int
	err := r.s.queryRow(ctx, query, b.args...).Scan(&n.All, &n.Live, &n.Denied, &n.Approval, &conversations)
	return n, conversations, r.s.mapErr(err)
}

func (r conversationRepo) Groups(ctx context.Context, f ConversationFilter, by string, limit int) ([]ConversationGroup, int, error) {
	if err := checkWords(f); err != nil {
		return nil, 0, err
	}
	if userFields[by] == "" {
		return nil, 0, fmt.Errorf("store: conversations cannot be grouped by %q", by)
	}
	var b binder
	query := r.userSums(f, &b) + `, g AS (SELECT ` + by + ` AS name, CASE WHEN ` + by + ` = '' THEN kind ELSE '' END AS of_kind, COUNT(*) AS users,
			COUNT(CASE WHEN live THEN 1 END) AS live, SUM(n) AS n, SUM(denied) AS denied, SUM(approvals) AS approvals
			FROM f WHERE ` + hadSum[f.Had] + ` GROUP BY 1, 2)
		SELECT name, of_kind, users, live, CAST(n AS BIGINT), CAST(denied AS BIGINT), CAST(approvals AS BIGINT), COUNT(*) OVER ()
		FROM g ORDER BY n DESC, name, of_kind LIMIT ` + b.ph(limit)
	rows, err := r.s.query(ctx, query, b.args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []ConversationGroup
	total := 0
	for rows.Next() {
		var g ConversationGroup
		if err := rows.Scan(&g.Name, &g.Kind, &g.Users, &g.Live, &g.Conversations, &g.Denied, &g.Approvals, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, g)
	}
	return out, total, r.s.mapErr(rows.Err())
}

// withoutField answers f without what it asks of field.
func withoutField(f ConversationFilter, field string) ConversationFilter {
	*map[string]*string{"sponsor": &f.Sponsor, "swarm": &f.Swarm, "harness": &f.Harness, "host": &f.Host, "folder": &f.Folder}[field] = ""
	f.None = strings.Trim(strings.Replace(f.None, field, "", 1), ",")
	return f
}

func (r conversationRepo) Values(ctx context.Context, f ConversationFilter, field, find string, limit int) ([]ValueCount, int, error) {
	if err := checkWords(f); err != nil {
		return nil, 0, err
	}
	col := userFields[field] + rowFields[field]
	if col == "" {
		return nil, 0, fmt.Errorf("store: conversations have no field %q", field)
	}
	f = withoutField(f, field)
	var b binder
	query := `WITH `
	if userFields[field] != "" {
		// The conversations are summed by user first, so each user is joined
		// once and not for every conversation.
		query += `r AS (SELECT v.user_id, COUNT(*) AS n FROM conversations v WHERE ` + hadRow[f.Had] + r.rowTerms(f, &b) + ` GROUP BY v.user_id),
			g AS (SELECT ` + col + ` AS value, SUM(r.n) AS n FROM r JOIN users u ON u.id = r.user_id
			WHERE TRUE` + r.userTerms(f, &b)
	} else {
		query += `g AS (SELECT ` + col + ` AS value, COUNT(*) AS n` + conversationsFrom + r.conversationTerms(f, &b)
	}
	query += ` AND ` + col + ` <> ''`
	if find != "" {
		query += ` AND ` + holds(col, find, &b)
	}
	query += ` GROUP BY 1) SELECT value, CAST(n AS BIGINT), COUNT(*) OVER () FROM g ORDER BY n DESC, value LIMIT ` + b.ph(limit)
	rows, err := r.s.query(ctx, query, b.args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []ValueCount
	total := 0
	for rows.Next() {
		var v ValueCount
		if err := rows.Scan(&v.Value, &v.Count, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, r.s.mapErr(rows.Err())
}

func (r conversationRepo) Get(ctx context.Context, id string) (Conversation, []ConversationSession, error) {
	found, err := r.rows(ctx, `SELECT id FROM conversations WHERE id = $1`, `v.id`, id)
	if err == nil && len(found) == 0 {
		found, err = r.rows(ctx, `SELECT conversation_id AS id FROM conversation_sessions WHERE session_id = $1`, `v.id`, id)
	}
	if err != nil {
		return Conversation{}, nil, err
	}
	if len(found) == 0 {
		return Conversation{}, nil, ErrNotFound
	}
	rows, err := r.s.query(ctx, `SELECT session_id, first_at, last_at, turns FROM conversation_sessions
		WHERE conversation_id = $1 ORDER BY first_at, session_id`, found[0].ID)
	if err != nil {
		return Conversation{}, nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ConversationSession
	for rows.Next() {
		var c ConversationSession
		var first, last scanTime
		if err := rows.Scan(&c.ID, &first, &last, &c.Turns); err != nil {
			return Conversation{}, nil, err
		}
		c.FirstAt, c.LastAt = first.t, last.t
		out = append(out, c)
	}
	// An older strazad stored times on sqlite as shorter text, which sorts as
	// time to the second, so the order in time is taken here.
	slices.SortStableFunc(out, func(a, b ConversationSession) int { return a.FirstAt.Compare(b.FirstAt) })
	return found[0], out, r.s.mapErr(rows.Err())
}

func (r conversationRepo) OldestTurn(ctx context.Context) (time.Time, bool, error) {
	var at scanTime
	err := r.s.queryRow(ctx, `SELECT at FROM conversation_turns ORDER BY at LIMIT 1`).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return at.t, err == nil, r.s.mapErr(err)
}
