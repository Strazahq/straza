package manager

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// The status details of a rest server whose own stored secret was saved
// for the other credential kind, for the server api.
const (
	apiOtherKind    = "api's stored secret was saved for the other credential type. Every call fails until it is stored again. Store it on the server's page or with strazactl apps secret set api."
	apiSharedOther  = "api's shared secret was saved for the other credential type. An agent that falls back to it is refused until it is stored again. Store it on the server's page or with strazactl apps secret set api."
	restTokenURL    = "https://login.example.com/oauth/token"
	restTokenShared = `{kind: token, agents: shared, inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}}`
)

// noCredReads is a store whose every read of credential rows fails, so a
// status that read one would show it.
type noCredReads struct{ store.Store }

func (s noCredReads) Credentials() store.CredentialRepo {
	return failedCreds{CredentialRepo: s.Store.Credentials()}
}

// failedCreds is the credential repo of a noCredReads.
type failedCreds struct{ store.CredentialRepo }

var errCredRead = errors.New("this store refuses every read of credentials")

func (failedCreds) GetByID(context.Context, string) (store.Credential, error) {
	return store.Credential{}, errCredRead
}

func (failedCreds) ListByApp(context.Context, string) ([]store.Credential, error) {
	return nil, errCredRead
}

func (failedCreds) ListByOwner(context.Context, string, string) ([]store.Credential, error) {
	return nil, errCredRead
}

// TestRestStatusReadsTheServersOwnSecret pins the status of a rest server
// for each credential kind against each state of the server's own row:
// none, stored for the kind the server reads, stored for the other kind,
// and stored for the other kind beside a role's row of the kind read. A
// static or service_token server is degraded with the sentence of the
// draft check while its row was stored for the other kind, whatever a role
// holds, and a token or oauth server whose agents fall back to the shared
// secret is degraded while that row was stored for the other kind. Every
// other case runs, among them a server with no row of its own and a
// manager with no broker. The store refuses every read of credentials,
// which no status needs. The tools stay listed while the server is
// degraded, and a call is refused with the sentence that names the row
// stored for the other kind.
func TestRestStatusReadsTheServersOwnSecret(t *testing.T) {
	t.Parallel()
	agent := Caller{UserID: "u-joe", User: "joe", GrantingRole: "dev", Agent: true, Session: "ses-1"}
	servers := []struct {
		name, cred   string
		reads, other string
		caller       Caller
		// The detail for a row of the other kind and the refusal of a call
		// on it, empty where the server runs.
		otherDetail, otherCall string
	}{
		{name: "static", cred: restBearer, reads: CredentialStatic, other: CredentialServiceToken, caller: kim, otherDetail: apiOtherKind,
			otherCall: "MCP server api sends a stored secret, and the one stored for the server was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
		{name: "service_token with a client secret", cred: serviceCred("secret", restTokenURL), reads: CredentialServiceToken, other: CredentialStatic, caller: kim, otherDetail: apiOtherKind,
			otherCall: "MCP server api gets its own token with a client secret, and the secret stored for the server was saved to be sent as it is, so Straza does not use it at the token address. An administrator stores the client secret again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
		{name: "service_token with a private key", cred: serviceCred("assertion", restTokenURL), reads: CredentialServiceToken, other: CredentialStatic, caller: kim, otherDetail: apiOtherKind,
			otherCall: `MCP server api gets its own token with a private key, and the secret stored for the server was saved to be sent as it is, so Straza does not sign with it. An administrator pastes the key on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`},
		{name: "service_token that Straza signs", cred: signedCred, reads: CredentialServiceToken, other: CredentialStatic, caller: kim, otherDetail: apiOtherKind,
			otherCall: `MCP server api gets its own token with a private key, and the secret stored for the server was saved to be sent as it is, so Straza does not sign with it. An administrator pastes the key on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`},
		{name: "token with agents shared", cred: restTokenShared, reads: CredentialStatic, other: CredentialServiceToken, caller: agent, otherDetail: apiSharedOther,
			otherCall: "agent joe has no token for app api, and the shared secret stored for the server was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
		{name: "oauth with agents shared", cred: `{kind: oauth, agents: shared, oauth: {provider: keycloak}, inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}}`,
			reads: CredentialStatic, other: CredentialServiceToken, caller: agent, otherDetail: apiSharedOther,
			otherCall: "agent joe has no api sign-in of its own, and the shared secret stored for the server was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
		{name: "token with agents own", cred: `{kind: token, inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}}`,
			reads: CredentialStatic, other: CredentialServiceToken, caller: agent},
		{name: "no credential", reads: CredentialStatic, other: CredentialServiceToken, caller: kim},
	}
	states := []struct {
		name string
		// kind is the kind the server's own row was stored for: "" for no
		// row, read for the kind the server reads, other for the other.
		kind string
		// role gives the role dev a row stored for the kind the server reads.
		role bool
	}{
		{"no row of its own", "", false},
		{"its own row stored for the kind it reads", "read", false},
		{"its own row stored for the other kind", "other", false},
		{"its own row stored for the other kind beside a role's row of the kind it reads", "other", true},
	}
	for _, srv := range servers {
		for _, st := range states {
			t.Run(srv.name+", "+st.name, func(t *testing.T) {
				t.Parallel()
				secrets := &roleSecrets{roles: map[string]*Secret{}, kinds: map[string]string{}}
				want := ""
				switch st.kind {
				case "read":
					secrets.server, secrets.kinds[""] = &Secret{ID: "row-server", Value: "the stored secret of the server"}, srv.reads
				case "other":
					secrets.server, secrets.kinds[""] = &Secret{ID: "row-server", Value: "the stored secret of the server"}, srv.other
					want = srv.otherDetail
				}
				if st.role {
					secrets.roles["dev"], secrets.kinds["dev"] = &Secret{ID: "row-dev", Value: "the stored secret of dev"}, srv.reads
				}
				mgr := restStatusManager(t, secrets, srv.cred)
				assertRestStatus(t, mgr, want)
				if want == "" || st.role {
					return
				}
				if _, err := mgr.Credential(context.Background(), "api", srv.caller); err == nil || err.Error() != srv.otherCall {
					t.Errorf("a call while degraded is refused with %v\nwant %q", err, srv.otherCall)
				}
			})
		}
	}
	t.Run("a static server on a manager with no broker", func(t *testing.T) {
		t.Parallel()
		assertRestStatus(t, restStatusManager(t, nil, restBearer), "")
	})
}

// TestRestStatusFollowsAStore pins that a later probe follows the server's
// own row: a static rest server with no row runs, a store of its row keeps
// it running, a row stored again for the other kind degrades it without a
// healthy stamp, stored once more for static it runs, and with the row
// removed it runs.
func TestRestStatusFollowsAStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	secrets := &roleSecrets{kinds: map[string]string{}}
	mgr := restStatusManager(t, secrets, restBearer)
	row := assertRestStatus(t, mgr, "")
	steps := []struct {
		name   string
		server *Secret
		kind   string
		want   string
	}{
		{"its row stored for static", &Secret{ID: "row-server", Value: "the stored secret of the server"}, CredentialStatic, ""},
		{"its row stored again for the other kind", &Secret{ID: "row-server", Value: "the stored secret of the server"}, CredentialServiceToken, apiOtherKind},
		{"its row stored once more for static", &Secret{ID: "row-server", Value: "the stored secret of the server"}, CredentialStatic, ""},
		{"its row removed", nil, "", ""},
	}
	healthy := row.LastHealthy
	for _, step := range steps {
		secrets.mu.Lock()
		secrets.server = step.server
		secrets.kinds[""] = step.kind
		if step.server == nil {
			delete(secrets.kinds, "")
		}
		secrets.mu.Unlock()
		mgr.SecretUpdated(ctx, row.ID)
		t.Run(step.name, func(t *testing.T) {
			v := assertRestStatus(t, mgr, step.want)
			switch {
			case step.want == "" && (v.LastHealthy.IsZero() || v.LastHealthy.Before(healthy)):
				t.Errorf("api runs and its healthy stamp %v is not at or after %v", v.LastHealthy, healthy)
			case step.want != "" && !v.LastHealthy.Equal(healthy):
				t.Errorf("degraded api was stamped healthy at %v", v.LastHealthy)
			}
			healthy = v.LastHealthy
		})
	}
}

// heldSecrets is a broker whose next ForRole, once hold is set, reads its
// answer and then waits for release before it gives it.
type heldSecrets struct {
	*roleSecrets
	hold             atomic.Bool
	entered, release chan struct{}
}

func (s *heldSecrets) ForRole(appID, role, kind string) (*Secret, string) {
	secret, other := s.roleSecrets.ForRole(appID, role, kind)
	if s.hold.CompareAndSwap(true, false) {
		close(s.entered)
		<-s.release
	}
	return secret, other
}

// TestRestStatusTickCannotOverwriteASecretWrite pins the order a health
// check and a secret route can meet in: the health check's probe of a
// static rest server reads its row stored for the other kind, the row is
// stored again for static, and the route's probe settles, and only then
// does the health check write. The route's status stands, because the
// read of the fault and the write that follows it are one step.
func TestRestStatusTickCannotOverwriteASecretWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	secrets := &heldSecrets{roleSecrets: &roleSecrets{server: &Secret{ID: "row-server", Value: "the stored secret of the server"},
		kinds: map[string]string{"": CredentialServiceToken}}, entered: make(chan struct{}), release: make(chan struct{})}
	mgr := restStatusManager(t, secrets, restBearer)
	row := assertRestStatus(t, mgr, apiOtherKind)

	secrets.hold.Store(true)
	tick := make(chan struct{})
	go func() { defer close(tick); mgr.HealthCheck(ctx) }()
	<-secrets.entered

	secrets.mu.Lock()
	secrets.kinds[""] = CredentialStatic
	secrets.mu.Unlock()
	route := make(chan struct{})
	go func() { defer close(route); mgr.SecretUpdated(ctx, row.ID) }()
	// Without one step the route settles here, while the health check
	// holds what it read. With it the route waits for the health check.
	select {
	case <-route:
	case <-time.After(300 * time.Millisecond):
	}
	close(secrets.release)
	<-tick
	<-route
	assertRestStatus(t, mgr, "")
}

// TestRestStatusBootSettlesAndTellsTheCatalogs pins that a static rest
// server with no row of its own, loaded at a start of strazad with its
// deployment already announced, settles running at its first probe and
// its catalog subscribers hear it, on a store that refuses every read of
// credentials.
func TestRestStatusBootSettlesAndTellsTheCatalogs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := noCredReads{Store: testStore(t)}
	first := New(Options{Store: st, Secrets: &roleSecrets{}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	if _, err := first.Install(ctx, restManifest(t, "https://api.example.com", restBearer, restOKTool), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	first.stopAll()

	boot := New(Options{Store: st, Secrets: &roleSecrets{}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(boot.stopAll)
	var changes atomic.Int32
	boot.OnChange(func() { changes.Add(1) })
	if err := boot.Load(ctx); err != nil {
		t.Fatal(err)
	}
	assertRestStatus(t, boot, "")
	if changes.Load() == 0 {
		t.Error("api settled running at its first probe and no catalog subscriber heard a change")
	}
}

// TestRestStatusLeavesOtherRuntimes pins that a server of another runtime
// whose own row was stored for the other kind does not read the detail a
// rest server reads then: a command server and a container wait for a
// credential, and a remote server reads its probe's reason.
func TestRestStatusLeavesOtherRuntimes(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	old := DefaultDockerBin
	DefaultDockerBin = exe
	t.Cleanup(func() { DefaultDockerBin = old })

	srv := mcp.NewServer(&mcp.Implementation{Name: "remote", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "ping", Description: "ping"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
		})
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(up.Close)

	static := &CredentialSpec{Kind: CredentialStatic, Inject: &InjectSpec{As: InjectEnv, Name: "TOKEN"}}
	helper := helperSpec(t)
	rows := []struct {
		name    string
		runtime RuntimeSpec
		cred    *CredentialSpec
		status  string
	}{
		{"a command server", RuntimeSpec{Kind: RuntimeCommand, Command: &helper}, static, StatusPending},
		{"a container", RuntimeSpec{Kind: RuntimeOCI, OCI: &OCISpec{Image: "straza.test/fake-image", Sandbox: "none",
			Env: []EnvVar{{Name: "STRAZA_MCP_HELPER", Value: "1"}}}}, static, StatusPending},
		{"a remote server", RuntimeSpec{Kind: RuntimeRemote, Remote: &RemoteSpec{URL: up.URL}},
			&CredentialSpec{Kind: CredentialStatic, Inject: &InjectSpec{As: InjectHeader, Name: "Authorization", Template: "Bearer " + SecretPlaceholder}}, StatusDegraded},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			m := Manifest{APIVersion: APIVersion, Kind: "App", Metadata: Metadata{Name: "api"},
				Server: map[string]any{"name": "straza.test/api", "version": "1.0.0"},
				Straza: Extensions{Runtime: tc.runtime, Credential: tc.cred}}
			raw, err := m.YAML()
			if err != nil {
				t.Fatal(err)
			}
			mf, err := Parse(raw)
			if err != nil {
				t.Fatalf("the manifest is invalid: %v", err)
			}
			secrets := &roleSecrets{server: &Secret{ID: "row-server", Value: "the stored secret of the server"}, kinds: map[string]string{"": CredentialServiceToken}}
			mgr := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
			t.Cleanup(mgr.stopAll)
			if _, err := mgr.Install(context.Background(), mf, store.AppSourceAPI); err != nil {
				t.Fatal(err)
			}
			if v := waitStatus(t, mgr, "api", tc.status); v.Detail == apiOtherKind {
				t.Errorf("api reads %s with the detail of a rest server, %q", v.Status, v.Detail)
			}
		})
	}
}

// restStatusManager installs the rest server api with restOKTool and the
// credential cred, none when it is empty, on a manager whose broker is
// secrets, none when it is nil, over a store that refuses every read of
// credentials.
func restStatusManager(t *testing.T, secrets SecretSource, cred string) *Manager {
	t.Helper()
	mgr := New(Options{Store: noCredReads{Store: testStore(t)}, Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	if _, err := mgr.Install(context.Background(), restManifest(t, "https://api.example.com", cred, restOKTool), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	return mgr
}

// assertRestStatus checks that api settled degraded with detail, or
// running with no detail when detail is empty, and that its tool stays
// listed either way, and answers its view.
func assertRestStatus(t *testing.T, mgr *Manager, detail string) AppView {
	t.Helper()
	status := StatusRunning
	if detail != "" {
		status = StatusDegraded
	}
	v, ok := mgr.View("api")
	if !ok || v.Status != status || v.Detail != detail {
		t.Errorf("api reads %q with the detail %q (managed %v)\nwant %q with %q", v.Status, v.Detail, ok, status, detail)
	}
	if names := toolNames(v); !slices.Equal(names, []string{"items_get"}) {
		t.Errorf("api lists the tools %v while %s, want items_get", names, v.Status)
	}
	return v
}

// waitSettled waits until a probe settled app running or degraded, the
// two states that serve its tools, and answers its view.
func waitSettled(t *testing.T, mgr *Manager, app string) AppView {
	t.Helper()
	var last AppView
	waitFor(t, 15*time.Second, "app "+app+" settled", func() bool {
		v, ok := mgr.View(app)
		last = v
		return ok && (v.Status == StatusRunning || v.Status == StatusDegraded)
	})
	return last
}

// TestRestStatusLeavesARemoteServerOnTheSharedSecret pins the runtime check
// of restSecretFault with the one setup of another runtime that reaches it:
// a remote server whose agents fall back to the shared secret and whose own
// row was stored for the other kind settles running with no detail.
func TestRestStatusLeavesARemoteServerOnTheSharedSecret(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "remote", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "ping", Description: "ping"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
		})
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(up.Close)
	m := Manifest{APIVersion: APIVersion, Kind: "App", Metadata: Metadata{Name: "api"},
		Server: map[string]any{"name": "straza.test/api", "version": "1.0.0"},
		Straza: Extensions{Runtime: RuntimeSpec{Kind: RuntimeRemote, Remote: &RemoteSpec{URL: up.URL}},
			Credential: &CredentialSpec{Kind: CredentialToken, Agents: AgentsShared,
				Inject: &InjectSpec{As: InjectHeader, Name: "Authorization", Template: "Bearer " + SecretPlaceholder}}}}
	raw, err := m.YAML()
	if err != nil {
		t.Fatal(err)
	}
	mf, err := Parse(raw)
	if err != nil {
		t.Fatalf("the manifest is invalid: %v", err)
	}
	secrets := &roleSecrets{server: &Secret{ID: "row-server", Value: "the stored secret of the server"}, kinds: map[string]string{"": CredentialServiceToken}}
	mgr := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	if _, err := mgr.Install(context.Background(), mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	v := waitSettled(t, mgr, "api")
	if v.Status != StatusRunning || v.Detail != "" {
		t.Errorf("the remote server reads %s with %q, want running with no detail", v.Status, v.Detail)
	}
}
