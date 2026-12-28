package spine

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/store"
)

// turnOf parses one capture record of kind whose data holds data beside a
// session, and fails the test when the record gives no turn.
func turnOf(t *testing.T, kind string, data map[string]any) store.ConversationTurn {
	t.Helper()
	data["session"] = "sess-1"
	ce, err := json.Marshal(map[string]any{"id": "ce-1", "type": "straza.audit." + kind, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	return parsedTurn(t, ce)
}

func parsedTurn(t *testing.T, ce []byte) store.ConversationTurn {
	t.Helper()
	c := &ConversationConsumer{log: slog.New(slog.DiscardHandler)}
	turn, ok := c.parse(ce, time.Now())
	if !ok {
		t.Fatalf("parse dropped the turn of %.200s", ce)
	}
	return turn
}

// TestConversationParseAgentID pins which delegate id of a record the read
// model keeps. A client chooses the value, so one the rules do not allow is
// stored empty, and the turn lands with its text and its type either way.
func TestConversationParseAgentID(t *testing.T) {
	at256 := strings.Repeat("a", 256)
	cases := []struct {
		name string
		sent any // nil sends no agentId
		want string
	}{
		{"none, as an old client sends", nil, ""},
		{"an id", "a4f0c2d1", "a4f0c2d1"},
		{"an id that is not ASCII", "agént-€", "agént-€"},
		{"256 bytes", at256, at256},
		{"257 bytes", at256 + "a", ""},
		{"257 bytes in 256 characters", at256[1:] + "é", ""},
		{"a NUL", "a\x00b", ""},
		{"a line break", "a\nb", ""},
		{"a delete character", "a\x7fb", ""},
		{"a control character above ASCII", "a\u0085b", ""},
		{"a number", 7, ""},
		{"an object", map[string]any{"id": "a"}, ""},
	}
	for _, kind := range []string{"prompt", "reply"} {
		for _, tc := range cases {
			t.Run(kind+", "+tc.name, func(t *testing.T) {
				data := map[string]any{"content": "the text", "agentType": "researcher"}
				if tc.sent != nil {
					data["agentId"] = tc.sent
				}
				turn := turnOf(t, kind, data)
				if turn.AgentID != tc.want {
					t.Errorf("agent id = %.80q, want %.80q", turn.AgentID, tc.want)
				}
				if turn.Content != "the text" || turn.AgentType != "researcher" || turn.Kind != kind {
					t.Errorf("turn = %+v, want its text, type and kind kept", turn)
				}
			})
		}
	}
}

// TestConversationParseAnswerAt pins which place of the answer the read
// model keeps on a text under the limit. A place that is not inside the
// text or splits a character is stored 0, and the turn lands with its text.
func TestConversationParseAnswerAt(t *testing.T) {
	const notes, answer = "Looking é. ", "The build is green."
	const text = notes + answer
	cases := []struct {
		name string
		kind string
		sent any // nil sends no answerAt
		want int
	}{
		{"none, as an old client sends", "reply", nil, 0},
		{"where the answer begins", "reply", len(notes), len(notes)},
		{"the last byte", "reply", len(text) - 1, len(text) - 1},
		{"0", "reply", 0, 0},
		{"negative", "reply", -1, 0},
		{"at the length", "reply", len(text), 0},
		{"past the length", "reply", len(text) + 1, 0},
		{"in the middle of a character", "reply", strings.Index(text, "é") + 1, 0},
		{"a string", "reply", "12", 0},
		{"a fraction", "reply", 12.5, 0},
		{"a number no integer holds", "reply", json.Number("99999999999999999999"), 0},
		{"a list", "reply", []int{12}, 0},
		{"a prompt has no answer", "prompt", len(notes), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := map[string]any{"content": text}
			if tc.sent != nil {
				data["answerAt"] = tc.sent
			}
			turn := turnOf(t, tc.kind, data)
			if turn.AnswerAt != tc.want {
				t.Errorf("answer at %d, want %d", turn.AnswerAt, tc.want)
			}
			if turn.Content != text || turn.Truncated {
				t.Errorf("content = %q truncated=%v, want the whole text", turn.Content, turn.Truncated)
			}
		})
	}
}

// TestConversationParseCutKeepsTheAnswer pins the server's cut of a text
// over ConversationMaxContent. A split reply keeps its answer and loses the
// end of its notes, an answer that fills the limit alone keeps its first
// part and no place, and a text that is not split keeps its head.
func TestConversationParseCutKeepsTheAnswer(t *testing.T) {
	const limit = ConversationMaxContent
	long := strings.Repeat("n", limit)
	const answer = "The build is green."
	cases := []struct {
		name          string
		notes, answer string
		at            int // -1 sends the length of notes
		wantNotes     string
		wantAnswer    string
		wantAt        int
		wantTruncated bool
	}{
		{"a split text at the limit is not cut", long[len(answer):], answer, -1, long[len(answer):], answer, limit - len(answer), false},
		{"one byte over cuts one byte of the notes", long[len(answer)-1:], answer, -1, long[len(answer):], answer, limit - len(answer), true},
		{"long notes", long + long, answer, -1, long[len(answer):], answer, limit - len(answer), true},
		{"the cut of the notes splits a character", long[len(answer)+1:] + "€", answer, -1, long[len(answer)+1:], answer, limit - len(answer) - 1, true},
		{"the notes keep one byte", "ab", long[1:], -1, "a", long[1:], 1, true},
		{"no whole character of the notes fits", "€", long[1:], -1, "", long[1:], 0, true},
		{"the answer fills the limit", "ab", long, -1, "", long, 0, true},
		{"the answer is over the limit", "ab", long + "tail", -1, "", long, 0, true},
		{"the cut of the answer splits a character", "ab", long[1:] + "€", -1, "", long[1:], 0, true},
		{"a text that is not split", long, "tail", 0, "", long, 0, true},
		{"a place past the end", long, "tail", limit + 4, "", long, 0, true},
		{"a place inside a character", long[1:] + "€", "tail", limit, "", long[1:], 0, true},
	}
	full := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at := tc.at
			if at == -1 {
				at = len(tc.notes)
			}
			turn := turnOf(t, "reply", map[string]any{"content": tc.notes + tc.answer, "answerAt": at, "contentHash": full})
			if turn.AnswerAt != tc.wantAt || turn.Truncated != tc.wantTruncated || turn.ContentHash != full {
				t.Fatalf("answer at %d truncated=%v hash %s, want %d, %v and the hash as sent", turn.AnswerAt, turn.Truncated, turn.ContentHash, tc.wantAt, tc.wantTruncated)
			}
			if want := tc.wantNotes + tc.wantAnswer; turn.Content != want {
				t.Fatalf("content is %d bytes, ending %q, want %d bytes, ending %q", len(turn.Content),
					turn.Content[max(0, len(turn.Content)-24):], len(want), want[max(0, len(want)-24):])
			}
			if len(turn.Content) > limit || !utf8.ValidString(turn.Content) {
				t.Fatalf("content is %d bytes, valid=%v, want at most %d of valid UTF-8", len(turn.Content), utf8.ValidString(turn.Content), limit)
			}
		})
	}
}

// TestConversationParseAnswerPastTheRecordBound pins the reply whose record
// the outbox cut to its bound: the place of the answer can point past the
// text that is left, so the turn keeps the head of its text and no place.
func TestConversationParseAnswerPastTheRecordBound(t *testing.T) {
	notes := strings.Repeat("n", store.MaxRecordBytes)
	ce, err := json.Marshal(map[string]any{"id": "ce-1", "type": "straza.audit.reply", "data": map[string]any{
		"session": "sess-1", "content": notes + "The build is green.", "answerAt": len(notes)}})
	if err != nil {
		t.Fatal(err)
	}
	bounded := store.BoundCE(string(ce))
	if len(bounded) > store.MaxRecordBytes || strings.Contains(bounded, "The build is green.") {
		t.Fatalf("the bounded record is %d bytes, want it cut before the answer", len(bounded))
	}
	turn := parsedTurn(t, []byte(bounded))
	if turn.AnswerAt != 0 || !turn.Truncated || turn.Content != notes[:ConversationMaxContent] {
		t.Fatalf("answer at %d truncated=%v in %d bytes, want 0 and the first %d bytes", turn.AnswerAt, turn.Truncated, len(turn.Content), ConversationMaxContent)
	}
}
