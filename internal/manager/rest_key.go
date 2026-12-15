package manager

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwt"
)

// assertionLife is how long a signed assertion is valid.
const assertionLife = 5 * time.Minute

// readSigningKey reads the private key that a service_token server with
// grant assertion signs with, from its stored secret: Google's key file as
// it was downloaded, or an RSA private key in PEM form, also with its line
// breaks removed. clientEmail is the key file's client_email as it stands,
// empty for a PEM. Only an RSA key passes, because the assertion is RS256.
// No error quotes the value or any part of it.
func readSigningKey(stored string) (key *rsa.PrivateKey, clientEmail string, err error) {
	text := strings.TrimSpace(stored)
	if !strings.HasPrefix(text, "{") {
		key, err = pemKey(text)
		return key, "", err
	}
	var file struct {
		PrivateKey  string `json:"private_key"`
		ClientEmail string `json:"client_email"`
	}
	// The decoder's own error can quote a character of the value, so it is
	// dropped.
	if json.Unmarshal([]byte(text), &file) != nil {
		return nil, "", errors.New("the key file is not JSON")
	}
	if file.PrivateKey == "" {
		return nil, "", errors.New("the key file holds no private_key")
	}
	if key, err = pemKey(file.PrivateKey); err != nil {
		return nil, "", err
	}
	return key, file.ClientEmail, nil
}

// pemKey reads an RSA private key from one PEM block, PRIVATE KEY in PKCS#8
// or RSA PRIVATE KEY in PKCS#1. The parsers' own errors are dropped, so no
// error carries a byte of the key.
func pemKey(text string) (*rsa.PrivateKey, error) {
	text = strings.TrimSpace(text)
	var der []byte
	if block, _ := pem.Decode([]byte(text)); block != nil {
		if block.Type != "PRIVATE KEY" && block.Type != "RSA PRIVATE KEY" {
			return nil, errors.New("the PEM block is not a private key")
		}
		der = block.Bytes
	} else if der = unbrokenPEM(text); der == nil {
		return nil, errors.New("the value holds no PEM private key")
	}
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("the private key is not an RSA key")
		}
		return rk, nil
	}
	if rk, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return rk, nil
	}
	return nil, errors.New("the private key is neither PKCS#8 nor PKCS#1")
}

// unbrokenPEM reads a PEM private key whose line breaks were removed, as an
// HTML password input removes them: the text between the armor lines, read
// as base64 with all white space dropped. It answers nil for anything else.
func unbrokenPEM(text string) []byte {
	for _, label := range []string{"PRIVATE KEY", "RSA PRIVATE KEY"} {
		body, ok := strings.CutPrefix(text, "-----BEGIN "+label+"-----")
		if !ok {
			continue
		}
		if body, ok = strings.CutSuffix(body, "-----END "+label+"-----"); !ok {
			return nil
		}
		der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(body), ""))
		if err != nil {
			return nil
		}
		return der
	}
	return nil
}

// keyArmor matches the BEGIN line of an armored private key, a PEM block of
// any kind or a PGP block.
var keyArmor = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z ]*-----`)

// looksLikeKey reports whether a stored value looks like a private key,
// which the grant secret must not send as the password: readSigningKey
// reads it, it holds the BEGIN line of an armored private key, whatever
// follows that line, or it is a JSON object with a private_key that is not
// empty. Only readSigningKey parses a key, and the other checks read the
// form alone.
func looksLikeKey(value string) bool {
	if _, _, err := readSigningKey(value); err == nil {
		return true
	}
	if keyArmor.MatchString(value) {
		return true
	}
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		return false
	}
	var file struct {
		PrivateKey string `json:"private_key"`
	}
	return json.Unmarshal([]byte(value), &file) == nil && file.PrivateKey != ""
}

// signAssertion signs the RS256 assertion of a service_token server with
// grant assertion: iss the client id, aud the token address as stored and
// written as one JSON string, scope the scopes joined by a space and left
// out when there are none, iat now and exp five minutes later, and no sub.
// The flat audience is set on this token alone: jwt.Settings would change
// every token internal/authn builds.
func signAssertion(key *rsa.PrivateKey, st ServiceTokenSpec, now time.Time) (string, error) {
	b := jwt.NewBuilder().Issuer(st.ClientID).Audience([]string{st.TokenURL}).
		IssuedAt(now).Expiration(now.Add(assertionLife))
	if len(st.Scopes) > 0 {
		b = b.Claim("scope", strings.Join(st.Scopes, " "))
	}
	tok, err := b.Build()
	if err != nil {
		return "", fmt.Errorf("build the assertion: %w", err)
	}
	tok.Options().Enable(jwt.FlattenAudience)
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.RS256(), key))
	if err != nil {
		return "", fmt.Errorf("sign the assertion: %w", err)
	}
	return string(signed), nil
}

// CheckServiceKey refuses a secret that does not fit the grant of a
// service_token server, in both directions. Under grant assertion it refuses
// a value readSigningKey cannot read, or a key file whose client_email is
// set and differs from the document's clientId. Under grant secret it
// refuses a value that looksLikeKey takes for a private key, which the grant
// would send to the token address as the password. It answers nil for every
// other manifest. The refusal names the server, and for a key file of
// another client its client_email and the clientId, and no other part of
// the value.
func CheckServiceKey(mf Manifest, value string) error {
	c := mf.Straza.Credential
	if c == nil || c.Kind != CredentialServiceToken || c.ServiceToken == nil {
		return nil
	}
	if c.ServiceToken.Grant == "secret" {
		if looksLikeKey(value) {
			msg := fmt.Sprintf("%s takes a client secret, and the value is a private key. Store the client secret the provider issued for %s.", mf.Metadata.Name, mf.Metadata.Name)
			return errors.New(msg)
		}
		return nil
	}
	if c.ServiceToken.Grant != "assertion" {
		return nil
	}
	_, email, err := readSigningKey(value)
	if err != nil {
		msg := fmt.Sprintf("%s takes a private key, and the value is not one Straza can read. Store an RSA private key in PEM form, or Google's key file as it was downloaded.", mf.Metadata.Name)
		return errors.New(msg)
	}
	if email == "" || email == c.ServiceToken.ClientID {
		return nil
	}
	n := 0
	for i := range email {
		if n == 256 {
			email = email[:i]
			break
		}
		n++
	}
	msg := fmt.Sprintf("This key file belongs to %s, and %s asks for its token as %s. Store the key file of that client, or change clientId in the server document.",
		visible(email), mf.Metadata.Name, visible(c.ServiceToken.ClientID))
	return errors.New(msg)
}
