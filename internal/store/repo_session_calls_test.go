package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// callAt is a call of session with its seq as the minutes after convBase.
func callAt(seq int64, session, outcome string) SessionCall {
	return SessionCall{Seq: seq, SessionID: session, At: convBase.Add(time.Duration(seq) * time.Minute), Outcome: outcome}
}

// askAt is an approval request that waits on rule.
func askAt(seq int64, session, rule string) SessionCall {
	c := callAt(seq, session, CallApproval)
	c.Rule = rule
	return c
}

// recountAll recounts until no conversation waits for it.
func recountAll(t *testing.T, s Store) {
	t.Helper()
	for range 100 {
		n, err := s.SessionCalls().Recount(context.Background(), 2)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	t.Fatal("Recount does not come to an end")
}

// storedCounts counts each conversation's calls over session_calls with one
// plain read of both tables, as "id calls denied approvals".
func storedCounts(t *testing.T, s Store) []string {
	t.Helper()
	sq := s.(*sqlStore)
	conv := map[string]string{}
	counts := map[string]*[3]int{}
	rows, err := sq.query(context.Background(), `SELECT session_id, conversation_id FROM conversation_sessions`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var ses, id string
		if err := rows.Scan(&ses, &id); err != nil {
			t.Fatal(err)
		}
		conv[ses], counts[id] = id, &[3]int{}
	}
	_ = rows.Close()
	rows, err = sq.query(context.Background(), `SELECT session_id, outcome FROM session_calls`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ses, outcome string
		if err := rows.Scan(&ses, &outcome); err != nil {
			t.Fatal(err)
		}
		n := counts[conv[ses]]
		if n == nil || outcome == "" {
			continue
		}
		n[0]++
		if outcome == CallDenied {
			n[1]++
		}
		if outcome == CallApproval {
			n[2]++
		}
	}
	var out []string
	for id, n := range counts {
		out = append(out, fmt.Sprint(id, " ", *n))
	}
	slices.Sort(out)
	return out
}

// keptCounts reads the counts of the conversations themselves, in the form
// of storedCounts.
func keptCounts(t *testing.T, s Store) []string {
	t.Helper()
	var out []string
	for _, r := range convDump(t, s) {
		out = append(out, fmt.Sprint(r.ID, " ", [3]int{r.Calls, r.Denied, r.Approvals}))
	}
	return out
}

// TestSessionCallCounts pins the three counts of a conversation in every
// order in which its calls and its sessions can arrive. After the recounts
// they equal a count over the stored calls.
func TestSessionCallCounts(t *testing.T) {
	type world struct {
		t   *testing.T
		s   Store
		seq int64
	}
	turn := func(w *world, session string) {
		w.t.Helper()
		mustInsert(w.t, w.s, said(session, "", "prompt", "hello", 0))
	}
	apply := func(w *world, to int64, answered []int64, calls ...SessionCall) {
		w.t.Helper()
		if err := w.s.SessionCalls().Apply(context.Background(), w.seq, to, calls, answered); err != nil {
			w.t.Fatalf("Apply(%d, %d): %v", w.seq, to, err)
		}
		w.seq = to
	}
	first := []SessionCall{callAt(1, "s-a", CallAllowed), callAt(2, "s-a", CallDenied), callAt(3, "s-a", ""), callAt(4, "s-x", CallAllowed)}
	later := []SessionCall{callAt(5, "s-a", CallDenied), callAt(6, "s-a", CallAllowed)}
	cases := []struct {
		name string
		run  func(w *world)
		want []string
	}{
		{"calls before the session is filed", func(w *world) {
			apply(w, 4, nil, first...)
			apply(w, 6, nil, later...)
			turn(w, "s-a")
		}, []string{"s-a [4 2 0]"}},
		{"calls after it", func(w *world) {
			turn(w, "s-a")
			recountAll(w.t, w.s)
			apply(w, 4, nil, first...)
			apply(w, 6, nil, later...)
		}, []string{"s-a [4 2 0]"}},
		{"half before and half after", func(w *world) {
			apply(w, 4, nil, first...)
			turn(w, "s-a")
			apply(w, 6, nil, later...)
		}, []string{"s-a [4 2 0]"}},
		{"half before and half after a recount", func(w *world) {
			apply(w, 4, nil, first...)
			turn(w, "s-a")
			recountAll(w.t, w.s)
			apply(w, 6, nil, later...)
		}, []string{"s-a [4 2 0]"}},
		{"a request answered in its own page", func(w *world) {
			turn(w, "s-a")
			recountAll(w.t, w.s)
			apply(w, 2, []int64{1}, askAt(1, "s-a", "ask-first"), callAt(2, "s-a", CallApproval))
		}, []string{"s-a [1 0 1]"}},
		{"a request answered in a later page", func(w *world) {
			turn(w, "s-a")
			recountAll(w.t, w.s)
			apply(w, 1, nil, askAt(1, "s-a", "ask-first"))
			if got := keptCounts(w.t, w.s); got[0] != "s-a [1 0 1]" {
				w.t.Errorf("the open request counts as %v, want one approval", got)
			}
			apply(w, 2, []int64{1}, callAt(2, "s-a", CallApproval))
			apply(w, 3, []int64{1}, callAt(3, "s-a", CallAllowed)) // answered already
		}, []string{"s-a [2 0 1]"}},
		{"a request that stays open", func(w *world) {
			apply(w, 1, nil, askAt(1, "s-a", "ask-first"))
			turn(w, "s-a")
		}, []string{"s-a [1 0 1]"}},
		{"a request answered before its session is filed", func(w *world) {
			apply(w, 1, nil, askAt(1, "s-a", "ask-first"))
			apply(w, 2, []int64{1}, callAt(2, "s-a", CallApproval))
			turn(w, "s-a")
		}, []string{"s-a [1 0 1]"}},
		{"a page applied twice", func(w *world) {
			turn(w, "s-a")
			recountAll(w.t, w.s)
			apply(w, 4, nil, first...)
			before := convDump(w.t, w.s)
			if err := w.s.SessionCalls().Apply(context.Background(), 0, 4, first, nil); !errors.Is(err, ErrCallCursorMoved) {
				w.t.Errorf("the second Apply = %v, want ErrCallCursorMoved", err)
			}
			if got := convDump(w.t, w.s); !slices.Equal(got, before) {
				w.t.Errorf("after the second Apply: %+v, want %+v", got, before)
			}
		}, []string{"s-a [2 1 0]"}},
		{"records read again from an earlier cursor", func(w *world) {
			turn(w, "s-a")
			recountAll(w.t, w.s)
			apply(w, 6, []int64{5}, append([]SessionCall{askAt(5, "s-a", "ask"), callAt(6, "s-a", CallApproval)}, first...)...)
			if err := w.s.SessionCalls().Stop(context.Background()); err != nil {
				w.t.Fatal(err)
			}
			if err := w.s.SessionCalls().Start(context.Background(), 1); err != nil {
				w.t.Fatal(err)
			}
			w.seq = 1
			apply(w, 6, []int64{5}, append([]SessionCall{askAt(5, "s-a", "ask"), callAt(6, "s-a", CallApproval)}, first[1:]...)...)
		}, []string{"s-a [3 1 1]"}},
		{"a second session with calls joins", func(w *world) {
			turn(w, "s-a")
			recountAll(w.t, w.s)
			apply(w, 4, nil, first[0], first[1], callAt(4, "s-b", CallDenied))
			turn(w, "s-b")
			apply(w, 6, nil, callAt(5, "s-b", CallAllowed), callAt(6, "s-a", CallAllowed))
		}, []string{"s-a [5 2 0]"}},
		{"three conversations and one without calls", func(w *world) {
			apply(w, 4, nil, first...)
			for _, id := range []string{"s-a", "s-x", "s-y"} {
				turn(w, id)
			}
			apply(w, 6, nil, later...)
		}, []string{"s-a [4 2 0]", "s-x [1 0 0]", "s-y [0 0 0]"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ann := mustUser(t, s, User{Username: "ann-calls"})
				for _, id := range []string{"s-a", "s-b"} {
					mustSession(t, s, Session{ID: id, UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
				}
				if err := s.SessionCalls().Start(context.Background(), 0); err != nil {
					t.Fatal(err)
				}
				w := &world{t: t, s: s}
				tc.run(w)
				recountAll(t, s)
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

// TestSessionCallCursor pins the cursor: absent until Start writes it, not
// moved by a second Start, moved by Apply alone and gone after Stop. Without
// it Apply writes nothing and Recount does nothing.
func TestSessionCallCursor(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		calls := s.SessionCalls()
		at := func(when string, seq int64, found bool) {
			t.Helper()
			if got, ok, err := calls.Cursor(ctx); err != nil || got != seq || ok != found {
				t.Fatalf("%s: Cursor = %d, %v, %v; want %d, %v", when, got, ok, err, seq, found)
			}
		}
		nothing := func(when string) {
			t.Helper()
			var n int
			if err := s.(*sqlStore).queryRow(ctx, `SELECT COUNT(*) FROM session_calls`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%s: %d stored calls, %v; want none", when, n, err)
			}
		}
		mustInsert(t, s, said("s-a", "u-1", "prompt", "hello", 0))
		at("at first", 0, false)
		if err := calls.Apply(ctx, 0, 5, []SessionCall{callAt(1, "s-a", CallAllowed)}, nil); !errors.Is(err, ErrCallCursorMoved) {
			t.Fatalf("Apply without a cursor = %v, want ErrCallCursorMoved", err)
		}
		nothing("without a cursor")
		if n, err := calls.Recount(ctx, 10); err != nil || n != 0 || !convDump(t, s)[0].Recount {
			t.Fatalf("Recount without a cursor = %d, %v; want 0 and the conversation still waiting", n, err)
		}
		if err := calls.Start(ctx, 7); err != nil {
			t.Fatal(err)
		}
		if err := calls.Start(ctx, 99); err != nil {
			t.Fatal(err)
		}
		at("after two starts", 7, true)
		for _, from := range []int64{6, 8} {
			if err := calls.Apply(ctx, from, 9, []SessionCall{callAt(9, "s-a", CallAllowed)}, []int64{1}); !errors.Is(err, ErrCallCursorMoved) {
				t.Fatalf("Apply from %d = %v, want ErrCallCursorMoved", from, err)
			}
		}
		nothing("after a page from elsewhere")
		if err := calls.Apply(ctx, 7, 12, nil, nil); err != nil {
			t.Fatal(err)
		}
		at("after a page without a call", 12, true)
		if n, err := calls.Recount(ctx, 10); err != nil || n != 1 || convDump(t, s)[0].Recount {
			t.Fatalf("Recount = %d, %v; want 1 and nothing waiting", n, err)
		}
		if err := calls.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		at("after Stop", 0, false)
	})
}

// TestSessionCallWaiting pins which requests wait: those with a rule that
// no page answered, made at or after the bound, in chain order.
func TestSessionCallWaiting(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		calls := s.SessionCalls()
		if err := calls.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		late := askAt(2, "s-a", "rule-late")
		late.At = convBase.Add(time.Hour)
		if err := calls.Apply(ctx, 0, 5, []SessionCall{askAt(5, "s-b", "rule-5"), askAt(1, "s-a", "rule-1"), late,
			callAt(3, "s-a", CallAllowed), askAt(4, "s-a", "rule-4")}, []int64{4}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			since time.Time
			want  []int64
		}{{convBase, []int64{1, 2, 5}}, {convBase.Add(time.Minute), []int64{1, 2, 5}}, {convBase.Add(time.Minute + time.Microsecond), []int64{2, 5}}, {convBase.Add(2 * time.Hour), nil}} {
			got, err := calls.Waiting(ctx, tc.since)
			if err != nil {
				t.Fatal(err)
			}
			var seqs []int64
			for _, c := range got {
				seqs = append(seqs, c.Seq)
			}
			if !slices.Equal(seqs, tc.want) {
				t.Errorf("Waiting(%v) = %v, want %v", tc.since, seqs, tc.want)
			}
		}
		got, err := calls.Waiting(ctx, convBase)
		if err != nil {
			t.Fatal(err)
		}
		sameRows(t, "Waiting", got, []SessionCall{askAt(1, "s-a", "rule-1"), late, askAt(5, "s-b", "rule-5")})
		if err := calls.Apply(ctx, 5, 6, nil, []int64{2, 5}); err != nil {
			t.Fatal(err)
		}
		if got, err := calls.Waiting(ctx, convBase); err != nil || len(got) != 1 || got[0].Seq != 1 {
			t.Errorf("Waiting after two answers = %+v, %v; want the request 1", got, err)
		}
	})
}

// TestSessionCallOddText pins that a record with a session or a rule that
// Postgres cannot store, or that is too long for its index, never stops the
// job: such a session is no recorded one, and the rule loses the zero byte.
func TestSessionCallOddText(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		calls := s.SessionCalls()
		mustInsert(t, s, said("s-a", "u-1", "prompt", "hello", 0))
		if err := calls.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := calls.Apply(ctx, 0, 9, []SessionCall{callAt(1, "s-a\x00", CallAllowed), callAt(2, "s-a\xff", CallAllowed),
			callAt(3, strings.Repeat("x", 9000), CallAllowed), askAt(4, "s-a", "rule\x00\xff"), callAt(5, "", CallAllowed)}, nil); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		recountAll(t, s)
		if got := keptCounts(t, s); !slices.Equal(got, []string{"s-a [1 0 1]"}) {
			t.Errorf("counts = %q, want the one call of s-a", got)
		}
		if got, err := calls.Waiting(ctx, convBase); err != nil || len(got) != 1 || got[0].Rule != "rule\uFFFD" {
			t.Errorf("Waiting = %+v, %v; want the rule without its zero byte", got, err)
		}
	})
}

// TestSessionCallRecords pins the audit records of a conversation: those of
// all its sessions and of no other, in chain order, between two times, by
// pages of the seq.
func TestSessionCallRecords(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		calls := s.SessionCalls()
		ann := mustUser(t, s, User{Username: "ann-records"})
		for _, id := range []string{"s-a", "s-b"} {
			mustSession(t, s, Session{ID: id, UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
		}
		mustInsert(t, s, said("s-a", ann.ID, "prompt", "a", 0), said("s-b", ann.ID, "prompt", "b", time.Second), said("s-c", "u-2", "prompt", "c", 0))
		var page []SessionCall
		for i, ses := range []string{"s-a", "s-c", "", "s-b", "s-a", "s-b"} {
			rec, err := s.Audit().Append(ctx, fmt.Sprintf("ce-%d", i), fmt.Sprintf(`{"type":"straza.audit.tool","n":%d}`, i), "", "h")
			if err != nil || rec.Seq != int64(i+1) {
				t.Fatalf("Append = seq %d, %v; want %d", rec.Seq, err, i+1)
			}
			if ses != "" {
				page = append(page, callAt(rec.Seq, ses, map[bool]string{true: CallAllowed}[i != 4]))
			}
		}
		if err := calls.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := calls.Apply(ctx, 0, 6, page, nil); err != nil {
			t.Fatal(err)
		}
		minute := func(n int) time.Time { return convBase.Add(time.Duration(n) * time.Minute) }
		for _, tc := range []struct {
			name     string
			conv     string
			from, to time.Time
			after    int64
			limit    int
			want     []int64
		}{
			{"every record", "s-a", time.Time{}, time.Time{}, 0, 10, []int64{1, 4, 5, 6}},
			{"the first two", "s-a", time.Time{}, time.Time{}, 0, 2, []int64{1, 4}},
			{"after the second", "s-a", time.Time{}, time.Time{}, 4, 2, []int64{5, 6}},
			{"after the last", "s-a", time.Time{}, time.Time{}, 6, 2, nil},
			{"from a call on", "s-a", minute(4), time.Time{}, 0, 10, []int64{4, 5, 6}},
			{"before a call", "s-a", time.Time{}, minute(5), 0, 10, []int64{1, 4}},
			{"between two", "s-a", minute(4), minute(6), 0, 10, []int64{4, 5}},
			{"another conversation", "s-c", time.Time{}, time.Time{}, 0, 10, []int64{2}},
			{"no conversation", "s-none", time.Time{}, time.Time{}, 0, 10, nil},
		} {
			got, err := calls.Records(ctx, tc.conv, tc.from, tc.to, tc.after, tc.limit)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			var seqs []int64
			for _, r := range got {
				seqs = append(seqs, r.Seq)
				if !r.CallAt.Equal(minute(int(r.Seq))) {
					t.Errorf("%s: record %d has the call at %v, want %v", tc.name, r.Seq, r.CallAt, minute(int(r.Seq)))
				}
				if r.CE != fmt.Sprintf(`{"type":"straza.audit.tool","n":%d}`, r.Seq-1) || r.CEType == nil || *r.CEType != "straza.audit.tool" {
					t.Errorf("%s: record %+v, want the stored one", tc.name, r)
				}
			}
			if !slices.Equal(seqs, tc.want) {
				t.Errorf("%s: %v, want %v", tc.name, seqs, tc.want)
			}
		}
		// Record 3 names no session, so no call of it is stored.
		for _, tc := range []struct {
			after, to int64
			want      []int64
		}{{0, 6, []int64{1, 2, 4, 5, 6}}, {1, 4, []int64{2, 4}}, {2, 3, nil}, {6, 100, nil}} {
			if got, err := calls.Stored(ctx, tc.after, tc.to); err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("Stored(%d, %d) = %v, %v; want %v", tc.after, tc.to, got, err, tc.want)
			}
		}
	})
}

// TestSessionCallPruneRecounts pins that a prune asks for a recount of every
// conversation that loses a call, also when it keeps all of its turns, and
// of no other. The counts are right again after the recount.
func TestSessionCallPruneRecounts(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		old := sessionCallPruneBatch
		sessionCallPruneBatch = 2
		defer func() { sessionCallPruneBatch = old }()
		ctx := context.Background()
		sq := s.(*sqlStore)
		calls := s.SessionCalls()
		mustInsert(t, s, said("s-long", "u-1", "prompt", "go", 0), said("s-long", "u-1", "reply", "done", 9*time.Hour), said("s-new", "u-1", "prompt", "hi", 9*time.Hour))
		var page []SessionCall
		for i := range 7 {
			if _, err := sq.exec(ctx, `INSERT INTO audit_log (seq, ce, prev_hash, hash, created_at, ce_id) VALUES ($1, '{}', '', '', $2, $3)`,
				i+1, sq.tArg(convBase.Add(time.Duration(i)*time.Hour)), fmt.Sprintf("ce-%d", i)); err != nil {
				t.Fatal(err)
			}
			session := "s-long"
			if i == 6 {
				session = "s-new"
			}
			page = append(page, callAt(int64(i+1), session, CallDenied))
		}
		if err := calls.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := calls.Apply(ctx, 0, 7, page, nil); err != nil {
			t.Fatal(err)
		}
		recount := func(want int) {
			t.Helper()
			if n, err := calls.Recount(ctx, 100); err != nil || n != want {
				t.Fatalf("Recount = %d, %v; want %d", n, err, want)
			}
		}
		recount(2) // both were filed with calls to be read
		if n, err := calls.Prune(ctx, convBase.Add(5*time.Hour)); err != nil || n != 5 {
			t.Fatalf("Prune = %d, %v; want 5", n, err)
		}
		recount(1)
		for id, want := range map[string]int{"s-long": 1, "s-new": 1} {
			if c, _, err := s.ConversationList().Get(ctx, id); err != nil || c.Calls != want || c.Denied != want {
				t.Errorf("%s counts %d calls and %d denied, %v; want %d", id, c.Calls, c.Denied, err, want)
			}
		}
	})
}

// TestSessionCallPrune pins what a prune deletes: the calls whose record
// was chained before the time, whatever time the call itself names.
func TestSessionCallPrune(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		old := sessionCallPruneBatch
		sessionCallPruneBatch = 2
		defer func() { sessionCallPruneBatch = old }()
		ctx := context.Background()
		sq := s.(*sqlStore)
		calls := s.SessionCalls()
		if n, err := calls.Prune(ctx, convBase); err != nil || n != 0 {
			t.Fatalf("Prune of an empty log = %d, %v; want 0", n, err)
		}
		var page []SessionCall
		for i := range 8 {
			if _, err := sq.exec(ctx, `INSERT INTO audit_log (seq, ce, prev_hash, hash, created_at, ce_id) VALUES ($1, '{}', '', '', $2, $3)`,
				i+1, sq.tArg(convBase.Add(time.Duration(i)*time.Hour)), fmt.Sprintf("ce-%d", i)); err != nil {
				t.Fatal(err)
			}
			c := callAt(int64(i+1), "s-a", CallAllowed)
			c.At = convBase.Add(time.Duration(-i) * time.Hour)
			page = append(page, c)
		}
		if err := calls.Start(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := calls.Apply(ctx, 0, 8, page, nil); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			before  time.Duration
			n, left int64
		}{{0, 0, 8}, {5 * time.Hour, 5, 3}, {5 * time.Hour, 0, 3}, {100 * time.Hour, 3, 0}} {
			n, err := calls.Prune(ctx, convBase.Add(step.before))
			if err != nil || n != step.n {
				t.Fatalf("Prune before %v = %d, %v; want %d", step.before, n, err, step.n)
			}
			var left int64
			if err := sq.queryRow(ctx, `SELECT COUNT(*) FROM session_calls`).Scan(&left); err != nil || left != step.left {
				t.Fatalf("after Prune before %v: %d calls, %v; want %d", step.before, left, err, step.left)
			}
		}
	})
}
