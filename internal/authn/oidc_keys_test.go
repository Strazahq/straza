package authn

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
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
)

// fetchedLongAgo sets the last fetch of v's keys back, so that a key id v
// does not hold makes it ask the provider again.
func fetchedLongAgo(v *ExternalVerifier) {
	keys := v.keys.Load()
	keys.mu.Lock()
	defer keys.mu.Unlock()
	keys.fetched = time.Now().Add(-keyFetchPause)
}

// countKeys counts the requests to the provider's key address.
func (p *stageIDP) countKeys() *atomic.Int64 {
	var asked atomic.Int64
	next := *p.keys.Load()
	p.answerKeys(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); next(w, r) })
	return &asked
}

// The outcomes of a sign-in.
const (
	taken   = "taken"
	refused = "refused"
	unsaid  = "not judged"
)

// outcome signs in with raw and names what came of it.
func outcome(v *ExternalVerifier, raw string) (string, error) {
	_, err := v.VerifyLogin(context.Background(), raw)
	switch {
	case err == nil:
		return taken, nil
	case errors.As(err, new(*ProviderUnavailableError)):
		return unsaid, err
	}
	return refused, err
}

// encryptionKeys is a key set whose keys are for encryption only, by their
// use and by their algorithm.
func encryptionKeys(t *testing.T) string {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	set := jwk.NewSet()
	for kid, marks := range map[string]map[string]any{
		"by-use":       {jwk.KeyUsageKey: "enc"},
		"by-algorithm": {jwk.AlgorithmKey: jwa.RSA_OAEP()},
	} {
		if err := set.AddKey(publicKey(t, priv.Public(), kid, marks)); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// publicKey is the JWK of pub under kid, with the members marks sets.
func publicKey(t *testing.T, pub any, kid string, marks map[string]any) jwk.Key {
	t.Helper()
	key, err := jwk.Import(pub)
	if err != nil {
		t.Fatal(err)
	}
	if kid != "" {
		if err := key.Set(jwk.KeyIDKey, kid); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range marks {
		if err := key.Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	return key
}

// TestKeyFetchThatBringsNoKeys pins a provider whose key address answers no
// key for signatures: strazad keeps the keys it holds. A good token under a
// held key id is taken and a forged one refused, and a token under another
// key id is not judged, good or forged.
func TestKeyFetchThatBringsNoKeys(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"a status in JSON during maintenance", `{"status":"maintenance"}`, "hold no key for signatures"},
		{"an empty JSON object", `{}`, "hold no key for signatures"},
		{"JSON null", `null`, "hold no key for signatures"},
		{"an empty list of keys", `{"keys":[]}`, "hold no key for signatures"},
		{"keys for encryption only", encryptionKeys(t), "hold no key for signatures"},
		{"entries that are no keys", `{"keys":[1,"x",null,{},[],{"kty":"OKP"}]}`, "hold no key for signatures"},
		{"1 MiB of empty entries", `{"keys":[{}` + strings.Repeat(",{}", 1<<20/3-5) + `]}`, "hold no key for signatures"},
		{"keys that are no list", `{"keys":"soon"}`, "are not a JSON key set"},
		{"a page", maintenancePage, "are not a JSON key set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStageIDP(t)
			p.answerKeys(p.keyDocument("first"))
			v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
			if err != nil {
				t.Fatal(err)
			}
			held := p.token("first", p.listed["first"], nil)
			if got, err := outcome(v, held); got != taken {
				t.Fatalf("setup, a sign-in that fetches the first key: %s, %v", got, err)
			}
			p.answerKeys(answers(200, tc.body))
			fetchedLongAgo(v)
			for _, step := range []struct{ name, raw, want string }{
				{"a good token under a new key", p.token("second", p.listed["second"], nil), unsaid},
				{"a forged token under a new key id", p.token("made-up", p.unlisted["strange"], nil), unsaid},
				{"a good token under the held key", held, taken},
				{"a forged token under the held key id", p.token("first", p.unlisted["strange"], nil), refused},
				{"a good token under the held key without its id", p.token("", p.listed["first"], nil), taken},
				{"a forged token without a key id", p.token("", p.unlisted["strange"], nil), unsaid},
			} {
				got, err := outcome(v, step.raw)
				if got != step.want {
					t.Errorf("%s: %s, %v; want it %s", step.name, got, err, step.want)
				}
				if got == unsaid && !strings.Contains(err.Error(), p.srv.URL+stageKeysPath+" "+tc.want) {
					t.Errorf("%s: error %q does not name the address and %q", step.name, err, tc.want)
				}
			}
			p.answerKeys(p.keyDocument("first", "second"))
			if got, err := outcome(v, p.token("second", p.listed["second"], nil)); got != taken {
				t.Errorf("the new key once the provider lists it: %s, %v; want it taken at once", got, err)
			}
		})
	}
}

// TestForgedTokensAskTheProviderOnce pins that made-up key ids, which
// anybody can send, do not make strazad ask the provider for each token.
func TestForgedTokensAskTheProviderOnce(t *testing.T) {
	const n = 50
	for _, together := range []bool{false, true} {
		t.Run(fmt.Sprintf("at once %v", together), func(t *testing.T) {
			p := newStageIDP(t)
			v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
			if err != nil {
				t.Fatal(err)
			}
			asked := p.countKeys()
			var wg sync.WaitGroup
			for i := range n {
				raw := p.token(fmt.Sprintf("made-up-%d", i), p.unlisted["strange"], nil)
				forge := func() {
					if got, err := outcome(v, raw); got != refused {
						t.Errorf("forged token %d: %s, %v; want it refused", i, got, err)
					}
				}
				if together {
					wg.Go(forge)
				} else {
					forge()
				}
			}
			wg.Wait()
			if got := asked.Load(); got != 1 {
				t.Errorf("%d forged tokens made %d requests, want 1", n, got)
			}
			if got, err := outcome(v, p.token("second", p.listed["second"], nil)); got != taken || asked.Load() != 1 {
				t.Errorf("a good token behind them: %s, %v, with %d requests; want it taken with 1", got, err, asked.Load())
			}
		})
	}
}

// TestKeyRotation pins a change of the provider's signing key: the new key
// is fetched for the first token under it, both keys verify while both are
// listed, and a key the provider lists no more is dropped with the next
// fetch. Until 10 seconds after a fetch an unknown key id is refused without
// another one.
func TestKeyRotation(t *testing.T) {
	p := newStageIDP(t)
	p.answerKeys(p.keyDocument("first"))
	v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
	if err != nil {
		t.Fatal(err)
	}
	first, second := p.token("first", p.listed["first"], nil), p.token("second", p.listed["second"], nil)
	step := func(name, raw, want string) {
		t.Helper()
		if got, err := outcome(v, raw); got != want {
			t.Errorf("%s: %s, %v; want it %s", name, got, err, want)
		}
	}
	step("the first key", first, taken)
	p.answerKeys(p.keyDocument("first", "second"))
	step("the new key a moment after a fetch", second, refused)
	fetchedLongAgo(v)
	step("the new key later", second, taken)
	step("the first key beside it", first, taken)
	p.answerKeys(p.keyDocument("second"))
	step("the first key, which strazad still holds", first, taken)
	fetchedLongAgo(v)
	step("a forged token that makes strazad ask", p.token("made-up", p.unlisted["strange"], nil), refused)
	step("the first key, which the provider dropped", first, refused)
	step("the new key", second, taken)
}

// TestKeyReplacedUnderItsID pins a provider that puts another key under the
// id of the one before. A good token under the new key is refused until 10
// seconds after the last fetch, and from then on strazad asks the provider
// and takes it. While that request brings nothing the token is refused and
// not called unjudged, because the key strazad holds under the id refused it.
func TestKeyReplacedUnderItsID(t *testing.T) {
	p := newStageIDP(t)
	p.answerKeys(p.keyDocument("first"))
	v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
	if err != nil {
		t.Fatal(err)
	}
	step := func(name, raw, want string) {
		t.Helper()
		if got, err := outcome(v, raw); got != want {
			t.Errorf("%s: %s, %v; want it %s", name, got, err, want)
		}
	}
	before := p.token("first", p.listed["first"], nil)
	step("the key before", before, taken)
	p.listed["first"] = p.listed["second"]
	p.answerKeys(p.keyDocument("first"))
	after := p.token("first", p.listed["first"], nil)
	step("the new key a moment after a fetch", after, refused)
	fetchedLongAgo(v)
	p.answerKeys(answers(http.StatusServiceUnavailable, "down"))
	step("the new key while the provider is down", after, refused)
	step("the key before while the provider is down", before, taken)
	p.answerKeys(p.keyDocument("first"))
	step("the new key once the provider answers", after, taken)
	step("the key before, which the provider dropped", before, refused)
}

// TestKeyFetchIsShared pins that the sign-ins which wait for a key share one
// request, and that one which gives up ends its own wait and not theirs.
func TestKeyFetchIsShared(t *testing.T) {
	p := newStageIDP(t)
	arrived, release := make(chan struct{}, 8), make(chan struct{})
	keys := p.keyDocument("first")
	p.answerKeys(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-release:
			keys(w, r)
		case <-r.Context().Done():
		}
	})
	v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
	if err != nil {
		t.Fatal(err)
	}
	raw := p.token("first", p.listed["first"], nil)

	ctx, giveUp := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() { _, err := v.verifyToken(ctx, raw); gaveUp <- err }()
	<-arrived
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := v.verifyToken(context.Background(), raw); err != nil {
				t.Errorf("a sign-in that waits: %v, want it taken", err)
			}
		})
	}
	giveUp()
	if err := <-gaveUp; !errors.As(err, new(*ProviderUnavailableError)) {
		t.Errorf("the sign-in that gave up = %v, want a *ProviderUnavailableError", err)
	}
	close(release)
	wg.Wait()
	if more := len(arrived); more != 0 {
		t.Errorf("the provider was asked %d more times, want the one request shared", more)
	}
}

// TestKeyKinds pins the keys a provider's document may hold. Each kind that
// strazad accepts verifies its token, beside entries it cannot use. A key
// marked for encryption or for an algorithm strazad does not accept
// verifies nothing, although its numbers would.
func TestKeyKinds(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const others = `{"kty":"EC","crv":"secp256k1","kid":"k1","x":"AA","y":"AA"},{"kty":"new","kid":"n"},{"kty":"oct","kid":"o","k":"bm90LWEtcmVhbC1zZWNyZXQ"}`
	for _, tc := range []struct {
		name  string
		alg   jwa.SignatureAlgorithm
		pub   any
		priv  any
		kid   string // of the key and the token
		marks map[string]any
		want  string
	}{
		{name: "RS256 marked with its algorithm", alg: jwa.RS256(), pub: rsaKey.Public(), priv: rsaKey, kid: "k", marks: map[string]any{jwk.AlgorithmKey: jwa.RS256(), jwk.KeyUsageKey: "sig"}, want: taken},
		{name: "RS256 without marks, as Entra has it", alg: jwa.RS256(), pub: rsaKey.Public(), priv: rsaKey, kid: "k", want: taken},
		{name: "ES256", alg: jwa.ES256(), pub: ecKey.Public(), priv: ecKey, kid: "k", want: taken},
		{name: "a key and a token without a key id", alg: jwa.RS256(), pub: rsaKey.Public(), priv: rsaKey, want: taken},
		{name: "a key for encryption", alg: jwa.RS256(), pub: rsaKey.Public(), priv: rsaKey, kid: "k", marks: map[string]any{jwk.KeyUsageKey: "enc"}, want: unsaid},
		{name: "a key for an encryption algorithm", alg: jwa.RS256(), pub: rsaKey.Public(), priv: rsaKey, kid: "k", marks: map[string]any{jwk.AlgorithmKey: jwa.RSA_OAEP()}, want: unsaid},
		{name: "a token under RS512", alg: jwa.RS512(), pub: rsaKey.Public(), priv: rsaKey, kid: "k", want: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStageIDP(t)
			entry, err := json.Marshal(publicKey(t, tc.pub, tc.kid, tc.marks))
			if err != nil {
				t.Fatal(err)
			}
			p.answerKeys(answers(200, `{"keys":[`+others+`,`+string(entry)+`]}`))
			v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
			if err != nil {
				t.Fatal(err)
			}
			signer, err := jwk.Import(tc.priv)
			if err != nil {
				t.Fatal(err)
			}
			if tc.kid != "" {
				if err := signer.Set(jwk.KeyIDKey, tc.kid); err != nil {
					t.Fatal(err)
				}
			}
			tok, err := jwt.NewBuilder().Issuer(p.issuer()).Subject("sub-ada").Audience([]string{"straza"}).
				Expiration(time.Now().Add(time.Hour)).Claim("preferred_username", "ada").Build()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := jwt.Sign(tok, jwt.WithKey(tc.alg, signer))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := outcome(v, string(raw)); got != tc.want {
				t.Errorf("%s, %v; want it %s", got, err, tc.want)
			}
		})
	}
}

// TestKeysAtTheLimit pins the size of the key document strazad reads: one of
// 1 MiB verifies a sign-in, and one byte more is an answer strazad does not
// take, so the sign-in is not judged.
func TestKeysAtTheLimit(t *testing.T) {
	for size, want := range map[int]string{1 << 20: taken, 1<<20 + 1: unsaid} {
		p := newStageIDP(t)
		rec := httptest.NewRecorder()
		p.keyDocument("first")(rec, nil)
		doc := rec.Body.String()
		p.answerKeys(answers(200, doc+strings.Repeat(" ", size-len(doc))))
		v, err := newDiscovered(context.Background(), p.issuer(), "", "straza", platformUsers(t), true)
		if err != nil {
			t.Fatal(err)
		}
		got, err := outcome(v, p.token("first", p.listed["first"], nil))
		if got != want || (want == unsaid && !strings.Contains(err.Error(), tooLong)) {
			t.Errorf("a key document of %d bytes: %s, %v; want the sign-in %s", size, got, err, want)
		}
	}
}
