package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// fakeRecorded is a store whose recorded conversations are the rows a test
// gives it. It answers a page of them after the row the cursor names, notes
// what the last read of each kind was asked, and counts them.
type fakeRecorded struct {
	store.Store
	mu    sync.Mutex
	asked map[string]string
	err   error
	// early is how many reads of Find still end before they found a hit, as
	// one that ran out of time does, with a cursor that goes on.
	early int
	// onUsers and onUserCounts run in the two reads of the users list.
	onUsers, onUserCounts func(context.Context) error
	// onTurns runs when a page of turns was read.
	onTurns func()
	// onRecord runs before the outbox takes a straza.audit.admin record, and
	// an error of it is the answer of the insert.
	onRecord func() error

	rows     []store.Conversation
	hits     []store.ConversationHit
	users    []store.ConversationUser
	groups   []store.ConversationGroup
	values   []store.ValueCount
	counts   store.HadCounts
	sessions []store.ConversationSession
	turns    []store.ConversationTurn
	records  []store.AuditRecord
	// recorded says that something is recorded. The fake never has a cursor,
	// so a list then reads as indexing.
	recorded bool
}

// fakeRecordedOutbox is the outbox of the store that a fakeRecorded wraps,
// with its onRecord in front.
type fakeRecordedOutbox struct {
	store.OutboxRepo
	f *fakeRecorded
}

func (o fakeRecordedOutbox) Insert(ctx context.Context, e store.OutboxEvent) (store.OutboxEvent, error) {
	o.f.mu.Lock()
	onRecord := o.f.onRecord
	o.f.mu.Unlock()
	if onRecord != nil && e.Subject == "straza.audit.admin" {
		if err := onRecord(); err != nil {
			return store.OutboxEvent{}, err
		}
	}
	return o.OutboxRepo.Insert(ctx, e)
}

func (f *fakeRecorded) Outbox() store.OutboxRepo                     { return fakeRecordedOutbox{f.Store.Outbox(), f} }
func (f *fakeRecorded) ConversationList() store.ConversationListRepo { return fakeRecordedList{f: f} }
func (f *fakeRecorded) SessionCalls() store.SessionCallRepo          { return fakeRecordedCalls{f: f} }

// note keeps what a request asked. The background jobs ask too, on a
// context without an actor, and are not noted.
func (f *fakeRecorded) note(ctx context.Context, read string, args ...any) error {
	if _, ok := actorFrom(ctx); !ok {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked == nil {
		f.asked = map[string]string{}
	}
	f.asked[read] = strings.TrimSpace(fmt.Sprintln(args...))
	return f.err
}

// took answers what the last read of a kind was asked and forgets it.
func (f *fakeRecorded) took(read string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	got, ok := f.asked[read]
	delete(f.asked, read)
	return got, ok
}

func (f *fakeRecorded) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// filterWords writes f as the parameters that make it.
func filterWords(f store.ConversationFilter) string {
	var out []string
	add := func(name, v string) {
		if v != "" {
			out = append(out, name+"="+v)
		}
	}
	if !f.Since.IsZero() {
		add("since", stamp(f.Since))
	}
	add("user", f.UserID)
	add("kind", f.Kind)
	add("sponsor", f.Sponsor)
	add("swarm", f.Swarm)
	add("none", f.None)
	add("harness", f.Harness)
	add("host", f.Host)
	add("folder", f.Folder)
	add("had", f.Had)
	add("name", f.Name)
	if f.Name != "" && f.Display {
		out = append(out, "or display")
	}
	return "[" + strings.Join(out, " ") + "]"
}

type fakeRecordedList struct {
	store.ConversationListRepo
	f *fakeRecorded
}

func (l fakeRecordedList) File(context.Context, int) (int, error) { return 0, nil }

func (l fakeRecordedList) OldestTurn(context.Context) (time.Time, bool, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	return time.Now(), l.f.recorded, nil
}

// pageAfterID answers up to limit of rows after the one named id.
func pageAfterID[T any](rows []T, id func(T) string, after string, limit int) []T {
	if after != "" {
		rows = rows[slices.IndexFunc(rows, func(r T) bool { return id(r) == after })+1:]
	}
	return slices.Clone(rows[:min(limit, len(rows))])
}

func (l fakeRecordedList) Page(ctx context.Context, f store.ConversationFilter, asc bool, c store.Cursor, limit int) ([]store.Conversation, error) {
	err := l.f.note(ctx, "page", filterWords(f), asc, c.Value, c.ID, limit)
	return pageAfterID(l.f.rows, func(r store.Conversation) string { return r.ID }, c.ID, limit), err
}

func (l fakeRecordedList) Counts(ctx context.Context, f store.ConversationFilter) (store.HadCounts, error) {
	return l.f.counts, l.f.note(ctx, "counts", filterWords(f))
}

func (l fakeRecordedList) Find(ctx context.Context, f store.ConversationFilter, q store.ConversationSearch, c store.Cursor, limit int) ([]store.ConversationHit, store.Cursor, error) {
	err := l.f.note(ctx, "find", filterWords(f), "q="+q.Substring, "hash="+q.ContentHash, c.Value, c.ID, limit)
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	if l.f.early > 0 {
		l.f.early--
		return nil, store.Cursor{Value: "read", ID: fmt.Sprintf("so-far-%d", l.f.early)}, err
	}
	if c.Value == "read" {
		c = store.Cursor{}
	}
	rows := pageAfterID(l.f.hits, func(h store.ConversationHit) string { return h.Turn.ID }, c.ID, limit+1)
	if len(rows) <= limit {
		return rows, store.Cursor{}, err
	}
	last := rows[limit-1].Turn
	return rows[:limit], store.Cursor{Value: "at:" + last.ID, ID: last.ID}, err
}

func (l fakeRecordedList) Users(ctx context.Context, f store.ConversationFilter, srt store.Sort, c store.UserCursor, limit int) ([]store.ConversationUser, error) {
	at := ""
	if c.ID != "" {
		at = stamp(c.LastAt)
	}
	err := l.f.note(ctx, "users", filterWords(f), srt.Key, srt.Asc, c.Value, at, c.ID, limit)
	if l.f.onUsers != nil {
		err = l.f.onUsers(ctx)
	}
	return pageAfterID(l.f.users, func(u store.ConversationUser) string { return u.UserID }, c.ID, limit), err
}

func (l fakeRecordedList) UserCounts(ctx context.Context, f store.ConversationFilter) (store.HadCounts, int, error) {
	err := l.f.note(ctx, "usercounts", filterWords(f))
	if l.f.onUserCounts != nil {
		err = l.f.onUserCounts(ctx)
	}
	return l.f.counts, 709, err
}

func (l fakeRecordedList) Groups(ctx context.Context, f store.ConversationFilter, by string, limit int) ([]store.ConversationGroup, int, error) {
	return l.f.groups, 9, l.f.note(ctx, "groups", filterWords(f), by, limit)
}

func (l fakeRecordedList) Values(ctx context.Context, f store.ConversationFilter, field, find string, limit int) ([]store.ValueCount, int, error) {
	return l.f.values, 643, l.f.note(ctx, "values", filterWords(f), field, find, limit)
}

// Get answers the conversation whose id or one of whose sessions' ids is id.
func (l fakeRecordedList) Get(ctx context.Context, id string) (store.Conversation, []store.ConversationSession, error) {
	if err := l.f.note(ctx, "get", id); err != nil {
		return store.Conversation{}, nil, err
	}
	if id != l.f.rows[0].ID && !slices.ContainsFunc(l.f.sessions, func(s store.ConversationSession) bool { return s.ID == id }) {
		return store.Conversation{}, nil, store.ErrNotFound
	}
	return l.f.rows[0], l.f.sessions, nil
}

func (l fakeRecordedList) Turns(ctx context.Context, id string, c store.Cursor, limit int) ([]store.ConversationTurn, store.Cursor, time.Time, error) {
	err := l.f.note(ctx, "turns", id, c.Value, c.ID, limit)
	if l.f.onTurns != nil {
		defer l.f.onTurns()
	}
	rows := pageAfterID(l.f.turns, func(t store.ConversationTurn) string { return t.ID }, c.ID, limit+1)
	if len(rows) <= limit {
		return rows, store.Cursor{}, time.Time{}, err
	}
	return rows[:limit], store.Cursor{Value: stamp(rows[limit-1].At), ID: rows[limit-1].ID}, rows[limit].At, err
}

type fakeRecordedCalls struct {
	store.SessionCallRepo
	f *fakeRecorded
}

func (c fakeRecordedCalls) Cursor(context.Context) (int64, bool, error)     { return 0, false, nil }
func (c fakeRecordedCalls) Start(context.Context, int64) error              { return nil }
func (c fakeRecordedCalls) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

func (c fakeRecordedCalls) Records(ctx context.Context, id string, from, to time.Time, after int64, limit int) ([]store.AuditRecord, error) {
	bound := func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return stamp(t)
	}
	return c.f.records, c.f.note(ctx, "records", id, bound(from), bound(to), after, limit)
}

var recordedAt = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

// fullConversation is a conversation with a value in every field.
func fullConversation(id string, minute int) store.Conversation {
	return store.Conversation{ID: id, UserID: "u-altair", Username: "altair", Kind: store.UserKindAgent, Sponsor: "carol", Swarm: "night-shift",
		Harness: "claude-code", Host: "runner-057", Folder: "/srv/pay-api", Question: "Why does the build fail?", Preview: "It was the cache.",
		FirstAt: recordedAt, LastAt: recordedAt.Add(time.Duration(minute) * time.Minute), Live: true, Calls: 12, Denied: 1, Approvals: 2}
}

// recordedRig is a booted strazad over a fakeRecorded with a value in every
// field of every row.
type recordedRig struct {
	app   *App
	base  string
	fake  *fakeRecorded
	admin string // the ID token of a holder of straza-admin
}

func newRecordedRig(t *testing.T, mutators ...func(*config.Config)) *recordedRig {
	t.Helper()
	conv := fullConversation("ses-1", 30)
	turn := store.ConversationTurn{ID: "turn-1", SessionID: "ses-1", UserID: "u-altair", Kind: "reply", Mode: "redact", Content: "notes. It was the cache.",
		Truncated: true, ContentHash: "sha256:aa", AgentType: "researcher", AgentID: "a-1", AnswerAt: 7, At: recordedAt}
	gone := turn
	gone.ID, gone.Content, gone.BodyExternal, gone.At = "turn-2", "", true, recordedAt.Add(time.Minute)
	f := &fakeRecorded{
		rows: []store.Conversation{conv, fullConversation("ses-3", 20)},
		hits: []store.ConversationHit{{Conversation: conv, Turn: turn}, {Conversation: fullConversation("ses-3", 20), Turn: gone}},
		users: []store.ConversationUser{
			{UserID: "u-altair", Username: "altair", Kind: store.UserKindAgent, Sponsor: "carol", Swarm: "night-shift", Host: "runner-057", Hosts: 3,
				Latest: "Why does the build fail?", Conversations: 94, Denied: 3, Approvals: 4, LastAt: recordedAt, Live: true},
			{UserID: "u-otto", Username: "otto", Kind: store.UserKindAgent, Sponsor: "dave", LastAt: recordedAt.Add(-time.Minute), Conversations: 2}},
		groups:   []store.ConversationGroup{{Name: "carol", Kind: store.UserKindAgent, Users: 4001, Live: 165, Conversations: 279880, Denied: 135, Approvals: 276}},
		values:   []store.ValueCount{{Value: "runner-057", Count: 39}},
		counts:   store.HadCounts{All: 20, Live: 5, Denied: 3, Approval: 2},
		sessions: []store.ConversationSession{{ID: "ses-1", FirstAt: recordedAt, LastAt: recordedAt.Add(time.Minute), Turns: 2}, {ID: "ses-2", FirstAt: recordedAt, LastAt: recordedAt, Turns: 1}},
		turns:    []store.ConversationTurn{turn, gone, {ID: "turn-3", SessionID: "ses-2", Kind: "prompt", Content: "Thanks.", ContentHash: "sha256:bb", Mode: "verbatim", At: recordedAt.Add(2 * time.Minute)}},
		recorded: true,
	}
	rig := &recordedRig{fake: f}
	rig.app, rig.base = testAppPreRun(t, []func(*App){func(a *App) { f.Store = a.store; a.store = f }}, mutators...)
	mkHuman(t, rig.app, "root", AdminRole)
	rig.admin = loginDeviceFlow(t, rig.base, "root", "hunter2!")
	return rig
}

// token mints an admin API token of scope.
func (rig *recordedRig) token(t *testing.T, scope string) string {
	t.Helper()
	var out struct {
		Token string `json:"token"`
	}
	if code := adminReq(t, http.MethodPost, rig.base+"/v1/admin/api-tokens", rig.admin, map[string]any{"name": "t-" + scope, "scope": scope}, &out); code != http.StatusCreated {
		t.Fatalf("mint %s = %d", scope, code)
	}
	return out.Token
}

// get reads path on bearer into a JSON object.
func (rig *recordedRig) get(t *testing.T, bearer, path string) (int, map[string]any) {
	t.Helper()
	code, body, _ := adminBytes(t, http.MethodGet, rig.base+path, bearer, "", nil)
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("GET %s answered %d %q, want a JSON object", path, code, body)
	}
	return code, out
}
