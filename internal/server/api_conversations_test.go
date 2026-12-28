package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/bodystore"
	"github.com/strazahq/straza/internal/store"
)

// textSum is the hexadecimal SHA-256 of some text.
const textSum = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// TestConversationsBadRequests pins the 400 of every parameter value that a
// conversations route or the audit list's conversation filter refuses.
func TestConversationsBadRequests(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	const (
		list, users = "/v1/admin/conversations?", "/v1/admin/conversations/users?"
		audit       = "/v1/admin/audit?"
		stale       = "invalid or stale cursor: re-fetch from the start"
		only        = "conversation combines with from, to, after and limit only"
		hashMsg     = "hash must be sha256: and the 64 hexadecimal digits of the SHA-256 of the text"
		noneMsg     = "none must be sponsor, swarm or sponsor,swarm"
		sinceMsg    = "since must be an RFC3339 time, for example 2026-12-07T09:00:00Z"
	)
	tests := []struct{ path, want string }{
		{list + "kind=human", "kind must be person, agent or service"},
		{list + "kind=Agent", "kind must be person, agent or service"},
		{list + "none=kind", noneMsg},
		{list + "none=sponsor,", noneMsg},
		{list + "none=sponsor,swarm,sponsor", noneMsg},
		{list + "had=allowed", "had must be live, denied or approval"},
		{list + "had=approvals", "had must be live, denied or approval"},
		{list + "since=yesterday", sinceMsg},
		{list + "since=2026-12-07", sinceMsg},
		{list + "since=1765098000", sinceMsg},
		{list + "hash=sha256:" + textSum[:63], hashMsg},
		{list + "hash=sha256:" + textSum + "0", hashMsg},
		{list + "hash=sha256:" + textSum + "00", hashMsg},
		{list + "hash=sha256:" + strings.Repeat("g", 64), hashMsg},
		{list + "hash=" + textSum, hashMsg},
		{list + "hash=SHA256:" + textSum, hashMsg},
		{list + "hash=sha1:" + textSum, hashMsg},
		{list + "hash=sha256:", hashMsg},
		{list + "hash=%20sha256:" + textSum, hashMsg},
		{list + "hash=the+secret+itself", hashMsg},
		{list + "q=a&hash=sha256:aa", "q does not combine with hash"},
		{list + "q=a&order=asc", "order=asc does not combine with q or hash"},
		{list + "hash=sha256:aa&order=asc", "order=asc does not combine with q or hash"},
		{list + "q=" + strings.Repeat("a", 257), "q was not applied: it is 257 bytes long, and a search takes at most 256. Send a shorter part of the text."},
		{list + "q=" + url.QueryEscape(strings.Repeat("é", 129)), "q was not applied: it is 258 bytes long, and a search takes at most 256. Send a shorter part of the text."},
		{list + "order=newest", "order must be asc or desc"},
		{list + "sort=denied", "sort must be one of last"},
		{list + "cursor=nonsense", stale},
		{list + "cursor=%21", stale},
		{list + "cursor=" + historyCursor("ses-1"), stale},
		{users + "sort=calls", "sort must be one of approvals, conversations, denied, last, name, sponsor"},
		{users + "order=up", "order must be asc or desc"},
		{users + "had=none", "had must be live, denied or approval"},
		{users + "cursor=nonsense", stale},
		{"/v1/admin/conversations/groups?", "by must be sponsor or swarm"},
		{"/v1/admin/conversations/groups?by=host", "by must be sponsor or swarm"},
		{"/v1/admin/conversations/groups?by=swarm&kind=x", "kind must be person, agent or service"},
		{"/v1/admin/conversations/values?", "field must be sponsor, swarm, harness, host or folder"},
		{"/v1/admin/conversations/values?field=kind", "field must be sponsor, swarm, harness, host or folder"},
		{"/v1/admin/conversations/values?field=host&since=x", sinceMsg},
		{"/v1/admin/conversations/ses-1/turns?cursor=nonsense", stale},
		{audit + "from=2026-12-07T09:00:00Z", "from and to require conversation: add conversation="},
		{audit + "to=2026-12-07T09:00:00Z&q=x", "from and to require conversation: add conversation="},
		{audit + "conversation=ses-1&from=today", "from must be an RFC3339 time, for example 2026-12-07T09:00:00Z"},
		{audit + "conversation=ses-1&to=today", "to must be an RFC3339 time, for example 2026-12-07T09:00:00Z"},
		{audit + "conversation=ses-1&q=x", only},
		{audit + "conversation=ses-1&type=straza.audit.mcp", only},
		{audit + "conversation=ses-1&effect=deny", only},
		{audit + "conversation=ses-1&user=altair", only},
		{audit + "conversation=ses-1&session=ses-1", only},
		{audit + "conversation=ses-1&order=desc", only},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			code, got := rig.get(t, rig.admin, tt.path)
			if code != http.StatusBadRequest || got["error"] != tt.want {
				t.Errorf("answered %d %q, want 400 %q", code, got["error"], tt.want)
			}
		})
	}
}

// TestConversationsAskTheStore pins what each route asks of the store for
// the parameters it takes: the filter, the user by name or by id, the sort,
// the limit and its bounds, and that the counts come with the first page of
// a list that is not searched alone.
func TestConversationsAskTheStore(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	root, err := rig.app.store.Users().GetByUsername(t.Context(), "root")
	if err != nil {
		t.Fatal(err)
	}
	const all = "since=2026-12-07T10:00:00%2B01:00&user=u-altair&kind=agent&sponsor=carol&swarm=night&none=swarm&harness=codex&host=h1&folder=/a+b&had=denied"
	const allWords = "[since=2026-12-07T09:00:00Z user=u-altair kind=agent sponsor=carol swarm=night none=swarm harness=codex host=h1 folder=/a b had=denied]"
	const base = "/v1/admin/conversations"
	tests := []struct {
		path string
		want map[string]string
	}{
		{base, map[string]string{"page": "[] false   51", "counts": "[]"}},
		{base + "?order=asc&limit=7", map[string]string{"page": "[] true   8", "counts": "[]"}},
		{base + "?order=desc&sort=last&limit=200", map[string]string{"page": "[] false   201", "counts": "[]"}},
		{base + "?limit=201", map[string]string{"page": "[] false   201", "counts": "[]"}},
		{base + "?limit=0", map[string]string{"page": "[] false   51", "counts": "[]"}},
		{base + "?limit=ten", map[string]string{"page": "[] false   51", "counts": "[]"}},
		{base + "?" + all, map[string]string{"page": allWords + " false   51", "counts": allWords}},
		{base + "?none=sponsor,swarm", map[string]string{"page": "[none=sponsor,swarm] false   51", "counts": "[none=sponsor,swarm]"}},
		{base + "?user=root", map[string]string{"page": "[user=" + root.ID + "] false   51", "counts": "[user=" + root.ID + "]"}},
		{base + "?user=nobody", map[string]string{"page": "[user=nobody] false   51", "counts": "[user=nobody]"}},
		{base + "?q=" + url.QueryEscape("Build  FAILS") + "&had=approval", map[string]string{"find": "[had=approval] q=Build  FAILS hash=   50"}},
		{base + "?q=" + strings.Repeat("a", 256), map[string]string{"find": "[] q=" + strings.Repeat("a", 256) + " hash=   50"}},
		{base + "?hash=sha256:" + textSum + "&limit=500", map[string]string{"find": "[] q= hash=sha256:" + textSum + "   200"}},
		{base + "?hash=sha256:" + strings.ToUpper(textSum), map[string]string{"find": "[] q= hash=sha256:" + textSum + "   50"}},
		{base + "/users", map[string]string{"users": "[] last false    51", "usercounts": "[]"}},
		{base + "/users?" + all + "&name=Alt", map[string]string{"users": allWords[:len(allWords)-1] + " name=Alt or display] last false    51", "usercounts": allWords[:len(allWords)-1] + " name=Alt or display]"}},
		{base + "/users?sort=last&order=asc", map[string]string{"users": "[] last true    51", "usercounts": "[]"}},
		{base + "/users?sort=name", map[string]string{"users": "[] name true    51", "usercounts": "[]"}},
		{base + "/users?sort=name&order=desc", map[string]string{"users": "[] name false    51", "usercounts": "[]"}},
		{base + "/users?sort=sponsor", map[string]string{"users": "[] sponsor true    51", "usercounts": "[]"}},
		{base + "/users?sort=conversations", map[string]string{"users": "[] conversations false    51", "usercounts": "[]"}},
		{base + "/users?sort=denied", map[string]string{"users": "[] denied false    51", "usercounts": "[]"}},
		{base + "/users?sort=approvals&order=asc", map[string]string{"users": "[] approvals true    51", "usercounts": "[]"}},
		{base + "/groups?by=sponsor&name=alt&kind=person", map[string]string{"groups": "[kind=person name=alt or display] sponsor 500"}},
		{base + "/groups?by=swarm&limit=3", map[string]string{"groups": "[] swarm 500"}},
		{base + "/values?field=host", map[string]string{"values": "[] host  8"}},
		{base + "/values?field=folder&find=PAY&limit=51&harness=codex", map[string]string{"values": "[harness=codex] folder PAY 50"}},
		{base + "/ses-1", map[string]string{"get": "ses-1"}},
		{base + "/ses-2/turns", map[string]string{"get": "ses-2", "turns": "ses-1   100"}},
		{base + "/ses-1/turns?limit=999", map[string]string{"get": "ses-1", "turns": "ses-1   200"}},
		{"/v1/admin/audit?conversation=ses-1", map[string]string{"get": "ses-1", "records": "ses-1 - - 0 100"}},
		{"/v1/admin/audit?conversation=ses-2&from=2026-12-07T09:00:00Z&to=2026-12-07T10:00:00.5Z&after=7&limit=1000&order=asc",
			map[string]string{"get": "ses-2", "records": "ses-1 2026-12-07T09:00:00Z 2026-12-07T10:00:00.5Z 7 1000"}},
		{"/v1/admin/audit?conversation=ses-9", map[string]string{"get": "ses-9"}},
		{"/v1/admin/audit", map[string]string{}},
	}
	reads := []string{"page", "counts", "find", "users", "usercounts", "groups", "values", "get", "turns", "records"}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if code, body, _ := adminBytes(t, http.MethodGet, rig.base+tt.path, rig.admin, "", nil); code != http.StatusOK {
				t.Fatalf("answered %d %s, want 200", code, body)
			}
			got := map[string]string{}
			for _, read := range reads {
				if words, ok := rig.fake.took(read); ok {
					got[read] = words
				}
			}
			if !maps.Equal(got, tt.want) {
				t.Errorf("the store was asked %q, want %q", got, tt.want)
			}
		})
	}
}

// ids answers the field key of every item of an answer.
func ids(got map[string]any, key string) []string {
	out := []string{}
	for _, item := range got["items"].([]any) {
		out = append(out, fmt.Sprint(item.(map[string]any)[key]))
	}
	return out
}

// TestConversationsPages pins the walk of every paged route with one row a
// page: each row comes once, the store continues after the row the cursor
// names, and only the first page of a list that is not searched has counts.
func TestConversationsPages(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	const base = "/v1/admin/conversations"
	half, first := stamp(recordedAt.Add(30*time.Minute)), stamp(recordedAt)
	tests := []struct {
		path, key string
		want      []string
		read      string // the store read that takes the cursor
		second    string // what it is asked for the second page
		counts    bool
	}{
		{base + "?limit=1", "id", []string{"ses-1", "ses-3"}, "page", "[] false " + half + " ses-1 2", true},
		{base + "?limit=1&order=asc&host=h1", "id", []string{"ses-1", "ses-3"}, "page", "[host=h1] true " + half + " ses-1 2", true},
		{base + "?limit=1&q=cache", "id", []string{"ses-1", "ses-3"}, "find", "[] q=cache hash= at:turn-1 turn-1 1", false},
		{base + "/users?limit=1", "user_id", []string{"u-altair", "u-otto"}, "users", "[] last false " + first + " " + first + " u-altair 2", true},
		{base + "/users?limit=1&sort=name", "user_id", []string{"u-altair", "u-otto"}, "users", "[] name true altair " + first + " u-altair 2", true},
		{base + "/users?limit=1&sort=sponsor", "user_id", []string{"u-altair", "u-otto"}, "users", "[] sponsor true carol " + first + " u-altair 2", true},
		{base + "/users?limit=1&sort=conversations", "user_id", []string{"u-altair", "u-otto"}, "users", "[] conversations false 94 " + first + " u-altair 2", true},
		{base + "/users?limit=1&sort=denied", "user_id", []string{"u-altair", "u-otto"}, "users", "[] denied false 3 " + first + " u-altair 2", true},
		{base + "/users?limit=1&sort=approvals", "user_id", []string{"u-altair", "u-otto"}, "users", "[] approvals false 4 " + first + " u-altair 2", true},
		{base + "/ses-1/turns?limit=1", "id", []string{"turn-1", "turn-2", "turn-3"}, "turns", "ses-1 " + stamp(recordedAt.Add(time.Minute)) + " turn-2 1", false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			var walked []string
			cursor := ""
			for n := 0; n < 5; n++ {
				code, got := rig.get(t, rig.admin, tt.path+cursor)
				if code != http.StatusOK {
					t.Fatalf("page %d answered %d %v", n, code, got)
				}
				walked = append(walked, ids(got, tt.key)...)
				if _, ok := got["counts"]; ok != (tt.counts && n == 0) {
					t.Errorf("page %d has counts: %v, want them on the first page of a list alone", n, ok)
				}
				if _, ok := got["conversations"]; ok != (n == 0 && strings.HasPrefix(tt.path, base+"/users")) {
					t.Errorf("page %d has the sum of the conversations: %v", n, ok)
				}
				next, _ := got["next_cursor"].(string)
				if next == "" {
					break
				}
				cursor = "&cursor=" + next
			}
			if !slices.Equal(walked, tt.want) {
				t.Errorf("the walk answered %v, want %v", walked, tt.want)
			}
			if asked, _ := rig.fake.took(tt.read); asked != tt.second {
				t.Errorf("the last page asked %q, want %q", asked, tt.second)
			}
		})
	}
}

// TestConversationsStaleCursor pins that a cursor continues only the list it
// was made for: another filter, search, order, sort, route or conversation
// is refused, and another limit is not.
func TestConversationsStaleCursor(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	const base = "/v1/admin/conversations"
	cursor := func(path string) string {
		_, got := rig.get(t, rig.admin, path)
		next, _ := got["next_cursor"].(string)
		if next == "" {
			t.Fatalf("GET %s answered no cursor", path)
		}
		return "&cursor=" + next
	}
	list, users := cursor(base+"?limit=1&kind=agent"), cursor(base+"/users?limit=1&sort=denied")
	search, turns := cursor(base+"?limit=1&q=cache"), cursor(base+"/ses-1/turns?limit=1")
	tests := []struct {
		path string
		want int
	}{
		{base + "?limit=1&kind=agent" + list, 200},
		{base + "?limit=9&kind=agent" + list, 200},
		{base + "?limit=1&kind=agent&order=desc" + list, 200},
		{base + "?limit=1" + list, 400},
		{base + "?limit=1&kind=person" + list, 400},
		{base + "?limit=1&kind=agent&had=live" + list, 400},
		{base + "?limit=1&kind=agent&since=2026-12-07T09:00:00Z" + list, 400},
		{base + "?limit=1&kind=agent&order=asc" + list, 400},
		{base + "?limit=1&kind=agent&q=cache" + list, 400},
		{base + "/users?limit=1&kind=agent" + list, 400},
		{base + "?limit=1&q=cache" + search, 200},
		{base + "?limit=1&q=caches" + search, 400},
		{base + "?limit=1&hash=sha256:" + textSum + search, 400},
		{base + "/users?limit=1&sort=denied" + users, 200},
		{base + "/users?limit=1&sort=denied&order=asc" + users, 400},
		{base + "/users?limit=1&sort=approvals" + users, 400},
		{base + "/users?limit=1" + users, 400},
		{base + "/users?limit=1&sort=denied&name=a" + users, 400},
		{base + "/ses-2/turns?limit=1" + turns, 200},
		{base + "/ses-1/turns?limit=1" + search, 400},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			code, got := rig.get(t, rig.admin, tt.path)
			if code != tt.want || (code == 400 && got["error"] != "invalid or stale cursor: re-fetch from the start") {
				t.Errorf("answered %d %v, want %d", code, got["error"], tt.want)
			}
		})
	}
}

// TestConversationGet pins the read of one conversation: by its own id and
// by that of any session of it, and the 404 of an id that names none, which
// the literal routes beside it do not answer.
func TestConversationGet(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	for _, id := range []string{"ses-1", "ses-2"} {
		code, got := rig.get(t, rig.admin, "/v1/admin/conversations/"+id)
		if code != http.StatusOK || got["id"] != "ses-1" || len(got["sessions"].([]any)) != 2 || got["sponsor"] != "carol" {
			t.Errorf("GET %s answered %d %v, want the conversation ses-1 with its two sessions", id, code, got)
		}
	}
	const gone = "No recorded conversation has this id. Its text may be older than the retention, or recording was off."
	for _, path := range []string{"/v1/admin/conversations/ses-9", "/v1/admin/conversations/ses-9/turns", "/v1/admin/conversations/users/turns"} {
		if code, got := rig.get(t, rig.admin, path); code != http.StatusNotFound || got["error"] != gone {
			t.Errorf("GET %s answered %d %v, want 404 %q", path, code, got["error"], gone)
		}
	}
}

// TestConversationsEmptyAnswers pins the shape of an answer without rows:
// the list is there and empty, the counts are 0 and nothing is indexing.
func TestConversationsEmptyAnswers(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	rig.fake.set(func() {
		rig.fake.rows, rig.fake.hits, rig.fake.users, rig.fake.groups, rig.fake.values = nil, nil, nil, nil, nil
		rig.fake.counts, rig.fake.recorded = store.HadCounts{}, false
	})
	const counts = `"counts":{"all":0,"live":0,"denied":0,"approval":0}`
	for path, want := range map[string]string{
		"/v1/admin/conversations":                    `{"items":[],"next_cursor":"",` + counts + `}`,
		"/v1/admin/conversations?q=x":                `{"items":[],"next_cursor":""}`,
		"/v1/admin/conversations/users":              `{"items":[],"next_cursor":"",` + counts + `,"conversations":709}`,
		"/v1/admin/conversations/groups?by=swarm":    `{"items":[],"total":9}`,
		"/v1/admin/conversations/values?field=swarm": `{"items":[],"total":643}`,
	} {
		code, body, _ := adminBytes(t, http.MethodGet, rig.base+path, rig.admin, "", nil)
		if got := strings.TrimSpace(string(body)); code != http.StatusOK || got != want {
			t.Errorf("GET %s answered %d %s, want 200 %s", path, code, got, want)
		}
	}
}

// TestConversationsStoreError pins the 500 of every route when the store
// does not answer: one sentence that names what failed and the request id.
func TestConversationsStoreError(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	rig.fake.set(func() { rig.fake.err = fmt.Errorf("disk full") })
	for _, tt := range recordedAnswers {
		code, got := rig.get(t, rig.admin, tt.path)
		want := fmt.Sprintf(conversationsNotReadMsg, got[correlationKey])
		if code != http.StatusInternalServerError || got["error"] != want || got[correlationKey] == nil {
			t.Errorf("GET %s answered %d %v, want 500 %q", tt.path, code, got, want)
		}
	}
	if code, _ := rig.get(t, rig.admin, "/v1/admin/audit?conversation=ses-1"); code != http.StatusInternalServerError {
		t.Errorf("the audit list answered %d, want 500", code)
	}
}

// TestConversationsRefusedValue pins the 400 of every route when the database
// refuses a value of the request, because the same request fails again.
func TestConversationsRefusedValue(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	rig.fake.set(func() { rig.fake.err = fmt.Errorf("%w: SQLSTATE 22021", store.ErrInvalidData) })
	const want = "the recorded conversations were not read: the database refused a value in the request, such as text that holds a NUL character or is not valid UTF-8. " +
		"Send the request again without that value."
	for _, tt := range recordedAnswers {
		if code, got := rig.get(t, rig.admin, tt.path); code != http.StatusBadRequest || got["error"] != want {
			t.Errorf("GET %s answered %d %v, want 400 %q", tt.path, code, got, want)
		}
	}
}

// TestConversationTurnsPage pins a page of turns: the time of the first turn
// after it, the flag of a body that is gone, and that the text of bodies in
// the body store ends a page at the same bound as inline text does.
func TestConversationTurnsPage(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	code, got := rig.get(t, rig.admin, "/v1/admin/conversations/ses-1/turns?limit=2")
	if code != http.StatusOK || got["until"] != stamp(recordedAt.Add(2*time.Minute)) {
		t.Errorf("answered %d with until %v, want the time of turn-3", code, got["until"])
	}
	items := got["items"].([]any)
	if one, two := items[0].(map[string]any), items[1].(map[string]any); one["body_missing"] != nil || one["answer_at"] != 7.0 || two["body_missing"] != true {
		t.Errorf("items = %v, want the answer at 7 and the second body missing", items)
	}
	if _, last := rig.get(t, rig.admin, "/v1/admin/conversations/ses-1/turns"); last["until"] != nil || last["next_cursor"] != "" {
		t.Errorf("the last page has until %v and next_cursor %v, want none", last["until"], last["next_cursor"])
	}

	mem := bodystore.NewMemory()
	body := strings.Repeat("x", 64<<10)
	if err := mem.Put(context.Background(), "sha256:big", []byte(body)); err != nil {
		t.Fatal(err)
	}
	// 8 MiB is 128 bodies of 64 KiB.
	turns := make([]store.ConversationTurn, 150)
	for i := range turns {
		turns[i] = store.ConversationTurn{ID: fmt.Sprintf("t-%03d", i), SessionID: "ses-1", Kind: "reply", ContentHash: "sha256:big", BodyExternal: true,
			At: recordedAt.Add(time.Duration(i) * time.Second)}
	}
	rig.fake.set(func() { rig.app.bodyStore = mem; rig.fake.turns = turns })
	code, got = rig.get(t, rig.admin, "/v1/admin/conversations/ses-1/turns?limit=200")
	walked := ids(got, "id")
	if code != http.StatusOK || len(walked) != 128 || got["until"] != stamp(turns[128].At) {
		t.Fatalf("answered %d with %d turns until %v, want 128 until %s", code, len(walked), got["until"], stamp(turns[128].At))
	}
	_, got = rig.get(t, rig.admin, "/v1/admin/conversations/ses-1/turns?limit=200&cursor="+got["next_cursor"].(string))
	walked = append(walked, ids(got, "id")...)
	if len(walked) != 150 || walked[128] != "t-128" || got["until"] != nil {
		t.Errorf("the second page ends the walk at %d turns with until %v, want 150 and none", len(walked), got["until"])
	}
}

// TestAuditConversationRows pins that the records of a conversation's calls
// come out as every other row of the audit list does: with the resolved
// username, the header of a page that ended at its byte bound, and the 500
// of a record whose stored type was changed.
func TestAuditConversationRows(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	root, err := rig.app.store.Users().GetByUsername(t.Context(), "root")
	if err != nil {
		t.Fatal(err)
	}
	mcp := "straza.audit.mcp"
	ce := func(pad int) string {
		return `{"type":"` + mcp + `","data":{"session":"ses-2","user":"` + root.ID + `","effect":"allow","command":"` + strings.Repeat("x", pad) + `"}}`
	}
	read := func() (int, []auditListRow, string) {
		t.Helper()
		code, body, header := adminBytes(t, http.MethodGet, rig.base+"/v1/admin/audit?conversation=ses-1", rig.admin, "", nil)
		var rows []auditListRow
		if code == http.StatusOK {
			if err := json.Unmarshal(body, &rows); err != nil {
				t.Fatal(err)
			}
		}
		return code, rows, header.Get("X-Straza-Page-Cut")
	}
	made := time.Date(2026, 12, 7, 9, 0, 0, 500_000, time.UTC)
	rig.fake.set(func() {
		rig.fake.records = []store.AuditRecord{{Seq: 7, CE: ce(1), CEType: &mcp, CallAt: made}, {Seq: 9, CE: ce(2), CEType: &mcp}}
	})
	if code, rows, cut := read(); code != http.StatusOK || len(rows) != 2 || rows[0].Seq != 7 || rows[1].Seq != 9 || rows[0].Username != "root" || cut != "" {
		t.Errorf("answered %d %+v with the cut header %q, want the records 7 and 9 of root and no header", code, rows, cut)
	}
	if _, body, _ := adminBytes(t, http.MethodGet, rig.base+"/v1/admin/audit?conversation=ses-1", rig.admin, "", nil); strings.Count(string(body), `"at":"2026-12-07T09:00:00.0005Z"`) != 1 || strings.Count(string(body), `"at":`) != 1 {
		t.Errorf("answered %s, want the time of the call beside record 7 alone", body)
	}
	rig.fake.set(func() { rig.fake.records = []store.AuditRecord{{Seq: 7, CE: ce(store.AuditPageBytes), CEType: &mcp}} })
	if code, rows, cut := read(); code != http.StatusOK || len(rows) != 1 || cut != "true" {
		t.Errorf("a full page answered %d with %d rows and the cut header %q, want 200, 1 and true", code, len(rows), cut)
	}
	tool := "straza.audit.tool"
	rig.fake.set(func() { rig.fake.records = []store.AuditRecord{{Seq: 7, CE: ce(1), CEType: &tool}} })
	if code, _, _ := read(); code != http.StatusInternalServerError {
		t.Errorf("a record whose stored type was changed answered %d, want 500", code)
	}
	rig.fake.set(func() { rig.fake.records = nil })
	if _, body, _ := adminBytes(t, http.MethodGet, rig.base+"/v1/admin/audit?conversation=ses-9", rig.admin, "", nil); strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("an id that no conversation has answered %s, want []", body)
	}
}

// TestConversationSearchGoesOn pins that a page of a search that found
// nothing yet is not its end: it holds no row and still names the cursor
// that goes on, and the walk along the cursors reaches every hit.
func TestConversationSearchGoesOn(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	rig.fake.set(func() { rig.fake.early = 2 })
	const path = "/v1/admin/conversations?q=cache"
	cursor := ""
	for page, want := range [][]string{{}, {}, {"ses-1", "ses-3"}} {
		code, got := rig.get(t, rig.admin, path+cursor)
		if code != http.StatusOK || !slices.Equal(ids(got, "id"), want) {
			t.Fatalf("page %d answered %d %v, want the conversations %v", page, code, got, want)
		}
		next, _ := got["next_cursor"].(string)
		if (next == "") != (page == 2) {
			t.Fatalf("page %d has the cursor %q, want one on every page but the last", page, next)
		}
		cursor = "&cursor=" + next
	}
}

// TestConversationUsersReadTogether pins that the first page of the users
// list reads the users and the counts at the same time, that an error of
// either is the answer and ends the other read, and that a later page reads
// no counts.
func TestConversationUsersReadTogether(t *testing.T) {
	t.Parallel()
	refused := errors.New("disk full")
	// meet waits until the other read runs too.
	meet := func(mine, other chan struct{}) func(context.Context) error {
		return func(ctx context.Context) error {
			close(mine)
			select {
			case <-other:
				return nil
			case <-time.After(10 * time.Second):
				return errors.New("the other read did not start")
			}
		}
	}
	fails := func(context.Context) error { return refused }
	// ended waits until the read is ended from outside.
	ended := func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
			return errors.New("the read was not ended")
		}
	}
	one, two := make(chan struct{}), make(chan struct{})
	tests := []struct {
		name          string
		users, counts func(context.Context) error
		after         string // the id of the cursor's row
		want          error
	}{
		{"both at the same time", meet(one, two), meet(two, one), "", nil},
		{"the users are refused", fails, ended, "", refused},
		{"the counts are refused", ended, fails, "", refused},
		{"a later page reads no counts", nil, fails, "u-altair", nil},
		{"a later page is refused", fails, nil, "u-altair", refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeRecorded{onUsers: tt.users, onUserCounts: tt.counts, counts: store.HadCounts{All: 2},
				users: []store.ConversationUser{{UserID: "u-altair"}, {UserID: "u-otto"}}}
			rows, counts, err := (&App{store: f}).conversationUsers(t.Context(), store.ConversationFilter{}, store.Sort{Key: "last"}, store.UserCursor{ID: tt.after}, 9)
			if !errors.Is(err, tt.want) {
				t.Fatalf("answered the error %v, want %v", err, tt.want)
			}
			if tt.want != nil {
				return
			}
			if first := tt.after == ""; first != (counts != nil) || len(rows) == 0 || first && (counts.had.All != 2 || counts.conversations != 709) {
				t.Errorf("answered %d rows and the counts %+v", len(rows), counts)
			}
		})
	}
}
