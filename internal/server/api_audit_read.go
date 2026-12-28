package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// The refusals of the audit list's conversation, from and to.
const (
	auditConversationMsg = "conversation combines with from, to, after and limit only"
	auditCallTimeMsg     = "from and to require conversation: add conversation="
)

// auditRecords reads the page of the audit log the request asks for: the
// calls of one conversation with conversation=, and otherwise the records
// that match its filters. On a refusal or a failed read the answer is
// written here and ok is false.
func (a *App) auditRecords(w http.ResponseWriter, r *http.Request, after int64, limit int) (records []store.AuditRecord, ok bool) {
	q := r.URL.Query()
	from, ok := queryTime(w, r, "from")
	if !ok {
		return nil, false
	}
	to, ok := queryTime(w, r, "to")
	if !ok {
		return nil, false
	}
	if q.Get("conversation") != "" {
		return a.conversationCalls(w, r, from, to, after, limit)
	}
	if !from.IsZero() || !to.IsZero() {
		apiError(w, http.StatusBadRequest, auditCallTimeMsg)
		return nil, false
	}
	userFilter := q.Get("user")
	effect := q.Get("effect")
	switch effect {
	case "", "allow", "deny":
	default:
		apiError(w, http.StatusBadRequest, "effect must be allow or deny")
		return nil, false
	}
	// A value that starts no record type matches no record, so none skips the read.
	exact, types, none := storeType(q.Get("type"))
	filter := store.AuditFilter{Q: strings.TrimSpace(q.Get("q")), Effect: effect, Type: exact, Types: types}
	if userFilter != "" && !none {
		// The value is an id or a username. Both spellings go to the store,
		// the typed one as is and the other resolved when the user exists,
		// so decision rows keyed by id and admin rows keyed by actor name
		// both match.
		filter.UserID, filter.Username = userFilter, userFilter
		if u, err := a.store.Users().GetByUsername(r.Context(), userFilter); err == nil {
			filter.UserID = u.ID
		} else if u, err := a.store.Users().GetByID(r.Context(), userFilter); err == nil {
			filter.Username = u.Username
		}
	}
	var err error
	// order=desc serves the newest page (`audit tail`); it is a window,
	// not a cursor walk, so combining it with an explicit after= is
	// ambiguous and refused rather than silently reinterpreted.
	switch q.Get("order") {
	case "", "asc":
		if !none {
			records, err = a.store.Audit().ListFiltered(r.Context(), filter, after, limit)
		}
	case "desc":
		if q.Get("after") != "" {
			apiError(w, http.StatusBadRequest, "order=desc does not combine with after")
			return nil, false
		}
		if !none {
			records, err = a.store.Audit().ListRecentFiltered(r.Context(), filter, limit)
		}
	default:
		apiError(w, http.StatusBadRequest, "order must be asc or desc")
		return nil, false
	}
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "list audit failed", err)
		return nil, false
	}
	return records, true
}

// conversationCalls reads the audit records of the calls of the conversation
// the request names, by its own id or that of any session of it, made from
// from on and before to, in chain order. An id that no conversation has
// reads no record.
func (a *App) conversationCalls(w http.ResponseWriter, r *http.Request, from, to time.Time, after int64, limit int) ([]store.AuditRecord, bool) {
	q := r.URL.Query()
	for _, other := range []string{"q", "type", "effect", "user", "session"} {
		if q.Get(other) != "" {
			apiError(w, http.StatusBadRequest, auditConversationMsg)
			return nil, false
		}
	}
	if order := q.Get("order"); order != "" && order != "asc" {
		apiError(w, http.StatusBadRequest, auditConversationMsg)
		return nil, false
	}
	c, _, err := a.store.ConversationList().Get(r.Context(), q.Get("conversation"))
	if errors.Is(err, store.ErrNotFound) {
		return nil, true
	}
	var records []store.AuditRecord
	if err == nil {
		records, err = a.store.SessionCalls().Records(r.Context(), c.ID, from, to, after, limit)
	}
	if errors.Is(err, store.ErrInvalidData) {
		apiError(w, http.StatusBadRequest, conversationsRefusedMsg)
		return nil, false
	}
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "list audit failed", err)
		return nil, false
	}
	return records, true
}
