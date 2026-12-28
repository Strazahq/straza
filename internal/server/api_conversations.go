package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// The recorded conversations: the lists of the Transcripts screen, one
// conversation and its turns. Every route needs transcripts:read. The parts
// of an answer that belong to another area need that area's read grant as
// well, and are left out without it.

// The bounds of the conversations routes.
const (
	conversationsLimit    = 50
	conversationsMaxLimit = 200
	turnsLimit            = 100
	turnsMaxLimit         = 200
	conversationSearchMax = 256 // the most bytes of a search text
	hitTextBytes          = 240 // the most bytes of a hit's text
)

// The answers of the conversations routes that a person reads.
const (
	noConversationMsg         = "No recorded conversation has this id. Its text may be older than the retention, or recording was off."
	conversationKindMsg       = "kind must be person, agent or service"
	conversationNoneMsg       = "none must be sponsor, swarm or sponsor,swarm"
	conversationHadMsg        = "had must be live, denied or approval"
	conversationTimeMsg       = "%s must be an RFC3339 time, for example 2026-12-07T09:00:00Z"
	conversationOneSearchMsg  = "q does not combine with hash"
	conversationHashMsg       = "hash must be sha256: and the 64 hexadecimal digits of the SHA-256 of the text"
	conversationSearchAscMsg  = "order=asc does not combine with q or hash"
	conversationSearchLongMsg = "q was not applied: it is %d bytes long, and a search takes at most %d. Send a shorter part of the text."
	conversationsNotReadMsg   = "the recorded conversations could not be read: Straza's database did not answer the lookup. " +
		"Send the request again. The strazad log names the cause under request id %s."
	conversationsRefusedMsg = "the recorded conversations were not read: the database refused a value in the request, such as text that holds a NUL character or is not valid UTF-8. " +
		"Send the request again without that value."
	staleCursorMsg = "invalid or stale cursor: re-fetch from the start"
)

// conversationRoutes are the routes of the recorded conversations. A literal
// segment wins over the {id} wildcard, and no conversation has such an id.
func (a *App) conversationRoutes() []route {
	admin := a.requireAdmin
	return []route{
		{"GET", "/v1/admin/conversations", admin(a.handleConversationsList)},
		{"GET", "/v1/admin/conversations/users", admin(a.handleConversationUsers)},
		{"GET", "/v1/admin/conversations/groups", admin(a.handleConversationGroups)},
		{"GET", "/v1/admin/conversations/values", admin(a.handleConversationValues)},
		{"GET", "/v1/admin/conversations/{id}", admin(a.handleConversationGet)},
		{"GET", "/v1/admin/conversations/{id}/turns", admin(a.handleConversationTurns)},
	}
}

// filterAreas names the area whose read grant a filter needs beside the
// route's own. had needs one for two of its three values.
var filterAreas = []struct{ param, area string }{
	{"host", "sessions"}, {"folder", "sessions"},
	{"sponsor", "identity"}, {"swarm", "identity"}, {"none", "identity"},
}

// conversationFilter reads the filter that every list route takes. user is
// an id or a username, and one that no user has keeps no conversation. On a
// refusal the answer is written here and ok is false.
func (a *App) conversationFilter(w http.ResponseWriter, r *http.Request) (f store.ConversationFilter, ok bool) {
	q := r.URL.Query()
	f = store.ConversationFilter{Kind: q.Get("kind"), Sponsor: q.Get("sponsor"), Swarm: q.Get("swarm"), None: q.Get("none"),
		Harness: q.Get("harness"), Host: q.Get("host"), Folder: q.Get("folder"), Had: q.Get("had")}
	switch f.Kind {
	case "", store.UserKindPerson, store.UserKindAgent, store.UserKindService:
	default:
		apiError(w, http.StatusBadRequest, conversationKindMsg)
		return f, false
	}
	switch f.None {
	case "", "sponsor", "swarm", "sponsor,swarm":
	default:
		apiError(w, http.StatusBadRequest, conversationNoneMsg)
		return f, false
	}
	switch f.Had {
	case "", store.HadLive:
	case store.HadDenied, store.HadApproval:
		if !mayReadPart(w, r, "The filter had needs", "audit") {
			return f, false
		}
	default:
		apiError(w, http.StatusBadRequest, conversationHadMsg)
		return f, false
	}
	for _, fa := range filterAreas {
		if q.Get(fa.param) != "" && !mayReadPart(w, r, "The filter "+fa.param+" needs", fa.area) {
			return f, false
		}
	}
	if f.Since, ok = queryTime(w, r, "since"); !ok {
		return f, false
	}
	if f.UserID = q.Get("user"); f.UserID != "" {
		u, err := a.store.Users().GetByUsername(r.Context(), f.UserID)
		switch {
		case err == nil:
			f.UserID = u.ID
		case !errors.Is(err, store.ErrNotFound):
			a.conversationsNotRead(w, r, err)
			return f, false
		}
	}
	return f, true
}

// mayReadPart reports whether the caller may read area, and answers 403 with
// partRefusal's sentence when they may not.
func mayReadPart(w http.ResponseWriter, r *http.Request, part, area string) bool {
	if mayRead(r.Context(), area) {
		return true
	}
	apiError(w, http.StatusForbidden, partRefusal(r.Context(), part, area+":read"))
	return false
}

// queryTime reads the RFC3339 time in the parameter name, zero when it is
// absent. On any other text it answers 400 and ok is false.
func queryTime(w http.ResponseWriter, r *http.Request, name string) (t time.Time, ok bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		apiError(w, http.StatusBadRequest, fmt.Sprintf(conversationTimeMsg, name))
		return time.Time{}, false
	}
	return t.UTC(), true
}

// conversationsNotRead answers a store error: 400 for a cursor the store
// cannot read and for a value the database refuses, because the same request
// fails the same way, and 500 for any other.
func (a *App) conversationsNotRead(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrBadCursor):
		apiError(w, http.StatusBadRequest, staleCursorMsg)
	case errors.Is(err, store.ErrInvalidData):
		apiError(w, http.StatusBadRequest, conversationsRefusedMsg)
	default:
		a.fail(w, r, http.StatusInternalServerError, fmt.Sprintf(conversationsNotReadMsg, reqID(r.Context())), err)
	}
}

// listLimit reads limit. A missing or non-numeric one falls to the default
// and one over most clamps, as on the other paged lists.
func listLimit(r *http.Request, def, most int) int {
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		return min(n, most)
	}
	return def
}

// listSort reads sort and order for a list that opens sorted by last. keys
// names the sorts it offers with the direction each opens in. On a refusal
// the 400 is written here and ok is false.
func listSort(w http.ResponseWriter, r *http.Request, keys sortKeys) (srt store.Sort, ok bool) {
	srt.Key = r.URL.Query().Get("sort")
	if srt.Key == "" {
		srt.Key = "last"
	}
	desc, ok := keys[srt.Key]
	if !ok {
		apiError(w, http.StatusBadRequest, "sort must be one of "+strings.Join(keyNames(keys), ", "))
		return srt, false
	}
	switch order := r.URL.Query().Get("order"); order {
	case "":
		srt.Asc = !desc
	case "asc", "desc":
		srt.Asc = order == "asc"
	default:
		apiError(w, http.StatusBadRequest, "order must be asc or desc")
		return srt, false
	}
	return srt, true
}

// listCursor is the row a page continues after: its id, its sort value and,
// on the users list, its last activity. The zero value is the first page.
type listCursor struct {
	id, value string
	lastAt    time.Time
}

// listScope names what a cursor continues: the route, the filter, the search
// and the order of its list. A cursor carries it, so one that was made for
// another list is stale and never a page of rows that do not follow.
func listScope(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// token encodes c for the list scope names, "" when c names no row.
func (c listCursor) token(scope string) string {
	if c.id == "" {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join([]string{"3", scope, stamp(c.lastAt), c.id, c.value}, "\x00")))
}

// readListCursor reads the cursor parameter of the list scope names. A token
// that is malformed or was made for another list is answered with 400 and ok
// is false.
func readListCursor(w http.ResponseWriter, r *http.Request, scope string) (c listCursor, ok bool) {
	token := r.URL.Query().Get("cursor")
	if token == "" {
		return listCursor{}, true
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	parts := strings.SplitN(string(raw), "\x00", 5)
	if err == nil && len(parts) == 5 && parts[0] == "3" && parts[1] == scope && parts[3] != "" {
		c = listCursor{id: parts[3], value: parts[4]}
		if c.lastAt, err = time.Parse(time.RFC3339Nano, parts[2]); err == nil {
			return c, true
		}
	}
	apiError(w, http.StatusBadRequest, staleCursorMsg)
	return listCursor{}, false
}

// conversationPayload is the wire row of a conversation. Calls, Denied and
// Approvals are nil without audit:read, and sent as 0 with it.
type conversationPayload struct {
	ID        string      `json:"id"`
	UserID    string      `json:"user_id"`
	Username  string      `json:"username,omitempty"`
	Kind      string      `json:"kind,omitempty"`
	Harness   string      `json:"harness,omitempty"`
	Host      string      `json:"host,omitempty"`
	Folder    string      `json:"folder,omitempty"`
	Question  string      `json:"question,omitempty"`
	Preview   string      `json:"preview,omitempty"`
	FirstAt   time.Time   `json:"first_at"`
	LastAt    time.Time   `json:"last_at"`
	Live      bool        `json:"live,omitempty"`
	Calls     *int        `json:"calls,omitempty"`
	Denied    *int        `json:"denied,omitempty"`
	Approvals *int        `json:"approvals,omitempty"`
	Hit       *hitPayload `json:"hit,omitempty"`
}

// hitPayload is the newest turn of a conversation that matches a search.
// Text is one line around the match, empty when the turn's body is gone.
type hitPayload struct {
	Turn      string    `json:"turn"`
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	AgentType string    `json:"agent_type,omitempty"`
	AgentID   string    `json:"agent_id,omitempty"`
	Text      string    `json:"text"`
}

// hadCountsPayload says how many rows of a list each value of had leaves.
type hadCountsPayload struct {
	All      int  `json:"all"`
	Live     int  `json:"live"`
	Denied   *int `json:"denied,omitempty"`
	Approval *int `json:"approval,omitempty"`
}

// conversationPage is one page of a list. Counts, and Conversations on the
// users list, come with the first page alone. Indexing says that the counts
// of tool calls can still grow.
type conversationPage struct {
	Items         any               `json:"items"`
	NextCursor    string            `json:"next_cursor"`
	Counts        *hadCountsPayload `json:"counts,omitempty"`
	Conversations *int              `json:"conversations,omitempty"`
	Indexing      bool              `json:"indexing,omitempty"`
}

// conversationRow renders c with the parts the caller of ctx may read.
func conversationRow(ctx context.Context, c store.Conversation) conversationPayload {
	out := conversationPayload{ID: c.ID, UserID: c.UserID, Username: c.Username, Kind: c.Kind, Harness: c.Harness,
		Question: c.Question, Preview: c.Preview, FirstAt: c.FirstAt, LastAt: c.LastAt, Live: c.Live}
	if mayRead(ctx, "audit") {
		out.Calls, out.Denied, out.Approvals = &c.Calls, &c.Denied, &c.Approvals
	}
	if mayRead(ctx, "sessions") {
		out.Host, out.Folder = c.Host, c.Folder
	}
	return out
}

// hadCounts renders c with the parts the caller of ctx may read.
func hadCounts(ctx context.Context, c store.HadCounts) *hadCountsPayload {
	out := &hadCountsPayload{All: c.All, Live: c.Live}
	if mayRead(ctx, "audit") {
		out.Denied, out.Approval = &c.Denied, &c.Approval
	}
	return out
}

// conversationSortKeys are the sorts of the conversations list: one, whose
// direction order turns.
var conversationSortKeys = sortKeys{"last": true}

// handleConversationsList serves GET /v1/admin/conversations: the recorded
// conversations under a filter, the newest activity first or, with
// order=asc, the oldest. q and hash search the turns and answer the
// conversations by their newest hit, newest first.
func (a *App) handleConversationsList(w http.ResponseWriter, r *http.Request) {
	ctx, query := r.Context(), r.URL.Query()
	f, ok := a.conversationFilter(w, r)
	if !ok {
		return
	}
	srt, ok := listSort(w, r, conversationSortKeys)
	if !ok {
		return
	}
	search := store.ConversationSearch{Substring: query.Get("q"), ContentHash: query.Get("hash")}
	searching := search.Substring != "" || search.ContentHash != ""
	switch {
	case search.Substring != "" && search.ContentHash != "":
		apiError(w, http.StatusBadRequest, conversationOneSearchMsg)
		return
	case len(search.Substring) > conversationSearchMax:
		apiError(w, http.StatusBadRequest, fmt.Sprintf(conversationSearchLongMsg, len(search.Substring), conversationSearchMax))
		return
	case searching && srt.Asc:
		apiError(w, http.StatusBadRequest, conversationSearchAscMsg)
		return
	}
	if search.ContentHash, ok = searchedHash(search.ContentHash); !ok {
		apiError(w, http.StatusBadRequest, conversationHashMsg)
		return
	}
	scope := listScope("conversations", f, search, srt)
	cur, ok := readListCursor(w, r, scope)
	if !ok {
		return
	}
	limit := listLimit(r, conversationsLimit, conversationsMaxLimit)
	var out conversationPage
	var err error
	if searching {
		out, err = a.conversationHits(ctx, f, search, cur, limit, scope)
	} else {
		out, err = a.conversationsPage(ctx, f, srt.Asc, cur, limit, scope)
	}
	if err == nil {
		out.Indexing, err = a.callsBehind(ctx)
	}
	if err != nil {
		a.conversationsNotRead(w, r, err)
		return
	}
	items, _ := out.Items.([]conversationPayload)
	var people textPeople
	for _, c := range items {
		if c.Question != "" || c.Preview != "" || (c.Hit != nil && c.Hit.Text != "") {
			people.add(c.UserID, c.Username)
		}
	}
	if !a.auditTranscriptList(w, r, textList{rows: len(items), searched: searching, limited: f.UserID, people: people}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// searchedHash answers hash as a turn stores it, in lower case, and "" for
// none. It answers false for anything but sha256: and 64 hexadecimal digits,
// because such a hash finds nothing whatever is recorded.
func searchedHash(hash string) (string, bool) {
	if hash == "" {
		return "", true
	}
	digits, ok := strings.CutPrefix(hash, "sha256:")
	sum, err := hex.DecodeString(digits)
	return "sha256:" + hex.EncodeToString(sum), ok && err == nil && len(sum) == sha256.Size
}

// conversationsPage reads the page of conversations after cur, and on the
// first page the counts of the list.
func (a *App) conversationsPage(ctx context.Context, f store.ConversationFilter, asc bool, cur listCursor, limit int, scope string) (conversationPage, error) {
	rows, err := a.store.ConversationList().Page(ctx, f, asc, store.Cursor{Value: cur.value, ID: cur.id}, limit+1)
	if err != nil {
		return conversationPage{}, err
	}
	var out conversationPage
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		out.NextCursor = listCursor{id: last.ID, value: stamp(last.LastAt)}.token(scope)
	}
	items := make([]conversationPayload, len(rows))
	for i, c := range rows {
		items[i] = conversationRow(ctx, c)
	}
	out.Items = items
	if cur.id == "" {
		counts, err := a.store.ConversationList().Counts(ctx, f)
		if err != nil {
			return conversationPage{}, err
		}
		out.Counts = hadCounts(ctx, counts)
	}
	return out, nil
}

// conversationHits reads the page of conversations after cur that hold a
// turn search finds, each with the text around its newest hit.
func (a *App) conversationHits(ctx context.Context, f store.ConversationFilter, search store.ConversationSearch, cur listCursor, limit int, scope string) (conversationPage, error) {
	hits, next, err := a.store.ConversationList().Find(ctx, f, search, store.Cursor{Value: cur.value, ID: cur.id}, limit)
	if err != nil {
		return conversationPage{}, err
	}
	turns := make([]store.ConversationTurn, len(hits))
	for i, h := range hits {
		turns[i] = h.Turn
	}
	a.resolveBodies(ctx, turns)
	items := make([]conversationPayload, len(hits))
	for i, h := range hits {
		t := turns[i]
		items[i] = conversationRow(ctx, h.Conversation)
		items[i].Hit = &hitPayload{Turn: t.ID, At: t.At, Kind: t.Kind, AgentType: t.AgentType, AgentID: t.AgentID, Text: hitText(t.Content, search.Substring)}
	}
	return conversationPage{Items: items, NextCursor: listCursor{id: next.ID, value: next.Value}.token(scope)}, nil
}

// conversationSessionPayload is one session of a conversation.
type conversationSessionPayload struct {
	ID      string    `json:"id"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	Turns   int       `json:"turns"`
}

// recordedConversation reads the conversation the path's {id} names, the
// conversation's own id or that of any session of it. On an unknown id it
// answers 404 and ok is false.
func (a *App) recordedConversation(w http.ResponseWriter, r *http.Request) (c store.Conversation, sessions []store.ConversationSession, ok bool) {
	c, sessions, err := a.store.ConversationList().Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		apiError(w, http.StatusNotFound, noConversationMsg)
		return c, nil, false
	}
	if err != nil {
		a.conversationsNotRead(w, r, err)
		return c, nil, false
	}
	return c, sessions, true
}

// handleConversationGet serves GET /v1/admin/conversations/{id}: one
// conversation with its sessions, the oldest first.
func (a *App) handleConversationGet(w http.ResponseWriter, r *http.Request) {
	c, sessions, ok := a.recordedConversation(w, r)
	if !ok {
		return
	}
	behind, err := a.callsBehind(r.Context())
	if err != nil {
		a.conversationsNotRead(w, r, err)
		return
	}
	out := struct {
		conversationPayload
		Sponsor  string                       `json:"sponsor,omitempty"`
		Swarm    string                       `json:"swarm,omitempty"`
		Sessions []conversationSessionPayload `json:"sessions"`
		Indexing bool                         `json:"indexing,omitempty"`
	}{conversationPayload: conversationRow(r.Context(), c), Sessions: make([]conversationSessionPayload, len(sessions)), Indexing: behind}
	if mayRead(r.Context(), "identity") {
		out.Sponsor, out.Swarm = c.Sponsor, c.Swarm
	}
	for i, s := range sessions {
		out.Sessions[i] = conversationSessionPayload{ID: s.ID, FirstAt: s.FirstAt, LastAt: s.LastAt, Turns: s.Turns}
	}
	if (c.Question != "" || c.Preview != "") && !a.auditTranscriptRead(w, r, readConversation, c.ID, c.UserID, c.Username) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleConversationTurns serves GET /v1/admin/conversations/{id}/turns: the
// turns of all its sessions, the oldest first, a page at a time. until is
// the time of the first turn after the page.
func (a *App) handleConversationTurns(w http.ResponseWriter, r *http.Request) {
	c, _, ok := a.recordedConversation(w, r)
	if !ok {
		return
	}
	scope := listScope("turns", c.ID)
	cur, ok := readListCursor(w, r, scope)
	if !ok {
		return
	}
	turns, next, until, err := a.store.ConversationList().Turns(r.Context(), c.ID,
		store.Cursor{Value: cur.value, ID: cur.id}, listLimit(r, turnsLimit, turnsMaxLimit))
	if err != nil {
		a.conversationsNotRead(w, r, err)
		return
	}
	missing := a.resolveBodies(r.Context(), turns)
	// The store ends a page by the text it holds itself. The text of a body
	// in the body store is known here only, so the same bound is applied
	// again.
	held := 0
	for i := range turns {
		held += len(turns[i].Content)
		if held >= store.ConversationPageBytes && i+1 < len(turns) {
			next, until = store.Cursor{Value: stamp(turns[i].At), ID: turns[i].ID}, turns[i+1].At
			turns = turns[:i+1]
			break
		}
	}
	out := struct {
		Items      []turnPayload `json:"items"`
		NextCursor string        `json:"next_cursor"`
		Until      *time.Time    `json:"until,omitempty"`
	}{Items: make([]turnPayload, len(turns)), NextCursor: listCursor{id: next.ID, value: next.Value}.token(scope)}
	if next.ID != "" {
		out.Until = &until
	}
	for i, t := range turns {
		out.Items[i] = turnPayload{ID: t.ID, SessionID: t.SessionID, At: t.At, Kind: t.Kind, Mode: t.Mode,
			Content: t.Content, Truncated: t.Truncated, ContentHash: t.ContentHash, AgentType: t.AgentType, AgentID: t.AgentID,
			AnswerAt: spine.AnswerStart(t.Content, t.AnswerAt), BodyMissing: missing[i]}
	}
	if turnsHoldText(turns) && !a.auditTranscriptRead(w, r, readConversation, c.ID, c.UserID, c.Username) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}
