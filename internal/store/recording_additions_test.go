package store

import (
	"context"
	"testing"
	"time"
)

// TestSessionConversationRoundTrip pins the conversation of a session: kept
// as given and read back by id, on the lists and on the page, also when two
// people hold one id, and empty for a session that named none.
func TestSessionConversationRoundTrip(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		people := map[string]User{}
		for _, name := range []string{"ann-conversation", "ben-conversation"} {
			u, err := s.Users().Create(ctx, User{Username: name})
			if err != nil {
				t.Fatalf("Users.Create: %v", err)
			}
			people[name] = u
		}
		cases := []struct {
			name, owner, conversation string
		}{
			{"the first session of a conversation", "ann-conversation", "conv-7"},
			{"the next session of the same conversation", "ann-conversation", "conv-7"},
			{"another person's session with the same id", "ben-conversation", "conv-7"},
			{"a session that named none", "ann-conversation", ""},
		}
		type kept struct{ user, conversation string }
		want := map[string]kept{}
		for _, tc := range cases {
			ses, err := s.Sessions().Create(ctx, Session{UserID: people[tc.owner].ID, HarnessName: "claude-code", Conversation: tc.conversation})
			if err != nil {
				t.Fatalf("Create %s: %v", tc.name, err)
			}
			one, err := s.Sessions().GetByID(ctx, ses.ID)
			if err != nil || one.Conversation != tc.conversation || one.UserID != people[tc.owner].ID {
				t.Errorf("%s: GetByID = conversation %q of user %s, %v; want %q of %s", tc.name, one.Conversation, one.UserID, err, tc.conversation, people[tc.owner].ID)
			}
			want[ses.ID] = kept{people[tc.owner].ID, tc.conversation}
		}
		check := func(read string, wantRows int, rows []Session, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", read, err)
			}
			if len(rows) != wantRows {
				t.Errorf("%s answered %d sessions, want %d", read, len(rows), wantRows)
			}
			for _, ses := range rows {
				if got := (kept{ses.UserID, ses.Conversation}); got != want[ses.ID] {
					t.Errorf("%s: session %s = %+v, want %+v", read, ses.ID, got, want[ses.ID])
				}
			}
		}
		list, err := s.Sessions().List(ctx, "")
		check("List", 4, list, err)
		mine, err := s.Sessions().ListByUser(ctx, people["ann-conversation"].ID)
		check("ListByUser", 3, mine, err)
		page, err := s.Sessions().Page(ctx, SessionFilter{Q: "ben-conversation"}, Sort{Key: "user", Asc: true}, Cursor{}, 10)
		check("Page joined on users", 1, page, err)
	})
}

// TestTurnAgentIDAndAnswerAtRoundTrip pins the delegate's id and the place
// of the answer on every read of the turns: two delegates of one type that
// ran at once in one session stay apart, and a turn without either reads
// back empty and 0.
func TestTurnAgentIDAndAnswerAtRoundTrip(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		at := now().Add(-time.Hour)
		turns := []ConversationTurn{
			{CEID: "ra-1", Kind: "prompt", Content: "word: find both", At: at},
			{CEID: "ra-2", Kind: "prompt", AgentType: "researcher", AgentID: "agent-a", Content: "word: task a", At: at.Add(time.Second)},
			{CEID: "ra-3", Kind: "prompt", AgentType: "researcher", AgentID: "agent-b", Content: "word: task b", At: at.Add(time.Second)},
			{CEID: "ra-4", Kind: "reply", AgentType: "researcher", AgentID: "agent-b", Content: "word: report b", At: at.Add(2 * time.Second)},
			{CEID: "ra-5", Kind: "reply", AgentType: "researcher", AgentID: "agent-a", Content: "word: report a", At: at.Add(2 * time.Second)},
			{CEID: "ra-6", Kind: "reply", Content: "word: looking. Both are fine.", AnswerAt: 15, BodyHash: "sha256:body-6", At: at.Add(3 * time.Second)},
		}
		want := map[string]ConversationTurn{}
		for i := range turns {
			turns[i].SessionID, turns[i].UserID, turns[i].Mode, turns[i].ContentHash = "s-ra", "u-ann", "verbatim", "sha256:"+turns[i].CEID
			want[turns[i].CEID] = turns[i]
		}
		if n, err := s.Conversations().InsertBatch(ctx, turns); err != nil || n != len(turns) {
			t.Fatalf("InsertBatch = %d, %v; want %d", n, err, len(turns))
		}
		reads := []struct {
			name string
			read func() ([]ConversationTurn, error)
		}{
			{"ListBySession", func() ([]ConversationTurn, error) { return s.Conversations().ListBySession(ctx, "s-ra", 0) }},
			{"ListRecent", func() ([]ConversationTurn, error) { return s.Conversations().ListRecent(ctx, "", 0) }},
			{"ListRecent of one person", func() ([]ConversationTurn, error) { return s.Conversations().ListRecent(ctx, "u-ann", 0) }},
			{"Search", func() ([]ConversationTurn, error) {
				return s.Conversations().Search(ctx, ConversationSearch{Substring: "word:"})
			}},
		}
		for _, r := range reads {
			got, err := r.read()
			if err != nil || len(got) != len(turns) {
				t.Fatalf("%s = %d turns, %v; want %d", r.name, len(got), err, len(turns))
			}
			for _, g := range got {
				w := want[g.CEID]
				if g.AgentType != w.AgentType || g.AgentID != w.AgentID || g.AnswerAt != w.AnswerAt || g.Content != w.Content || g.BodyHash != w.BodyHash || !g.At.Equal(w.At) {
					t.Errorf("%s: turn %s = type %q id %q answer at %d %q body %q, want %q %q %d %q %q", r.name, g.CEID,
						g.AgentType, g.AgentID, g.AnswerAt, g.Content, g.BodyHash, w.AgentType, w.AgentID, w.AnswerAt, w.Content, w.BodyHash)
				}
			}
		}
	})
}

// TestRecordingAdditionsMigration pins migration 56 on both drivers with
// rows in the tables: the move down drops the four columns and keeps every
// session and every turn, rows written below 56 read back with none of the
// four after the move up, and new rows store all four. An external turn
// keeps its content_hash and loses the name of its body.
func TestRecordingAdditionsMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 56 {
			t.Fatalf("newest migration = %d, want 56 or later", head)
		}
		owner, err := s.Users().Create(ctx, User{Username: "recording-owner"})
		if err != nil {
			t.Fatalf("Users.Create: %v", err)
		}
		write := func(session, ceID string) {
			t.Helper()
			if _, err := s.Sessions().Create(ctx, Session{ID: session, UserID: owner.ID, HarnessName: "claude-code",
				Host: "build-box-7", Conversation: "conv-7"}); err != nil {
				t.Fatalf("Create session %s: %v", session, err)
			}
			if _, err := s.Conversations().Insert(ctx, ConversationTurn{CEID: ceID, SessionID: session, UserID: owner.ID,
				Kind: "reply", Mode: "redact", Content: "Looking. The build is green.", ContentHash: "sha256:" + ceID, Truncated: true,
				AgentType: "researcher", AgentID: "agent-a", AnswerAt: 9, At: now()}); err != nil {
				t.Fatalf("Insert turn %s: %v", ceID, err)
			}
			if _, err := s.Conversations().Insert(ctx, ConversationTurn{CEID: ceID + "-external", SessionID: session + "-external", UserID: owner.ID,
				Kind: "reply", Mode: "redact", ContentHash: "sha256:" + ceID, BodyExternal: true, BodyHash: "sha256:body-of-" + ceID, At: now()}); err != nil {
				t.Fatalf("Insert external turn %s: %v", ceID, err)
			}
		}
		external := func(when, session, ceID, bodyHash string) {
			t.Helper()
			turns, err := s.Conversations().ListBySession(ctx, session+"-external", 0)
			if err != nil || len(turns) != 1 {
				t.Fatalf("%s: %d external turns, %v; want 1", when, len(turns), err)
			}
			if got := turns[0]; !got.BodyExternal || got.BodyHash != bodyHash || got.ContentHash != "sha256:"+ceID || got.Content != "" {
				t.Fatalf("%s: external turn = %+v, want body %q under content hash of %s", when, got, bodyHash, ceID)
			}
		}
		check := func(when, session, conversation, agentID string, answerAt int) {
			t.Helper()
			ses, err := s.Sessions().GetByID(ctx, session)
			if err != nil || ses.Conversation != conversation || ses.Host != "build-box-7" {
				t.Fatalf("%s: session %s = conversation %q on %q, %v; want %q on build-box-7", when, session, ses.Conversation, ses.Host, err, conversation)
			}
			turns, err := s.Conversations().ListBySession(ctx, session, 0)
			if err != nil || len(turns) != 1 {
				t.Fatalf("%s: session %s holds %d turns, %v; want 1", when, session, len(turns), err)
			}
			if got := turns[0]; got.AgentID != agentID || got.AnswerAt != answerAt || got.AgentType != "researcher" ||
				got.Content != "Looking. The build is green." || !got.Truncated || got.Mode != "redact" {
				t.Fatalf("%s: turn of %s = %+v, want its text and type, id %q and answer at %d", when, session, got, agentID, answerAt)
			}
		}
		write("ses-before-down", "ce-before-down")
		check("at the head", "ses-before-down", "conv-7", "agent-a", 9)
		external("at the head", "ses-before-down", "ce-before-down", "sha256:body-of-ce-before-down")

		for v := head; v >= 56; v-- {
			if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
				t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
			}
		}
		for _, col := range [][2]string{{"sessions", "conversation"}, {"conversation_turns", "agent_id"}, {"conversation_turns", "answer_at"}, {"conversation_turns", "body_hash"}} {
			if _, err := sq.exec(ctx, "SELECT "+col[1]+" FROM "+col[0]); err == nil {
				t.Errorf("column %s of %s survived the move down", col[1], col[0])
			}
		}
		var content string
		if err := sq.queryRow(ctx, `SELECT content FROM conversation_turns WHERE ce_id = $1`, "ce-before-down").Scan(&content); err != nil || content != "Looking. The build is green." {
			t.Fatalf("below 56 the turn reads %q, %v; want its text", content, err)
		}
		if _, err := sq.exec(ctx, `INSERT INTO sessions (id, user_id, harness_name, status, started_at, last_seen, host)
			VALUES ($1, $2, 'claude-code', 'active', $3, $4, 'build-box-7')`, "ses-below", owner.ID, sq.tArg(now()), sq.tArg(now())); err != nil {
			t.Fatalf("insert a session below migration 56: %v", err)
		}
		if _, err := sq.exec(ctx, `INSERT INTO conversation_turns (id, ce_id, session_id, user_id, kind, mode, content, truncated, content_hash, agent_type, body_external, at)
			VALUES ('turn-below', 'ce-below', 'ses-below', $1, 'reply', 'redact', 'Looking. The build is green.', $2, 'sha256:below', 'researcher', $3, $4)`,
			owner.ID, true, false, sq.tArg(now())); err != nil {
			t.Fatalf("insert a turn below migration 56: %v", err)
		}
		if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
			t.Fatalf("MigrateTo(%d) = %d, %v", head, got, err)
		}
		check("after the move down and up", "ses-before-down", "", "", 0)
		external("after the move down and up", "ses-before-down", "ce-before-down", "")
		check("after the move up", "ses-below", "", "", 0)
		write("ses-after-up", "ce-after-up")
		check("written after the move up", "ses-after-up", "conv-7", "agent-a", 9)
		external("written after the move up", "ses-after-up", "ce-after-up", "sha256:body-of-ce-after-up")
	})
}
