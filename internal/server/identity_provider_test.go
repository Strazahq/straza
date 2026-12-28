package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
)

// switchIDP is an identity provider that a test takes down and brings up at
// one address. Down, it ends every connection without an answer.
type switchIDP struct {
	t      *testing.T
	srv    *httptest.Server
	answer atomic.Pointer[http.HandlerFunc]
	keys   map[string]ed25519.PrivateKey // the published keys by key id
}

func newSwitchIDP(t *testing.T) *switchIDP {
	t.Helper()
	p := &switchIDP{t: t, keys: map[string]ed25519.PrivateKey{}}
	for _, kid := range []string{"first", "second"} {
		_, p.keys[kid] = newEd25519(t)
	}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*p.answer.Load())(w, r) }))
	t.Cleanup(p.srv.Close)
	p.down()
	return p
}

func (p *switchIDP) set(h http.HandlerFunc) { p.answer.Store(&h) }

func (p *switchIDP) down() {
	p.set(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
}

// up answers the discovery document, which names issuer, and the public
// halves of the keys kids names.
func (p *switchIDP) up(issuer string, kids ...string) {
	var keys []map[string]string
	for _, kid := range kids {
		pub := p.keys[kid].Public().(ed25519.PublicKey)
		keys = append(keys, map[string]string{"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA",
			"kid": kid, "x": base64.RawURLEncoding.EncodeToString(pub)})
	}
	p.set(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/certs" {
			writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"issuer": issuer, "jwks_uri": p.srv.URL + "/certs"})
	})
}

// token signs an ID token of the provider for ext-ada under the key id kid
// with the key of signer.
func (p *switchIDP) token(kid, signer string) string {
	p.t.Helper()
	now := time.Now()
	tok, err := jwt.NewBuilder().Issuer(p.srv.URL).Subject("sub-ada").Audience([]string{"straza"}).
		IssuedAt(now).Expiration(now.Add(time.Hour)).Claim("preferred_username", "ext-ada").Build()
	if err != nil {
		p.t.Fatal(err)
	}
	key, err := jwk.Import(p.keys[signer])
	if err != nil {
		p.t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, kid); err != nil {
		p.t.Fatal(err)
	}
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		p.t.Fatal(err)
	}
	return string(signed)
}

// signInThrough points the config at the provider p.
func signInThrough(p *switchIDP) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.OIDC.Issuer, cfg.OIDC.ClientID, cfg.OIDC.JITProvision = p.srv.URL, "straza", true
	}
}

// The strings about a provider that does not answer, word for word.
func wantOutageBody(issuer string) string {
	return "Straza cannot check this sign-in right now, because its connection to the identity provider " + issuer + " is not working. Try again in a minute. " +
		"If it keeps failing, ask your Straza administrator. The strazad log names the address and the cause."
}

func wantAwayLine(issuer, cause string) string {
	return "strazad cannot reach the identity provider " + issuer + " (" + cause + "), so nobody can sign in through it yet. " +
		"strazad keeps running and tries again by itself. Enrolled machines and agents with a key keep working, and so does the emergency sign-in."
}

func wantConfigLine(issuer, cause string) string {
	return "The identity provider at " + issuer + " answers with a configuration strazad cannot use: " + cause + ". Nobody can sign in through it until that is fixed."
}

func wantBackLine(issuer string) string {
	return "The identity provider at " + issuer + " answers, so people can sign in through it."
}

// levelLines reads the messages of level in a JSON log that hold part.
func levelLines(logs *syncBuffer, level, part string) []string {
	var out []string
	for _, line := range strings.Split(logs.String(), "\n") {
		var rec struct{ Level, Msg string }
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Level == level && strings.Contains(rec.Msg, part) {
			out = append(out, rec.Msg)
		}
	}
	return out
}

// errorCause reads the cause of the newest Error line with the message msg.
func errorCause(logs *syncBuffer, msg string) string {
	cause := ""
	for _, line := range strings.Split(logs.String(), "\n") {
		var rec struct{ Level, Msg, Cause string }
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Level == "ERROR" && rec.Msg == msg {
			cause = rec.Cause
		}
	}
	return cause
}

// jsonLogger is a logger whose lines levelLines reads.
func jsonLogger() (*slog.Logger, *syncBuffer) {
	logs := &syncBuffer{}
	return slog.New(slog.NewJSONHandler(logs, nil)), logs
}

// readyGauge reads straza_identity_provider_ready, and false when strazad
// does not serve it.
func readyGauge(t *testing.T, app *App) (float64, bool) {
	t.Helper()
	fams, err := app.metrics.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() == "straza_identity_provider_ready" {
			return f.GetMetric()[0].GetGauge().GetValue(), true
		}
	}
	return 0, false
}

// eventually waits until ok answers true, longer than the first tries of
// the worker take.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within a minute", what)
		}
	}
}

// signInDoors are the routes that take an ID token of the provider, at
// least one for each caller of verifyLoginFacts.
var signInDoors = []stampDoor{
	{"check-in", http.MethodPost, "/v1/checkin", noBearer, func(idt string) any { return nhiCheckinBody(idt) }, 0},
	{"enroll human", http.MethodPost, "/v1/enroll", noBearer, enrollBody("human"), 0},
	{"enroll kit", http.MethodPost, "/v1/enroll", noBearer, enrollBody("kit"), 0},
	{"admin bearer", http.MethodGet, "/v1/admin/users", asBearer, noBody, 0},
	{"/v1/self", http.MethodGet, "/v1/self", asBearer, noBody, 0},
	{"approvals", http.MethodPost, "/v1/approvals/self/enroll-token", asBearer, func(string) any { return map[string]any{} }, 0},
}

// loginFailed matches the login failure records.
func loginFailed(d map[string]any) bool { return d["action"] == "login" && d["outcome"] == "failure" }

// requireProviderOutage sends the ID token raw to every door and asserts the
// 503 with the sentence, Retry-After 30, one Error line each whose cause
// names address, and no login failure record.
func requireProviderOutage(t *testing.T, app *App, base, issuer, address, raw string, logs *syncBuffer) {
	t.Helper()
	since := outboxSince(t, app)
	for _, d := range signInDoors {
		before := len(levelLines(logs, "ERROR", ""))
		code, hdr, out := callJSON(t, d.method, base+d.path, d.bearer(raw), d.body(raw))
		if code != http.StatusServiceUnavailable || out["error"] != wantOutageBody(issuer) || hdr.Get("Retry-After") != "30" {
			t.Errorf("%s = %d %v, Retry-After %q; want 503 %q after 30", d.name, code, out, hdr.Get("Retry-After"), wantOutageBody(issuer))
		}
		if n := len(levelLines(logs, "ERROR", "")) - before; n != 1 {
			t.Errorf("%s logged %d Error lines, want 1", d.name, n)
		}
		if line := errorCause(logs, wantOutageBody(issuer)); !strings.Contains(line, address) {
			t.Errorf("%s logged the cause %q, want it to name %s", d.name, line, address)
		}
	}
	if recs := since("straza.audit.authn", loginFailed); len(recs) != 0 {
		t.Errorf("login failure records = %v, want none for a sign-in nobody judged", recs)
	}
}

// TestStartWithoutTheIdentityProvider pins a strazad that started while its
// identity provider is down, on both profiles. It is ready, a session it
// issued renews and calls, the emergency admin signs in and works, and an
// agent signs in with its key. A sign-in through the provider answers 503
// with the sentence on every door and writes no record, while a token that
// strazad can judge without the provider is refused with 401 as always. Once
// the provider answers, the same sign-in works without a restart.
func TestStartWithoutTheIdentityProvider(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{config.ProfileStandalone, config.ProfileEnterprise} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			p := newSwitchIDP(t)
			issuer := p.srv.URL
			logger, logs := jsonLogger()
			app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = logger }}, signInThrough(p), func(cfg *config.Config) { cfg.Profile = profile })

			if resp, err := http.Get(base + "/readyz"); err != nil || resp.StatusCode != http.StatusOK {
				t.Errorf("/readyz = %v, %v, want 200", resp, err)
			}
			if v, ok := readyGauge(t, app); !ok || v != 0 {
				t.Errorf("straza_identity_provider_ready = %v, served %v; want 0", v, ok)
			}

			// A session from before renews and calls.
			kim := seedIdentity(t, app)
			_, session := storedSession(t, app, kim.ID, "", "console")
			code, out := postJSON(t, base+"/v1/checkin", map[string]any{"session_token": session, "harness": map[string]string{"name": "console", "version": "2.1.0"}})
			if code != http.StatusOK {
				t.Fatalf("a session's renewal = %d %v, want 200", code, out)
			}
			renewed := out["session_token"].(string)
			if code, out := decide(t, base, renewed, map[string]any{"kind": "tool.pre", "tool": "shell.exec", "args": map[string]any{"command": "ls"}}); code != http.StatusOK {
				t.Errorf("a decision for the renewed session = %d %v, want 200", code, out)
			}
			if code, out := postJSONAuth(t, base+"/mcp", renewed, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}}); code != http.StatusOK || out["error"] != nil {
				t.Errorf("tools/list for the renewed session = %d %v, want 200", code, out)
			}

			// The emergency admin signs in and works.
			setPasswordDirect(t, app, BreakGlassUsername, "vaulted-secret")
			code, out = postJSON(t, base+"/v1/checkin", map[string]any{
				"id_token": loginDeviceFlow(t, base, BreakGlassUsername, "vaulted-secret"), "harness": map[string]string{"name": "console", "version": "1"},
				"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
			})
			if code != http.StatusOK {
				t.Fatalf("the emergency sign-in = %d %v, want 200", code, out)
			}
			rig := &keyRig{app: app, base: base, admin: out["session_token"].(string)}

			// The admin registers an agent, which signs in with its key.
			bot := rig.agent(t, "night-bot")
			pub, priv := newEd25519(t)
			rig.mustSetKey(t, bot, pub)
			holder := newKeyHolder(t, base)
			holder.priv = priv
			if code, out := holder.call("/v1/checkin", "", nhiCheckinBody(rig.grant(t, bot, priv))); code != http.StatusOK {
				t.Errorf("an agent's sign-in with its key = %d %v, want 200", code, out)
			}

			raw := p.token("first", "first")
			requireProviderOutage(t, app, base, issuer, issuer+"/.well-known/openid-configuration", raw, logs)

			// A token strazad can judge by itself keeps its 401, on which a
			// client fetches a new one or signs in again.
			expired, err := app.tokens.MintIDToken(kim.ID, "straza", -time.Hour, "kim", "kim@x.io")
			if err != nil {
				t.Fatal(err)
			}
			for name, bad := range map[string]string{"no token": "not-a-token", "an expired token of the built-in issuer": expired} {
				since := outboxSince(t, app)
				for _, d := range signInDoors {
					if code, _, out := callJSON(t, d.method, base+d.path, d.bearer(bad), d.body(bad)); code != http.StatusUnauthorized {
						t.Errorf("%s with %s = %d %v, want 401", d.name, name, code, out)
					}
				}
				if recs := since("straza.audit.authn", loginFailed); len(recs) != 1 || recs[0]["reason"] != "login not accepted" {
					t.Errorf("login failure records for %s = %v, want the check-in's one", name, recs)
				}
			}

			p.up(issuer, "first")
			eventually(t, "the sign-in after the provider came up", func() bool {
				code, _ := postJSON(t, base+"/v1/checkin", map[string]any{"id_token": raw, "harness": map[string]string{"name": "console", "version": "1"},
					"attestation": map[string]any{"managed": false, "hashes": map[string]string{}}})
				return code == http.StatusOK
			})
			if u, err := app.store.Users().GetByUsername(ctx, "ext-ada"); err != nil || u.ExternalID != "sub-ada" {
				t.Errorf("the person who signed in = %+v, %v, want ext-ada linked to the provider", u, err)
			}
			if v, _ := readyGauge(t, app); v != 1 {
				t.Errorf("straza_identity_provider_ready = %v after the provider answered, want 1", v)
			}
			eventually(t, "the Info line", func() bool { return len(levelLines(logs, "INFO", "The identity provider")) > 0 })
			if got := levelLines(logs, "INFO", "The identity provider"); !slices.Equal(got, []string{wantBackLine(issuer)}) {
				t.Errorf("Info lines = %q, want %q once", got, wantBackLine(issuer))
			}
		})
	}
}

// TestIdentityProviderAtTheStart pins what each state of the provider makes
// of a start. A provider that answers logs the one line it always logged. A
// provider that is not there adds one Warn line with the cause before it. A
// document that does not fit the settings stops the start with its own
// sentence, and so does a stop of strazad while the provider is dialed.
func TestIdentityProviderAtTheStart(t *testing.T) {
	t.Parallel()
	const jwksFix = "Point oidc.discoveryUrl at your identity provider's /.well-known/openid-configuration address"
	cases := []struct {
		name string
		set  func(p *switchIDP, stop context.CancelFunc)
		// away is the cause in the Warn line, and stops the error of a
		// refused start. %s stands for the provider's address.
		away, stops string
		ready       float64
	}{
		{name: "it answers", set: func(p *switchIDP, _ context.CancelFunc) { p.up(p.srv.URL, "first") }, ready: 1},
		{name: "it is down", set: func(p *switchIDP, _ context.CancelFunc) { p.down() },
			away: `authn: reach the discovery document at %[1]s/.well-known/openid-configuration, set by oidc.issuer: Get "%[1]s/.well-known/openid-configuration": EOF. Check that strazad can reach that address`},
		{name: "a maintenance page stands in for it",
			set: func(p *switchIDP, _ context.CancelFunc) {
				p.set(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>back at 10:00</html>")) })
			},
			away: `authn: the discovery document at %[1]s/.well-known/openid-configuration, set by oidc.issuer, is not OpenID Connect discovery JSON: invalid character '<' looking for beginning of value. ` + jwksFix},
		{name: "a status in JSON stands in for it",
			set: func(p *switchIDP, _ context.CancelFunc) {
				p.set(func(w http.ResponseWriter, _ *http.Request) {
					writeJSON(w, http.StatusOK, map[string]string{"status": "maintenance"})
				})
			},
			away: `authn: the discovery document at %[1]s/.well-known/openid-configuration, set by oidc.issuer, is not OpenID Connect discovery JSON: it names no issuer. ` + jwksFix},
		{name: "its document names another issuer", set: func(p *switchIDP, _ context.CancelFunc) { p.up("https://other.example", "first") },
			stops: `authn: the discovery document at %[1]s/.well-known/openid-configuration names issuer "https://other.example", but oidc.issuer is "%[1]s". Set oidc.issuer to the issuer your identity provider puts in its tokens, or point oidc.discoveryUrl at that provider's own discovery document`},
		{name: "strazad is stopped while it dials",
			set: func(p *switchIDP, stop context.CancelFunc) {
				p.set(func(_ http.ResponseWriter, r *http.Request) { stop(); <-r.Context().Done() })
			},
			stops: "context canceled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newSwitchIDP(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			tc.set(p, stop)
			at := func(s string) string {
				if !strings.Contains(s, "%[1]s") {
					return s
				}
				return fmt.Sprintf(s, p.srv.URL)
			}
			cfg := idpStartConfig(t)
			signInThrough(p)(&cfg)
			logger, logs := jsonLogger()

			app, err := New(ctx, cfg, logger)
			var want []string
			if tc.away != "" {
				want = []string{wantAwayLine(p.srv.URL, at(tc.away))}
			}
			if got := levelLines(logs, "WARN", "identity provider"); !slices.Equal(got, want) {
				t.Errorf("Warn lines = %q, want %q", got, want)
			}
			if tc.stops != "" {
				if err == nil || err.Error() != at(tc.stops) {
					t.Fatalf("New = %v, want %q", err, at(tc.stops))
				}
				return
			}
			if err != nil {
				t.Fatalf("New = %v, want a start", err)
			}
			defer func() { _ = app.ln.Close(); app.close() }()
			if got := levelLines(logs, "INFO", "external OIDC configured"); len(got) != 1 {
				t.Errorf("lines of the configured provider = %q, want one", got)
			}
			if v, ok := readyGauge(t, app); !ok || v != tc.ready {
				t.Errorf("straza_identity_provider_ready = %v, served %v; want %v", v, ok, tc.ready)
			}
		})
	}
	t.Run("no provider is configured", func(t *testing.T) {
		t.Parallel()
		app, _ := testApp(t)
		if v, ok := readyGauge(t, app); ok {
			t.Errorf("straza_identity_provider_ready = %v, want it absent without oidc.issuer", v)
		}
	})
}

// idpStartConfig is a standalone config in a folder of its own, for a test
// that calls New itself.
func idpStartConfig(t *testing.T) config.Config {
	t.Helper()
	dir := eventstest.Dir(t)
	cfg := config.Config{
		Profile: config.ProfileStandalone, DataDir: dir,
		Server:     config.Server{Listen: "127.0.0.1:0"},
		Store:      config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(dir, "straza.db")},
		Events:     config.Events{Embedded: true},
		Governance: config.Governance{OfflineGraceTTL: 15 * time.Minute, LocalToolDefault: config.EffectAllow, AuditBackpressure: config.BackpressureDrop},
	}
	seedStoreTemplate(t, cfg)
	return cfg
}

// TestIdentityProviderComesUpWrong pins a provider that is down at the start
// and then answers with a document that names another issuer: strazad logs
// the Error line once and goes on, sign-ins through the provider keep the
// 503, and a corrected document lets them in without a restart.
func TestIdentityProviderComesUpWrong(t *testing.T) {
	t.Parallel()
	p := newSwitchIDP(t)
	issuer := p.srv.URL
	logger, logs := jsonLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = logger }}, signInThrough(p))
	p.up("https://other.example", "first")
	eventually(t, "the Error line", func() bool { return len(levelLines(logs, "ERROR", "identity provider")) > 0 })
	cause := `authn: the discovery document at ` + issuer + `/.well-known/openid-configuration names issuer "https://other.example", but oidc.issuer is "` + issuer +
		`". Set oidc.issuer to the issuer your identity provider puts in its tokens, or point oidc.discoveryUrl at that provider's own discovery document`
	if got := levelLines(logs, "ERROR", "identity provider"); !slices.Equal(got, []string{wantConfigLine(issuer, cause)}) {
		t.Errorf("Error lines = %q, want %q once", got, wantConfigLine(issuer, cause))
	}
	if resp, err := http.Get(base + "/readyz"); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("/readyz = %v, %v, want 200", resp, err)
	}
	raw := p.token("first", "first")
	requireProviderOutage(t, app, base, issuer, issuer+"/.well-known/openid-configuration", raw, logs)

	p.up(issuer, "first")
	eventually(t, "the sign-in after the document was corrected", func() bool {
		return adminReq(t, http.MethodGet, base+"/v1/self", raw, nil, nil) == http.StatusOK
	})
	if got := levelLines(logs, "ERROR", "answers with a configuration"); len(got) != 1 {
		t.Errorf("Error lines = %q, want one", got)
	}
}

// TestSignInWhileTheProviderKeysAreGone pins a provider that goes down after
// a start that read its document. While strazad holds no key, a sign-in
// answers the 503 on every door. Once it fetched one, a token under that key
// signs in while the provider is down, and a bad signature under its key id
// is the 401 with its one record, up or down.
func TestSignInWhileTheProviderKeysAreGone(t *testing.T) {
	t.Parallel()
	p := newSwitchIDP(t)
	issuer := p.srv.URL
	p.up(issuer, "first")
	logger, logs := jsonLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = logger }}, signInThrough(p))
	checkin := func(raw string) (int, map[string]any) {
		return postJSON(t, base+"/v1/checkin", map[string]any{"id_token": raw, "harness": map[string]string{"name": "console", "version": "1"},
			"attestation": map[string]any{"managed": false, "hashes": map[string]string{}}})
	}
	p.down()
	requireProviderOutage(t, app, base, issuer, issuer+"/certs", p.token("first", "first"), logs)
	p.up(issuer, "first")
	if code, out := checkin(p.token("first", "first")); code != http.StatusOK {
		t.Fatalf("the same sign-in once the provider answers = %d %v, want 200", code, out)
	}
	for _, state := range []string{"up", "down"} {
		if state == "down" {
			p.down()
		}
		if code, out := checkin(p.token("first", "first")); code != http.StatusOK {
			t.Errorf("a sign-in under a key strazad holds, provider %s = %d %v, want 200", state, code, out)
		}
		since := outboxSince(t, app)
		if code, out := checkin(p.token("first", "second")); code != http.StatusUnauthorized || out["error"] != "login not accepted" {
			t.Errorf("a bad signature under its key id, provider %s = %d %v, want 401 login not accepted", state, code, out)
		}
		if recs := since("straza.audit.authn", loginFailed); len(recs) != 1 || recs[0]["reason"] != "login not accepted" {
			t.Errorf("login failure records of a bad signature, provider %s = %v, want one", state, recs)
		}
	}
}

// TestStopWhileTheProviderIsDialed pins that a stop of strazad ends the
// worker's request to a provider that does not answer it.
func TestStopWhileTheProviderIsDialed(t *testing.T) {
	t.Parallel()
	p := newSwitchIDP(t)
	dialed, gone := make(chan struct{}, 1), make(chan struct{}, 1)
	began := make(chan time.Time, 1)
	t.Run("run and stop", func(t *testing.T) {
		testApp(t, signInThrough(p))
		p.set(func(_ http.ResponseWriter, r *http.Request) {
			dialed <- struct{}{}
			<-r.Context().Done()
			gone <- struct{}{}
		})
		select {
		case <-dialed:
		case <-time.After(60 * time.Second):
			t.Fatal("the worker never asked the provider")
		}
		// testApp's cleanup stops strazad now, and fails a stop that hangs.
		began <- time.Now()
	})
	select {
	case <-gone:
		if took := time.Since(<-began); took > 9*time.Second {
			t.Errorf("the request ended %v after the stop, so its own limit ended it", took)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the request to the provider outlived strazad")
	}
}

// TestReachProvider pins the worker's waits and log lines. It tries after 5
// seconds, then at doubled waits up to a minute, until a try works. A
// provider that is not there logs the Warn line again ten minutes after the
// start's, a wrong configuration logs the Error line when it first shows,
// and either is logged at most once in ten minutes with the newest cause.
// A stop ends the worker without a line, while it waits and while it dials.
func TestReachProvider(t *testing.T) {
	const issuer = "https://idp.example"
	away := func(n int) error { return &authn.ProviderUnavailableError{Err: fmt.Errorf("away %d", n)} }
	wrong := func(n int) error { return &authn.ProviderConfigError{Err: fmt.Errorf("wrong %d", n)} }
	cases := []struct {
		name string
		// try answers the nth try, counted from 1.
		try  func(ctx context.Context, n int) error
		stop time.Duration // when strazad stops, 0 for never
		// tries are the times of the first tries, and lines every log line,
		// each counted from the worker's start.
		tries []string
		lines []string
		ended string // when the worker returned
	}{
		{name: "the first try works", try: func(context.Context, int) error { return nil },
			tries: []string{"5s"}, lines: []string{"5s INFO " + wantBackLine(issuer)}, ended: "5s"},
		{name: "the waits double up to a minute",
			try: func(_ context.Context, n int) error {
				if n < 8 {
					return away(n)
				}
				return nil
			},
			tries: []string{"5s", "15s", "35s", "1m15s", "2m15s", "3m15s", "4m15s", "5m15s"},
			lines: []string{"5m15s INFO " + wantBackLine(issuer)}, ended: "5m15s"},
		{name: "a provider that stays away is logged every ten minutes", try: func(_ context.Context, n int) error { return away(n) }, stop: 21 * time.Minute,
			tries: []string{"5s", "15s", "35s", "1m15s"},
			lines: []string{"10m15s WARN " + wantAwayLine(issuer, "away 13"), "20m15s WARN " + wantAwayLine(issuer, "away 23")}, ended: "21m0s"},
		{name: "a wrong configuration is logged when it shows and every ten minutes", stop: 21 * time.Minute,
			try: func(_ context.Context, n int) error {
				if n == 1 {
					return away(n)
				}
				return wrong(n)
			},
			tries: []string{"5s", "15s"},
			lines: []string{"15s ERROR " + wantConfigLine(issuer, "wrong 2"), "10m15s ERROR " + wantConfigLine(issuer, "wrong 13"), "20m15s ERROR " + wantConfigLine(issuer, "wrong 23")}, ended: "21m0s"},
		{name: "a corrected configuration works", tries: []string{"5s", "15s"},
			try: func(_ context.Context, n int) error {
				if n == 1 {
					return wrong(n)
				}
				return nil
			},
			lines: []string{"5s ERROR " + wantConfigLine(issuer, "wrong 1"), "15s INFO " + wantBackLine(issuer)}, ended: "15s"},
		{name: "a stop while it waits", try: func(_ context.Context, n int) error { return away(n) }, stop: 12 * time.Second,
			tries: []string{"5s"}, ended: "12s"},
		{name: "a stop while it dials", stop: 17 * time.Second, tries: []string{"5s", "15s"}, ended: "17s",
			try: func(ctx context.Context, n int) error {
				if n == 1 {
					return away(n)
				}
				<-ctx.Done()
				return &authn.ProviderUnavailableError{Err: ctx.Err()}
			}},
		{name: "a stop just as a try works", stop: 17 * time.Second, tries: []string{"5s"}, ended: "17s",
			try: func(ctx context.Context, _ int) error { <-ctx.Done(); return nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				at := func() string { return time.Since(began).String() }
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tc.stop > 0 {
					time.AfterFunc(tc.stop, cancel)
				}
				var tries []string
				log := &timedLines{at: at}
				reachProvider(ctx, slog.New(log), issuer, func(ctx context.Context) error {
					tries = append(tries, at())
					return tc.try(ctx, len(tries))
				})
				if at() != tc.ended {
					t.Errorf("the worker returned after %s, want %s", at(), tc.ended)
				}
				if len(tries) < len(tc.tries) || !slices.Equal(tries[:len(tc.tries)], tc.tries) {
					t.Errorf("tries at %v, want them to begin %v", tries, tc.tries)
				}
				if !slices.Equal(log.lines, tc.lines) {
					t.Errorf("log lines:\n%s\nwant:\n%s", strings.Join(log.lines, "\n"), strings.Join(tc.lines, "\n"))
				}
			})
		})
	}
}

// timedLines is a slog.Handler that keeps each line as its time, level and
// message.
type timedLines struct {
	slog.Handler
	at    func() string
	lines []string
}

func (l *timedLines) Enabled(context.Context, slog.Level) bool { return true }

func (l *timedLines) Handle(_ context.Context, r slog.Record) error {
	l.lines = append(l.lines, l.at()+" "+r.Level.String()+" "+r.Message)
	return nil
}

// TestLoginOutageKnowsTheProvider pins that an identity provider strazad
// cannot reach is an outage however deep the error is wrapped, and that a
// wrong configuration of it alone is none.
func TestLoginOutageKnowsTheProvider(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	cause := errors.New("no route to host")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"a provider that is not there", &authn.ProviderUnavailableError{Err: cause}, true},
		{"the same, wrapped", fmt.Errorf("id token not accepted: %w", &authn.ProviderUnavailableError{Err: cause}), true},
		{"its cause alone", cause, false},
	} {
		if got := app.loginOutage(context.Background(), tc.err); got != tc.want {
			t.Errorf("%s: outage = %v, want %v", tc.name, got, tc.want)
		}
	}
}
