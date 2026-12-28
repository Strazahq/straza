package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// providerTimeout bounds one request to the identity provider, for the
// discovery document or for the keys, from the dial to the last byte. A
// browser and an agent's client wait 10 seconds for the answer to a sign-in,
// so the limit is shorter and strazad's own sentence reaches them.
const providerTimeout = 8 * time.Second

// maxProviderAnswer bounds the body of one answer of the identity provider,
// after it is unpacked. strazad does not control its length.
const maxProviderAnswer = 1 << 20

// errAnswerTooLong ends the read of an answer over maxProviderAnswer.
var errAnswerTooLong = errors.New("answered more than 1 MiB, which is no OpenID Connect document")

// newProviderClient returns the HTTP client for every request to the
// identity provider. It bounds the time and the size of each answer.
func newProviderClient() *http.Client {
	return &http.Client{Timeout: providerTimeout, Transport: boundedAnswers{http.DefaultTransport}}
}

// boundedAnswers is a RoundTripper whose answers end at maxProviderAnswer
// with errAnswerTooLong.
type boundedAnswers struct{ next http.RoundTripper }

// RoundTrip implements http.RoundTripper.
func (t boundedAnswers) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = boundedBody{http.MaxBytesReader(nil, resp.Body, maxProviderAnswer)}
	return resp, nil
}

type boundedBody struct{ io.ReadCloser }

// Read names the provider's answer in the error, where MaxBytesReader speaks
// of a request.
func (b boundedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.As(err, new(*http.MaxBytesError)) {
		err = errAnswerTooLong
	}
	return n, err
}

// ProviderConfigError is Discover's failure when the settings and the
// identity provider do not fit: the discovery document names another issuer,
// or the right one without a usable jwks_uri, or its address is no usable
// URL. Trying again does not help until somebody corrects one of the two.
type ProviderConfigError struct{ Err error }

func (e *ProviderConfigError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *ProviderConfigError) Unwrap() error { return e.Err }

// ProviderUnavailableError says that the identity provider is not there
// yet. Discover returns it for every failure that is no ProviderConfigError,
// such as no answer, a status other than 200 or a proxy's answer during
// maintenance, a page or JSON that names no issuer. VerifyLogin and
// VerifyLoginFacts return it for a token that only the provider's keys can
// judge while strazad does not have them, so it is no refusal of the token.
type ProviderUnavailableError struct{ Err error }

func (e *ProviderUnavailableError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *ProviderUnavailableError) Unwrap() error { return e.Err }

// Ready reports whether a Discover has worked, so that sign-ins can be
// checked. It never turns back to false.
func (v *ExternalVerifier) Ready() bool { return v.keys.Load() != nil }

// Discover reads the provider's discovery document once, from
// oidc.discoveryUrl or else from the issuer's own address, and lets the
// verifier take sign-ins when the document fits the settings. Its error is
// a *ProviderConfigError or a *ProviderUnavailableError, and a verifier that
// was ready stays so. Discover may run beside sign-ins.
func (v *ExternalVerifier) Discover(ctx context.Context) error {
	jwksURI, err := v.readDocument(ctx)
	if err != nil {
		v.unread.Store(&ProviderUnavailableError{err})
		return err
	}
	v.keys.Store(&providerKeys{client: v.client, uri: jwksURI})
	return nil
}

// RefreshKeys asks the provider for its signing keys, so that a key which
// was removed there stops signing people in. An answer with a usable key
// replaces the held keys. Any other outcome is an error and leaves them. held
// says whether strazad holds a key afterwards. Within 10 seconds of a read
// that worked it asks nothing and returns no error. A sign-in may wait for
// the same request, so ctx has to be strazad's own and not a caller's. Before
// a Discover has worked, the error is the one of the last Discover.
func (v *ExternalVerifier) RefreshKeys(ctx context.Context) (held bool, err error) {
	keys := v.keys.Load()
	if keys == nil {
		return false, v.unread.Load()
	}
	return keys.refresh(ctx)
}

// readDocument fetches the discovery document, checks that it names the
// configured issuer exactly, and answers its jwks_uri. go-oidc's
// InsecureIssuerURLContext would skip that comparison for a document from
// oidc.discoveryUrl, so the document is decoded and compared here for both
// settings.
func (v *ExternalVerifier) readDocument(ctx context.Context) (jwksURI string, err error) {
	const fix = "Point oidc.discoveryUrl at your identity provider's /.well-known/openid-configuration address"
	at, setting := v.discoveryURL, "oidc.discoveryUrl"
	if at == "" {
		at, setting = strings.TrimSuffix(v.issuerURL, "/")+"/.well-known/openid-configuration", "oidc.issuer"
	}
	misconfigured := func(format string, args ...any) (string, error) {
		return "", &ProviderConfigError{fmt.Errorf(format, args...)}
	}
	unavailable := func(format string, args ...any) (string, error) {
		return "", &ProviderUnavailableError{fmt.Errorf(format, args...)}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err == nil && !dialable(req.URL) {
		err = errors.New("it is no http:// or https:// URL with a host")
	}
	if err != nil {
		return misconfigured("authn: the discovery document address %s, set by %s, is not usable: %w. %s", at, setting, err, fix)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return unavailable("authn: reach the discovery document at %s, set by %s: %s. Check that strazad can reach that address", at, setting, cutCause(err))
	}
	defer func() { _ = resp.Body.Close() }()
	// From 500 on the address is right and the provider is ill.
	if resp.StatusCode >= http.StatusInternalServerError {
		return unavailable("authn: the discovery document at %s, set by %s, answered HTTP %d", at, setting, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return unavailable("authn: the discovery document at %s, set by %s, answered HTTP %d. %s", at, setting, resp.StatusCode, fix)
	}
	raw, err := io.ReadAll(resp.Body)
	if errors.Is(err, errAnswerTooLong) {
		return unavailable("authn: the discovery document at %s, set by %s, %w. %s", at, setting, err, fix)
	}
	if err != nil {
		return unavailable("authn: reach the discovery document at %s, set by %s: %s. Check that strazad can reach that address", at, setting, cutCause(err))
	}
	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	err = json.Unmarshal(raw, &doc)
	if err == nil && doc.Issuer == "" {
		err = errors.New("it names no issuer")
	}
	if err != nil {
		return unavailable("authn: the discovery document at %s, set by %s, is not OpenID Connect discovery JSON: %s. %s", at, setting, cutCause(err), fix)
	}
	// The document's own values are cut, because strazad does not control
	// their length.
	if doc.Issuer != v.issuerURL {
		return misconfigured("authn: the discovery document at %s names issuer %.200q, but oidc.issuer is %q. Set oidc.issuer to the issuer your identity provider puts in its tokens, or point oidc.discoveryUrl at that provider's own discovery document", at, doc.Issuer, v.issuerURL)
	}
	if doc.JWKSURI == "" {
		return misconfigured("authn: the discovery document at %s names no jwks_uri, so strazad cannot check token signatures. %s", at, fix)
	}
	if u, err := url.Parse(doc.JWKSURI); err != nil || !dialable(u) {
		return misconfigured("authn: the discovery document at %s names the jwks_uri %.200q, which strazad cannot use: it is no http:// or https:// URL with a host. %s", at, doc.JWKSURI, fix)
	}
	return doc.JWKSURI, nil
}

// dialable reports whether u is an http or https URL with a host.
func dialable(u *url.URL) bool {
	return u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

// verifyToken validates a raw ID token: its form, issuer, audience and time,
// and its signature under the provider's keys. A token that everything but
// the keys accepts, while strazad cannot get them, is a
// *ProviderUnavailableError. Every other error refuses the token.
func (v *ExternalVerifier) verifyToken(ctx context.Context, raw string) (*oidc.IDToken, error) {
	// The claims are read first and without the signature, only to refuse.
	// A token they refuse stays refused while the provider is down: a client
	// of the built-in issuer whose token expired is told so, and fetches a
	// new one. The claims are anybody's text until the signature is checked,
	// so the error, which the server logs, is cut.
	unsigned := *v.config
	unsigned.InsecureSkipSignatureCheck = true
	if _, err := oidc.NewVerifier(v.issuerURL, nil, &unsigned).Verify(ctx, raw); err != nil {
		return nil, fmt.Errorf("%.300s", err.Error())
	}
	keys := &signInKeys{from: v.keys.Load(), away: v.unread.Load()}
	idToken, err := oidc.NewVerifier(v.issuerURL, keys, v.config).Verify(ctx, raw)
	if keys.missing != nil {
		return nil, keys.missing
	}
	return idToken, err
}

// signInKeys is the provider's key set for the check of one token. It keeps
// the error that says the keys could not be had, because go-oidc's verifier
// turns the key set's error into text.
type signInKeys struct {
	from    *providerKeys             // nil until a Discover worked
	away    *ProviderUnavailableError // what to answer until then
	missing *ProviderUnavailableError
}

// VerifySignature implements oidc.KeySet.
func (k *signInKeys) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	if k.from == nil {
		k.missing = k.away
		return nil, k.missing
	}
	payload, err := k.from.verify(ctx, raw)
	errors.As(err, &k.missing)
	return payload, err
}
