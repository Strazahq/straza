package server

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// The actions of the straza.audit.admin records of the reads of recorded
// text (spec/events revision 94): of one conversation or session, and of a
// list or a search.
const (
	actionTranscriptsRead = "transcripts.read"
	actionTranscriptsList = "transcripts.list"
)

// The targetKind words of a transcripts.read record.
const (
	readConversation = "conversation"
	readSession      = "session"
)

// transcriptReadAgain is how long the record of a read stands for the same
// reader and the same read. A console that shows a running conversation asks
// again every few seconds. transcriptReadsMax is the most marks of a read
// and a person, and of a search, that this replica remembers.
const (
	transcriptReadAgain = 10 * time.Minute
	transcriptReadsMax  = 4096
)

// transcriptNotRecorded answers a read whose record could not be stored.
const transcriptNotRecorded = "strazad could not write the audit record of this read, so it did not send the recorded text. " +
	"Check that the database takes writes, then try again."

// auditTranscriptRead records that the caller of r read recorded text of
// the conversation or the session target, which is the text of the person
// user, and reports whether the text may go out. A handler calls it once
// the text is read and before it answers, so a client that hangs up has its
// record all the same. On false the refusal is written already.
func (a *App) auditTranscriptRead(w http.ResponseWriter, r *http.Request, targetKind, target, user, username string) bool {
	data := map[string]any{"action": actionTranscriptsRead, "target": target, "targetKind": targetKind, "user": user}
	if username != "" {
		data["username"] = username
	}
	return a.auditTextRead(w, r, data, []string{user}, targetKind, target)
}

// textPeople are the people whose recorded text an answer holds, each once,
// in the order of the answer. The name is empty when the reader of the name
// found none, as for a deleted user.
type textPeople struct {
	ids, names []string
	seen       map[string]bool
}

// add names the person of a row that holds text.
func (p *textPeople) add(id, name string) {
	if p.seen[id] {
		return
	}
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	p.seen[id] = true
	p.ids, p.names = append(p.ids, id), append(p.names, name)
}

// textList is an answered list or search. rows is how many rows the answer
// holds, searched says that it looked for a text or a hash, limited is the
// id of the one person whose text was asked for, empty for everybody, and
// people names nobody when no row holds text.
type textList struct {
	rows     int
	searched bool
	limited  string
	people   textPeople
}

// auditTranscriptList records that the caller of r read the list l, when
// and as auditTranscriptRead does. The same read is the same request, its
// page, order and length included, so a read of one row never stands for
// one of a thousand. A new record is due when the answer holds the text of
// somebody whom no record of that request names. A list without text needs
// none. A search needs one whatever it finds, because the answer that
// nobody said a text tells the reader something too. The text that was
// searched for is not in the record, because a person who looks for a
// leaked secret types it.
func (a *App) auditTranscriptList(w http.ResponseWriter, r *http.Request, l textList) bool {
	if len(l.people.ids) == 0 && !l.searched {
		return true
	}
	data := map[string]any{"action": actionTranscriptsList, "rows": l.rows,
		"users": append([]string{}, l.people.ids...), "usernames": append([]string{}, l.people.names...)}
	marks := l.people.ids
	if l.searched {
		data["searched"] = true
		// The empty id is the mark of the search itself, which a search
		// without a hit needs.
		marks = append([]string{""}, marks...)
	}
	if l.limited != "" {
		// An id that no user has is what the caller typed, of any length.
		data["user"] = cutQuoted(l.limited, refusedTargetMax)
		name := ""
		if len(l.people.names) > 0 {
			name = l.people.names[0]
		} else if u, err := a.store.Users().GetByID(r.Context(), l.limited); err == nil {
			name = u.Username
		}
		if name != "" {
			data["username"] = name
		}
	}
	return a.auditTextRead(w, r, data, marks, routeLabel(r), r.URL.Query().Encode())
}

// auditTextRead writes the record data of a read of recorded text, unless
// records of the same reader and the same object from the last
// transcriptReadAgain hold each of marks, the ids of the people whose text
// it is. object names what was read. It is kept as a hash, because it can
// hold the text of a search. The marks are set once the record is stored, so
// of two reads at the same moment each writes its own. A read whose record
// cannot be stored is answered with 503, and it reports false.
func (a *App) auditTextRead(w http.ResponseWriter, r *http.Request, data map[string]any, marks []string, object ...string) bool {
	reader, _ := actorFrom(r.Context())
	raw, _ := json.Marshal([]any{reader, object})
	read := sha256.Sum256(raw)
	keys := make([]string, len(marks))
	for i, id := range marks {
		keys[i] = string(read[:]) + id
	}
	if a.transcriptReads.holds(keys) {
		return true
	}
	data["route"] = routeLabel(r)
	until := time.Now().Add(transcriptReadAgain)
	if _, err := a.storeEvent(r.Context(), "straza.audit.admin", data); err != nil {
		a.fail(w, r, http.StatusServiceUnavailable, transcriptNotRecorded, err)
		return false
	}
	a.transcriptReads.mark(keys, until)
	return true
}

// turnsHoldText reports whether a turn of turns holds text. The text of a
// turn is empty when its body is gone.
func turnsHoldText(turns []store.ConversationTurn) bool {
	return slices.ContainsFunc(turns, func(t store.ConversationTurn) bool { return t.Content != "" })
}
