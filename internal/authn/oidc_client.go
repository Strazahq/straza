package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/strazahq/straza/internal/store"
)

// ErrUnknownIdentity is returned when an IdP-verified identity has no local
// user and JIT provisioning is disabled (the enterprise default: SCIM is
// the source of truth).
var ErrUnknownIdentity = errors.New("authn: identity not provisioned")

// ErrProtectedAccount is returned when an IdP-verified identity resolves to
// the protected local account, which signs in with its own password only.
var ErrProtectedAccount = errors.New("authn: identity resolves to the protected local account")

// DisabledUserError is VerifyLogin's refusal of an IdP-verified identity
// whose local user is not active. User is that row, so the caller can name
// the person in its refusal and its login failure record.
type DisabledUserError struct{ User store.User }

func (e *DisabledUserError) Error() string {
	return fmt.Sprintf("authn: user %s is disabled", e.User.Username)
}

// LinkMismatchError is VerifyLogin's refusal of an IdP-verified identity
// whose preferred_username names a local user that is linked to another
// external identity. User is that row, which is left as it was, so the
// caller can name the person in its refusal and its login failure record.
type LinkMismatchError struct{ User store.User }

func (e *LinkMismatchError) Error() string {
	return fmt.Sprintf("authn: username %q is bound to another identity", e.User.Username)
}

// signInInsertTimeout bounds the insert of a user row that a sign-in
// creates, the bound of the server's audit record inserts.
const signInInsertTimeout = 5 * time.Second

// ExternalVerifier validates ID tokens minted by an external OIDC IdP
// (Keycloak, Okta, Entra, …) and maps their claims onto local users.
//
// Mapping order: external_id == oid when the issuer is an Entra tenant and
// the token carries oid, then external_id == sub, then username ==
// preferred_username. A user matched by username without an external_id
// gets the oid backfilled, or the sub where no oid is read (account
// linking). With JIT enabled a missing user is created with the same value.
// An active user matched by sub while the token carries an oid has its
// external_id rewritten to the oid: the token proves that both name one
// account.
type ExternalVerifier struct {
	verifier *oidc.IDTokenVerifier
	users    store.UserRepo
	jit      bool
	// linkOnOID says the issuer is an Entra tenant, whose oid claim links
	// accounts (entraIssuer).
	linkOnOID bool

	// BootstrapUsername is the one identity provisioned despite JIT being
	// off (the first-admin bootstrap, `oidc.bootstrapAdmin`). The verifier
	// only creates the user. Granting straza-admin is the server's job.
	BootstrapUsername string

	// Relinked, when set, is told each user whose external_id a sign-in
	// rewrote from the token's sub to its oid, after the write.
	Relinked func(ctx context.Context, u store.User)

	// Created, when set, is told each user a sign-in created, a person
	// provisioned just in time or the BootstrapUsername, after the write.
	Created func(ctx context.Context, u store.User)

	// ProtectedUsername names the local break-glass account. No external
	// identity resolves to it: not by its external id, not by the username
	// fallback, which would link it, and not by provisioning. Such a login
	// fails with ErrProtectedAccount and writes nothing. "" means no
	// protected account.
	ProtectedUsername string
}

// NewExternalVerifier runs OIDC discovery against issuerURL and returns a
// verifier for tokens with audience clientID. A non-empty discoveryURL is
// where the discovery document is fetched instead (oidc.discoveryUrl); the
// document must name issuerURL byte for byte, and tokens must carry it
// either way. Discovery failure fails the boot: better a loud start than
// silently unverifiable logins.
func NewExternalVerifier(ctx context.Context, issuerURL, discoveryURL, clientID string, users store.UserRepo, jit bool) (*ExternalVerifier, error) {
	var provider *oidc.Provider
	var err error
	if discoveryURL == "" {
		provider, err = oidc.NewProvider(ctx, issuerURL)
		if err != nil {
			return nil, fmt.Errorf("authn: oidc discovery %s: %w", issuerURL, err)
		}
	} else if provider, err = discoverAt(ctx, issuerURL, discoveryURL); err != nil {
		return nil, err
	}
	verifier := provider.Verifier(&oidc.Config{
		ClientID:             clientID,
		SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256, oidc.EdDSA},
	})
	return &ExternalVerifier{verifier: verifier, users: users, jit: jit, linkOnOID: entraIssuer(issuerURL)}, nil
}

// discoverAt fetches the discovery document at discoveryURL and builds the
// provider from it once the document names issuerURL exactly. go-oidc's
// InsecureIssuerURLContext would skip that comparison, so the document is
// decoded and compared here instead: the provider's issuer, which the
// verifier holds every token's iss to, is then the configured one.
func discoverAt(ctx context.Context, issuerURL, discoveryURL string) (*oidc.Provider, error) {
	const fix = "Point oidc.discoveryUrl at your identity provider's /.well-known/openid-configuration address"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discoveryURL, nil)
	if err != nil {
		return nil, fmt.Errorf("authn: the discovery document address %s, set by oidc.discoveryUrl, is not usable: %w. %s", discoveryURL, err, fix)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("authn: reach the discovery document at %s, set by oidc.discoveryUrl: %w. Check that strazad can reach that address", discoveryURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("authn: the discovery document at %s, set by oidc.discoveryUrl, answered HTTP %d. %s", discoveryURL, resp.StatusCode, fix)
	}
	var doc oidc.ProviderConfig
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("authn: the discovery document at %s, set by oidc.discoveryUrl, is not OpenID Connect discovery JSON: %w. %s", discoveryURL, err, fix)
	}
	if doc.IssuerURL != issuerURL {
		return nil, fmt.Errorf("authn: the discovery document at %s names issuer %q, but oidc.issuer is %q. Set oidc.issuer to the issuer your identity provider puts in its tokens, or point oidc.discoveryUrl at that provider's own discovery document", discoveryURL, doc.IssuerURL, issuerURL)
	}
	if doc.JWKSURL == "" {
		return nil, fmt.Errorf("authn: the discovery document at %s names no jwks_uri, so strazad cannot check token signatures. %s", discoveryURL, fix)
	}
	return doc.NewProvider(ctx), nil
}

type externalClaims struct {
	Username string `json:"preferred_username"`
	Email    string `json:"email"`
	AuthTime any    `json:"auth_time"`
}

// VerifyLogin validates the raw ID token and resolves it to an active local
// user, as VerifyLoginFacts does, without the login facts.
func (v *ExternalVerifier) VerifyLogin(ctx context.Context, rawIDToken string) (store.User, error) {
	u, _, err := v.VerifyLoginFacts(ctx, rawIDToken)
	return u, err
}

// VerifyLoginFacts validates the raw ID token, resolves it to an active
// local user per the mapping rules above, and returns the token's nonce and
// auth_time beside the user. A user who is not active comes back as a
// *DisabledUserError. An auth_time that is not a number refuses the token.
// Every refusal returns the zero user and the zero facts.
func (v *ExternalVerifier) VerifyLoginFacts(ctx context.Context, rawIDToken string) (store.User, LoginFacts, error) {
	idToken, err := v.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return store.User{}, LoginFacts{}, fmt.Errorf("authn: external id token rejected: %w", err)
	}
	var claims externalClaims
	if err := idToken.Claims(&claims); err != nil {
		return store.User{}, LoginFacts{}, fmt.Errorf("authn: parse claims: %w", err)
	}
	facts := LoginFacts{Nonce: idToken.Nonce}
	if facts.AuthTime, err = numericDate(claims.AuthTime); err != nil {
		return store.User{}, LoginFacts{}, fmt.Errorf("authn: external id token rejected: %w", err)
	}

	var oid string
	if v.linkOnOID {
		oid = entraOID(idToken)
	}
	u, err := v.mapUser(ctx, idToken.Subject, oid, claims)
	if err != nil {
		return store.User{}, LoginFacts{}, err
	}
	if u.Status != store.UserActive {
		return store.User{}, LoginFacts{}, &DisabledUserError{User: u}
	}
	return u, facts, nil
}

// protects reports whether username is the protected local account.
func (v *ExternalVerifier) protects(username string) bool {
	return v.ProtectedUsername != "" && username == v.ProtectedUsername
}

func (v *ExternalVerifier) mapUser(ctx context.Context, sub, oid string, claims externalClaims) (store.User, error) {
	// keys are the external ids that find a linked account, in this order,
	// and keys[0] is the one a new link stores.
	keys := []string{sub}
	if oid != "" {
		keys = []string{oid, sub}
	}
	for _, key := range keys {
		u, err := v.users.GetByExternalID(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.User{}, err
		}
		// A protected row that already carries this link is refused as well.
		if v.protects(u.Username) {
			return store.User{}, ErrProtectedAccount
		}
		// An account found by sub while the token carries an oid is
		// relinked to the oid. A disabled account is left as it is, because
		// its sign-in is refused. So is an account whose oid a deleted user
		// still holds, which keeps signing in by sub.
		if key == keys[0] || u.Status != store.UserActive {
			return u, nil
		}
		relinked := u
		relinked.ExternalID = keys[0]
		relinked, err = v.users.Update(ctx, relinked)
		if errors.Is(err, store.ErrConflict) {
			return u, nil
		}
		if err != nil {
			return store.User{}, fmt.Errorf("authn: relink account: %w", err)
		}
		if v.Relinked != nil {
			v.Relinked(ctx, relinked)
		}
		return relinked, nil
	}

	// Fallback matches link the account by backfilling external_id.
	for _, lookup := range []struct {
		key string
		fn  func() (store.User, error)
	}{
		{claims.Username, func() (store.User, error) { return v.users.GetByUsername(ctx, claims.Username) }},
	} {
		if lookup.key == "" {
			continue
		}
		u, err := lookup.fn()
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.User{}, err
		}
		// The row that was found decides, before anything is written to it.
		if v.protects(u.Username) {
			return store.User{}, ErrProtectedAccount
		}
		if u.ExternalID == "" {
			u.ExternalID = keys[0]
			if u, err = v.users.Update(ctx, u); err != nil {
				return store.User{}, fmt.Errorf("authn: link account: %w", err)
			}
		} else if !slices.Contains(keys, u.ExternalID) {
			// Same username, different upstream identity: refuse rather than
			// hijack the existing account.
			return store.User{}, &LinkMismatchError{User: u}
		}
		return u, nil
	}

	bootstrap := v.BootstrapUsername != "" && claims.Username == v.BootstrapUsername
	if !v.jit && !bootstrap {
		return store.User{}, fmt.Errorf("%w: subject %s (JIT provisioning is off)", ErrUnknownIdentity, sub)
	}
	username := claims.Username
	if username == "" {
		username = sub
	}
	if v.protects(username) {
		return store.User{}, ErrProtectedAccount
	}
	// A context error leaves an insert unsure (store.MaybeWritten), and a
	// stored row that Created never hears of gets no record from a later
	// sign-in, which finds the row. So the request cannot cancel the insert,
	// and the bound keeps a store that stops answering from holding it.
	insertCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signInInsertTimeout)
	u, err := v.users.Create(insertCtx, store.User{
		Username: username, Email: claims.Email, ExternalID: keys[0], Origin: store.OriginLocal,
	})
	cancel()
	if err != nil {
		return store.User{}, fmt.Errorf("authn: jit provision: %w", err)
	}
	if v.Created != nil {
		v.Created(ctx, u)
	}
	return u, nil
}
