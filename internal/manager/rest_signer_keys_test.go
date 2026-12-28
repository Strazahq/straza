package manager

import (
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/asn1"
	"strings"
	"testing"
)

// ecParams is the block that names the curve P-256, which openssl ecparam
// -genkey writes in front of the key.
func ecParams(t *testing.T) string {
	t.Helper()
	der, err := asn1.Marshal(asn1.ObjectIdentifier{1, 2, 840, 10045, 3, 1, 7})
	if err != nil {
		t.Fatal(err)
	}
	return pemOf("EC PARAMETERS", der)
}

// unfitKeys answers values that no server which signs its own token may
// store: keys of another type, curve or length, and values that hold none.
func unfitKeys(t *testing.T) []storedValue {
	t.Helper()
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&testP256Key().PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	small8, small1, edDER := pkcs8Of(t, small), x509.MarshalPKCS1PrivateKey(small), pkcs8Of(t, ed)
	p384, p224 := newECKey(elliptic.P384()), newECKey(elliptic.P224())
	good := applePEM(t)
	return []storedValue{
		{"an RSA key of 1024 bits", pemOf("PRIVATE KEY", small8), small8},
		{"an RSA key of 1024 bits in PKCS#1", pemOf("RSA PRIVATE KEY", small1), small1},
		{"an RSA key of 512 bits", smallRSAKey(t), nil},
		{"a key file with an RSA key of 1024 bits", googleKeyFile(t, pemOf("PRIVATE KEY", small8), testServiceEmail), small8},
		{"an Ed25519 key", pemOf("PRIVATE KEY", edDER), edDER},
		{"a P-384 key", pemOf("PRIVATE KEY", pkcs8Of(t, p384)), pkcs8Of(t, p384)},
		{"a P-384 key in SEC 1 form", pemOf("EC PRIVATE KEY", sec1Of(t, p384)), sec1Of(t, p384)},
		{"a key on a curve of 224 bits", pemOf("PRIVATE KEY", pkcs8Of(t, p224)), pkcs8Of(t, p224)},
		{"a P-384 key behind its parameters", ecParams(t) + pemOf("EC PRIVATE KEY", sec1Of(t, p384)), sec1Of(t, p384)},
		{"a key behind two blocks of parameters", ecParams(t) + ecParams(t) + pemOf("EC PRIVATE KEY", sec1Of(t, testP256Key())), sec1Of(t, testP256Key())},
		{"the parameters of a key alone", ecParams(t), nil},
		{"an encrypted key", pemOf("ENCRYPTED PRIVATE KEY", pkcs8Of(t, testP256Key())), pkcs8Of(t, testP256Key())},
		{"a key under the label of a certificate", pemOf("CERTIFICATE", pkcs8Of(t, testP256Key())), pkcs8Of(t, testP256Key())},
		{"a public key", pemOf("PUBLIC KEY", pub), pub},
		{"a certificate", testCertPEM(t), nil},
		{"a key cut off before its END line", strings.SplitN(good, "-----END", 2)[0], pkcs8Of(t, testP256Key())},
		{"a key file without private_key", `{"type":"service_account"}`, nil},
		{"a key file that is not JSON", "{" + good, pkcs8Of(t, testP256Key())},
		{"a client secret", "not-a-real-secret", nil},
		{"an empty value", "", nil},
	}
}

// signingKeys answers the values that a server which signs its own token
// may store, each with the algorithm its key signs with.
func signingKeys(t *testing.T) []struct {
	storedValue
	alg, email string
} {
	t.Helper()
	ec8, ec1 := pkcs8Of(t, testP256Key()), sec1Of(t, testP256Key())
	rsa8, rsa1 := pkcs8Of(t, testServiceKey()), x509.MarshalPKCS1PrivateKey(testServiceKey())
	p8 := pemOf("PRIVATE KEY", ec8)
	flat := func(s string) string { return strings.ReplaceAll(s, "\n", "") }
	return []struct {
		storedValue
		alg, email string
	}{
		{storedValue{"Apple's .p8 file", p8, ec8}, "ES256", ""},
		{storedValue{"Apple's .p8 file with its line breaks removed", flat(p8), ec8}, "ES256", ""},
		{storedValue{"Apple's .p8 file with white space around it", "\n\t " + p8 + "\n\n", ec8}, "ES256", ""},
		{storedValue{"a P-256 key in SEC 1 form", pemOf("EC PRIVATE KEY", ec1), ec1}, "ES256", ""},
		{storedValue{"a P-256 key in SEC 1 form with its line breaks removed", flat(pemOf("EC PRIVATE KEY", ec1)), ec1}, "ES256", ""},
		{storedValue{"the key file openssl ecparam writes", ecParams(t) + pemOf("EC PRIVATE KEY", ec1), ec1}, "ES256", ""},
		{storedValue{"the key file openssl ecparam writes with its line breaks removed", flat(ecParams(t) + pemOf("EC PRIVATE KEY", ec1)), ec1}, "ES256", ""},
		{storedValue{"the key file openssl ecparam writes with the line breaks of Windows", strings.ReplaceAll(ecParams(t)+pemOf("EC PRIVATE KEY", ec1), "\n", "\r\n"), ec1}, "ES256", ""},
		{storedValue{"an RSA key of 2048 bits", pemOf("PRIVATE KEY", rsa8), rsa8}, "RS256", ""},
		{storedValue{"an RSA key of 2048 bits in PKCS#1", pemOf("RSA PRIVATE KEY", rsa1), rsa1}, "RS256", ""},
		{storedValue{"an RSA key in PKCS#1 with its line breaks removed", flat(pemOf("RSA PRIVATE KEY", rsa1)), rsa1}, "RS256", ""},
		{storedValue{"Google's key file", googleKeyFile(t, pemOf("PRIVATE KEY", rsa8), testServiceEmail), rsa8}, "RS256", testServiceEmail},
	}
}

// TestReadOwnTokenKey pins which stored values a server that signs its own
// token can sign with, and with which algorithm. No refusal holds a part of
// the value.
func TestReadOwnTokenKey(t *testing.T) {
	t.Parallel()
	for _, tc := range signingKeys(t) {
		key, alg, email, err := readOwnTokenKey(tc.value)
		if err != nil || alg.String() != tc.alg || email != tc.email || key == nil {
			t.Errorf("%s reads as %T, %s, %q, %v, want %s and %q", tc.name, key, alg, email, err, tc.alg, tc.email)
		}
	}
	for _, tc := range unfitKeys(t) {
		key, _, email, err := readOwnTokenKey(tc.value)
		if err == nil || key != nil || email != "" {
			t.Errorf("%s reads as %T, %q, %v, want a refusal", tc.name, key, email, err)
			continue
		}
		holdsNoValue(t, err, tc.value, tc.der)
	}
}

// TestCheckServiceKeyOfAServerThatSigns pins the store check of a server
// that signs its own token: a key Straza can sign with is stored, every
// other value is refused with one sentence, and so is Google's key file of
// another account than the issuer the document names. A P-256 key stays
// refused where the key signs a request for a token, which is RS256.
func TestCheckServiceKeyOfAServerThatSigns(t *testing.T) {
	t.Parallel()
	server := func(st ServiceTokenSpec) Manifest {
		return Manifest{Metadata: Metadata{Name: "appstore"}, Straza: Extensions{Runtime: RuntimeSpec{Kind: RuntimeRest},
			Credential: &CredentialSpec{Kind: CredentialServiceToken, ServiceToken: &st}}}
	}
	const (
		unfit = "appstore signs its own token with a private key, and the value is not one Straza can sign with. Store an RSA private key of 2048 bits or more in PEM form, or a P-256 key such as Apple's .p8 file."
		other = "This key file belongs to other@p.iam.gserviceaccount.com, and appstore signs its token as sa@p.iam.gserviceaccount.com. Store the key file of that issuer, or change issuer in the server document."
	)
	file := func(email string) string { return googleKeyFile(t, servicePEM(t), email) }
	google := ownToken("", testServiceEmail, testServiceEmail, "https://www.googleapis.com/", nil)
	type row struct {
		storedValue
		st   ServiceTokenSpec
		want string
	}
	rows := []row{
		{storedValue{"Google's key file of the issuer", file(testServiceEmail), nil}, google, ""},
		{storedValue{"Google's key file of another account", file(testOtherEmail), nil}, google, other},
		{storedValue{"Google's key file without client_email", file(""), nil}, google, ""},
		{storedValue{"Google's key file and no issuer in the document", file(testOtherEmail), nil}, appleIndividual, ""},
		{storedValue{"a key file of another account with a long email that hides a character", file("a\u202e" + strings.Repeat("b", 300)), nil}, google,
			"This key file belongs to aU+202E" + strings.Repeat("b", 254) + ", and appstore signs its token as sa@p.iam.gserviceaccount.com. Store the key file of that issuer, or change issuer in the server document."},
	}
	for _, v := range signingKeys(t) {
		rows = append(rows, row{v.storedValue, appleIndividual, ""})
	}
	for _, v := range unfitKeys(t) {
		rows = append(rows, row{v, appleIndividual, unfit})
	}
	traded := assertionGrant("https://login.example.com/token")
	for _, v := range signingKeys(t)[:8] {
		rows = append(rows, row{storedValue{v.name + " with grant assertion", v.value, v.der}, traded,
			"appstore takes a private key, and the value is not one Straza can read. Store an RSA private key in PEM form, or Google's key file as it was downloaded."})
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckServiceKey(server(tc.st), tc.value)
			if errText(err) != tc.want {
				t.Fatalf("err = %v\nwant  %s", err, tc.want)
			}
			if err != nil {
				holdsNoValue(t, err, tc.value, tc.der)
			}
		})
	}
}
