package manager

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwt"
)

// testServiceKey is the RSA key of the key tests, made once per run so no
// private key sits in the tree.
var testServiceKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

const (
	testServiceEmail = "sa@p.iam.gserviceaccount.com"
	testOtherEmail   = "other@p.iam.gserviceaccount.com"
)

func pemOf(label string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: label, Bytes: der}))
}

// armored writes body between the armor lines of label on one line, as a
// PEM reads once an HTML password input removed its line breaks.
func armored(label, body string) string {
	return "-----BEGIN " + label + "-----" + body + "-----END " + label + "-----"
}

func pkcs8Of(t *testing.T, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// googleKeyFile is a service account key file in the form Google's console
// downloads it: pretty-printed, Google's members in Google's order, and the
// PEM with its line breaks escaped.
func googleKeyFile(t *testing.T, pemText, email string) string {
	t.Helper()
	file := struct {
		Type          string `json:"type"`
		ProjectID     string `json:"project_id"`
		PrivateKeyID  string `json:"private_key_id"`
		PrivateKey    string `json:"private_key"`
		ClientEmail   string `json:"client_email"`
		ClientID      string `json:"client_id"`
		AuthURI       string `json:"auth_uri"`
		TokenURI      string `json:"token_uri"`
		ProviderCerts string `json:"auth_provider_x509_cert_url"`
		ClientCerts   string `json:"client_x509_cert_url"`
		Universe      string `json:"universe_domain"`
	}{"service_account", "p", "0123456789abcdef0123456789abcdef01234567", pemText, email, "112233445566778899000",
		"https://accounts.google.com/o/oauth2/auth", "https://oauth2.googleapis.com/token",
		"https://www.googleapis.com/oauth2/v1/certs", "https://www.googleapis.com/robot/v1/metadata/x509/sa%40p.iam.gserviceaccount.com",
		"googleapis.com"}
	out, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + "\n"
}

// storedValue is a value an administrator stores, with the DER of the key
// in it, nil for a value that holds none.
type storedValue struct {
	name, value string
	der         []byte
}

// keyForms answers the values that look like a private key, which the grant
// secret refuses: testServiceKey in each form readSigningKey reads, keys of
// other types, and forms readSigningKey does not read. The encrypted forms
// carry random bytes, which stand for the ciphertext of a key.
func keyForms(t *testing.T) []storedValue {
	t.Helper()
	der8 := pkcs8Of(t, testServiceKey())
	der1 := x509.MarshalPKCS1PrivateKey(testServiceKey())
	pkcs8, pkcs1 := pemOf("PRIVATE KEY", der8), pemOf("RSA PRIVATE KEY", der1)
	file := googleKeyFile(t, pkcs8, testServiceEmail)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER := pkcs8Of(t, ec)
	ecSEC1, err := x509.MarshalECPrivateKey(ec)
	if err != nil {
		t.Fatal(err)
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edDER := pkcs8Of(t, ed)
	sealed := make([]byte, 1216)
	if _, err := rand.Read(sealed); err != nil {
		t.Fatal(err)
	}
	encrypted := pemOf("ENCRYPTED PRIVATE KEY", sealed)
	legacy := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: sealed,
		Headers: map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-256-CBC,00112233445566778899AABBCCDDEEFF"}}))
	return []storedValue{
		{"PEM PKCS#8", pkcs8, der8},
		{"PEM PKCS#8 with its line breaks removed", strings.ReplaceAll(pkcs8, "\n", ""), der8},
		{"PEM PKCS#1", pkcs1, der1},
		{"PEM PKCS#1 with its line breaks removed", strings.ReplaceAll(pkcs1, "\n", ""), der1},
		{"Google's key file as downloaded", file, der8},
		{"the key file with its line breaks removed", strings.ReplaceAll(file, "\n", ""), der8},
		{"an EC key in PKCS#8", pemOf("PRIVATE KEY", ecDER), ecDER},
		{"an EC key in PKCS#8 with its line breaks removed", strings.ReplaceAll(pemOf("PRIVATE KEY", ecDER), "\n", ""), ecDER},
		{"an EC key in SEC 1 form", pemOf("EC PRIVATE KEY", ecSEC1), ecSEC1},
		{"an Ed25519 key in PKCS#8", pemOf("PRIVATE KEY", edDER), edDER},
		{"an RSA PEM with its line breaks written as backslash n", strings.ReplaceAll(pkcs8, "\n", `\n`), der8},
		{"an RSA PEM with its line breaks written as backslash r backslash n", strings.ReplaceAll(pkcs8, "\n", `\r\n`), der8},
		{"an encrypted PEM private key", encrypted, sealed},
		{"an encrypted PEM private key with its line breaks removed", strings.ReplaceAll(encrypted, "\n", ""), sealed},
		{"an encrypted PEM private key with headers", legacy, sealed},
		{"an encrypted PEM private key with headers and its line breaks removed", strings.ReplaceAll(legacy, "\n", ""), sealed},
		{"a PEM cut off before its END line", strings.SplitN(pkcs8, "-----END", 2)[0], der8},
		{"a PEM whose body is not base64", armored("PRIVATE KEY", "not base64!"), nil},
		{"a PGP private key block", armored("PGP PRIVATE KEY BLOCK", "words in place of a key"), nil},
		{"a certificate followed by a key", testCertPEM(t) + pkcs8, der8},
		{"a key file whose private_key is no PEM", googleKeyFile(t, "not a key", testServiceEmail), nil},
	}
}

// testCertPEM is a certificate of the public key of testServiceKey, signed
// with that key, in PEM form.
func testCertPEM(t *testing.T) string {
	t.Helper()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "api"},
		NotBefore: time.Unix(1_800_000_000, 0), NotAfter: time.Unix(1_900_000_000, 0)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &testServiceKey().PublicKey, testServiceKey())
	if err != nil {
		t.Fatal(err)
	}
	return pemOf("CERTIFICATE", der)
}

// clientSecrets answers values a grant secret sends as they stand: a client
// secret, two that look like a key and are not one, a certificate and a
// public key.
func clientSecrets(t *testing.T) []storedValue {
	t.Helper()
	pub, err := x509.MarshalPKIXPublicKey(&testServiceKey().PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return []storedValue{
		{name: "a client secret", value: "s3cr3t-value"},
		{name: "a client secret that starts with a brace", value: "{s3cr3t-value}"},
		{name: "a client secret that holds dashes and the word BEGIN", value: "s3cr3t-----BEGIN-----value"},
		{name: "a PEM certificate alone", value: testCertPEM(t)},
		{name: "a PEM public key", value: pemOf("PUBLIC KEY", pub)},
	}
}

// holdsNoValue fails when the error's text holds the stored value, or 16
// characters in a row of the base64 body of the key in it.
func holdsNoValue(t *testing.T, err error, value string, der []byte) {
	t.Helper()
	text := err.Error()
	if value != "" && strings.Contains(text, value) {
		t.Errorf("the error holds the stored value: %s", text)
	}
	body := base64.StdEncoding.EncodeToString(der)
	for i := 0; i+16 <= len(body); i++ {
		if strings.Contains(text, body[i:i+16]) {
			t.Errorf("the error holds part of the key's base64 body: %s", text)
			return
		}
	}
}

func TestReadSigningKey(t *testing.T) {
	key := testServiceKey()
	der8 := pkcs8Of(t, key)
	der1 := x509.MarshalPKCS1PrivateKey(key)
	pkcs8 := pemOf("PRIVATE KEY", der8)
	pkcs1 := pemOf("RSA PRIVATE KEY", der1)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER := pkcs8Of(t, ec)
	ecSEC1, err := x509.MarshalECPrivateKey(ec)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	file := googleKeyFile(t, pkcs8, testServiceEmail)

	cases := []struct {
		name  string
		value string
		der   []byte // the key material in value, for the error text check
		ok    bool
		email string
	}{
		{name: "PEM PKCS#8", value: pkcs8, ok: true},
		{name: "PEM PKCS#1", value: pkcs1, ok: true},
		{name: "PEM with its line breaks removed", value: strings.ReplaceAll(pkcs8, "\n", ""), ok: true},
		{name: "PEM PKCS#1 with its line breaks removed", value: strings.ReplaceAll(pkcs1, "\n", ""), ok: true},
		{name: "PEM with its line breaks turned to spaces", value: strings.ReplaceAll(pkcs8, "\n", " "), ok: true},
		{name: "PEM with white space around it", value: "\n\t " + pkcs8 + "\n\n", ok: true},
		{name: "Google's key file as downloaded", value: file, ok: true, email: testServiceEmail},
		{name: "the key file with its line breaks removed", value: strings.ReplaceAll(file, "\n", ""), ok: true, email: testServiceEmail},
		{name: "JSON without private_key", value: `{"type":"service_account"}`},
		{name: "a key file whose private_key is no PEM", value: googleKeyFile(t, "not a key", testServiceEmail)},
		{name: "a key file that is not JSON", value: `{"private_key": "` + strings.ReplaceAll(pkcs8, "\n", "") + `"`, der: der8},
		{name: "an EC key", value: pemOf("PRIVATE KEY", ecDER), der: ecDER},
		{name: "an EC key in SEC 1 form", value: pemOf("EC PRIVATE KEY", ecSEC1), der: ecSEC1},
		{name: "a public key", value: pemOf("PUBLIC KEY", pubDER), der: pubDER},
		{name: "a client secret", value: "s3cr3t-value"},
		{name: "a cut paste of the key file", value: "{"},
		{name: "a cut paste of the PEM", value: "-----BEGIN PRIVATE KEY-----"},
		{name: "a PEM whose body is not base64", value: armored("PRIVATE KEY", "not base64!")},
		{name: "an empty value", value: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, email, err := readSigningKey(tc.value)
			if !tc.ok {
				if err == nil {
					t.Fatal("read a key from a value that holds none")
				}
				if got != nil || email != "" {
					t.Errorf("a refusal answered a key or the email %q", email)
				}
				holdsNoValue(t, err, tc.value, tc.der)
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !got.Equal(key) {
				t.Error("read another key than the one stored")
			}
			if email != tc.email {
				t.Errorf("email = %q, want %q", email, tc.email)
			}
		})
	}
}

// assertionParts signs an assertion for st at now and answers its header and
// its claims. It fails the test when the signature does not verify with the
// public key.
func assertionParts(t *testing.T, st ServiceTokenSpec, now time.Time) (string, map[string]json.RawMessage) {
	t.Helper()
	key := testServiceKey()
	signed, err := signAssertion(key, st, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(signed, ".")
	if len(parts) != 3 {
		t.Fatalf("the assertion has %d parts, want 3", len(parts))
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("the signature does not verify with the public key: %v", err)
	}
	var claims map[string]json.RawMessage
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	return string(header), claims
}

func TestSignAssertion(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := ServiceTokenSpec{Grant: "assertion", TokenURL: "https://oauth2.googleapis.com/token", ClientID: testServiceEmail,
		Scopes: []string{"https://www.googleapis.com/auth/androidpublisher", "openid"}}
	noScopes := st
	noScopes.Scopes = nil
	withSubject := st
	withSubject.Subject = "kim@example.com"

	cases := []struct {
		name string
		st   ServiceTokenSpec
		want map[string]string
	}{
		{name: "assertion claims", st: st, want: map[string]string{
			"iss":   `"sa@p.iam.gserviceaccount.com"`,
			"aud":   `"https://oauth2.googleapis.com/token"`,
			"scope": `"https://www.googleapis.com/auth/androidpublisher openid"`,
			"iat":   `1800000000`,
			"exp":   `1800000300`,
		}},
		{name: "no scopes", st: noScopes, want: map[string]string{
			"iss": `"sa@p.iam.gserviceaccount.com"`,
			"aud": `"https://oauth2.googleapis.com/token"`,
			"iat": `1800000000`,
			"exp": `1800000300`,
		}},
		{name: "Google with a subject, for a person of a workspace", st: withSubject, want: map[string]string{
			"iss":   `"sa@p.iam.gserviceaccount.com"`,
			"sub":   `"kim@example.com"`,
			"aud":   `"https://oauth2.googleapis.com/token"`,
			"scope": `"https://www.googleapis.com/auth/androidpublisher openid"`,
			"iat":   `1800000000`,
			"exp":   `1800000300`,
		}},
		{name: "DocuSign, whose audience is not the token address", st: ServiceTokenSpec{Grant: "assertion", TokenURL: "https://account-d.docusign.com/oauth/token",
			ClientID: "c1", Subject: "00000000-0000-0000-0000-000000000000", Audience: "account-d.docusign.com", Scopes: []string{"signature", "impersonation"}}, want: map[string]string{
			"iss":   `"c1"`,
			"sub":   `"00000000-0000-0000-0000-000000000000"`,
			"aud":   `"account-d.docusign.com"`,
			"scope": `"signature impersonation"`,
			"iat":   `1800000000`,
			"exp":   `1800000300`,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header, claims := assertionParts(t, tc.st, now)
			if header != `{"alg":"RS256","typ":"JWT"}` {
				t.Errorf("header = %s", header)
			}
			if len(claims) != len(tc.want) {
				t.Errorf("claims = %v, want exactly %v", claims, tc.want)
			}
			for name, want := range tc.want {
				if got := string(claims[name]); got != want {
					t.Errorf("claim %s = %s, want %s", name, got, want)
				}
			}
		})
	}
}

// TestSignAssertionLeavesTheGlobalAudienceAlone: the flat audience is the
// assertion's own option, so every other token, such as the ones
// internal/authn builds, still encodes its audience as an array.
func TestSignAssertionLeavesTheGlobalAudienceAlone(t *testing.T) {
	st := ServiceTokenSpec{Grant: "assertion", TokenURL: "https://oauth2.googleapis.com/token", ClientID: testServiceEmail}
	if _, err := signAssertion(testServiceKey(), st, time.Now()); err != nil {
		t.Fatal(err)
	}
	tok := jwt.New()
	if err := tok.Set(jwt.AudienceKey, []string{"https://api.example.com"}); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(tok)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"aud":["https://api.example.com"]`) {
		t.Fatalf("a fresh token encodes %s, want its audience as an array", out)
	}
}

func TestCheckServiceKey(t *testing.T) {
	key := testServiceKey()
	der := pkcs8Of(t, key)
	pkcs8 := pemOf("PRIVATE KEY", der)
	service := func(grant string) Manifest {
		return Manifest{Metadata: Metadata{Name: "play-publisher"}, Straza: Extensions{
			Runtime: RuntimeSpec{Kind: RuntimeRest},
			Credential: &CredentialSpec{Kind: CredentialServiceToken, ServiceToken: &ServiceTokenSpec{
				Grant: grant, TokenURL: "https://oauth2.googleapis.com/token", ClientID: testServiceEmail,
				Scopes: []string{"https://www.googleapis.com/auth/androidpublisher"}}},
		}}
	}
	static := Manifest{Metadata: Metadata{Name: "play-publisher"}, Straza: Extensions{
		Runtime:    RuntimeSpec{Kind: RuntimeRest},
		Credential: &CredentialSpec{Kind: CredentialStatic, Inject: &InjectSpec{As: InjectHeader, Name: "Authorization", Template: "Bearer {{secret}}"}},
	}}
	none := Manifest{Metadata: Metadata{Name: "play-publisher"}, Straza: Extensions{Runtime: RuntimeSpec{Kind: RuntimeRest}}}

	const unreadable = "play-publisher takes a private key, and the value is not one Straza can read. Store an RSA private key in PEM form, or Google's key file as it was downloaded."
	const other = "This key file belongs to other@p.iam.gserviceaccount.com, and play-publisher asks for its token as sa@p.iam.gserviceaccount.com. Store the key file of that client, or change clientId in the server document."
	hidden := "a\u202e" + strings.Repeat("b", 300) + "@p.iam.gserviceaccount.com"
	hiddenWant := "This key file belongs to aU+202E" + strings.Repeat("b", 254) + ", and play-publisher asks for its token as sa@p.iam.gserviceaccount.com. Store the key file of that client, or change clientId in the server document."

	cases := []struct {
		name  string
		mf    Manifest
		value string
		want  string // the refusal, empty for none
	}{
		{name: "kind static", mf: static, value: "s3cr3t-value"},
		{name: "no credential block", mf: none, value: "s3cr3t-value"},
		{name: "service_token with grant secret", mf: service("secret"), value: "s3cr3t-value"},
		{name: "assertion with a good PEM", mf: service("assertion"), value: pkcs8},
		{name: "assertion with a cut paste", mf: service("assertion"), value: "{", want: unreadable},
		{name: "assertion with a client secret", mf: service("assertion"), value: "s3cr3t-value", want: unreadable},
		{name: "a key file of another client", mf: service("assertion"), value: googleKeyFile(t, pkcs8, testOtherEmail), want: other},
		{name: "a key file of the same client", mf: service("assertion"), value: googleKeyFile(t, pkcs8, testServiceEmail)},
		{name: "a key file without client_email", mf: service("assertion"), value: googleKeyFile(t, pkcs8, "")},
		{name: "a key file of another client with a long email that hides a character", mf: service("assertion"),
			value: googleKeyFile(t, pkcs8, hidden), want: hiddenWant},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckServiceKey(tc.mf, tc.value)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v\nwant  %s", err, tc.want)
			}
			holdsNoValue(t, err, tc.value, der)
		})
	}
}

// TestCheckServiceKeyUnderGrantSecret pins the store check of a server that
// gets its own token with grant secret: each value that looks like a
// private key is refused with the sentence, which holds no part of the
// value, and a client secret is stored, also one that looks like a key, a
// certificate and a public key.
func TestCheckServiceKeyUnderGrantSecret(t *testing.T) {
	mf := Manifest{Metadata: Metadata{Name: "play-publisher"}, Straza: Extensions{
		Runtime: RuntimeSpec{Kind: RuntimeRest},
		Credential: &CredentialSpec{Kind: CredentialServiceToken, ServiceToken: &ServiceTokenSpec{
			Grant: "secret", TokenURL: "https://login.example.com/token", ClientID: "c1"}},
	}}
	const keyAsSecret = "play-publisher takes a client secret, and the value is a private key. Store the client secret the provider issued for play-publisher."
	type row struct {
		storedValue
		want string // the refusal, empty for none
	}
	var cases []row
	for _, v := range keyForms(t) {
		cases = append(cases, row{v, keyAsSecret})
	}
	for _, v := range clientSecrets(t) {
		cases = append(cases, row{v, ""})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckServiceKey(mf, tc.value)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v\nwant  %s", err, tc.want)
			}
			holdsNoValue(t, err, tc.value, tc.der)
		})
	}
}
