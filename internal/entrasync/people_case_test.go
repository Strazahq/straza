package entrasync

import (
	"cmp"
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/entragraph"
	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// TestPersonFoundInAnotherCase pins the match of a member to a user whose
// sign-in name differs from Entra's only in upper and lower case: the user
// is treated as the holder of the exact name is, an exact name wins, and
// among several such users none is picked. The user keeps its spelling, because
// a policy can name it.
func TestPersonFoundInAnotherCase(t *testing.T) {
	const oid = "d6d6d6d6-0000-4000-8000-000000000006"
	const other = "d4d4d4d4-0000-4000-8000-000000000004"
	const created = "create:ada@example.com:" + reasonCreated
	linked := func(from string) string {
		return "update:" + from + ":external_id+origin:" + reasonLinkedByName
	}
	cases := []struct {
		name string
		rows []store.User // the users that exist before the read
		gone string       // the username of the row deleted before the read
		// wantRow is the row that got the member's object id, -1 for a new
		// user and -2 for none. wantPersons is what the sync reported.
		wantRow     int
		wantPersons string
		wantName    string // the user's name after the read, "" for Entra's
	}{
		{name: "an active SCIM person is linked and keeps its spelling",
			rows:        []store.User{{Username: "ADA@example.com", ExternalID: "idm-0001", Origin: store.OriginSCIM}},
			wantPersons: linked("ADA@example.com"), wantName: "ADA@example.com"},
		{name: "an active local person is linked",
			rows:        []store.User{{Username: "Ada@Example.com"}},
			wantPersons: linked("Ada@Example.com"), wantName: "Ada@Example.com"},
		{name: "the exact name wins over a case variant",
			rows:        []store.User{{Username: "ADA@example.com"}, {Username: "ada@example.com"}},
			wantRow:     1,
			wantPersons: "update:ada@example.com:external_id+origin:" + reasonLinkedByName},
		{name: "an exact name that cannot be linked wins over a case variant that can",
			rows:    []store.User{{Username: "ADA@example.com"}, {Username: "ada@example.com", Status: store.UserDisabled}},
			wantRow: -2},
		{name: "two case variants are never guessed",
			rows:    []store.User{{Username: "ADA@example.com"}, {Username: "Ada@example.com"}},
			wantRow: -2},
		{name: "two case variants are never guessed when only one can be linked",
			rows:    []store.User{{Username: "ADA@example.com"}, {Username: "Ada@example.com", Status: store.UserDisabled}},
			wantRow: -2},
		{name: "a disabled person is not linked",
			rows:    []store.User{{Username: "ADA@example.com", Origin: store.OriginSCIM, Status: store.UserDisabled}},
			wantRow: -2},
		{name: "a person that holds another object id is not linked",
			rows:    []store.User{{Username: "ADA@example.com", ExternalID: other, Origin: store.OriginSCIM}},
			wantRow: -2},
		{name: "an active person Entra owns is not linked",
			rows:    []store.User{{Username: "ADA@example.com", ExternalID: other, Origin: store.OriginEntra}},
			wantRow: -2},
		{name: "an agent is not linked",
			rows:    []store.User{{Username: "ADA@example.com", UserType: store.UserTypeAgent}},
			wantRow: -2},
		{name: "a service is not linked",
			rows:    []store.User{{Username: "ADA@example.com", UserType: store.UserTypeService}},
			wantRow: -2},
		{name: "a leaver Entra owned frees the name",
			rows:        []store.User{{Username: "ADA@example.com", ExternalID: other, Origin: store.OriginEntra, Status: store.UserDisabled}},
			wantRow:     -1,
			wantPersons: "update:ADA@example.com (left):username:" + reasonNameFreed + "," + created},
		{name: "a deleted case variant is not brought back",
			rows: []store.User{{Username: "ADA@example.com"}}, gone: "ADA@example.com",
			wantRow: -1, wantPersons: created},
		{name: "a deleted case variant does not count beside a live one",
			rows: []store.User{{Username: "Ada@example.com"}, {Username: "ADA@example.com"}}, gone: "Ada@example.com",
			wantRow: 1, wantPersons: linked("ADA@example.com"), wantName: "ADA@example.com"},
		{name: "a live case variant is linked and keeps its spelling when a deleted user holds the exact name",
			rows: []store.User{{Username: "ada@example.com"}, {Username: "ADA@example.com"}}, gone: "ada@example.com",
			wantRow: 1, wantPersons: "update:ADA@example.com:external_id+origin:" + reasonLinkedByName, wantName: "ADA@example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			name := cmp.Or(tc.wantName, "ada@example.com")
			r := newRig(t)
			role := r.role("readers")
			ids := map[string]int{}
			for i, row := range tc.rows {
				// The names go past the store's own rule, as an older
				// strazad could store them.
				stored := row
				stored.Username = "old-" + strconv.Itoa(i)
				u, err := r.st.Users().Create(ctx, stored)
				if err != nil {
					t.Fatal(err)
				}
				storetest.StoreUsername(t, r.dsn, u.ID, row.Username)
				ids[u.ID] = i
				if row.Username == tc.gone {
					if _, err := r.st.Users().SoftDelete(ctx, u.ID, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			r.pass(0)
			r.group(role).members = []entragraph.Member{member(oid, "ada@example.com", "", "", true)}
			r.pass(time.Hour)

			r.want("persons", r.persons(), tc.wantPersons)
			got := -2
			if u, err := r.st.Users().GetByExternalID(ctx, oid); err == nil {
				got = -1
				if i, ok := ids[u.ID]; ok {
					got = i
				}
				if u.Username != name || u.Origin != store.OriginEntra || u.Status != store.UserActive {
					t.Errorf("the member's user = %+v, want an active one of origin entra with the name %s", u, name)
				}
			}
			if got != tc.wantRow {
				t.Errorf("the member's object id is on row %d, want %d", got, tc.wantRow)
			}
			if tc.wantRow == -2 {
				r.want("holders", r.holders(role), "")
				r.want("members not applied", r.row(role).NotApplied, `[{"id":"`+oid+`","kind":"user","reason":"`+ReasonNameTaken+`"}]`)
			} else {
				r.want("holders", r.holders(role), name+"/entra")
				r.want("members not applied", r.row(role).NotApplied, "[]")
			}
			r.pass(time.Hour)
			r.want("persons after a read that changed nothing", r.persons(), "")
		})
	}
}

// TestBreakGlassInAnotherCaseIsNeverWritten pins that an Entra account
// whose sign-in name is the break-glass account's in another case neither
// links it nor gets a user beside it.
func TestBreakGlassInAnotherCaseIsNeverWritten(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	role := r.role("readers")
	glass, err := r.st.Users().Create(ctx, store.User{Username: "break-glass"})
	if err != nil {
		t.Fatal(err)
	}
	r.sync.d.Protected = func(context.Context) string { return glass.ID }
	r.pass(0)
	r.group(role).members = []entragraph.Member{member("oid-glass", "Break-Glass", "", "", true)}
	r.pass(time.Hour)
	r.want("persons", r.persons(), "")
	r.want("holders", r.holders(role), "")
	r.want("members not applied", r.row(role).NotApplied, `[{"id":"oid-glass","kind":"user","reason":"`+ReasonNameTaken+`"}]`)
	if after := r.byName("break-glass"); after != glass {
		t.Errorf("the break-glass account after the read = %+v, want it untouched", after)
	}
}

// TestEntraRenameOntoAnotherCaseIsNotWritten pins that a new sign-in name in
// Entra that another Straza user has in another case is not written, and that
// a change of nothing but the case renames nobody.
func TestEntraRenameOntoAnotherCaseIsNotWritten(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	role := r.role("readers")
	if _, err := r.st.Users().Create(ctx, store.User{Username: "BEN@example.com"}); err != nil {
		t.Fatal(err)
	}
	r.pass(0)
	for _, tc := range []struct{ upn, want string }{
		{"ada@example.com", "ada@example.com"}, {"ben@example.com", "ada@example.com"}, {"ADA@example.com", "ada@example.com"}, {"eve@example.com", "eve@example.com"},
	} {
		r.group(role).members = []entragraph.Member{member("oid-ada", tc.upn, "", "", true)}
		r.pass(time.Hour)
		if u, err := r.st.Users().GetByExternalID(ctx, "oid-ada"); err != nil || u.Username != tc.want {
			t.Errorf("after the sign-in name %s the user is %q, %v, want %s", tc.upn, u.Username, err, tc.want)
		}
	}
}

// TestAgentNameMeetsAnOldPair pins that an agent whose display name two
// users have in another case gets the name with its id, and stops no pass.
func TestAgentNameMeetsAnOldPair(t *testing.T) {
	r, role, g := agentRig(t)
	for i, name := range []string{"Ledger-Agent", "LEDGER-AGENT"} {
		u, err := r.st.Users().Create(context.Background(), store.User{Username: "old-" + string(rune('a'+i))})
		if err != nil {
			t.Fatal(err)
		}
		storetest.StoreUsername(t, r.dsn, u.ID, name)
	}
	g.members = []entragraph.Member{person("oid-ada")}
	r.pass(time.Hour)
	r.want("holders before", r.holders(role), "ada/entra")

	r.graph.identities[g.id] = []entragraph.Member{identity(idLedger)}
	r.graph.agents[idLedger] = entraAgent(idLedger, "ledger-agent")
	g.members = nil // ada leaves the group
	r.pass(time.Hour)
	r.want("holders after ada left", r.holders(role), "ledger-agent (aaaaaaaa)/entra")
}

// TestOwnedAgentOfAnOldPairRenamed pins that an agent the sync owns keeps its
// name when Entra renames it to a third spelling of an old pair.
func TestOwnedAgentOfAnOldPairRenamed(t *testing.T) {
	r, role, g := agentRig(t)
	r.graph.identities[g.id] = []entragraph.Member{identity(idLedger)}
	r.graph.agents[idLedger] = entraAgent(idLedger, "Ledger-Agent")
	g.members = []entragraph.Member{person("oid-ada")}
	r.pass(time.Hour)
	u, err := r.st.Users().Create(context.Background(), store.User{Username: "old-a"})
	if err != nil {
		t.Fatal(err)
	}
	storetest.StoreUsername(t, r.dsn, u.ID, "LEDGER-AGENT")
	r.graph.agents[idLedger] = entraAgent(idLedger, "ledger-agent")
	g.members = nil
	r.pass(time.Hour)
	r.want("holders after ada left", r.holders(role), "Ledger-Agent/entra")
}

// TestAgentRenamedInCaseOnlyKeepsItsName pins that a display name that
// differs in nothing but the case renames no agent.
func TestAgentRenamedInCaseOnlyKeepsItsName(t *testing.T) {
	r, _, g := agentRig(t)
	r.graph.identities[g.id] = []entragraph.Member{identity(idLedger)}
	r.graph.agents[idLedger] = entraAgent(idLedger, "ledger-agent")
	r.pass(time.Hour)
	r.graph.agents[idLedger] = entraAgent(idLedger, "Ledger-Agent")
	r.pass(time.Minute)
	r.want("the stored name", r.agentByID(idLedger).Username, "ledger-agent")
}
