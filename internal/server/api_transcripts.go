package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/bodystore"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// Transcript read surfaces:
// the READABLE view over captured turns. Admin-gated like every /v1/admin
// route; in verbatim deployments this is a secrets-bearing surface, so it
// belongs to a dedicated auditor role or to straza-admin only.

type turnPayload struct {
	ID          string    `json:"id,omitempty"` // sent by the turns of a conversation alone
	At          time.Time `json:"at"`
	Kind        string    `json:"kind"`
	Mode        string    `json:"mode"`
	Content     string    `json:"content"`
	Truncated   bool      `json:"truncated,omitempty"`
	ContentHash string    `json:"content_hash"`
	AgentType   string    `json:"agent_type,omitempty"` // delegate class; "" = the main agent's own lane
	// AgentID tells two delegates of one AgentType apart; "" = none was sent.
	AgentID string `json:"agent_id,omitempty"`
	// AnswerAt is the byte offset in Content at which a reply's final answer
	// begins, after the notes written during the work; 0 = not split.
	AnswerAt int `json:"answer_at,omitempty"`
	// BodyMissing flags an INTEGRITY finding: the turn's body should
	// be in the body store but was not found (or no store is configured for
	// an external turn). Loud, never silent.
	BodyMissing bool   `json:"body_missing,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	Username    string `json:"username,omitempty"`
}

// resolveBodies fills externally-stored turn bodies with bounded
// concurrency, mutating turns in place; the returned slice flags turns whose
// body could not be resolved. Inline turns cost nothing.
func (a *App) resolveBodies(ctx context.Context, turns []store.ConversationTurn) []bool {
	missing := make([]bool, len(turns))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range turns {
		if !turns[i].BodyExternal {
			continue
		}
		if a.bodyStore == nil {
			missing[i] = true
			a.log.Warn("external transcript body with no body store configured (integrity)",
				"hash", turns[i].ContentHash)
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			// A row of an older strazad names no body, and its object
			// stands under the content hash.
			name := turns[i].ContentHash
			if turns[i].BodyHash != "" {
				name = bodystore.BodyName(turns[i].BodyHash)
			}
			body, err := a.bodyStore.Get(ctx, name)
			if err != nil {
				missing[i] = true
				a.log.Warn("transcript body missing from body store (integrity)",
					"hash", turns[i].ContentHash, "err", err)
				return
			}
			turns[i].Content = string(body)
		}(i)
	}
	wg.Wait()
	return missing
}

// handleTranscriptsList serves GET /v1/admin/transcripts: the conversation
// inbox: one row per captured session, newest activity first, with turn
// count and a preview of the latest turn (operators browse
// conversations, not raw turns; the search endpoint stays turn-level).
func (a *App) handleTranscriptsList(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	convs, err := a.store.Conversations().ListConversations(r.Context(), limit)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "conversation listing failed", err)
		return
	}
	usernames := map[string]string{}
	type convPayload struct {
		SessionID string    `json:"session_id"`
		UserID    string    `json:"user_id"`
		Username  string    `json:"username,omitempty"`
		Turns     int       `json:"turns"`
		FirstAt   time.Time `json:"first_at"`
		LastAt    time.Time `json:"last_at"`
		Preview   string    `json:"preview"`
	}
	out := make([]convPayload, len(convs))
	var people textPeople
	for i, c := range convs {
		name, ok := usernames[c.UserID]
		if !ok {
			if u, err := a.store.Users().GetByID(r.Context(), c.UserID); err == nil {
				name = u.Username
			}
			usernames[c.UserID] = name
		}
		out[i] = convPayload{SessionID: c.SessionID, UserID: c.UserID, Username: name,
			Turns: c.Turns, FirstAt: c.FirstAt, LastAt: c.LastAt, Preview: c.Preview}
		if c.Preview != "" {
			people.add(c.UserID, name)
		}
	}
	if !a.auditTranscriptList(w, r, textList{rows: len(out), people: people}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// sessionTranscriptMax is the most turns handleSessionTranscript answers.
const sessionTranscriptMax = 1000

// handleSessionTranscript returns one session's captured conversation in
// order, for the Recording card of the console's session page and
// `strazactl sessions transcript`. Of a session with more than
// sessionTranscriptMax turns it answers the first ones and more.
func (a *App) handleSessionTranscript(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	turns, err := a.store.Conversations().ListBySession(r.Context(), sessionID, sessionTranscriptMax+1)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "transcript read failed", err)
		return
	}
	more := len(turns) > sessionTranscriptMax
	if more {
		turns = turns[:sessionTranscriptMax]
	}
	missing := a.resolveBodies(r.Context(), turns)
	username := ""
	if len(turns) > 0 {
		if u, err := a.store.Users().GetByID(r.Context(), turns[0].UserID); err == nil {
			username = u.Username
		}
	}
	out := struct {
		SessionID string        `json:"session_id"`
		Username  string        `json:"username,omitempty"`
		Turns     []turnPayload `json:"turns"`
		More      bool          `json:"more,omitempty"`
	}{SessionID: sessionID, Username: username, Turns: make([]turnPayload, len(turns)), More: more}
	for i, t := range turns {
		out.Turns[i] = turnPayload{At: t.At, Kind: t.Kind, Mode: t.Mode,
			Content: t.Content, Truncated: t.Truncated, ContentHash: t.ContentHash,
			AgentType: t.AgentType, AgentID: t.AgentID, AnswerAt: spine.AnswerStart(t.Content, t.AnswerAt),
			BodyMissing: missing[i]}
	}
	if turnsHoldText(turns) && !a.auditTranscriptRead(w, r, readSession, sessionID, turns[0].UserID, username) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleTranscriptSearch serves both transcript read modes: with ?q=
// (substring scan) or ?hash=<sha256:...> (the client hashes the secret
// value locally; the plaintext never travels) it is the leak hunt, ?user=
// narrowing by id or username; with NO filter it is the browse view, the
// newest captured turns org-wide.
// Output answers "who said/leaked what, when".
func (a *App) handleTranscriptSearch(w http.ResponseWriter, r *http.Request) {
	q := store.ConversationSearch{
		Substring:   r.URL.Query().Get("q"),
		ContentHash: r.URL.Query().Get("hash"),
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			q.Limit = n
		}
	}
	if user := r.URL.Query().Get("user"); user != "" {
		q.UserID = user
		if u, err := a.store.Users().GetByUsername(r.Context(), user); err == nil {
			q.UserID = u.ID
		} else if !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, http.StatusInternalServerError, "user lookup failed", err)
			return
		}
	}
	var (
		hits []store.ConversationTurn
		err  error
	)
	if q.Substring == "" && q.ContentHash == "" {
		hits, err = a.store.Conversations().ListRecent(r.Context(), q.UserID, q.Limit)
	} else {
		hits, err = a.store.Conversations().Search(r.Context(), q)
	}
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "search failed", err)
		return
	}
	missing := a.resolveBodies(r.Context(), hits)
	usernames := map[string]string{}
	out := make([]turnPayload, len(hits))
	var people textPeople
	for i, t := range hits {
		name, ok := usernames[t.UserID]
		if !ok {
			if u, err := a.store.Users().GetByID(r.Context(), t.UserID); err == nil {
				name = u.Username
			}
			usernames[t.UserID] = name
		}
		out[i] = turnPayload{At: t.At, Kind: t.Kind, Mode: t.Mode, Content: t.Content,
			Truncated: t.Truncated, ContentHash: t.ContentHash, AgentType: t.AgentType,
			AgentID: t.AgentID, AnswerAt: spine.AnswerStart(t.Content, t.AnswerAt),
			BodyMissing: missing[i], SessionID: t.SessionID, UserID: t.UserID, Username: name}
		if t.Content != "" {
			people.add(t.UserID, name)
		}
	}
	if !a.auditTranscriptList(w, r, textList{rows: len(out), searched: q.Substring != "" || q.ContentHash != "", limited: q.UserID, people: people}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}
