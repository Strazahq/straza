package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// credRig is the fixture of one push to a server of its own, whose
// credential the test takes away and gives back.
type credRig struct {
	*heldCall
	sponsor store.User // the person behind an agent, who has a connection
	unlock  func(*testing.T)
}

// credCase is one way in which a call has no credential.
type credCase struct {
	name string
	// kind is the kind line of the server's credential block, with the
	// lines after it, and agent says that an agent of the sponsor calls.
	kind  string
	agent bool
	// give stores the credential and take takes it away again.
	give, take func(t *testing.T, c *credRig)
	// want is the refusal, with the server for %[1]s, the caller's name for
	// %[2]s, the sponsor's for %[3]s and the page of connections for %[4]s.
	want string
}

// credCases are the ways that this server's memory tells.
func credCases() []credCase {
	ctx := context.Background()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	server := func(kind string) func(*testing.T, *credRig) {
		return func(t *testing.T, c *credRig) {
			t.Helper()
			_, err := c.r.app.broker.Set(ctx, c.row.ID, "", kind, "not-a-real-secret")
			must(t, err)
			c.r.app.manager.SecretUpdated(ctx, c.row.ID)
		}
	}
	allow := func(on bool) func(*testing.T, *credRig) {
		return func(t *testing.T, c *credRig) {
			t.Helper()
			_, err := c.r.app.broker.SetAllowAgents(ctx, c.row.ID, c.sponsor.ID, on)
			must(t, err)
		}
	}
	const noSecret = "app %[1]s requires a credential, and none is stored for the server or for the role %[2]s, which lets you call this tool. " +
		"An administrator sets one with strazactl apps secret set %[1]s, which asks for the value at a hidden prompt, or adds --role %[2]s to set it for that role alone"
	return []credCase{
		{"the server has no secret", "static", false, server(store.CredStatic), func(t *testing.T, c *credRig) {
			t.Helper()
			_, err := c.r.app.broker.Remove(ctx, c.row.ID, "")
			must(t, err)
			c.r.app.manager.SecretUpdated(ctx, c.row.ID)
		}, noSecret},
		{"the secret was saved for the other kind", "static", false, server(store.CredStatic), server(store.CredServiceToken),
			"MCP server %[1]s sends a stored secret, and the one stored for the server was saved for the server's own token, so Straza does not send it. " +
				"An administrator stores it again with strazactl apps secret set %[1]s, which asks for the value at a hidden prompt"},
		{"the person has not connected", "token", false, func(t *testing.T, c *credRig) {
			t.Helper()
			_, err := c.r.app.broker.SetToken(ctx, c.row.ID, c.user.ID, "not-a-real-token", secrets.GrantMeta{})
			must(t, err)
		}, func(t *testing.T, c *credRig) {
			t.Helper()
			must(t, c.r.app.broker.DeleteGrant(ctx, c.row.ID, c.user.ID))
		}, "MCP server %[1]s needs your own token and none is stored for you. Run straza connect %[1]s, or paste one on your MCP servers page at %[4]s"},
		{"the agent's sponsor allows no agents", "token\n    agents: sponsor", true, allow(true), allow(false),
			"agent %[2]s has no token for app %[1]s, and its sponsor %[3]s has not allowed agents on their %[1]s connection. " +
				"%[3]s allows it on their MCP servers page at %[4]s, or an administrator sets the agent's own with strazactl connect %[1]s --user %[2]s"},
		{"the agent's sponsor is locked", "token\n    agents: sponsor", true, func(t *testing.T, c *credRig) {
			t.Helper()
			allow(true)(t, c)
			if c.unlock != nil {
				c.unlock(t)
			}
		}, func(t *testing.T, c *credRig) { t.Helper(); c.unlock = c.r.lock(t, c.sponsor.ID) },
			"agent %[2]s runs on the %[1]s connection of its sponsor %[3]s, and %[3]s is locked or disabled in Straza, so the call is refused. " +
				"An administrator gives %[2]s a credential of its own or a sponsor who is active, or unlocks or enables %[3]s"},
	}
}

// newCredRig installs the server name with the credential kind of tc, which
// is stored, and seeds the person or the agent who calls it.
func newCredRig(t *testing.T, r *grantRig, tc credCase, name string) *credRig {
	t.Helper()
	ctx := context.Background()
	up := startGitUpstream(t)
	doc := strings.Replace(secondManifest(name, up.URL, "https://"+name+".example.com", "{fetch: git_fetch, push: git_push}"), "kind: static\n", "kind: "+tc.kind+"\n", 1)
	mf, err := managerParse(t, doc)
	if err != nil {
		t.Fatal(err)
	}
	row, err := r.app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.app.broker.SetListing(ctx, row.ID, "not-a-real-listing-secret"); err != nil {
		t.Fatal(err)
	}
	c := &credRig{}
	if tc.kind == "static" {
		if _, err := r.app.broker.Set(ctx, row.ID, "", store.CredStatic, "not-a-real-secret"); err != nil {
			t.Fatal(err)
		}
	}
	r.app.manager.SecretUpdated(ctx, row.ID)
	catWaitRunning(t, r.app, name)
	if err := r.app.objects.MarkDue(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, name+"'s object list", func() bool { l := r.app.objects.Get(row.ID); return l != nil && len(l.Objects) == 3 })
	c.heldCall = newHeldCall(t, r, name, name, "https://"+name+".example.com")
	if c.sponsor, err = r.app.store.Users().Create(ctx, store.User{Username: name + "-sponsor"}); err != nil {
		t.Fatal(err)
	}
	if tc.agent {
		if _, err := r.app.broker.SetToken(ctx, row.ID, c.sponsor.ID, "not-a-real-token", secrets.GrantMeta{}); err != nil {
			t.Fatal(err)
		}
		kind := store.UserTypeAgent
		if _, err := r.app.store.Users().UpdateFields(ctx, c.user.ID, store.UserFields{UserType: &kind, Sponsor: &c.sponsor.Username}, nil); err != nil {
			t.Fatal(err)
		}
		c.checkIn(t)
	}
	tc.give(t, c)
	return c
}

// words is the refusal of tc for the rig c.
func (tc credCase) words(c *credRig) string {
	return fmt.Sprintf(tc.want, c.server, c.name, c.sponsor.Username, testConnectPage)
}

// refusedAt is what the call of door reads for the refusal words.
func (c *credRig) refusedAt(door recheckDoor, words string) string {
	if door.name == "/mcp" {
		return fmt.Sprintf("Straza: the call was not sent to the MCP server %s: %s.", c.server, words)
	}
	return "Straza: " + words
}

// ticketRequest sends straza__approval_request for the rig's push.
func (c *credRig) ticketRequest(t *testing.T) heldAnswer {
	t.Helper()
	return c.callWith(t, "/mcp", "straza__approval_request", fmt.Sprintf(
		`{"action":{"tool":"mcp.call","app":%s,"tool_name":"git_push","args":{"repo":%s,"branch":"main"}},"reason":"release"}`, jsonString(c.server), jsonString(c.repo)))
}

// eachCredCase runs f for every case at /mcp and at the server's endpoint
// with each of classes, on a server of its own.
func eachCredCase(t *testing.T, r *grantRig, classes []string, f func(t *testing.T, tc credCase, door recheckDoor, class string, c *credRig)) {
	for i, tc := range credCases() {
		for j, door := range recheckDoors[:2] {
			for _, class := range classes {
				t.Run(tc.name+" on "+door.name+" with a "+class, func(t *testing.T) {
					t.Parallel()
					c := newCredRig(t, r, tc, fmt.Sprintf("cred%d%d%s", i, j, class))
					c.publish(t, askRule("hold-push", "tools: [mcp.call]\n      apps: ["+c.server+"]\n      toolNames: {allow: [\"git_push\"]}", "approve", c.block("roles: [git-approvers]", class))+
						"    - id: approval-tools\n      tools: [mcp.call]\n      apps: [straza]\n      effect: allow\n")
					f(t, tc, door, class, c)
				})
			}
		}
	}
}

// TestAMissingCredentialAsksNobody pins the call of a gated tool that has no
// credential. It is refused in the words of the credential step before a
// person is asked, with one deny record and no request, and so is the
// request for a ticket ahead of it. An approval that was given before stays
// unused and runs the call once the credential is there.
func TestAMissingCredentialAsksNobody(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{pre: func(a *App) { a.cfg.Approval.GatewayHoldSeconds = 1 }})
	eachCredCase(t, r, []string{policy.ClassHold, policy.ClassTicket}, func(t *testing.T, tc credCase, door recheckDoor, class string, c *credRig) {
		words := tc.words(c)
		refused := func(when string, open int) {
			t.Helper()
			before := len(c.pushRecords(t))
			if got, want := door.send(t, c.heldCall), c.refusedAt(door, words); got.ran || got.status != http.StatusOK || got.text != want {
				t.Fatalf("%s the call answered %+v\nwant %q", when, got, want)
			}
			recs := c.pushRecords(t)[before:]
			if len(recs) != 1 || recs[0]["effect"] != "deny" || recs[0]["reason"] != words || recs[0]["ruleId"] != "hold-push" || recs[0]["credentialId"] != nil {
				t.Errorf("%s the call left the records %v, want one deny with the reason %q", when, recs, words)
			}
			if class == policy.ClassTicket {
				if got := c.ticketRequest(t); got.text != "Straza: "+words {
					t.Errorf("%s the request for a ticket answered %+v\nwant %q", when, got, "Straza: "+words)
				}
			}
			rows := c.requests(t)
			if len(rows) != open || (open == 1 && (rows[0].State != "approved" || rows[0].ConsumedAt != nil)) {
				t.Fatalf("%s there are the requests %+v, want %d, unused", when, rows, open)
			}
		}
		tc.take(t, c)
		refused("before anybody was asked,", 0)
		tc.give(t, c)
		if got := door.send(t, c.heldCall); got.ran || len(c.requests(t)) != 1 {
			t.Fatalf("with its credential the call answered %+v and there are %d requests, want one", got, len(c.requests(t)))
		}
		c.decideAs(t, c.requests(t)[0].ID, r.approver.ID, false)
		tc.take(t, c)
		refused("after the approval,", 1)
		tc.give(t, c)
		if got := door.send(t, c.heldCall); !got.ran || c.requests(t)[0].ConsumedAt == nil {
			t.Errorf("with its credential back the call answered %+v, want it to run on the approval", got)
		}
	})
}

// TestACredentialGoneDuringTheWait pins a held call whose credential goes
// while a person decides: the approval stays unused, the call says so in
// the words of the credential step with one deny record, and it runs on that
// approval once the credential is back.
func TestACredentialGoneDuringTheWait(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{})
	eachCredCase(t, r, []string{policy.ClassHold}, func(t *testing.T, tc credCase, door recheckDoor, _ string, c *credRig) {
		id, answer := c.sendHeld(t, door)
		tc.take(t, c)
		c.decideAs(t, id, r.approver.ID, false)
		want := "Straza: " + tc.words(c) + ". The call did not run, and approval " + id + " was not used."
		if got := <-answer; got.ran || got.text != want {
			t.Fatalf("the held call answered %+v\nwant %q", got, want)
		}
		if recs := c.pushRecords(t); len(recs) != 1 || recs[0]["effect"] != "deny" || recs[0]["reason"] != want {
			t.Errorf("records = %v, want one deny with the sentence", recs)
		}
		if row := r.approvalRow(t, id); row.State != "approved" || row.ConsumedAt != nil {
			t.Errorf("the approval is %s used at %v, want it unused", row.State, row.ConsumedAt)
		}
		tc.give(t, c)
		if got := door.send(t, c.heldCall); !got.ran || r.approvalRow(t, id).ConsumedAt == nil {
			t.Errorf("with its credential back the call answered %+v, want it to run on the approval", got)
		}
	})
}

// TestNoCredentialIsNeededForThese pins the gated calls that carry no
// credential of an MCP server: a git grant of a server whose secret is gone,
// and a tool of Straza's own. Each still asks a person and runs.
func TestNoCredentialIsNeededForThese(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{pre: func(a *App) { a.cfg.Approval.GatewayHoldSeconds = 1 }})
	tc := credCases()[0]
	t.Run("a git grant", func(t *testing.T) {
		c := newCredRig(t, r, tc, "credgit")
		tc.take(t, c)
		if got := recheckDoors[2].send(t, c.heldCall); got.ran || got.text != "" {
			t.Fatalf("the grant answered %+v, want it to wait for a person", got)
		}
		c.decideAs(t, c.requests(t)[0].ID, r.approver.ID, false)
		if got := recheckDoors[2].send(t, c.heldCall); !got.ran {
			t.Errorf("after the approval the grant answered %+v", got)
		}
	})
	t.Run("a tool of Straza's own", func(t *testing.T) {
		h := newHeldCall(t, r, "credown", "ghapp", "https://github.com")
		h.publish(t, askRule("hold-who", "tools: [mcp.call]\n      apps: [straza]\n      toolNames: {allow: [\"whoami\"]}", "approve", h.block("roles: [git-approvers]", policy.ClassTicket)))
		who := func() heldAnswer {
			return h.callWith(t, "/mcp", "straza__whoami", `{"_straza_justification":"to know"}`)
		}
		if got := who(); !strings.Contains(got.text, "approval ticket") {
			t.Fatalf("whoami answered %+v, want a ticket", got)
		}
		h.decideAs(t, h.requests(t)[0].ID, r.approver.ID, false)
		if got := who(); got.text != "" || h.requests(t)[0].ConsumedAt == nil {
			t.Errorf("after the approval whoami answered %+v, want it to run", got)
		}
	})
}

// TestAServiceTokenIsFetchedAfterTheApproval pins a gated call to a server
// that gets its own token. Without its client secret the call asks nobody.
// With it a person is asked first, and the token address only once they
// approved.
func TestAServiceTokenIsFetchedAfterTheApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newGrantRig(t, grantRigOpts{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "fine") }))
	t.Cleanup(api.Close)
	addr := startSvcTokenAddr(t, 0, false, "")
	mf, err := managerParse(t, svcDoc("svc", api.URL, addr.URL+"/token", "secret", 0))
	if err != nil {
		t.Fatal(err)
	}
	row, err := r.app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	catWaitRunning(t, r.app, "svc")
	h := newHeldCall(t, r, "svcuser", "svc", "https://svc.example.com")
	h.publish(t, askRule("hold-get", "tools: [mcp.call]\n      apps: [svc]", "approve", h.block("roles: [git-approvers]", policy.ClassHold)))
	get := func() heldAnswer {
		return h.callWith(t, "/mcp", "svc__get_held", `{"_straza_justification":"release"}`)
	}
	want := "Straza: the call was not sent to the MCP server svc: MCP server svc gets its own token with a client secret, and none is stored for the server or for the role svcuser, which lets you call this tool. " +
		"An administrator sets one with strazactl apps secret set svc, which asks for the value at a hidden prompt, or adds --role svcuser to set it for that role alone."
	if got := get(); got.text != want || len(h.requests(t)) != 0 {
		t.Fatalf("without the client secret the call answered %+v with %d requests\nwant %q and none", got, len(h.requests(t)), want)
	}
	if _, err := r.app.broker.Set(ctx, row.ID, "", store.CredServiceToken, "not-a-real-secret"); err != nil {
		t.Fatal(err)
	}
	r.app.manager.SecretUpdated(ctx, row.ID)
	catWaitRunning(t, r.app, "svc")
	asked := addr.count()
	answer := make(chan heldAnswer, 1)
	go func() {
		var got heldAnswer
		defer func() { answer <- got }()
		got = get()
	}()
	id := r.pendingOf(t, h.s)
	time.Sleep(50 * time.Millisecond)
	if n := addr.count() - asked; n != 0 {
		t.Errorf("the call that waits made %d token requests, want none", n)
	}
	h.decideAs(t, id, r.approver.ID, false)
	if got := <-answer; got.text != "" || r.approvalRow(t, id).ConsumedAt == nil {
		t.Errorf("after the approval the call answered %+v, want it to run", got)
	}
	if n := addr.count() - asked; n != 1 {
		t.Errorf("the approved call made %d token requests, want one", n)
	}
}
