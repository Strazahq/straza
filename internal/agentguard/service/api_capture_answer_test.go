package service

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
)

// TestCaptureContentAnswer pins what a turn whose answer is known apart from
// its notes keeps: the two parts are masked on their own, so the offset
// stays at the answer, and over the cap the notes are cut and the answer
// stays, with the newline that parts the two. Every cut falls on a character
// boundary, a NUL is spelled as text before anything is counted, and the
// hash is of the whole text as it came. A secret that spans the two parts is
// masked, and the text is then not split.
func TestCaptureContentAnswer(t *testing.T) {
	const key = "AKIAIOSFODNN7EXAMPLE"
	const nul = `\u0000` // how a record spells a NUL, six characters
	verbatim, masked := policy.CaptureModeVerbatim, policy.CaptureModeRedact
	a := func(n int) string { return strings.Repeat("a", n) }
	b := func(n int) string { return strings.Repeat("b", n) }
	rows := []struct {
		name, mode    string
		notes, answer string // the text sent is both, with answer_at at the answer
		keptNotes     string
		keptAnswer    string
		at            int
		truncated     bool
	}{
		{name: "split", mode: verbatim, notes: "note\n", answer: "answer", keptNotes: "note\n", keptAnswer: "answer", at: 5},
		{name: "split, not ASCII", mode: verbatim, notes: "kôň 🐎\n", answer: "ďakujem", keptNotes: "kôň 🐎\n", keptAnswer: "ďakujem", at: 11},
		{name: "a secret in the notes", mode: masked, notes: "use " + key + "\n", answer: "answer", keptNotes: "use " + redact.Mark + "\n", keptAnswer: "answer", at: 15},
		{name: "a secret in the answer", mode: masked, notes: "note\n", answer: "it is " + key, keptNotes: "note\n", keptAnswer: "it is " + redact.Mark, at: 5},
		{name: "a secret in each", mode: masked, notes: "ž " + key + "\n", answer: key + " ž", keptNotes: "ž " + redact.Mark + "\n", keptAnswer: redact.Mark + " ž", at: 14},
		{name: "a secret in each, word for word", mode: verbatim, notes: key + "\n", answer: key, keptNotes: key + "\n", keptAnswer: key, at: 21},
		{name: "exactly the cap", mode: verbatim, notes: a(100), answer: b(captureMaxBytes - 100), keptNotes: a(100), keptAnswer: b(captureMaxBytes - 100), at: 100},
		{name: "one byte over the cap", mode: verbatim, notes: a(100), answer: b(captureMaxBytes - 99), keptNotes: a(99), keptAnswer: b(captureMaxBytes - 99), at: 99, truncated: true},
		{name: "notes over the cap", mode: verbatim, notes: a(captureMaxBytes + 500), answer: b(1000), keptNotes: a(captureMaxBytes - 1000), keptAnswer: b(1000), at: captureMaxBytes - 1000, truncated: true},
		{name: "over the cap before the mask only", mode: masked, notes: key + "\n", answer: b(captureMaxBytes - 12), keptNotes: redact.Mark + "\n", keptAnswer: b(captureMaxBytes - 12), at: 11},
		{name: "over the cap after the mask", mode: masked, notes: a(captureMaxBytes) + " " + key + "\n", answer: "it is " + key, keptNotes: a(captureMaxBytes-17) + "\n", keptAnswer: "it is " + redact.Mark, at: captureMaxBytes - 16, truncated: true},
		{name: "an answer that leaves one byte", mode: verbatim, notes: a(9), answer: b(captureMaxBytes - 1), keptNotes: "a", keptAnswer: b(captureMaxBytes - 1), at: 1, truncated: true},
		{name: "an answer that leaves less than a character", mode: verbatim, notes: "ž", answer: b(captureMaxBytes - 1), keptAnswer: b(captureMaxBytes - 1), truncated: true},
		{name: "an answer of exactly the cap", mode: verbatim, notes: "note\n", answer: b(captureMaxBytes), keptAnswer: b(captureMaxBytes), truncated: true},
		{name: "an answer over the cap", mode: verbatim, notes: "note\n", answer: b(captureMaxBytes + 7), keptAnswer: b(captureMaxBytes), truncated: true},
		{name: "an answer over the cap, not ASCII", mode: verbatim, notes: "note\n", answer: "b" + strings.Repeat("ž", captureMaxBytes), keptAnswer: "b" + strings.Repeat("ž", captureMaxBytes/2-1), truncated: true},
		{name: "notes over the cap keep the newline before the answer", mode: verbatim, notes: a(captureMaxBytes) + "\n", answer: b(1000), keptNotes: a(captureMaxBytes-1001) + "\n", keptAnswer: b(1000), at: captureMaxBytes - 1000, truncated: true},
		{name: "one byte over the cap, with a newline", mode: verbatim, notes: a(99) + "\n", answer: b(captureMaxBytes - 99), keptNotes: a(98) + "\n", keptAnswer: b(captureMaxBytes - 99), at: 99, truncated: true},
		{name: "notes over the cap, not ASCII, with a newline", mode: verbatim, notes: strings.Repeat("ž", captureMaxBytes) + "\n", answer: b(1000), keptNotes: strings.Repeat("ž", captureMaxBytes/2-501) + "\n", keptAnswer: b(1000), at: captureMaxBytes - 1001, truncated: true},
		{name: "an answer that leaves one byte and the newline", mode: verbatim, notes: "note\n", answer: b(captureMaxBytes - 2), keptNotes: "n\n", keptAnswer: b(captureMaxBytes - 2), at: 2, truncated: true},
		{name: "an answer that leaves room for the newline alone", mode: verbatim, notes: "note\n", answer: b(captureMaxBytes - 1), keptAnswer: b(captureMaxBytes - 1), truncated: true},
		{name: "a NUL in the notes", mode: verbatim, notes: "a\x00b\n", answer: "answer", keptNotes: "a" + nul + "b\n", keptAnswer: "answer", at: 9},
		{name: "a NUL in the answer", mode: verbatim, notes: "note\n", answer: "\x00an\x00swer\x00", keptNotes: "note\n", keptAnswer: nul + "an" + nul + "swer" + nul, at: 5},
		{name: "a NUL in one text", mode: verbatim, answer: "a\x00b", keptAnswer: "a" + nul + "b"},
		{name: "the text of a NUL is no NUL", mode: verbatim, notes: nul + "\n", answer: nul, keptNotes: nul + "\n", keptAnswer: nul, at: 7},
		{name: "a NUL at the cut of the notes", mode: verbatim, notes: a(captureMaxBytes-1004) + "\x00more\n", answer: b(1000), keptNotes: a(captureMaxBytes-1004) + nul[:3] + "\n", keptAnswer: b(1000), at: captureMaxBytes - 1000, truncated: true},
		{name: "a NUL at the cut of the answer", mode: verbatim, notes: "note\n", answer: b(captureMaxBytes-2) + "\x00", keptAnswer: b(captureMaxBytes-2) + nul[:2], truncated: true},
		{name: "a NUL at the cut of one text", mode: verbatim, answer: b(captureMaxBytes-6) + "\x00\x00", keptAnswer: b(captureMaxBytes-6) + nul, truncated: true},
		{name: "NULs that take the text over the cap", mode: verbatim, notes: "\x00a\n", answer: b(captureMaxBytes - 5), keptNotes: nul[:4] + "\n", keptAnswer: b(captureMaxBytes - 5), at: 5, truncated: true},
		{name: "a NUL beside a secret in each", mode: masked, notes: "\x00" + key + "\x00\n", answer: key + "\x00", keptNotes: nul + redact.Mark + nul + "\n", keptAnswer: redact.Mark + nul, at: 23},
		{name: "a NUL right before a secret whose shape starts at a word", mode: masked, notes: "\x00github_pat_plain_words_for_this_test_row\n", answer: "answer", keptNotes: nul + redact.Mark + "\n", keptAnswer: "answer", at: 17},
		{name: "a bearer value across the split", mode: masked, notes: "Authorization: Bearer\n", answer: "plainwordsinplaceofatoken is what I sent", keptAnswer: "Authorization: " + redact.Mark + " is what I sent"},
		{name: "a PEM block across the split", mode: masked, notes: "key:\n-----BEGIN PRIVATE KEY-----\nMIIEvg==\n", answer: "-----END PRIVATE KEY-----\ndone", keptAnswer: "key:\n" + redact.Mark + "\ndone"},
		{name: "a secret across the split that holds another one", mode: masked, notes: "Bearer\n", answer: "words.wat_0123456789abcdefghijklmnopqrstuvwxyzABCDEF done", keptAnswer: redact.Mark + " done"},
		{name: "a secret across the split beside one in the notes", mode: masked, notes: key + " Bearer\n", answer: "plainwordsinplaceofatoken", keptAnswer: redact.Mark + " " + redact.Mark},
		{name: "a secret across the split, word for word", mode: verbatim, notes: "Bearer\n", answer: "plainwordsinplaceofatoken", keptNotes: "Bearer\n", keptAnswer: "plainwordsinplaceofatoken", at: 7},
		{name: "a secret across the split of a text over the cap", mode: masked, notes: "Bearer\n", answer: "plainwordsinplaceofatoken " + b(captureMaxBytes), keptAnswer: redact.Mark + " " + b(captureMaxBytes-11), truncated: true},
		{name: "the word bearer alone at the split", mode: masked, notes: "It needs a bearer\n", answer: "token, so I made one", keptNotes: "It needs a bearer\n", keptAnswer: "token, so I made one", at: 18},
		{name: "a PEM header alone in the notes", mode: masked, notes: "It starts with -----BEGIN PRIVATE KEY-----\n", answer: "it is " + key, keptNotes: "It starts with -----BEGIN PRIVATE KEY-----\n", keptAnswer: "it is " + redact.Mark, at: 43},
		{name: "one text over the cap, not ASCII", mode: verbatim, answer: "b" + strings.Repeat("ž", captureMaxBytes), keptAnswer: "b" + strings.Repeat("ž", captureMaxBytes/2-1), truncated: true},
		{name: "one text over the cap", mode: verbatim, answer: b(captureMaxBytes + 7), keptAnswer: b(captureMaxBytes), truncated: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			text := row.notes + row.answer
			stored, at, truncated, hash := captureContent(text, len(row.notes), row.mode)
			if want := row.keptNotes + row.keptAnswer; stored != want {
				t.Fatalf("stored %d bytes %.60q, want %d bytes %.60q", len(stored), stored, len(want), want)
			}
			if at != row.at || truncated != row.truncated || hash != sha(text) {
				t.Errorf("answer at %d, truncated %v, hash of the whole text %v, want %d, %v and true", at, truncated, hash == sha(text), row.at, row.truncated)
			}
		})
	}
	t.Run("every cut on a character boundary", func(t *testing.T) {
		for pad := range 4 {
			horses := a(pad) + strings.Repeat("🐎", captureMaxBytes/4)
			for name, in := range map[string]struct {
				text string
				at   int
			}{
				"the notes":                {horses + "answer", len(horses)},
				"the notes with a newline": {horses + "\nanswer", len(horses) + 1},
				"the answer":               {"note\n" + horses + horses, 5},
				"one text":                 {horses + horses, 0},
			} {
				stored, at, truncated, _ := captureContent(in.text, in.at, verbatim)
				if !utf8.ValidString(stored) || len(stored) > captureMaxBytes || len(stored) < captureMaxBytes-3 || !truncated {
					t.Errorf("%s with %d bytes before: %d bytes, valid %v, truncated %v", name, pad, len(stored), utf8.ValidString(stored), truncated)
				}
				if strings.HasPrefix(name, "the notes") && stored[at:] != "answer" {
					t.Errorf("the answer after notes with %d bytes before = %.20q at %d", pad, stored[at:], at)
				}
			}
		}
	})
}

// TestCaptureRouteAnswer pins the answerAt of a record against the bytes of
// the record: the offset the thin client sent, moved by the mask, for a
// reply only, and no answerAt at all for a request without one, as an older
// thin client sends, and for a value that is no place inside the text.
func TestCaptureRouteAnswer(t *testing.T) {
	const notes, answer = "the key ž \x00 is AKIAIOSFODNN7EXAMPLE\n", "it is AKIAIOSFODNN7EXAMPLE"
	inRune := strings.Index(notes, "ž") + 1
	rows := []struct {
		name, kind, mode string
		at               any // nil sends no answer_at
		want             string
	}{
		{"a reply", localapi.CaptureReply, policy.CaptureModeRedact, len(notes), "it is " + redact.Mark},
		{"a reply word for word", localapi.CaptureReply, policy.CaptureModeVerbatim, len(notes), answer},
		{"no answer_at", localapi.CaptureReply, policy.CaptureModeRedact, nil, ""},
		{"zero", localapi.CaptureReply, policy.CaptureModeRedact, 0, ""},
		{"below zero", localapi.CaptureReply, policy.CaptureModeRedact, -1, ""},
		{"the end of the text", localapi.CaptureReply, policy.CaptureModeRedact, len(notes + answer), ""},
		{"past the end of the text", localapi.CaptureReply, policy.CaptureModeRedact, len(notes+answer) + 1, ""},
		{"inside a character", localapi.CaptureReply, policy.CaptureModeRedact, inRune, ""},
		{"a prompt", localapi.CapturePrompt, policy.CaptureModeRedact, len(notes), ""},
	}
	// The text holds a NUL before the answer, which the record spells as text.
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := gateDouble(t, 0, time.Hour, Renewal{})
			f.engine = apiEngine(t, captureDoc(row.mode), 0)
			a, _ := testAPI(f, false)
			body := map[string]any{"harness": map[string]string{"name": "claude-code", "session": "w1"}, "kind": row.kind, "text": notes + answer}
			if row.at != nil {
				body["answer_at"] = row.at
			}
			if w := serveAs(a, "1000", http.MethodPost, localapi.RouteCapture, body); w.Code != http.StatusNoContent {
				t.Fatalf("capture = %d %q, want 204", w.Code, w.Body.String())
			}
			recs := f.recorded()
			if len(recs) != 1 || recs[0].ceType != "straza.audit."+row.kind {
				t.Fatalf("records = %+v, want one %s", recs, row.kind)
			}
			raw, err := json.Marshal(recs[0].data)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Content     string `json:"content"`
				AnswerAt    *int   `json:"answerAt"`
				ContentHash string `json:"contentHash"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got.Content, "\x00") || !strings.Contains(got.Content, `ž \u0000 is`) {
				t.Errorf("content = %q, want the NUL spelled as the text \\u0000, as strazad would spell it", got.Content)
			}
			if got.ContentHash != sha(notes+answer) {
				t.Errorf("contentHash = %s, want the hash of the whole text as it was sent", got.ContentHash)
			}
			if held := strings.Contains(string(raw), "AKIAIOSFODNN7EXAMPLE"); held != (row.mode == policy.CaptureModeVerbatim) {
				t.Errorf("the record holds the key: %v, in mode %s: %s", held, row.mode, raw)
			}
			switch {
			case row.want == "" && got.AnswerAt != nil:
				t.Errorf("answerAt = %d, want none: %s", *got.AnswerAt, raw)
			case row.want != "" && (got.AnswerAt == nil || got.Content[*got.AnswerAt:] != row.want):
				t.Errorf("record = %s, want an answerAt where %q begins", raw, row.want)
			}
		})
	}
}

// TestCaptureRecordMatchesTheSpecExamples pins the examples of a split reply
// and of a delegate's task to the record this service writes for their text.
// The examples show a stored record, whose user strazad binds at upload.
func TestCaptureRecordMatchesTheSpecExamples(t *testing.T) {
	for _, tc := range []struct{ file, kind string }{
		{"valid-audit-reply-answer-at.json", localapi.CaptureReply},
		{"valid-audit-prompt-subagent.json", localapi.CapturePrompt},
	} {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "events", "examples", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			var ce struct {
				Type string         `json:"type"`
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal(raw, &ce); err != nil {
				t.Fatal(err)
			}
			str := func(k string) string { s, _ := ce.Data[k].(string); return s }
			at, _ := ce.Data["answerAt"].(float64)
			f := gateDouble(t, 0, time.Hour, Renewal{})
			f.engine, f.session.ID = apiEngine(t, captureDoc(str("mode")), 0), str("session")
			a, _ := testAPI(f, false)
			if w := serveAs(a, "1000", http.MethodPost, localapi.RouteCapture, localapi.CaptureRequest{
				Harness: localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w1"}, Kind: tc.kind, Text: str("content"),
				AnswerAt: int(at), AgentType: str("agentType"), AgentID: str("agentId")}); w.Code != http.StatusNoContent {
				t.Fatalf("capture = %d %q, want 204", w.Code, w.Body.String())
			}
			recs := f.recorded()
			if len(recs) != 1 || recs[0].ceType != ce.Type {
				t.Fatalf("records = %+v, want one %s", recs, ce.Type)
			}
			written, err := json.Marshal(recs[0].data)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(written, &got); err != nil {
				t.Fatal(err)
			}
			got["user"] = ce.Data["user"]
			if !reflect.DeepEqual(got, ce.Data) {
				t.Errorf("the record is %v, the example %v", got, ce.Data)
			}
		})
	}
}
