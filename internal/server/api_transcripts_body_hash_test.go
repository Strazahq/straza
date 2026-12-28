package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/bodystore"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// originalHash is the contentHash a client sends for the original text.
func originalHash(original string) string {
	sum := sha256.Sum256([]byte(original))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// storedTurn is one recorded turn as a client uploads it, and the text and
// the place of the answer that every read must answer for it.
type storedTurn struct {
	id, mode, content string
	answerAt          int
	want              string
	wantAt            any // nil leaves answer_at out
}

// TestTranscriptBodiesOfOneOriginal pins that turns whose original text is
// the same keep their own stored text in the body store: whichever turn
// lands last, and whether they arrive in one upload or in two, a masked turn
// never reads with the secret in the clear and a word for word turn never
// reads masked, and a cut that kept the answer never reads as the one that
// did not. The session transcript, the search by hash and the recent list
// all answer it.
func TestTranscriptBodiesOfOneOriginal(t *testing.T) {
	t.Parallel()
	const plain, masked = "use the made-up key word-for-word-key now", "use the made-up key [REDACTED credential] now"
	const limit = spine.ConversationMaxContent
	notes, answer := strings.Repeat("n", limit), "The build is green."
	redact := storedTurn{id: "redact", mode: "redact", content: masked, want: masked}
	verbatim := storedTurn{id: "verbatim", mode: "verbatim", content: plain, want: plain}
	split := storedTurn{id: "split", mode: "verbatim", content: notes + answer, answerAt: len(notes),
		want: notes[len(answer):] + answer, wantAt: float64(limit - len(answer))}
	unsplit := storedTurn{id: "unsplit", mode: "verbatim", content: notes + answer, want: notes}
	forged := storedTurn{id: "forged", mode: "verbatim", content: "another text under a hash the client chose", want: "another text under a hash the client chose"}
	again := verbatim
	again.id = "verbatim-again"

	cases := []struct {
		name     string
		original string
		turns    []storedTurn
		objects  int
	}{
		{"masked, then word for word", plain, []storedTurn{redact, verbatim}, 2},
		{"word for word, then masked", plain, []storedTurn{verbatim, redact}, 2},
		{"cut at the answer, then at the head", notes + answer, []storedTurn{split, unsplit}, 2},
		{"cut at the head, then at the answer", notes + answer, []storedTurn{unsplit, split}, 2},
		{"another text under the same client hash", plain, []storedTurn{verbatim, forged}, 2},
		{"the same stored bytes twice share an object", plain, []storedTurn{verbatim, again}, 1},
	}
	for _, uploads := range []string{"one upload", "two uploads"} {
		for _, tc := range cases {
			t.Run(tc.name+", in "+uploads, func(t *testing.T) {
				t.Parallel()
				mem := bodystore.NewMemory()
				app, base := testAppPreRun(t, []func(*App){func(a *App) {
					a.bodyStore = mem
					a.turnsCons = spine.NewConversationConsumer(a.store, a.bus, a.log, mem)
				}})
				user := seedIdentity(t, app)
				token, session := checkinToken(t, app, base)
				at := time.Now().UTC().Add(-time.Minute)
				var events []any
				for i, tn := range tc.turns {
					data := map[string]any{"content": tn.content, "mode": tn.mode, "contentHash": originalHash(tc.original)}
					if tn.answerAt != 0 {
						data["answerAt"] = tn.answerAt
					}
					events = append(events, map[string]any{"specversion": "1.0", "id": tn.id, "type": "straza.audit.reply", "source": "straza",
						"time": at.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano), "data": data})
				}
				landed := func(n int) {
					t.Helper()
					for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(30 * time.Millisecond) {
						turns, err := app.store.Conversations().ListBySession(t.Context(), session, 0)
						if err != nil {
							t.Fatal(err)
						}
						if len(turns) == n {
							return
						}
						if time.Now().After(deadline) {
							t.Fatalf("%d turns landed, want %d", len(turns), n)
						}
					}
				}
				upload := func(events []any) {
					t.Helper()
					if code, resp := postJSONAuth(t, base+"/v1/audit/batch", token, map[string]any{"events": events}); code != http.StatusOK || resp["accepted"] != float64(len(events)) {
						t.Fatalf("batch = %d %v, want 200 with %d records accepted", code, resp, len(events))
					}
				}
				if uploads == "one upload" {
					upload(events)
				} else {
					for i := range events {
						upload(events[i : i+1])
						landed(i + 1)
					}
				}
				landed(len(events))
				if mem.Len() != tc.objects {
					t.Errorf("the body store holds %d objects, want %d", mem.Len(), tc.objects)
				}

				grantAdmin(t, app, user.ID)
				adminTok, _ := checkinToken(t, app, base)
				reads := transcriptReads(t, base, adminTok, session, "none")
				reads["the search"] = nil
				var hits []map[string]any
				if code := adminReq(t, http.MethodGet, base+"/v1/admin/transcripts/search?hash="+originalHash(tc.original), adminTok, nil, &hits); code != http.StatusOK {
					t.Fatalf("search by hash = %d", code)
				}
				reads["the search"] = hits
				for read, rows := range reads {
					if len(rows) != len(tc.turns) {
						t.Fatalf("%s answers %d turns, want %d", read, len(rows), len(tc.turns))
					}
					for i, tn := range tc.turns {
						row := rows[i]
						if read != "the transcript" { // the other two answer the newest first
							row = rows[len(rows)-1-i]
						}
						if row["mode"] != tn.mode || row["content"] != tn.want || row["body_missing"] != nil {
							t.Errorf("%s answers %s as mode %v, %.60q (missing %v), want mode %s, %.60q", read, tn.id, row["mode"], row["content"], row["body_missing"], tn.mode, tn.want)
						}
						wantField(t, read, row, "answer_at", tn.wantAt)
						wantField(t, read, row, "content_hash", originalHash(tc.original))
					}
				}
			})
		}
	}
}

// TestTranscriptBodyNames pins which object a row reads. A row of an older
// strazad names none and reads the object under its content_hash, which a
// new turn of the same original text never writes to. A row that names its
// body reads that object alone, so when it is gone the turn says so and never
// answers the text of another turn under the same content_hash.
func TestTranscriptBodyNames(t *testing.T) {
	t.Parallel()
	const plain, masked = "use the made-up key word-for-word-key now", "use the made-up key [REDACTED credential] now"
	mem := bodystore.NewMemory()
	app, base := testAppPreRun(t, []func(*App){func(a *App) {
		a.bodyStore = mem
		a.turnsCons = spine.NewConversationConsumer(a.store, a.bus, a.log, mem)
	}})
	user := seedIdentity(t, app)
	token, session := checkinToken(t, app, base)
	hash := originalHash(plain)
	if err := mem.Put(t.Context(), hash, []byte(masked)); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	if _, err := app.store.Conversations().InsertBatch(t.Context(), []store.ConversationTurn{
		{CEID: "old-masked", SessionID: session, UserID: user.ID, Kind: "reply", Mode: "redact", ContentHash: hash, BodyExternal: true, At: at},
		{CEID: "lost", SessionID: session, UserID: user.ID, Kind: "reply", Mode: "redact", ContentHash: hash, BodyExternal: true,
			BodyHash: originalHash("a body the store lost"), AnswerAt: 4, At: at.Add(time.Second)},
	}); err != nil {
		t.Fatal(err)
	}
	if code, resp := postJSONAuth(t, base+"/v1/audit/batch", token, map[string]any{"events": []any{map[string]any{
		"specversion": "1.0", "id": "new-plain", "type": "straza.audit.reply", "source": "straza", "time": at.Add(2 * time.Second).Format(time.RFC3339Nano),
		"data": map[string]any{"content": plain, "mode": "verbatim", "contentHash": hash}}}}); code != http.StatusOK || resp["accepted"] != float64(1) {
		t.Fatalf("batch = %d %v, want 200 with the record accepted", code, resp)
	}
	var landed []store.ConversationTurn
	for deadline := time.Now().Add(15 * time.Second); len(landed) != 3; time.Sleep(30 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d turns landed, want 3", len(landed))
		}
		var err error
		if landed, err = app.store.Conversations().ListBySession(t.Context(), session, 0); err != nil {
			t.Fatal(err)
		}
	}
	if old, err := mem.Get(t.Context(), hash); err != nil || string(old) != masked {
		t.Errorf("the older object holds %q, %v; want it as it was", old, err)
	}
	if got := landed[2]; got.BodyHash != originalHash(plain) || got.ContentHash != hash || got.Content != "" {
		t.Errorf("the new row = %+v, want its body hash, its content hash and no text", got)
	}

	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	reads := transcriptReads(t, base, adminTok, session, "none")
	var hits []map[string]any
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/transcripts/search?hash="+hash, adminTok, nil, &hits); code != http.StatusOK {
		t.Fatalf("search by hash = %d", code)
	}
	reads["the search"] = hits
	want := []struct {
		content string
		missing any
	}{{masked, nil}, {"", true}, {plain, nil}}
	for read, rows := range reads {
		if len(rows) != len(want) {
			t.Fatalf("%s answers %d turns, want %d", read, len(rows), len(want))
		}
		for i, w := range want {
			row := rows[i]
			if read != "the transcript" { // the other two answer the newest first
				row = rows[len(rows)-1-i]
			}
			if row["content"] != w.content {
				t.Errorf("%s answers turn %d as %q, want %q", read, i, row["content"], w.content)
			}
			wantField(t, read, row, "body_missing", w.missing)
			wantField(t, read, row, "answer_at", nil)
			if _, shown := row["body_hash"]; shown {
				t.Errorf("%s answers body_hash, want it kept inside", read)
			}
		}
	}
}
