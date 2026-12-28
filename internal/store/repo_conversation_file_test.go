package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// convBase is the time the conversation tests count from. Every turn names
// its offset from it.
var convBase = time.Date(2026, 6, 2, 8, 0, 0, 0, time.UTC)

// convRow is a row of conversations as the tests compare it: its times as
// offsets from convBase, "" for none, and the sessions filed under it.
type convRow struct {
	ID, User, Harness, Host, Folder, Claimed string
	Question, QuestionAt, Preview            string
	First, Last                              string
	Calls, Denied, Approvals                 int
	Recount                                  bool
	Sessions                                 string
}

// convDump reads the conversations table, the rows ordered by id.
func convDump(t *testing.T, s Store) []convRow {
	t.Helper()
	ctx := context.Background()
	sq := s.(*sqlStore)
	sessions := map[string][]string{}
	rows, err := sq.query(ctx, `SELECT conversation_id, session_id FROM conversation_sessions ORDER BY session_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var conv, ses string
		if err := rows.Scan(&conv, &ses); err != nil {
			t.Fatal(err)
		}
		sessions[conv] = append(sessions[conv], ses)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	rows, err = sq.query(ctx, `SELECT id, user_id, harness, host, folder, claimed, question, question_at, preview,
		first_at, last_at, calls, denied, approvals, recount FROM conversations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []convRow
	for rows.Next() {
		var r convRow
		var first, last scanTime
		var asked scanTimePtr
		if err := rows.Scan(&r.ID, &r.User, &r.Harness, &r.Host, &r.Folder, &r.Claimed, &r.Question, &asked, &r.Preview,
			&first, &last, &r.Calls, &r.Denied, &r.Approvals, &r.Recount); err != nil {
			t.Fatal(err)
		}
		r.First, r.Last = first.t.Sub(convBase).String(), last.t.Sub(convBase).String()
		if asked.t != nil {
			r.QuestionAt = asked.t.Sub(convBase).String()
		}
		r.Sessions = strings.Join(sessions[r.ID], " ")
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// mustUser stores a user with a username of its own.
func mustUser(t *testing.T, s Store, u User) User {
	t.Helper()
	made, err := s.Users().Create(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func mustSession(t *testing.T, s Store, ses Session) {
	t.Helper()
	if _, err := s.Sessions().Create(context.Background(), ses); err != nil {
		t.Fatal(err)
	}
}

func mustInsert(t *testing.T, s Store, turns ...ConversationTurn) {
	t.Helper()
	if n, err := s.Conversations().InsertBatch(context.Background(), turns); err != nil || n != len(turns) {
		t.Fatalf("InsertBatch = %d, %v; want %d", n, err, len(turns))
	}
}

// said is a turn of session at off after convBase, whose CE id is its text
// under the session.
func said(session, user, kind, text string, off time.Duration) ConversationTurn {
	return ConversationTurn{CEID: session + "/" + text, SessionID: session, UserID: user, Kind: kind,
		Mode: "verbatim", Content: text, ContentHash: "sha256:" + text, At: convBase.Add(off)}
}

// unfile takes every session out of its conversation, as migration 58 finds
// the sessions that an earlier strazad recorded.
func unfile(t *testing.T, s Store) {
	t.Helper()
	sq := s.(*sqlStore)
	for _, query := range []string{`UPDATE conversation_sessions SET conversation_id = ''`, `DELETE FROM conversations`} {
		if _, err := sq.exec(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
}

func mustFile(t *testing.T, s Store, want int) {
	t.Helper()
	if n, err := s.ConversationList().File(context.Background(), 1000); err != nil || n != want {
		t.Fatalf("File = %d, %v; want %d", n, err, want)
	}
}

// TestConversationJoin pins which two sessions are one conversation: those
// of one user, harness and machine that carry one id. It holds for a batch
// that brings both, for two batches and for sessions that File finds.
func TestConversationJoin(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ann := mustUser(t, s, User{Username: "ann-join"})
		ben := mustUser(t, s, User{Username: "ben-join"})
		base := Session{UserID: ann.ID, HarnessName: "claude-code", Host: "laptop-1", Folder: "~/api", Conversation: "conv-1"}
		with := func(edit func(*Session)) Session {
			ses := base
			edit(&ses)
			return ses
		}
		cases := []struct {
			name          string
			first, second Session
			joined        bool
			folder        string // of the joined conversation
		}{
			{"the same user, harness and machine", base, base, true, "~/api"},
			{"another folder keeps the first", base, with(func(s *Session) { s.Folder = "~/web" }), true, "~/api"},
			{"no folder takes the second's", with(func(s *Session) { s.Folder = "" }), base, true, "~/api"},
			{"another harness version", base, with(func(s *Session) { s.HarnessVersion = "2.1" }), true, "~/api"},
			{"another user", base, with(func(s *Session) { s.UserID = ben.ID }), false, ""},
			{"another machine", base, with(func(s *Session) { s.Host = "laptop-2" }), false, ""},
			{"another harness", base, with(func(s *Session) { s.HarnessName = "codex" }), false, ""},
			{"another id", base, with(func(s *Session) { s.Conversation = "conv-2" }), false, ""},
			{"the second carries no id", base, with(func(s *Session) { s.Conversation = "" }), false, ""},
			{"neither carries an id", with(func(s *Session) { s.Conversation = "" }), with(func(s *Session) { s.Conversation = "" }), false, ""},
		}
		ways := []struct {
			name string
			add  func(t *testing.T, one, two ConversationTurn)
		}{
			{"one batch", func(t *testing.T, one, two ConversationTurn) { mustInsert(t, s, one, two) }},
			{"two batches", func(t *testing.T, one, two ConversationTurn) { mustInsert(t, s, one); mustInsert(t, s, two) }},
			{"stored before", func(t *testing.T, one, two ConversationTurn) {
				mustInsert(t, s, one, two)
				unfile(t, s)
				mustFile(t, s, 2)
			}},
		}
		for i, tc := range cases {
			for j, way := range ways {
				t.Run(tc.name+", "+way.name, func(t *testing.T) {
					if _, err := s.Conversations().PurgeBefore(context.Background(), convBase.Add(time.Hour)); err != nil {
						t.Fatal(err)
					}
					one, two := tc.first, tc.second
					one.ID, two.ID = fmt.Sprintf("s-%02d-%d-a", i, j), fmt.Sprintf("s-%02d-%d-b", i, j)
					mustSession(t, s, one)
					mustSession(t, s, two)
					way.add(t, said(one.ID, one.UserID, "prompt", "first", 0), said(two.ID, two.UserID, "reply", "second", time.Minute))
					got := convDump(t, s)
					if !tc.joined {
						if len(got) != 2 || got[0].Sessions != one.ID || got[1].Sessions != two.ID ||
							got[0].User != one.UserID || got[1].User != two.UserID {
							t.Fatalf("conversations = %+v, want one for each session", got)
						}
						return
					}
					want := convRow{ID: one.ID, User: ann.ID, Harness: "claude-code", Host: "laptop-1", Folder: tc.folder, Claimed: "conv-1",
						Question: "first", QuestionAt: "0s", Preview: "second", First: "0s", Last: "1m0s", Recount: true, Sessions: one.ID + " " + two.ID}
					if len(got) != 1 || got[0] != want {
						t.Fatalf("conversations = %+v, want one %+v", got, want)
					}
				})
			}
		}
	})
}

// TestConversationOwner pins whose conversation a session is: the user of
// its row in sessions whatever the turn says, and the turn's user when that
// row is gone.
func TestConversationOwner(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ann := mustUser(t, s, User{Username: "ann-owner"})
		mustSession(t, s, Session{ID: "s-kept", UserID: ann.ID, HarnessName: "codex", Host: "laptop-1", Conversation: "c"})
		mustInsert(t, s, said("s-gone", "u-gone", "prompt", "hello", 0), said("s-kept", "u-other", "prompt", "hello", 0))
		want := []convRow{
			{ID: "s-gone", User: "u-gone", Question: "hello", QuestionAt: "0s", Preview: "hello", First: "0s", Last: "0s", Recount: true, Sessions: "s-gone"},
			{ID: "s-kept", User: ann.ID, Harness: "codex", Host: "laptop-1", Claimed: "c", Question: "hello", QuestionAt: "0s", Preview: "hello",
				First: "0s", Last: "0s", Recount: true, Sessions: "s-kept"},
		}
		if got := convDump(t, s); !slices.Equal(got, want) {
			t.Errorf("filed on insert: %+v\nwant %+v", got, want)
		}
		unfile(t, s)
		mustFile(t, s, 2)
		if got := convDump(t, s); !slices.Equal(got, want) {
			t.Errorf("filed from the store: %+v\nwant %+v", got, want)
		}
	})
}

// TestConversationArrivalOrder pins that turns give the same row in
// whatever order and batches they arrive: every order of three turns, in
// every split into batches. The id alone names the session that came first.
func TestConversationArrivalOrder(t *testing.T) {
	sub := func(c ConversationTurn) ConversationTurn { c.AgentType, c.AgentID = "researcher", "agent-1"; return c }
	forEachStore(t, func(t *testing.T, s Store) {
		ann := mustUser(t, s, User{Username: "ann-order"})
		sets := []struct {
			name  string
			turns func(a, b string) []ConversationTurn
			want  convRow
		}{
			{"one session", func(a, _ string) []ConversationTurn {
				return []ConversationTurn{said(a, ann.ID, "prompt", "first question", 0), said(a, ann.ID, "reply", "answer", time.Minute),
					said(a, ann.ID, "prompt", "second question", 2*time.Minute)}
			}, convRow{Question: "first question", QuestionAt: "0s", Preview: "second question", First: "0s", Last: "2m0s"}},
			{"two sessions and an older task of a subagent", func(a, b string) []ConversationTurn {
				return []ConversationTurn{sub(said(a, ann.ID, "prompt", "task", -time.Minute)), said(a, ann.ID, "prompt", "first question", 0),
					said(b, ann.ID, "prompt", "second question", 2*time.Minute)}
			}, convRow{Question: "first question", QuestionAt: "0s", Preview: "second question", First: "-1m0s", Last: "2m0s"}},
			{"an answer alone before the question", func(a, b string) []ConversationTurn {
				return []ConversationTurn{said(a, ann.ID, "reply", "answer", 0), said(b, ann.ID, "reply", "more", time.Minute),
					sub(said(b, ann.ID, "prompt", "task", 2*time.Minute))}
			}, convRow{Preview: "task", First: "0s", Last: "2m0s"}},
		}
		orders := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
		splits := [][]int{{3}, {1, 2}, {2, 1}, {1, 1, 1}}
		for i, set := range sets {
			for j, order := range orders {
				for k, split := range splits {
					a, b := fmt.Sprintf("s-%d%d%d-a", i, j, k), fmt.Sprintf("s-%d%d%d-b", i, j, k)
					for _, id := range []string{a, b} {
						mustSession(t, s, Session{ID: id, UserID: ann.ID, HarnessName: "codex", Host: "h", Folder: "~/f", Conversation: a})
					}
					turns, at, first := set.turns(a, b), 0, ""
					for _, n := range split {
						var batch []ConversationTurn
						for _, o := range order[at : at+n] {
							batch = append(batch, turns[o])
						}
						mustInsert(t, s, batch...)
						if at += n; first == "" {
							first = convDump(t, s)[0].ID
						}
					}
					got := convDump(t, s)
					want := set.want
					want.ID, want.User, want.Harness, want.Host, want.Folder, want.Claimed, want.Recount = first, ann.ID, "codex", "h", "~/f", a, true
					if want.Sessions = a; turns[0].SessionID != turns[1].SessionID || turns[0].SessionID != turns[2].SessionID {
						want.Sessions = a + " " + b
					}
					if len(got) != 1 || got[0] != want {
						t.Errorf("%s, order %v in batches of %v = %+v\nwant %+v", set.name, order, split, got, want)
					}
					if _, err := s.Conversations().PurgeBefore(context.Background(), convBase.Add(time.Hour)); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	})
}

// TestConversationSessionsOfOneBatch pins one batch for sessions that are
// filed already: three of one conversation and one of another. The row of
// the three holds the oldest question, the newest turn and both times,
// whatever the session of each is and in whatever order the batch has them.
func TestConversationSessionsOfOneBatch(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ann := mustUser(t, s, User{Username: "ann-batch"})
		for i, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
			var ids []string
			for _, part := range []string{"a", "b", "c", "x"} {
				id := fmt.Sprintf("s-%d-%s", i, part)
				claimed := fmt.Sprintf("conv-%d", i)
				if part == "x" {
					claimed += "-x"
				}
				mustSession(t, s, Session{ID: id, UserID: ann.ID, HarnessName: "codex", Host: "h", Conversation: claimed})
				mustInsert(t, s, said(id, ann.ID, "reply", "earlier", 0))
				ids = append(ids, id)
			}
			at := func(n int) string { return ids[order[n]] }
			mustInsert(t, s, said(ids[3], ann.ID, "prompt", "another", time.Hour), said(at(0), ann.ID, "prompt", "the oldest", -time.Minute),
				said(at(1), ann.ID, "prompt", "a later one", time.Minute), said(at(2), ann.ID, "reply", "the newest", 2*time.Minute))
			got := convDump(t, s)
			row := convRow{User: ann.ID, Harness: "codex", Host: "h", Recount: true}
			three, other := row, row
			three.ID, three.Claimed, three.Sessions = ids[0], fmt.Sprintf("conv-%d", i), strings.Join(ids[:3], " ")
			three.Question, three.QuestionAt, three.Preview, three.First, three.Last = "the oldest", "-1m0s", "the newest", "-1m0s", "2m0s"
			other.ID, other.Claimed, other.Sessions = ids[3], fmt.Sprintf("conv-%d-x", i), ids[3]
			other.Question, other.QuestionAt, other.Preview, other.First, other.Last = "another", "1h0m0s", "another", "0s", "1h0m0s"
			if want := []convRow{three, other}; !slices.Equal(got, want) {
				t.Errorf("order %v = %+v\nwant %+v", order, got, want)
			}
			if _, err := s.Conversations().PurgeBefore(context.Background(), convBase.Add(2*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// TestConversationRedelivery pins that a batch the bus delivers again
// changes no row, its recount included, and that one new turn beside it
// asks for no recount of a session that has its conversation.
func TestConversationRedelivery(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		ann := mustUser(t, s, User{Username: "ann-again"})
		mustSession(t, s, Session{ID: "s-a", UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
		mustSession(t, s, Session{ID: "s-b", UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
		batch := []ConversationTurn{said("s-a", ann.ID, "prompt", "first", 0), said("s-b", ann.ID, "prompt", "second", time.Minute)}
		mustInsert(t, s, batch...)
		if err := s.SessionCalls().Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if n, err := s.SessionCalls().Recount(ctx, 10); err != nil || n != 1 {
			t.Fatalf("Recount = %d, %v; want 1", n, err)
		}
		before := convDump(t, s)
		if before[0].Recount {
			t.Fatalf("recounted conversation = %+v, want recount false", before[0])
		}
		for _, again := range [][]ConversationTurn{batch, batch[:1], batch[1:]} {
			if n, err := s.Conversations().InsertBatch(ctx, again); err != nil || n != 0 {
				t.Fatalf("the redelivered batch = %d, %v; want 0", n, err)
			}
			if got := convDump(t, s); !slices.Equal(got, before) {
				t.Fatalf("after a redelivery: %+v\nwant %+v", got, before)
			}
		}
		if n, err := s.Conversations().InsertBatch(ctx, append(batch, said("s-b", ann.ID, "reply", "third", 2*time.Minute))); err != nil || n != 1 {
			t.Fatalf("a batch with one new turn = %d, %v; want 1", n, err)
		}
		before[0].Preview, before[0].Last = "third", "2m0s"
		if got := convDump(t, s); !slices.Equal(got, before) {
			t.Fatalf("after one new turn: %+v\nwant %+v", got, before)
		}
	})
}

// TestConversationFileThenInsert pins that a batch for a session whose
// older turns are in no conversation yet ends as File followed by the batch.
func TestConversationFileThenInsert(t *testing.T) {
	external := func(c ConversationTurn) ConversationTurn { c.BodyExternal, c.BodyHash = true, "sha256:body"; return c }
	sub := func(c ConversationTurn) ConversationTurn { c.AgentType = "researcher"; return c }
	type turn func(string) ConversationTurn
	say := func(kind, text string, off time.Duration) turn {
		return func(ses string) ConversationTurn { return said(ses, "u-1", kind, text, off) }
	}
	ext := func(f turn) turn { return func(ses string) ConversationTurn { return external(f(ses)) } }
	del := func(f turn) turn { return func(ses string) ConversationTurn { return sub(f(ses)) } }
	cases := []struct {
		name          string
		stored, batch []turn
		question, at  string
	}{
		{"a later question", []turn{say("prompt", "one", 0)}, []turn{say("prompt", "two", time.Minute)}, "one", "0s"},
		{"an earlier question", []turn{say("prompt", "one", 0)}, []turn{say("prompt", "zero", -time.Minute)}, "zero", "-1m0s"},
		{"a question of the same time", []turn{say("prompt", "one", 0)}, []turn{say("prompt", "two", 0)}, "one", "0s"},
		{"the stored text is external and unknown", []turn{ext(say("prompt", "one", 0))}, []turn{say("prompt", "two", time.Minute)}, "", "0s"},
		{"an earlier question before an unknown one", []turn{ext(say("prompt", "one", 0))}, []turn{ext(say("prompt", "zero", -time.Minute))}, "zero", "-1m0s"},
		{"only a subagent spoke before", []turn{del(say("prompt", "task", 0)), say("reply", "done", time.Second)}, []turn{ext(say("prompt", "one", time.Minute))}, "one", "1m0s"},
		{"no question at all", []turn{say("reply", "done", 0)}, []turn{del(say("prompt", "task", time.Minute))}, "", ""},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		for i, tc := range cases {
			run := func(ses string, file bool) convRow {
				t.Helper()
				for _, f := range tc.stored {
					mustInsert(t, s, f(ses))
				}
				unfile(t, s)
				if file {
					mustFile(t, s, 1)
				}
				var batch []ConversationTurn
				for _, f := range tc.batch {
					batch = append(batch, f(ses))
				}
				mustInsert(t, s, batch...)
				got := convDump(t, s)
				if len(got) != 1 || got[0].ID != ses || got[0].Sessions != ses {
					t.Fatalf("%s: conversations = %+v, want one of %s", tc.name, got, ses)
				}
				got[0].ID, got[0].Sessions = "", ""
				if _, err := s.Conversations().PurgeBefore(context.Background(), convBase.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				return got[0]
			}
			filed, straight := run(fmt.Sprintf("s-%d-file", i), true), run(fmt.Sprintf("s-%d-batch", i), false)
			if filed != straight {
				t.Errorf("%s: the batch alone = %+v\nFile and the batch = %+v", tc.name, straight, filed)
			}
			if filed.Question != tc.question || filed.QuestionAt != tc.at {
				t.Errorf("%s: question %q at %q, want %q at %q", tc.name, filed.Question, filed.QuestionAt, tc.question, tc.at)
			}
		}
	})
}

// TestConversationFileOrderAndLimit pins that File takes the oldest
// sessions first, no more than asked, and goes on where it stopped, over
// more than one of its transactions.
func TestConversationFileOrderAndLimit(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		ann := mustUser(t, s, User{Username: "ann-many"})
		var turns []ConversationTurn
		for i := range 230 {
			id := fmt.Sprintf("s-%03d", 999-i) // the oldest session has the highest id
			mustSession(t, s, Session{ID: id, UserID: ann.ID, HarnessName: "codex", Conversation: fmt.Sprintf("c-%d", i/2)})
			turns = append(turns, said(id, ann.ID, "prompt", "hi", time.Duration(i)*time.Second))
		}
		mustInsert(t, s, turns...)
		unfile(t, s)
		for _, step := range []struct{ limit, filed, conversations int }{{3, 3, 2}, {0, 0, 2}, {1, 1, 2}, {226, 226, 115}, {500, 0, 115}} {
			if n, err := s.ConversationList().File(ctx, step.limit); err != nil || n != step.filed {
				t.Fatalf("File(%d) = %d, %v; want %d", step.limit, n, err, step.filed)
			}
			got := convDump(t, s)
			if len(got) != step.conversations {
				t.Fatalf("after File(%d): %d conversations, want %d", step.limit, len(got), step.conversations)
			}
			if oldest := got[len(got)-1]; oldest.ID != "s-999" || oldest.Sessions != "s-998 s-999" || oldest.Last != "1s" {
				t.Fatalf("after File(%d): the oldest conversation = %+v, want s-999 with its two sessions", step.limit, oldest)
			}
		}
	})
}

// TestConversationFileOldTimeText pins that a session an older strazad
// stored on sqlite with shorter time text is filed with fixed-width text, so
// the lists, which compare text, keep the order in time.
func TestConversationFileOldTimeText(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		var at any = convBase
		if sq.d == dialectSQLite {
			at = convBase.Format(time.RFC3339Nano)
		}
		for _, id := range []string{"s-filed", "s-batch"} {
			if _, err := sq.exec(ctx, `INSERT INTO conversation_turns (id, ce_id, session_id, user_id, kind, content, at)
				VALUES ($1, $2, $3, 'u-1', 'prompt', 'old', $4)`, id, id, id, at); err != nil {
				t.Fatal(err)
			}
			if _, err := sq.exec(ctx, `INSERT INTO conversation_sessions (session_id, user_id, turns, first_at, last_at, preview)
				VALUES ($1, 'u-1', 1, $2, $3, 'old')`, id, at, at); err != nil {
				t.Fatal(err)
			}
		}
		mustInsert(t, s, said("s-batch", "u-1", "reply", "new", time.Minute))
		mustFile(t, s, 1)
		if sq.d == dialectSQLite {
			var n int
			if err := sq.queryRow(ctx, `SELECT COUNT(*) FROM conversations WHERE length(first_at) = 30 AND length(last_at) = 30 AND length(question_at) = 30`).Scan(&n); err != nil || n != 2 {
				t.Errorf("%d conversations hold fixed-width times, %v; want 2", n, err)
			}
		}
		for i, want := range []string{"1m0s", "0s"} {
			if got := convDump(t, s)[i]; got.First != "0s" || got.QuestionAt != "0s" || got.Question != "old" || got.Last != want {
				t.Errorf("filed %+v, want its times and question and the last turn at %s", got, want)
			}
		}
	})
}

// TestConversationQuestionCut pins the question a prompt becomes: one line
// of at most 200 bytes from the first 1,024 bytes of the text.
func TestConversationQuestionCut(t *testing.T) {
	cases := []struct {
		name, text, want string
	}{
		{"a short prompt", "Fix the build", "Fix the build"},
		{"lines and tabs become one line", "\n\n  Fix\r\n\tthe   build \u2028now\n", "Fix the build now"},
		{"nothing but white space", " \n\t ", ""},
		{"at the limit", strings.Repeat("a", 200), strings.Repeat("a", 200)},
		{"one over it", strings.Repeat("a", 201), strings.Repeat("a", 200)},
		{"the cut would split a character", strings.Repeat("a", 199) + "€b", strings.Repeat("a", 199)},
		{"white space fills the first kilobyte", strings.Repeat(" ", 1024) + "late", ""},
		{"the first kilobyte ends inside a character", strings.Repeat(" ", 1022) + "€€", ""},
		{"a zero byte is dropped", "Fix\x00 it", "Fix it"},
		{"invalid bytes are dropped", "Fix\xff it", "Fix it"},
		{"no space is left at the cut", strings.Repeat("a", 199) + " b", strings.Repeat("a", 199)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := questionOf(tc.text); got != tc.want || !utf8.ValidString(got) || len(got) > questionLen {
				t.Fatalf("questionOf = %q, want %q", got, tc.want)
			}
		})
	}
	// An external turn stores no text, so a zero byte past the preview
	// reaches Postgres through the question alone.
	forEachStore(t, func(t *testing.T, s Store) {
		turn := said("s-1", "u-1", "prompt", strings.Repeat("a ", 101)+"\x00b", 0)
		turn.CEID, turn.ContentHash, turn.BodyExternal, turn.BodyHash = "ce-nul", "sha256:nul", true, "sha256:body"
		mustInsert(t, s, turn)
	})
}

// TestConversationPurge pins what a purge leaves of the conversations: none
// without a session, no byte of a purged question, and the first time and
// the question of what is still stored. It holds for batches of any size.
func TestConversationPurge(t *testing.T) {
	const secret = "SECRET-IN-THE-FIRST-PROMPT"
	external := func(c ConversationTurn) ConversationTurn { c.BodyExternal, c.BodyHash = true, "sha256:body"; return c }
	sub := func(c ConversationTurn) ConversationTurn { c.AgentID = "agent-1"; return c }
	const cut = 10 * time.Minute // the purge deletes every turn before it
	cases := []struct {
		name  string
		turns func(user string) []ConversationTurn
		want  []convRow // without user, harness and claimed, and with recount
	}{
		{"nothing is old enough", func(u string) []ConversationTurn {
			return []ConversationTurn{said("s-a", u, "prompt", "kept", cut)}
		}, []convRow{{ID: "s-a", Question: "kept", QuestionAt: "10m0s", Preview: "kept", First: "10m0s", Last: "10m0s", Sessions: "s-a"}}},
		{"every turn of the only session", func(u string) []ConversationTurn {
			return []ConversationTurn{said("s-a", u, "prompt", secret, 0), said("s-a", u, "reply", "answer", time.Minute)}
		}, nil},
		{"the first question of a session that goes on", func(u string) []ConversationTurn {
			return []ConversationTurn{said("s-a", u, "prompt", secret, 0), sub(said("s-a", u, "prompt", "task", cut)),
				said("s-a", u, "prompt", "third", cut+time.Hour), said("s-a", u, "prompt", "second", cut+time.Minute)}
		}, []convRow{{ID: "s-a", Question: "second", QuestionAt: "11m0s", Preview: "third", First: "10m0s", Last: "1h10m0s", Recount: true, Sessions: "s-a"}}},
		{"the first of two sessions", func(u string) []ConversationTurn {
			return []ConversationTurn{said("s-a", u, "prompt", secret, 0), said("s-b", u, "prompt", "next", cut+time.Minute)}
		}, []convRow{{ID: "s-a", Question: "next", QuestionAt: "11m0s", Preview: "next", First: "11m0s", Last: "11m0s", Recount: true, Sessions: "s-b"}}},
		{"the next question is external and unknown", func(u string) []ConversationTurn {
			return []ConversationTurn{said("s-a", u, "prompt", secret, 0), external(said("s-b", u, "prompt", "next", cut)), said("s-b", u, "prompt", "last", cut+time.Minute)}
		}, []convRow{{ID: "s-a", QuestionAt: "10m0s", Preview: "last", First: "10m0s", Last: "11m0s", Recount: true, Sessions: "s-b"}}},
		{"no question is left", func(u string) []ConversationTurn {
			return []ConversationTurn{said("s-a", u, "prompt", secret, 0), said("s-a", u, "reply", "answer", cut)}
		}, []convRow{{ID: "s-a", Preview: "answer", First: "10m0s", Last: "10m0s", Recount: true, Sessions: "s-a"}}},
		{"an old turn but not the question", func(u string) []ConversationTurn {
			return []ConversationTurn{said("s-a", u, "reply", secret, 0), said("s-a", u, "prompt", "kept", cut)}
		}, []convRow{{ID: "s-a", Question: "kept", QuestionAt: "10m0s", Preview: "kept", First: "10m0s", Last: "10m0s", Recount: true, Sessions: "s-a"}}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		ann := mustUser(t, s, User{Username: "ann-purge"})
		for _, id := range []string{"s-a", "s-b", "s-other"} {
			ses := Session{ID: id, UserID: ann.ID, HarnessName: "codex", Conversation: "c"}
			if id == "s-other" {
				ses.Conversation = "other"
			}
			mustSession(t, s, ses)
		}
		if err := s.SessionCalls().Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		for _, batch := range []int{1, 2, 10_000} {
			for _, tc := range cases {
				t.Run(fmt.Sprintf("%s, batches of %d", tc.name, batch), func(t *testing.T) {
					old := conversationPurgeBatch
					conversationPurgeBatch = batch
					defer func() { conversationPurgeBatch = old }()
					turns := tc.turns(ann.ID)
					mustInsert(t, s, append(turns, said("s-other", ann.ID, "prompt", "untouched", cut+time.Hour))...)
					if _, err := s.SessionCalls().Recount(ctx, 100); err != nil {
						t.Fatal(err)
					}
					want := 0
					for _, turn := range turns {
						if turn.At.Before(convBase.Add(cut)) {
							want++
						}
					}
					if n, err := s.Conversations().PurgeBefore(ctx, convBase.Add(cut)); err != nil || n != int64(want) {
						t.Fatalf("PurgeBefore = %d, %v; want %d", n, err, want)
					}
					got := convDump(t, s)
					for i := range got {
						got[i].User, got[i].Harness, got[i].Claimed = "", "", ""
					}
					other := convRow{ID: "s-other", Question: "untouched", QuestionAt: "1h10m0s", Preview: "untouched", First: "1h10m0s", Last: "1h10m0s", Sessions: "s-other"}
					if wantAll := append(slices.Clone(tc.want), other); !slices.Equal(got, wantAll) {
						t.Errorf("after the purge: %+v\nwant %+v", got, wantAll)
					}
					var left int
					if err := sq.queryRow(ctx, `SELECT COUNT(*) FROM conversations WHERE question LIKE '%SECRET%' OR preview LIKE '%SECRET%'`).Scan(&left); err != nil || left != 0 {
						t.Errorf("%d conversations still hold the purged text, %v", left, err)
					}
					if _, err := s.Conversations().PurgeBefore(ctx, convBase.Add(48*time.Hour)); err != nil {
						t.Fatal(err)
					}
					if got := convDump(t, s); len(got) != 0 {
						t.Fatalf("conversations after a purge of everything = %+v", got)
					}
				})
			}
		}
	})
}

// TestConversationPurgeOfManySessions pins that the question is read again
// from every session of a conversation, also when it has more sessions than a
// statement takes parameters, 32,766 on sqlite and 65,535 on Postgres. One
// user can check in that often under one conversation id, and a purge that
// failed on it would keep the old text of everybody.
func TestConversationPurgeOfManySessions(t *testing.T) {
	const sessions = 66_000
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		ann := mustUser(t, s, User{Username: "ann-many"})
		mustSession(t, s, Session{ID: "s-a", UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
		mustInsert(t, s, said("s-a", ann.ID, "prompt", "the first question", 0), said("s-other", "u-2", "prompt", "of somebody else", time.Minute))
		// The prompts of the others grow older with their number, so the next
		// question is that of the last session and no session before it.
		const series = `WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < $1) `
		later := sq.tArg(convBase.Add(48 * time.Hour))
		fill := func(insert string, args ...any) {
			t.Helper()
			if _, err := sq.exec(ctx, series+insert, append([]any{sessions}, args...)...); err != nil {
				t.Fatal(err)
			}
		}
		fill(`INSERT INTO conversation_sessions (session_id, user_id, turns, first_at, last_at, preview, conversation_id)
			SELECT 'x-' || n, $2, 1, $3, $4, 'p', 's-a' FROM g`, ann.ID, later, later)
		fill(`INSERT INTO conversation_turns (id, ce_id, session_id, user_id, kind, mode, content, content_hash, at)
			SELECT 't-' || n, 'ce-' || n, 'x-' || n, $2, 'prompt', 'verbatim', 'question ' || n, '', $3 FROM g`, ann.ID, later)
		if _, err := sq.exec(ctx, `UPDATE conversation_turns SET at = $1 WHERE id = $2`, sq.tArg(convBase.Add(47*time.Hour)), fmt.Sprint("t-", sessions)); err != nil {
			t.Fatal(err)
		}
		if n, err := s.Conversations().PurgeBefore(ctx, convBase.Add(24*time.Hour)); err != nil || n != 2 {
			t.Fatalf("PurgeBefore = %d, %v; want the two old turns", n, err)
		}
		got, _, err := s.ConversationList().Get(ctx, "s-a")
		if want := fmt.Sprint("question ", sessions); err != nil || got.Question != want {
			t.Errorf("the question is %q, %v; want %q", got.Question, err, want)
		}
	})
}

// TestConversationPurgeOfWhatAnOlderReplicaLeft pins that no text outlives
// its retention after an upgrade with two replicas. The older one purges the
// turns and their summary and knows no conversation, so the next purge here
// takes the row that it left, and only that one.
func TestConversationPurgeOfWhatAnOlderReplicaLeft(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		for _, id := range []string{"s-left", "s-old", "s-young"} {
			at := time.Duration(0)
			if id == "s-young" {
				at = time.Hour
			}
			mustInsert(t, s, said(id, "u-1", "prompt", "text of "+id, at))
		}
		for _, id := range []string{"s-left", "s-young"} {
			for _, query := range []string{`DELETE FROM conversation_turns WHERE session_id = $1`, `DELETE FROM conversation_sessions WHERE session_id = $1`} {
				if _, err := sq.exec(ctx, query, id); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, step := range []struct {
			before time.Duration
			turns  int64
			want   []string
		}{{0, 0, []string{"s-left", "s-old", "s-young"}}, {time.Minute, 1, []string{"s-young"}}, {2 * time.Hour, 0, nil}} {
			n, err := s.Conversations().PurgeBefore(ctx, convBase.Add(step.before))
			if err != nil || n != step.turns {
				t.Fatalf("PurgeBefore %v = %d, %v; want %d", step.before, n, err, step.turns)
			}
			var got []string
			for _, row := range convDump(t, s) {
				got = append(got, row.ID)
			}
			if !slices.Equal(got, step.want) {
				t.Errorf("after the purge before %v these stand: %v, want %v", step.before, got, step.want)
			}
		}
	})
}

// TestConversationReturnsAfterPurge pins a session that speaks again after
// its turns were purged while another session kept the conversation: it
// joins the same one, whose id is its own.
func TestConversationReturnsAfterPurge(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ann := mustUser(t, s, User{Username: "ann-return"})
		for _, id := range []string{"s-a", "s-b"} {
			mustSession(t, s, Session{ID: id, UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
		}
		mustInsert(t, s, said("s-a", ann.ID, "prompt", "old", 0), said("s-b", ann.ID, "prompt", "new", time.Hour))
		if _, err := s.Conversations().PurgeBefore(context.Background(), convBase.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		mustInsert(t, s, said("s-a", ann.ID, "prompt", "back", 2*time.Hour))
		want := convRow{ID: "s-a", User: ann.ID, Harness: "codex", Claimed: "c", Question: "new", QuestionAt: "1h0m0s", Preview: "back",
			First: "1h0m0s", Last: "2h0m0s", Recount: true, Sessions: "s-a s-b"}
		if got := convDump(t, s); len(got) != 1 || got[0] != want {
			t.Fatalf("conversations = %+v, want one %+v", got, want)
		}
	})
}

// TestConversationNoSession pins that a turn that names no session is
// stored and belongs to no conversation, that File does not take it, and
// that a purge deletes it with its summary.
func TestConversationNoSession(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		mustInsert(t, s, said("", "u-1", "prompt", "nowhere", 0), said("s-a", "u-1", "prompt", "somewhere", 0))
		if got := convDump(t, s); len(got) != 1 || got[0].ID != "s-a" {
			t.Fatalf("conversations = %+v, want s-a alone", got)
		}
		mustFile(t, s, 0)
		ctx := context.Background()
		if n, err := s.Conversations().PurgeBefore(ctx, convBase.Add(time.Hour)); err != nil || n != 2 {
			t.Fatalf("PurgeBefore = %d, %v; want 2", n, err)
		}
		if left, err := s.Conversations().ListConversations(ctx, 10); err != nil || len(left) != 0 {
			t.Errorf("after the purge the summaries %+v stand, %v; want none", left, err)
		}
	})
}
