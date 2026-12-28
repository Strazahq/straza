package manager

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
)

// testP256Key is the P-256 key of the signer tests, made once per run so no
// private key sits in the tree.
var testP256Key = sync.OnceValue(func() *ecdsa.PrivateKey { return newECKey(elliptic.P256()) })

func newECKey(curve elliptic.Curve) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

// applePEM is testP256Key in the form of Apple's .p8 file.
func applePEM(t *testing.T) string {
	t.Helper()
	return pemOf("PRIVATE KEY", pkcs8Of(t, testP256Key()))
}

func sec1Of(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// jwtParts answers the header and the claims of the signed token, and fails
// the test when the signature does not verify with the public key of the
// key the header's alg stands for in these tests.
func jwtParts(t *testing.T, signed string) (map[string]any, map[string]any) {
	t.Helper()
	parts := strings.Split(signed, ".")
	if len(parts) != 3 {
		t.Fatalf("the token has %d parts, want 3", len(parts))
	}
	raw := make([][]byte, 3)
	for i, p := range parts {
		var err error
		if raw[i], err = base64.RawURLEncoding.DecodeString(p); err != nil {
			t.Fatal(err)
		}
	}
	var header, claims map[string]any
	for i, into := range []*map[string]any{&header, &claims} {
		if err := json.Unmarshal(raw[i], into); err != nil {
			t.Fatal(err)
		}
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	switch sig := raw[2]; header["alg"] {
	case "ES256":
		// RFC 7518 section 3.4: R and S, 32 bytes each.
		if len(sig) != 64 || !ecdsa.Verify(&testP256Key().PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Errorf("the ES256 signature of %d bytes does not verify with the public key", len(sig))
		}
	case "RS256":
		if err := rsa.VerifyPKCS1v15(&testServiceKey().PublicKey, crypto.SHA256, digest[:], sig); err != nil {
			t.Errorf("the RS256 signature does not verify with the public key: %v", err)
		}
	default:
		t.Errorf("the token is signed with alg %v", header["alg"])
	}
	return header, claims
}

// ownToken is the self_signed grant with the given identity.
func ownToken(keyID, issuer, subject, audience string, claims map[string]string) ServiceTokenSpec {
	return ServiceTokenSpec{Grant: grantSelfSigned, KeyID: keyID, Issuer: issuer, Subject: subject, Audience: audience, Claims: claims}
}

// appleIndividual is the grant of Apple's individual key.
var appleIndividual = ownToken("ABC123DEFG", "", "user", "appstoreconnect-v1", nil)

// TestSignOwnToken pins the whole header and every claim of a token that
// Straza signs itself, for the forms the vendors document, signed with
// either kind of key: nothing else is in it, and an absent member is left
// out.
func TestSignOwnToken(t *testing.T) {
	t.Parallel()
	const issuer = "00000000-0000-0000-0000-000000000000"
	now := time.Unix(1_800_000_000, 999_999_999)
	const iat, exp = float64(1_799_999_940), float64(1_800_000_480)
	cases := []struct {
		name   string
		st     ServiceTokenSpec
		kid    string
		claims map[string]any
	}{
		{"Apple's individual key", appleIndividual, "ABC123DEFG",
			map[string]any{"sub": "user", "aud": "appstoreconnect-v1", "iat": iat, "exp": exp}},
		{"Apple's team key", ownToken("ABC123DEFG", issuer, "", "appstoreconnect-v1", nil), "ABC123DEFG",
			map[string]any{"iss": issuer, "aud": "appstoreconnect-v1", "iat": iat, "exp": exp}},
		{"a claim beside them", ownToken("ABC123DEFG", issuer, "", "appstoreconnect-v1", map[string]string{"bid": "com.example.app", "n": "1"}), "ABC123DEFG",
			map[string]any{"iss": issuer, "aud": "appstoreconnect-v1", "bid": "com.example.app", "n": "1", "iat": iat, "exp": exp}},
		{"an issuer and a subject with no key id and no audience", ownToken("", "ACCOUNT.USER.SHA256:x", "ACCOUNT.USER", "", nil), "",
			map[string]any{"iss": "ACCOUNT.USER.SHA256:x", "sub": "ACCOUNT.USER", "iat": iat, "exp": exp}},
		{"values that JSON escapes", ownToken(`k"\<`, `a"\<é`, "", "", map[string]string{"https://example.com/c": `x"\&`}), `k"\<`,
			map[string]any{"iss": `a"\<é`, "https://example.com/c": `x"\&`, "iat": iat, "exp": exp}},
	}
	for alg, stored := range map[string]string{"ES256": applePEM(t), "RS256": servicePEM(t)} {
		key, signer, _, err := readOwnTokenKey(stored)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			t.Run(tc.name+", "+alg, func(t *testing.T) {
				signed, expiry, err := signOwnToken(key, signer, tc.st, now)
				if err != nil {
					t.Fatal(err)
				}
				header, claims := jwtParts(t, signed)
				want := map[string]any{"alg": alg, "typ": "JWT"}
				if tc.kid != "" {
					want["kid"] = tc.kid
				}
				if !reflect.DeepEqual(header, want) {
					t.Errorf("the header = %v, want exactly %v", header, want)
				}
				if !reflect.DeepEqual(claims, tc.claims) {
					t.Errorf("the claims = %v\nwant exactly %v", claims, tc.claims)
				}
				if expiry.Unix() != int64(exp) {
					t.Errorf("the token is kept until %d, want its exp %d", expiry.Unix(), int64(exp))
				}
				if !HeaderSafe(signed) {
					t.Error("a header cannot carry the token")
				}
			})
		}
	}
	if _, _, err := signOwnToken(testServiceKey(), jwa.ES256(), appleIndividual, now); err == nil {
		t.Error("an RSA key signed with ES256")
	}
}

// signerRig is a rest runtime of the server api that signs its own token,
// on a fake clock and with its log captured.
type signerRig struct {
	*tokenRig
	sign *restSigner
}

func newSignerRig(t *testing.T, st ServiceTokenSpec, base string) *signerRig {
	t.Helper()
	logs := &lockedBuffer{}
	rt := NewRestRuntime("api", RestSpec{BaseURL: base, Tools: []RestTool{restTool("items_get", "read", "GET", "/items")}}, restKey, nil)
	rt.AllowLoopback = true
	rt.withServiceToken(st, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	sign, ok := rt.tokens.(*restSigner)
	if !ok {
		t.Fatalf("the runtime holds %T, want the signer", rt.tokens)
	}
	clock := newFakeClock()
	sign.now = clock.now
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Stop)
	return &signerRig{tokenRig: &tokenRig{rt: rt, clock: clock, logs: logs}, sign: sign}
}

// ask answers the token of stored and fails the test when it is refused.
func (r *signerRig) ask(t *testing.T, stored string) string {
	t.Helper()
	tok, err := r.sign.token(context.Background(), stored)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	return tok
}

// TestSignedTokenLife pins to the second how long a signed token is kept: it
// is dated 60 seconds back and ends 480 seconds after it was signed, it
// serves while 60 seconds are left, and with less a new one is signed.
func TestSignedTokenLife(t *testing.T) {
	t.Parallel()
	rig := newSignerRig(t, appleIndividual, "http://127.0.0.1:9")
	stored := applePEM(t)
	seen := map[string]int{}
	for _, step := range []struct {
		at     time.Duration
		signed time.Duration // when the token served at at was signed
	}{
		{0, 0}, {time.Second, 0}, {419 * time.Second, 0}, {420 * time.Second, 0},
		{420*time.Second + time.Millisecond, 420 * time.Second}, {421 * time.Second, 420 * time.Second},
		{840 * time.Second, 420 * time.Second}, {841 * time.Second, 841 * time.Second},
		{2 * time.Hour, 2 * time.Hour}, {2*time.Hour + 420*time.Second, 2 * time.Hour},
	} {
		rig.clock.set(step.at)
		tok := rig.ask(t, stored)
		seen[tok]++
		_, claims := jwtParts(t, tok)
		signed := rig.clock.start.Add(step.signed).Unix()
		if claims["iat"] != float64(signed-60) || claims["exp"] != float64(signed+480) {
			t.Errorf("at %v the token is dated %.0f and ends %.0f, want %d and %d", step.at, claims["iat"], claims["exp"], signed-60, signed+480)
		}
	}
	if len(seen) != 4 {
		t.Errorf("the steps read %d tokens, want 4", len(seen))
	}
	if lines := rig.ringLines(); len(lines) != 0 {
		t.Errorf("signing wrote %q to the ring, want nothing", lines)
	}
}

// TestSignedTokenKept pins what replaces a kept token: another stored key,
// and a 401 of the API to that very token. Calls at once share one token.
func TestSignedTokenKept(t *testing.T) {
	t.Parallel()
	rig := newSignerRig(t, appleIndividual, "http://127.0.0.1:9")
	first, second := applePEM(t), servicePEM(t)
	var wg sync.WaitGroup
	got := make([]string, 50)
	for i := range got {
		wg.Go(func() { got[i], _ = rig.sign.token(context.Background(), first) })
	}
	wg.Wait()
	one := rig.ask(t, first)
	for i, tok := range got {
		if tok != one {
			t.Fatalf("call %d of 50 at once read another token", i)
		}
	}
	rig.sign.rejected(first, "another token")
	rig.sign.rejected(second, one)
	if rig.ask(t, first) != one {
		t.Error("a 401 to another token or under another key dropped the kept token")
	}
	rig.sign.rejected(first, one)
	two := rig.ask(t, first)
	if two == one {
		t.Error("the token stays after the API refused it")
	}
	other := rig.ask(t, second)
	if header, _ := jwtParts(t, other); header["alg"] != "RS256" {
		t.Errorf("after the stored key changed the token is signed with %v, want the new key", header["alg"])
	}
	if back := rig.ask(t, first); back == two {
		t.Error("the token of the key before is still kept")
	}
	rig.clean(t, first, second, one, two, other, pemBody(first), pemBody(second))
}

// The sentences of a stored key that a server which signs its own token
// cannot sign with, for the server api: the error of a call and the line of
// the ring, and the same for a signature that failed.
const (
	ownKeyRefused  = `the private key stored for api is not one Straza can sign with. Tell the user, so that an administrator stores an RSA key of 2048 bits or more, or a P-256 key such as Apple's .p8 file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`
	ownKeyLine     = `The private key stored for api is not one Straza can sign with. Store an RSA key of 2048 bits or more, or a P-256 key such as Apple's .p8 file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`
	ownSignRefused = `Straza could not sign the token of api with the stored private key. Tell the user, so that an administrator stores the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`
	ownSignLine    = `Straza could not sign the token of api with the stored private key. Store the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`
)

// TestSignedTokenRefusals pins what a stored value that is no fitting key
// does: every call reads the same error, the ring gets one line and the log
// one Error line until a token was signed again, and none of them holds a
// part of the value.
func TestSignedTokenRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range unfitKeys(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newSignerRig(t, appleIndividual, "http://127.0.0.1:9")
			for range 3 {
				tok, err := rig.sign.token(context.Background(), tc.value)
				if tok != "" || err == nil || err.Error() != ownKeyRefused {
					t.Fatalf("token = %q, %v\nwant the refusal %q", tok, err, ownKeyRefused)
				}
				holdsNoValue(t, err, tc.value, tc.der)
			}
			if lines := rig.ringLines(); !reflect.DeepEqual(lines, []string{ownKeyLine}) {
				t.Errorf("the ring holds %q\nwant one line %q", lines, ownKeyLine)
			}
			if n := strings.Count(rig.logs.String(), "level=ERROR"); n != 1 || !strings.Contains(rig.logs.String(), "app=api") {
				t.Errorf("the log holds %d Error lines, want one with the server:\n%s", n, rig.logs.String())
			}
			holdsNoValue(t, errors.New(rig.logs.String()+strings.Join(rig.ringLines(), "\n")), tc.value, tc.der)
		})
	}
	t.Run("the lines come again after a good token", func(t *testing.T) {
		t.Parallel()
		rig := newSignerRig(t, appleIndividual, "http://127.0.0.1:9")
		bad := func() { _, _ = rig.sign.token(context.Background(), "not-a-real-secret") }
		bad()
		bad()
		// A signature that failed is another fault, so it gets its own line.
		if err := rig.sign.unsigned(errors.New("why")); err.Error() != ownSignRefused {
			t.Errorf("a failed signature = %v\nwant %q", err, ownSignRefused)
		}
		_ = rig.sign.unsigned(errors.New("why"))
		bad()
		rig.ask(t, applePEM(t))
		bad()
		bad()
		if lines := rig.ringLines(); !reflect.DeepEqual(lines, []string{ownKeyLine, ownSignLine, ownKeyLine, ownKeyLine}) {
			t.Errorf("the ring holds %q", lines)
		}
		if n := strings.Count(rig.logs.String(), "level=ERROR"); n != 4 {
			t.Errorf("the log holds %d Error lines, want 4:\n%s", n, rig.logs.String())
		}
	})
}

// signedCred is the credential block of a server that signs its own token
// as Apple's individual key does.
const signedCred = "{kind: service_token, serviceToken: {grant: self_signed, keyId: ABC123DEFG, subject: user, audience: appstoreconnect-v1}}"

// TestSignedTokenThroughCall pins a call of a server that signs its own
// token through Manager.Credential and Manager.Call: the API gets the token
// as Authorization: Bearer and nobody is asked for one, the credential names
// the server's row and never a role's, a 401 makes the next call sign anew,
// and a reply that holds the token or the stored key is withheld.
func TestSignedTokenThroughCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stored := applePEM(t)
	var mu sync.Mutex
	var auths []string
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		auths = append(auths, auth)
		mu.Unlock()
		switch r.URL.Path {
		case "/token":
			_, _ = io.WriteString(w, "you sent "+strings.TrimPrefix(auth, "Bearer "))
		case "/key":
			_ = json.NewEncoder(w).Encode(map[string]string{"key": stored})
		case "/denied":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			_, _ = io.WriteString(w, "fine")
		}
	})
	get := func(name string) string {
		return "{name: " + name + ", access: read, description: Gets., request: {method: GET, path: /" + name + "}}"
	}
	for _, roles := range []struct {
		name string
		row  *Secret
		kind string
	}{
		{"no role row", nil, ""},
		{"a role row with another key", &Secret{ID: "row-dev", Value: servicePEM(t)}, CredentialServiceToken},
		{"a role row that was saved to be sent", &Secret{ID: "row-dev", Value: "not-a-real-secret"}, CredentialStatic},
		{"a role row that is no key", &Secret{ID: "row-dev", Value: "not-a-real-secret"}, CredentialServiceToken},
	} {
		t.Run(roles.name, func(t *testing.T) {
			secrets := &roleSecrets{server: &Secret{ID: "row-server", Value: stored}, roles: map[string]*Secret{}, kinds: map[string]string{"": CredentialServiceToken, "dev": roles.kind}}
			if roles.row != nil {
				secrets.roles["dev"] = roles.row
			}
			mgr := serviceManager(t, secrets, api.URL, signedCred, get("token"), get("key"), get("denied"), get("clean"))
			if v, _ := mgr.View("api"); v.Status != StatusRunning {
				t.Fatalf("the server is %s: %s", v.Status, v.Detail)
			}
			logs := &lockedBuffer{}
			sign, ok := restRuntimeOf(t, mgr, "api").tokens.(*restSigner)
			if !ok {
				t.Fatal("the server does not sign its own token")
			}
			sign.log = slog.New(slog.NewTextHandler(logs, nil))
			if _, err := mgr.CredentialReady("api", kim); err != nil {
				t.Fatalf("CredentialReady: %v", err)
			}
			res, err := mgr.Credential(ctx, "api", kim)
			if err != nil {
				t.Fatalf("Credential: %v", err)
			}
			if header, claims := jwtParts(t, res.Secret.Value); header["alg"] != "ES256" || header["kid"] != "ABC123DEFG" || claims["sub"] != "user" {
				t.Errorf("the token holds %v %v, want one of the server's own key", header, claims)
			}
			if res.Secret.ID != "row-server" || res.Source != SourceShared || !mgr.SameCredential("api", kim, res) {
				t.Errorf("the credential = %s from %s, still the same: %v, want the server's row", res.Secret.ID, res.Source, mgr.SameCredential("api", kim, res))
			}
			call := func(tool string) (string, error) {
				got, err := mgr.Call(ctx, "ses-1", "", "api", tool, nil, res.Secret, nil)
				return strings.Join(restTexts(got), ""), err
			}
			mu.Lock()
			auths = nil
			mu.Unlock()
			if text, err := call("clean"); text != "fine" || err != nil {
				t.Errorf("a call = %q, %v", text, err)
			}
			mu.Lock()
			if !reflect.DeepEqual(auths, []string{"Bearer " + res.Secret.Value}) {
				t.Errorf("the API got %d Authorization headers, want the token once as a bearer", len(auths))
			}
			mu.Unlock()
			for _, tool := range []string{"token", "key"} {
				if text, err := call(tool); text != "" || !errors.Is(err, ErrCredentialEcho) {
					t.Errorf("a reply with the %s = %d characters, %v, want ErrCredentialEcho", tool, len(text), err)
				}
			}
			if again, err := mgr.Credential(ctx, "api", kim); err != nil || again.Secret.Value != res.Secret.Value {
				t.Errorf("the next call does not run on the kept token: %v", err)
			}
			if _, err := call("denied"); !errors.As(err, new(*RefusedError)) {
				t.Errorf("a 401 = %v, want RefusedError", err)
			}
			if again, err := mgr.Credential(ctx, "api", kim); err != nil || again.Secret.Value == res.Secret.Value {
				t.Errorf("the call after a 401 runs on the refused token: %v", err)
			}
			written := errors.New(strings.Join(cacheLines(t, mgr), "\n") + logs.String())
			holdsNoValue(t, written, stored, pkcs8Of(t, testP256Key()))
			holdsNoValue(t, written, res.Secret.Value, nil)
		})
	}
}

// TestSignedTokenServerWithoutItsKey pins the refusal of a call while the
// server's own key is missing: one sentence that names the server alone,
// also when the role that let the call through has a row.
func TestSignedTokenServerWithoutItsKey(t *testing.T) {
	t.Parallel()
	const want = `MCP server api signs its own token with a private key, and none is stored for the server. An administrator pastes it on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`
	for name, secrets := range map[string]SecretSource{
		"no row":              &roleSecrets{},
		"a row of the role":   &roleSecrets{roles: map[string]*Secret{"dev": {ID: "row-dev", Value: applePEM(t)}}},
		"no broker":           nil,
		"another role's row":  &roleSecrets{roles: map[string]*Secret{"ops": {ID: "row-ops", Value: applePEM(t)}}},
		"a static row of dev": &roleSecrets{roles: map[string]*Secret{"dev": {ID: "row-dev", Value: "x"}}, kinds: map[string]string{"dev": CredentialStatic}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			api := newRestAPI(t, answerWith(200, "fine"))
			mgr := serviceManager(t, secrets, api.URL, signedCred, restOKTool)
			if _, err := mgr.CredentialReady("api", kim); errText(err) != want {
				t.Errorf("CredentialReady = %v\nwant %q", err, want)
			}
			if res, err := mgr.Credential(context.Background(), "api", kim); errText(err) != want || res.Secret != nil {
				t.Errorf("Credential = %v\nwant %q", err, want)
			}
			if res, err := mgr.Call(context.Background(), "ses-1", "", "api", "items_get", []byte(`{"id":"1"}`), nil, nil); errText(err) != want || res != nil {
				t.Errorf("a call with no secret = %v\nwant %q", err, want)
			}
			if api.hits.Load() != 0 {
				t.Errorf("the API got %d requests, want none", api.hits.Load())
			}
		})
	}
}
