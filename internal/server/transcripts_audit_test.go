package server

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// searchedText is what the tests search for. It stands in a recorded turn
// and in the search of a reader, and in no audit record.
const searchedText = "not-a-real-secret"

// readRig is a recordedRig whose own store holds two recorded sessions of
// lin, for the three routes that read the turns of a session. Kim reads as
// an administrator.
type readRig struct {
	*recordedRig
	lin, kim, root store.User
}

func newReadRig(t *testing.T, mutators ...func(*config.Config)) *readRig {
	t.Helper()
	rig := &readRig{recordedRig: newRecordedRig(t, append(mutators, recordedAreas)...)}
	rig.kim = seedIdentity(t, rig.app)
	grantAdmin(t, rig.app, rig.kim.ID)
	var err error
	if rig.root, err = rig.app.store.Users().GetByUsername(t.Context(), "root"); err != nil {
		t.Fatal(err)
	}
	rig.lin = mkHuman(t, rig.app, "lin")
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	turns := []store.ConversationTurn{
		{CEID: "read-1", SessionID: "rec-1", UserID: rig.lin.ID, Kind: "prompt", Mode: "verbatim", Content: "The value is " + searchedText, ContentHash: sumOf(searchedText), At: at},
		{CEID: "read-2", SessionID: "rec-1", UserID: rig.lin.ID, Kind: "reply", Mode: "verbatim", Content: "Noted.", ContentHash: sumOf("Noted."), At: at.Add(time.Second)},
		{CEID: "read-3", SessionID: "rec-2", UserID: rig.lin.ID, Kind: "prompt", Mode: "verbatim", Content: "Go on.", ContentHash: sumOf("Go on."), At: at.Add(time.Minute)},
		{CEID: "read-4", SessionID: "rec-gone", UserID: rig.lin.ID, Kind: "prompt", Mode: "verbatim", BodyExternal: true, ContentHash: sumOf("gone"), At: at.Add(2 * time.Minute)},
	}
	if n, err := rig.app.store.Conversations().InsertBatch(t.Context(), turns); err != nil || n != len(turns) {
		t.Fatalf("InsertBatch = %d, %v", n, err)
	}
	return rig
}

// recordedRead is one read of recorded text and what its record says beside
// the actor.
type recordedRead struct {
	name, path string
	data       map[string]any
}

// recordedReads is every route that answers recorded text, the searches and
// the reads of one person's text included.
func (rig *readRig) recordedReads() []recordedRead {
	read := func(route, kind, target, user, username string) map[string]any {
		return map[string]any{"action": "transcripts.read", "route": "GET " + route, "targetKind": kind, "target": target, "user": user, "username": username}
	}
	// The text of every list is that of one person, whose id and name each
	// record holds. limited says that the request asked for that person.
	list := func(route string, rows int, user, username string, limited, searched bool) map[string]any {
		out := map[string]any{"action": "transcripts.list", "route": "GET " + route, "rows": rows, "users": []string{user}, "usernames": []string{username}}
		if limited {
			out["user"], out["username"] = user, username
		}
		if searched {
			out["searched"] = true
		}
		return out
	}
	const conversations, search = "/v1/admin/conversations", "/v1/admin/transcripts/search"
	lin := func(route string, rows int, limited, searched bool) map[string]any {
		return list(route, rows, rig.lin.ID, "lin", limited, searched)
	}
	altair := func(route string, rows int, limited, searched bool) map[string]any {
		return list(route, rows, "u-altair", "altair", limited, searched)
	}
	return []recordedRead{
		{"a session's transcript", "/v1/admin/sessions/rec-1/transcript", read("/v1/admin/sessions/{id}/transcript", "session", "rec-1", rig.lin.ID, "lin")},
		{"the list of sessions", "/v1/admin/transcripts", lin("/v1/admin/transcripts", 3, false, false)},
		{"the newest turns of everybody", search, lin(search, 4, false, false)},
		{"the newest turns of one person", search + "?user=lin", lin(search, 4, true, false)},
		{"a search for a text", search + "?q=" + searchedText, lin(search, 1, false, true)},
		{"a search for a hash in one person's turns", search + "?hash=" + sumOf(searchedText) + "&user=" + rig.lin.ID, lin(search, 1, true, true)},
		{"the list of conversations", conversations, altair(conversations, 2, false, false)},
		{"one row of the list", conversations + "?limit=1", altair(conversations, 1, false, false)},
		{"the conversations of one person", conversations + "?user=u-altair", altair(conversations, 2, true, false)},
		{"a search of the conversations", conversations + "?q=" + searchedText, altair(conversations, 2, false, true)},
		{"a search of the conversations by hash", conversations + "?hash=" + sumOf(searchedText), altair(conversations, 2, false, true)},
		{"the people with a conversation", conversations + "/users", altair(conversations+"/users", 2, false, false)},
		{"one person among them", conversations + "/users?user=u-altair", altair(conversations+"/users", 2, true, false)},
		{"one conversation", conversations + "/ses-1", read(conversations+"/{id}", "conversation", "ses-1", "u-altair", "altair")},
		{"one conversation by the id of another session of it", conversations + "/ses-2", read(conversations+"/{id}", "conversation", "ses-1", "u-altair", "altair")},
		{"the turns of one conversation", conversations + "/ses-1/turns", read(conversations+"/{id}/turns", "conversation", "ses-1", "u-altair", "altair")},
	}
}

// forgetReads forgets which reads have a record already.
func (rig *readRig) forgetReads() {
	rig.app.transcriptReads.mu.Lock()
	defer rig.app.transcriptReads.mu.Unlock()
	rig.app.transcriptReads.until = nil
}

// pass lets d go by for the reads that have a record.
func (rig *readRig) pass(d time.Duration) {
	rig.app.transcriptReads.mu.Lock()
	defer rig.app.transcriptReads.mu.Unlock()
	for k, until := range rig.app.transcriptReads.until {
		rig.app.transcriptReads.until[k] = until.Add(-d)
	}
}

// readRecord answers the record of the read want by the actor given.
func readRecord(want, actor map[string]any) string {
	out := maps.Clone(want)
	maps.Copy(out, actor)
	return adminRecord(out)
}

// TestTranscriptReadsAreRecorded pins the audit record of every route that
// answers recorded text: one record for a session, a sign-in, another
// person's sign-in and an admin API token each, which names who read, what
// was read and whose text it was, and none for the same read again.
func TestTranscriptReadsAreRecorded(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	session, _ := checkinToken(t, rig.app, rig.base)
	login := loginDeviceFlow(t, rig.base, "kim", "hunter2!")
	tokenID, token := mintConnectToken(t, rig.base, rig.admin, "leak-hunter", "transcripts:read")
	callers := []struct {
		name, bearer string
		actor        map[string]any
	}{
		{"a session", session, map[string]any{"actor": "kim", "actorId": rig.kim.ID, "actorVia": "session"}},
		{"a sign-in", login, map[string]any{"actor": "kim", "actorId": rig.kim.ID, "actorVia": "login"}},
		{"another person's sign-in", rig.admin, map[string]any{"actor": "root", "actorId": rig.root.ID, "actorVia": "login"}},
		{"an admin API token", token, map[string]any{"actor": "leak-hunter", "actorId": tokenID, "actorVia": "api-token"}},
	}
	for _, read := range rig.recordedReads() {
		rig.forgetReads()
		for _, c := range callers {
			what := c.name + " reads " + read.name
			got := recordsDuring(t, rig.app, func() {
				for range 3 {
					if code, body, _ := adminBytes(t, http.MethodGet, rig.base+read.path, c.bearer, "", nil); code != http.StatusOK {
						t.Fatalf("%s: GET %s = %d %s", what, read.path, code, body)
					}
				}
			})
			wantRecords(t, what, got, readRecord(read.data, c.actor))
		}
	}
	rows, err := rig.app.store.Outbox().ListRecent(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || len(rows) == 1000 {
		t.Fatalf("read %d outbox rows, want every row and less than the 1000 one read answers", len(rows))
	}
	for _, row := range rows {
		for _, text := range []string{searchedText, sumOf(searchedText)} {
			if strings.Contains(row.CE, text) {
				t.Errorf("the record %s holds what a reader searched for", row.CE)
			}
		}
	}
}

// TestTranscriptReadOncePerObject pins what counts as one read of a
// conversation or a session: one reader and the same one, whichever part of
// it is asked for. The next read after ten minutes has a record of its own.
func TestTranscriptReadOncePerObject(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	session, _ := checkinToken(t, rig.app, rig.base)
	get := func(path string) map[string]any {
		t.Helper()
		code, out := rig.get(t, session, path)
		if code != http.StatusOK {
			t.Fatalf("GET %s = %d %v", path, code, out)
		}
		return out
	}
	const conversations = "/v1/admin/conversations"
	for _, step := range []struct {
		name string
		call func()
		want int
	}{
		{"a conversation opened, its turns, their next page and the same again", func() {
			get(conversations + "/ses-1")
			page := get(conversations + "/ses-1/turns?limit=1")
			get(conversations + "/ses-1/turns?limit=1&cursor=" + page["next_cursor"].(string))
			get(conversations + "/ses-2")
			get(conversations + "/ses-1/turns")
		}, 1},
		{"another session", func() {
			get("/v1/admin/sessions/rec-1/transcript")
			get("/v1/admin/sessions/rec-2/transcript")
			get("/v1/admin/sessions/rec-1/transcript")
		}, 2},
	} {
		if got := recordsDuring(t, rig.app, step.call); len(got) != step.want {
			t.Errorf("%s wrote %d records, want %d:\n%s", step.name, len(got), step.want, strings.Join(got, "\n"))
		}
	}

	turns := func() { get(conversations + "/ses-1/turns"); get(conversations + "/ses-1") }
	rig.pass(9*time.Minute + 30*time.Second)
	if got := recordsDuring(t, rig.app, turns); len(got) != 0 {
		t.Errorf("a read half a minute before the ten minutes are over wrote %v, want no record", got)
	}
	rig.pass(30 * time.Second)
	if got := recordsDuring(t, rig.app, turns); len(got) != 1 {
		t.Errorf("a read after ten minutes wrote %d records, want 1", len(got))
	}
}

// TestTranscriptReadsWithoutText pins the reads that leave no record: an
// answer without recorded text to a request that searched for none, a
// refused read, a failed one, and the two routes that count conversations
// and name filters.
func TestTranscriptReadsWithoutText(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	session, _ := checkinToken(t, rig.app, rig.base)
	coding, _ := checkinTokenAs(t, rig.base, "claude-code")
	_, auditor := mintConnectToken(t, rig.base, rig.admin, "auditor", "audit:read")
	bare := fullConversation("ses-1", 30)
	bare.Question, bare.Preview = "", ""
	const conversations = "/v1/admin/conversations"
	for _, row := range []struct {
		name, bearer, path string
		change             func(f *fakeRecorded)
		code               int
	}{
		{"a session that recorded nothing", session, "/v1/admin/sessions/no-such-session/transcript", nil, http.StatusOK},
		{"a session whose text is gone", session, "/v1/admin/sessions/rec-gone/transcript", nil, http.StatusOK},
		{"the newest turns of a person nobody knows", session, "/v1/admin/transcripts/search?user=nobody", nil, http.StatusOK},
		{"a groups answer", session, conversations + "/groups?by=sponsor", nil, http.StatusOK},
		{"a values answer", session, conversations + "/values?field=harness", nil, http.StatusOK},
		{"a conversation without text", session, conversations + "/ses-1", func(f *fakeRecorded) { f.rows = []store.Conversation{bare} }, http.StatusOK},
		{"a list without text", session, conversations, func(f *fakeRecorded) { f.rows = []store.Conversation{bare} }, http.StatusOK},
		{"an empty list", session, conversations, func(f *fakeRecorded) { f.rows = nil }, http.StatusOK},
		{"a search with a text and a hash, which is refused", session, conversations + "?q=x&hash=" + sumOf("x"), nil, http.StatusBadRequest},
		{"a page of turns whose text is gone", session, conversations + "/ses-1/turns", func(f *fakeRecorded) { f.turns = f.turns[1:2] }, http.StatusOK},
		{"people without a text", session, conversations + "/users", func(f *fakeRecorded) { f.users = f.users[1:] }, http.StatusOK},
		{"an id that no conversation has", session, conversations + "/no-such-id", nil, http.StatusNotFound},
		{"a cursor of another list", session, conversations + "?cursor=eA", nil, http.StatusBadRequest},
		{"a read that fails", session, conversations, func(f *fakeRecorded) { f.err = context.DeadlineExceeded }, http.StatusInternalServerError},
		{"a token without the scope", auditor, conversations + "/ses-1/turns", nil, http.StatusForbidden},
		{"a session of a coding harness", coding, "/v1/admin/transcripts", nil, http.StatusForbidden},
		{"a caller without a credential", "", "/v1/admin/transcripts", nil, http.StatusUnauthorized},
	} {
		rig.fake.mu.Lock()
		rows, turns, users := rig.fake.rows, rig.fake.turns, rig.fake.users
		if row.change != nil {
			row.change(rig.fake)
		}
		rig.fake.mu.Unlock()
		got := recordsDuring(t, rig.app, func() {
			if code, body, _ := adminBytes(t, http.MethodGet, rig.base+row.path, row.bearer, "", nil); code != row.code {
				t.Errorf("%s: GET %s = %d %s, want %d", row.name, row.path, code, body, row.code)
			}
		})
		rig.fake.set(func() {
			rig.fake.rows, rig.fake.turns, rig.fake.users, rig.fake.early, rig.fake.err = rows, turns, users, 0, nil
		})
		got = slices.DeleteFunc(got, func(rec string) bool { return !strings.Contains(rec, "transcripts.") })
		if len(got) != 0 {
			t.Errorf("%s wrote %v, want no record of a read", row.name, got)
		}
	}
}

// TestTranscriptListWithoutPreviews pins that the list of sessions leaves no
// record when none of them has a text to preview.
func TestTranscriptListWithoutPreviews(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	login := loginDeviceFlow(t, base, "kim", "hunter2!")
	if _, err := app.store.Conversations().InsertBatch(t.Context(), []store.ConversationTurn{{CEID: "gone-1", SessionID: "rec-gone", UserID: user.ID,
		Kind: "prompt", Mode: "verbatim", BodyExternal: true, ContentHash: sumOf("gone"), At: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	got := recordsDuring(t, app, func() {
		var rows []map[string]any
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/transcripts", login, nil, &rows); code != http.StatusOK || len(rows) != 1 {
			t.Errorf("the list = %d with %v, want one session", code, rows)
		}
	})
	if len(got) != 0 {
		t.Errorf("a list without a text wrote %v, want no record", got)
	}
}

// TestTranscriptReadWithOneText pins that one recorded text is enough for a
// record, whichever part of the answer holds it.
func TestTranscriptReadWithOneText(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	conv := func(question, preview string) store.Conversation {
		c := fullConversation("ses-1", 30)
		c.Question, c.Preview = question, preview
		return c
	}
	none, hit := conv("", ""), store.ConversationTurn{ID: "turn-1", SessionID: "ses-1", Content: "It was the cache."}
	const conversations = "/v1/admin/conversations"
	for _, row := range []struct {
		name, path string
		change     func(f *fakeRecorded)
	}{
		{"a list with one question", conversations, func(f *fakeRecorded) { f.rows = []store.Conversation{none, conv("Why?", "")} }},
		{"a list with one preview", conversations, func(f *fakeRecorded) { f.rows = []store.Conversation{none, conv("", "Done.")} }},
		{"a search whose hit is the only text", conversations + "?q=cache", func(f *fakeRecorded) { f.hits = []store.ConversationHit{{Conversation: none, Turn: hit}} }},
		{"a conversation with a question", conversations + "/ses-1", func(f *fakeRecorded) { f.rows = []store.Conversation{conv("Why?", "")} }},
		{"a conversation with a preview", conversations + "/ses-1", func(f *fakeRecorded) { f.rows = []store.Conversation{conv("", "Done.")} }},
		{"a page with one turn that has its text", conversations + "/ses-1/turns", nil},
	} {
		rig.forgetReads()
		if row.change != nil {
			rig.fake.set(func() { row.change(rig.fake) })
		}
		got := recordsDuring(t, rig.app, func() {
			if code, out := rig.get(t, rig.admin, row.path); code != http.StatusOK {
				t.Errorf("%s: GET %s = %d %v", row.name, row.path, code, out)
			}
		})
		if len(got) != 1 {
			t.Errorf("%s wrote %d records, want 1: %v", row.name, len(got), got)
		}
	}
}

// answerWatch runs before at the first byte of an answer, so a test sees
// what is written by then.
type answerWatch struct {
	*httptest.ResponseRecorder
	before func()
}

func (w *answerWatch) WriteHeader(code int) {
	if w.before != nil {
		w.before()
		w.before = nil
	}
	w.ResponseRecorder.WriteHeader(code)
}

// TestTranscriptReadIsRecordedBeforeItsAnswer pins that the record of a read
// is stored before the first byte of its answer leaves, on every route, and
// that a client that hung up while the text was read has its record all the
// same.
func TestTranscriptReadIsRecordedBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	actor := map[string]any{"actor": "kim", "actorId": rig.kim.ID, "actorVia": "login"}
	login := loginDeviceFlow(t, rig.base, "kim", "hunter2!")
	serve := func(ctx context.Context, path string, before func()) int {
		req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+login)
		w := &answerWatch{ResponseRecorder: httptest.NewRecorder(), before: before}
		rig.app.http.Handler.ServeHTTP(w, req)
		return w.Code
	}
	for _, read := range rig.recordedReads() {
		rig.forgetReads()
		since := outboxSince(t, rig.app)
		early := -1
		code := serve(t.Context(), read.path, func() {
			early = len(since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == read.data["action"] }))
		})
		if code != http.StatusOK || early != 1 {
			t.Errorf("%s answered %d with %d records stored before the answer, want 200 with 1", read.name, code, early)
		}
	}

	rig.forgetReads()
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	rig.fake.set(func() { rig.fake.onTurns = leave })
	got := recordsDuring(t, rig.app, func() { serve(ctx, "/v1/admin/conversations/ses-1/turns", nil) })
	if ctx.Err() == nil {
		t.Fatal("the client never left")
	}
	wantRecords(t, "a client that left while the turns were read", got, readRecord(map[string]any{"action": "transcripts.read",
		"route": "GET /v1/admin/conversations/{id}/turns", "targetKind": "conversation", "target": "ses-1", "user": "u-altair", "username": "altair"}, actor))
}

// TestTranscriptReadsAreBounded pins that the server's own memory of reads
// has the limit.
func TestTranscriptReadsAreBounded(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	if app.transcriptReads.max != 4096 {
		t.Errorf("the memory of recorded reads holds %d entries at most, want 4096", app.transcriptReads.max)
	}
}

// TestReadAndRefusalRecordsMatchTheSpecExamples pins that each record of
// spec/events revision 94 that this package writes on its own holds the
// members of its example, and the fixed values the example shows.
func TestReadAndRefusalRecordsMatchTheSpecExamples(t *testing.T) {
	t.Parallel()
	person := auditActor{Name: "kim", ID: "u-kim", Via: "session"}
	for name, tc := range map[string]struct {
		write func(app *App, r *http.Request)
		fixed []string
	}{
		"valid-audit-admin-transcripts-read.json": {func(app *App, r *http.Request) {
			app.auditTranscriptRead(httptest.NewRecorder(), r, readConversation, "ses-1", "u-lin", "lin")
		}, []string{"action", "targetKind"}},
		"valid-audit-admin-transcripts-list.json": {func(app *App, r *http.Request) {
			var lin textPeople
			lin.add("u-lin", "lin")
			app.auditTranscriptList(httptest.NewRecorder(), r, textList{rows: 3, searched: true, limited: "u-lin", people: lin})
		}, []string{"action", "rows", "searched"}},
		"valid-audit-admin-transcripts-list-people.json": {func(app *App, r *http.Request) {
			var people textPeople
			people.add("u-kim", "kim")
			people.add("u-gone", "")
			people.add("u-altair", "altair")
			app.auditTranscriptList(httptest.NewRecorder(), r, textList{rows: 50, people: people})
		}, []string{"action", "rows"}},
		"valid-audit-admin-admin-refused-second-person.json": {func(app *App, r *http.Request) {
			r.SetPathValue("id", "41")
			rw := &refusalWatch{status: http.StatusConflict, code: codeSecondPerson, body: mustJSON(map[string]string{"error": secondPersonAuthorRefusal})}
			app.recordRefusal(r, person, rw)
		}, []string{"action", "httpStatus", "code", "reason", "target"}},
		"valid-audit-admin-sink-replay.json": {func(app *App, r *http.Request) {
			app.auditSinkReplay(r, "siem", spine.ReplayResult{Replayed: 118}, nil)
		}, []string{"action", "sink", "replayed", "remaining", "stopped"}},
		"valid-audit-admin-sink-replay-failed.json": {func(app *App, r *http.Request) {
			app.auditSinkReplay(r, "siem", spine.ReplayResult{Replayed: 37}, errors.New("events: dead-letter stream: nats: connection closed"))
		}, []string{"action", "sink", "replayed", "outcome", "reason"}},
		"valid-audit-tool-audit-refused.json": {func(app *App, r *http.Request) {
			evs, err := app.refusedUploads(authn.Claims{Session: "ses-1", Subject: "u-kim", Harness: "claude-code"},
				[]*namedVerdict{{why: refusedOtherDevice, named: "ses-0", first: "rec-1", count: 14}})
			if err == nil {
				_, err = app.store.Outbox().Insert(r.Context(), evs[0])
			}
			if err != nil {
				t.Error(err)
			}
		}, []string{"event", "harness", "refusedRecords", "reason"}},
	} {
		log, _ := captureLogger()
		outbox := &flakyOutbox{}
		app := &App{store: flakyOutboxStore{outbox: outbox}, log: log}
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/x", nil)
		tc.write(app, req.WithContext(withActor(req.Context(), person)))
		if len(outbox.rows) != 1 {
			t.Fatalf("%s: %d records, want 1", name, len(outbox.rows))
		}
		var want, got struct {
			ID   string         `json:"id"`
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "spec", "events", "examples", name))
		if err != nil || json.Unmarshal(raw, &want) != nil || json.Unmarshal([]byte(outbox.rows[0].CE), &got) != nil {
			t.Fatalf("%s: the example or the record does not parse: %v", name, err)
		}
		if g, w := slices.Sorted(maps.Keys(got.Data)), slices.Sorted(maps.Keys(want.Data)); !slices.Equal(g, w) || got.Type != want.Type {
			t.Errorf("%s: the record is a %s with %v, want a %s with %v", name, got.Type, g, want.Type, w)
		}
		for _, key := range tc.fixed {
			if got.Data[key] != want.Data[key] {
				t.Errorf("%s: %s is %v, want %v", name, key, got.Data[key], want.Data[key])
			}
		}
		if prefix, _, ok := strings.Cut(want.ID, ":"); ok && !strings.HasPrefix(got.ID, prefix+":") {
			t.Errorf("%s: the id is %s, want one that starts with %s:", name, got.ID, prefix)
		}
	}
}
