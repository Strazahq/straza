package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// RefresherOpts configures the OAuth refresh worker.
type RefresherOpts struct {
	Store     store.Store
	Broker    *Broker
	Providers map[string]ProviderConfig // provider name → client registration
	HTTP      *http.Client              // default http.DefaultClient
	Log       *slog.Logger
	Interval  time.Duration // pass cadence, default 60 s
	Window    time.Duration // rotate grants expiring within this, default 10 min
}

// Refresher rotates expiring per-user OAuth grants in the background
// (control plane: DB reads and writes are fine here, and the request path
// keeps serving from the broker cache). All worker state derives from
// credential rows, so a strazad restart resumes refreshing with nothing to
// replay.
type Refresher struct {
	opts RefresherOpts
}

// NewRefresher builds a refresher; Run starts the loop.
func NewRefresher(opts RefresherOpts) *Refresher {
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Interval <= 0 {
		opts.Interval = time.Minute
	}
	if opts.Window <= 0 {
		opts.Window = 10 * time.Minute
	}
	return &Refresher{opts: opts}
}

// Run loops RefreshDue until the context ends. The first pass runs
// immediately so grants that went stale while strazad was down come back
// before their users hit a deny.
func (r *Refresher) Run(ctx context.Context) {
	for {
		if _, err := r.RefreshDue(ctx); err != nil && ctx.Err() == nil {
			r.opts.Log.Warn("oauth refresh pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.opts.Interval):
		}
	}
}

// RefreshDue runs one pass: every user OAuth grant expiring within the
// window (or already expired) that has a refresh token and a configured
// provider is rotated at the provider and re-sealed. Per-grant failures are
// logged and skipped: a provider outage must not wedge the pass, and a
// stale grant keeps failing closed at resolution until a later pass wins.
// A pass first loads the broker's cache when a change that was stored could
// not be loaded, because a grant renewed by an earlier pass is no longer due
// and nothing else would load it. When ctx ends, the renewal under way is
// finished as outlive describes, no further one starts, and the pass answers
// ctx's error.
func (r *Refresher) RefreshDue(ctx context.Context) (int, error) {
	if err := r.opts.Broker.catchUp(ctx); err != nil {
		return 0, err
	}
	apps, err := r.opts.Store.Apps().List(ctx)
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().Add(r.opts.Window)
	refreshed := 0
	for _, app := range apps {
		creds, err := r.opts.Store.Credentials().ListByApp(ctx, app.ID)
		if err != nil {
			return refreshed, err
		}
		for _, c := range creds {
			if c.Scope != store.CredScopeUser || c.Kind != store.CredOAuth {
				continue
			}
			if err := ctx.Err(); err != nil {
				return refreshed, err
			}
			if r.refreshOne(ctx, app, c, cutoff) {
				refreshed++
			}
		}
	}
	return refreshed, nil
}

func (r *Refresher) refreshOne(ctx context.Context, app store.App, c store.Credential, cutoff time.Time) bool {
	var meta GrantMeta
	if err := json.Unmarshal([]byte(c.OAuthMeta), &meta); err != nil {
		return false // unreadable meta: resolution already fails closed on it
	}
	if meta.ExpiresAt == nil || meta.ExpiresAt.After(cutoff) {
		return false // non-expiring or not due yet
	}
	plain, err := r.opts.Broker.provider.Open(c.EncPayload)
	if err != nil {
		r.opts.Log.Warn("oauth grant undecryptable, cannot refresh",
			"app", app.Name, "credential", c.ID, "err", err)
		return false
	}
	var grant Grant
	if err := json.Unmarshal(plain, &grant); err != nil || grant.RefreshToken == "" {
		return false // no refresh handle: token dies at its natural expiry
	}
	p, ok := r.opts.Providers[meta.Provider]
	if !ok {
		r.opts.Log.Warn("oauth grant references an unconfigured provider",
			"app", app.Name, "provider", meta.Provider)
		return false
	}
	// Once it is asked, the provider may have taken the old refresh token,
	// and only its answer holds the next one.
	ctx, cancel := outlive(ctx, renewTimeout)
	defer cancel()
	next, expiry, err := RefreshGrant(ctx, r.opts.HTTP, p, grant.RefreshToken)
	if err != nil {
		r.opts.Log.Warn("oauth refresh failed; grant stays stale (denies until reconnect or retry)",
			"app", app.Name, "provider", meta.Provider, "err", err)
		return false
	}
	meta.ExpiresAt = expiry
	switch err := r.opts.Broker.renewGrant(ctx, c, next, meta); {
	case errors.Is(err, errRowRemoved):
		r.opts.Log.Info("A sign-in was removed while Straza renewed it, so the renewed one was not stored.",
			"app", app.Name, "credential", c.ID)
		return false
	case errors.Is(err, errRowReplaced):
		return false
	case errors.Is(err, ErrNotLoaded):
		r.opts.Log.Warn("oauth refresh stored, but not loaded into memory. The next pass loads it", "app", app.Name, "err", err)
	case err != nil:
		r.opts.Log.Warn("oauth refresh could not persist", "app", app.Name, "err", err)
		return false
	}
	return true
}

// errRowRemoved and errRowReplaced end a renewal whose row someone removed,
// or stored another value in, since the worker read it.
var (
	errRowRemoved  = errors.New("secrets: the credential was removed while it was renewed")
	errRowReplaced = errors.New("secrets: another value was stored while the credential was renewed")
)

// renewTimeout bounds what is left of a renewal once its pass has ended, the
// provider's call, the writes and the load together. A stop of strazad waits
// for it, and the lease of a pass outlasts it. It also bounds the writes of
// one renewal together while the pass runs. renewPause is the wait after a
// write that failed, and it doubles with each failure.
const (
	renewTimeout = 10 * time.Second
	renewPause   = 200 * time.Millisecond
)

// outlive answers a context with parent's values that ends grace after
// parent has ended, or when the returned function is called.
func outlive(parent context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() {
		select {
		case <-ctx.Done():
		case <-time.After(grace):
			cancel()
		}
	})
	return ctx, func() { stop(); cancel() }
}

// renewGrant stores g with meta over the row c that g was renewed from, then
// refreshes the cache. It writes only while the row holds the value that was
// renewed, so it never brings a removed row back and never overwrites a
// newer sign-in or another replica's renewal: those answer errRowRemoved and
// errRowReplaced, and g is dropped. A row whose value is the same and whose
// meta moved, as the agents opt-in moves it, keeps its new meta and takes
// g's expiry, because a provider may accept a refresh token only once and
// the row would be left with a used one. For the same reason it tries again
// after a statement that failed. After rowTries writes it answers
// errRowMoving, or the last failure. ctx is the renewal's own, from outlive,
// and bounds the load too, so a stop does not wait for a load that hangs.
func (b *Broker) renewGrant(ctx context.Context, c store.Credential, g Grant, meta GrantMeta) error {
	plain, err := json.Marshal(g) // #nosec G117 -- serialized only to be sealed below
	if err != nil {
		return err
	}
	sealed, err := b.provider.Seal(plain)
	if err != nil {
		return err
	}
	renewal := ctx
	ctx, cancel := context.WithTimeout(renewal, renewTimeout)
	defer cancel()
	expiry, pause := meta.ExpiresAt, renewPause
	was := c
	var failed error
	for range rowTries {
		if failed != nil {
			select {
			case <-ctx.Done():
			case <-time.After(pause):
			}
			pause *= 2
		}
		metaJSON, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		next := was
		next.EncPayload, next.OAuthMeta = sealed, string(metaJSON)
		_, failed = b.store.Credentials().Update(ctx, was, next)
		if failed == nil {
			return b.reloadWithin(renewal, c)
		}
		if !errors.Is(failed, store.ErrNotFound) {
			continue
		}
		var row store.Credential
		row, failed = b.store.Credentials().GetByID(ctx, c.ID)
		switch {
		case errors.Is(failed, store.ErrNotFound):
			return errRowRemoved
		case failed != nil:
			continue
		case row.Kind == c.Kind && bytes.Equal(row.EncPayload, sealed):
			// An earlier write landed and only its answer was lost.
			return b.reloadWithin(renewal, c)
		case row.Kind != c.Kind || !bytes.Equal(row.EncPayload, c.EncPayload):
			return errRowReplaced
		}
		was, meta = row, GrantMeta{}
		if err := json.Unmarshal([]byte(row.OAuthMeta), &meta); err != nil {
			return fmt.Errorf("secrets: read row meta: %w", err)
		}
		meta.ExpiresAt = expiry
	}
	if failed == nil {
		return errRowMoving
	}
	// One of the writes may have landed with its answer lost, and the row is
	// then not due again, so the next pass loads the cache first.
	b.mu.Lock()
	b.behind = true
	b.mu.Unlock()
	return failed
}
