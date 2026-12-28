package store

import (
	"context"
	"testing"
	"time"
)

// TestConversationsMigration pins migration 58 on both drivers with rows in
// the tables. The move down drops the three tables and the column and keeps
// every session, turn and summary. A session recorded below 58 is in no
// conversation after the move up, which fills nothing in, until File gives
// it one. The way down and up again works a second time.
func TestConversationsMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 58 {
			t.Fatalf("newest migration = %d, want 58 or later", head)
		}
		owner, err := s.Users().Create(ctx, User{Username: "migration-owner"})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
		mkSession := func(id string) {
			t.Helper()
			if _, err := s.Sessions().Create(ctx, Session{ID: id, UserID: owner.ID, HarnessName: "claude-code",
				Host: "build-box-7", Folder: "~/work", Conversation: "conv-" + id}); err != nil {
				t.Fatal(err)
			}
		}
		count := func(query string, want int, args ...any) {
			t.Helper()
			var n int
			if err := sq.queryRow(ctx, query, args...).Scan(&n); err != nil || n != want {
				t.Fatalf("%s = %d, %v; want %d", query, n, err, want)
			}
		}
		down := func() {
			t.Helper()
			for v := head; v >= 58; v-- {
				if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
					t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
				}
			}
			for _, query := range []string{`SELECT id FROM conversations`, `SELECT seq FROM session_calls`,
				`SELECT seq FROM session_calls_cursor`, `SELECT conversation_id FROM conversation_sessions`} {
				if _, err := sq.exec(ctx, query); err == nil {
					t.Errorf("%s still answers after the move down", query)
				}
			}
		}
		up := func() {
			t.Helper()
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(%d) = %d, %v", head, got, err)
			}
			for _, table := range []string{"conversations", "session_calls", "session_calls_cursor"} {
				count(`SELECT COUNT(*) FROM `+table, 0)
			}
		}

		mkSession("at-head")
		if _, err := s.Conversations().InsertBatch(ctx, []ConversationTurn{
			{CEID: "head-1", SessionID: "at-head", UserID: owner.ID, Kind: "prompt", Content: "asked at the head", At: at},
			{CEID: "head-2", SessionID: "at-head", UserID: owner.ID, Kind: "reply", Content: "answered at the head", At: at.Add(time.Minute)},
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.SessionCalls().Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := s.SessionCalls().Apply(ctx, 0, 1, []SessionCall{{Seq: 1, SessionID: "at-head", At: at, Outcome: CallAllowed}}, nil); err != nil {
			t.Fatal(err)
		}

		down()
		mkSession("below")
		if _, err := sq.exec(ctx, `INSERT INTO conversation_turns (id, ce_id, session_id, user_id, kind, content, at)
			VALUES ('turn-below', 'ce-below', 'below', $1, 'prompt', 'asked below 58', $2)`, owner.ID, sq.tArg(at.Add(-time.Hour))); err != nil {
			t.Fatal(err)
		}
		if _, err := sq.exec(ctx, `INSERT INTO conversation_sessions (session_id, user_id, turns, first_at, last_at, preview)
			VALUES ('below', $1, 1, $2, $3, 'asked below 58')`, owner.ID, sq.tArg(at.Add(-time.Hour)), sq.tArg(at.Add(-time.Hour))); err != nil {
			t.Fatal(err)
		}
		count(`SELECT COUNT(*) FROM conversation_turns`, 3)
		count(`SELECT turns FROM conversation_sessions WHERE session_id = 'at-head'`, 2)

		up()
		count(`SELECT COUNT(*) FROM conversation_turns`, 3)
		count(`SELECT COUNT(*) FROM sessions`, 2)
		count(`SELECT COUNT(*) FROM conversation_sessions WHERE conversation_id = ''`, 2)
		if n, err := s.ConversationList().File(ctx, 10); err != nil || n != 2 {
			t.Fatalf("File = %d, %v; want 2", n, err)
		}
		for id, want := range map[string]string{"below": "asked below 58", "at-head": "asked at the head"} {
			if c, _, err := s.ConversationList().Get(ctx, id); err != nil || c.Question != want || c.Host != "build-box-7" || c.UserID != owner.ID {
				t.Errorf("conversation %s after the move up = %+v, %v; want the question %q", id, c, err, want)
			}
		}
		down()
		up()
		count(`SELECT COUNT(*) FROM conversation_sessions WHERE conversation_id = ''`, 2)
	})
}
