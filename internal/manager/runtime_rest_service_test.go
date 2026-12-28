package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// serviceCred is the credential block of kind service_token with grant at
// tokenURL for the client c1 and scopes.
func serviceCred(grant, tokenURL string, scopes ...string) string {
	list := ""
	if len(scopes) > 0 {
		list = ", scopes: [" + strings.Join(scopes, ", ") + "]"
	}
	return fmt.Sprintf("{kind: service_token, serviceToken: {grant: %s, tokenUrl: '%s', clientId: c1%s}}", grant, tokenURL, list)
}

// roleSecrets is a SecretSource for one server with a row for some roles
// and a row of the server's own, answered as the broker does: AppSecret the
// server's row, else the row of the role whose name sorts first, and
// ForRole the granting role's row, else the server's row. kinds holds the
// kind a row was stored for, by the role's name and "" for the server's
// row. A row it does not name was stored for whatever kind is asked. A row
// of another kind answers no secret, and ForRole names its scope.
type roleSecrets struct {
	mu     sync.Mutex
	server *Secret
	roles  map[string]*Secret
	kinds  map[string]string
}

func (s *roleSecrets) AppSecret(string) *Secret {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server != nil {
		return s.ofKind("", s.server, CredentialStatic)
	}
	names := make([]string, 0, len(s.roles))
	for n := range s.roles {
		names = append(names, n)
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	return s.ofKind(names[0], s.roles[names[0]], CredentialStatic)
}

func (s *roleSecrets) ForRole(_, granting, kind string) (*Secret, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.roles[granting]; r != nil {
		if s.ofKind(granting, r, kind) == nil {
			return nil, store.CredScopeRole
		}
		return r, ""
	}
	if s.server != nil && s.ofKind("", s.server, kind) == nil {
		return nil, store.CredScopeApp
	}
	return s.server, ""
}

// ofKind answers row, the row of scope, when it was stored for kind.
func (s *roleSecrets) ofKind(scope string, row *Secret, kind string) *Secret {
	if k, ok := s.kinds[scope]; ok && k != kind {
		return nil
	}
	return row
}

func (s *roleSecrets) ForUser(string, string) UserCredential { return UserCredential{} }

// restRuntimeOf answers the rest runtime that serves name now.
func restRuntimeOf(t *testing.T, mgr *Manager, name string) *RestRuntime {
	t.Helper()
	mgr.mu.RLock()
	inst := mgr.byName[name]
	mgr.mu.RUnlock()
	rt, ok := inst.runtime.(*RestRuntime)
	if !ok {
		t.Fatalf("%s runs on %T, want a rest runtime", name, inst.runtime)
	}
	return rt
}

// serviceManager installs the rest server api at base with the credential
// cred and the tools ts on a manager whose secrets are secrets, and waits
// until its probe settled it.
func serviceManager(t *testing.T, secrets SecretSource, base, cred string, ts ...string) *Manager {
	t.Helper()
	mgr := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	if _, err := mgr.Install(context.Background(), restManifest(t, base, cred, ts...), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitSettled(t, mgr, "api")
	return mgr
}

// kim is the caller of the manager tests of a server's own token.
var kim = Caller{UserID: "u-kim", User: "kim", GrantingRole: "dev", Session: "ses-1"}

// TestServiceTokenServerWithoutItsSecret pins that a stored service_token
// server with no secret starts and runs, and that Credential answers the
// sentence for the grant that names kim's granting role dev, and the
// nil-secret check of Manager.Call, which knows no role, the one that names
// none. For a private key it names the console and the file and not the
// prompt. Nothing is fetched. A manager with no broker answers the same,
// and so does a server whose only row is another role's.
func TestServiceTokenServerWithoutItsSecret(t *testing.T) {
	t.Parallel()
	const secretDev = "MCP server api gets its own token with a client secret, and none is stored for the server or for the role dev, which lets you call this tool. " +
		"An administrator sets one with strazactl apps secret set api, which asks for the value at a hidden prompt, or adds --role dev to set it for that role alone"
	const secretNone = "MCP server api gets its own token with a client secret, and none is stored for the server. " +
		"An administrator sets one with strazactl apps secret set api, which asks for the value at a hidden prompt"
	rows := []struct {
		name, grant      string
		secrets          SecretSource
		want, wantInCall string
	}{
		{"secret, broker true", "secret", &fakeSecrets{byApp: map[string]*Secret{}}, secretDev, secretNone},
		{"assertion, broker true", "assertion", &fakeSecrets{byApp: map[string]*Secret{}},
			`MCP server api gets its own token with a private key, and none is stored for the server or for the role dev, which lets you call this tool. An administrator pastes it on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api --role dev`,
			`MCP server api gets its own token with a private key, and none is stored for the server. An administrator pastes it on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`},
		{"secret, broker false", "secret", nil, secretDev, secretNone},
		{"secret, a row of another role only", "secret", &roleSecrets{roles: map[string]*Secret{"ops": {ID: "row-ops", Value: "the secret of ops"}}}, secretDev, secretNone},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			api := newRestAPI(t, answerWith(200, "fine"))
			addr := newTokenAddr(t, issueToken("the token"))
			mgr := serviceManager(t, row.secrets, api.URL, serviceCred(row.grant, addr.url()), restOKTool)
			if _, err := mgr.CredentialReady("api", kim); errText(err) != row.want {
				t.Errorf("CredentialReady = %v\nwant %q", err, row.want)
			}
			if res, err := mgr.Credential(ctx, "api", kim); err == nil || err.Error() != row.want || res.Secret != nil {
				t.Errorf("Credential = %v, %v\nwant %q", res, err, row.want)
			}
			if res, err := mgr.Call(ctx, "ses-1", "", "api", "items_get", []byte(`{"id":"1"}`), nil, nil); err == nil || err.Error() != row.wantInCall || res != nil {
				t.Errorf("a call with no secret = %v, %v\nwant %q", restTexts(res), err, row.wantInCall)
			}
			if addr.count() != 0 || api.hits.Load() != 0 {
				t.Errorf("the token address got %d requests and the API %d, want none", addr.count(), api.hits.Load())
			}
		})
	}
}

// keyRefusal is what a call to api reads, and the line the ring of api
// gets, when the stored row that call runs on looks like a private key
// while the grant is secret: the server's own row for role "", else the
// row of role.
func keyRefusal(role string) (text, line string) {
	if role == "" {
		return "Straza did not ask for the token of api, because its stored secret is a private key and its document asks for a client secret. Tell the user, so that an administrator stores the client secret: strazactl apps secret set api",
			"Straza did not ask for the token, because the stored secret is a private key and the document asks for a client secret. Store the client secret: strazactl apps secret set api"
	}
	return "Straza did not ask for the token of api, because the secret stored for the role " + role + " is a private key and its document asks for a client secret. Tell the user, so that an administrator stores the client secret: strazactl apps secret set api --role " + role,
		"Straza did not ask for the token, because the secret stored for the role " + role + " is a private key and the document asks for a client secret. Store the client secret: strazactl apps secret set api --role " + role
}

// cacheLines answers the lines the ring of api holds beside the manager's
// status lines.
func cacheLines(t *testing.T, mgr *Manager) []string {
	t.Helper()
	var out []string
	for _, l := range restRuntimeOf(t, mgr, "api").ring.Last(0) {
		if !strings.HasPrefix(l, "status → ") {
			out = append(out, l)
		}
	}
	return out
}

// keyCalls makes two calls of kim to api and fails unless each reads the
// refusal text with no pause, since nothing was asked, and the ring holds
// line once. It answers the refusal of the second call.
func keyCalls(t *testing.T, mgr *Manager, text, line string) error {
	t.Helper()
	var err error
	for i := range 2 {
		var res Resolved
		if res, err = mgr.Credential(context.Background(), "api", kim); err == nil || err.Error() != text || res.Secret != nil {
			t.Fatalf("call %d = %v, a secret %v\nwant %q", i+1, err, res.Secret != nil, text)
		}
	}
	if lines := cacheLines(t, mgr); len(lines) != 1 || lines[0] != line {
		t.Errorf("the ring holds %q\nwant the one line %q", lines, line)
	}
	return err
}

// TestServiceTokenKeyAfterGrantChange pins a server that got its own token
// with grant assertion and a stored private key, and whose document then
// asks for grant secret while no client secret is stored. Each call for a
// token is refused with the sentence, which names the role when the row is
// the role's, also beside a row of the server's own, and the server's own
// row names none. The ring gets its line once, and the token address gets
// no request, so the key never leaves as the password.
func TestServiceTokenKeyAfterGrantChange(t *testing.T) {
	t.Parallel()
	client := &Secret{ID: "row-server", Value: "the client secret of api"}
	rows := []struct {
		name    string
		secrets func(key *Secret) *roleSecrets
		role    string // the role the refusal names
	}{
		{"the server's own row", func(key *Secret) *roleSecrets { return &roleSecrets{server: key} }, ""},
		{"a role's row", func(key *Secret) *roleSecrets { return &roleSecrets{roles: map[string]*Secret{"dev": key}} }, "dev"},
		{"a role's row beside the server's", func(key *Secret) *roleSecrets {
			return &roleSecrets{server: client, roles: map[string]*Secret{"dev": key}}
		}, "dev"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			stored := servicePEM(t)
			addr := newTokenAddr(t, issueTokens(3600))
			mgr := serviceManager(t, row.secrets(&Secret{ID: "row-key", Value: stored}), "https://api.example.com", serviceCred("assertion", addr.url()), restOKTool)
			if res, err := mgr.Credential(ctx, "api", kim); err != nil || res.Secret == nil || res.Secret.Value != "tok-1" || addr.count() != 1 {
				t.Fatalf("Credential under grant assertion = %v with %d token requests, want tok-1 from one request", err, addr.count())
			}
			if _, err := mgr.Install(ctx, restManifest(t, "https://api.example.com", serviceCred("secret", addr.url()), restOKTool), store.AppSourceAPI); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, mgr, "api", StatusRunning)
			text, line := keyRefusal(row.role)
			keyCalls(t, mgr, text, line)
			if n := addr.count(); n != 1 {
				t.Errorf("after the grant change the token address got %d requests, want none, and the stored key was the password: %v", n-1, sentStored(addr.ask(n-1), stored))
			}
		})
	}
}

// TestServiceTokenKeyLinesOncePerRow pins how often the refusal of a row
// that looks like a private key is written: once for each row, the
// server's own and each role's, in the ring and as an Error line, also
// when calls through two rows come in turn. A third row adds one of each.
// After a good token the cache forgets them, so the line of a row that
// still holds a key is written once more. Nothing reaches the token
// address but the request of the good token.
func TestServiceTokenKeyLinesOncePerRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := servicePEM(t)
	addr := newTokenAddr(t, issueToken("the token"))
	secrets := &roleSecrets{server: &Secret{ID: "row-server", Value: key}, roles: map[string]*Secret{"dev": {ID: "row-dev", Value: key}}}
	mgr := serviceManager(t, secrets, "https://api.example.com", serviceCred("secret", addr.url()), restOKTool)
	logs := &lockedBuffer{}
	restRuntimeOf(t, mgr, "api").tokens.(*restTokens).log = slog.New(slog.NewTextHandler(logs, nil))
	ana := Caller{UserID: "u-ana", User: "ana", GrantingRole: "ops", Session: "ses-2"}
	bob := Caller{UserID: "u-bob", User: "bob", GrantingRole: "qa", Session: "ses-3"}
	_, own := keyRefusal("")
	_, dev := keyRefusal("dev")
	_, ops := keyRefusal("ops")
	// inTurn makes n calls, kim's through the row of dev and ana's through
	// the row of ops when it has one, else the server's own.
	inTurn := func(n int) {
		t.Helper()
		for i := range n {
			c := kim
			if i%2 == 1 {
				c = ana
			}
			if res, err := mgr.Credential(ctx, "api", c); err == nil || res.Secret != nil {
				t.Fatalf("call %d got a token", i+1)
			}
		}
	}
	written := func(step string, want ...string) {
		t.Helper()
		lines, errs := cacheLines(t, mgr), strings.Count(logs.String(), "level=ERROR")
		if !slices.Equal(lines, want) || errs != len(want) {
			t.Errorf("%s: the ring holds %q and the log %d Error lines\nwant %q and %d", step, lines, errs, want, len(want))
		}
	}
	inTurn(40)
	written("40 calls in turn through two rows", dev, own)
	secrets.mu.Lock()
	secrets.roles["ops"] = &Secret{ID: "row-ops", Value: key}
	secrets.mu.Unlock()
	inTurn(10)
	written("a third row", dev, own, ops)
	secrets.mu.Lock()
	secrets.server = &Secret{ID: "row-server", Value: "the client secret of api"}
	secrets.mu.Unlock()
	if res, err := mgr.Credential(ctx, "api", bob); err != nil || res.Secret == nil || res.Secret.Value != "the token" {
		t.Fatalf("bob's call through the server's client secret = %v, want the token", err)
	}
	inTurn(10)
	written("after a good token", dev, own, ops, dev, ops)
	if n := addr.count(); n != 1 {
		t.Errorf("the token address got %d requests, want the one of the good token", n)
	}
}

// TestServiceTokenKeyAsClientSecret pins the call of a server whose grant
// is secret and whose stored row looks like a private key, in each form.
// Each call is refused with the sentence before the token cache is asked,
// so the token address gets no request and a second call reads no pause.
// The ring gets its line once, and the log one Error line with the server.
// A client secret, also one that looks like a key, a certificate or a
// public key, is still sent as the password. No error, ring line or
// log line holds a part of the value.
func TestServiceTokenKeyAsClientSecret(t *testing.T) {
	t.Parallel()
	const logged = "manager: the token request of a server's own token was not sent, because the stored secret is a private key"
	type row struct {
		storedValue
		refused bool
	}
	var rows []row
	for _, v := range keyForms(t) {
		rows = append(rows, row{v, true})
	}
	for _, v := range clientSecrets(t) {
		rows = append(rows, row{v, false})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			addr := newTokenAddr(t, issueToken("the token"))
			mgr := serviceManager(t, &roleSecrets{server: &Secret{ID: "row-1", Value: row.value}}, "https://api.example.com", serviceCred("secret", addr.url()), restOKTool)
			rt := restRuntimeOf(t, mgr, "api")
			logs := &lockedBuffer{}
			rt.tokens.(*restTokens).log = slog.New(slog.NewTextHandler(logs, nil))
			defer func() {
				written := strings.Join(rt.ring.Last(0), "\n") + "\n" + logs.String()
				holdsNoValue(t, errors.New(written), row.value, row.der)
				for _, v := range append(addr.secrets(), url.QueryEscape(row.value)) {
					if strings.Contains(written, v) {
						t.Errorf("a ring or log line holds a value the token address saw or the stored value")
					}
				}
			}()
			if !row.refused {
				res, err := mgr.Credential(context.Background(), "api", kim)
				if err != nil || res.Secret == nil || res.Secret.Value != "the token" || addr.count() != 1 || !sentStored(addr.ask(0), row.value) {
					t.Fatalf("Credential = %v with %d requests, want the token of one request that sent the value as the password", err, addr.count())
				}
				if lines := cacheLines(t, mgr); len(lines) != 0 || strings.Contains(logs.String(), "level=ERROR") {
					t.Errorf("a client secret wrote %q to the ring or an Error line to the log", lines)
				}
				return
			}
			text, line := keyRefusal("")
			holdsNoValue(t, keyCalls(t, mgr, text, line), row.value, row.der)
			if n := addr.count(); n != 0 {
				t.Errorf("the token address got %d requests, want none", n)
			}
			if l := logs.String(); strings.Count(l, "level=ERROR") != 1 || !strings.Contains(l, "app=api") || !strings.Contains(l, logged) {
				t.Errorf("the log holds\n%s\nwant one Error line %q with the server", l, logged)
			}
		})
	}
}

// TestServiceTokenWithoutACache pins the fault of a service_token server
// whose runtime holds no token cache, which no valid document builds: a
// rest runtime built without one and a runtime of another kind each answer
// the fault's sentence as a fault of strazad, with no secret read.
func TestServiceTokenWithoutACache(t *testing.T) {
	t.Parallel()
	const want = "api gets its own token and its runtime holds no token cache, which is a fault in Straza. Tell the user, so that an administrator publishes the server again and reports the fault"
	mf := restManifest(t, "https://api.example.com", serviceCred("secret", "https://login.example.com/token"), restOKTool)
	rows := []struct {
		name string
		rt   Runtime
	}{
		{"a rest runtime with no cache", NewRestRuntime("api", *mf.Straza.Runtime.Rest, restKey, nil)},
		{"a runtime of another kind", &statusRuntime{}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			secrets := &fakeSecrets{byApp: map[string]*Secret{"app-1": {ID: "row-1", Value: "the client secret"}}}
			mgr := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour})
			mgr.register(&instance{app: store.App{ID: "app-1", Name: "api"}, manifest: mf, runtime: row.rt, ring: NewRing(8)})
			res, err := mgr.Credential(context.Background(), "api", kim)
			if err == nil || err.Error() != want || !ServerFault(err) || res.Secret != nil {
				t.Errorf("Credential = %+v, %v\nwant the fault %q", res, err, want)
			}
		})
	}
}

// TestServiceCredentialRowOrder pins which stored row a call's token is got
// with: the granting role's row even when another role's sorts before it,
// else the server's row, and never another role's row. The credential names
// that row and the source shared, and carries the token.
func TestServiceCredentialRowOrder(t *testing.T) {
	t.Parallel()
	alpha := &Secret{ID: "row-alpha", Value: "the secret of alpha"}
	beta := &Secret{ID: "row-beta", Value: "the secret of beta"}
	server := &Secret{ID: "row-server", Value: "the secret of the server"}
	rows := []struct {
		name     string
		granting string
		want     *Secret
	}{
		{"granting role first", "beta", beta},
		{"another held role's row is never used", "gamma", server},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			addr := newTokenAddr(t, func(w http.ResponseWriter, r *http.Request, _ int) string {
				_, escaped, _ := r.BasicAuth()
				secret, _ := url.QueryUnescape(escaped)
				tok := "token of " + secret
				writeToken(w, tok, 3600)
				return tok
			})
			secrets := &roleSecrets{server: server, roles: map[string]*Secret{"alpha": alpha, "beta": beta}}
			mgr := serviceManager(t, secrets, "https://api.example.com", serviceCred("secret", addr.url()), restOKTool)
			res, err := mgr.Credential(context.Background(), "api", Caller{UserID: "u-kim", User: "kim", GrantingRole: row.granting, Session: "ses-1"})
			if err != nil {
				t.Fatal(err)
			}
			rt := restRuntimeOf(t, mgr, "api")
			s := res.Secret
			if s == nil || s.ID != row.want.ID || s.Value != "token of "+row.want.Value || s.stored != row.want.Value || s.issuer != rt.tokens || res.Source != SourceShared {
				t.Errorf("Credential = %+v, %+v\nwant the row %s with its token, its secret, the runtime's cache and the source shared", res, s, row.want.ID)
			}
		})
	}
}

// TestServiceTokenThroughCall pins the call of a service_token server
// through Manager.Call: the token travels as Authorization: Bearer, a reply
// that holds the token, its Bearer form or the stored client secret is
// withheld, and a 401 answers RefusedError after one request and tells the
// cache, which drops a token 30 seconds old.
func TestServiceTokenThroughCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const stored = "the client secret of api"
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/token":
			_, _ = io.WriteString(w, "your token is "+strings.TrimPrefix(auth, "Bearer "))
		case "/bearer":
			w.Header().Set("X-Echo", auth)
			_, _ = io.WriteString(w, "ok")
		case "/secret":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "the client secret is "+stored)
		case "/denied":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			if auth == "Bearer server-token-1" {
				_, _ = io.WriteString(w, "fine with the token")
			}
		}
	})
	// A token shorter than echoMin is not scanned for, so these are longer.
	addr := newTokenAddr(t, func(w http.ResponseWriter, r *http.Request, n int) string {
		return issueToken(fmt.Sprintf("server-token-%d", n))(w, r, n)
	})
	mgr := serviceManager(t, &fakeSecrets{byApp: map[string]*Secret{}}, api.URL, serviceCred("secret", addr.url()),
		"{name: token_echo, access: read, description: Echoes., request: {method: GET, path: /token}}",
		"{name: bearer_echo, access: read, description: Echoes., request: {method: GET, path: /bearer}, responseHeaders: [X-Echo]}",
		"{name: secret_echo, access: read, description: Echoes., request: {method: GET, path: /secret}}",
		"{name: denied, access: read, description: Refuses., request: {method: GET, path: /denied}}",
		"{name: clean, access: read, description: Answers., request: {method: GET, path: /clean}}")
	clock := newFakeClock()
	restRuntimeOf(t, mgr, "api").tokens.(*restTokens).now = clock.now
	view, _ := mgr.View("api")
	mgr.opts.Secrets.(*fakeSecrets).set(view.ID, &Secret{ID: "row-1", Value: stored})
	res, err := mgr.Credential(ctx, "api", kim)
	if err != nil || res.Secret.Value != "server-token-1" {
		t.Fatalf("Credential = %+v, %v, want server-token-1", res, err)
	}
	secret := res.Secret
	rows := []struct {
		tool string
		want string // the text, "" for ErrCredentialEcho
	}{
		{"token_echo", ""}, {"bearer_echo", ""}, {"secret_echo", ""}, {"clean", "fine with the token"},
	}
	for _, row := range rows {
		got, err := mgr.Call(ctx, "ses-1", "", "api", row.tool, nil, secret, nil)
		switch {
		case row.want == "" && (got != nil || !errors.Is(err, ErrCredentialEcho)):
			t.Errorf("%s = %v, %v, want no result and ErrCredentialEcho", row.tool, restTexts(got), err)
		case row.want != "" && (err != nil || strings.Join(restTexts(got), "") != row.want):
			t.Errorf("%s = %v, %v, want %q", row.tool, restTexts(got), err, row.want)
		}
	}
	before := api.hits.Load()
	clock.set(31 * time.Second)
	_, err = mgr.Call(ctx, "ses-1", "", "api", "denied", nil, secret, nil)
	if refused := (*RefusedError)(nil); !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
		t.Fatalf("a 401 = %v, want RefusedError 401", err)
	}
	if n := api.hits.Load() - before; n != 1 {
		t.Errorf("the 401 call made %d API requests, want 1", n)
	}
	if res, err := mgr.Credential(ctx, "api", kim); err != nil || res.Secret.Value != "server-token-2" || addr.count() != 2 {
		t.Errorf("after the 401 Credential = %+v, %v with %d token requests, want server-token-2 from a second fetch", res, err, addr.count())
	}
}

// TestServiceTokenNewDocument pins that a publish of a changed document
// starts an empty cache: the next call fetches again, with the new scope.
func TestServiceTokenNewDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	addr := newTokenAddr(t, issueTokens(3600))
	secrets := &fakeSecrets{byApp: map[string]*Secret{}}
	mgr := serviceManager(t, secrets, "https://api.example.com", serviceCred("secret", addr.url(), "read"), restOKTool)
	view, _ := mgr.View("api")
	secrets.set(view.ID, &Secret{ID: "row-1", Value: "the client secret"})
	for range 2 {
		if res, err := mgr.Credential(ctx, "api", kim); err != nil || res.Secret.Value != "tok-1" {
			t.Fatalf("Credential = %+v, %v, want tok-1", res, err)
		}
	}
	if _, err := mgr.Install(ctx, restManifest(t, "https://api.example.com", serviceCred("secret", addr.url(), "write"), restOKTool), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "api", StatusRunning)
	if res, err := mgr.Credential(ctx, "api", kim); err != nil || res.Secret.Value != "tok-2" {
		t.Fatalf("Credential after the publish = %+v, %v, want tok-2", res, err)
	}
	if n := addr.count(); n != 2 || addr.ask(0).form.Get("scope") != "read" || addr.ask(1).form.Get("scope") != "write" {
		t.Errorf("the token address got %d requests, want 2, with the scope read and then write", n)
	}
}

// TestServiceTokenAfterAPublish pins the refusal of a token that the cache
// of the runtime serving the call did not issue: a publish between the
// token and the call into a changed rest document, a remote server or a
// static rest server under the same name, and a secret with no issuer on a
// runtime with a cache. Nothing is sent, and the error wraps ErrNotReady.
func TestServiceTokenAfterAPublish(t *testing.T) {
	t.Parallel()
	const want = "api was published again while this call waited for its token, so the call was not sent"
	up := newUpstreamEcho(t)
	remote := fmt.Sprintf("apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: api}\nserver: {name: example/api, version: \"1.0.0\"}\n"+
		"straza:\n  runtime:\n    kind: remote\n    remote: {url: '%s'}\n  credential: %s\n", up.URL, restBearer)
	rows := []struct {
		name    string
		publish func(t *testing.T, api, tokenURL string) (Manifest, string)
		foreign bool // the call carries a secret no cache issued
	}{
		{name: "a changed rest document", publish: func(t *testing.T, api, tokenURL string) (Manifest, string) {
			return restManifest(t, api, serviceCred("secret", tokenURL, "write"), restOKTool), "items_get"
		}},
		{name: "a remote server", publish: func(t *testing.T, _, _ string) (Manifest, string) {
			mf, err := Parse([]byte(remote))
			if err != nil {
				t.Fatal(err)
			}
			return mf, "echo"
		}},
		{name: "a static rest server", publish: func(t *testing.T, api, _ string) (Manifest, string) {
			return restManifest(t, api, restBearer, restOKTool), "items_get"
		}},
		{name: "a foreign secret on a cache", foreign: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			api := newRestAPI(t, answerWith(200, "fine"))
			addr := newTokenAddr(t, issueTokens(3600))
			secrets := &fakeSecrets{byApp: map[string]*Secret{}}
			mgr := serviceManager(t, secrets, api.URL, serviceCred("secret", addr.url(), "read"), restOKTool)
			view, _ := mgr.View("api")
			secrets.set(view.ID, &Secret{ID: "row-1", Value: "the client secret"})
			res, err := mgr.Credential(ctx, "api", kim)
			if err != nil {
				t.Fatal(err)
			}
			secret, tool := res.Secret, "items_get"
			if row.foreign {
				secret = &Secret{ID: "row-1", Value: "a value no cache issued"}
			} else {
				var mf Manifest
				mf, tool = row.publish(t, api.URL, addr.url())
				if _, err := mgr.Install(ctx, mf, store.AppSourceAPI); err != nil {
					t.Fatal(err)
				}
				waitStatus(t, mgr, "api", StatusRunning)
			}
			up.mu.Lock()
			upBefore := len(up.headers)
			up.mu.Unlock()
			got, err := mgr.Call(ctx, "ses-1", "", "api", tool, []byte(`{"id":"1","text":"hi"}`), secret, nil)
			if got != nil || err == nil || err.Error() != want || !errors.Is(err, ErrNotReady) {
				t.Errorf("Call = %v, %v\nwant %q wrapping ErrNotReady", restTexts(got), err, want)
			}
			up.mu.Lock()
			upAfter := len(up.headers)
			up.mu.Unlock()
			if api.hits.Load() != 0 || upAfter != upBefore {
				t.Errorf("the API got %d requests and the remote server %d, want none", api.hits.Load(), upAfter-upBefore)
			}
		})
	}
}
