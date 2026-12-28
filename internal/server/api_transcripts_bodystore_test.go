package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/bodystore"
	"github.com/strazahq/straza/internal/store"
)

// TestTranscriptBodyResolution pins the body-store read contract: the
// transcripts API
// serves identical JSON wherever bodies live, and a missing external body is
// a loud body_missing flag, never silent empty content.
func TestTranscriptBodyResolution(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)

	mem := bodystore.NewMemory()
	app.bodyStore = mem
	ctx := t.Context()

	if err := mem.Put(ctx, "sha256:ext-1", []byte("externalized prompt body")); err != nil {
		t.Fatal(err)
	}
	turns := []store.ConversationTurn{
		{CEID: "bt-1", SessionID: "bs-1", UserID: "u1", Kind: "prompt",
			ContentHash: "sha256:ext-1", BodyExternal: true, At: time.Now().UTC()},
		{CEID: "bt-2", SessionID: "bs-1", UserID: "u1", Kind: "reply",
			Content: "inline reply", ContentHash: "sha256:inl", At: time.Now().UTC().Add(time.Second)},
		{CEID: "bt-3", SessionID: "bs-1", UserID: "u1", Kind: "prompt",
			ContentHash: "sha256:gone", BodyExternal: true, At: time.Now().UTC().Add(2 * time.Second)},
	}
	if _, err := app.store.Conversations().InsertBatch(ctx, turns); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/v1/admin/sessions/bs-1/transcript", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("transcript = %d", resp.StatusCode)
	}
	var out struct {
		Turns []struct {
			Content     string `json:"content"`
			BodyMissing bool   `json:"body_missing"`
		} `json:"turns"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Turns) != 3 {
		t.Fatalf("turns = %d, want 3", len(out.Turns))
	}
	if out.Turns[0].Content != "externalized prompt body" || out.Turns[0].BodyMissing {
		t.Fatalf("external turn = %+v, want resolved body", out.Turns[0])
	}
	if out.Turns[1].Content != "inline reply" || out.Turns[1].BodyMissing {
		t.Fatalf("inline turn = %+v", out.Turns[1])
	}
	if !out.Turns[2].BodyMissing || out.Turns[2].Content != "" {
		t.Fatalf("gone-body turn = %+v, want loud body_missing", out.Turns[2])
	}
}

// countingBodies counts the bodies that a read takes from the store.
type countingBodies struct {
	bodystore.Store
	reads atomic.Int64
}

func (c *countingBodies) Get(ctx context.Context, name string) ([]byte, error) {
	c.reads.Add(1)
	return c.Store.Get(ctx, name)
}

// TestTranscriptSaysThereAreMoreTurns pins the end of a session's transcript:
// at its bound the answer holds every turn and says nothing more, as a client
// that knows no such field expects, and one turn past it the answer holds the
// first turns, reads no body of the one it leaves out and says more.
func TestTranscriptSaysThereAreMoreTurns(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	bodies := &countingBodies{Store: bodystore.NewMemory()}
	app.bodyStore = bodies
	begin := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		stored, answered int
		more             bool
	}{{0, 0, false}, {1, 1, false}, {999, 999, false}, {1000, 1000, false}, {1001, 1000, true}, {1200, 1000, true}} {
		t.Run(strconv.Itoa(tc.stored), func(t *testing.T) {
			session := "many-" + strconv.Itoa(tc.stored)
			turns := make([]store.ConversationTurn, tc.stored)
			for i := range turns {
				turns[i] = store.ConversationTurn{CEID: session + "-" + strconv.Itoa(i), SessionID: session, UserID: user.ID, Kind: "prompt",
					Mode: "verbatim", Content: "turn " + strconv.Itoa(i), ContentHash: "sha256:x", At: begin.Add(time.Duration(i) * time.Second)}
				if i >= 1000 {
					turns[i].Content, turns[i].BodyExternal = "", true
				}
			}
			if _, err := app.store.Conversations().InsertBatch(t.Context(), turns); err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			if code := adminReq(t, http.MethodGet, base+"/v1/admin/sessions/"+session+"/transcript", adminTok, nil, &out); code != http.StatusOK {
				t.Fatalf("transcript = %d", code)
			}
			got, _ := out["turns"].([]any)
			if len(got) != tc.answered {
				t.Fatalf("the answer holds %d turns, want %d", len(got), tc.answered)
			}
			if more, sent := out["more"]; sent != tc.more || sent && more != true {
				t.Errorf("more = %v, sent %v, want sent %v", more, sent, tc.more)
			}
			if tc.answered > 0 {
				if last := got[tc.answered-1].(map[string]any); last["content"] != "turn "+strconv.Itoa(tc.answered-1) {
					t.Errorf("the last turn is %v", last["content"])
				}
			}
			if n := bodies.reads.Load(); n != 0 {
				t.Errorf("the read took %d bodies of turns it leaves out", n)
			}
		})
	}
}
