package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/audit"
)

// TestAuditListFiltered pins the server-side audit narrowing: q is a
// case-insensitive substring over the raw CE text with LIKE metacharacters
// neutralized, effect matches data.effect exactly and excludes rows
// carrying no decision effect, both compose, and both apply BEFORE the
// limit so a page is a page of matches and the seq cursor walks matches.
// Filtering after the fetch would make "what was denied yesterday"
// unanswerable past the fetched window.
func TestAuditListFiltered(t *testing.T) {
	forEachStore(t, testAuditListFiltered)
}

func testAuditListFiltered(t *testing.T, s Store) {
	ctx := context.Background()

	seed := []struct{ id, ce string }{
		{"ce-f-1", `{"id":"ce-f-1","type":"straza.audit.tool","data":{"command":"kubectl GET pods","effect":"allow"}}`},
		{"ce-f-2", `{"id":"ce-f-2","type":"straza.audit.tool","data":{"command":"rm -rf /tmp/x","effect":"deny"}}`},
		{"ce-f-3", `{"id":"ce-f-3","type":"straza.identity.updated","data":{"action":"approver-enroll"}}`},
		{"ce-f-4", `{"id":"ce-f-4","type":"straza.audit.mcp","data":{"toolName":"straza__approval_await","effect":"deny"}}`},
		{"ce-f-5", `{"id":"ce-f-5","type":"straza.audit.tool","data":{"command":"rm -rf /tmp/y","effect":"deny"}}`},
	}
	prev := audit.Genesis
	seqs := map[string]int64{}
	for _, row := range seed {
		rec, err := s.Audit().Append(ctx, row.id, row.ce, prev, "h-"+row.id)
		if err != nil {
			t.Fatal(err)
		}
		prev = "h-" + row.id
		seqs[row.id] = rec.Seq
	}

	list := func(f AuditFilter, after int64, limit int) []AuditRecord {
		t.Helper()
		out, err := s.Audit().ListFiltered(ctx, f, after, limit)
		if err != nil {
			t.Fatalf("ListFiltered(%+v): %v", f, err)
		}
		return out
	}
	ids := func(recs []AuditRecord) []string {
		var out []string
		for _, r := range recs {
			for _, row := range seed {
				if seqs[row.id] == r.Seq {
					out = append(out, row.id)
				}
			}
		}
		return out
	}
	wantIDs := func(got []AuditRecord, want ...string) {
		t.Helper()
		g := ids(got)
		if len(g) != len(want) {
			t.Fatalf("got %v, want %v", g, want)
		}
		for i := range want {
			if g[i] != want[i] {
				t.Fatalf("got %v, want %v", g, want)
			}
		}
	}

	// q is a case-insensitive substring over the raw CE text.
	wantIDs(list(AuditFilter{Q: "RM -RF"}, 0, 10), "ce-f-2", "ce-f-5")

	// LIKE metacharacters in the needle mean themselves: "rm_-rf" is NOT
	// "rm" + any character + "-rf", so it matches nothing.
	wantIDs(list(AuditFilter{Q: "rm_-rf"}, 0, 10))

	// The literal double underscore still matches (escaped, not wildcard).
	wantIDs(list(AuditFilter{Q: "straza__approval_await"}, 0, 10), "ce-f-4")

	// effect narrows to data.effect; the no-effect identity row is excluded
	// from BOTH values, never coerced into either.
	wantIDs(list(AuditFilter{Effect: "allow"}, 0, 10), "ce-f-1")
	wantIDs(list(AuditFilter{Effect: "deny"}, 0, 10), "ce-f-2", "ce-f-4", "ce-f-5")

	// q and effect compose (AND).
	wantIDs(list(AuditFilter{Q: "rm -rf", Effect: "deny"}, 0, 10), "ce-f-2", "ce-f-5")
	wantIDs(list(AuditFilter{Q: "kubectl", Effect: "deny"}, 0, 10))

	// Filters apply BEFORE the limit, and the seq cursor walks MATCHES: a
	// limit-1 page returns one match, and paging after it skips the
	// non-matching rows without consuming the page.
	first := list(AuditFilter{Effect: "deny"}, 0, 1)
	wantIDs(first, "ce-f-2")
	wantIDs(list(AuditFilter{Effect: "deny"}, first[0].Seq, 10), "ce-f-4", "ce-f-5")

	// ListRecentFiltered is the newest-first window of MATCHES.
	recent, err := s.Audit().ListRecentFiltered(ctx, AuditFilter{Effect: "deny"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(recent, "ce-f-5", "ce-f-4")

	// The zero filter narrows nothing (List equivalence).
	if got := list(AuditFilter{}, 0, 100); len(got) != len(seed) {
		t.Fatalf("zero filter returned %d rows, want %d", len(got), len(seed))
	}
}

// TestAuditListFilteredOverANULRecord pins that a record whose JSON held a
// NUL escape, in a key or in a value, does not stop a filtered list. The
// outbox write spells the escape as text, so Postgres can cast every chained
// row to jsonb, the user and effect filters answer over it, and q finds the
// text.
func TestAuditListFilteredOverANULRecord(t *testing.T) {
	forEachStore(t, testAuditListFilteredOverANULRecord)
}

func testAuditListFilteredOverANULRecord(t *testing.T, s Store) {
	ctx := context.Background()
	one := OutboxEvent{Subject: "straza.audit.tool", CE: `{"id":"ce-n-1","type":"straza.audit.tool","data":{"user":"u-joe","command":"ls\u0000-la","k\u0000ey":"v","effect":"deny"}}`}
	if _, err := s.Outbox().Insert(ctx, one); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Outbox().InsertBatch(ctx, []OutboxEvent{
		{Subject: "straza.audit.tool", CE: `{"id":"ce-n-2","type":"straza.audit.tool","data":{"user":"u-kim","command":"ls","effect":"allow"}}`},
		{Subject: "straza.audit.tool", CE: `{"id":"ce-n-3","type":"straza.audit.tool","data":{"user":"u-kim","command":"\u0000","effect":"allow"}}`},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Outbox().ListUnpublished(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	// The rows are chained as the audit consumer chains what the relay
	// published, byte for byte.
	events := make([]ChainEvent, len(rows))
	for i, r := range rows {
		var head struct{ ID string }
		_ = json.Unmarshal([]byte(r.CE), &head)
		events[i] = ChainEvent{CEID: head.ID, CE: r.CE}
	}
	if n, err := s.Audit().AppendChained(ctx, events, audit.Genesis, audit.Link); err != nil || n != 3 {
		t.Fatalf("chained %d of 3 records: %v", n, err)
	}
	tests := []struct {
		name   string
		filter AuditFilter
		recent bool
		want   []string
	}{
		{"effect deny", AuditFilter{Effect: "deny"}, false, []string{"ce-n-1"}},
		{"effect allow", AuditFilter{Effect: "allow"}, false, []string{"ce-n-2", "ce-n-3"}},
		{"user", AuditFilter{UserID: "u-joe", Username: "joe"}, false, []string{"ce-n-1"}},
		{"user and effect", AuditFilter{UserID: "u-kim", Username: "kim", Effect: "allow"}, false, []string{"ce-n-2", "ce-n-3"}},
		{"newest window by user", AuditFilter{UserID: "u-kim", Username: "kim"}, true, []string{"ce-n-3", "ce-n-2"}},
		{"q finds the text a NUL left", AuditFilter{Q: `\u0000`}, false, []string{"ce-n-1", "ce-n-3"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []AuditRecord
			var err error
			if tt.recent {
				got, err = s.Audit().ListRecentFiltered(ctx, tt.filter, 10)
			} else {
				got, err = s.Audit().ListFiltered(ctx, tt.filter, 0, 10)
			}
			if err != nil {
				t.Fatalf("the filtered list failed over a record that held a NUL: %v", err)
			}
			ids := []string{}
			for _, r := range got {
				var ce map[string]any
				if err := json.Unmarshal([]byte(r.CE), &ce); err != nil || holdsNUL(ce) {
					t.Fatalf("chained record %s does not parse or still decodes to a NUL: %v", r.CE, err)
				}
				ids = append(ids, ce["id"].(string))
			}
			if strings.Join(ids, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("got %v, want %v", ids, tt.want)
			}
		})
	}
}

// TestAuditListFilteredOverAnOldNULRecord pins that the user and effect
// filters read past a record that holds a NUL escape on the chain itself, as
// a server that did not yet spell the escape as text wrote it. The record is
// found like any other, the text that only looks like the escape changes
// nothing, and every record comes back byte for byte, because the chain
// hash covers its bytes.
func TestAuditListFilteredOverAnOldNULRecord(t *testing.T) {
	forEachStore(t, testAuditListFilteredOverAnOldNULRecord)
}

func testAuditListFilteredOverAnOldNULRecord(t *testing.T, s Store) {
	ctx := context.Background()
	seed := []struct{ id, ce string }{
		{"one", `{"id":"one","type":"straza.audit.tool","data":{"user":"u-joe","command":"ls\u0000-la","effect":"deny"}}`},
		{"in-a-key", `{"id":"in-a-key","type":"straza.audit.tool","data":{"user":"u-joe","k\u0000ey":"v","effect":"allow"}}`},
		{"run", `{"id":"run","type":"straza.audit.tool","data":{"user":"u-joe","command":"\u0000\u0000\u0000","effect":"deny"}}`},
		{"after-backslashes", `{"id":"after-backslashes","type":"straza.audit.tool","data":{"user":"u-joe","command":"C:\\\u0000 \\\\\u0000","effect":"allow"}}`},
		{"text", `{"id":"text","type":"straza.audit.tool","data":{"user":"u-joe","command":"\\u0000 \\\\u0000","effect":"deny"}}`},
		{"listed", `{"id":"listed","type":"straza.audit.admin","data":{"action":"transcripts.list","actor":"dana\u0000","actorId":"u-dana","users":["u-\u0000","u-joe"]}}`},
		{"plain", `{"id":"plain","type":"straza.audit.tool","data":{"user":"u-kim","command":"ls","effect":"allow"}}`},
	}
	events, text := make([]ChainEvent, len(seed)), map[string]string{}
	for i, row := range seed {
		if !json.Valid([]byte(row.ce)) {
			t.Fatalf("seed %s is no JSON", row.id)
		}
		events[i], text[row.id] = ChainEvent{CEID: row.id, CE: row.ce}, row.ce
	}
	if n, err := s.Audit().AppendChained(ctx, events, audit.Genesis, audit.Link); err != nil || n != len(seed) {
		t.Fatalf("chained %d of %d records: %v", n, len(seed), err)
	}
	for _, tc := range []struct {
		name   string
		filter AuditFilter
		want   string
	}{
		{"by user", AuditFilter{UserID: "u-joe", Username: "joe"}, "one,in-a-key,run,after-backslashes,text,listed"},
		{"by another user", AuditFilter{UserID: "u-kim", Username: "kim"}, "plain"},
		{"by effect deny", AuditFilter{Effect: "deny"}, "one,run,text"},
		{"by effect allow", AuditFilter{Effect: "allow"}, "in-a-key,after-backslashes,plain"},
		{"by user and effect", AuditFilter{UserID: "u-joe", Username: "joe", Effect: "deny"}, "one,run,text"},
	} {
		for _, recent := range []bool{false, true} {
			got, err := s.Audit().ListFiltered(ctx, tc.filter, 0, 10)
			if recent {
				got, err = s.Audit().ListRecentFiltered(ctx, tc.filter, 10)
				slices.Reverse(got)
			}
			if err != nil {
				t.Errorf("%s, newest first %v: the filtered list failed over a chained NUL: %v", tc.name, recent, err)
				continue
			}
			var ids []string
			for _, rec := range got {
				var head struct{ ID string }
				_ = json.Unmarshal([]byte(rec.CE), &head)
				if ids = append(ids, head.ID); rec.CE != text[head.ID] {
					t.Errorf("%s: record %s reads %s, want its chained bytes %s", tc.name, head.ID, rec.CE, text[head.ID])
				}
			}
			if g := strings.Join(ids, ","); g != tc.want {
				t.Errorf("%s, newest first %v: found %q, want %q", tc.name, recent, g, tc.want)
			}
		}
	}
}

// TestAuditListFilteredByUser pins the user narrowing behind audit tail
// --user: a principal's rows match on data.user and data.userId, and on
// data.actorId and data.actor of a straza.audit.admin record only, so an
// older uploaded record that carries a forged actor is not found under that
// name. An admin record made about the principal matches too, and so do a lock,
// an unlock and a bulk end of sessions, which name the principal by id or by
// name as data.target alone. The target of any other record names no person.
// The filter lands before the limit so a quiet user's records are not pushed
// out of the newest window by busier users, and the unresolved spelling still
// matches the actor and the target of a bulk end of sessions.
func TestAuditListFilteredByUser(t *testing.T) {
	forEachStore(t, testAuditListFilteredByUser)
}

func testAuditListFilteredByUser(t *testing.T, s Store) {
	ctx := context.Background()
	seed := []struct{ id, ce string }{
		{"ce-u-1", `{"id":"ce-u-1","type":"straza.audit.tool","data":{"user":"u-joe","command":"ls","effect":"allow"}}`},
		{"ce-u-2", `{"id":"ce-u-2","type":"straza.identity.updated","data":{"user":"u-joe","action":"user.killed"}}`},
		{"ce-u-3", `{"id":"ce-u-3","type":"straza.audit.admin","data":{"actor":"joe","actorId":"u-joe","action":"roles.assign"}}`},
		{"ce-u-4", `{"id":"ce-u-4","type":"straza.audit.tool","data":{"user":"u-kim","command":"ls","effect":"allow"}}`},
		{"ce-u-5", `{"id":"ce-u-5","type":"straza.audit.tool","data":{"user":"u-kim","command":"ls","effect":"allow"}}`},
		{"ce-u-6", `{"id":"ce-u-6","type":"straza.audit.tool","data":{"user":"u-kim","command":"ls","effect":"deny"}}`},
		{"ce-u-7", `{"id":"ce-u-7","type":"straza.audit.authn","data":{"action":"session.end","outcome":"lifetime-closed","userId":"u-joe"}}`},
		{"ce-u-8", `{"id":"ce-u-8","type":"straza.audit.tool","data":{"user":"u-kim","actor":"joe","actorId":"u-joe","command":"ls","effect":"allow"}}`},
		{"ce-u-9", `{"id":"ce-u-9","type":"straza.audit.admin","data":{"user":"u-joe","actor":"midpoint","actorId":"tok-mp","action":"roles.assign"}}`},
		{"ce-u-10", `{"id":"ce-u-10","type":"straza.audit.admin","data":{"actor":"alice","actorId":"u-alice","action":"user.lock","target":"u-joe","reason":"left"}}`},
		{"ce-u-11", `{"id":"ce-u-11","type":"straza.audit.admin","data":{"actor":"alice","actorId":"u-alice","action":"user.unlock","target":"u-joe"}}`},
		{"ce-u-12", `{"id":"ce-u-12","type":"straza.audit.admin","data":{"actor":"alice","actorId":"u-alice","action":"sessions.bulk-revoke","target":"joe","count":2}}`},
		{"ce-u-13", `{"id":"ce-u-13","type":"straza.audit.admin","data":{"actor":"alice","actorId":"u-alice","action":"policy.activate","target":"joe"}}`},
		{"ce-u-14", `{"id":"ce-u-14","type":"straza.audit.tool","data":{"user":"u-kim","action":"user.lock","target":"u-joe","effect":"allow"}}`},
		{"ce-u-15", `{"id":"ce-u-15","type":"straza.audit.admin","data":{"actor":"alice","actorId":"u-alice","action":"sessions.bulk-revoke","target":"","count":3}}`},
	}
	prev := audit.Genesis
	seqs := map[int64]string{}
	for _, row := range seed {
		rec, err := s.Audit().Append(ctx, row.id, row.ce, prev, "h-"+row.id)
		if err != nil {
			t.Fatal(err)
		}
		prev = "h-" + row.id
		seqs[rec.Seq] = row.id
	}
	ids := func(recs []AuditRecord) []string {
		out := []string{}
		for _, r := range recs {
			out = append(out, seqs[r.Seq])
		}
		return out
	}
	tests := []struct {
		name   string
		filter AuditFilter
		limit  int
		recent bool
		want   []string
	}{
		{"resolved pair matches user, userId, actorId, actor and the target of the three", AuditFilter{UserID: "u-joe", Username: "joe"}, 20, false, []string{"ce-u-1", "ce-u-2", "ce-u-3", "ce-u-7", "ce-u-9", "ce-u-10", "ce-u-11", "ce-u-12"}},
		{"id alone matches user, userId, actorId and the target", AuditFilter{UserID: "u-joe"}, 20, false, []string{"ce-u-1", "ce-u-2", "ce-u-3", "ce-u-7", "ce-u-9", "ce-u-10", "ce-u-11"}},
		{"unresolved spelling matches the actor and the target", AuditFilter{UserID: "joe", Username: "joe"}, 20, false, []string{"ce-u-3", "ce-u-12"}},
		{"an actor's name finds the admin record it made about someone else", AuditFilter{UserID: "midpoint", Username: "midpoint"}, 20, false, []string{"ce-u-9"}},
		{"the administrator finds every change they made", AuditFilter{UserID: "u-alice", Username: "alice"}, 20, false, []string{"ce-u-10", "ce-u-11", "ce-u-12", "ce-u-13", "ce-u-15"}},
		{"newest window holds the quiet user's rows", AuditFilter{UserID: "u-joe", Username: "joe"}, 2, true, []string{"ce-u-12", "ce-u-11"}},
		{"composes with effect", AuditFilter{UserID: "u-joe", Username: "joe", Effect: "allow"}, 20, false, []string{"ce-u-1"}},
		{"unknown principal matches nothing", AuditFilter{UserID: "u-nobody", Username: "nobody"}, 20, false, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []AuditRecord
			var err error
			if tt.recent {
				got, err = s.Audit().ListRecentFiltered(ctx, tt.filter, tt.limit)
			} else {
				got, err = s.Audit().ListFiltered(ctx, tt.filter, 0, tt.limit)
			}
			if err != nil {
				t.Fatal(err)
			}
			if g := ids(got); strings.Join(g, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("got %v, want %v", g, tt.want)
			}
		})
	}
}

// TestAuditListFilteredByAListedPerson pins that the user filter finds the
// admin record of a list by each of the people whose recorded text it handed
// out, by the id in data.users and at any place of it. A part of an id is
// nobody's id, a list without the person is not found, and neither is a
// record of another type that carries such a list, because a client can
// upload one.
func TestAuditListFilteredByAListedPerson(t *testing.T) {
	forEachStore(t, testAuditListFilteredByAListedPerson)
}

func testAuditListFilteredByAListedPerson(t *testing.T, s Store) {
	ctx := context.Background()
	people := make([]string, 1000)
	for i := range people {
		people[i] = fmt.Sprintf("u-%04d", i)
	}
	row := func(typ string, data map[string]any) string {
		raw, err := json.Marshal(map[string]any{"type": typ, "data": data})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	list := func(actor string, users any) string {
		return row("straza.audit.admin", map[string]any{"action": "transcripts.list", "actor": actor, "actorId": "id-of-" + actor, "users": users})
	}
	seed := []struct{ id, ce string }{
		{"all", list("dana", people)},
		{"one", list("dana", people[500:501])},
		{"quoted", list("dana", []string{`o'brien "u-0001" \ 50%`})},
		{"none", list("dana", []string{})},
		{"absent", row("straza.audit.admin", map[string]any{"action": "roles.assign", "actor": "dana", "actorId": "id-of-dana", "user": "u-kim"})},
		{"count", list("dana", 1000)},
		{"uploaded", row("straza.audit.tool", map[string]any{"user": "u-kim", "users": people, "effect": "allow"})},
		{"own", list("u-0500", []string{"u-kim"})},
	}
	prev := audit.Genesis
	names := map[int64]string{}
	for _, r := range seed {
		rec, err := s.Audit().Append(ctx, "ce-"+r.id, r.ce, prev, "h-"+r.id)
		if err != nil {
			t.Fatal(err)
		}
		prev, names[rec.Seq] = "h-"+r.id, r.id
	}
	for _, tc := range []struct {
		name     string
		id, user string
		want     string
	}{
		{"the first person of a list of 1,000", "u-0000", "first", "all"},
		{"a person in the middle, who is alone on another list", "u-0500", "middle", "all,one"},
		{"the last person", "u-0999", "last", "all"},
		{"a person whose id is a part of others", "u-000", "part", ""},
		{"an id that starts with one of the list", "u-00001", "longer", ""},
		{"an id with quotes, a backslash and a percent sign", `o'brien "u-0001" \ 50%`, "obrien", "quoted"},
		{"a person on another list alone", "u-kim", "kim", "absent,uploaded,own"},
		{"a name that is an id of the list", "typed", "u-0999", ""},
		{"the reader, by the actor as before", "id-of-dana", "dana", "all,one,quoted,none,absent,count"},
	} {
		for _, recent := range []bool{false, true} {
			f := AuditFilter{UserID: tc.id, Username: tc.user}
			got, err := s.Audit().ListFiltered(ctx, f, 0, 100)
			if recent {
				got, err = s.Audit().ListRecentFiltered(ctx, f, 100)
				slices.Reverse(got)
			}
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			var found []string
			for _, rec := range got {
				found = append(found, names[rec.Seq])
			}
			if g := strings.Join(found, ","); g != tc.want {
				t.Errorf("%s, newest first %v: found %q, want %q", tc.name, recent, g, tc.want)
			}
		}
	}
}
