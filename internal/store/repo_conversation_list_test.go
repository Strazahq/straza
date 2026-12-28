package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// listWorld is the data of the list tests as plain Go values: what the
// tables hold, and what every read is compared with.
type listWorld struct {
	convs []Conversation
	users map[string]User // by id; the user of some conversations is missing
}

// seedWorld fills the tables with conversations of people, agents, services,
// a removed user and a user whose row is gone, many of them with equal
// times, and answers them as Go values.
func seedWorld(t *testing.T, s Store) listWorld {
	t.Helper()
	ctx := context.Background()
	sq := s.(*sqlStore)
	w := listWorld{users: map[string]User{}}
	var ids []string
	for _, u := range []User{
		{Username: "ada", Display: "Ada Vale", UserType: UserTypeHuman},
		{Username: "carol", Display: "Carol of Ops"},
		{Username: "agent-one", UserType: UserTypeAgent, Sponsor: "carol", SwarmID: "invoices"},
		{Username: "agent-two", UserType: UserTypeAgent, Sponsor: "carol", SwarmID: "claims"},
		{Username: "agent-three", UserType: UserTypeAgent, Sponsor: "ada"},
		{Username: "agent-four", Attrs: `{"kind":"nhi"}`, SwarmID: "claims"},
		{Username: "nightly", UserType: UserTypeService},
		{Username: "removed", UserType: UserTypeAgent, Sponsor: "carol", SwarmID: "invoices"},
	} {
		made := mustUser(t, s, u)
		w.users[made.ID] = made
		ids = append(ids, made.ID)
	}
	if _, err := s.Users().SoftDelete(ctx, ids[len(ids)-1], nil); err != nil {
		t.Fatal(err)
	}
	ids = append(ids, "u-gone")
	harnesses, hosts := []string{"claude-code", "codex", ""}, []string{"runner-1", "runner-2", "laptop-9", ""}
	folders := []string{"~/invoices", "~/Claims", ""}
	for i := range 120 {
		uid := ids[(i*7+i/9)%len(ids)]
		c := Conversation{ID: fmt.Sprintf("conv-%03d", (i*37)%120), UserID: uid, Harness: harnesses[i%3], Host: hosts[(i/2)%4], Folder: folders[(i/5)%3],
			Question: fmt.Sprintf("question %d", i), Preview: fmt.Sprintf("preview %d", i),
			FirstAt: convBase.Add(-time.Duration(i) * time.Hour), LastAt: convBase.Add(-time.Duration(i/3) * time.Hour)}
		if i%6 == 0 {
			c.Question = ""
		}
		c.Calls = i % 5
		if i%5 > 2 {
			c.Denied = i % 3
		}
		if i%7 == 6 {
			c.Approvals = 1 + i%2
		}
		u, known := w.users[uid]
		c.Kind = UserKindPerson
		if known {
			c.Username, c.Kind, c.Sponsor, c.Swarm = u.Username, u.Kind(), u.Sponsor, u.SwarmID
			c.Live = i%11 == 0
		}
		w.convs = append(w.convs, c)
		if _, err := sq.exec(ctx, `INSERT INTO conversations (id, user_id, harness, host, folder, question, preview, first_at, last_at, calls, denied, approvals, recount)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, FALSE)`, c.ID, c.UserID, c.Harness, c.Host, c.Folder, c.Question, c.Preview,
			sq.tArg(c.FirstAt), sq.tArg(c.LastAt), c.Calls, c.Denied, c.Approvals); err != nil {
			t.Fatal(err)
		}
		// Every conversation has a closed session, and a live one an active
		// session beside it.
		for _, status := range []string{SessionClosed, SessionActive} {
			if status == SessionActive && !c.Live {
				continue
			}
			id := c.ID + "-" + status
			if known {
				mustSession(t, s, Session{ID: id, UserID: uid, Status: status})
			}
			if _, err := sq.exec(ctx, `INSERT INTO conversation_sessions (session_id, user_id, turns, first_at, last_at, preview, conversation_id)
				VALUES ($1, $2, 1, $3, $4, '', $5)`, id, uid, sq.tArg(c.FirstAt), sq.tArg(c.LastAt), c.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	return w
}

// had says whether a row with these sums holds under a Had word.
func had(word string, live bool, denied, approvals int) bool {
	switch word {
	case HadLive:
		return live
	case HadDenied:
		return denied > 0
	case HadApproval:
		return approvals > 0
	}
	return true
}

// kept answers the conversations under f with f.Had ignored, the newest
// activity first and then the higher id.
func (w listWorld) kept(f ConversationFilter) []Conversation {
	holds := func(text, part string) bool { return strings.Contains(strings.ToLower(text), strings.ToLower(part)) }
	var out []Conversation
	for _, c := range w.convs {
		bare := (!strings.Contains(f.None, "sponsor") || c.Sponsor == "") && (!strings.Contains(f.None, "swarm") || c.Swarm == "")
		if !f.Since.IsZero() && c.LastAt.Before(f.Since) || f.UserID != "" && c.UserID != f.UserID ||
			f.Kind != "" && c.Kind != f.Kind || f.Sponsor != "" && c.Sponsor != f.Sponsor || f.Swarm != "" && c.Swarm != f.Swarm ||
			f.None != "" && (c.Kind == UserKindPerson || !bare) ||
			f.Harness != "" && c.Harness != f.Harness || f.Host != "" && c.Host != f.Host || f.Folder != "" && c.Folder != f.Folder ||
			f.Name != "" && !holds(c.Username, f.Name) && (!f.Display || !holds(w.users[c.UserID].Display, f.Name)) {
			continue
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Conversation) int { return cmp.Or(b.LastAt.Compare(a.LastAt), cmp.Compare(b.ID, a.ID)) })
	return out
}

func (w listWorld) page(f ConversationFilter) []Conversation {
	return slices.DeleteFunc(w.kept(f), func(c Conversation) bool { return !had(f.Had, c.Live, c.Denied, c.Approvals) })
}

// userRows sums the conversations under f by user, f.Had ignored, the
// newest activity first and then the higher id.
func (w listWorld) userRows(f ConversationFilter) []ConversationUser {
	var out []ConversationUser
	at := map[string]int{}
	hosts := map[string]map[string]bool{}
	for _, c := range w.kept(f) {
		i, ok := at[c.UserID]
		if !ok {
			i = len(out)
			at[c.UserID], hosts[c.UserID] = i, map[string]bool{}
			out = append(out, ConversationUser{UserID: c.UserID, Username: c.Username, Kind: c.Kind, Sponsor: c.Sponsor, Swarm: c.Swarm,
				Host: c.Host, Latest: cmp.Or(c.Question, c.Preview), LastAt: c.LastAt})
		}
		u := &out[i]
		u.Conversations, u.Denied, u.Approvals = u.Conversations+1, u.Denied+c.Denied, u.Approvals+c.Approvals
		u.Live = u.Live || c.Live
		if c.Host != "" {
			hosts[c.UserID][c.Host] = true
		}
		u.Hosts = len(hosts[c.UserID])
	}
	slices.SortStableFunc(out, func(a, b ConversationUser) int {
		return cmp.Or(b.LastAt.Compare(a.LastAt), cmp.Compare(b.UserID, a.UserID))
	})
	return out
}

func (w listWorld) usersHad(f ConversationFilter) []ConversationUser {
	return slices.DeleteFunc(w.userRows(f), func(u ConversationUser) bool { return !had(f.Had, u.Live, u.Denied, u.Approvals) })
}

func (w listWorld) groups(f ConversationFilter, by string) []ConversationGroup {
	sums := map[[2]string]*ConversationGroup{}
	for _, u := range w.usersHad(f) {
		key := [2]string{u.Sponsor, ""}
		if by == "swarm" {
			key[0] = u.Swarm
		}
		if key[0] == "" {
			key[1] = u.Kind
		}
		g := sums[key]
		if g == nil {
			g = &ConversationGroup{Name: key[0], Kind: key[1]}
			sums[key] = g
		}
		g.Users++
		if u.Live {
			g.Live++
		}
		g.Conversations, g.Denied, g.Approvals = g.Conversations+u.Conversations, g.Denied+u.Denied, g.Approvals+u.Approvals
	}
	var out []ConversationGroup
	for _, g := range sums {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b ConversationGroup) int {
		return cmp.Or(cmp.Compare(b.Conversations, a.Conversations), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})
	return out
}

func (w listWorld) values(f ConversationFilter, field, find string) []ValueCount {
	of := func(c Conversation) string {
		return map[string]string{"sponsor": c.Sponsor, "swarm": c.Swarm, "harness": c.Harness, "host": c.Host, "folder": c.Folder}[field]
	}
	switch field {
	case "sponsor":
		f.Sponsor = ""
	case "swarm":
		f.Swarm = ""
	case "harness":
		f.Harness = ""
	case "host":
		f.Host = ""
	case "folder":
		f.Folder = ""
	}
	switch {
	case f.None == field:
		f.None = ""
	case f.None == "sponsor,swarm" && field == "sponsor":
		f.None = "swarm"
	case f.None == "sponsor,swarm" && field == "swarm":
		f.None = "sponsor"
	}
	n := map[string]int{}
	for _, c := range w.page(f) {
		if v := of(c); v != "" && strings.Contains(strings.ToLower(v), strings.ToLower(find)) {
			n[v]++
		}
	}
	var out []ValueCount
	for v, count := range n {
		out = append(out, ValueCount{v, count})
	}
	slices.SortFunc(out, func(a, b ValueCount) int { return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Value, b.Value)) })
	return out
}

func countHad[T any](rows []T, of func(T) (live bool, denied, approvals int)) HadCounts {
	n := HadCounts{All: len(rows)}
	for _, r := range rows {
		live, denied, approvals := of(r)
		if live {
			n.Live++
		}
		if denied > 0 {
			n.Denied++
		}
		if approvals > 0 {
			n.Approval++
		}
	}
	return n
}

// sameRows compares two lists whose rows hold times by their text.
func sameRows[T any](t *testing.T, what string, got, want []T) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s answers %d rows, want %d", what, len(got), len(want))
		return
	}
	for i := range got {
		if g, w := fmt.Sprintf("%+v", got[i]), fmt.Sprintf("%+v", want[i]); g != w {
			t.Errorf("%s row %d = %s\nwant %s", what, i, g, w)
			return
		}
	}
}

// TestConversationListFilters pins every filter alone and in every pair on
// Page, Counts, Users, UserCounts, Groups and Values against a plain Go
// filter over the same rows, and that the groups sum to the user counts.
func TestConversationListFilters(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		w := seedWorld(t, s)
		list := s.ConversationList()
		byName := map[string]string{}
		for id, u := range w.users {
			byName[u.Username] = id
		}
		type edit struct {
			name string
			set  func(*ConversationFilter)
		}
		singles := []edit{
			{"nothing", func(*ConversationFilter) {}},
			{"since the time of a last turn", func(f *ConversationFilter) { f.Since = convBase.Add(-20 * time.Hour) }},
			{"user", func(f *ConversationFilter) { f.UserID = byName["agent-one"] }},
			{"a user whose row is gone", func(f *ConversationFilter) { f.UserID = "u-gone" }},
			{"kind person", func(f *ConversationFilter) { f.Kind = UserKindPerson }},
			{"kind agent", func(f *ConversationFilter) { f.Kind = UserKindAgent }},
			{"kind service", func(f *ConversationFilter) { f.Kind = UserKindService }},
			{"sponsor", func(f *ConversationFilter) { f.Sponsor = "carol" }},
			{"swarm", func(f *ConversationFilter) { f.Swarm = "claims" }},
			{"no sponsor", func(f *ConversationFilter) { f.None = "sponsor" }},
			{"no swarm", func(f *ConversationFilter) { f.None = "swarm" }},
			{"no sponsor and no swarm", func(f *ConversationFilter) { f.None = "sponsor,swarm" }},
			{"no sponsor, no swarm and denied calls", func(f *ConversationFilter) { f.None, f.Had = "sponsor,swarm", HadDenied }},
			{"harness", func(f *ConversationFilter) { f.Harness = "codex" }},
			{"host", func(f *ConversationFilter) { f.Host = "runner-2" }},
			{"a host that is not there", func(f *ConversationFilter) { f.Host = "nope" }},
			{"folder", func(f *ConversationFilter) { f.Folder = "~/Claims" }},
			{"name, a part of the username", func(f *ConversationFilter) { f.Name = "AGENT-" }},
			{"name, a part of the display name", func(f *ConversationFilter) { f.Name, f.Display = "of ops", true }},
			{"name, a part of the display name that is not asked for", func(f *ConversationFilter) { f.Name = "of ops" }},
			{"name, a part of either", func(f *ConversationFilter) { f.Name, f.Display = "a", true }},
			{"name, a wildcard is a letter", func(f *ConversationFilter) { f.Name = "agent_one" }},
			{"had live", func(f *ConversationFilter) { f.Had = HadLive }},
			{"had denied", func(f *ConversationFilter) { f.Had = HadDenied }},
			{"had approval", func(f *ConversationFilter) { f.Had = HadApproval }},
		}
		for i, one := range singles {
			for _, two := range singles[i:] {
				var f ConversationFilter
				one.set(&f)
				two.set(&f)
				t.Run(one.name+" and "+two.name, func(t *testing.T) {
					for _, few := range []int{200, 0} { // users that Page names one by one
						old := fewUsers
						fewUsers = few
						page, err := list.Page(ctx, f, false, Cursor{}, 1000)
						if fewUsers = old; err != nil {
							t.Fatal(err)
						}
						sameRows(t, "Page", page, w.page(f))
					}
					counts, err := list.Counts(ctx, f)
					if want := countHad(w.kept(f), func(c Conversation) (bool, int, int) { return c.Live, c.Denied, c.Approvals }); err != nil || counts != want {
						t.Errorf("Counts = %+v, %v; want %+v", counts, err, want)
					}

					users, err := list.Users(ctx, f, Sort{Key: "last"}, UserCursor{}, 1000)
					if err != nil {
						t.Fatal(err)
					}
					sameRows(t, "Users", users, w.usersHad(f))
					userCounts, convs, err := list.UserCounts(ctx, f)
					wantConvs := 0
					for _, u := range w.usersHad(f) {
						wantConvs += u.Conversations
					}
					if want := countHad(w.userRows(f), func(u ConversationUser) (bool, int, int) { return u.Live, u.Denied, u.Approvals }); err != nil || userCounts != want || convs != wantConvs {
						t.Errorf("UserCounts = %+v, %d conversations, %v; want %+v, %d", userCounts, convs, err, want, wantConvs)
					}

					for _, by := range []string{"sponsor", "swarm"} {
						groups, total, err := list.Groups(ctx, f, by, 500)
						if err != nil || total != len(groups) {
							t.Fatalf("Groups by %s = %d rows of %d, %v", by, len(groups), total, err)
						}
						sameRows(t, "Groups by "+by, groups, w.groups(f, by))
						var sum ConversationGroup
						for _, g := range groups {
							sum.Users, sum.Conversations, sum.Live = sum.Users+g.Users, sum.Conversations+g.Conversations, sum.Live+g.Live
						}
						wantUsers := map[string]int{"": userCounts.All, HadLive: userCounts.Live, HadDenied: userCounts.Denied, HadApproval: userCounts.Approval}[f.Had]
						if sum.Users != wantUsers || sum.Conversations != convs || f.Had == "" && sum.Live != userCounts.Live {
							t.Errorf("Groups by %s sum to %+v, want %d users, %d conversations of %+v", by, sum, wantUsers, convs, userCounts)
						}
					}

					for _, field := range []string{"sponsor", "swarm", "harness", "host", "folder"} {
						for _, find := range []string{"", "A", "_"} {
							values, total, err := list.Values(ctx, f, field, find, 50)
							if err != nil || total != len(values) {
								t.Fatalf("Values of %s = %d rows of %d, %v", field, len(values), total, err)
							}
							sameRows(t, "Values of "+field+" that hold "+strconv.Quote(find), values, w.values(f, field, find))
						}
					}
				})
			}
		}
	})
}

// TestConversationListLimits pins that a limit cuts the groups and the
// values and not their total, and the words the reads refuse.
func TestConversationListLimits(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		w := seedWorld(t, s)
		list := s.ConversationList()
		groups, total, err := list.Groups(ctx, ConversationFilter{}, "sponsor", 2)
		if want := w.groups(ConversationFilter{}, "sponsor"); err != nil || total != len(want) {
			t.Fatalf("Groups = %d of %d, %v; want a total of %d", len(groups), total, err, len(want))
		} else {
			sameRows(t, "Groups cut at 2", groups, want[:2])
		}
		values, total, err := list.Values(ctx, ConversationFilter{}, "host", "", 1)
		if want := w.values(ConversationFilter{}, "host", ""); err != nil || total != len(want) {
			t.Fatalf("Values = %d of %d, %v; want a total of %d", len(values), total, err, len(want))
		} else {
			sameRows(t, "Values cut at 1", values, want[:1])
		}
		if _, err := list.Users(ctx, ConversationFilter{}, Sort{Key: "host"}, UserCursor{}, 5); !errors.Is(err, ErrBadSort) {
			t.Errorf("Users by an unknown key = %v, want ErrBadSort", err)
		}
		for _, key := range []string{"", "last", "conversations", "denied", "approvals"} {
			if _, err := list.Users(ctx, ConversationFilter{}, Sort{Key: key}, UserCursor{Value: "many", ID: "u"}, 5); !errors.Is(err, ErrBadCursor) {
				t.Errorf("Users by %q after a value that does not parse = %v, want ErrBadCursor", key, err)
			}
		}
		if _, err := list.Page(ctx, ConversationFilter{}, false, Cursor{Value: "noon", ID: "c"}, 5); !errors.Is(err, ErrBadCursor) {
			t.Errorf("Page after a value that is no time = %v, want ErrBadCursor", err)
		}
		if _, _, err := list.Groups(ctx, ConversationFilter{}, "host", 5); err == nil {
			t.Error("Groups by host answered, want an error")
		}
		if _, _, err := list.Values(ctx, ConversationFilter{}, "question", "", 5); err == nil {
			t.Error("Values of question answered, want an error")
		}
		for _, f := range []ConversationFilter{{Had: "calls"}, {None: "host"}} {
			if _, err := list.Page(ctx, f, false, Cursor{}, 5); err == nil {
				t.Errorf("Page under %+v answered, want an error", f)
			}
			if _, _, err := list.UserCounts(ctx, f); err == nil {
				t.Errorf("UserCounts under %+v answered, want an error", f)
			}
		}
	})
}

// TestConversationPageWalk pins that a walk through Page answers each
// conversation once, in either order and under a filter, whatever the
// limit, with many equal times in the data.
func TestConversationPageWalk(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		w := seedWorld(t, s)
		for _, f := range []ConversationFilter{{}, {Kind: UserKindAgent, Had: HadDenied}, {Had: HadLive}} {
			for _, asc := range []bool{false, true} {
				want := w.page(f)
				if asc {
					slices.Reverse(want)
				}
				for _, limit := range []int{1, 2, 7} {
					var got []Conversation
					var c Cursor
					for range len(want) + 2 {
						page, err := s.ConversationList().Page(ctx, f, asc, c, limit)
						if err != nil {
							t.Fatal(err)
						}
						if len(page) == 0 {
							break
						}
						got = append(got, page...)
						last := page[len(page)-1]
						c = Cursor{Value: last.LastAt.Format(time.RFC3339Nano), ID: last.ID}
					}
					sameRows(t, fmt.Sprintf("the walk under %+v, oldest first %v, by %d", f, asc, limit), got, want)
				}
			}
		}
	})
}

// TestConversationUsersWalk pins every sort of Users in both directions, its
// ties by the newest activity and then the higher id, and that a walk with
// any limit visits every user once.
func TestConversationUsersWalk(t *testing.T) {
	compares := map[string]func(a, b ConversationUser) int{
		"last":          func(a, b ConversationUser) int { return a.LastAt.Compare(b.LastAt) },
		"name":          func(a, b ConversationUser) int { return cmp.Compare(a.Username, b.Username) },
		"sponsor":       func(a, b ConversationUser) int { return cmp.Compare(a.Sponsor, b.Sponsor) },
		"conversations": func(a, b ConversationUser) int { return cmp.Compare(a.Conversations, b.Conversations) },
		"denied":        func(a, b ConversationUser) int { return cmp.Compare(a.Denied, b.Denied) },
		"approvals":     func(a, b ConversationUser) int { return cmp.Compare(a.Approvals, b.Approvals) },
	}
	values := map[string]func(ConversationUser) string{
		"last":          func(u ConversationUser) string { return u.LastAt.Format(time.RFC3339Nano) },
		"name":          func(u ConversationUser) string { return u.Username },
		"sponsor":       func(u ConversationUser) string { return u.Sponsor },
		"conversations": func(u ConversationUser) string { return strconv.Itoa(u.Conversations) },
		"denied":        func(u ConversationUser) string { return strconv.Itoa(u.Denied) },
		"approvals":     func(u ConversationUser) string { return strconv.Itoa(u.Approvals) },
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		w := seedWorld(t, s)
		// More users whose newest conversations and sums are all alike.
		sq := s.(*sqlStore)
		for i := range 12 {
			c := Conversation{ID: fmt.Sprintf("tie-%02d", i), UserID: fmt.Sprintf("u-tie-%02d", i), Kind: UserKindPerson, FirstAt: convBase, LastAt: convBase}
			w.convs = append(w.convs, c)
			if _, err := sq.exec(ctx, `INSERT INTO conversations (id, user_id, first_at, last_at) VALUES ($1, $2, $3, $4)`,
				c.ID, c.UserID, sq.tArg(c.FirstAt), sq.tArg(c.LastAt)); err != nil {
				t.Fatal(err)
			}
		}
		for key, compare := range compares {
			for _, asc := range []bool{false, true} {
				for _, f := range []ConversationFilter{{}, {Kind: UserKindPerson, Since: convBase.Add(-30 * time.Hour)}} {
					want := w.usersHad(f) // in the order of the ties
					slices.SortStableFunc(want, func(a, b ConversationUser) int {
						if asc {
							return compare(a, b)
						}
						return compare(b, a)
					})
					for _, limit := range []int{1, 2, 7, 100} {
						var got []ConversationUser
						var c UserCursor
						for range len(want) + 2 {
							page, err := s.ConversationList().Users(ctx, f, Sort{Key: key, Asc: asc}, c, limit)
							if err != nil {
								t.Fatal(err)
							}
							if len(page) == 0 {
								break
							}
							got = append(got, page...)
							last := page[len(page)-1]
							c = UserCursor{Value: values[key](last), LastAt: last.LastAt, ID: last.UserID}
						}
						sameRows(t, fmt.Sprintf("users by %s, ascending %v, by %d", key, asc, limit), got, want)
					}
				}
			}
		}
	})
}

// TestConversationGet pins the read of one conversation: by its own id and
// by the id of any of its sessions, with the sessions oldest first, and
// ErrNotFound for an id nothing is recorded under.
func TestConversationGet(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		bot := mustUser(t, s, User{Username: "bot-get", UserType: UserTypeAgent, Sponsor: "carol", SwarmID: "claims"})
		for _, id := range []string{"s-a", "s-b", "s-silent"} {
			mustSession(t, s, Session{ID: id, UserID: bot.ID, HarnessName: "codex", Host: "runner-1", Folder: "~/f", Conversation: "c"})
		}
		mustInsert(t, s, said("s-b", bot.ID, "prompt", "first", 0), said("s-b", bot.ID, "reply", "second", time.Second), said("s-a", bot.ID, "prompt", "third", time.Minute))
		if err := s.Sessions().SetStatus(ctx, "s-b", SessionClosed); err != nil {
			t.Fatal(err)
		}
		want := Conversation{ID: "s-b", UserID: bot.ID, Username: "bot-get", Kind: UserKindAgent, Sponsor: "carol", Swarm: "claims", Harness: "codex", Host: "runner-1",
			Folder: "~/f", Question: "first", Preview: "third", FirstAt: convBase, LastAt: convBase.Add(time.Minute), Live: true}
		sessions := []ConversationSession{{ID: "s-b", FirstAt: convBase, LastAt: convBase.Add(time.Second), Turns: 2},
			{ID: "s-a", FirstAt: convBase.Add(time.Minute), LastAt: convBase.Add(time.Minute), Turns: 1}}
		for _, id := range []string{"s-a", "s-b"} {
			got, ses, err := s.ConversationList().Get(ctx, id)
			if err != nil {
				t.Fatalf("Get(%s): %v", id, err)
			}
			sameRows(t, "Get "+id, []Conversation{got}, []Conversation{want})
			sameRows(t, "the sessions of "+id, ses, sessions)
		}
		for _, id := range []string{"s-silent", "s-none", ""} {
			if c, _, err := s.ConversationList().Get(ctx, id); !errors.Is(err, ErrNotFound) {
				t.Errorf("Get(%q) = %+v, %v; want ErrNotFound", id, c, err)
			}
		}
	})
}

// TestOldestTurn pins the time of the oldest turn, and false for an empty
// store.
func TestOldestTurn(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		if at, ok, err := s.ConversationList().OldestTurn(ctx); err != nil || ok {
			t.Fatalf("OldestTurn of an empty store = %v, %v, %v; want none", at, ok, err)
		}
		mustInsert(t, s, said("s-a", "u-1", "prompt", "late", time.Hour), said("s-b", "u-1", "prompt", "early", 0))
		if at, ok, err := s.ConversationList().OldestTurn(ctx); err != nil || !ok || !at.Equal(convBase) {
			t.Fatalf("OldestTurn = %v, %v, %v; want %v", at, ok, err, convBase)
		}
	})
}
