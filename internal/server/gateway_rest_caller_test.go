package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// callerAPI is an API on loopback that answers a tool with the person whose
// bearer token it got and 401 for a token it does not know, answers 401 on
// /denied whatever it got, and echoes the Authorization header on /echo. It
// counts the requests of each path and keeps the header each carried.
type callerAPI struct {
	*httptest.Server
	mu    sync.Mutex
	names map[string]string   // a bearer token and the person it was issued to
	seen  map[string][]string // a path and the Authorization headers it got
}

func newCallerAPI(t *testing.T, names map[string]string) *callerAPI {
	t.Helper()
	a := &callerAPI{names: names, seen: map[string][]string{}}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		a.mu.Lock()
		a.seen[r.URL.Path] = append(a.seen[r.URL.Path], auth)
		name, ok := a.names[strings.TrimPrefix(auth, "Bearer ")]
		a.mu.Unlock()
		switch {
		case r.URL.Path == "/echo":
			_, _ = io.WriteString(w, "you sent "+auth)
		case r.URL.Path == "/denied" || !ok:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "the token is not valid")
		default:
			_, _ = io.WriteString(w, "caller "+name)
		}
	}))
	t.Cleanup(a.Close)
	return a
}

// headers answers the Authorization headers path got.
func (a *callerAPI) headers(path string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.seen[path]...)
}

// installCallerRest installs the rest server name at api of the credential
// block cred with one read tool for each name in tools at the path of its
// name, reaches every tool from dev and allows it under the set name-allow
// with the rule name-allow-all.
func installCallerRest(t *testing.T, app *App, api *callerAPI, name, cred string, tools ...string) store.App {
	t.Helper()
	var lines strings.Builder
	for _, tool := range tools {
		fmt.Fprintf(&lines, "        - {name: %s, access: read, description: Answers the caller., request: {method: GET, path: /%s}}\n", tool, tool)
	}
	mf, err := managerParse(t, restDoc(name, api.URL, lines.String(), cred))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(context.Background(), mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	catReach(t, app, "dev", row, `["*"]`)
	catActivate(t, app, name+"-allow", fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: %[1]s-allow}
spec:
  match: {roles: [dev]}
  rules:
    - id: %[1]s-allow-all
      tools: [mcp.call]
      apps: [%[1]s]
      effect: allow
`, name))
	catWaitRunning(t, app, name)
	return row
}

// callerRow is one call of a tool of a rest server by the caller of the
// session tok, the user id user, after before, when set, and what it must
// leave. A row with deny wants exactly one deny record with that reason,
// the allowing rule and no credential fields, and no outcome record. Any
// other row wants exactly one allow record with the source, the owner and
// the credential id, and one outcome record of outcome, cls and status.
// text is the text the agent reads, failed the JSON-RPC error it reads
// instead, and hits the requests the API counts on the tool's path.
type callerRow struct {
	name, tok, user, tool string
	before                func(t *testing.T)
	deny                  string
	source, owner, credID string
	outcome, cls          string
	status                int
	text, failed          string
	hits                  int
}

// runCallerRows makes the call of each row on the server name in order and
// checks what it left.
func runCallerRows(t *testing.T, app *App, base, name string, api *callerAPI, rows []callerRow) {
	t.Helper()
	for _, tc := range rows {
		if tc.before != nil {
			tc.before(t)
		}
		_, res, raw := mcpCall(t, base, tc.tok, "tools/call", map[string]any{"name": name + "__" + tc.tool, "arguments": map[string]any{}})
		failed := tc.failed
		if tc.deny != "" {
			failed = "Straza: the call was not sent to the MCP server " + name + ": " + tc.deny + "."
		}
		if failed != "" {
			if rpcErr, _ := res["error"].(map[string]any); rpcErr == nil || rpcErr["message"] != failed {
				t.Errorf("%s: the agent read %.600s, want the JSON-RPC error %q", tc.name, raw, failed)
			}
		} else if result, _ := res["result"].(map[string]any); result == nil || !strings.Contains(string(raw), tc.text) {
			t.Errorf("%s: the agent read %.600s, want %q", tc.name, raw, tc.text)
		}
		if tc.deny != "" {
			deny := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["toolName"] == tc.tool && d["effect"] == "deny" })[0]
			if deny["user"] != tc.user || deny["reason"] != tc.deny || deny["ruleId"] != name+"-allow-all" || deny["setName"] != name+"-allow" ||
				deny["credentialId"] != nil || deny["credentialSource"] != nil || deny["credentialOwner"] != nil {
				t.Errorf("%s: the deny record = %v, want user %s, the reason, the allowing rule and no credential fields", tc.name, deny, tc.user)
			}
			awaitMCPRecords(t, app, 0, isAllow(tc.tool))
			awaitMCPRecords(t, app, 0, isOutcome(tc.tool))
		} else {
			allow := awaitMCPRecords(t, app, 1, isAllow(tc.tool))[0]
			var owner any
			if tc.owner != "" {
				owner = tc.owner
			}
			if allow["user"] != tc.user || allow["credentialSource"] != tc.source || allow["credentialOwner"] != owner || allow["credentialId"] != tc.credID {
				t.Errorf("%s: the allow record = %v, want user %s, source %s, owner %v and the row %s", tc.name, allow, tc.user, tc.source, owner, tc.credID)
			}
			_, allowIDs := auditRecordsOf(t, app, "straza.audit.mcp", isAllow(tc.tool))
			out := awaitMCPRecords(t, app, 1, isOutcome(tc.tool))[0]
			checkOutcomeRecord(t, tc.name, allow, out, allowIDs[0], tc.outcome, tc.cls, tc.status)
		}
		if n := len(api.headers("/" + tc.tool)); n != tc.hits {
			t.Errorf("%s: the API counted %d requests, want %d", tc.name, n, tc.hits)
		}
	}
}

// TestRestCallerCredentialRecords pins the calls of a rest server of the
// kind token with agents sponsor through the gateway's handler: a person's
// call runs on their own row, a person with no row is refused while
// another has one, an agent runs on its sponsor's row only under the
// sponsor's opt-in and never once the sponsor is locked, a 401 names the
// person's reconnect, an echoed token is withheld, and a stored token with
// a line feed is never sent and names the person's fix at Warn. Each call
// leaves exactly the records of its row. Two people's calls at once each
// run on that person's own token.
func TestRestCallerCredentialRecords(t *testing.T) {
	t.Parallel()
	logger, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = logger }})
	ctx := context.Background()
	const aliceToken, bobToken, cyToken = "tok-alice-NEVER-LEAK", "tok-bob-NEVER-LEAK", "tok-cy\nNEVER-LEAK"
	api := newCallerAPI(t, map[string]string{aliceToken: "alice", bobToken: "bob"})
	alice := seedGatewayUser(t, app, "alice", "dev")
	bob := seedGatewayUser(t, app, "bob", "dev")
	cy := seedGatewayUser(t, app, "cy", "dev")
	joe := seedAgent(t, app, "joe", "alice", "dev")
	seedGatewayUser(t, app, "kim", AdminRole)
	row := installCallerRest(t, app, api, "tickets", petTok+"    agents: sponsor\n",
		"own", "none", "sponsor_off", "sponsor_on", "denied", "echo", "unsafe", "locked", "many")
	aliceRow, err := app.broker.SetToken(ctx, row.ID, alice.ID, aliceToken, secrets.GrantMeta{})
	if err != nil {
		t.Fatal(err)
	}
	cyRow, err := app.broker.SetToken(ctx, row.ID, cy.ID, cyToken, secrets.GrantMeta{})
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, bobTok, cyTok := sessionToken(t, base, "alice"), sessionToken(t, base, "bob"), sessionToken(t, base, "cy")
	joeTok, _ := agentCheckin(t, app, base, "joe")
	kimTok, _ := checkinTokenAs(t, base, "console")

	const page = "on their credentials page at " + testConnectPage
	unsafe := "Straza: the call was not sent to the MCP server tickets, because the credential Straza holds for it has a line break or another character that an HTTP header cannot carry. " +
		"Tell the user, so that the user connects to tickets again with straza connect tickets."
	runCallerRows(t, app, base, "tickets", api, []callerRow{
		{name: "alice with her row", tok: aliceTok, user: alice.ID, tool: "own", source: "own", credID: aliceRow.ID, outcome: "ok", status: 200, text: "caller alice", hits: 1},
		{name: "bob with no row while alice has one", tok: bobTok, user: bob.ID, tool: "none",
			deny: "MCP server tickets needs your own token and none is stored for you. Run straza connect tickets, or paste one on your credentials page at " + testConnectPage},
		{name: "joe before alice's opt-in", tok: joeTok, user: joe.ID, tool: "sponsor_off",
			deny: "agent joe has no token for app tickets, and its sponsor alice has not allowed agents on their tickets connection. alice allows it " + page +
				", or an administrator sets the agent's own with strazactl connect tickets --user joe"},
		{name: "joe after alice's opt-in", tok: joeTok, user: joe.ID, tool: "sponsor_on", source: "sponsor", owner: alice.ID, credID: aliceRow.ID,
			outcome: "ok", status: 200, text: "caller alice", hits: 1, before: func(t *testing.T) {
				t.Helper()
				if code := adminReq(t, http.MethodPatch, base+"/v1/connect/tickets", aliceTok, map[string]any{"allow_agents": true}, nil); code != http.StatusOK {
					t.Fatalf("opt-in = %d", code)
				}
			}},
		{name: "the API answers 401", tok: aliceTok, user: alice.ID, tool: "denied", source: "own", credID: aliceRow.ID, outcome: "error", cls: "credential_rejected", status: 401,
			failed: "Straza: the MCP server tickets refused the credential Straza sent with the call (HTTP 401 Unauthorized), so the call did not run. " +
				"Tell the user, so that the user connects to tickets again with straza connect tickets.", hits: 1},
		{name: "the API echoes the token", tok: aliceTok, user: alice.ID, tool: "echo", source: "own", credID: aliceRow.ID, outcome: "error", cls: "reply_withheld",
			text: fmt.Sprintf(credentialEchoMsg, "echo", "tickets"), hits: 1},
		{name: "a stored token with a line feed", tok: cyTok, user: cy.ID, tool: "unsafe", source: "own", credID: cyRow.ID, outcome: "error", cls: "upstream_failed",
			failed: unsafe},
		{name: "joe after alice's lock", tok: joeTok, user: joe.ID, tool: "locked",
			deny: "agent joe runs on the tickets connection of its sponsor alice, and alice is locked or disabled in Straza, so the call is refused. " +
				"An administrator gives joe a credential of its own or a sponsor who is active, or unlocks or enables alice", before: func(t *testing.T) {
				t.Helper()
				if code := adminReq(t, http.MethodPost, base+"/v1/admin/users/"+alice.ID+"/lock", kimTok, map[string]any{"reason": "suspected compromise"}, nil); code != http.StatusOK {
					t.Fatalf("lock = %d", code)
				}
			}},
	})
	var warns []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "the credential of tickets holds a line break or another character that an HTTP header cannot carry") {
			warns = append(warns, line)
		}
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "level=WARN") || strings.Contains(warns[0], "NEVER-LEAK") {
		t.Errorf("the log lines of the line feed = %q, want one Warn line without the token", warns)
	}

	// alice, unlocked and checked in again, and bob, now with his own row,
	// call at once.
	if code := adminReq(t, http.MethodPost, base+"/v1/admin/users/"+alice.ID+"/unlock", kimTok, nil, nil); code != http.StatusOK {
		t.Fatalf("unlock = %d", code)
	}
	aliceTok = sessionToken(t, base, "alice")
	bobRow, err := app.broker.SetToken(ctx, row.ID, bob.ID, bobToken, secrets.GrantMeta{})
	if err != nil {
		t.Fatal(err)
	}
	type answer struct{ who, raw string }
	answers := make(chan answer, 40)
	var wg sync.WaitGroup
	for range 20 {
		for who, tok := range map[string]string{"alice": aliceTok, "bob": bobTok} {
			wg.Go(func() {
				_, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "tickets__many", "arguments": map[string]any{}})
				answers <- answer{who, string(raw)}
			})
		}
	}
	wg.Wait()
	close(answers)
	n := 0
	for a := range answers {
		n++
		if !strings.Contains(a.raw, `"caller `+a.who+`"`) {
			t.Errorf("%s's call answered %.300s, want it to name %s", a.who, a.raw, a.who)
		}
	}
	if n != 40 {
		t.Errorf("%d answers, want 40", n)
	}
	for _, c := range []struct{ user, cred string }{{alice.ID, aliceRow.ID}, {bob.ID, bobRow.ID}} {
		awaitMCPRecords(t, app, 20, func(d map[string]any) bool {
			return isAllow("many")(d) && d["user"] == c.user && d["credentialId"] == c.cred && d["credentialSource"] == "own"
		})
	}
	awaitMCPRecords(t, app, 40, isAllow("many"))
	counts := map[string]int{}
	for _, h := range api.headers("/many") {
		counts[h]++
	}
	if len(counts) != 2 || counts["Bearer "+aliceToken] != 20 || counts["Bearer "+bobToken] != 20 {
		t.Errorf("the API got the headers %v, want each person's own token 20 times", counts)
	}
}

// TestRestCallerSignInRecords pins the calls of a rest server of the kind
// oauth with the provider keycloak through the gateway's handler: a
// person's grant runs as their own row, a person with no grant and a person
// whose grant expired are refused in the words that say to sign in, and a
// 401 names the person's sign-in again. Each call leaves exactly the
// records of its row.
func TestRestCallerSignInRecords(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(cfg *config.Config) {
		cfg.OAuth.RefreshInterval = time.Hour
		cfg.OAuth.Providers = map[string]config.OAuthProvider{"keycloak": {
			ClientID: "straza-connect", ClientSecret: "s3cret", AuthURL: "https://idp.example/auth", TokenURL: "https://idp.example/token",
		}}
	})
	ctx := context.Background()
	const aliceGrant = "gr-alice-NEVER-LEAK"
	api := newCallerAPI(t, map[string]string{aliceGrant: "alice"})
	alice := seedGatewayUser(t, app, "alice", "dev")
	bob := seedGatewayUser(t, app, "bob", "dev")
	row := installCallerRest(t, app, api, "desk", petOAuth, "own", "none", "expired", "denied")
	aliceRow, err := app.broker.SetGrant(ctx, row.ID, alice.ID, secrets.Grant{AccessToken: aliceGrant}, secrets.GrantMeta{Provider: "keycloak"})
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, bobTok := sessionToken(t, base, "alice"), sessionToken(t, base, "bob")
	past := time.Now().Add(-24 * time.Hour)
	runCallerRows(t, app, base, "desk", api, []callerRow{
		{name: "alice with her grant", tok: aliceTok, user: alice.ID, tool: "own", source: "own", credID: aliceRow.ID, outcome: "ok", status: 200, text: "caller alice", hits: 1},
		{name: "bob with no grant", tok: bobTok, user: bob.ID, tool: "none",
			deny: "MCP server desk needs your own keycloak sign-in and you have not connected. Run straza connect desk, or sign in on your credentials page at " + testConnectPage},
		{name: "bob with an expired grant", tok: bobTok, user: bob.ID, tool: "expired",
			deny: "your sign-in for app desk expired on " + past.UTC().Format("2006-01-02") + " (as it was recorded). Sign in again on your credentials page at " + testConnectPage,
			before: func(t *testing.T) {
				t.Helper()
				if _, err := app.broker.SetGrant(ctx, row.ID, bob.ID, secrets.Grant{AccessToken: "gr-bob-old"}, secrets.GrantMeta{Provider: "keycloak", ExpiresAt: &past}); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the API answers 401", tok: aliceTok, user: alice.ID, tool: "denied", source: "own", credID: aliceRow.ID, outcome: "error", cls: "credential_rejected", status: 401,
			failed: "Straza: the MCP server desk refused the credential Straza sent with the call (HTTP 401 Unauthorized), so the call did not run. " +
				"Tell the user, so that the user connects to desk again with straza connect desk.", hits: 1},
	})
}
