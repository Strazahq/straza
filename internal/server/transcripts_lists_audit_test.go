package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// getRows reads path as root and answers the body.
func (rig *readRig) getRows(t *testing.T, path string) []byte {
	t.Helper()
	code, body, _ := adminBytes(t, http.MethodGet, rig.base+path, rig.admin, "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", path, code, body)
	}
	return body
}

// TestTranscriptListPerRequest pins that every parameter of every list route
// makes another request, the page, the order and the length included, and
// that the same one has one record in ten minutes, in whatever order its
// parameters stand. So a read of one row never stands for a read of a
// thousand.
func TestTranscriptListPerRequest(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	rig.fake.set(func() {
		for i := range rig.fake.users {
			rig.fake.users[i].Latest = "Why does the build fail?"
		}
	})
	next := func(path string) string {
		var page struct {
			Next string `json:"next_cursor"`
		}
		if err := json.Unmarshal(rig.getRows(t, path), &page); err != nil || page.Next == "" {
			t.Fatalf("GET %s names no next page: %v", path, err)
		}
		return "limit=1&cursor=" + page.Next
	}
	filters := []string{"since=2026-12-01T00:00:00Z", "since=2026-12-02T00:00:00Z", "user=u-altair", "kind=agent", "sponsor=carol", "swarm=night-shift", "none=sponsor",
		"harness=claude-code", "host=runner-057", "folder=/srv/pay-api", "had=live", "sort=last", "order=asc", "order=desc", "limit=1", "limit=200"}
	const conversations, users = "/v1/admin/conversations", "/v1/admin/conversations/users"
	for _, route := range []struct {
		path    string
		queries []string
	}{
		{"/v1/admin/transcripts", []string{"", "limit=2", "limit=1000"}},
		{"/v1/admin/transcripts/search", []string{"", "limit=2", "limit=1000", "user=lin", "q=" + searchedText, "q=Noted", "hash=" + sumOf(searchedText), "hash=" + sumOf("Noted."),
			"user=lin&limit=2", "q=" + searchedText + "&user=lin"}},
		{conversations, append([]string{"", "q=cache", "q=build", "hash=" + sumOf("one"), "hash=" + sumOf("two"), next(conversations + "?limit=1")}, filters...)},
		{users, append([]string{"", "name=alt", "name=veg", "sort=name", "sort=conversations", next(users + "?limit=1")}, filters...)},
	} {
		rig.forgetReads()
		for _, query := range route.queries {
			got := recordsDuring(t, rig.app, func() {
				for range 2 {
					rig.getRows(t, route.path+"?"+query)
				}
			})
			if len(got) != 1 {
				t.Errorf("%s?%s, asked twice after the requests before it, wrote %d records, want 1: %v", route.path, query, len(got), got)
			}
		}
		if got := recordsDuring(t, rig.app, func() {
			for _, query := range route.queries {
				parts := strings.Split(query, "&")
				slices.Reverse(parts)
				rig.getRows(t, route.path+"?"+strings.Join(parts, "&"))
			}
		}); len(got) != 0 {
			t.Errorf("the same requests of %s with their parameters in another order wrote %v, want no record", route.path, got)
		}
	}
}

// TestTranscriptListNamesNewPeople pins when a request that has a record
// writes another one: when its answer holds the text of somebody whom no
// record of the last ten minutes names, and then with everybody of that
// answer. Somebody who leaves the page and comes back is named already, and
// a row without text names nobody.
func TestTranscriptListNamesNewPeople(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	of := func(name, preview string) store.Conversation {
		c := fullConversation("ses-"+name, 30)
		c.UserID, c.Username, c.Question, c.Preview = "u-"+name, name, "", preview
		return c
	}
	altair, otto, mute, iris := of("altair", "Done."), of("otto", "Merged."), of("mute", ""), of("iris", "Shipped.")
	const path = "/v1/admin/conversations"
	for _, step := range []struct {
		name string
		path string
		pass time.Duration
		rows []store.Conversation
		want []string // the people of the one record, nil for none
	}{
		{"the first read", path, 0, []store.Conversation{altair}, []string{"altair"}},
		{"the same page again", path, time.Minute, []store.Conversation{altair}, nil},
		{"the page with a second conversation of the same person", path, 0, []store.Conversation{altair, altair}, nil},
		{"the page with a row that has no text", path, 0, []store.Conversation{mute, altair}, nil},
		{"a new person on the page", path, time.Minute, []store.Conversation{otto, altair}, []string{"otto", "altair"}},
		{"the page without the first person", path, time.Minute, []store.Conversation{otto}, nil},
		{"the first person back on the page", path, time.Minute, []store.Conversation{altair, otto}, nil},
		{"another request with the same people", path + "?limit=20", 0, []store.Conversation{altair, otto}, []string{"altair", "otto"}},
		{"a third person in place of the two", path, time.Minute, []store.Conversation{iris}, []string{"iris"}},
		{"the two ten minutes after their record", path, 7 * time.Minute, []store.Conversation{altair, otto}, []string{"altair", "otto"}},
		{"the third, whose record is younger", path, 0, []store.Conversation{iris, otto}, nil},
		{"the third ten minutes after theirs", path, 3 * time.Minute, []store.Conversation{iris, otto}, []string{"iris", "otto"}},
	} {
		rig.pass(step.pass)
		rig.fake.set(func() { rig.fake.rows = step.rows })
		got := recordsDuring(t, rig.app, func() { rig.getRows(t, step.path) })
		var want []string
		if step.want != nil {
			ids := make([]string, len(step.want))
			for i, name := range step.want {
				ids[i] = "u-" + name
			}
			root := map[string]any{"actor": "root", "actorId": rig.root.ID, "actorVia": "login"}
			want = []string{readRecord(map[string]any{"action": "transcripts.list", "route": "GET /v1/admin/conversations", "rows": len(step.rows), "users": ids, "usernames": step.want}, root)}
		}
		wantRecords(t, step.name, got, want...)
	}
}

// TestTranscriptListNamesADeletedUser pins that a person who has no user row
// any more is in the record by their id, with an empty name at their place,
// and that a person whose recorded text is gone is not in it.
func TestTranscriptListNamesADeletedUser(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	at := time.Now().UTC()
	if _, err := rig.app.store.Conversations().InsertBatch(t.Context(), []store.ConversationTurn{
		{CEID: "del-1", SessionID: "rec-del", UserID: "u-deleted", Kind: "prompt", Mode: "verbatim", Content: "Goodbye.", ContentHash: sumOf("Goodbye."), At: at},
		{CEID: "mute-1", SessionID: "rec-mute", UserID: "u-mute", Kind: "prompt", Mode: "verbatim", BodyExternal: true, ContentHash: sumOf("mute"), At: at}}); err != nil {
		t.Fatal(err)
	}
	for path, rows := range map[string]int{"/v1/admin/transcripts": 5, "/v1/admin/transcripts/search": 6} {
		got := recordsDuring(t, rig.app, func() { rig.getRows(t, path) })
		wantRecords(t, "GET "+path, got, adminRecord(map[string]any{"action": "transcripts.list", "actor": "root", "actorId": rig.root.ID, "actorVia": "login",
			"route": "GET " + path, "rows": rows, "users": []string{"u-deleted", rig.lin.ID}, "usernames": []string{"", "lin"}}))
	}
}

// TestTranscriptListOfAThousandPeople pins that the longest list there is,
// 1,000 rows of 1,000 people, names every one of them in a record that
// reaches the chain whole, on both databases, and that one row before it
// does not stand for it.
func TestTranscriptListOfAThousandPeople(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, rig *readRig) {
		const people = 1000
		at := time.Now().UTC()
		turns := make([]store.ConversationTurn, people)
		var ids, names []string
		for i := range people {
			u, err := rig.app.store.Users().Create(t.Context(), store.User{Username: fmt.Sprintf("firstname.lastname-%04d@example.com", i)})
			if err != nil {
				t.Fatal(err)
			}
			ids, names = append(ids, u.ID), append(names, u.Username)
			turns[i] = store.ConversationTurn{CEID: "many-" + u.ID, SessionID: uuid.NewString(), UserID: u.ID, Kind: "prompt", Mode: "verbatim",
				Content: "Good morning.", ContentHash: sumOf("Good morning."), At: at.Add(-time.Duration(i) * time.Second)}
		}
		if n, err := rig.app.store.Conversations().InsertBatch(t.Context(), turns); err != nil || n != people {
			t.Fatalf("InsertBatch = %d, %v", n, err)
		}
		for _, route := range []string{"/v1/admin/transcripts/search", "/v1/admin/transcripts"} {
			got := recordsDuring(t, rig.app, func() {
				rig.getRows(t, route+"?limit=1")
				for range 2 {
					rig.getRows(t, route+"?limit=1000")
				}
			})
			record := func(n int) string {
				return adminRecord(map[string]any{"action": "transcripts.list", "actor": "root", "actorId": rig.root.ID, "actorVia": "login",
					"route": "GET " + route, "rows": n, "users": ids[:n], "usernames": names[:n]})
			}
			if len(got) != 2 || got[0] != record(1) || got[1] != record(people) {
				t.Fatalf("one row and then 1,000 rows of %s wrote %d records, want one that names 1 person and one that names 1,000 in the order of the answer", route, len(got))
			}
		}
		// The last person of the list is found on the chain by their name.
		var chained []store.AuditRecord
		for deadline := time.Now().Add(20 * time.Second); len(chained) < 2 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			var err error
			if chained, err = rig.app.store.Audit().ListFiltered(context.Background(), store.AuditFilter{Q: names[people-1]}, 0, 10); err != nil {
				t.Fatal(err)
			}
		}
		if len(chained) != 2 {
			t.Fatalf("%d records on the chain name the last of 1,000 people, want the two lists", len(chained))
		}
		t.Logf("the record of a list of 1,000 people has %d bytes, with names of %d bytes", len(chained[0].CE), len(names[0]))
	}
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		run(t, newReadRig(t))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		dsn := freshPostgresDSN(t)
		run(t, newReadRig(t, func(c *config.Config) { c.Store = config.Store{Driver: config.DriverPostgres, DSN: dsn} }))
	})
}

// TestTranscriptListOfLongNames pins that the bound of a record leaves
// nobody out: 1,000 people with names of 300 characters, which a record
// writes as six bytes each, keep every id whole, and only names are cut.
func TestTranscriptListOfLongNames(t *testing.T) {
	t.Parallel()
	log, _ := captureLogger()
	outbox := &flakyOutbox{}
	app := &App{store: flakyOutboxStore{outbox: outbox}, log: log}
	var people textPeople
	for i := range 1000 {
		people.add(uuid.NewString(), fmt.Sprintf("%04d", i)+strings.Repeat("<", 296))
	}
	if !app.auditTranscriptList(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), textList{rows: 1000, people: people}) {
		t.Fatal("the list may not go out")
	}
	bound := store.BoundCE(outbox.rows[0].CE)
	var got struct {
		Data struct{ Users, Usernames []string }
	}
	if err := json.Unmarshal([]byte(bound), &got); err != nil || len(bound) > store.MaxRecordBytes {
		t.Fatalf("the record has %d bytes: %v", len(bound), err)
	}
	if !slices.Equal(got.Data.Users, people.ids) || len(got.Data.Usernames) != 1000 || !strings.HasPrefix(got.Data.Usernames[999], "0999<") {
		t.Errorf("the record holds %d ids and %d names, want all 1,000 ids whole and a name for each", len(got.Data.Users), len(got.Data.Usernames))
	}
}

// TestTranscriptReadObjects pins that two reads are the same only when all
// of it is the same: a conversation carries the id of its first session and
// is not that session, one parameter value never runs into the next, and
// two texts that are no valid UTF-8 are two searches.
func TestTranscriptReadObjects(t *testing.T) {
	t.Parallel()
	log, _ := captureLogger()
	outbox := &flakyOutbox{}
	app := &App{store: flakyOutboxStore{outbox: outbox}, log: log}
	req := func(pattern, query string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/x?"+query, nil)
		r.Pattern = pattern
		return r.WithContext(withActor(r.Context(), auditActor{Name: "kim", ID: "u-kim", Via: "session"}))
	}
	list := func(pattern, query string) {
		var lin textPeople
		lin.add("u-lin", "lin")
		app.auditTranscriptList(httptest.NewRecorder(), req(pattern, query), textList{rows: 1, people: lin})
	}
	read := func(kind string) {
		app.auditTranscriptRead(httptest.NewRecorder(), req("GET /a", ""), kind, "ses-1", "u-lin", "lin")
	}
	for _, step := range []struct {
		name string
		call func()
		want int
	}{
		{"a conversation", func() { read(readConversation) }, 1},
		{"its first session", func() { read(readSession) }, 2},
		{"a list", func() { list("GET /b", "q=a") }, 3},
		{"another list with its parameters", func() { list("GET /c", "q=a") }, 4},
		{"the first list again", func() { list("GET /b", "q=a") }, 4},
		{"a value that holds the next parameter", func() { list("GET /b", "q=a%26user%3Db") }, 5},
		{"the two parameters", func() { list("GET /b", "q=a&user=b") }, 6},
		{"a byte that starts no character", func() { list("GET /b", "q=%FF") }, 7},
		{"another such byte", func() { list("GET /b", "q=%FE") }, 8},
	} {
		step.call()
		if got := len(outbox.rows); got != step.want {
			t.Errorf("%d records after %s, want %d", got, step.name, step.want)
		}
	}
}

// TestRecordOnce pins the memory of recorded reads: a mark stands until its
// time, several stand only together, and past the limit the oldest go, so a
// flood of other keys makes more records and never fewer. first, which
// marks before the record is written, is as it was and knows no limit where
// none is set.
func TestRecordOnce(t *testing.T) {
	t.Parallel()
	o := recordOnce{max: 3}
	at := time.Now().Add(time.Hour)
	holds := func(want bool, keys ...string) {
		t.Helper()
		if got := o.holds(keys); got != want {
			t.Errorf("holds(%v) = %v, want %v", keys, got, want)
		}
		if len(o.until) > 3 {
			t.Errorf("it holds %d marks, want at most 3", len(o.until))
		}
	}
	mark := func(minute int, keys ...string) { o.mark(keys, at.Add(time.Duration(minute)*time.Minute)) }
	holds(false, "a")
	mark(0, "a", "b")
	holds(true, "a", "b")
	holds(true, "b")
	holds(false, "a", "c")
	mark(1, "a")
	mark(2, "c", "d") // b goes, the oldest
	holds(true, "a", "c", "d")
	holds(false, "b")
	mark(3, "e", "f", "g") // all three go
	holds(false, "a")
	holds(true, "e", "f", "g")
	mark(4, "h", "i", "j", "k") // more than it holds, so one of them goes
	if n := len(o.until); n != 3 {
		t.Errorf("it holds %d marks after four at once, want 3", n)
	}
	o.until = map[string]time.Time{"old": time.Now().Add(-time.Second), "new": at}
	holds(false, "old")
	holds(true, "new")
	mark(0, "x")
	if len(o.until) != 2 {
		t.Errorf("it holds %d marks after one ran out, want 2", len(o.until))
	}

	var unbounded recordOnce
	for i := range 5000 {
		if !unbounded.first(fmt.Sprint(i), at) {
			t.Fatalf("key %d reads as recorded", i)
		}
	}
	if unbounded.first("0", at) {
		t.Error("a mark went without a limit")
	}
	unbounded.until["0"] = time.Now().Add(-time.Second)
	if !unbounded.first("0", at) {
		t.Error("a mark that ran out still stands")
	}
}
