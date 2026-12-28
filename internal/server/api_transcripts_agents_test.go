package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/bodystore"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// transcriptReads answers the turns that the three transcript reads give for
// one session whose turns all contain word: the session's transcript, the
// search for word and the recent list.
func transcriptReads(t *testing.T, base, token, session, word string) map[string][]map[string]any {
	t.Helper()
	var transcript struct {
		Turns []map[string]any `json:"turns"`
	}
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/sessions/"+session+"/transcript", token, nil, &transcript); code != http.StatusOK {
		t.Fatalf("transcript = %d", code)
	}
	out := map[string][]map[string]any{"the transcript": transcript.Turns}
	for read, query := range map[string]string{"the search": "?q=" + word, "the recent list": ""} {
		var hits []map[string]any
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/transcripts/search"+query, token, nil, &hits); code != http.StatusOK {
			t.Fatalf("%s = %d", read, code)
		}
		out[read] = hits
	}
	return out
}

// wantField fails the test when row does not answer want under field, where
// a nil want means that the field is left out.
func wantField(t *testing.T, read string, row map[string]any, field string, want any) {
	t.Helper()
	got, present := row[field]
	if present != (want != nil) || got != want {
		t.Errorf("%s answers %s = %v (present %v) on %.60q, want %v", read, field, got, present, row["content"], want)
	}
}

// TestTranscriptTellsSubagentsApart pins the way of a recorded conversation
// from the upload to the three reads: two subagents of one type that ran at
// one time keep their own task and reply by agent_id, a split reply carries
// answer_at, a reply of an older client and one with a bad place land
// without either field, and the audit chain keeps the number and none of the
// text.
func TestTranscriptTellsSubagentsApart(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	token, session := checkinToken(t, app, base)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	const notes, answer = "word: reading both files. ", "word: both are fine."
	long := strings.Repeat("n", spine.ConversationMaxContent)
	turns := []struct {
		id, kind string
		data     map[string]any
		agentID  any
		answerAt any
		content  string
	}{
		{"main-prompt", "prompt", map[string]any{"content": "word: compare them"}, nil, nil, "word: compare them"},
		{"task-a", "prompt", map[string]any{"content": "word: read file a", "agentType": "researcher", "agentId": "agent-a"}, "agent-a", nil, "word: read file a"},
		{"task-b", "prompt", map[string]any{"content": "word: read file b", "agentType": "researcher", "agentId": "agent-b"}, "agent-b", nil, "word: read file b"},
		{"reply-b", "reply", map[string]any{"content": "word: b is fine", "agentType": "researcher", "agentId": "agent-b"}, "agent-b", nil, "word: b is fine"},
		{"reply-a", "reply", map[string]any{"content": "word: a is fine", "agentType": "researcher", "agentId": "agent-a"}, "agent-a", nil, "word: a is fine"},
		{"bad-id", "reply", map[string]any{"content": "word: odd id", "agentType": "researcher", "agentId": strings.Repeat("a", 257)}, nil, nil, "word: odd id"},
		{"split", "reply", map[string]any{"content": notes + answer, "answerAt": len(notes)}, nil, float64(len(notes)), notes + answer},
		{"bad-place", "reply", map[string]any{"content": "word: place as text", "answerAt": "6"}, nil, nil, "word: place as text"},
		{"old-client", "reply", map[string]any{"content": "word: no new field"}, nil, nil, "word: no new field"},
		{"over-the-limit", "reply", map[string]any{"content": "word: " + long + answer, "answerAt": len("word: " + long)}, nil,
			float64(spine.ConversationMaxContent - len(answer)), "word: " + long[:spine.ConversationMaxContent-len("word: ")-len(answer)] + answer},
	}
	events := make([]any, len(turns))
	for i, tn := range turns {
		// Every subagent turn shares one second, as two subagents at once do.
		events[i] = map[string]any{"specversion": "1.0", "id": tn.id, "type": "straza.audit." + tn.kind, "source": "straza",
			"time": at.Format(time.RFC3339Nano), "data": tn.data}
	}
	if code, resp := postJSONAuth(t, base+"/v1/audit/batch", token, map[string]any{"events": events}); code != http.StatusOK || resp["accepted"] != float64(len(turns)) {
		t.Fatalf("batch = %d %v, want 200 with %d records accepted", code, resp, len(turns))
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		landed, err := app.store.Conversations().ListBySession(t.Context(), session, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(landed) == len(turns) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d turns landed, want %d", len(landed), len(turns))
		}
		time.Sleep(50 * time.Millisecond)
	}

	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	for read, rows := range transcriptReads(t, base, adminTok, session, "word:") {
		if len(rows) != len(turns) {
			t.Fatalf("%s answers %d turns, want %d", read, len(rows), len(turns))
		}
		byContent := map[string]map[string]any{}
		for _, row := range rows {
			byContent[row["content"].(string)] = row
		}
		for _, tn := range turns {
			row := byContent[tn.content]
			if row == nil {
				t.Errorf("%s answers no turn with the text of %s", read, tn.id)
				continue
			}
			wantField(t, read, row, "agent_id", tn.agentID)
			wantField(t, read, row, "answer_at", tn.answerAt)
			wantField(t, read, row, "agent_type", tn.data["agentType"])
		}
	}

	// The chain's stored bytes hold the place and never the text.
	chained := 0
	for _, rec := range waitForAudit(t, app, len(turns)) {
		if strings.Contains(rec.CE, "word:") || strings.Contains(rec.CE, long[:64]) {
			t.Fatalf("the chained record %.300s holds recorded text", rec.CE)
		}
		var ce struct {
			ID   string         `json:"id"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(rec.CE), &ce); err != nil {
			t.Fatal(err)
		}
		if ce.ID == "split" {
			chained++
			if ce.Data["answerAt"] != float64(len(notes)) || ce.Data["contentBytes"] != float64(len(notes+answer)) {
				t.Errorf("the chained reply = %v, want answerAt %d and contentBytes %d", ce.Data, len(notes), len(notes+answer))
			}
		}
	}
	if chained != 1 {
		t.Errorf("%d chained records of the split reply, want 1", chained)
	}
}

// TestTranscriptAnswerAtFitsTheBody pins that the place of the answer is
// held against the text a read answers: with a body store the row keeps the
// place and the store the text, so a place that does not fit the body read
// back is left out of all three reads.
func TestTranscriptAnswerAtFitsTheBody(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	mem := bodystore.NewMemory()
	app.bodyStore = mem

	cases := []struct {
		hash, body string // "" stores no body
		at         int
		want       any
	}{
		{"sha256:fits", "Looking. It is green.", 9, float64(9)},
		{"sha256:whole", "It is green.", 0, nil},
		{"sha256:shorter", "Looking", 9, nil},
		{"sha256:ends-there", "Looking. ", 9, nil},
		{"sha256:mid-character", "Looking €.", 9, nil},
		{"sha256:lost", "", 9, nil},
	}
	at := time.Now().UTC()
	var turns []store.ConversationTurn
	for i, tc := range cases {
		if tc.body != "" {
			if err := mem.Put(t.Context(), tc.hash, []byte(tc.body)); err != nil {
				t.Fatal(err)
			}
		}
		turns = append(turns, store.ConversationTurn{CEID: tc.hash, SessionID: "bs-at", UserID: user.ID, Kind: "reply", Mode: "verbatim",
			ContentHash: tc.hash, BodyExternal: true, AnswerAt: tc.at, At: at.Add(time.Duration(i) * time.Second)})
	}
	if _, err := app.store.Conversations().InsertBatch(t.Context(), turns); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.hash, func(t *testing.T) {
			reads := transcriptReads(t, base, adminTok, "bs-at", "none")
			var hits []map[string]any
			if code := adminReq(t, http.MethodGet, base+"/v1/admin/transcripts/search?hash="+tc.hash, adminTok, nil, &hits); code != http.StatusOK || len(hits) != 1 {
				t.Fatalf("search by hash = %d with %d hits, want 1", code, len(hits))
			}
			reads["the search"] = hits
			for read, rows := range reads {
				found := false
				for _, row := range rows {
					if row["content_hash"] != tc.hash {
						continue
					}
					found = true
					if row["content"] != tc.body {
						t.Errorf("%s answers %q, want %q", read, row["content"], tc.body)
					}
					wantField(t, read, row, "answer_at", tc.want)
				}
				if !found {
					t.Errorf("%s does not answer the turn", read)
				}
			}
		})
	}
}
