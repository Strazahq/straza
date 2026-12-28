package manager

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jws"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/strazahq/straza/internal/tokengrant"
)

// A token that Straza signs itself is dated ownTokenBack before it is
// signed, so that a clock that runs a little fast does no harm, and lives
// ownTokenLife from that date. minOwnRSA is the shortest RSA key it is
// signed with.
const (
	ownTokenBack = 60 * time.Second
	ownTokenLife = 540 * time.Second
	minOwnRSA    = 2048
)

// The error and the line of a stored private key that a server which signs
// its own token cannot sign with, and of a signature that failed, with the
// server for each %s, and the error of a call while no key is stored.
const (
	tokenOwnKey     = `the private key stored for %s is not one Straza can sign with. Tell the user, so that an administrator stores an RSA key of 2048 bits or more, or a P-256 key such as Apple's .p8 file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s`
	lineOwnKey      = `The private key stored for %s is not one Straza can sign with. Store an RSA key of 2048 bits or more, or a P-256 key such as Apple's .p8 file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s`
	tokenOwnSign    = `Straza could not sign the token of %s with the stored private key. Tell the user, so that an administrator stores the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s`                                                   // #nosec G101 -- a refusal sentence, not a credential
	lineOwnSign     = `Straza could not sign the token of %s with the stored private key. Store the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s`                                                                                            // #nosec G101 -- a log sentence, not a credential
	tokenOwnMissing = `MCP server %s signs its own token with a private key, and none is stored for the server. An administrator pastes it on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s` // #nosec G101 -- a refusal sentence, not a credential
)

// ownTokens holds the token a rest server sends of its own: restTokens
// gets it at a token address and restSigner signs it. token answers the
// token of the stored secret, rejected tells that the API answered 401 to
// a request that carried token, and close ends what the holder keeps open.
type ownTokens interface {
	token(ctx context.Context, stored string) (string, error)
	rejected(stored, token string)
	close()
}

// restSigner is the ownTokens of a rest server whose grant is self_signed.
// It signs the token with the server's stored private key, asks no address
// and keeps one token, for the row it was signed with. Each replica holds
// its own, and a new document starts an empty one.
type restSigner struct {
	name string // the server's
	spec ServiceTokenSpec
	ring *Ring
	log  *slog.Logger
	now  func() time.Time

	mu       sync.Mutex
	row      [32]byte // the SHA-256 of the stored key that signed kept
	kept     string   // "" for none
	expiry   time.Time
	lastLine string // the line last written to the ring, "" after a good token
}

// token answers the kept token while it was signed with stored and has
// tokengrant.RenewWindow left, and signs a new one otherwise. Calls at once
// wait for the one signature, which takes about a millisecond.
func (s *restSigner) token(_ context.Context, stored string) (string, error) {
	row := sha256.Sum256([]byte(stored))
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.kept != "" && s.row == row && s.expiry.Sub(now) >= tokengrant.RenewWindow {
		return s.kept, nil
	}
	s.kept = ""
	key, alg, _, err := readOwnTokenKey(stored)
	if err != nil {
		return "", s.refuse(tokenOwnKey, lineOwnKey, "manager: the private key stored for a server that signs its own token cannot sign it", err)
	}
	signed, expiry, err := signOwnToken(key, alg, s.spec, now)
	if err != nil {
		return "", s.unsigned(err)
	}
	s.kept, s.row, s.expiry, s.lastLine = signed, row, expiry, ""
	return signed, nil
}

// unsigned is the refusal of a token whose signature failed with err. The
// caller holds s.mu.
func (s *restSigner) unsigned(err error) error {
	return s.refuse(tokenOwnSign, lineOwnSign, "manager: a server's own token was not signed", err)
}

// refuse answers the refusal text and writes line to the ring and one Error
// line with the cause to the log, unless line is the one written last with
// no good token since. text and line name the server twice. The caller
// holds s.mu.
func (s *restSigner) refuse(text, line, logged string, cause error) error {
	r := &tokenRefusal{text: fmt.Sprintf(text, s.name, s.name), line: fmt.Sprintf(line, s.name, s.name)}
	if r.line != s.lastLine {
		s.lastLine = r.line
		s.ring.Append(r.line)
		s.log.Error(logged, "app", s.name, "err", cause.Error())
	}
	return r
}

// rejected drops the kept token when it is the one the API refused, so the
// next call signs a new one. Signing asks nobody, so nothing bounds it.
func (s *restSigner) rejected(stored, token string) {
	row := sha256.Sum256([]byte(stored))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row == row && s.kept == token {
		s.kept = ""
	}
}

// close does nothing, because a signer keeps no connection.
func (s *restSigner) close() {}

// signOwnToken signs the token of a server whose grant is self_signed and
// answers it with its expiry. The header holds alg, typ and, when the
// document names a key id, kid. The claims are iss, sub and aud where the
// document names them, iat, exp and the document's fixed claims, and
// nothing else. aud is one JSON string, set so on this token alone.
func signOwnToken(key any, alg jwa.SignatureAlgorithm, st ServiceTokenSpec, now time.Time) (string, time.Time, error) {
	issued := now.Truncate(time.Second).Add(-ownTokenBack)
	expiry := issued.Add(ownTokenLife)
	b := jwt.NewBuilder().IssuedAt(issued).Expiration(expiry)
	if st.Issuer != "" {
		b = b.Issuer(st.Issuer)
	}
	if st.Subject != "" {
		b = b.Subject(st.Subject)
	}
	if st.Audience != "" {
		b = b.Audience([]string{st.Audience})
	}
	for name, value := range st.Claims {
		b = b.Claim(name, value)
	}
	tok, err := b.Build()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("build the token: %w", err)
	}
	tok.Options().Enable(jwt.FlattenAudience)
	header := jws.NewHeaders()
	if st.KeyID != "" {
		if err := header.Set(jws.KeyIDKey, st.KeyID); err != nil {
			return "", time.Time{}, fmt.Errorf("write the key id: %w", err)
		}
	}
	signed, err := jwt.Sign(tok, jwt.WithKey(alg, key, jws.WithProtectedHeaders(header)))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign the token: %w", err)
	}
	return string(signed), expiry, nil
}

// ecParamsRe matches the EC PARAMETERS block in front of the key in the file
// that openssl ecparam -genkey writes, also with its line breaks removed. It
// names the curve, which the key names itself.
var ecParamsRe = regexp.MustCompile(`^\s*-----BEGIN EC PARAMETERS-----[A-Za-z0-9+/=\s]*-----END EC PARAMETERS-----`)

// readOwnTokenKey reads the private key that a server signs its own token
// with, from its stored secret, and the algorithm the key signs with: ES256
// for a P-256 key and RS256 for an RSA key of minOwnRSA bits or more. The
// secret is one PEM block, in PKCS#8, SEC 1 or PKCS#1, also with its line
// breaks removed or behind one block of ecParamsRe, or Google's key file,
// whose client_email it answers too.
// Every other key is refused. No error quotes the value or any part of it.
func readOwnTokenKey(stored string) (key any, alg jwa.SignatureAlgorithm, clientEmail string, err error) {
	text, clientEmail, err := keyText(stored)
	if err != nil {
		return nil, alg, "", err
	}
	der, err := keyDER(ecParamsRe.ReplaceAllString(text, ""), "PRIVATE KEY", "EC PRIVATE KEY", "RSA PRIVATE KEY")
	if err != nil {
		return nil, alg, "", err
	}
	// The parsers' own errors are dropped, so no error carries a byte of the
	// key.
	if key, err = x509.ParsePKCS8PrivateKey(der); err != nil {
		if ec, err := x509.ParseECPrivateKey(der); err == nil {
			key = ec
		} else if rk, err := x509.ParsePKCS1PrivateKey(der); err == nil {
			key = rk
		} else {
			return nil, alg, "", errors.New("the private key is neither PKCS#8, SEC 1 nor PKCS#1")
		}
	}
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if k.N.BitLen() < minOwnRSA {
			return nil, alg, "", fmt.Errorf("the RSA key is shorter than %d bits", minOwnRSA)
		}
		return k, jwa.RS256(), clientEmail, nil
	case *ecdsa.PrivateKey:
		if k.Curve != elliptic.P256() {
			return nil, alg, "", errors.New("the EC key is not on the curve P-256")
		}
		return k, jwa.ES256(), clientEmail, nil
	}
	return nil, alg, "", errors.New("the private key is neither an RSA key nor a P-256 key")
}
