package authn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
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

// AmbiguousNameError is VerifyLogin's refusal of an IdP-verified identity
// whose preferred_username several local users have in different upper and
// lower case and none has exactly. Username is the name the identity
// provider sent.
type AmbiguousNameError struct{ Username string }

func (e *AmbiguousNameError) Error() string {
	return fmt.Sprintf("authn: several users have the username %q in another case", e.Username)
}

// signInInsertTimeout bounds the insert of a user row that a sign-in
// creates, the bound of the server's audit record inserts.
const signInInsertTimeout = 5 * time.Second

// ExternalVerifier validates ID tokens minted by an external OIDC IdP
// (Keycloak, Okta, Entra, …) and maps their claims onto local users.
//
// Mapping order: external_id == oid when the issuer is an Entra tenant and
// the token carries oid, then external_id == sub, then username ==
// preferred_username, exactly or else in any upper and lower case. A user
// matched by username without an external_id
// gets the oid backfilled, or the sub where no oid is read (account
// linking). With JIT enabled a missing user is created with the same value.
// An active user matched by sub while the token carries an oid has its
// external_id rewritten to the oid: the token proves that both name one
// account.
type ExternalVerifier struct {
	issuerURL, discoveryURL string
	config                  *oidc.Config
	client                  *http.Client // for every request to the provider
	// keys is the provider's key set, nil until a Discover has worked, and
	// unread the newest reason why none has.
	keys   atomic.Pointer[providerKeys]
	unread atomic.Pointer[ProviderUnavailableError]
	users  store.UserRepo
	jit    bool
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

// NewExternalVerifier returns a verifier for tokens with issuer issuerURL and
// audience clientID. A non-empty discoveryURL is where the discovery document
// is fetched instead of the issuer's own address (oidc.discoveryUrl). The
// document must name issuerURL byte for byte, and tokens must carry it
// either way. The verifier takes no sign-in before a Discover has worked,
// and NewExternalVerifier itself does not use the network.
func NewExternalVerifier(issuerURL, discoveryURL, clientID string, users store.UserRepo, jit bool) *ExternalVerifier {
	config := &oidc.Config{ClientID: clientID}
	for _, alg := range signingAlgs {
		config.SupportedSigningAlgs = append(config.SupportedSigningAlgs, string(alg))
	}
	v := &ExternalVerifier{
		issuerURL: issuerURL, discoveryURL: discoveryURL, config: config, client: newProviderClient(),
		users: users, jit: jit, linkOnOID: entraIssuer(issuerURL),
	}
	v.unread.Store(&ProviderUnavailableError{errors.New("authn: strazad has not read the identity provider's discovery document yet")})
	return v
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
// A token that cannot be judged because the provider is not there comes back
// as a *ProviderUnavailableError. Every error returns the zero user and the
// zero facts.
func (v *ExternalVerifier) VerifyLoginFacts(ctx context.Context, rawIDToken string) (store.User, LoginFacts, error) {
	idToken, err := v.verifyToken(ctx, rawIDToken)
	if errors.As(err, new(*ProviderUnavailableError)) {
		return store.User{}, LoginFacts{}, err
	}
	if err != nil {
		return store.User{}, LoginFacts{}, fmt.Errorf("authn: external id token rejected: %w", err)
	}
	var claims externalClaims
	if err := idToken.Claims(&claims); err != nil {
		return store.User{}, LoginFacts{}, fmt.Errorf("authn: parse claims: %w", err)
	}
	facts := LoginFacts{Nonce: idToken.Nonce, Username: claims.Username}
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

// protects reports whether username is the protected local account, in any
// upper and lower case.
func (v *ExternalVerifier) protects(username string) bool {
	return v.ProtectedUsername != "" && strings.EqualFold(username, v.ProtectedUsername)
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
		{claims.Username, func() (store.User, error) { return v.users.GetByUsernameAnyCase(ctx, claims.Username) }},
	} {
		if lookup.key == "" {
			continue
		}
		u, err := lookup.fn()
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if errors.Is(err, store.ErrConflict) {
			return store.User{}, &AmbiguousNameError{Username: claims.Username}
		}
		if err != nil {
			return store.User{}, err
		}
		// The row that was found decides, before anything is written to it.
		if v.protects(u.Username) {
			return store.User{}, ErrProtectedAccount
		}
		// An agent or a service signs in under its exact name alone, so a
		// person whose name differs from it in case never becomes it.
		if u.IsNHI() && u.Username != claims.Username {
			return store.User{}, fmt.Errorf("%w: the username %q belongs to an agent or a service in another case", ErrUnknownIdentity, claims.Username)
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
