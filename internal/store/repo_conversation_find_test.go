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

// hitNames answers each hit as "conversation: text of its turn".
func hitNames(hits []ConversationHit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.ID+": "+h.Turn.Content)
	}
	return out
}

// TestConversationFind pins what a search matches and in which order: the
// text whatever its case and its wildcards as letters, the hash of a whole
// text, the newest hit of each conversation, and the filters.
func TestConversationFind(t *testing.T) {
	external := func(c ConversationTurn) ConversationTurn { c.BodyExternal, c.BodyHash = true, "sha256:body"; return c }
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		ann, bot := mustUser(t, s, User{Username: "ann-find"}), mustUser(t, s, User{Username: "bot-find", UserType: UserTypeAgent, Sponsor: "carol"})
		mustSession(t, s, Session{ID: "s-1", UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
		mustSession(t, s, Session{ID: "s-2", UserID: ann.ID, HarnessName: "codex", Conversation: "c", Status: SessionClosed})
		mustSession(t, s, Session{ID: "s-3", UserID: bot.ID, HarnessName: "codex", Host: "runner-1", Status: SessionClosed})
		mustInsert(t, s,
			said("s-1", ann.ID, "prompt", "Send the Bank Details", 0), said("s-3", bot.ID, "prompt", "which bank?", time.Minute),
			said("s-2", ann.ID, "reply", "the bank said 100%_done", 2*time.Minute), said("s-3", bot.ID, "reply", "no money", 3*time.Minute),
			external(said("s-3", bot.ID, "reply", "the bank text is elsewhere", 4*time.Minute)), said("s-2", ann.ID, "reply", "École fermée", 5*time.Minute))
		if _, err := s.(*sqlStore).exec(ctx, `UPDATE conversations SET denied = 2, calls = 3 WHERE id = 's-3'`); err != nil {
			t.Fatal(err)
		}
		text := func(q string) ConversationSearch { return ConversationSearch{Substring: q} }
		cases := []struct {
			name string
			f    ConversationFilter
			q    ConversationSearch
			want []string
		}{
			{"a text in two conversations, whatever its case", ConversationFilter{}, text("BANK"), []string{"s-1: the bank said 100%_done", "s-3: which bank?"}},
			{"a text with its own case beyond ASCII", ConversationFilter{}, text("École"), []string{"s-1: École fermée"}},
			{"wildcards are letters", ConversationFilter{}, text("0%_D"), []string{"s-1: the bank said 100%_done"}},
			{"a wildcard alone", ConversationFilter{}, text("%"), []string{"s-1: the bank said 100%_done"}},
			{"a text that is not there", ConversationFilter{}, text("secret"), nil},
			{"no text", ConversationFilter{}, text(""), nil},
			{"the hash of a whole text", ConversationFilter{}, ConversationSearch{ContentHash: "sha256:Send the Bank Details"}, []string{"s-1: Send the Bank Details"}},
			{"the hash of an external text", ConversationFilter{}, ConversationSearch{ContentHash: "sha256:the bank text is elsewhere"}, []string{"s-3: "}},
			{"turns since a time", ConversationFilter{Since: convBase.Add(2 * time.Minute)}, text("bank"), []string{"s-1: the bank said 100%_done"}},
			{"a user", ConversationFilter{UserID: bot.ID}, text("bank"), []string{"s-3: which bank?"}},
			{"a sponsor", ConversationFilter{Sponsor: "carol"}, text("bank"), []string{"s-3: which bank?"}},
			{"a machine", ConversationFilter{Host: "runner-1"}, text("bank"), []string{"s-3: which bank?"}},
			{"a denied call", ConversationFilter{Had: HadDenied}, text("bank"), []string{"s-3: which bank?"}},
			{"a live session", ConversationFilter{Had: HadLive}, text("bank"), []string{"s-1: the bank said 100%_done"}},
			{"an approval", ConversationFilter{Had: HadApproval}, text("bank"), nil},
		}
		for _, tc := range cases {
			hits, next, err := s.ConversationList().Find(ctx, tc.f, tc.q, Cursor{}, 10)
			if err != nil || next != (Cursor{}) {
				t.Errorf("%s: next %+v, %v; want no next page", tc.name, next, err)
			}
			if got := hitNames(hits); !slices.Equal(got, tc.want) {
				t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
			}
		}
		// A hit carries the whole row of its conversation.
		hits, _, err := s.ConversationList().Find(ctx, ConversationFilter{Kind: UserKindAgent}, text("which"), Cursor{}, 10)
		if err != nil || len(hits) != 1 {
			t.Fatalf("Find = %d hits, %v; want 1", len(hits), err)
		}
		sameRows(t, "the conversation of a hit", []Conversation{hits[0].Conversation}, []Conversation{{ID: "s-3", UserID: bot.ID, Username: "bot-find",
			Kind: UserKindAgent, Sponsor: "carol", Harness: "codex", Host: "runner-1", Question: "which bank?", Preview: "the bank text is elsewhere",
			FirstAt: convBase.Add(time.Minute), LastAt: convBase.Add(4 * time.Minute), Calls: 3, Denied: 2}})
		if turn := hits[0].Turn; turn.SessionID != "s-3" || turn.ID == "" || !turn.At.Equal(convBase.Add(time.Minute)) || turn.Kind != "prompt" {
			t.Errorf("the turn of a hit = %+v, want the prompt of s-3", turn)
		}
		if _, _, err := s.ConversationList().Find(ctx, ConversationFilter{}, text("bank"), Cursor{Value: "noon", ID: "t"}, 10); !errors.Is(err, ErrBadCursor) {
			t.Errorf("Find after a value that is no time = %v, want ErrBadCursor", err)
		}
	})
}

// findIn has Find read the turns in slices of first, doubled up to most, for
// no longer than budget, until the test ends.
func findIn(t *testing.T, first, most int, budget time.Duration) {
	t.Helper()
	a, b, c := findSlice, findSliceMost, findBudget
	findSlice, findSliceMost, findBudget = first, most, budget
	t.Cleanup(func() { findSlice, findSliceMost, findBudget = a, b, c })
}

// TestConversationFindWalk pins the pages of a search, whatever slices it
// reads and however soon its time is up. The walk ends and answers every
// conversation. One hit in each, many at one time, gives each once with any
// limit. A conversation with more hits than a page reads does not hide the
// one behind it, and the next page starts where such a page ends.
func TestConversationFindWalk(t *testing.T) {
	walk := func(t *testing.T, s Store, f ConversationFilter, q string, limit int) (pages [][]string) {
		t.Helper()
		var c Cursor
		for range 500 {
			hits, next, err := s.ConversationList().Find(context.Background(), f, ConversationSearch{Substring: q}, c, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(hits) > limit {
				t.Fatalf("a page of %d holds %d hits", limit, len(hits))
			}
			if len(hits) > 0 {
				pages = append(pages, hitNames(hits))
			}
			if next.ID == "" {
				return pages
			}
			if next == c {
				t.Fatalf("the page after %+v names itself as the next one", c)
			}
			c = next
		}
		t.Fatal("the walk does not end")
		return nil
	}
	ways := []struct {
		name        string
		first, most int
		budget      time.Duration
	}{
		{"as in production", findSlice, findSliceMost, findBudget},
		{"slices of one turn", 1, 1, time.Hour},
		{"slices of three that grow to five", 3, 5, time.Hour},
		{"one turn and the time is up", 1, 1, 0},
		{"seven turns and the time is up", 7, 7, 0},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		// 40 conversations with a hit each, nine at one time, and a newer turn
		// that is none.
		var turns []ConversationTurn
		want := map[string]int{}
		for i := range 40 {
			id := fmt.Sprintf("s-%02d", i)
			want[id] = 1
			turns = append(turns, said(id, "u-1", "prompt", "needle", time.Duration(i/9)*time.Minute), said(id, "u-1", "reply", "hay", time.Hour))
		}
		mustInsert(t, s, turns...)
		// 45 hits of one conversation, then one of an older one. A page of 2
		// reads 40 of them.
		turns = nil
		for i := range 45 {
			turns = append(turns, said("s-many", "u-2", "reply", fmt.Sprintf("thread %02d", i), time.Duration(100+i)*time.Minute))
		}
		mustInsert(t, s, append(turns, said("s-behind", "u-2", "reply", "thread", 0))...)
		// Exactly as many as a page reads.
		turns = nil
		for i := range 40 {
			turns = append(turns, said("s-exact", "u-2", "reply", fmt.Sprintf("strand %02d", i), time.Duration(200+i)*time.Minute))
		}
		// A text that is there once, in the oldest turn of all.
		mustInsert(t, s, append(turns, said("s-rare", "u-3", "prompt", "gold", -time.Hour))...)

		for _, way := range ways {
			t.Run(way.name, func(t *testing.T) {
				findIn(t, way.first, way.most, way.budget)
				for _, limit := range []int{1, 2, 7, 40} {
					got := map[string]int{}
					for _, page := range walk(t, s, ConversationFilter{}, "needle", limit) {
						for _, hit := range page {
							got[strings.TrimSuffix(hit, ": needle")]++
						}
					}
					if fmt.Sprint(got) != fmt.Sprint(want) {
						t.Errorf("a walk by %d answers %v, want each once", limit, got)
					}
				}
				for _, tc := range []struct {
					name, text string
					f          ConversationFilter
					want       []string
				}{
					{"a rare text", "GOLD", ConversationFilter{}, []string{"s-rare: gold"}},
					{"a text that is not there", "silver", ConversationFilter{}, nil},
					{"a rare text of its user", "gold", ConversationFilter{UserID: "u-3"}, []string{"s-rare: gold"}},
					{"a rare text of another user", "gold", ConversationFilter{UserID: "u-1"}, nil},
					{"a rare text before the time", "gold", ConversationFilter{Since: convBase}, nil},
				} {
					if got := slices.Concat(walk(t, s, tc.f, tc.text, 2)...); !slices.Equal(got, tc.want) {
						t.Errorf("%s = %q, want %q", tc.name, got, tc.want)
					}
				}
				// With its time up a page ends early, so a conversation comes
				// again with an older turn, and none is left out.
				if way.budget == 0 {
					seen := map[string]bool{}
					for _, hit := range slices.Concat(walk(t, s, ConversationFilter{UserID: "u-2"}, "thread", 2)...) {
						seen[strings.SplitN(hit, ":", 2)[0]] = true
					}
					if len(seen) != 2 || !seen["s-many"] || !seen["s-behind"] {
						t.Errorf("the walk answers %v, want s-many and s-behind", seen)
					}
					return
				}
				if got, want := walk(t, s, ConversationFilter{}, "thread", 2), [][]string{{"s-many: thread 44"}, {"s-many: thread 04", "s-behind: thread"}}; fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("pages = %q, want %q", got, want)
				}
				if got, want := walk(t, s, ConversationFilter{}, "strand", 2), [][]string{{"s-exact: strand 39"}}; fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("pages = %q, want %q", got, want)
				}
			})
		}
	})
}

// TestConversationFindBudget pins what a search answers when its time is up:
// the hits so far and the last turn it read, which need not match. It reads
// one slice in any case, so the walk always moves.
func TestConversationFindBudget(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		findIn(t, 2, 2, 0)
		mustInsert(t, s, said("s-a", "u-1", "prompt", "gold one", 0), said("s-b", "u-1", "prompt", "hay", time.Minute),
			said("s-c", "u-1", "prompt", "hay", 2*time.Minute), said("s-d", "u-1", "prompt", "gold two", 3*time.Minute),
			said("s-e", "u-1", "prompt", "hay", 4*time.Minute))
		var got []string
		var c Cursor
		for range 5 {
			hits, next, err := s.ConversationList().Find(ctx, ConversationFilter{}, ConversationSearch{Substring: "gold"}, c, 5)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprintf("%q then %s", hitNames(hits), next.Value))
			if c = next; c.ID == "" {
				break
			}
		}
		want := []string{
			`["s-d: gold two"] then ` + convBase.Add(3*time.Minute).Format(time.RFC3339Nano),
			`[] then ` + convBase.Add(time.Minute).Format(time.RFC3339Nano),
			`["s-a: gold one"] then `,
		}
		if !slices.Equal(got, want) {
			t.Errorf("pages = %q\nwant %q", got, want)
		}
		// A hash is found by its index, so it has one page.
		hits, next, err := s.ConversationList().Find(ctx, ConversationFilter{}, ConversationSearch{ContentHash: "sha256:gold one"}, Cursor{}, 5)
		if got := hitNames(hits); err != nil || next.ID != "" || !slices.Equal(got, []string{"s-a: gold one"}) {
			t.Errorf("the search by hash = %q then %+v, %v; want s-a alone", got, next, err)
		}
	})
}

// TestConversationTurnPages pins the pages of one conversation: every turn of
// all its sessions once, oldest first, with any limit and equal times, the
// time of the first turn behind each page, and no turn of another one.
func TestConversationTurnPages(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		ann := mustUser(t, s, User{Username: "ann-turns"})
		var turns []ConversationTurn
		var want []string
		for i := range 23 {
			id := fmt.Sprintf("s-%d", i/8)
			if i%8 == 0 {
				mustSession(t, s, Session{ID: id, UserID: ann.ID, HarnessName: "codex", Conversation: "c"})
			}
			text := fmt.Sprintf("turn %02d", i)
			turns, want = append(turns, said(id, ann.ID, "prompt", text, time.Duration(i/4)*time.Second)), append(want, text)
		}
		mustInsert(t, s, append(turns, said("s-other", "u-2", "prompt", "not mine", 0))...)
		for _, limit := range []int{1, 2, 7, 23, 24} {
			var got []string
			var c Cursor
			for range len(want) + 2 {
				page, next, until, err := s.ConversationList().Turns(ctx, "s-0", c, limit)
				if err != nil {
					t.Fatal(err)
				}
				for _, turn := range page {
					got = append(got, turn.Content)
				}
				if last := len(got) == len(want); last != (next.ID == "") || last != until.IsZero() {
					t.Fatalf("by %d, after %d turns: next %+v and until %v", limit, len(got), next, until)
				}
				if next.ID == "" {
					break
				}
				if at := convBase.Add(time.Duration(len(got)/4) * time.Second); !until.Equal(at) {
					t.Fatalf("by %d, after %d turns: until %v, want %v", limit, len(got), until, at)
				}
				c = next
			}
			if !slices.Equal(got, want) {
				t.Errorf("by %d: %q\nwant %q", limit, got, want)
			}
		}
		if page, next, until, err := s.ConversationList().Turns(ctx, "s-none", Cursor{}, 5); err != nil || len(page) != 0 || next.ID != "" || !until.IsZero() {
			t.Errorf("turns of no conversation = %d, %+v, %v, %v; want none", len(page), next, until, err)
		}
		if _, _, _, err := s.ConversationList().Turns(ctx, "s-0", Cursor{Value: "noon", ID: "t"}, 5); !errors.Is(err, ErrBadCursor) {
			t.Errorf("Turns after a value that is no time = %v, want ErrBadCursor", err)
		}
	})
}

// TestConversationTurnsPageBytes pins that a page ends with the turn that
// takes it to ConversationPageBytes of text, and that the next one starts
// after it.
func TestConversationTurnsPageBytes(t *testing.T) {
	const half = ConversationPageBytes / 2
	cases := []struct {
		name  string
		sizes []int // of the turns a, b, c and so on
		want  []string
	}{
		{"one byte under the bound takes one more turn", []int{half, half - 1, half, 1}, []string{"abc until true", "d until false"}},
		{"at the bound", []int{half, half, 1}, []string{"ab until true", "c until false"}},
		{"one turn over the bound", []int{ConversationPageBytes + 1, 1}, []string{"a until true", "b until false"}},
		{"the last turn reaches the bound", []int{half, half}, []string{"ab until false"}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for i, tc := range cases {
			id := fmt.Sprintf("s-%d", i)
			for j, size := range tc.sizes {
				turn := said(id, "u-1", "prompt", strings.Repeat(string(rune('a'+j)), size), time.Duration(j)*time.Minute)
				turn.CEID, turn.ContentHash = fmt.Sprintf("%s-%d", id, j), "sha256:x"
				mustInsert(t, s, turn)
			}
			var got []string
			var c Cursor
			for range 4 {
				page, next, until, err := s.ConversationList().Turns(ctx, id, c, 100)
				if err != nil {
					t.Fatal(err)
				}
				names := ""
				for _, turn := range page {
					names += turn.Content[:1]
				}
				got = append(got, fmt.Sprintf("%s until %v", names, !until.IsZero()))
				if c = next; c.ID == "" {
					break
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s: pages = %q, want %q", tc.name, got, tc.want)
			}
		}
	})
}

// TestConversationOldTimeTextWalk pins that a walk ends and answers each
// turn once when an older strazad stored a time on sqlite as shorter text,
// which is not the text the same time has in a cursor written today.
func TestConversationOldTimeTextWalk(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		mustInsert(t, s, said("s-a", "u-1", "prompt", "word 0", 0))
		for i, at := range []time.Duration{0, 500 * time.Millisecond, 500 * time.Millisecond, time.Second} {
			when := convBase.Add(at)
			var arg any = when
			if sq.d == dialectSQLite {
				arg = when.Format(time.RFC3339Nano)
			}
			id := fmt.Sprintf("old-%d", i)
			if _, err := sq.exec(ctx, `INSERT INTO conversation_turns (id, ce_id, session_id, user_id, kind, content, at)
				VALUES ($1, $2, 's-a', 'u-1', 'prompt', $3, $4)`, id, id, fmt.Sprintf("word %d", i+1), arg); err != nil {
				t.Fatal(err)
			}
		}
		seen := map[string]int{}
		var c Cursor
		for range 8 {
			page, next, _, err := s.ConversationList().Turns(ctx, "s-a", c, 1)
			if err != nil || len(page) != 1 {
				t.Fatalf("Turns = %d, %v; want 1", len(page), err)
			}
			seen[page[0].Content]++
			if c = next; c.ID == "" {
				break
			}
		}
		if len(seen) != 5 || c.ID != "" {
			t.Errorf("the walk read %v and stands at %+v, want five turns once", seen, c)
		}
		for _, slice := range []int{2000, 1, 2} {
			findIn(t, slice, slice, time.Hour)
			c, hits := Cursor{}, 0
			for range 8 {
				page, next, err := s.ConversationList().Find(ctx, ConversationFilter{}, ConversationSearch{Substring: "word"}, c, 1)
				if err != nil {
					t.Fatal(err)
				}
				hits += len(page)
				if c = next; c.ID == "" {
					break
				}
			}
			if hits != 5 || c.ID != "" {
				t.Errorf("the search in slices of %d answered %d hits and stands at %+v, want five", slice, hits, c)
			}
		}
	})
}
