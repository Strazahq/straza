package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// signedCred is the credential block of a server that signs its own token
// with the members more, a flow mapping's inner text.
func signedCred(more string) string {
	return "  credential:\n    kind: service_token\n    serviceToken: {grant: self_signed, " + more + "}\n"
}

// appleKey is the block of Apple's individual key.
const appleKey = "keyId: ABC123DEFG, subject: user, audience: appstoreconnect-v1"

// keyPEM is key in PKCS#8 PEM form with the base64 of its bytes, which no
// answer, record or log line may hold a part of.
func keyPEM(t *testing.T, key any) (text, body string) {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), base64.StdEncoding.EncodeToString(der)
}

func newKeyOf(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// holdsPart reports whether text holds 16 characters in a row of body.
func holdsPart(text, body string) bool {
	for i := 0; i+16 <= len(body); i++ {
		if strings.Contains(text, body[i:i+16]) {
			return true
		}
	}
	return false
}

// TestManifestFactsOfASignedToken pins the facts of the identity of a
// server's token that the draft check reads from a document and from a
// stored manifest alike, and that a server without one has none, also when
// the facts were filled before.
func TestManifestFactsOfASignedToken(t *testing.T) {
	t.Parallel()
	draft := appFactsOf(t, restDoc("appstore", petBase, petList, signedCred("keyId: k, issuer: i, subject: s, audience: a, claims: {bid: b}")))
	live, err := withManifest(drafts.App{Name: "appstore", Manifest: draft.Manifest})
	if err != nil {
		t.Fatal(err)
	}
	type facts struct {
		grant, address, keyID, issuer, subject, audience string
		claims                                           map[string]string
	}
	of := func(a drafts.App) facts {
		return facts{a.TokenGrant, a.TokenURL, a.TokenKeyID, a.TokenIssuer, a.TokenSubject, a.TokenAudience, a.TokenClaims}
	}
	want := facts{"self_signed", "", "k", "i", "s", "a", map[string]string{"bid": "b"}}
	for side, app := range map[string]drafts.App{"a draft item": draft, "a live server": live} {
		if got := of(app); !reflect.DeepEqual(got, want) {
			t.Errorf("%s has the facts %+v, want %+v", side, got, want)
		}
	}
	static, err := manager.Parse([]byte(restDoc("appstore", petBase, petList, petStatic)))
	if err != nil {
		t.Fatal(err)
	}
	if got := of(manifestFacts(draft, static)); !reflect.DeepEqual(got, facts{}) {
		t.Errorf("a static server keeps the token facts %+v, want none", got)
	}
}

// TestSignedTokenRisksReadFromTheDocuments pins that the draft check raises
// the two risks of a signed token from the documents themselves.
func TestSignedTokenRisksReadFromTheDocuments(t *testing.T) {
	t.Parallel()
	signed := func(more string) string { return restDoc("petstore", petBase, petList, signedCred(more)) }
	traded := strings.Replace(petToken, "grant: secret", "grant: assertion", 1)
	for _, tc := range []struct{ name, live, next, code, sentence string }{
		{"a static server comes to sign", restDoc("petstore", petBase, petList, petStatic), signed(appleKey), "server.token-signed",
			"Straza will sign its own tokens for petstore with the stored private key and send them to api.petstore.example, which it does not do today."},
		{"another issuer and claims", signed(appleKey), signed(appleKey + ", issuer: i, claims: {bid: b}"), "server.token-identity",
			"Straza will sign the tokens of petstore with another issuer and other claims."},
		{"a traded token for a person", restDoc("petstore", petBase, petList, traded),
			restDoc("petstore", petBase, petList, strings.Replace(traded, "clientId: c1", "clientId: c1, subject: kim@example.com", 1)), "server.token-identity",
			"Straza will ask for the token of petstore with another subject."},
		{"a client secret turned into an assertion for a person", restDoc("petstore", petBase, petList, petToken),
			restDoc("petstore", petBase, petList, strings.Replace(traded, "clientId: c1", "clientId: c1, subject: ceo@example.com", 1)), "server.token-identity",
			"The token of petstore will act for ceo@example.com."},
	} {
		var got []string
		for _, f := range restRisks(t, tc.live, tc.next) {
			if strings.HasPrefix(f.Code, "server.token-") {
				got = append(got, f.Code+" "+string(f.Ack)+" "+f.Sentence)
			}
		}
		if want := []string{tc.code + " tick " + tc.sentence}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s raises %q, want %q", tc.name, got, want)
		}
	}
}

// TestServerAdminKeepsTheTokenIdentity pins that a server's own admin may
// not change whose token Straza signs, member by member, as for every other
// field of the block.
func TestServerAdminKeepsTheTokenIdentity(t *testing.T) {
	t.Parallel()
	stored := appFactsOf(t, restDoc("petstore", petBase, petList, signedCred(appleKey))).Manifest
	prev := store.App{Name: "petstore", Manifest: stored, RuntimeKind: manager.RuntimeRest}
	for more, want := range map[string]string{
		appleKey: "",
		"keyId: ABC123DEFG, subject: user, audience: b":     tokenChange,
		"keyId: XYZ123DEFG, subject: user, audience: b":     tokenChange,
		"keyId: ABC123DEFG, audience: b, issuer: i":         tokenChange,
		appleKey + ", issuer: i":                            tokenChange,
		appleKey + ", claims: {bid: b}":                     tokenChange,
		appleKey + ", issuer: '', claims: {}, tokenUrl: ''": "",
	} {
		mf, err := manager.Parse([]byte(restDoc("petstore", petBase, petList, signedCred(more))))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := serverAdminServiceTokenRefusal(prev, mf); err != nil || got != want {
			t.Errorf("{%s}: %q %v, want %q", more, got, err, want)
		}
	}
}

// TestAppSecretSetOnAServerThatSigns pins the secret route for a server that
// signs its own token: the server's own row takes a key Straza can sign
// with, line breaks included, and nothing else, and a role's key is refused
// with the reason whoever the role is. A refusal changes no row, writes no
// record, and no answer holds a part of a key.
func TestAppSecretSetOnAServerThatSigns(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	seedAccessRoles(t, app)
	row := putServer(t, app, restDoc("appstore", petBase, petList, signedCred(appleKey)))
	if _, err := app.store.ToolBindings().Create(context.Background(), store.ToolBinding{RoleID: mustRole(t, app, "scout-role").ID, AppID: row.ID, ToolMatcher: `["*"]`}); err != nil {
		t.Fatal(err)
	}
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	long, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const unfit = "appstore signs its own token with a private key, and the value is not one Straza can sign with. Store an RSA private key of 2048 bits or more in PEM form, or a P-256 key such as Apple's .p8 file."
	const oneKey = "appstore signs its own token under one key ID, so it takes one key for the whole server and none for a role. Store the key for the server itself."
	apple := newKeyOf(t, elliptic.P256())
	for _, tc := range []struct {
		name, role string
		key        any // a key, or the value itself
		flat       bool
		code       int
		says       string
	}{
		{"a client secret", "", "not-a-real-secret", false, http.StatusBadRequest, unfit},
		{"an RSA key of 1024 bits", "", small, false, http.StatusBadRequest, unfit},
		{"an Ed25519 key", "", ed, false, http.StatusBadRequest, unfit},
		{"a P-384 key", "", newKeyOf(t, elliptic.P384()), false, http.StatusBadRequest, unfit},
		{"Apple's .p8 file", "", apple, false, http.StatusCreated, ""},
		{"Apple's .p8 file with its line breaks removed", "", apple, true, http.StatusCreated, ""},
		{"an RSA key of 2048 bits", "", long, false, http.StatusCreated, ""},
		{"a fitting key for a role of the server", "scout-role", apple, false, http.StatusBadRequest, oneKey},
		{"no key for a role of the server", "scout-role", "not-a-real-secret", false, http.StatusBadRequest, oneKey},
		{"a key for a business role", "biz", apple, false, http.StatusBadRequest, oneKey},
		{"a key for a role that does not exist", "ghost", apple, false, http.StatusBadRequest, oneKey},
	} {
		value, isText := tc.key.(string)
		body := ""
		if !isText {
			value, body = keyPEM(t, tc.key)
		}
		if tc.flat {
			value = strings.ReplaceAll(value, "\n", "")
		}
		rows := func() string {
			out, err := app.broker.Statics(context.Background(), row.ID)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(out)
			return string(raw)
		}
		before, since := rows(), outboxSince(t, app)
		sent, _ := json.Marshal(map[string]any{"role": tc.role, "value": value})
		code, answer, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps/appstore/secrets", bearer, "application/json", sent)
		var got struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(answer, &got)
		if code != tc.code || got.Error != tc.says {
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, got.Error, tc.code, tc.says)
		}
		records := since("straza.audit.admin", func(map[string]any) bool { return true })
		if stored := tc.code == http.StatusCreated; stored != (len(records) == 1) || stored == (rows() == before) {
			t.Errorf("%s: wrote %d records and changed the rows: %v, want a change and a record only for a stored key", tc.name, len(records), rows() != before)
		}
		raw, _ := json.Marshal(records)
		if strings.Contains(string(answer), value) || holdsPart(string(answer)+string(raw), body) {
			t.Errorf("%s: the answer or the record holds a part of the value", tc.name)
		}
	}
}

// TestGatewaySignedToken pins a call through the gateway to a server that
// signs its own token: the API gets one bearer token that verifies with the
// public key, the allow record names the server's row although the role has
// one, an echo of the token is withheld, a 401 is the rejected credential,
// the call after it runs on a new token, and neither the records, nor the
// answers, nor the log hold the token or a part of the key.
func TestGatewaySignedToken(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = log }})
	ctx := context.Background()
	seedGatewayUser(t, app, "kim", "dev")
	var mu sync.Mutex
	var seen []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		seen = append(seen, token)
		mu.Unlock()
		switch r.URL.Path {
		case "/denied":
			w.WriteHeader(http.StatusUnauthorized)
		case "/echo":
			_, _ = io.WriteString(w, "you sent "+token)
		default:
			_, _ = io.WriteString(w, `[{"id":1,"name":"Rex"}]`)
		}
	}))
	t.Cleanup(api.Close)
	tools := petList + "        - {name: get_denied, access: read, description: Refuses., request: {method: GET, path: /denied}}\n" +
		"        - {name: get_echo, access: read, description: Echoes., request: {method: GET, path: /echo}}\n"
	mf, err := managerParse(t, restDoc("appstore", api.URL, tools, signedCred(appleKey)))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	key := newKeyOf(t, elliptic.P256())
	text, body := keyPEM(t, key)
	cred, err := app.broker.Set(ctx, row.ID, "", store.CredServiceToken, text)
	if err != nil {
		t.Fatal(err)
	}
	// Each role that lets the calls through holds a row stored before the
	// server came to sign its own token.
	catReach(t, app, "dev", row, `["*"]`)
	stale, staleBody := keyPEM(t, newKeyOf(t, elliptic.P256()))
	if _, err := app.broker.Set(ctx, row.ID, mustRole(t, app, "reach-appstore").ID, store.CredServiceToken, stale); err != nil {
		t.Fatal(err)
	}
	app.manager.SecretUpdated(ctx, row.ID)
	catWaitRunning(t, app, "appstore")
	catRecompile(t, app)
	tok, _ := gatewaySession(t, base, "kim")
	var answers []string
	call := func(tool string) string {
		t.Helper()
		_, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "appstore__" + tool, "arguments": map[string]any{}})
		answers = append(answers, string(raw))
		return string(raw)
	}
	for _, step := range []struct{ tool, holds string }{
		{"list_pets", "Rex"}, {"list_pets", "Rex"},
		{"get_echo", "Straza"},
		{"get_denied", "refused the credential Straza sent with the call (HTTP 401 Unauthorized), so the call did not run. " +
			"Tell the user, so that an administrator checks that the key with the ID ABC123DEFG is still valid, and stores it again with strazactl apps secret set appstore."},
		{"list_pets", "Rex"},
	} {
		if raw := call(step.tool); !strings.Contains(raw, step.holds) {
			t.Fatalf("%s answered %s, want %q in it", step.tool, raw, step.holds)
		}
	}
	// Two records for each call, and the deny of the withheld reply.
	records := awaitMCPRecords(t, app, 11, func(d map[string]any) bool { return d["app"] == "appstore" })
	for _, rec := range records {
		if rec["effect"] != nil && (rec["credentialId"] != cred.ID || rec["credentialSource"] != "shared") {
			t.Errorf("the record of a decision names %v from %v, want the server's own row %s", rec["credentialId"], rec["credentialSource"], cred.ID)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 5 || seen[0] == "" || seen[1] != seen[0] || seen[2] != seen[0] || seen[3] != seen[0] || seen[4] == seen[0] {
		t.Fatalf("the API got %d requests, want 5, all on one token but the one after the 401", len(seen))
	}
	for _, token := range []string{seen[0], seen[4]} {
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			t.Fatalf("the token has %d parts, want 3", len(parts))
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err != nil || len(sig) != 64 || !ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("the token does not verify with the public key of the server's own row")
		}
	}
	raw, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{"an answer": strings.Join(answers, "\n"), "a record": string(raw), "the log": logs.String()} {
		if strings.Contains(text, seen[0]) || strings.Contains(text, seen[4]) || holdsPart(text, body) || holdsPart(text, staleBody) {
			t.Errorf("%s holds the token or a part of a key", where)
		}
	}
}

// TestDraftCheckTakesTheNamesOfAToken pins the real forms of a token's
// identity through the check that the console and strazactl drafts check
// run: each document parses, is refused nothing, and stands unmasked in the
// manifest every route answers. A credential in the same place is refused.
func TestDraftCheckTakesTheNamesOfAToken(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	const uuid = "57246542-96fe-1a63-e053-0824d011072a"
	const okta = "https://example.okta.com/oauth2/aus8x2KfL7qW3mZ9tR4v"
	traded := func(more string) string {
		return "  credential:\n    kind: service_token\n    serviceToken: {grant: assertion, tokenUrl: 'https://login.petstore.example/oauth/token', clientId: c1, " + more + "}\n"
	}
	check := func(cred string) (codes []string) {
		t.Helper()
		sent, _ := json.Marshal(map[string]any{"documents": []string{restDoc("petstore", petBase, petList, cred)}})
		code, answer, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/drafts/check", bearer, "application/json", sent)
		var got struct {
			Verdict *drafts.Verdict `json:"verdict"`
		}
		if err := json.Unmarshal(answer, &got); err != nil || code != http.StatusOK || got.Verdict == nil {
			t.Fatalf("the check answers %d %s", code, answer)
		}
		for _, f := range got.Verdict.Refused {
			codes = append(codes, f.Code)
		}
		for _, f := range got.Verdict.Warnings {
			if strings.HasPrefix(f.Code, "secret.") {
				codes = append(codes, f.Code)
			}
		}
		return codes
	}
	for name, tc := range map[string]struct {
		cred  string
		shown []string
	}{
		"Apple's individual key": {signedCred(appleKey), []string{"keyId: ABC123DEFG", "subject: user"}},
		"Apple's team key":       {signedCred("keyId: ABC123DEFG, issuer: " + uuid + ", audience: appstoreconnect-v1"), []string{"issuer: " + uuid}},
		"Snowflake": {signedCred("issuer: 'MYORG-ACCT.SVC_STRAZA.SHA256:xTqGmS0lXq3s6kHnTn2eM5r0rVx1mVd9Yc0wQk7ZB2s=', subject: MYORG-ACCT.SVC_STRAZA"),
			[]string{"SHA256:xTqGmS0lXq3s6kHnTn2eM5r0rVx1mVd9Yc0wQk7ZB2s="}},
		"Snowflake with two slashes": {signedCred("subject: MYORG-ACCT.SVC_STRAZA, issuer: MYORG-ACCT.SVC_STRAZA.SHA256://bWheoapSjee9f5Js/salhYP8lG485xpkEfbMCaepY="),
			[]string{"SHA256://bWheoapSjee9f5Js/salhYP8lG485xpkEfbMCaepY="}},
		"Okta's audience":                        {traded("audience: " + okta + "/v1/token"), []string{"audience: " + okta + "/v1/token"}},
		"an issuer that is an address":           {signedCred("issuer: " + okta), []string{"issuer: " + okta}},
		"a UUID as key ID, issuer and subject":   {signedCred("keyId: " + uuid + ", issuer: " + uuid + ", subject: " + uuid), []string{"keyId: " + uuid, "issuer: " + uuid, "subject: " + uuid}},
		"DocuSign":                               {traded("subject: " + uuid + ", audience: account-d.docusign.com"), []string{"subject: " + uuid}},
		"a GitHub App's number":                  {signedCred("issuer: 1234567"), []string{`issuer: "1234567"`}},
		"a Google account as issuer and subject": {signedCred("issuer: sa@p.iam.gserviceaccount.com, subject: sa@p.iam.gserviceaccount.com"), []string{"issuer: sa@p.iam.gserviceaccount.com"}},
		"a claim that holds a UUID":              {signedCred("issuer: a, claims: {tid: " + uuid + "}"), []string{"tid: " + uuid}},
	} {
		if codes := check(tc.cred); len(codes) != 0 {
			t.Errorf("%s: the check answers %q, want no refusal", name, codes)
		}
		shown := maskedManifest(appFactsOf(t, restDoc("petstore", petBase, petList, tc.cred)).Manifest)
		for _, want := range tc.shown {
			if !strings.Contains(shown, want) {
				t.Errorf("%s: the answered manifest does not hold %q:\n%s", name, want, shown)
			}
		}
	}
	held := "gh" + "p_" + strings.Repeat("a1B2c3", 6)
	for _, field := range []string{"keyId", "issuer", "subject", "audience"} {
		if codes := check(signedCred(field + ": " + held)); !slices.Contains(codes, "secret.shape") {
			t.Errorf("a GitHub token in %s: the check answers %q, want secret.shape", field, codes)
		}
	}
}
