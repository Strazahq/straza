package main

import (
	"strings"
	"testing"
)

// TestSessionTranscriptNamesTheSpeaker pins what `strazactl sessions
// transcript` prints: a turn of the main agent keeps its label, a
// subagent's reply names its type, and a subagent's prompt is its task and
// never reads as the person's own.
func TestSessionTranscriptNamesTheSpeaker(t *testing.T) {
	srv := jsonServer(t, map[string]string{"GET /v1/admin/sessions/ses-1/transcript": `{"session_id":"ses-1","username":"kim","turns":[` +
		`{"at":"2026-12-22T10:00:01Z","kind":"prompt","mode":"verbatim","content":"compare them","content_hash":"sha256:01"},` +
		`{"at":"2026-12-22T10:00:02Z","kind":"prompt","mode":"verbatim","content":"read file a","content_hash":"sha256:02","agent_type":"researcher","agent_id":"agent-a"},` +
		`{"at":"2026-12-22T10:00:03Z","kind":"reply","mode":"redact","content":"a is fine","content_hash":"sha256:03","agent_type":"researcher","agent_id":"agent-a","truncated":true},` +
		`{"at":"2026-12-22T10:00:04Z","kind":"reply","mode":"verbatim","content":"Looking. All fine.","content_hash":"sha256:04","answer_at":9}]}`})
	t.Setenv("STRAZA_SERVER", "")
	const want = "session ses-1: kim, 4 turns\n\n" +
		"[10:00:01] prompt (verbatim)\ncompare them\n\n" +
		"[10:00:02] task (researcher) (verbatim)\nread file a\n\n" +
		"[10:00:03] reply (researcher) (redact) [truncated, full hash sha256:03]\na is fine\n\n" +
		"[10:00:04] reply (verbatim)\nLooking. All fine.\n\n"
	stdout, _, err := runCLI(t, onToken(t, srv.URL), "sessions", "transcript", "ses-1")
	if err != nil || stdout != want {
		t.Fatalf("sessions transcript = %v and\n%s\nwant\n%s", err, stdout, want)
	}
}

// TestSessionTranscriptSaysItIsCut pins the last line of `strazactl sessions
// transcript` for a session with more turns than strazad answers, and that an
// answer without that mark, as of an older strazad, gets no such line.
func TestSessionTranscriptSaysItIsCut(t *testing.T) {
	const turn = `{"at":"2026-12-22T10:00:01Z","kind":"prompt","mode":"verbatim","content":"go on","content_hash":"sha256:01"}`
	const line = "This session has more than 1000 turns, and these are the first 1000. Transcripts in the console shows all of them.\n"
	turns := turn + strings.Repeat(","+turn, 999)
	for _, tc := range []struct {
		name, answer string
		cut          bool
	}{
		{"more turns", `{"session_id":"ses-1","username":"kim","turns":[` + turns + `],"more":true}`, true},
		{"1000 turns", `{"session_id":"ses-1","username":"kim","turns":[` + turns + `]}`, false},
		{"no turns", `{"session_id":"ses-1","turns":[]}`, false},
	} {
		srv := jsonServer(t, map[string]string{"GET /v1/admin/sessions/ses-1/transcript": tc.answer})
		t.Setenv("STRAZA_SERVER", "")
		stdout, _, err := runCLI(t, onToken(t, srv.URL), "sessions", "transcript", "ses-1")
		if err != nil || strings.HasSuffix(stdout, "go on\n\n"+line) != tc.cut || strings.Contains(stdout, "This session has more") != tc.cut {
			t.Errorf("%s: %v and an output that ends %q, want the line %v", tc.name, err, stdout[max(0, len(stdout)-150):], tc.cut)
		}
	}
}

// TestTranscriptSearchNamesTheTask pins the KIND column of `strazactl
// transcripts search`, which answers who wrote what: a subagent's task is
// never listed as a prompt of the person.
func TestTranscriptSearchNamesTheTask(t *testing.T) {
	srv := jsonServer(t, map[string]string{"GET /v1/admin/transcripts/search": `[` +
		`{"at":"2026-12-22T10:00:01Z","kind":"prompt","mode":"verbatim","content":"use the key","content_hash":"sha256:01","session_id":"ses-1","username":"kim"},` +
		`{"at":"2026-12-22T10:00:02Z","kind":"prompt","mode":"verbatim","content":"read the key","content_hash":"sha256:02","agent_type":"researcher","agent_id":"agent-a","session_id":"ses-1","username":"kim"},` +
		`{"at":"2026-12-22T10:00:03Z","kind":"reply","mode":"verbatim","content":"the key is read","content_hash":"sha256:03","agent_type":"researcher","agent_id":"agent-a","session_id":"ses-1","username":"kim"}]`})
	t.Setenv("STRAZA_SERVER", "")
	const want = "TIME                 USER  SESSION  KIND                CONTENT\n" +
		"2026-12-22 10:00:01  kim   ses-1    prompt              use the key\n" +
		"2026-12-22 10:00:02  kim   ses-1    task (researcher)   read the key\n" +
		"2026-12-22 10:00:03  kim   ses-1    reply (researcher)  the key is read\n"
	stdout, _, err := runCLI(t, onToken(t, srv.URL), "transcripts", "search", "key")
	if err != nil || stdout != want {
		t.Fatalf("transcripts search = %v and\n%s\nwant\n%s", err, stdout, want)
	}
}

// TestTranscriptSearchNamesS3 pins what `strazactl transcripts search` prints
// after a pattern that matched nothing. strazad searches no text that it keeps
// in S3, so there the empty answer does not say that nobody wrote the pattern.
// A caller whose role cannot read the configuration, and one of an older
// strazad, reads the same with an if. A search by value reaches that text.
func TestTranscriptSearchNamesS3(t *testing.T) {
	const (
		none   = "no matches\n"
		value  = " With --value, strazactl finds a turn whose whole text is the value.\n"
		inS3   = none + "The server keeps recorded text in S3, and a pattern does not search that text." + value
		ifS3   = none + "If the server keeps recorded text in S3, a pattern does not search that text." + value
		search = "GET /v1/admin/transcripts/search"
		config = "GET /v1/admin/config"
		hit    = `[{"at":"2026-12-22T10:00:01Z","kind":"prompt","mode":"verbatim","content":"use the key","content_hash":"sha256:01","session_id":"ses-1","username":"kim"}]`
		found  = "TIME                 USER  SESSION  KIND    CONTENT\n2026-12-22 10:00:01  kim   ses-1    prompt  use the key\n"
	)
	for _, tc := range []struct {
		name, hits, config string // no config answers 404
		args               []string
		want               string
	}{
		{"text in S3", `[]`, `{"capture":{"body_store":"s3"}}`, []string{"key"}, inS3},
		{"text in S3, a pattern and a value", `[]`, `{"capture":{"body_store":"s3"}}`, []string{"key", "--value", "s3cret"}, inS3},
		{"text in S3, a value alone", `[]`, `{"capture":{"body_store":"s3"}}`, []string{"--value", "s3cret"}, none},
		{"text in S3, a match", hit, `{"capture":{"body_store":"s3"}}`, []string{"key"}, found},
		{"text in the database", `[]`, `{"capture":{"body_store":"inline"}}`, []string{"key"}, none},
		{"a configuration that is not readable", `[]`, "", []string{"key"}, ifS3},
		{"a server that does not say", `[]`, `{"capture":{}}`, []string{"key"}, ifS3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers := map[string]string{search: tc.hits}
			if tc.config != "" {
				answers[config] = tc.config
			}
			srv := jsonServer(t, answers)
			t.Setenv("STRAZA_SERVER", "")
			stdout, _, err := runCLI(t, onToken(t, srv.URL), append([]string{"transcripts", "search"}, tc.args...)...)
			if err != nil || stdout != tc.want {
				t.Errorf("transcripts search = %v and\n%s\nwant\n%s", err, stdout, tc.want)
			}
		})
	}
}
