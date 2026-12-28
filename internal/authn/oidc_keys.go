package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// signingAlgs are the signature algorithms strazad accepts on an ID token of
// the identity provider.
var signingAlgs = []jose.SignatureAlgorithm{jose.RS256, jose.ES256, jose.EdDSA}

// keyFetchPause is how long strazad does not ask for the provider's keys
// again after it got them. Anybody can send a token with a made-up key id,
// and without the pause each one would become a request to the provider.
const keyFetchPause = 10 * time.Second

// errNoKeyAccepts refuses a token whose signature no key of the provider
// accepts.
var errNoKeyAccepts = errors.New("authn: no key of the identity provider accepts the signature")

// providerKeys holds the signing keys that the identity provider lists at
// its jwks_uri. go-oidc's own key set drops the keys it holds when the
// provider answers a document without any, and gives the error of a fetch
// as text only. The methods may be called beside each other.
type providerKeys struct {
	client *http.Client
	uri    string

	mu      sync.Mutex
	held    []jose.JSONWebKey // replaced whole, never changed in place
	fetched time.Time         // when the last fetch that worked ended
	running *keyFetch         // nil while none runs
}

// keyFetch is one request for the keys, which every caller that needs it
// waits for. err is set before done is closed.
type keyFetch struct {
	done chan struct{}
	err  error
}

// verify returns the payload of the signed token raw when a key of the
// provider accepts its signature. A token that no held key accepts makes
// strazad ask for the keys, unless it got them within keyFetchPause, and it
// is refused when they do not accept it either. A fetch that fails is a
// *ProviderUnavailableError, except for a token whose key id strazad holds a
// key for. That key refused it, so it is refused, and a forged token does not
// read as an outage.
func (k *providerKeys) verify(ctx context.Context, raw string) ([]byte, error) {
	jws, err := jose.ParseSigned(raw, signingAlgs)
	if err != nil {
		return nil, fmt.Errorf("authn: parse the signed token: %w", err)
	}
	if len(jws.Signatures) != 1 {
		return nil, errors.New("authn: an ID token carries one signature")
	}
	payload, judged := k.check(jws)
	if payload != nil {
		return payload, nil
	}
	// The request belongs to every caller that waits for it, so none of
	// their contexts ends it. The client's own limit does.
	if fetch := k.fetch(context.WithoutCancel(ctx)); fetch != nil {
		var err error
		select {
		case <-ctx.Done():
			err = fmt.Errorf("authn: wait for the identity provider's keys at %.200s: %w", k.uri, ctx.Err())
		case <-fetch.done:
			err = fetch.err
		}
		if err != nil && !judged {
			return nil, &ProviderUnavailableError{err}
		}
	}
	// Another caller's fetch may have ended since the first check, so the
	// keys are asked again also when this call started none.
	if payload, _ := k.check(jws); payload != nil {
		return payload, nil
	}
	return nil, errNoKeyAccepts
}

// check returns the payload of jws when a held key accepts it, else nil, and
// whether a held key carries the token's key id. A token without a key id is
// tried on every held key.
func (k *providerKeys) check(jws *jose.JSONWebSignature) (payload []byte, judged bool) {
	k.mu.Lock()
	held := k.held
	k.mu.Unlock()
	kid := jws.Signatures[0].Header.KeyID
	for i := range held {
		if kid != "" && held[i].KeyID != kid {
			continue
		}
		judged = kid != ""
		if payload, err := jws.Verify(&held[i]); err == nil {
			return payload, true
		}
	}
	return nil, judged
}

// refresh asks the provider for its keys, also when the held ones accept
// every token, because a held key may be one that the provider removed. It
// shares the request with the sign-ins that run, and asks nothing within
// keyFetchPause of a fetch that worked. It returns whether strazad holds a
// key then, and why the fetch failed. The end of ctx ends it at once, and
// the request too when refresh started it.
func (k *providerKeys) refresh(ctx context.Context) (held bool, err error) {
	if fetch := k.fetch(ctx); fetch != nil {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-fetch.done:
			err = fetch.err
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.held) > 0, err
}

// fetch returns the running request for the keys, or a new one, which the
// end of ctx ends. It returns nil within keyFetchPause of a fetch that
// worked.
func (k *providerKeys) fetch(ctx context.Context) *keyFetch {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.running != nil {
		return k.running
	}
	if time.Since(k.fetched) < keyFetchPause {
		return nil
	}
	f := &keyFetch{done: make(chan struct{})}
	k.running = f
	go func() {
		keys, err := k.read(ctx)
		k.mu.Lock()
		if err == nil {
			k.held, k.fetched = keys, time.Now()
		}
		k.running = nil
		k.mu.Unlock()
		f.err = err
		close(f.done)
	}()
	return f
}

// read asks the provider for its keys once and returns those that can check
// the signature of an ID token. An answer without one is an error, because a
// provider that signs people in lists at least one. An entry that cannot be
// read is left out, as RFC 7517 section 5 asks. What an error quotes is cut,
// because strazad does not control its length.
func (k *providerKeys) read(ctx context.Context) ([]jose.JSONWebKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.uri, nil)
	if err != nil {
		return nil, fmt.Errorf("authn: reach the identity provider's keys at %.200s: %s", k.uri, cutCause(err))
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("authn: reach the identity provider's keys at %.200s: %s", k.uri, cutCause(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("authn: the identity provider's keys at %.200s answered HTTP %d", k.uri, resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if errors.Is(err, errAnswerTooLong) {
		return nil, fmt.Errorf("authn: the identity provider's keys at %.200s %w", k.uri, err)
	}
	if err != nil {
		return nil, fmt.Errorf("authn: reach the identity provider's keys at %.200s: %s", k.uri, cutCause(err))
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, fmt.Errorf("authn: the identity provider's keys at %.200s are not a JSON key set: %s", k.uri, cutCause(err))
	}
	var keys []jose.JSONWebKey
	for _, entry := range set.Keys {
		var key jose.JSONWebKey
		if err := json.Unmarshal(entry, &key); err == nil && forSignatures(key) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("authn: the identity provider's keys at %.200s hold no key for signatures", k.uri)
	}
	return keys, nil
}

// forSignatures reports whether key is a public key that its marks let check
// a signature under one of signingAlgs. A provider may leave both marks out.
func forSignatures(key jose.JSONWebKey) bool {
	return key.IsPublic() && key.Use != "enc" &&
		(key.Algorithm == "" || slices.Contains(signingAlgs, jose.SignatureAlgorithm(key.Algorithm)))
}

// cutCause is the text of err, at most 500 characters of it. The error of a
// request quotes the address a redirect names, which can be any length.
func cutCause(err error) string { return fmt.Sprintf("%.500s", err.Error()) }
