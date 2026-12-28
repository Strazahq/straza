package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/entragraph"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// auths answers the Authorization headers the server received, oldest first.
func (u *gatewayUpstream) auths() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.headers)
}

// TestHeldCallRunsForTheSponsorOfNow pins that a held call of an agent whose
// sponsor an admin changed while it waited uses the connection of the new
// sponsor, with no check-in of the agent in between, and is refused when
// the new sponsor has none. It never runs on the old sponsor's.
func TestHeldCallRunsForTheSponsorOfNow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		connect bool // the new sponsor has a connection its agents may use
	}{{"a sponsor who is connected", true}, {"a sponsor with no connection", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			app, base, _ := testAppCounting(t)
			up := startGatewayUpstream(t)
			seedGatewayUser(t, app, "alice", "dev")
			bob := seedGatewayUser(t, app, "bob", "dev")
			joe := seedAgent(t, app, "joe", "alice", "dev")
			seedGatewayUser(t, app, "kim", AdminRole)
			approver := seedApprover(t, app, "ada", "git-approvers")
			installTokenApp(t, app, up, "tokapp", "sponsor")
			catActivate(t, app, "hold-echo", recheckSet("hold-echo", "dev", `    - id: hold-echo
      tools: [mcp.call]
      apps: [tokapp]
      toolNames: {allow: ["echo"]}
      effect: allow
      mode: approve
      approve: {roles: [git-approvers], timeoutSeconds: 60}
`))
			for _, sponsor := range []string{"alice", "bob"} {
				if sponsor == "bob" && !tc.connect {
					continue
				}
				tok := sessionToken(t, base, sponsor)
				if code := adminReq(t, http.MethodPost, base+"/v1/connect/tokapp", tok, map[string]any{"token": "tok-of-" + sponsor}, nil); code != http.StatusOK {
					t.Fatalf("connect %s = %d", sponsor, code)
				}
				if code := adminReq(t, http.MethodPatch, base+"/v1/connect/tokapp", tok, map[string]any{"allow_agents": true}, nil); code != http.StatusOK {
					t.Fatalf("allow %s's agents = %d", sponsor, code)
				}
			}
			// sent answers the Authorization headers the server got since the
			// setup, whose connects try each token once.
			setup := len(up.auths())
			sent := func() string { return strings.Join(up.auths()[setup:], ", ") }
			kimTok, _ := checkinTokenAs(t, base, "console")
			tok, sid := agentCheckin(t, app, base, "joe")
			answer := make(chan string, 1)
			go func() { answer <- echoCall(t, base, tok, "tokapp") }()
			var id string
			waitFor(t, "joe's pending approval", func() bool {
				rows, err := app.store.Approvals().List(ctx, "pending")
				if err != nil {
					t.Error(err)
				}
				for _, row := range rows {
					if row.SessionID == sid {
						id = row.ID
					}
				}
				return id != ""
			})
			if code := adminReq(t, http.MethodPatch, base+"/v1/admin/users/"+joe.ID, kimTok, map[string]any{"sponsor": "bob"}, nil); code != http.StatusOK {
				t.Fatalf("the change of the sponsor = %d", code)
			}
			if _, err := app.approval.Decide(ctx, id, "approved", approver.ID, "console", "", ""); err != nil {
				t.Fatal(err)
			}
			raw := <-answer
			rec := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["session"] == sid && d["event"] == "tool.pre" })[0]
			if !tc.connect {
				if !strings.Contains(raw, "its sponsor bob has no tokapp connection") || rec["effect"] != "deny" || sent() != "" {
					t.Errorf("the call answered %s with the record %s and sent %q, want the refusal that names bob", raw, recordText(rec), sent())
				}
				return
			}
			if got := sent(); !strings.Contains(raw, "echo: hi") || strings.Contains(got, "tok-of-alice") || !strings.Contains(got, "tok-of-bob") {
				t.Errorf("the call answered %s and sent %q, want the echo on bob's connection alone", raw, got)
			}
			if rec["effect"] != "allow" || rec["credentialSource"] != "sponsor" || rec["credentialOwner"] != bob.ID {
				t.Errorf("record = %s, want the allow on the connection of bob", recordText(rec))
			}
		})
	}
}

// heldSubject caches a subject for a new session of userID and answers
// whether this server still holds it.
func heldSubject(t *testing.T, app *App, userID string) func() bool {
	t.Helper()
	ses, err := app.store.Sessions().Create(context.Background(), store.Session{UserID: userID, HarnessName: "claude-code"})
	if err != nil {
		t.Fatal(err)
	}
	app.subjects.put(ses.ID, policy.Subject{User: "joe"}, time.Time{})
	return func() bool { _, ok := app.subjects.lookup(ses.ID); return ok }
}

// TestSponsorChangeDropsTheSubject pins that each write of an agent's
// sponsor through the admin API and SCIM, the rename of a sponsor included,
// drops the subject this server holds for the agent's sessions, and that a
// write of another field of the agent keeps it.
func TestSponsorChangeDropsTheSubject(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	alice := seedGatewayUser(t, app, "alice", "dev")
	seedGatewayUser(t, app, "bob", "dev")
	joe := seedAgent(t, app, "joe", "alice", "dev")
	seedGatewayUser(t, app, "kim", AdminRole)
	kimTok, _ := checkinTokenAs(t, base, "console")
	scimTok := mintProvisioningToken(t, base, kimTok)
	admin := func(body map[string]any) func(*testing.T) {
		return func(t *testing.T) {
			if code := adminReq(t, http.MethodPatch, base+"/v1/admin/users/"+joe.ID, kimTok, body, nil); code != http.StatusOK {
				t.Fatalf("the admin write = %d", code)
			}
		}
	}
	scim := func(id, op string) func(*testing.T) {
		return func(t *testing.T) {
			scimPatch(t, base, scimTok, id, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[`+op+`]}`)
		}
	}
	const straza = "urn:straza:params:scim:schemas:extension:2.0:User"
	for _, tc := range []struct {
		name  string
		write func(*testing.T)
		kept  bool
	}{
		{"the title in the admin API", admin(map[string]any{"title": "worker"}), true},
		{"the sponsor in the admin API", admin(map[string]any{"sponsor": "bob"}), false},
		{"the same sponsor again", admin(map[string]any{"sponsor": "bob"}), true},
		{"the title over SCIM", scim(joe.ID, `{"op":"replace","path":"title","value":"helper"}`), true},
		{"the sponsor over SCIM", scim(joe.ID, `{"op":"replace","path":"`+straza+`:sponsor","value":"alice"}`), false},
		{"a rename of the sponsor over SCIM", scim(alice.ID, `{"op":"replace","path":"userName","value":"alicia"}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := heldSubject(t, app, joe.ID)
			tc.write(t)
			if held() != tc.kept {
				t.Errorf("this server holds the agent's subject = %v, want %v", held(), tc.kept)
			}
		})
	}
	if u, err := app.store.Users().GetByID(context.Background(), joe.ID); err != nil || u.Sponsor != "alicia" {
		t.Errorf("joe's sponsor = %q, %v, want alicia, whom the rename moved him to", u.Sponsor, err)
	}
}

// TestEntraSponsorChangeDropsTheSubject pins the same for the Entra sync: a
// pass that finds another sponsor of an agent in Entra drops the agent's
// subject on the server that runs the sync, and a pass that finds no change
// keeps it.
func TestEntraSponsorChangeDropsTheSubject(t *testing.T) {
	t.Parallel()
	app := entraSyncApp(t, "agentIdentities")
	ctx := context.Background()
	for _, name := range []string{"ben", "eva"} {
		if _, err := app.store.Users().Create(ctx, store.User{Username: name + "@example.com", ExternalID: "oid-" + name, UserType: store.UserTypeHuman}); err != nil {
			t.Fatal(err)
		}
	}
	const id = "3a3a3a3a-1111-4222-8333-444455556666"
	enabled := true
	graph := &stubGraph{agents: map[string]entragraph.Agent{}}
	graph.identities = []entragraph.Member{{ID: id, Kind: entragraph.KindAgentIdentity}}
	sponsoredBy := func(oid string) {
		graph.agents[id] = entragraph.Agent{ID: id, DisplayName: "ledger-agent", Enabled: &enabled,
			Sponsors: []entragraph.Sponsor{{ID: oid, Kind: entragraph.KindUser}}}
	}
	syncer := app.entraSyncer(graph)
	sponsoredBy("oid-ben")
	syncer.Pass(ctx)
	syncer.Pass(ctx)
	agent, err := app.store.Users().GetByEntraAgentID(ctx, id)
	if err != nil {
		t.Fatalf("the agent the sync created: %v", err)
	}
	held := heldSubject(t, app, agent.ID)
	syncer.Pass(ctx)
	if !held() {
		t.Error("a pass with no change dropped the agent's subject")
	}
	sponsoredBy("oid-eva")
	syncer.Pass(ctx)
	if after, _ := app.store.Users().GetByID(ctx, agent.ID); after.Sponsor != "eva@example.com" {
		t.Fatalf("the agent's sponsor = %q, want eva", after.Sponsor)
	}
	if held() {
		t.Error("the agent's subject outlived the change of its sponsor in Entra")
	}
}
