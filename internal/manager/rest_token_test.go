package manager

import (
	"bufio"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock is the clock of a token cache under test, which a test moves.
type fakeClock struct {
	mu    sync.Mutex
	start time.Time
	at    time.Time
}

func newFakeClock() *fakeClock {
	start := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	return &fakeClock{start: start, at: start}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// set moves the clock to d after its start.
func (c *fakeClock) set(d time.Duration) {
	c.mu.Lock()
	c.at = c.start.Add(d)
	c.mu.Unlock()
}

// tokenAsk is one request a token address got.
type tokenAsk struct {
	method, path, auth, ctype, accept, proto string
	form                                     url.Values
	body                                     string
}

// tokenAnswer answers the n-th request of a token address and returns the
// token it issued, or "" for none.
type tokenAnswer func(w http.ResponseWriter, r *http.Request, n int) string

// tokenAddr is a token address on loopback that keeps every request and
// every token it issued, and answers with answer.
type tokenAddr struct {
	*httptest.Server
	mu     sync.Mutex
	asked  []tokenAsk
	issued []string
	answer tokenAnswer
}

func newTokenAddr(t *testing.T, answer tokenAnswer) *tokenAddr {
	t.Helper()
	a := &tokenAddr{answer: answer}
	a.Server = httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.Close)
	return a
}

func (a *tokenAddr) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	a.mu.Lock()
	a.asked = append(a.asked, tokenAsk{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"),
		ctype: r.Header.Get("Content-Type"), accept: r.Header.Get("Accept"), proto: r.Proto, form: form, body: string(body)})
	n, answer := len(a.asked), a.answer
	a.mu.Unlock()
	if tok := answer(w, r, n); tok != "" {
		a.mu.Lock()
		a.issued = append(a.issued, tok)
		a.mu.Unlock()
	}
}

// url is the token address the cache asks.
func (a *tokenAddr) url() string { return a.URL + "/token" }

func (a *tokenAddr) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.asked)
}

func (a *tokenAddr) ask(i int) tokenAsk {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked[i]
}

func (a *tokenAddr) set(answer tokenAnswer) {
	a.mu.Lock()
	a.answer = answer
	a.mu.Unlock()
}

// secrets answers every value the token address saw or gave that no log
// line may hold: each token, each Authorization header and each assertion.
func (a *tokenAddr) secrets() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := append([]string{}, a.issued...)
	for _, ask := range a.asked {
		if ask.auth != "" {
			out = append(out, ask.auth, strings.TrimPrefix(ask.auth, "Basic "))
		}
		if v := ask.form.Get("assertion"); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// issueTokens issues tok-1, tok-2 and so on, living lifetime seconds.
func issueTokens(lifetime int) tokenAnswer {
	return func(w http.ResponseWriter, _ *http.Request, n int) string {
		tok := fmt.Sprintf("tok-%d", n)
		writeToken(w, tok, lifetime)
		return tok
	}
}

// issueToken issues tok, living an hour.
func issueToken(tok string) tokenAnswer {
	return func(w http.ResponseWriter, _ *http.Request, _ int) string {
		writeToken(w, tok, 3600)
		return tok
	}
}

func writeToken(w http.ResponseWriter, tok string, lifetime int) {
	quoted, _ := json.Marshal(tok)
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"access_token":%s,"token_type":"Bearer","expires_in":%d}`, quoted, lifetime)
}

// answerRaw answers status with body and the header pairs kv, and issues
// nothing.
func answerRaw(status int, body string, kv ...string) tokenAnswer {
	return func(w http.ResponseWriter, _ *http.Request, _ int) string {
		for i := 0; i+1 < len(kv); i += 2 {
			w.Header().Set(kv[i], kv[i+1])
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return ""
	}
}

// tokenRig is a rest runtime of the server api whose credential kind is
// service_token, with its cache on a fake clock and its log captured.
type tokenRig struct {
	rt    *RestRuntime
	tok   *restTokens
	clock *fakeClock
	logs  *lockedBuffer
}

// newTokenRig builds and starts the runtime for the grant st against the
// API at base. allow is the loopback allowance.
func newTokenRig(t *testing.T, st ServiceTokenSpec, base string, allow bool) *tokenRig {
	t.Helper()
	logs := &lockedBuffer{}
	rt := NewRestRuntime("api", RestSpec{BaseURL: base, Tools: []RestTool{restTool("items_get", "read", "GET", "/items")}}, restKey, nil)
	rt.AllowLoopback = allow
	rt.withServiceToken(st, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	clock := newFakeClock()
	rt.tokens.(*restTokens).now = clock.now
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Stop)
	return &tokenRig{rt: rt, tok: rt.tokens.(*restTokens), clock: clock, logs: logs}
}

// secretGrant is the grant secret of the client c1 at the token address u.
func secretGrant(u string, scopes ...string) ServiceTokenSpec {
	return ServiceTokenSpec{Grant: "secret", TokenURL: u, ClientID: "c1", Scopes: scopes}
}

// assertionGrant is the grant assertion of the client sa at u.
func assertionGrant(u string, scopes ...string) ServiceTokenSpec {
	return ServiceTokenSpec{Grant: "assertion", TokenURL: u, ClientID: testServiceEmail, Scopes: scopes}
}

// servicePEM is testServiceKey in PEM form, as an administrator stores it.
func servicePEM(t *testing.T) string {
	t.Helper()
	return pemOf("PRIVATE KEY", pkcs8Of(t, testServiceKey()))
}

// sentStored reports whether the HTTP Basic password of ask, form-decoded,
// is stored, compared by SHA-256 so that no stored value is printed.
func sentStored(ask tokenAsk, stored string) bool {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ask.auth, "Basic "))
	if err != nil {
		return false
	}
	_, escaped, _ := strings.Cut(string(raw), ":")
	password, err := url.QueryUnescape(escaped)
	return err == nil && sha256.Sum256([]byte(password)) == sha256.Sum256([]byte(stored))
}

// ringLines answers every line of the runtime's ring.
func (r *tokenRig) ringLines() []string { return r.rt.ring.Last(0) }

// clean fails when a ring line or a log line holds one of values.
func (r *tokenRig) clean(t *testing.T, values ...string) {
	t.Helper()
	text := strings.Join(r.ringLines(), "\n") + "\n" + r.logs.String()
	for _, v := range values {
		if v != "" && strings.Contains(text, v) {
			t.Errorf("a ring or log line holds %q:\n%s", v, text)
		}
	}
}

// checkAssertion fails unless signed is an RS256 assertion of st at now
// that verifies with the public key of testServiceKey: iss the client id,
// aud the token address as one JSON string, scope the scopes joined by a
// space or no scope claim, iat now, exp five minutes later and no sub.
func checkAssertion(t *testing.T, signed string, st ServiceTokenSpec, now time.Time) {
	t.Helper()
	parts := strings.Split(signed, ".")
	if len(parts) != 3 {
		t.Fatalf("the assertion has %d parts, want 3", len(parts))
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testServiceKey().PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("the assertion does not verify with the public key: %v", err)
	}
	var h map[string]string
	if err := json.Unmarshal(header, &h); err != nil || h["alg"] != "RS256" || h["typ"] != "JWT" || len(h) != 2 {
		t.Errorf("the header = %s, want alg RS256 and typ JWT", header)
	}
	var claims map[string]json.RawMessage
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	aud, _ := json.Marshal(st.TokenURL)
	iss, _ := json.Marshal(st.ClientID)
	want := map[string]string{"iss": string(iss), "aud": string(aud),
		"iat": strconv.FormatInt(now.Unix(), 10), "exp": strconv.FormatInt(now.Add(5*time.Minute).Unix(), 10)}
	if len(st.Scopes) > 0 {
		scope, _ := json.Marshal(strings.Join(st.Scopes, " "))
		want["scope"] = string(scope)
	}
	if len(claims) != len(want) {
		t.Errorf("the claims = %s, want exactly %v", payload, want)
	}
	for k, v := range want {
		if string(claims[k]) != v {
			t.Errorf("claim %s = %s, want %s", k, claims[k], v)
		}
	}
}

// TestServiceTokenOnTheWire pins the request of each grant as the token
// address reads it: a POST of a form with Accept JSON, for the grant secret
// the client id and the secret each form-encoded and then sent as HTTP
// Basic and never in the body, for the grant assertion an RS256 assertion
// in the form and no Authorization header, and no scope at all when the
// document names none.
func TestServiceTokenOnTheWire(t *testing.T) {
	t.Parallel()
	const form = "application/x-www-form-urlencoded"
	basic := func(id, secret string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id)+":"+url.QueryEscape(secret)))
	}
	rows := []struct {
		name   string
		spec   func(u string) ServiceTokenSpec
		stored func(t *testing.T) string
		check  func(t *testing.T, ask tokenAsk, st ServiceTokenSpec, stored string, now time.Time)
	}{
		{
			name:   "secret grant",
			spec:   func(u string) ServiceTokenSpec { return secretGrant(u, "read", "write") },
			stored: func(*testing.T) string { return "the client secret" },
			check: func(t *testing.T, ask tokenAsk, st ServiceTokenSpec, stored string, _ time.Time) {
				if ask.auth != basic("c1", stored) {
					t.Errorf("Authorization = %q, want %q", ask.auth, basic("c1", stored))
				}
				if got := ask.form.Encode(); got != "grant_type=client_credentials&scope=read+write" {
					t.Errorf("the form = %q, want the grant and the scopes", got)
				}
			},
		},
		{
			name: "a secret with a plus, a slash, a percent and a space",
			spec: func(u string) ServiceTokenSpec {
				st := secretGrant(u)
				st.ClientID = "id+1 /%"
				return st
			},
			stored: func(*testing.T) string { return "a+b/c%d e:f" },
			check: func(t *testing.T, ask tokenAsk, st ServiceTokenSpec, stored string, _ time.Time) {
				raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ask.auth, "Basic "))
				if err != nil {
					t.Fatalf("Authorization %q is not Basic: %v", ask.auth, err)
				}
				id, secret, _ := strings.Cut(string(raw), ":")
				gotID, err1 := url.QueryUnescape(id)
				gotSecret, err2 := url.QueryUnescape(secret)
				if err1 != nil || err2 != nil || gotID != st.ClientID || gotSecret != stored {
					t.Errorf("the Basic pair decodes to %q and %q, want %q and %q", gotID, gotSecret, st.ClientID, stored)
				}
				if got := ask.form.Encode(); got != "grant_type=client_credentials" {
					t.Errorf("the form = %q, want the grant alone", got)
				}
			},
		},
		{
			name:   "secret grant with no scopes",
			spec:   func(u string) ServiceTokenSpec { return secretGrant(u) },
			stored: func(*testing.T) string { return "the client secret" },
			check: func(t *testing.T, ask tokenAsk, _ ServiceTokenSpec, _ string, _ time.Time) {
				if ask.body != "grant_type=client_credentials" {
					t.Errorf("the body = %q, want the grant alone", ask.body)
				}
			},
		},
		{
			name:   "assertion grant",
			spec:   func(u string) ServiceTokenSpec { return assertionGrant(u, "https://x.example/read", "admin") },
			stored: servicePEM,
			check: func(t *testing.T, ask tokenAsk, st ServiceTokenSpec, _ string, now time.Time) {
				if ask.auth != "" {
					t.Errorf("Authorization = %q, want none", ask.auth)
				}
				if len(ask.form) != 2 || ask.form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
					t.Errorf("the form = %v, want the grant and the assertion", ask.form)
				}
				checkAssertion(t, ask.form.Get("assertion"), st, now)
			},
		},
		{
			name:   "assertion grant with no scopes",
			spec:   func(u string) ServiceTokenSpec { return assertionGrant(u) },
			stored: func(t *testing.T) string { return googleKeyFile(t, servicePEM(t), testServiceEmail) },
			check: func(t *testing.T, ask tokenAsk, st ServiceTokenSpec, _ string, now time.Time) {
				if _, has := ask.form["scope"]; has || len(ask.form) != 2 {
					t.Errorf("the form = %v, want the grant and the assertion alone", ask.form)
				}
				checkAssertion(t, ask.form.Get("assertion"), st, now)
			},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			addr := newTokenAddr(t, issueToken("the token"))
			st := row.spec(addr.url())
			rig := newTokenRig(t, st, "http://127.0.0.1:9", true)
			stored := row.stored(t)
			tok, err := rig.tok.token(context.Background(), stored)
			if err != nil || tok != "the token" {
				t.Fatalf("token = %q, %v, want the token", tok, err)
			}
			if addr.count() != 1 {
				t.Fatalf("the token address got %d requests, want 1", addr.count())
			}
			ask := addr.ask(0)
			if ask.method != http.MethodPost || ask.path != "/token" || ask.ctype != form || ask.accept != "application/json" {
				t.Errorf("the request = %s %s, Content-Type %q, Accept %q, want a POST of a form to /token with Accept JSON",
					ask.method, ask.path, ask.ctype, ask.accept)
			}
			if strings.Contains(ask.body, url.QueryEscape(stored)) || ask.form.Has("client_id") || ask.form.Has("client_secret") {
				t.Errorf("the body %q carries the client id or the stored secret", ask.body)
			}
			row.check(t, ask, st, stored, rig.clock.now())
			rig.clean(t, append(addr.secrets(), stored)...)
		})
	}
}

// TestServiceTokenKeys pins the key of the cache, the SHA-256 of the stored
// secret: one fetch serves every caller of a key, two secrets get two
// tokens even when their display fingerprints are equal, and a secret
// rotated in place under the same row fetches anew and never gets the old
// token again.
func TestServiceTokenKeys(t *testing.T) {
	t.Parallel()
	// The token address answers a token named after the secret it got, so a
	// token that reaches the wrong secret shows.
	tokenOf := func(secret string) string {
		sum := sha256.Sum256([]byte(secret))
		return "tok-" + hex.EncodeToString(sum[:6])
	}
	named := func(w http.ResponseWriter, r *http.Request, _ int) string {
		_, escaped, _ := r.BasicAuth()
		secret, _ := url.QueryUnescape(escaped)
		tok := tokenOf(secret)
		time.Sleep(50 * time.Millisecond)
		writeToken(w, tok, 3600)
		return tok
	}
	// collision finds two values whose display fingerprint, the first 4 hex
	// characters of their SHA-256 as secrets.Fingerprint writes it, is equal.
	collision := func() (string, string) {
		seen := map[string]string{}
		for i := 0; ; i++ {
			v := "secret-" + strconv.Itoa(i)
			sum := sha256.Sum256([]byte(v))
			fp := hex.EncodeToString(sum[:])[:4]
			if prev, ok := seen[fp]; ok {
				return prev, v
			}
			seen[fp] = v
		}
	}
	a, b := collision()
	rows := []struct {
		name   string
		calls  []string // the stored secret of each call, in order
		asked  int
		concur bool // the calls run at once
	}{
		{name: "one fetch for many", calls: slicesRepeat("s1", 50), asked: 1, concur: true},
		{name: "two keys, two tokens", calls: []string{"s1", "s2", "s1", "s2"}, asked: 2},
		{name: "a display-fingerprint collision", calls: []string{a, b, a, b}, asked: 2},
		{name: "rotation in place", calls: []string{"old value", "new value", "new value"}, asked: 2},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			addr := newTokenAddr(t, named)
			rig := newTokenRig(t, secretGrant(addr.url()), "http://127.0.0.1:9", true)
			got := make([]string, len(row.calls))
			errs := make([]error, len(row.calls))
			var wg sync.WaitGroup
			for i, s := range row.calls {
				call := func() { got[i], errs[i] = rig.tok.token(context.Background(), s) }
				if !row.concur {
					call()
					continue
				}
				wg.Add(1)
				go func() { defer wg.Done(); call() }()
			}
			wg.Wait()
			for i, s := range row.calls {
				if errs[i] != nil || got[i] != tokenOf(s) {
					t.Errorf("call %d with %q = %q, %v, want %q", i, s, got[i], errs[i], tokenOf(s))
				}
			}
			if n := addr.count(); n != row.asked {
				t.Errorf("the token address got %d requests, want %d", n, row.asked)
			}
			if got[0] != tokenOf(row.calls[0]) || (row.asked == 2 && got[0] == got[1]) {
				t.Errorf("the tokens = %v, want one per secret", got)
			}
			rig.clean(t, append(addr.secrets(), row.calls...)...)
		})
	}
}

func slicesRepeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// await calls token on the rig until it answers want, within a few
// seconds, for a renewal that runs in the background.
func (r *tokenRig) await(t *testing.T, stored, want string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if tok, err := r.tok.token(context.Background(), stored); err == nil && tok == want {
			return
		}
	}
	t.Fatalf("the cache never served %q", want)
}

// TestServiceTokenTiming pins the cache's clock: a token near its end is
// served while one renewal runs in the background, but only once it is 30
// seconds old, a failed fetch pauses the key for 1 second doubling to 30
// with the paused refusal in between, and a 401 drops a token only when the
// cache still holds it and it is 30 seconds old or more, so an API that
// always answers 401 makes the key fetch at most once in 30 seconds.
func TestServiceTokenTiming(t *testing.T) {
	t.Parallel()
	const stored = "the client secret"
	sec := func(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
	rows := []struct {
		name   string
		answer tokenAnswer
		run    func(t *testing.T, rig *tokenRig, addr *tokenAddr)
	}{
		{name: "renewal", answer: issueTokens(300), run: func(t *testing.T, rig *tokenRig, addr *tokenAddr) {
			rig.await(t, stored, "tok-1")
			rig.clock.set(241 * time.Second)
			if tok, err := rig.tok.token(context.Background(), stored); err != nil || tok != "tok-1" {
				t.Errorf("at 241 s = %q, %v, want the old token while it renews", tok, err)
			}
			rig.await(t, stored, "tok-2")
			if n := addr.count(); n != 2 {
				t.Errorf("the token address got %d requests, want 2", n)
			}
		}},
		{name: "renewal floor", answer: issueTokens(20), run: func(t *testing.T, rig *tokenRig, addr *tokenAddr) {
			rig.await(t, stored, "tok-1")
			for s := 1; s < 20; s++ {
				rig.clock.set(time.Duration(s) * time.Second)
				if tok, err := rig.tok.token(context.Background(), stored); err != nil || tok != "tok-1" {
					t.Fatalf("at %d s = %q, %v, want tok-1", s, tok, err)
				}
			}
			time.Sleep(100 * time.Millisecond)
			if n := addr.count(); n != 1 {
				t.Fatalf("a token of 20 s fetched %d times before its end, want once", n)
			}
			rig.clock.set(20 * time.Second)
			rig.await(t, stored, "tok-2")
		}},
		{name: "pause", answer: answerRaw(400, `{"error":"invalid_client"}`), run: func(t *testing.T, rig *tokenRig, addr *tokenAddr) {
			refused := "the token address of api refused the request for a token with HTTP 400 and the code invalid_client. " +
				"Tell the user, so that an administrator reads the cause with strazactl apps logs api"
			steps := []struct {
				at    float64
				err   string
				asked int
			}{
				{0, refused, 1},
				{0.5, refused + ". Straza asks the token address again in 1 second", 1},
				{1, refused, 2},
				{1.5, refused + ". Straza asks the token address again in 2 seconds", 2},
				{2, refused + ". Straza asks the token address again in 1 second", 2},
				{3, refused, 3},
				{4, refused + ". Straza asks the token address again in 3 seconds", 3},
			}
			for _, s := range steps {
				rig.clock.set(sec(s.at))
				if _, err := rig.tok.token(context.Background(), stored); err == nil || err.Error() != s.err {
					t.Errorf("at %v s: err = %v\nwant %q", s.at, err, s.err)
				}
				if n := addr.count(); n != s.asked {
					t.Errorf("at %v s the token address counts %d requests, want %d", s.at, n, s.asked)
				}
			}
		}},
		{name: "401 on a young token", answer: issueTokens(3600), run: func(t *testing.T, rig *tokenRig, addr *tokenAddr) {
			rig.await(t, stored, "tok-1")
			rig.clock.set(10 * time.Second)
			rig.tok.rejected(stored, "tok-1")
			if tok, err := rig.tok.token(context.Background(), stored); err != nil || tok != "tok-1" || addr.count() != 1 {
				t.Errorf("after a 401 at 10 s = %q, %v with %d requests, want tok-1 and no fetch", tok, err, addr.count())
			}
		}},
		{name: "401 on an old token", answer: issueTokens(3600), run: func(t *testing.T, rig *tokenRig, addr *tokenAddr) {
			rig.await(t, stored, "tok-1")
			rig.clock.set(31 * time.Second)
			rig.tok.rejected(stored, "tok-1")
			for range 3 {
				if tok, err := rig.tok.token(context.Background(), stored); err != nil || tok != "tok-2" {
					t.Errorf("after a 401 at 31 s = %q, %v, want tok-2", tok, err)
				}
			}
			if n := addr.count(); n != 2 {
				t.Errorf("the token address got %d requests, want 2", n)
			}
		}},
		{name: "401 on a token renewed meanwhile", answer: issueTokens(300), run: func(t *testing.T, rig *tokenRig, addr *tokenAddr) {
			rig.await(t, stored, "tok-1")
			rig.clock.set(241 * time.Second)
			_, _ = rig.tok.token(context.Background(), stored)
			rig.await(t, stored, "tok-2")
			rig.clock.set(280 * time.Second)
			rig.tok.rejected(stored, "tok-1")
			if tok, err := rig.tok.token(context.Background(), stored); err != nil || tok != "tok-2" || addr.count() != 2 {
				t.Errorf("after a 401 to the old token = %q, %v with %d requests, want tok-2 and no fetch", tok, err, addr.count())
			}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			addr := newTokenAddr(t, row.answer)
			rig := newTokenRig(t, secretGrant(addr.url()), "http://127.0.0.1:9", true)
			row.run(t, rig, addr)
			rig.clean(t, append(addr.secrets(), stored)...)
		})
	}
}

// TestServiceToken401Flood pins the bound on an API that answers 401 to
// every call: 1,000 calls through the runtime over 300 seconds make the
// key fetch at most 11 times, once at the start and once in each 30
// seconds after.
func TestServiceToken401Flood(t *testing.T) {
	t.Parallel()
	const stored = "the client secret"
	api := newRestAPI(t, answerWith(http.StatusUnauthorized, "no"))
	addr := newTokenAddr(t, issueTokens(3600))
	rig := newTokenRig(t, secretGrant(addr.url()), api.URL, true)
	for i := range 1000 {
		rig.clock.set(time.Duration(i) * 300 * time.Millisecond)
		tok, err := rig.tok.token(context.Background(), stored)
		if err != nil {
			t.Fatalf("call %d: token: %v", i, err)
		}
		secret := &Secret{ID: "row", Value: tok, stored: stored, issuer: rig.tok}
		_, err = rig.rt.Call(context.Background(), CallInput{Tool: "items_get", Secret: secret, Session: "ses-1"})
		if refused := (*RefusedError)(nil); !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
			t.Fatalf("call %d = %v, want the 401", i, err)
		}
	}
	if n := addr.count(); n > 11 {
		t.Errorf("1,000 calls answered 401 over 300 s made %d token requests, want at most 11", n)
	}
	if n := api.hits.Load(); n != 1000 {
		t.Errorf("the API got %d requests, want 1000, each call sent once", n)
	}
	rig.clean(t, append(addr.secrets(), stored)...)
}

// rawTokenAddr is a token address on loopback that reads each request and
// answers the bytes of answer as they stand, then closes the connection.
// It answers its token address and the count of requests it read.
func rawTokenAddr(t *testing.T, answer []byte) (string, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	n := &atomic.Int32{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				_, _ = io.Copy(io.Discard, req.Body)
				n.Add(1)
				_, _ = c.Write(answer)
			}()
		}
	}()
	return "http://" + ln.Addr().String() + "/token", n
}

// headedAnswer is a 200 answer whose head, the status line through the
// empty line, is exactly size bytes, padded with one header, before body.
func headedAnswer(size int, body string) []byte {
	head := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n"
	pad := size - len(head) - len("X-Pad: \r\n") - len("\r\n")
	return []byte(head + "X-Pad: " + strings.Repeat("a", pad) + "\r\n\r\n" + body)
}

// pemBody answers the base64 body of the PEM block in s, with its line
// breaks removed, or "" when s holds none.
func pemBody(s string) string {
	_, rest, ok := strings.Cut(s, "-----\n")
	if !ok {
		return ""
	}
	body, _, _ := strings.Cut(rest, "-----")
	return strings.Join(strings.Fields(body), "")
}

// smallRSAKey is an RSA key of 512 bits in PEM form, which the reader takes
// and which crypto/rsa refuses to sign with. crypto/rsa no longer makes a
// key that small, so it is put together from two primes.
func smallRSAKey(t *testing.T) string {
	t.Helper()
	p, err1 := rand.Prime(rand.Reader, 256)
	q, err2 := rand.Prime(rand.Reader, 256)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	one := big.NewInt(1)
	phi := new(big.Int).Mul(new(big.Int).Sub(p, one), new(big.Int).Sub(q, one))
	k := &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: new(big.Int).Mul(p, q), E: 65537}, D: new(big.Int).ModInverse(big.NewInt(65537), phi), Primes: []*big.Int{p, q}}
	k.Precompute()
	return pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(k))
}

// TestServiceTokenRefusals runs one failed fetch of each kind and pins the
// error the call reads, with the server and the HTTP status and nothing
// the token address wrote but a code of the fixed list, the one line the
// server's ring gets, which names the token address, the pause that
// follows with the paused refusal and no request, and a ring and a log
// that hold no secret, token, assertion or description. A row with a token
// passes.
func TestServiceTokenRefusals(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t+client/value"
	const logs = "Tell the user, so that an administrator reads the cause with strazactl apps logs api"
	const again = "Try the call once more in a minute. If it fails again, tell the user"
	const unusable = "the token address of api answered with no token Straza can use: "
	const unusableLine = "The token address ADDR answered with no token Straza can use: %s. Check that tokenUrl in the server document is the provider's token endpoint."
	coded := func(status int, code string) string {
		return fmt.Sprintf("the token address of api refused the request for a token with HTTP %d and the code %s. ", status, code)
	}
	codedLine := func(status int, code, advice string) string {
		return fmt.Sprintf("The token address ADDR refused the request for a token with HTTP %d and the code %s. %s", status, code, advice)
	}
	const setAgain = "then set the secret again with strazactl apps secret set api, with --role for a role that has its own."
	const checkDoc = "Check tokenUrl, clientId, grant and scopes in the server document."
	const busy = "The provider failed or limits requests, so check whether it is up."
	const atProvider = "Check at the provider that this client may get a token with the grant in the server document."
	description := "the secret " + secret + " in Basic " + base64.StdEncoding.EncodeToString([]byte("c1:"+url.QueryEscape(secret))) + " and escaped " + url.QueryEscape(secret)
	evil, _ := json.Marshal(map[string]string{"error": "evil_" + secret, "error_description": description})
	oauth := func(code string) string { return `{"error":"` + code + `","error_description":"` + description + `"}` }
	unreached := "Straza could not reach the token address of api, or its answer broke off. " + again
	const unreachedLine = "Straza could not reach the token address ADDR, or its answer broke off. Check that strazad can reach it."

	rows := []struct {
		name   string
		grant  string // "" for secret
		stored func(t *testing.T) string
		answer tokenAnswer
		// addr answers the token address of a row that needs its own
		// server, and the count of requests it read.
		addr  func(t *testing.T) (string, func() int)
		err   string
		line  string // ADDR stands for the token address
		token string // the token of a row that passes
		took  time.Duration
		alarm bool // the strazad log gets an Error line
	}{
		{name: "invalid_grant", answer: answerRaw(400, oauth("invalid_grant")), err: coded(400, "invalid_grant") + logs,
			line: codedLine(400, "invalid_grant", "Check that the stored key belongs to the clientId in the server document and that strazad's clock is right, "+setAgain)},
		{name: "invalid_client", answer: answerRaw(401, oauth("invalid_client")), err: coded(401, "invalid_client") + logs,
			line: codedLine(401, "invalid_client", "Check clientId in the server document, "+setAgain)},
		{name: "invalid_scope", answer: answerRaw(400, oauth("invalid_scope")), err: coded(400, "invalid_scope") + logs,
			line: codedLine(400, "invalid_scope", "Check the scopes in the server document against what the provider allows this client.")},
		{name: "unauthorized_client", answer: answerRaw(400, oauth("unauthorized_client")), err: coded(400, "unauthorized_client") + logs,
			line: codedLine(400, "unauthorized_client", atProvider)},
		{name: "unsupported_grant_type", answer: answerRaw(400, oauth("unsupported_grant_type")), err: coded(400, "unsupported_grant_type") + logs,
			line: codedLine(400, "unsupported_grant_type", atProvider)},
		{name: "invalid_request", answer: answerRaw(400, oauth("invalid_request")), err: coded(400, "invalid_request") + logs,
			line: codedLine(400, "invalid_request", checkDoc)},
		{name: "a code of no use with the secret in it", answer: answerRaw(400, string(evil)), err: coded(400, "other") + logs,
			line: codedLine(400, "other", checkDoc)},
		{name: "an empty code", answer: answerRaw(400, `{"error":""}`), err: coded(400, "other") + logs, line: codedLine(400, "other", checkDoc)},
		{name: "a 429 with a code", answer: answerRaw(429, oauth("slow_down")), err: coded(429, "other") + again, line: codedLine(429, "other", busy)},
		{name: "a 500 with a code", answer: answerRaw(500, oauth("server_error")), err: coded(500, "other") + again, line: codedLine(500, "other", busy)},
		{name: "a code that is not a string", answer: answerRaw(400, `{"error":5}`),
			err:  "the token address of api answered HTTP 400 and gave no token. " + logs,
			line: "The token address ADDR answered HTTP 400 and gave no token. Check tokenUrl in the server document."},
		{name: "a 401 with no OAuth error", answer: answerRaw(401, "no"),
			err:  "the token address of api answered HTTP 401 and gave no token. " + logs,
			line: "The token address ADDR answered HTTP 401 and gave no token. Check clientId in the server document, " + setAgain},
		{name: "a 503 with no OAuth error", answer: answerRaw(503, "down for "+secret),
			err:  "the token address of api answered HTTP 503 and gave no token. " + again,
			line: "The token address ADDR answered HTTP 503 and gave no token. The provider failed or limits requests, so check whether it is up."},
		{name: "a redirect to a second server", addr: func(t *testing.T) (string, func() int) {
			second := newTokenAddr(t, issueToken("the token"))
			first := newTokenAddr(t, answerRaw(307, "", "Location", second.url()))
			t.Cleanup(func() {
				if n := second.count(); n != 0 {
					t.Errorf("the second server got %d requests, want 0", n)
				}
			})
			return first.url(), first.count
		},
			err: "the token address of api answered HTTP 307, a redirect, and Straza follows no redirect of a token address, so that the secret reaches only the address a person reviewed. " +
				"Tell the user, so that an administrator puts the address it answers at into the document of api",
			line: "The token address ADDR answered HTTP 307, a redirect, which Straza does not follow. Put the address it answers at into tokenUrl of the server document."},
		{name: "a slow token address", answer: func(w http.ResponseWriter, r *http.Request, _ int) string {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return ""
		}, took: 3 * time.Second,
			err:  "the token address of api did not answer within 3 seconds. " + again,
			line: "The token address ADDR did not answer within 3 seconds. Check that strazad can reach it."},
		{name: "the connection fails", addr: func(t *testing.T) (string, func() int) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			u := "http://" + ln.Addr().String() + "/token"
			_ = ln.Close()
			return u, func() int { return 0 }
		}, err: unreached, line: unreachedLine},
		{name: "the answer breaks off", addr: func(t *testing.T) (string, func() int) {
			u, n := rawTokenAddr(t, []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"access_tok"))
			return u, func() int { return int(n.Load()) }
		}, err: unreached, line: unreachedLine},
		{name: "answer headers over the cap", addr: func(t *testing.T) (string, func() int) {
			u, n := rawTokenAddr(t, headedAnswer(64<<10+1, ""))
			return u, func() int { return int(n.Load()) }
		}, err: unreached, line: unreachedLine},
		{name: "answer headers at the cap", addr: func(t *testing.T) (string, func() int) {
			body := `{"access_token":"the token","token_type":"Bearer","expires_in":60}`
			u, n := rawTokenAddr(t, headedAnswer(64<<10-len(body)-1, body))
			return u, func() int { return int(n.Load()) }
		}, token: "the token"},
		{name: "an untrusted certificate", addr: func(t *testing.T) (string, func() int) {
			n := &atomic.Int32{}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n.Add(1)
				writeToken(w, "the token", 60)
			}))
			t.Cleanup(srv.Close)
			return srv.URL + "/token", func() int { return int(n.Load()) }
		}, err: "Straza does not trust the certificate of the token address of api. Sending the call again will not help, so tell the user, who can ask an administrator to check that certificate",
			line: "Straza does not trust the certificate of the token address ADDR. Add the authority that signed it to the trust store strazad runs with."},
		{name: "a 302 over 64 KiB", answer: answerRaw(302, "<html>"+strings.Repeat("a", 64<<10)),
			err: "the token address of api answered HTTP 302, a redirect, and Straza follows no redirect of a token address, so that the secret reaches only the address a person reviewed. " +
				"Tell the user, so that an administrator puts the address it answers at into the document of api",
			line: "The token address ADDR answered HTTP 302, a redirect, which Straza does not follow. Put the address it answers at into tokenUrl of the server document."},
		{name: "a 503 over 64 KiB", answer: answerRaw(503, "<html>"+strings.Repeat("a", 64<<10)),
			err:  "the token address of api answered HTTP 503 and gave no token. " + again,
			line: "The token address ADDR answered HTTP 503 and gave no token. The provider failed or limits requests, so check whether it is up."},
		{name: "an answer over 64 KiB", answer: answerRaw(200, `{"access_token":"`+strings.Repeat("a", 64<<10)+`"}`),
			err: unusable + "the answer is larger than 64 KiB. " + logs, line: fmt.Sprintf(unusableLine, "the answer is larger than 64 KiB")},
		{name: "not JSON", answer: answerRaw(200, "<html>"+secret),
			err: unusable + "the answer is not JSON. " + logs, line: fmt.Sprintf(unusableLine, "the answer is not JSON")},
		{name: "no access_token", answer: answerRaw(200, `{"token_type":"Bearer","expires_in":60}`),
			err: unusable + "the answer holds no access_token. " + logs, line: fmt.Sprintf(unusableLine, "the answer holds no access_token")},
		{name: "not Bearer", answer: answerRaw(200, `{"access_token":"t","token_type":"mac","expires_in":60}`),
			err: unusable + "the token_type is not Bearer. " + logs, line: fmt.Sprintf(unusableLine, "the token_type is not Bearer")},
		{name: "no lifetime", answer: answerRaw(200, `{"access_token":"t","token_type":"Bearer"}`),
			err: unusable + "the answer holds no expires_in of 1 or more. " + logs, line: fmt.Sprintf(unusableLine, "the answer holds no expires_in of 1 or more")},
		{name: "a token with a line break", answer: issueToken("a\r\nb"),
			err: unusable + "the token holds a character an HTTP header cannot carry. " + logs, line: fmt.Sprintf(unusableLine, "the token holds a character an HTTP header cannot carry")},
		{name: "a token with 0x7F", answer: issueToken("a\x7fb"),
			err: unusable + "the token holds a character an HTTP header cannot carry. " + logs, line: fmt.Sprintf(unusableLine, "the token holds a character an HTTP header cannot carry")},
		{name: "a token with ! and a tab", answer: issueToken("a!b\tc"), token: "a!b\tc"},
		{name: "a key Straza cannot read", grant: "assertion", stored: func(*testing.T) string { return "s3cr3t-value" }, answer: issueToken("the token"), alarm: true,
			err:  `the private key stored for api is not one Straza can read. Tell the user, so that an administrator stores an RSA private key in PEM form or Google's key file as it was downloaded: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`,
			line: `The private key stored for api is not one Straza can read. Store an RSA private key in PEM form or Google's key file as it was downloaded: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`},
		{name: "a key that cannot sign", grant: "assertion", stored: smallRSAKey, answer: issueToken("the token"), alarm: true,
			err:  `Straza could not sign the token request of api with the stored private key. Tell the user, so that an administrator stores the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`,
			line: `Straza could not sign the token request with the stored private key. Store the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var u string
			var count func() int
			var seen func() []string
			if row.addr != nil {
				u, count = row.addr(t)
				seen = func() []string { return nil }
			} else {
				addr := newTokenAddr(t, row.answer)
				u, count, seen = addr.url(), addr.count, addr.secrets
			}
			st := secretGrant(u)
			stored := secret
			if row.grant == "assertion" {
				st = assertionGrant(u)
			}
			if row.stored != nil {
				stored = row.stored(t)
			}
			rig := newTokenRig(t, st, "http://127.0.0.1:9", true)
			start := time.Now()
			tok, err := rig.tok.token(context.Background(), stored)
			took := time.Since(start)
			if row.took > 0 && (took < row.took-100*time.Millisecond || took > row.took+time.Second) {
				t.Errorf("the refusal came after %v, want about %v", took, row.took)
			}
			defer rig.clean(t, append(seen(), stored, url.QueryEscape(stored), description, base64.StdEncoding.EncodeToString([]byte("c1:"+url.QueryEscape(stored))))...)
			if row.token != "" {
				if err != nil || tok != row.token {
					t.Fatalf("token = %q, %v, want %q", tok, err, row.token)
				}
				if lines := rig.ringLines(); len(lines) != 0 {
					t.Errorf("a token got wrote %q to the ring, want nothing", lines)
				}
				return
			}
			if err == nil || err.Error() != row.err || tok != "" {
				t.Fatalf("token = %q, %v\nwant the refusal %q", tok, err, row.err)
			}
			want := strings.ReplaceAll(row.line, "ADDR", u)
			if lines := rig.ringLines(); len(lines) != 1 || lines[0] != want {
				t.Errorf("the ring holds %q\nwant the one line %q", lines, want)
			}
			asked := count()
			if _, err := rig.tok.token(context.Background(), stored); err == nil || err.Error() != row.err+". Straza asks the token address again in 1 second" {
				t.Errorf("a call in the pause = %v\nwant the paused refusal", err)
			}
			if count() != asked || len(rig.ringLines()) != 1 {
				t.Errorf("a call in the pause asked the token address or wrote to the ring: %d requests, ring %q", count(), rig.ringLines())
			}
			alarms := strings.Count(rig.logs.String(), "level=ERROR")
			if (alarms == 1) != row.alarm || alarms > 1 || (row.alarm && !strings.Contains(rig.logs.String(), "app=api")) {
				t.Errorf("the log holds %d Error lines, want one with the server: %v\n%s", alarms, row.alarm, rig.logs.String())
			}
			if row.grant == "assertion" && count() != 0 {
				t.Errorf("a key that did not sign reached the token address %d times", count())
			}
			if body := pemBody(stored); body != "" {
				for i := 0; i+16 <= len(body); i += 16 {
					if strings.Contains(rig.logs.String()+strings.Join(rig.ringLines(), "\n"), body[i:i+16]) {
						t.Errorf("a log or ring line holds part of the key")
						break
					}
				}
			}
		})
	}
}

// TestServiceTokenCacheRefusesAKey pins the token cache on its own under
// grant secret, whoever asks it: a value that looks like a private key, in
// each form, is refused with the sentence of the server's own row before a
// request is built, so the token address gets none. The refusal, the ring
// and the log hold no part of the value.
func TestServiceTokenCacheRefusesAKey(t *testing.T) {
	t.Parallel()
	refusal, _ := keyRefusal("")
	for _, v := range keyForms(t) {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			addr := newTokenAddr(t, issueToken("the token"))
			rig := newTokenRig(t, secretGrant(addr.url()), "http://127.0.0.1:9", true)
			tok, err := rig.tok.token(context.Background(), v.value)
			if err == nil || err.Error() != refusal || tok != "" || addr.count() != 0 {
				t.Fatalf("token = %q, %v with %d requests\nwant the refusal %q and none", tok, err, addr.count(), refusal)
			}
			holdsNoValue(t, err, v.value, v.der)
			holdsNoValue(t, errors.New(rig.logs.String()+strings.Join(rig.ringLines(), "\n")), v.value, v.der)
		})
	}
}

// TestServiceTokenRingLines pins how often a failed fetch writes its line:
// once, and again only when it differs from the last line the cache wrote.
// A paused refusal and a caller that left write none.
func TestServiceTokenRingLines(t *testing.T) {
	t.Parallel()
	const stored = "the client secret"
	addr := newTokenAddr(t, answerRaw(400, `{"error":"invalid_client"}`))
	rig := newTokenRig(t, secretGrant(addr.url()), "http://127.0.0.1:9", true)
	coded := "The token address " + addr.url() + " refused the request for a token with HTTP 400 and the code invalid_client. " +
		"Check clientId in the server document, then set the secret again with strazactl apps secret set api, with --role for a role that has its own."
	down := "The token address " + addr.url() + " answered HTTP 503 and gave no token. The provider failed or limits requests, so check whether it is up."
	steps := []struct {
		at     time.Duration
		answer tokenAnswer
		ctx    func() (context.Context, context.CancelFunc)
		lines  []string
	}{
		{at: 0, lines: []string{coded}},
		{at: 500 * time.Millisecond, lines: []string{coded}},
		{at: time.Second, lines: []string{coded}},
		{at: 3 * time.Second, answer: answerRaw(503, "down"), lines: []string{coded, down}},
		{at: 7 * time.Second, answer: answerRaw(400, `{"error":"invalid_client"}`), lines: []string{coded, down, coded}},
		{at: 15 * time.Second, answer: func(w http.ResponseWriter, r *http.Request, n int) string {
			time.Sleep(300 * time.Millisecond)
			return issueToken("the token")(w, r, n)
		}, ctx: func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 50*time.Millisecond)
		}, lines: []string{coded, down, coded}},
	}
	for _, s := range steps {
		rig.clock.set(s.at)
		if s.answer != nil {
			addr.set(s.answer)
		}
		ctx, cancel := context.Background(), context.CancelFunc(func() {})
		if s.ctx != nil {
			ctx, cancel = s.ctx()
		}
		_, err := rig.tok.token(ctx, stored)
		cancel()
		if err == nil {
			t.Fatalf("at %v the call got a token", s.at)
		}
		if got := rig.ringLines(); strings.Join(got, "\n") != strings.Join(s.lines, "\n") {
			t.Errorf("at %v the ring holds %q\nwant %q", s.at, got, s.lines)
		}
	}
}

// TestServiceTokenRingLineAfterGoodFetch pins that a failure is written
// again when a fetch succeeded since its line was last written.
func TestServiceTokenRingLineAfterGoodFetch(t *testing.T) {
	t.Parallel()
	refuse := answerRaw(400, `{"error":"invalid_client"}`)
	addr := newTokenAddr(t, refuse)
	rig := newTokenRig(t, secretGrant(addr.url()), "http://127.0.0.1:9", true)
	coded := "The token address " + addr.url() + " refused the request for a token with HTTP 400 and the code invalid_client. " +
		"Check clientId in the server document, then set the secret again with strazactl apps secret set api, with --role for a role that has its own."
	if _, err := rig.tok.token(context.Background(), "a wrong secret"); err == nil {
		t.Fatal("the wrong secret got a token")
	}
	rig.clock.set(2 * time.Second)
	addr.set(issueToken("the token"))
	if _, err := rig.tok.token(context.Background(), "the right secret"); err != nil {
		t.Fatalf("the right secret was refused: %v", err)
	}
	rig.clock.set(3 * time.Second)
	addr.set(refuse)
	if _, err := rig.tok.token(context.Background(), "a wrong secret"); err == nil {
		t.Fatal("the wrong secret got a token")
	}
	if got, want := rig.ringLines(), []string{coded, coded}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the ring holds %q\nwant %q", got, want)
	}
}

// TestServiceTokenCallerLeaves pins a caller that leaves before the token
// comes: it is refused at once with the sentence for it, and the fetch
// runs on, so the next caller gets the token with no second request.
func TestServiceTokenCallerLeaves(t *testing.T) {
	t.Parallel()
	const stored = "the client secret"
	addr := newTokenAddr(t, func(w http.ResponseWriter, r *http.Request, n int) string {
		time.Sleep(time.Second)
		return issueToken("the token")(w, r, n)
	})
	rig := newTokenRig(t, secretGrant(addr.url()), "http://127.0.0.1:9", true)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	const want = "the caller ended the call before the token address of api answered"
	if tok, err := rig.tok.token(ctx, stored); err == nil || err.Error() != want || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("the leaving caller = %q, %v after %v\nwant %q at once", tok, err, time.Since(start), want)
	}
	if tok, err := rig.tok.token(context.Background(), stored); err != nil || tok != "the token" || addr.count() != 1 {
		t.Errorf("the next caller = %q, %v with %d requests, want the token of the one fetch", tok, err, addr.count())
	}
	if lines := rig.ringLines(); len(lines) != 0 {
		t.Errorf("the ring holds %q, want nothing", lines)
	}
	rig.clean(t, append(addr.secrets(), stored)...)
}

// TestServiceTokenRefusedAddresses runs the address table of the remote
// kind's dial guard on the token address: an address of a class strazad
// does not reach is refused before a packet leaves, with the guard's own
// sentence as the error and as the ring line, and the key pauses. The dial
// hook of the token transport refuses a name that resolves to such an
// address.
func TestServiceTokenRefusedAddresses(t *testing.T) {
	t.Parallel()
	const linkLocalWords = "a link-local address on strazad's own network link. An administrator publishes an address other machines can reach."
	ownHost := "Straza does not dial localhost for the server api because it is a name for strazad's own host, as localhost and every name under .localhost are. " +
		"An administrator publishes an address other machines can reach, or sets apps.allowLoopbackUpstreams when strazad runs beside the server on purpose."
	rows := []struct {
		url   string
		allow bool
		want  string
	}{
		{"http://127.0.0.1:9/token", false, "Straza does not dial 127.0.0.1 for the server api because it is " + loopbackWords},
		{"http://[::1]:9/token", false, "Straza does not dial ::1 for the server api because it is " + loopbackWords},
		{"http://localhost:9/token", false, ownHost},
		{"https://[fe80::1]:9/token", true, "Straza does not dial fe80::1 for the server api because it is " + linkLocalWords},
		{"https://169.254.169.254/token", true, "Straza does not dial 169.254.169.254 for the server api because it is " + metadataWords},
		{"https://2852039166/token", true, "Straza does not dial 2852039166 for the server api because it resolves to 169.254.169.254, " + metadataWords},
	}
	for _, row := range rows {
		t.Run(row.url, func(t *testing.T) {
			t.Parallel()
			rig := newTokenRig(t, secretGrant(row.url), "https://api.example.com", row.allow)
			_, err := rig.tok.token(context.Background(), "the client secret")
			if err == nil || err.Error() != row.want || !errors.Is(err, ErrDialRefused) {
				t.Fatalf("token err = %v\nwant %q matching ErrDialRefused", err, row.want)
			}
			if lines := rig.ringLines(); len(lines) != 1 || lines[0] != row.want {
				t.Errorf("the ring holds %q, want the guard's sentence", lines)
			}
			paused := strings.TrimSuffix(row.want, ".") + ". Straza asks the token address again in 1 second"
			if _, err := rig.tok.token(context.Background(), "the client secret"); err == nil || err.Error() != paused {
				t.Errorf("a call in the pause = %v\nwant %q", err, paused)
			}
		})
	}
	t.Run("a name that resolves to a refused address", func(t *testing.T) {
		t.Parallel()
		rig := newTokenRig(t, secretGrant("https://login.example.com/token"), "https://api.example.com", false)
		_, err := rig.tok.guard.transport.DialContext(context.Background(), "tcp", "localhost:9")
		refusal := refusalOf(err)
		if refusal == nil || !strings.HasPrefix(refusal.Error(), "Straza does not dial localhost for the server api because it resolves to ") {
			t.Errorf("the token transport dialing localhost: err = %v, want the refusal of the address it resolves to", err)
		}
	})
}

// TestServiceTokenSpeaksHTTP1 pins that the token transport reaches a token
// address that offers HTTP/2 over HTTP/1.1, with its roots added to the
// runtime's own TLS settings.
func TestServiceTokenSpeaksHTTP1(t *testing.T) {
	t.Parallel()
	var proto atomic.Value
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(r.Proto)
		writeToken(w, "the token", 60)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	rig := newTokenRig(t, secretGrant(srv.URL+"/token"), "http://127.0.0.1:9", true)
	tr := rig.tok.guard.transport
	if tr.TLSClientConfig == nil || len(tr.TLSClientConfig.NextProtos) != 1 || tr.TLSClientConfig.NextProtos[0] != "http/1.1" {
		t.Fatalf("the token transport's TLS settings = %+v, want http/1.1 alone", tr.TLSClientConfig)
	}
	tr.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	if tok, err := rig.tok.token(context.Background(), "the client secret"); err != nil || tok != "the token" {
		t.Fatalf("token = %q, %v, want the token", tok, err)
	}
	if got := proto.Load(); got != "HTTP/1.1" {
		t.Errorf("the token address got the request over %v, want HTTP/1.1", got)
	}
}

// TestServiceTokenManyShortHeaders pins an answer of 16,000 header lines of
// 4 bytes each, under the cap of 64 KiB: the fetch completes. Measured on
// this tree with Go 1.26.12, the fetch allocates about 22 bytes for each
// header byte, about 1.4 MB for the 64,000 bytes, which the bound below
// holds with room.
func TestServiceTokenManyShortHeaders(t *testing.T) {
	body := `{"access_token":"the token","token_type":"Bearer","expires_in":60}`
	head := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n"
	answer := []byte(head + strings.Repeat("a:\r\n", 16000) + "\r\n" + body)
	u, _ := rawTokenAddr(t, answer)
	rig := newTokenRig(t, secretGrant(u), "http://127.0.0.1:9", true)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	tok, err := rig.tok.token(context.Background(), "the client secret")
	runtime.ReadMemStats(&after)
	if err != nil || tok != "the token" {
		t.Fatalf("token = %q, %v, want the token", tok, err)
	}
	perByte := float64(after.TotalAlloc-before.TotalAlloc) / float64(16000*4)
	t.Logf("%.1f bytes allocated for each header byte", perByte)
	if perByte > 64 {
		t.Errorf("the fetch allocated %.1f bytes for each header byte, want at most 64", perByte)
	}
}
