package authn

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/strazahq/straza/internal/store"
)

// newDiscovered is NewExternalVerifier with one Discover behind it, for the
// tests of a verifier whose provider answers.
func newDiscovered(ctx context.Context, issuerURL, discoveryURL, clientID string, users store.UserRepo, jit bool) (*ExternalVerifier, error) {
	v := NewExternalVerifier(issuerURL, discoveryURL, clientID, users, jit)
	return v, v.Discover(ctx)
}

// stageIDP is an identity provider whose two answers a test sets while it
// runs. Its issuer is its own address, and it publishes the keys in listed.
type stageIDP struct {
	t    *testing.T
	srv  *httptest.Server
	doc  atomic.Pointer[http.HandlerFunc]
	keys atomic.Pointer[http.HandlerFunc]
	// listed and unlisted are signing keys by key id. The provider's key
	// document names only the listed ones.
	listed, unlisted map[string]ed25519.PrivateKey
}

const (
	stageDocPath  = "/realms/x/.well-known/openid-configuration"
	stageKeysPath = "/realms/x/certs"
)

func newStageIDP(t *testing.T) *stageIDP {
	t.Helper()
	p := &stageIDP{t: t, listed: map[string]ed25519.PrivateKey{}, unlisted: map[string]ed25519.PrivateKey{}}
	for kid, into := range map[string]map[string]ed25519.PrivateKey{"first": p.listed, "second": p.listed, "strange": p.unlisted} {
		_, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		into[kid] = priv
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+stageDocPath, func(w http.ResponseWriter, r *http.Request) { (*p.doc.Load())(w, r) })
	mux.HandleFunc("GET "+stageKeysPath, func(w http.ResponseWriter, r *http.Request) { (*p.keys.Load())(w, r) })
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	p.answerDoc(p.document(p.issuer(), p.srv.URL+stageKeysPath))
	p.answerKeys(p.keyDocument("first", "second"))
	return p
}

func (p *stageIDP) issuer() string { return p.srv.URL + "/realms/x" }

func (p *stageIDP) answerDoc(h http.HandlerFunc)  { p.doc.Store(&h) }
func (p *stageIDP) answerKeys(h http.HandlerFunc) { p.keys.Store(&h) }

// document answers a discovery document that names issuer and jwksURI, and
// leaves a field out when its value is empty.
func (p *stageIDP) document(issuer, jwksURI string) http.HandlerFunc {
	doc := map[string]string{"token_endpoint": p.srv.URL + "/realms/x/token"}
	if issuer != "" {
		doc["issuer"] = issuer
	}
	if jwksURI != "" {
		doc["jwks_uri"] = jwksURI
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		p.t.Fatal(err)
	}
	return answers(http.StatusOK, string(raw))
}

// keyDocument answers the public halves of the listed keys kids names.
func (p *stageIDP) keyDocument(kids ...string) http.HandlerFunc {
	var keys []map[string]string
	for _, kid := range kids {
		pub := p.listed[kid].Public().(ed25519.PublicKey)
		keys = append(keys, map[string]string{"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA",
			"kid": kid, "x": base64.RawURLEncoding.EncodeToString(pub)})
	}
	raw, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		p.t.Fatal(err)
	}
	return answers(http.StatusOK, string(raw))
}

// token signs an ID token of the provider for the audience straza under the
// key id kid with the key priv. claims are laid over the token's own.
func (p *stageIDP) token(kid string, priv ed25519.PrivateKey, claims map[string]any) string {
	p.t.Helper()
	now := time.Now()
	b := jwt.NewBuilder().Issuer(p.issuer()).Subject("sub-ada").Audience([]string{"straza"}).
		IssuedAt(now).Expiration(now.Add(time.Hour)).Claim("preferred_username", "ada")
	for name, value := range claims {
		b = b.Claim(name, value)
	}
	tok, err := b.Build()
	if err != nil {
		p.t.Fatal(err)
	}
	key, err := jwk.Import(priv)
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

// answers is a handler that answers status and body.
func answers(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// hangs answers nothing until the client goes away.
func hangs(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

// hangsInBody answers 200 and the start of a document, and then nothing
// until the client goes away.
func hangsInBody(w http.ResponseWriter, r *http.Request) {
	_, _ = w.Write([]byte(`{"issuer":`))
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

// drops ends the connection without an answer.
func drops(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

// tooLong is what the error says of an answer over the limit.
const tooLong = "answered more than 1 MiB, which is no OpenID Connect document"

// unpacksLarge answers 100 MiB of spaces, packed to about 100 KiB.
func unpacksLarge(t *testing.T) http.HandlerFunc {
	t.Helper()
	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	mib := bytes.Repeat([]byte(" "), 1<<20)
	for range 100 {
		if _, err := gz.Write(mib); err != nil {
			t.Fatal(err)
		}
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(packed.Bytes())
	}
}

// maintenancePage is the page of a proxy in front of a provider that is
// being worked on.
const maintenancePage = "<html><body>We are back at 10:00.</body></html>"

// The two kinds a failed Discover has.
const (
	kindConfig      = "wrong configuration"
	kindUnavailable = "not there yet"
)

// kindOf names the kind of a Discover error, or the error's type when it
// has neither or both.
func kindOf(err error) string {
	config, unavailable := errors.As(err, new(*ProviderConfigError)), errors.As(err, new(*ProviderUnavailableError))
	switch {
	case config && !unavailable:
		return kindConfig
	case unavailable && !config:
		return kindUnavailable
	}
	return fmt.Sprintf("%T", err)
}

// TestDiscover pins what Discover makes of each answer of the provider, for
// oidc.issuer alone and with oidc.discoveryUrl. A document that names another
// issuer, one that names the right issuer without a usable jwks_uri, and an
// address that is no usable URL are a *ProviderConfigError, which stops the
// start. Every other failure is a *ProviderUnavailableError, and so is JSON
// that names no issuer, which is no discovery document. The verifier takes a
// sign-in only after a Discover that worked.
func TestDiscover(t *testing.T) {
	const limit = 1 << 20
	settings := []struct {
		name string
		// at answers the issuer and the discoveryUrl for a provider at base.
		at  func(base string) (issuer, discoveryURL string)
		say string // the setting that the sentence names
	}{
		{"oidc.issuer alone", func(base string) (string, string) { return base + "/realms/x", "" }, "oidc.issuer"},
		{"oidc.discoveryUrl", func(base string) (string, string) { return base + "/realms/x", base + stageDocPath }, "oidc.discoveryUrl"},
	}
	// padded is the provider's own document with spaces behind its opening
	// brace, size bytes in all.
	padded := func(p *stageIDP, size int) string {
		rest := fmt.Sprintf(`"issuer":%q,"jwks_uri":%q}`, p.issuer(), p.srv.URL+stageKeysPath)
		return "{" + strings.Repeat(" ", size-1-len(rest)) + rest
	}
	cases := []struct {
		name string
		// doc sets the document's answer. nil leaves the provider's own.
		doc func(p *stageIDP) http.HandlerFunc
		// base replaces the provider's address, for an address nobody
		// answers at or that is no URL.
		base string
		kind string // "" when Discover works
		want []string
	}{
		{name: "the document names the issuer"},
		{name: "a document of 1 MiB", doc: func(p *stageIDP) http.HandlerFunc { return answers(200, padded(p, limit)) }},
		{name: "a document of 1 MiB full of empty lists", doc: func(p *stageIDP) http.HandlerFunc {
			full := padded(p, limit)
			spaces := strings.LastIndex(full, " ") // the last of the spaces behind the opening brace
			lists := `"x":[` + strings.Repeat("[],", (spaces-10)/3) + `[]],`
			return answers(200, "{"+lists+full[len(lists)+1:])
		}},

		{name: "another issuer", kind: kindConfig,
			doc: func(p *stageIDP) http.HandlerFunc {
				return p.document("https://other.example", p.srv.URL+stageKeysPath)
			},
			want: []string{`names issuer "https://other.example"`, "Set oidc.issuer"}},
		{name: "the issuer with a slash behind it", kind: kindConfig,
			doc:  func(p *stageIDP) http.HandlerFunc { return p.document(p.issuer()+"/", p.srv.URL+stageKeysPath) },
			want: []string{`/realms/x/", but oidc.issuer is`}},
		{name: "no jwks_uri", kind: kindConfig,
			doc:  func(p *stageIDP) http.HandlerFunc { return p.document(p.issuer(), "") },
			want: []string{"names no jwks_uri, so strazad cannot check token signatures"}},
		{name: "a jwks_uri without a host", kind: kindConfig,
			doc:  func(p *stageIDP) http.HandlerFunc { return p.document(p.issuer(), "/realms/x/certs") },
			want: []string{`names the jwks_uri "/realms/x/certs", which strazad cannot use: it is no http:// or https:// URL with a host`}},
		{name: "a jwks_uri that does not parse", kind: kindConfig,
			doc:  func(p *stageIDP) http.HandlerFunc { return p.document(p.issuer(), "http://[::1/certs") },
			want: []string{`names the jwks_uri "http://[::1/certs", which strazad cannot use`}},
		{name: "a long jwks_uri that is no URL", kind: kindConfig,
			doc:  func(p *stageIDP) http.HandlerFunc { return p.document(p.issuer(), strings.Repeat("c", 500_000)) },
			want: []string{"which strazad cannot use"}},
		{name: "an address that does not parse", kind: kindConfig, base: "http://[::1", want: []string{"is not usable"}},
		{name: "an address without a scheme", kind: kindConfig, base: "idp.example", want: []string{"is not usable"}},
		{name: "an address that is not http", kind: kindConfig, base: "ftp://idp.example", want: []string{"is not usable"}},

		{name: "nothing answers", kind: kindUnavailable, base: "http://127.0.0.1:1", want: []string{"Check that strazad can reach that address"}},
		{name: "the connection ends without an answer", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return drops },
			want: []string{"Check that strazad can reach that address"}},
		{name: "no answer within the limit", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return hangs },
			want: []string{"Check that strazad can reach that address"}},
		{name: "a body that never ends", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return hangsInBody },
			want: []string{"Check that strazad can reach that address"}},
		{name: "HTTP 404", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(404, "{}") }, want: []string{"answered HTTP 404"}},
		{name: "HTTP 503 with a page", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(503, maintenancePage) }, want: []string{"answered HTTP 503"}},
		{name: "the right document under HTTP 500", kind: kindUnavailable,
			doc: func(p *stageIDP) http.HandlerFunc {
				right := p.document(p.issuer(), p.srv.URL+stageKeysPath)
				return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500); right(w, r) }
			}, want: []string{"answered HTTP 500"}},
		{name: "a redirect without an end", kind: kindUnavailable,
			doc: func(*stageIDP) http.HandlerFunc {
				return http.RedirectHandler(stageDocPath, http.StatusFound).ServeHTTP
			},
			want: []string{"Check that strazad can reach that address"}},
		{name: "JSON that names no issuer", kind: kindUnavailable, doc: func(p *stageIDP) http.HandlerFunc { return p.document("", p.srv.URL+stageKeysPath) },
			want: []string{"is not OpenID Connect discovery JSON: it names no issuer"}},
		{name: "an empty JSON object", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(200, "{}") },
			want: []string{"is not OpenID Connect discovery JSON: it names no issuer"}},
		{name: "a status in JSON during maintenance", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(200, `{"status":"maintenance"}`) },
			want: []string{"is not OpenID Connect discovery JSON: it names no issuer"}},
		{name: "a long number as the issuer", kind: kindUnavailable,
			doc:  func(*stageIDP) http.HandlerFunc { return answers(200, `{"issuer":`+strings.Repeat("1", 500_000)+`}`) },
			want: []string{"is not OpenID Connect discovery JSON"}},
		{name: "JSON null", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(200, "null") },
			want: []string{"is not OpenID Connect discovery JSON: it names no issuer"}},
		{name: "a redirect with 500 kB behind its address to where nothing answers", kind: kindUnavailable,
			doc: func(*stageIDP) http.HandlerFunc {
				return http.RedirectHandler("http://127.0.0.1:1/login?state="+strings.Repeat("s", 500_000), http.StatusFound).ServeHTTP
			}, want: []string{"Check that strazad can reach that address"}},
		{name: "a page under HTTP 200", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(200, maintenancePage) },
			want: []string{"is not OpenID Connect discovery JSON"}},
		{name: "an empty body", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(200, "") }, want: []string{"is not OpenID Connect discovery JSON"}},
		{name: "JSON that is a list", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return answers(200, "[]") }, want: []string{"is not OpenID Connect discovery JSON"}},
		{name: "a document of 1 MiB and one byte", kind: kindUnavailable,
			doc: func(p *stageIDP) http.HandlerFunc { return answers(200, padded(p, limit+1)) }, want: []string{tooLong}},
		{name: "the right document with 1 MiB of spaces behind it", kind: kindUnavailable,
			doc: func(p *stageIDP) http.HandlerFunc {
				return answers(200, padded(p, 1000)+strings.Repeat(" ", limit))
			}, want: []string{tooLong}},
		{name: "a small answer that unpacks to 100 MiB", kind: kindUnavailable, doc: func(*stageIDP) http.HandlerFunc { return unpacksLarge(t) }, want: []string{tooLong}},
		{name: "a page of 2 MiB under HTTP 503", kind: kindUnavailable,
			doc: func(*stageIDP) http.HandlerFunc { return answers(503, strings.Repeat(" ", 2*limit)) }, want: []string{"answered HTTP 503"}},
	}
	for _, setting := range settings {
		for _, tc := range cases {
			t.Run(setting.name+"/"+tc.name, func(t *testing.T) {
				ctx := context.Background()
				p := newStageIDP(t)
				if tc.doc != nil {
					p.answerDoc(tc.doc(p))
				}
				base := p.srv.URL
				if tc.base != "" {
					base = tc.base
				}
				issuer, discoveryURL := setting.at(base)
				v := NewExternalVerifier(issuer, discoveryURL, "straza", platformUsers(t), true)
				if v.client.Timeout != 8*time.Second {
					t.Fatalf("the provider client's limit = %v, want 8 seconds, below the 10 of a browser", v.client.Timeout)
				}
				v.client.Timeout = 300 * time.Millisecond
				if tc.kind == "" {
					v.client.Timeout = 8 * time.Second
				}
				if v.Ready() {
					t.Fatal("a new verifier is ready before it read the document")
				}

				began := time.Now()
				err := v.Discover(ctx)
				if took := time.Since(began); took > 5*time.Second {
					t.Errorf("Discover took %v with a limit of %v", took, v.client.Timeout)
				}
				if tc.kind == "" {
					if err != nil || !v.Ready() {
						t.Fatalf("Discover = %v, ready %v; want it to work", err, v.Ready())
					}
					if u, err := v.VerifyLogin(ctx, p.token("first", p.listed["first"], nil)); err != nil || u.Username != "ada" {
						t.Fatalf("VerifyLogin after Discover = %q, %v, want ada", u.Username, err)
					}
					return
				}
				if err == nil || v.Ready() {
					t.Fatalf("Discover = %v, ready %v; want a failure and no verifier", err, v.Ready())
				}
				if got := kindOf(err); got != tc.kind {
					t.Errorf("kind = %s, want %s: %v", got, tc.kind, err)
				}
				for _, want := range append(tc.want, base+stageDocPath) {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %.1000q does not say %q", err, want)
					}
				}
				if len(err.Error()) > 1500 {
					t.Errorf("the error has %d bytes, want at most 1500 whatever the provider answers", len(err.Error()))
				}
				if _, set, ok := strings.Cut(err.Error(), "set by "); ok && !strings.HasPrefix(set, setting.say) {
					t.Errorf("error %q does not name the setting %s", err, setting.say)
				}
			})
		}
	}
}

// TestDiscoverBoundsAForeignIssuer pins that the sentence about another
// issuer does not grow with the document, which strazad does not control.
func TestDiscoverBoundsAForeignIssuer(t *testing.T) {
	p := newStageIDP(t)
	p.answerDoc(p.document("https://"+strings.Repeat("a", 500_000), p.srv.URL+stageKeysPath))
	err := NewExternalVerifier(p.issuer(), "", "straza", platformUsers(t), true).Discover(context.Background())
	if kindOf(err) != kindConfig || len(err.Error()) > 1000 {
		t.Fatalf("Discover = %s with %d bytes, want a wrong configuration in at most 1000", kindOf(err), len(err.Error()))
	}
}

// TestDiscoverIssuerWithASlash pins that an issuer that ends in a slash, the
// form some providers have, is asked at the address with one slash and still
// has to be named with its slash.
func TestDiscoverIssuerWithASlash(t *testing.T) {
	p := newStageIDP(t)
	issuer := p.issuer() + "/"
	p.answerDoc(p.document(issuer, p.srv.URL+stageKeysPath))
	var asked atomic.Value
	p.srv.Config.Handler = func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked.CompareAndSwap(nil, r.URL.Path)
			next.ServeHTTP(w, r)
		})
	}(p.srv.Config.Handler)
	if err := NewExternalVerifier(issuer, "", "straza", platformUsers(t), true).Discover(context.Background()); err != nil {
		t.Fatalf("Discover = %v, want it to work", err)
	}
	if got := asked.Load(); got != stageDocPath {
		t.Errorf("the document was asked at %v, want %s", got, stageDocPath)
	}
}

// TestDiscoverLater pins that a verifier whose first Discover failed takes
// sign-ins after a later one works, while sign-ins run beside it.
func TestDiscoverLater(t *testing.T) {
	ctx := context.Background()
	p := newStageIDP(t)
	up := *p.doc.Load()
	p.answerDoc(answers(503, maintenancePage))
	users := platformUsers(t)
	v := NewExternalVerifier(p.issuer(), "", "straza", users, true)
	if err := v.Discover(ctx); kindOf(err) != kindUnavailable {
		t.Fatalf("Discover = %v, want it not to be there yet", err)
	}
	raw := p.token("first", p.listed["first"], nil)
	// The error of a sign-in names the address and the newest cause, because
	// the person is told that the log does.
	if _, err := v.VerifyLogin(ctx, raw); kindOf(err) != kindUnavailable ||
		!strings.Contains(err.Error(), p.srv.URL+stageDocPath) || !strings.Contains(err.Error(), "answered HTTP 503") {
		t.Errorf("a sign-in while the document cannot be read = %v, want it not judged with the address and the cause", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := v.verifyToken(ctx, raw); err != nil && kindOf(err) != kindUnavailable {
					t.Errorf("a sign-in beside Discover = %v, want it taken or answered as not there yet", err)
					return
				}
			}
		})
	}
	p.answerDoc(up)
	if err := v.Discover(ctx); err != nil {
		t.Errorf("Discover while the provider answers = %v", err)
	}
	close(stop)
	wg.Wait()
	if u, err := v.VerifyLogin(ctx, raw); err != nil || u.Username != "ada" {
		t.Fatalf("VerifyLogin after the provider came up = %q, %v, want ada", u.Username, err)
	}
}

// unsigned is an ID token of the provider under the algorithm none.
func (p *stageIDP) unsigned() string {
	enc := base64.RawURLEncoding.EncodeToString
	claims := fmt.Sprintf(`{"iss":%q,"sub":"sub-ada","aud":"straza","exp":%d}`, p.issuer(), time.Now().Add(time.Hour).Unix())
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(claims)) + "."
}

// TestSignInWithoutTheProvider pins which sign-ins come back as a
// *ProviderUnavailableError. A token that only the provider's keys can judge
// does while strazad has not read the document, and while it cannot fetch
// the keys. A token that its own form, issuer, audience or time refuses stays
// refused, whatever the provider does: an agent's expired token of the
// built-in issuer comes this way too, and its client fetches a new one only
// after a refusal.
func TestSignInWithoutTheProvider(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	states := []struct {
		name string
		// verifier answers a verifier in the state, for the provider p.
		verifier func(t *testing.T, p *stageIDP) *ExternalVerifier
		up       bool
	}{
		{name: "the provider answers", up: true, verifier: func(t *testing.T, p *stageIDP) *ExternalVerifier {
			v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}},
		{name: "the document was never read", verifier: func(t *testing.T, p *stageIDP) *ExternalVerifier {
			return NewExternalVerifier(p.issuer(), "", "straza", platformUsers(t), true)
		}},
		{name: "the keys cannot be fetched", verifier: func(t *testing.T, p *stageIDP) *ExternalVerifier {
			v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
			if err != nil {
				t.Fatal(err)
			}
			p.answerKeys(drops)
			return v
		}},
	}
	tokens := []struct {
		name string
		raw  func(p *stageIDP) string
		// keysJudge says that only the provider's keys can judge the token,
		// and taken that they accept it.
		keysJudge, taken bool
	}{
		{name: "a good token", keysJudge: true, taken: true, raw: func(p *stageIDP) string { return p.token("first", p.listed["first"], nil) }},
		{name: "a key the provider does not list", keysJudge: true, raw: func(p *stageIDP) string { return p.token("strange", p.unlisted["strange"], nil) }},
		{name: "a bad signature", keysJudge: true, raw: func(p *stageIDP) string { return p.token("first", p.unlisted["strange"], nil) }},
		{name: "another issuer", raw: func(p *stageIDP) string {
			return p.token("first", p.listed["first"], map[string]any{"iss": "http://straza.example"})
		}},
		{name: "another audience", raw: func(p *stageIDP) string {
			return p.token("first", p.listed["first"], map[string]any{"aud": []string{"midpoint-mcp"}})
		}},
		{name: "an expired token", raw: func(p *stageIDP) string { return p.token("first", p.listed["first"], map[string]any{"exp": past}) }},
		{name: "a token that is not valid yet", raw: func(p *stageIDP) string { return p.token("first", p.listed["first"], map[string]any{"nbf": future}) }},
		{name: "an unsigned token", raw: (*stageIDP).unsigned},
		{name: "no token", raw: func(*stageIDP) string { return "not-a-token" }},
		{name: "an empty string", raw: func(*stageIDP) string { return "" }},
	}
	for _, state := range states {
		for _, tc := range tokens {
			t.Run(state.name+"/"+tc.name, func(t *testing.T) {
				p := newStageIDP(t)
				u, facts, err := state.verifier(t, p).VerifyLoginFacts(context.Background(), tc.raw(p))
				if state.up && tc.taken {
					if err != nil || u.Username != "ada" {
						t.Fatalf("VerifyLoginFacts = %q, %v, want ada", u.Username, err)
					}
					return
				}
				if err == nil || u.ID != "" || facts != (LoginFacts{}) {
					t.Fatalf("VerifyLoginFacts = %+v, %+v, %v, want an error and nothing else", u, facts, err)
				}
				if got, want := errors.As(err, new(*ProviderUnavailableError)), !state.up && tc.keysJudge; got != want {
					t.Errorf("the provider is not there yet = %v, want %v: %v", got, want, err)
				}
			})
		}
	}
}

// TestSignInWithoutTheKeys pins the sign-ins while the provider's keys cannot
// be fetched after a start that worked: a key strazad holds verifies without
// the provider, and a key id it has not seen is a *ProviderUnavailableError
// for every way the fetch fails, and the error names the key address. A bad
// signature under a held key id stays refused.
func TestSignInWithoutTheKeys(t *testing.T) {
	cases := []struct {
		name string
		keys http.HandlerFunc // nil stops the provider
		want string           // what the error says beside its kind
	}{
		{name: "nothing answers"},
		{name: "the connection ends without an answer", keys: drops},
		{name: "no answer within the limit", keys: hangs},
		{name: "a body that never ends", keys: hangsInBody},
		{name: "HTTP 503 with a page", keys: answers(503, maintenancePage), want: "answered HTTP 503"},
		{name: "HTTP 503 with a long page", keys: answers(503, strings.Repeat(maintenancePage, 10_000)), want: "answered HTTP 503"},
		{name: "the right keys under HTTP 500", keys: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"keys":[]}`))
		}, want: "answered HTTP 500"},
		{name: "HTTP 404, as after a move of the keys", keys: answers(404, "{}"), want: "answered HTTP 404"},
		{name: "a redirect with 500 kB behind its address to where nothing answers",
			keys: http.RedirectHandler("http://127.0.0.1:1/login?state="+strings.Repeat("s", 500_000), http.StatusFound).ServeHTTP},
		{name: "a page under HTTP 200", keys: answers(200, maintenancePage)},
		{name: "a page of 1 MiB and one byte", keys: answers(200, strings.Repeat(" ", 1<<20+1)), want: tooLong},
		{name: "a page of 2 MiB under HTTP 503", keys: answers(503, strings.Repeat(" ", 2<<20)), want: "answered HTTP 503"},
		{name: "a small answer that unpacks to 100 MiB", keys: unpacksLarge(t), want: tooLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			p := newStageIDP(t)
			p.answerKeys(p.keyDocument("first"))
			v, err := newDiscovered(ctx, p.issuer(), "", "straza", platformUsers(t), true)
			if err != nil {
				t.Fatal(err)
			}
			held, unseen := p.token("first", p.listed["first"], nil), p.token("second", p.listed["second"], nil)
			if _, err := v.VerifyLogin(ctx, held); err != nil {
				t.Fatalf("setup, a sign-in that fetches the first key: %v", err)
			}
			if tc.keys == nil {
				p.srv.Close()
			} else {
				p.answerKeys(tc.keys)
			}
			v.client.Timeout = 300 * time.Millisecond
			fetchedLongAgo(v)

			if got, err := outcome(v, held); got != taken {
				t.Errorf("a token under a key strazad holds: %s, %v; want it taken", got, err)
			}
			if got, err := outcome(v, p.token("first", p.unlisted["strange"], nil)); got != refused {
				t.Errorf("a bad signature under a key strazad holds: %s, %v; want it refused", got, err)
			}
			began := time.Now()
			_, err = v.VerifyLogin(ctx, unseen)
			if took := time.Since(began); took > 5*time.Second {
				t.Errorf("the sign-in took %v with a limit of %v", took, v.client.Timeout)
			}
			if !errors.As(err, new(*ProviderUnavailableError)) {
				t.Fatalf("a token under a key id strazad has not seen: %v, want a *ProviderUnavailableError", err)
			}
			for _, want := range []string{p.srv.URL + stageKeysPath, tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not say %q", err, want)
				}
			}
			if len(err.Error()) > 1000 {
				t.Errorf("the error has %d bytes, want at most 1000 whatever the provider answers", len(err.Error()))
			}

			if tc.keys == nil {
				return
			}
			p.answerKeys(p.keyDocument("first", "second"))
			if _, err := v.VerifyLogin(ctx, unseen); err != nil {
				t.Errorf("the same token after the provider answers again: %v, want it taken", err)
			}
		})
	}
}

// TestRefusedTokenErrorIsBounded pins that the error of a refused token does
// not grow with the token. Its claims are read before its signature, so
// anybody can write them, and the server logs the error.
func TestRefusedTokenErrorIsBounded(t *testing.T) {
	p := newStageIDP(t)
	v := NewExternalVerifier(p.issuer(), "", "straza", platformUsers(t), true)
	long := strings.Repeat("a", 200_000)
	for _, claims := range []map[string]any{{"iss": long}, {"aud": []string{long}}} {
		_, err := v.VerifyLogin(context.Background(), p.token("strange", p.unlisted["strange"], claims))
		if err == nil || errors.As(err, new(*ProviderUnavailableError)) || len(err.Error()) > 1000 {
			t.Errorf("VerifyLogin = %.200v, want a refusal in at most 1000 bytes", err)
		}
	}
}
