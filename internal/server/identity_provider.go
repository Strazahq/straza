package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// The log lines about the identity provider that oidc.issuer names. Each
// takes the issuer, and every line but providerBackMsg then takes the cause.
const (
	providerAwayMsg = "strazad cannot reach the identity provider %s (%v), so nobody can sign in through it yet. " +
		"strazad keeps running and tries again by itself. Enrolled machines and agents with a key keep working, and so does the emergency sign-in."
	providerConfigMsg = "The identity provider at %s answers with a configuration strazad cannot use: %v. " +
		"Nobody can sign in through it until that is fixed."
	providerBackMsg = "The identity provider at %s answers, so people can sign in through it."
	providerKeysMsg = "strazad could not read the signing keys of the identity provider %s again (%v). " +
		"Sign-ins go on with the keys it has, and a key removed at the provider stays valid until a read works."
)

// The wait before the first try of runIdentityProvider, the longest wait
// between two tries, and the least time between two log lines of one kind.
const (
	providerRetryFirst = 5 * time.Second
	providerRetryMax   = time.Minute
	providerLogEvery   = 10 * time.Minute
)

// providerKeysEvery is the wait of rereadProviderKeys before each read.
const providerKeysEvery = 10 * time.Minute

// buildIdentityProvider wires the verifier of the external identity
// provider and asks the provider for its discovery document once. A provider
// that is not there does not stop the start, because sessions, agents with a
// key and the emergency sign-in need none: runIdentityProvider goes on
// asking. A document that does not fit the settings does stop it.
func (a *App) buildIdentityProvider(ctx context.Context, cfg config.Config, log *slog.Logger, st store.Store) error {
	external := authn.NewExternalVerifier(cfg.OIDC.Issuer, cfg.OIDC.DiscoveryURL, cfg.OIDC.ClientID, st.Users(), cfg.OIDC.JITProvision)
	external.BootstrapUsername, external.ProtectedUsername = cfg.OIDC.BootstrapAdmin, BreakGlassUsername
	external.Relinked = a.signInRelinked
	external.Created = a.signInCreated
	if err := external.Discover(ctx); err != nil {
		// A stop of strazad ends the request too, and says nothing of the
		// provider.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.As(err, new(*authn.ProviderConfigError)) {
			return err
		}
		log.Warn(fmt.Sprintf(providerAwayMsg, cfg.OIDC.Issuer, err))
	}
	a.external = external
	log.Info("external OIDC configured", "issuer", cfg.OIDC.Issuer, "discoveryUrl", cfg.OIDC.DiscoveryURL,
		"jit", cfg.OIDC.JITProvision, "bootstrapAdmin", cfg.OIDC.BootstrapAdmin != "")
	return nil
}

// runIdentityProvider asks an identity provider that was not there at the
// start for its discovery document until that works. From then on it reads
// the provider's signing keys again and again.
func (a *App) runIdentityProvider(ctx context.Context) {
	if !a.external.Ready() {
		reachProvider(ctx, a.log, a.cfg.OIDC.Issuer, a.external.Discover)
	}
	rereadProviderKeys(ctx, a.log, a.cfg.OIDC.Issuer, a.external.RefreshKeys)
}

// reachProvider calls discover until it works or ctx ends, first after
// providerRetryFirst and then at doubled waits up to providerRetryMax. A
// wrong configuration is tried again too, because it is corrected at the
// provider as often as here. Each kind of failure is logged at most once in
// providerLogEvery, with the newest cause.
func reachProvider(ctx context.Context, log *slog.Logger, issuer string, discover func(context.Context) error) {
	// The start has just logged that the provider is not there.
	away, misfit := time.Now(), time.Time{}
	for wait := providerRetryFirst; ; wait = min(2*wait, providerRetryMax) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		err := discover(ctx)
		now := time.Now()
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			log.Info(fmt.Sprintf(providerBackMsg, issuer))
			return
		case errors.As(err, new(*authn.ProviderConfigError)):
			if now.Sub(misfit) >= providerLogEvery {
				misfit = now
				log.Error(fmt.Sprintf(providerConfigMsg, issuer, err))
			}
		case now.Sub(away) >= providerLogEvery:
			away = now
			log.Warn(fmt.Sprintf(providerAwayMsg, issuer, err))
		}
	}
}

// rereadProviderKeys calls read every providerKeysEvery until ctx ends. The
// sign-ins alone would not do: they read the keys only for a token that no
// held key accepts, and a provider publishes its next key long before it
// uses it, so a key that was removed at the provider would stay valid for
// months. read returns whether strazad holds a key, and why it could not
// read them again. The wait starts at the end of a read, so two lines about
// a failure are at least providerKeysEvery apart. While strazad holds no key
// nobody can sign in, and the line is the one that says so.
func rereadProviderKeys(ctx context.Context, log *slog.Logger, issuer string, read func(context.Context) (held bool, err error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(providerKeysEvery):
		}
		held, err := read(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && held:
			log.Warn(fmt.Sprintf(providerKeysMsg, issuer, err))
		case err != nil:
			log.Warn(fmt.Sprintf(providerAwayMsg, issuer, err))
		}
	}
}
