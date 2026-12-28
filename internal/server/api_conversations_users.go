package server

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// The bounds of the groups and values routes, and the answers that a person
// reads.
const (
	conversationGroupsMax  = 500
	conversationValues     = 8
	conversationValuesMax  = 50
	conversationByMsg      = "by must be sponsor or swarm"
	conversationFieldMsg   = "field must be sponsor, swarm, harness, host or folder"
	conversationGroupsPart = "The groups of this list need"
)

// conversationUserSortKeys are the sorts of the users list: the names open
// on A, the newest activity and the most conversations or calls first on
// the others.
var conversationUserSortKeys = sortKeys{"last": true, "name": false, "sponsor": false, "conversations": true, "denied": true, "approvals": true}

// conversationUserPayload is the wire row of one user with their
// conversations under a filter, summed.
type conversationUserPayload struct {
	UserID        string    `json:"user_id"`
	Username      string    `json:"username,omitempty"`
	Kind          string    `json:"kind,omitempty"`
	Sponsor       string    `json:"sponsor,omitempty"`
	Swarm         string    `json:"swarm,omitempty"`
	Host          string    `json:"host,omitempty"`
	Hosts         int       `json:"hosts,omitempty"`
	Latest        string    `json:"latest,omitempty"`
	Conversations int       `json:"conversations"`
	Denied        *int      `json:"denied,omitempty"`
	Approvals     *int      `json:"approvals,omitempty"`
	LastAt        time.Time `json:"last_at"`
	Live          bool      `json:"live,omitempty"`
}

// conversationUserSortValue is the cursor value of u under the sort key.
func conversationUserSortValue(key string, u store.ConversationUser) string {
	switch key {
	case "name":
		return u.Username
	case "sponsor":
		return u.Sponsor
	case "conversations":
		return strconv.Itoa(u.Conversations)
	case "denied":
		return strconv.Itoa(u.Denied)
	case "approvals":
		return strconv.Itoa(u.Approvals)
	}
	return stamp(u.LastAt)
}

// handleConversationUsers serves GET /v1/admin/conversations/users: the
// users with a recorded conversation under a filter, each with the sums of
// theirs.
func (a *App) handleConversationUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f, ok := a.conversationFilter(w, r)
	if !ok {
		return
	}
	// The display name is part of the area identity and in no answer here, so
	// a search by it would tell it, part by part, to a caller without that area.
	f.Name, f.Display = r.URL.Query().Get("name"), mayRead(ctx, "identity")
	srt, ok := listSort(w, r, conversationUserSortKeys)
	if !ok {
		return
	}
	switch srt.Key {
	case "denied", "approvals":
		ok = mayReadPart(w, r, "The sort "+srt.Key+" needs", "audit")
	case "sponsor":
		ok = mayReadPart(w, r, "The sort sponsor needs", "identity")
	}
	if !ok {
		return
	}
	scope := listScope("users", f, srt)
	cur, ok := readListCursor(w, r, scope)
	if !ok {
		return
	}
	limit := listLimit(r, conversationsLimit, conversationsMaxLimit)
	rows, counts, err := a.conversationUsers(ctx, f, srt, store.UserCursor{Value: cur.value, LastAt: cur.lastAt, ID: cur.id}, limit+1)
	if err != nil {
		a.conversationsNotRead(w, r, err)
		return
	}
	var out conversationPage
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		out.NextCursor = listCursor{id: last.UserID, value: conversationUserSortValue(srt.Key, last), lastAt: last.LastAt}.token(scope)
	}
	audit, sessions, identity := mayRead(ctx, "audit"), mayRead(ctx, "sessions"), mayRead(ctx, "identity")
	items := make([]conversationUserPayload, len(rows))
	var people textPeople
	for i, u := range rows {
		items[i] = conversationUserPayload{UserID: u.UserID, Username: u.Username, Kind: u.Kind, Latest: u.Latest,
			Conversations: u.Conversations, LastAt: u.LastAt, Live: u.Live}
		if u.Latest != "" {
			people.add(u.UserID, u.Username)
		}
		if audit {
			items[i].Denied, items[i].Approvals = &u.Denied, &u.Approvals
		}
		if sessions {
			items[i].Host, items[i].Hosts = u.Host, u.Hosts
		}
		if identity {
			items[i].Sponsor, items[i].Swarm = u.Sponsor, u.Swarm
		}
	}
	out.Items = items
	if counts != nil {
		out.Counts, out.Conversations = hadCounts(ctx, counts.had), &counts.conversations
	}
	if out.Indexing, err = a.callsBehind(ctx); err != nil {
		a.conversationsNotRead(w, r, err)
		return
	}
	if !a.auditTranscriptList(w, r, textList{rows: len(items), limited: f.UserID, people: people}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// userListCounts are the counts of the users list and the conversations of
// all its users.
type userListCounts struct {
	had           store.HadCounts
	conversations int
}

// conversationUsers reads a page of users after the cursor c and, for the
// first page, the counts of the list. Each of the two sums every
// conversation under the filter, so they run at the same time. An error of
// one ends the other and is the answer.
func (a *App) conversationUsers(ctx context.Context, f store.ConversationFilter, srt store.Sort, c store.UserCursor, limit int) ([]store.ConversationUser, *userListCounts, error) {
	list := a.store.ConversationList()
	if c.ID != "" {
		rows, err := list.Users(ctx, f, srt, c, limit)
		return rows, nil, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var counts userListCounts
	counted := make(chan struct{})
	go func() {
		defer close(counted)
		var err error
		if counts.had, counts.conversations, err = list.UserCounts(ctx, f); err != nil {
			stop(err)
		}
	}()
	rows, err := list.Users(ctx, f, srt, c, limit)
	if err != nil {
		stop(err)
	}
	<-counted
	// The cause is the error that came first, and not the end it brought to
	// the other read.
	return rows, &counts, context.Cause(ctx)
}

// conversationGroupPayload is the wire row of the users that share a
// sponsor or a swarm. Name is empty for the users that have none, and Kind
// then says which users they are.
type conversationGroupPayload struct {
	Name          string `json:"name"`
	Kind          string `json:"kind,omitempty"`
	Users         int    `json:"users"`
	Live          int    `json:"live"`
	Conversations int    `json:"conversations"`
	Denied        *int   `json:"denied,omitempty"`
	Approvals     *int   `json:"approvals,omitempty"`
}

// handleConversationGroups serves GET /v1/admin/conversations/groups: the
// users of the users list summed by their sponsor or their swarm.
func (a *App) handleConversationGroups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !mayReadPart(w, r, conversationGroupsPart, "identity") {
		return
	}
	by := r.URL.Query().Get("by")
	if by != "sponsor" && by != "swarm" {
		apiError(w, http.StatusBadRequest, conversationByMsg)
		return
	}
	f, ok := a.conversationFilter(w, r)
	if !ok {
		return
	}
	f.Name, f.Display = r.URL.Query().Get("name"), true
	groups, total, err := a.store.ConversationList().Groups(ctx, f, by, conversationGroupsMax)
	if err != nil {
		a.conversationsNotRead(w, r, err)
		return
	}
	items := make([]conversationGroupPayload, len(groups))
	for i, g := range groups {
		items[i] = conversationGroupPayload{Name: g.Name, Kind: g.Kind, Users: g.Users, Live: g.Live, Conversations: g.Conversations}
		if mayRead(ctx, "audit") {
			items[i].Denied, items[i].Approvals = &g.Denied, &g.Approvals
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

// conversationValuePayload is one value of a field and the conversations
// that hold it.
type conversationValuePayload struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// handleConversationValues serves GET /v1/admin/conversations/values: the
// values of one filter with their conversations under the other filters, for
// a picker. The values of a filter need the right that the filter needs.
func (a *App) handleConversationValues(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	field := query.Get("field")
	switch field {
	case "sponsor", "swarm", "harness", "host", "folder":
	default:
		apiError(w, http.StatusBadRequest, conversationFieldMsg)
		return
	}
	for _, fa := range filterAreas {
		if fa.param == field && !mayReadPart(w, r, "The filter "+field+" needs", fa.area) {
			return
		}
	}
	f, ok := a.conversationFilter(w, r)
	if !ok {
		return
	}
	values, total, err := a.store.ConversationList().Values(r.Context(), f, field, query.Get("find"), listLimit(r, conversationValues, conversationValuesMax))
	if err != nil {
		a.conversationsNotRead(w, r, err)
		return
	}
	items := make([]conversationValuePayload, len(values))
	for i, v := range values {
		items[i] = conversationValuePayload{Value: v.Value, Count: v.Count}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}
