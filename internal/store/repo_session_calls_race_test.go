package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

// TestRecordingEndsWithItsStrazad pins that each transaction that takes the
// row of a conversation ends when the strazad that runs it goes silent, so a
// node that lost its network does not hold up the recording of the others.
func TestRecordingEndsWithItsStrazad(t *testing.T) {
	forPostgres(t, func(t *testing.T, s Store, sq *sqlStore) {
		ctx := context.Background()
		run := func(query string) {
			t.Helper()
			if _, err := sq.exec(ctx, query); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		run(`CREATE TABLE IF NOT EXISTS idle_seen (name text)`)
		run(`CREATE OR REPLACE FUNCTION see_idle() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN INSERT INTO idle_seen VALUES (current_setting('idle_in_transaction_session_timeout')); RETURN NULL; END $$`)
		run(`CREATE TRIGGER see_idle AFTER INSERT OR UPDATE ON conversations FOR EACH STATEMENT EXECUTE FUNCTION see_idle()`)
		t.Cleanup(func() {
			run(`DROP FUNCTION see_idle() CASCADE`)
			run(`DROP TABLE idle_seen`)
		})
		run(`INSERT INTO audit_log (seq, ce, prev_hash, hash, created_at, ce_id) VALUES (1, '{}', '', '', '2026-01-01T00:00:00Z', 'ce-1')`)
		calls := s.SessionCalls()
		steps := []struct {
			name string
			run  func() (int64, error)
		}{
			{"InsertBatch", func() (int64, error) {
				n, err := s.Conversations().InsertBatch(ctx, []ConversationTurn{said("s-a", "u-1", "prompt", "a", 0), said("s-a", "u-1", "reply", "more", time.Hour),
					said("s-b", "u-1", "prompt", "b", time.Hour)})
				return int64(n), err
			}},
			{"File", func() (int64, error) {
				unfile(t, s)
				run(`DELETE FROM idle_seen`)
				n, err := s.ConversationList().File(ctx, 10)
				return int64(n), err
			}},
			{"Apply", func() (int64, error) {
				if err := calls.Start(ctx, 0); err != nil {
					return 0, err
				}
				return 1, calls.Apply(ctx, 0, 1, []SessionCall{callAt(1, "s-b", CallDenied)}, nil)
			}},
			{"Recount", func() (int64, error) { n, err := calls.Recount(ctx, 10); return int64(n), err }},
			{"Prune", func() (int64, error) { return calls.Prune(ctx, convBase.Add(100*365*24*time.Hour)) }},
			{"PurgeBefore", func() (int64, error) { return s.Conversations().PurgeBefore(ctx, convBase.Add(time.Minute)) }},
		}
		for _, step := range steps {
			if n, err := step.run(); err != nil || n == 0 {
				t.Fatalf("%s = %d, %v; want a change", step.name, n, err)
			}
			seen, err := sq.texts(ctx, sq.db, `DELETE FROM idle_seen RETURNING name`)
			if got := distinct(seen); err != nil || !slices.Equal(got, []string{"1min"}) {
				t.Errorf("%s runs with the bound %v, %v; want 1min", step.name, got, err)
			}
		}
	})
}

// holdCommits makes every transaction that writes a row of table wait at
// its commit, after its last statement, until the answered func runs. It
// answers a second func that waits until want sessions of the database
// stand at a lock, that one or another.
func holdCommits(t *testing.T, sq *sqlStore, table string) (release func(), waiting func(want int)) {
	t.Helper()
	ctx := context.Background()
	conn, err := sq.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run := func(query string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	run(`SELECT pg_advisory_lock(580058)`)
	run(`CREATE OR REPLACE FUNCTION hold_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(580058); RETURN NULL; END $$`)
	run(`CREATE CONSTRAINT TRIGGER hold_commit AFTER INSERT OR UPDATE OR DELETE ON ` + table + ` DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION hold_commit()`)
	open := true
	release = func() {
		if open {
			open = false
			run(`SELECT pg_advisory_unlock(580058)`)
		}
	}
	t.Cleanup(func() {
		release()
		run(`DROP FUNCTION hold_commit() CASCADE`)
		_ = conn.Close()
	})
	return release, func(want int) {
		t.Helper()
		for range 500 {
			var n int
			if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("fewer than %d sessions wait for a lock", want)
	}
}

// TestSessionCallCountsUnderRaces pins on Postgres that no order of two
// open transactions loses a call: one of filing, Apply and Recount stands at
// its commit while the others run. After all of them and one more Recount
// the counts are those of the stored calls.
func TestSessionCallCountsUnderRaces(t *testing.T) {
	ctx := context.Background()
	insert := func(s Store) error {
		_, err := s.Conversations().InsertBatch(ctx, []ConversationTurn{said("s-b", "", "prompt", "second", time.Minute)})
		return err
	}
	file := func(s Store) error { _, err := s.ConversationList().File(ctx, 10); return err }
	apply := func(s Store) error {
		return s.SessionCalls().Apply(ctx, 2, 6, []SessionCall{callAt(3, "s-b", CallDenied), callAt(4, "s-a", CallAllowed), callAt(5, "s-b", CallApproval), callAt(6, "s-b", "")}, nil)
	}
	applyOther := func(s Store) error {
		return s.SessionCalls().Apply(ctx, 2, 6, []SessionCall{callAt(3, "s-b", CallDenied), callAt(5, "s-b", CallApproval)}, nil)
	}
	recount := func(s Store) error { _, err := s.SessionCalls().Recount(ctx, 10); return err }
	prune := func(s Store) error { _, err := s.SessionCalls().Prune(ctx, convBase); return err }
	type step = func(Store) error
	cases := []struct {
		name string
		// joined says that s-b carries the conversation id of s-a.
		joined bool
		// stored says that a turn of s-b waits for File.
		stored bool
		// recounted says that the conversation of s-a waits for no recount.
		recounted bool
		// held stands at its commit because it wrote table, and others run
		// behind it, each on its own connection, in this order.
		held   step
		table  string
		others []step
		want   []string
	}{
		{"a batch files a session of a conversation of its own", false, false, true, insert, "conversations", []step{apply, recount},
			[]string{"s-a [2 0 0]", "s-b [3 1 1]"}},
		{"File does", false, true, true, file, "conversations", []step{apply, recount}, []string{"s-a [2 0 0]", "s-b [3 1 1]"}},
		{"a batch joins a session to a counted conversation", true, false, true, insert, "conversations", []step{applyOther, recount}, []string{"s-a [4 1 1]"}},
		{"File does so", true, true, true, file, "conversations", []step{applyOther, recount}, []string{"s-a [4 1 1]"}},
		{"a batch joins one while its conversation takes a call", true, false, true, insert, "conversations", []step{apply, recount}, []string{"s-a [5 1 1]"}},
		{"File joins one to a conversation that waits for its recount", true, true, false, file, "conversations", []step{apply, recount}, []string{"s-a [5 1 1]"}},
		{"a batch joins one to a conversation that waits for its recount", true, false, false, insert, "conversations", []step{applyOther, recount}, []string{"s-a [4 1 1]"}},
		{"File does so before a page of another session", true, true, false, file, "conversations", []step{applyOther, recount}, []string{"s-a [4 1 1]"}},
		{"Apply is open while a batch files", true, false, true, applyOther, "session_calls_cursor", []step{insert, recount}, []string{"s-a [4 1 1]"}},
		{"Apply is open while File files", true, true, false, applyOther, "session_calls_cursor", []step{file, recount}, []string{"s-a [4 1 1]"}},
		{"Apply holds the conversation that a batch joins", true, false, true, apply, "session_calls_cursor", []step{insert, recount}, []string{"s-a [5 1 1]"}},
		{"Prune is open while a batch files a session that lost its calls", false, false, true, prune, "session_calls", []step{insert, recount},
			[]string{"s-a [0 0 0]", "s-b [0 0 0]"}},
		{"Prune is open while File does", false, true, true, prune, "session_calls", []step{file, recount}, []string{"s-a [0 0 0]", "s-b [0 0 0]"}},
		{"Recount is open while a batch joins", true, false, false, recount, "conversations", []step{insert, apply}, []string{"s-a [5 1 1]"}},
		{"Recount is open while File joins", true, true, false, recount, "conversations", []step{file, apply}, []string{"s-a [5 1 1]"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				sq := s.(*sqlStore)
				if sq.d == dialectSQLite {
					t.Skip("sqlite has one connection, so no two transactions are open at once")
				}
				ann := mustUser(t, s, User{Username: "ann-race"})
				for _, id := range []string{"s-a", "s-b"} {
					ses := Session{ID: id, UserID: ann.ID, HarnessName: "codex", Conversation: "c"}
					if id == "s-b" && !tc.joined {
						ses.Conversation = ""
					}
					mustSession(t, s, ses)
				}
				if tc.stored {
					mustInsert(t, s, said("s-b", ann.ID, "reply", "stored", 2*time.Minute))
					unfile(t, s)
				}
				mustInsert(t, s, said("s-a", ann.ID, "prompt", "first", 0))
				if err := s.SessionCalls().Start(ctx, 0); err != nil {
					t.Fatal(err)
				}
				if err := s.SessionCalls().Apply(ctx, 0, 2, []SessionCall{callAt(1, "s-a", CallAllowed), callAt(2, "s-b", CallAllowed)}, nil); err != nil {
					t.Fatal(err)
				}
				if tc.recounted {
					recountAll(t, s)
				}
				// Prune reads up to which record the calls are old.
				if _, err := sq.exec(ctx, `INSERT INTO audit_log (seq, ce, prev_hash, hash, created_at, ce_id) VALUES (2, '{}', '', '', $1, 'ce-2')`,
					sq.tArg(convBase.Add(-time.Hour))); err != nil {
					t.Fatal(err)
				}

				release, waiting := holdCommits(t, sq, tc.table)
				start := func(run step) chan error {
					done := make(chan error, 1)
					go func() { done <- run(s) }()
					return done
				}
				all := []chan error{start(tc.held)}
				waiting(1)
				for _, run := range tc.others {
					done := start(run)
					// It ends, or it stands at a lock behind the one held.
					select {
					case err := <-done:
						done <- err
					case <-time.After(300 * time.Millisecond):
					}
					all = append(all, done)
				}
				release()
				for i, done := range all {
					select {
					case err := <-done:
						if err != nil {
							t.Fatalf("step %d: %v", i, err)
						}
					case <-time.After(20 * time.Second):
						t.Fatalf("step %d does not end", i)
					}
				}
				if err := recount(s); err != nil {
					t.Fatal(err)
				}
				if got := keptCounts(t, s); !slices.Equal(got, tc.want) {
					t.Errorf("counts = %q, want %q", got, tc.want)
				}
				if got := storedCounts(t, s); !slices.Equal(got, tc.want) {
					t.Errorf("the stored calls count to %q, want %q", got, tc.want)
				}
			})
		})
	}
}
