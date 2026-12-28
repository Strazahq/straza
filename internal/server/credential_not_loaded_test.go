package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// notLoadedSentence is what a route answers when a change of a credential
// landed and this process could not load it.
const notLoadedSentence = "The change was stored, but this Straza server could not load it, because its database did not answer. " +
	"Straza tries again on its own, and until then a call that needs the credential can be refused. Do not send it again."

// loadFaultStore fails the read of the servers list while failing is set,
// and runs onFail, when a test set it, ahead of each such failure.
// The load of the credentials into memory reads that list and the writes of
// a credential do not, so a change made meanwhile lands and is not loaded.
// While slow is set, that read takes as long as it says. loads counts the
// reads and deletes the statements that remove credentials. While lost is
// set, the removal of a person's rows lands and answers an error.
type loadFaultStore struct {
	store.Store
	failing        atomic.Bool
	onFail         atomic.Pointer[func()]
	slow           atomic.Int64
	loads, deletes atomic.Int64
	lost           atomic.Bool
}

func (s *loadFaultStore) Apps() store.AppRepo { return loadFaultApps{s.Store.Apps(), s} }

func (s *loadFaultStore) Credentials() store.CredentialRepo {
	return loadFaultCredentials{s.Store.Credentials(), s}
}

type loadFaultCredentials struct {
	store.CredentialRepo
	s *loadFaultStore
}

func (r loadFaultCredentials) Delete(ctx context.Context, id string) error {
	r.s.deletes.Add(1)
	return r.CredentialRepo.Delete(ctx, id)
}

func (r loadFaultCredentials) DeleteByOwner(ctx context.Context, scope, owner string) ([]store.Credential, error) {
	r.s.deletes.Add(1)
	rows, err := r.CredentialRepo.DeleteByOwner(ctx, scope, owner)
	if r.s.lost.Load() {
		return nil, errors.New("the answer of the delete was lost")
	}
	return rows, err
}

type loadFaultApps struct {
	store.AppRepo
	s *loadFaultStore
}

func (r loadFaultApps) List(ctx context.Context) ([]store.App, error) {
	r.s.loads.Add(1)
	if d := r.s.slow.Load(); d > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(d)):
		}
	}
	if r.s.failing.Load() {
		if f := r.s.onFail.Load(); f != nil {
			(*f)()
		}
		return nil, errors.New("the database did not answer")
	}
	return r.AppRepo.List(ctx)
}

// testAppLoadFault boots a full standalone strazad over a loadFaultStore,
// with loopback upstreams allowed.
func testAppLoadFault(t *testing.T, log *slog.Logger, mutators ...func(*config.Config)) (*App, string, *loadFaultStore) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		Profile: config.ProfileStandalone, DataDir: dir,
		Server: config.Server{Listen: "127.0.0.1:0"},
		Log:    config.Log{Level: "error", Format: "json"},
		Store:  config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(dir, "straza.db")},
		Events: config.Events{Embedded: true},
		Apps:   config.Apps{HealthInterval: time.Hour, AllowLoopbackUpstreams: true},
		Governance: config.Governance{OfflineGraceTTL: 15 * time.Minute, LocalToolDefault: config.EffectAllow,
			AuditBackpressure: config.BackpressureDrop},
	}
	for _, mutate := range mutators {
		mutate(&cfg)
	}
	seedStoreTemplate(t, cfg)
	raw, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fs := &loadFaultStore{Store: raw}
	ctx, cancel := context.WithCancel(context.Background())
	app, err := build(ctx, cfg, log, fs)
	if err != nil {
		cancel()
		t.Fatalf("build: %v", err)
	}
	app.gateway.notify.SetDelay(0)
	base := "http://" + app.Addr()
	app.cfg.Server.PublicURL = base
	if app.tokens, err = authn.NewTokenService(ctx, app.store.SigningKeys(), app.kek, base, 0); err != nil {
		cancel()
		app.close()
		t.Fatal(err)
	}
	app.http.Handler = app.routes()
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("app shutdown timed out")
		}
	})
	return app, base, fs
}

// installStaticEcho installs a remote server that takes one shared secret
// in the Authorization header, stores secret for it, reaches every tool
// from dev and waits for it to run.
func installStaticEcho(t *testing.T, app *App, up *gatewayUpstream, name, secret string) store.App {
	t.Helper()
	ctx := context.Background()
	mf, err := managerParse(t, fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: %s}
server: {name: straza.test/%s, version: "1.0.0"}
straza:
  runtime:
    kind: remote
    remote: {url: %q}
  credential:
    kind: static
    inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}
`, name, name, up.URL))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.broker.Set(ctx, row.ID, "", store.CredStatic, secret); err != nil {
		t.Fatal(err)
	}
	app.manager.SecretUpdated(ctx, row.ID)
	catReach(t, app, "dev", row, `["*"]`)
	catWaitRunning(t, app, name)
	return row
}

// TestStoredButNotLoadedIsRecorded pins every route that changes a stored
// credential when the change lands and the load of the credentials after it
// fails: the answer is 503 with the sentence, and the change leaves the one
// record and the one event to the other replicas that it leaves on success.
// A deactivation by an identity manager and the delete of a user answer as
// on success, and log no failed delete for a row that is gone.
func TestStoredButNotLoadedIsRecorded(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	provider := startOAuthProviderMock(t, 0)
	app, base, fs := testAppLoadFault(t, log, withOAuthGithub(provider))
	ctx := context.Background()
	up, gh := startGatewayUpstream(t), startGithubMock(t)
	alice := seedGatewayUser(t, app, "alice", "dev")
	seedGatewayUser(t, app, "kim", AdminRole)
	joe := seedAgent(t, app, "joe", "alice", "dev")
	static := installStaticEcho(t, app, up, "statapp", "the first secret")
	role, err := app.store.Roles().GetByName(ctx, "reach-statapp")
	if err != nil {
		t.Fatal(err)
	}
	listed := putServer(t, app, listingManifest(up.URL))
	token := installTokenApp(t, app, up, "tokapp", "sponsor")
	github := installOAuthGithubApp(t, app, gh.URL)
	kimBearer, kimTok, aliceTok := loginDeviceFlow(t, base, "kim", "hunter2!"), sessionToken(t, base, "kim"), sessionToken(t, base, "alice")
	scim := mintProvisioningToken(t, base, kimBearer)
	leaver := scimCreateUser(t, base, scim, `{"userName":"leaver@x.io","active":true}`)
	deleted := scimCreateUser(t, base, scim, `{"userName":"deleted@x.io","active":true}`)
	for _, id := range []string{leaver, deleted} {
		if _, err := app.broker.SetToken(ctx, token.ID, id, "words of a leaver", secrets.GrantMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	authorize, _, _ := startConnect(t, base, aliceTok)
	resp, _ := browserReturn(t, authorize, provider, "alice")
	handed := handedOver(t, resp)

	send := func(method, path, bearer string, body any) func() (int, string) {
		return func() (int, string) {
			t.Helper()
			var raw []byte
			if body != nil {
				raw, _ = json.Marshal(body)
			}
			code, answer, _ := adminBytes(t, method, base+path, bearer, "application/json", raw)
			return code, string(answer)
		}
	}
	const admin, identity = "straza.audit.admin", "straza.identity.updated"
	cases := []struct {
		name            string
		send            func() (int, string)
		code            int // 503 with the sentence unless it is set
		subject, action string
		key, id         string // a field of the record and its value
		change, server  string // the event to the other replicas
		serverID        string
		// scope, owner and held are the row the change was about and
		// whether the store holds it afterwards.
		scope, owner string
		held         bool
	}{
		{name: "an administrator sets the server's secret", send: send("POST", "/v1/admin/apps/statapp/secrets", kimBearer, map[string]any{"value": "the second secret"}),
			subject: admin, action: "apps.secret.set", key: "scope", id: "app", change: "secret", server: "statapp", serverID: static.ID, scope: store.CredScopeApp, owner: static.ID, held: true},
		{name: "an administrator sets a role's secret", send: send("POST", "/v1/admin/apps/statapp/secrets", kimBearer, map[string]any{"value": "the role's secret", "role": role.Name}),
			subject: admin, action: "apps.secret.set", key: "role", id: role.Name, change: "secret", server: "statapp", serverID: static.ID, scope: store.CredScopeRole, owner: role.ID, held: true},
		{name: "an administrator removes a role's secret", send: send("DELETE", "/v1/admin/apps/statapp/secrets/"+role.Name, kimBearer, nil),
			subject: admin, action: "apps.secret.remove", key: "role", id: role.Name, change: "secret", server: "statapp", serverID: static.ID, scope: store.CredScopeRole, owner: role.ID},
		{name: "an administrator removes the server's secret", send: send("DELETE", "/v1/admin/apps/statapp/secrets", kimBearer, nil),
			subject: admin, action: "apps.secret.remove", key: "role", id: "", change: "secret", server: "statapp", serverID: static.ID, scope: store.CredScopeApp, owner: static.ID},
		{name: "an administrator sets a listing credential", send: send("POST", "/v1/admin/apps/objects-demo/objects/credential", kimBearer, map[string]any{"value": "words that list"}),
			subject: admin, action: "apps.secret.set", key: "scope", id: "listing", change: "secret", server: "objects-demo", serverID: listed.ID, scope: store.CredScopeListing, owner: listed.ID, held: true},
		{name: "an administrator removes a listing credential", send: send("DELETE", "/v1/admin/apps/objects-demo/objects/credential", kimBearer, nil),
			subject: admin, action: "apps.secret.remove", key: "scope", id: "listing", change: "secret", server: "objects-demo", serverID: listed.ID, scope: store.CredScopeListing, owner: listed.ID},
		{name: "a person pastes a token", send: send("POST", "/v1/connect/tokapp", aliceTok, map[string]any{"token": "words of alice"}),
			subject: identity, action: "token.connect", key: "user", id: alice.ID, change: "grant", server: "tokapp", serverID: token.ID, scope: store.CredScopeUser, owner: alice.ID, held: true},
		{name: "a person lets agents in", send: send("PATCH", "/v1/connect/tokapp", aliceTok, map[string]any{"allow_agents": true}),
			subject: identity, action: "connection.agents", key: "user", id: alice.ID, change: "grant", server: "tokapp", serverID: token.ID, scope: store.CredScopeUser, owner: alice.ID, held: true},
		{name: "a person disconnects", send: send("DELETE", "/v1/connect/tokapp", aliceTok, nil),
			subject: identity, action: "token.disconnect", key: "user", id: alice.ID, change: "grant", server: "tokapp", serverID: token.ID, scope: store.CredScopeUser, owner: alice.ID},
		{name: "an administrator pastes a token for an agent", send: send("POST", "/v1/connect/tokapp", kimTok, map[string]any{"token": "words of joe", "user": "joe"}),
			subject: identity, action: "token.connect", key: "user", id: joe.ID, change: "grant", server: "tokapp", serverID: token.ID, scope: store.CredScopeUser, owner: joe.ID, held: true},
		{name: "an administrator disconnects an agent", send: send("DELETE", "/v1/connect/tokapp?user=joe", kimTok, nil),
			subject: identity, action: "token.disconnect", key: "user", id: joe.ID, change: "grant", server: "tokapp", serverID: token.ID, scope: store.CredScopeUser, owner: joe.ID},
		{name: "a person's sign-in finishes", send: func() (int, string) {
			return finishConnect(t, base, aliceTok, map[string]string{"code": handed.Get("code"), "state": handed.Get("state")})
		}, subject: identity, action: "oauth.connect", key: "user", id: alice.ID, change: "grant", server: "github", serverID: github.ID, scope: store.CredScopeUser, owner: alice.ID, held: true},
		{name: "a person ends a sign-in", send: send("DELETE", "/v1/connect/github", aliceTok, nil),
			subject: identity, action: "oauth.disconnect", key: "user", id: alice.ID, change: "grant", server: "github", serverID: github.ID, scope: store.CredScopeUser, owner: alice.ID},
		{name: "an identity manager deactivates a person", code: http.StatusNoContent, send: send("DELETE", "/scim/v2/Users/"+leaver, scim, nil),
			subject: admin, action: "apps.grant.remove", key: "user", id: leaver, change: "grant", server: "tokapp", serverID: token.ID, scope: store.CredScopeUser, owner: leaver},
		{name: "an administrator deletes a person", code: http.StatusOK, send: send("DELETE", "/v1/admin/users/"+deleted, kimBearer, nil),
			subject: admin, action: "apps.grant.remove", key: "user", id: deleted, change: "grant", server: "tokapp", serverID: token.ID, scope: store.CredScopeUser, owner: deleted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := app.broker.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			since := outboxSince(t, app)
			fs.failing.Store(true)
			code, answer := tc.send()
			fs.failing.Store(false)
			want := tc.code
			if want == 0 {
				want = http.StatusServiceUnavailable
			}
			if code != want {
				t.Errorf("the answer = %d %s, want %d", code, answer, want)
			}
			if says := strings.Contains(answer, notLoadedSentence); says != (tc.code == 0) {
				t.Errorf("the answer %s holds the sentence %v, want %v", answer, says, tc.code == 0)
			}
			// The code tells this 503 from one that stored nothing.
			if coded := strings.Contains(answer, `"code":"stored_not_loaded"`); coded != (tc.code == 0) {
				t.Errorf("the answer %s holds the code stored_not_loaded %v, want %v", answer, coded, tc.code == 0)
			}
			if got := since(tc.subject, func(d map[string]any) bool { return d["action"] == tc.action }); len(got) != 1 || got[0][tc.key] != tc.id || got[0]["app"] != tc.server {
				t.Errorf("the %s records = %v, want one for %s with %s %q", tc.action, got, tc.server, tc.key, tc.id)
			}
			if got := since("straza.apps.updated", func(map[string]any) bool { return true }); len(got) != 1 || got[0]["change"] != tc.change || got[0]["app"] != tc.server {
				t.Errorf("the events = %v, want one with change %s for %s", got, tc.change, tc.server)
			}
			rows, err := app.store.Credentials().ListByOwner(ctx, tc.scope, tc.owner)
			if err != nil {
				t.Fatal(err)
			}
			held := false
			for _, row := range rows {
				held = held || row.AppID == tc.serverID
			}
			if held != tc.held {
				t.Errorf("the store holds the row %v, want %v", held, tc.held)
			}
		})
	}
	if strings.Contains(buf.String(), "grant delete failed") {
		t.Error("the log says that the delete of a removed row failed")
	}
}

// TestNotLoadedChangeOfAClientThatLeft pins that a disconnect whose load
// outlasts the client still leaves its one record and its one event: the
// row is gone, and a replica that misses the event would go on serving it.
func TestNotLoadedChangeOfAClientThatLeft(t *testing.T) {
	t.Parallel()
	log, _ := captureLogger()
	app, base, fs := testAppLoadFault(t, log)
	alice := seedGatewayUser(t, app, "alice", "dev")
	token := installTokenApp(t, app, startGatewayUpstream(t), "tokapp", "own")
	aliceTok := sessionToken(t, base, "alice")
	if _, err := app.broker.SetToken(context.Background(), token.ID, alice.ID, "words of alice", secrets.GrantMeta{}); err != nil {
		t.Fatal(err)
	}
	since := outboxSince(t, app)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	left := func() {
		leave()
		// The server notices a closed connection a moment later.
		time.Sleep(500 * time.Millisecond)
	}
	fs.onFail.Store(&left)
	fs.failing.Store(true)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+"/v1/connect/tokapp", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+aliceTok)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("the client read an answer %d, want it gone before the answer", resp.StatusCode)
	}
	every := func(map[string]any) bool { return true }
	waitFor(t, "the event to the other replicas", func() bool { return len(since("straza.apps.updated", every)) > 0 })
	fs.failing.Store(false)
	if got := since("straza.apps.updated", every); len(got) != 1 || got[0]["change"] != "grant" || got[0]["app"] != "tokapp" {
		t.Errorf("the events = %v, want one with change grant for tokapp", got)
	}
	if got := since("straza.identity.updated", func(d map[string]any) bool { return d["action"] == "token.disconnect" }); len(got) != 1 || got[0]["user"] != alice.ID {
		t.Errorf("the token.disconnect records = %v, want one for alice", got)
	}
	if rows := userGrants(t, app, alice.ID); len(rows) != 0 {
		t.Errorf("alice still holds %d rows", len(rows))
	}
}

// TestNotLoadedSecretIsLoadedAgain pins what the sentence promises: after a
// change whose load failed, calls that need it are refused, and once the
// database answers again they are served with the new value, with no further
// write and no event of another replica. A removed row stays refused.
func TestNotLoadedSecretIsLoadedAgain(t *testing.T) {
	t.Parallel()
	log, _ := captureLogger()
	app, base, fs := testAppLoadFault(t, log)
	up := startGatewayUpstream(t)
	seedGatewayUser(t, app, "alice", "dev")
	seedGatewayUser(t, app, "bob", "dev")
	seedGatewayUser(t, app, "kim", AdminRole)
	installStaticEcho(t, app, up, "statapp", "the first secret")
	installTokenApp(t, app, up, "tokapp", "own")
	catRecompile(t, app)
	kimBearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	aliceTok, bobTok := sessionToken(t, base, "alice"), sessionToken(t, base, "bob")
	if code := adminReq(t, http.MethodPost, base+"/v1/connect/tokapp", bobTok, map[string]any{"token": "words of bob"}, nil); code != http.StatusOK {
		t.Fatalf("bob's paste = %d", code)
	}
	for tok, server := range map[string]string{aliceTok: "statapp", bobTok: "tokapp"} {
		if raw := echoCall(t, base, tok, server); !strings.Contains(raw, "echo: hi") {
			t.Fatalf("a call on %s before the change = %s", server, raw)
		}
	}

	fs.failing.Store(true)
	for _, change := range []struct {
		method, path, bearer string
		body                 any
	}{
		{http.MethodPost, "/v1/admin/apps/statapp/secrets", kimBearer, map[string]any{"value": "the second secret"}},
		{http.MethodPost, "/v1/connect/tokapp", aliceTok, map[string]any{"token": "words of alice"}},
		{http.MethodDelete, "/v1/connect/tokapp", bobTok, nil},
	} {
		var out map[string]any
		if code := adminReq(t, change.method, base+change.path, change.bearer, change.body, &out); code != http.StatusServiceUnavailable || out["error"] != notLoadedSentence {
			t.Errorf("%s %s = %d %v, want 503 with the sentence", change.method, change.path, code, out)
		}
	}
	calls := []struct{ name, tok, server string }{
		{"alice on the shared secret", aliceTok, "statapp"},
		{"alice on her token", aliceTok, "tokapp"},
		{"bob on his removed token", bobTok, "tokapp"},
	}
	for _, c := range calls {
		if raw := echoCall(t, base, c.tok, c.server); !strings.Contains(raw, "the call was not sent") {
			t.Errorf("%s, before the load = %s, want a refusal", c.name, raw)
		}
	}
	// One attempt of the retry fails too, so the retry is seen to go on.
	time.Sleep(firstApplyRetry + time.Second)
	if raw := echoCall(t, base, aliceTok, "statapp"); !strings.Contains(raw, "the call was not sent") {
		t.Errorf("a call after a retry that failed = %s, want a refusal", raw)
	}
	fs.failing.Store(false)

	deadline := time.Now().Add(3*firstApplyRetry + 10*time.Second)
	for _, c := range calls[:2] {
		for {
			raw := echoCall(t, base, c.tok, c.server)
			if strings.Contains(raw, "echo: hi") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s is still refused after the database answers again: %s", c.name, raw)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for _, sent := range []string{"Bearer the second secret", "Bearer words of alice"} {
		if !up.sawAuth(sent) {
			t.Errorf("the upstream never saw %q", sent)
		}
	}
	if raw := echoCall(t, base, bobTok, "tokapp"); strings.Contains(raw, "echo: hi") || !strings.Contains(raw, "the call was not sent") {
		t.Errorf("bob on his removed token after the load = %s, want a refusal", raw)
	}
}

// TestNotLoadedListingCredentialIsLoadedAgain pins the same promise for the
// listing credential alone: this process answers no listing credential while
// the load fails, and the new one once the database answers again.
func TestNotLoadedListingCredentialIsLoadedAgain(t *testing.T) {
	t.Parallel()
	log, _ := captureLogger()
	app, base, fs := testAppLoadFault(t, log)
	seedGatewayUser(t, app, "kim", AdminRole)
	kimBearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	listed := putServer(t, app, listingManifest(startGatewayUpstream(t).URL))
	if _, err := app.broker.SetListing(context.Background(), listed.ID, "the first words"); err != nil {
		t.Fatal(err)
	}
	fs.failing.Store(true)
	var out map[string]any
	if code := adminReq(t, http.MethodPost, base+"/v1/admin/apps/objects-demo/objects/credential", kimBearer, map[string]any{"value": "the second words"}, &out); code != http.StatusServiceUnavailable || out["error"] != notLoadedSentence {
		t.Errorf("the answer = %d %v, want 503 with the sentence", code, out)
	}
	if got := app.broker.ListingSecret(listed.ID); got != nil {
		t.Error("the replaced listing credential is still answered")
	}
	fs.failing.Store(false)
	deadline := time.Now().Add(3*firstApplyRetry + 10*time.Second)
	for app.broker.ListingSecret(listed.ID) == nil && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if got := app.broker.ListingSecret(listed.ID); got == nil || got.Value != "the second words" {
		t.Error("the new listing credential was not loaded once the database answered again")
	}
}
