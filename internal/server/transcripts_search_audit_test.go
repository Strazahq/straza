package server

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// searchRecord is the record of root's search on route that found rows rows
// and the text of nobody, limited to user when that is not empty.
func (rig *readRig) searchRecord(route string, rows int, user, username string) string {
	data := map[string]any{"action": "transcripts.list", "route": "GET " + route, "rows": rows, "searched": true, "users": []string{}, "usernames": []string{}}
	if user != "" {
		data["user"] = user
	}
	if username != "" {
		data["username"] = username
	}
	return readRecord(data, map[string]any{"actor": "root", "actorId": rig.root.ID, "actorVia": "login"})
}

// TestTranscriptSearchWithoutAHit pins that a search for a text or a hash
// is recorded whatever it finds, with no people in it and with the person it
// was limited to, and that the record stands for ten minutes as every other.
func TestTranscriptSearchWithoutAHit(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	rig.fake.set(func() { rig.fake.hits = nil })
	const search, conversations = "/v1/admin/transcripts/search", "/v1/admin/conversations"
	absent := "q=nobody-said-this"
	for _, row := range []struct{ name, path, want string }{
		{"a text nobody said", search + "?" + absent, rig.searchRecord(search, 0, "", "")},
		{"a hash of no turn", search + "?hash=" + sumOf("nothing"), rig.searchRecord(search, 0, "", "")},
		{"a hit that has lost its text", search + "?hash=" + sumOf("gone"), rig.searchRecord(search, 1, "", "")},
		{"one person's turns, by the name", search + "?user=lin&" + absent, rig.searchRecord(search, 0, rig.lin.ID, "lin")},
		{"one person's turns, by the id", search + "?user=" + rig.lin.ID + "&" + absent, rig.searchRecord(search, 0, rig.lin.ID, "lin")},
		{"the turns of a user nobody has", search + "?user=mystery&" + absent, rig.searchRecord(search, 0, "mystery", "")},
		{"the turns of a user with a long id", search + "?user=" + strings.Repeat("m", 300) + "&" + absent, rig.searchRecord(search, 0, strings.Repeat("m", 256)+"... (300 bytes)", "")},
		{"the conversations, for a text", conversations + "?" + absent, rig.searchRecord(conversations, 0, "", "")},
		{"the conversations, for a hash", conversations + "?hash=" + sumOf("nothing"), rig.searchRecord(conversations, 0, "", "")},
		{"the conversations of one person", conversations + "?user=lin&" + absent, rig.searchRecord(conversations, 0, rig.lin.ID, "lin")},
	} {
		wantRecords(t, row.name, recordsDuring(t, rig.app, func() {
			for range 3 {
				rig.getRows(t, row.path)
			}
		}), row.want)
	}

	rig.fake.set(func() { rig.fake.early = 1 })
	wantRecords(t, "a search whose first page found nothing yet", recordsDuring(t, rig.app, func() { rig.getRows(t, conversations+"?q=slow") }),
		rig.searchRecord(conversations, 0, "", ""))

	// The words are recorded in between, and then the search names lin.
	say := func(id, text string) {
		t.Helper()
		if _, err := rig.app.store.Conversations().InsertBatch(t.Context(), []store.ConversationTurn{{CEID: id, SessionID: "rec-later", UserID: rig.lin.ID,
			Kind: "prompt", Mode: "verbatim", Content: text, ContentHash: sumOf(text), At: time.Now().UTC()}}); err != nil {
			t.Fatal(err)
		}
	}
	const later = search + "?q=said-later"
	read := func() { rig.getRows(t, later) }
	wantRecords(t, "a search before the words are said", recordsDuring(t, rig.app, read), rig.searchRecord(search, 0, "", ""))
	say("later-1", "It is said-later now.")
	hit := map[string]any{"action": "transcripts.list", "route": "GET " + search, "rows": 1, "searched": true, "users": []string{rig.lin.ID}, "usernames": []string{"lin"}}
	wantRecords(t, "the same search once the words are said", recordsDuring(t, rig.app, func() { read(); read() }),
		readRecord(hit, map[string]any{"actor": "root", "actorId": rig.root.ID, "actorVia": "login"}))
	rig.pass(10 * time.Minute)
	wantRecords(t, "the same search ten minutes later", recordsDuring(t, rig.app, read),
		readRecord(hit, map[string]any{"actor": "root", "actorId": rig.root.ID, "actorVia": "login"}))
}

// TestTranscriptSearchThatLostItsHit pins that the record of a search that
// found somebody stands for the same search that finds nobody any more.
func TestTranscriptSearchThatLostItsHit(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	const path = "/v1/admin/conversations?q=cache"
	if got := recordsDuring(t, rig.app, func() { rig.getRows(t, path) }); len(got) != 1 || !strings.Contains(got[0], "u-altair") {
		t.Fatalf("the search with a hit wrote %v, want one record of altair", got)
	}
	rig.fake.set(func() { rig.fake.hits = nil })
	wantRecords(t, "the search once its hit is gone", recordsDuring(t, rig.app, func() { rig.getRows(t, path) }))
}

// TestTranscriptSearchCannotBeGuessed pins that a database which takes no
// writes answers a search with a hit and one without the same, so nobody
// reads a text letter by letter from the two answers.
func TestTranscriptSearchCannotBeGuessed(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	rig.refuseRecords(true)
	for _, base := range []string{"/v1/admin/transcripts/search?user=lin&q=", "/v1/admin/transcripts/search?q=", "/v1/admin/conversations?q="} {
		answers := map[string]bool{}
		for _, letter := range "abcdefghijklmnopqrstuvwxyz-. " {
			rig.fake.set(func() {
				rig.fake.hits = nil
				if letter == 'n' {
					rig.fake.hits = []store.ConversationHit{{Conversation: fullConversation("ses-1", 30), Turn: store.ConversationTurn{ID: "turn-1", SessionID: "ses-1", Content: "The value is not"}}}
				}
			})
			code, body, _ := adminBytes(t, http.MethodGet, rig.base+base+url.QueryEscape("value is "+string(letter)), rig.admin, "", nil)
			wantRefusedRead(t, "a guess at "+base, code, body)
			var out map[string]any
			_ = json.Unmarshal(body, &out)
			delete(out, "correlation_id")
			answers[string(mustJSON(out))] = true
		}
		if len(answers) != 1 {
			t.Errorf("the guesses at %s got %d different answers: %v", base, len(answers), slices.Collect(maps.Keys(answers)))
		}
	}
}

// TestAuditUserFilterFindsALister pins that the user filter of the audit
// log finds the list that handed out a person's text without their name in
// the request, by the username that the console's filter sends and by the
// id, on both databases, and that a person who is on no list has none.
func TestAuditUserFilterFindsALister(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, rig *readRig) {
		mkHuman(t, rig.app, "vera")
		found := func(query string) []string {
			var records []struct {
				CE string `json:"ce"`
			}
			if err := json.Unmarshal(rig.getRows(t, "/v1/admin/audit?limit=1000&"+query), &records); err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range records {
				for _, action := range []string{"transcripts.read", "transcripts.list"} {
					if strings.Contains(r.CE, `"action":"`+action+`"`) {
						out = append(out, action)
					}
				}
			}
			return out
		}
		rig.getRows(t, "/v1/admin/transcripts/search?limit=1000")
		rig.getRows(t, "/v1/admin/sessions/rec-1/transcript")
		want := []string{"transcripts.list", "transcripts.read"}
		for deadline := time.Now().Add(20 * time.Second); len(found("q=transcripts.")) < 2 && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
		for query, want := range map[string][]string{"q=transcripts.": want, "user=lin": want, "user=" + rig.lin.ID: want, "user=vera": nil, "user=root": want} {
			if got := found(query); !slices.Equal(got, want) {
				t.Errorf("the audit log with %s holds %v, want %v", query, got, want)
			}
		}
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
