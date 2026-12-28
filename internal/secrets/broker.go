package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// ErrNotLoaded marks a change of a stored credential that landed in the
// store although the reload of the cache after it failed. A write that
// answers the row answers the stored one beside it. What the change touched
// answers no secret until a later reload succeeds, so the caller arranges
// one and does not make the change again.
var ErrNotLoaded = errors.New("secrets: the change was stored, but the credentials could not be loaded into memory")

// rowTries bounds the writes of a change that finds, at each write, that
// someone else changed the row since it was read.
const rowTries = 5

// errRowMoving ends a change after rowTries writes that each found the row
// changed. Nothing of it was stored.
var errRowMoving = fmt.Errorf("secrets: the credential changed before each of %d writes, so nothing was stored", rowTries)

// Broker resolves the server's own static secret, role-bound static secrets
// and each user's own rows, OAuth grants and pasted tokens, for the gateway
// and manager (manager.SecretSource), and each server's listing credential
// for the object lists. It caches credential rows (ciphertext) in memory.
// Refresh runs on the control plane (boot, secret set, connect) so
// ForRole/ForUser/AppSecret never read the database on a request path.
// Decryption happens per resolution, keeping plaintext lifetimes short.
type Broker struct {
	store    store.Store
	provider Provider

	// reload holds one Refresh at a time over its read and its swap, so a
	// reload that read older rows cannot install them after a newer one.
	reload sync.Mutex

	mu      sync.RWMutex
	byApp   map[string][]cached               // app id → role rows (sorted by role name)
	appRow  map[string]cached                 // app id → the app-scoped row (the server's own secret)
	listing map[string]cached                 // app id → the listing credential, answered by ListingSecret alone
	grants  map[string]map[string]cachedGrant // app id → user id → the user's own row
	behind  bool                              // the store may hold a write that no load has read since
}

type cached struct {
	id       string
	kind     string // what the row was stored for: store.CredStatic or store.CredServiceToken
	roleName string
	payload  []byte // ciphertext
}

type cachedGrant struct {
	id          string
	kind        string     // store.CredOAuth (Grant JSON payload) or store.CredToken (raw value)
	payload     []byte     // ciphertext
	expiresAt   *time.Time // nil = non-expiring
	allowAgents bool
}

// NewBroker builds a broker; call Refresh before serving.
func NewBroker(st store.Store, provider Provider) *Broker {
	return &Broker{store: st, provider: provider,
		byApp: map[string][]cached{}, appRow: map[string]cached{}, listing: map[string]cached{},
		grants: map[string]map[string]cachedGrant{}}
}

// reloadTimeout bounds the reload after a write, which runs on after the
// request that made the write has ended.
const reloadTimeout = 30 * time.Second

// Refresh reloads every app's credential rows into memory (control plane).
// Reloads run one at a time, so the state installed last is the one read
// last.
func (b *Broker) Refresh(ctx context.Context) error {
	b.reload.Lock()
	defer b.reload.Unlock()
	return b.load(ctx)
}

// reloadAfterWrite reloads the cache after a write of the row of scope and
// owner on appID has landed in the store. The write stands whatever
// happens to the request, so the reload runs on after the request ends,
// bounded by reloadTimeout. When the reload fails, it answers ErrNotLoaded
// and what the write touched answers no secret before another reload can
// start, and its calls are refused until a later reload succeeds, never
// with the value the write replaced or removed. A person's row stays
// present with no secret, and the server's, roles' and listing rows the
// write touched leave the cache. The rest of the server's rows are still
// answered.
func (b *Broker) reloadAfterWrite(ctx context.Context, appID, scope, owner string) error {
	return b.reloadRows(ctx, store.Credential{AppID: appID, Scope: scope, OwnerID: owner})
}

// reloadRows is reloadAfterWrite for one write that touched several rows:
// one reload for all of them.
func (b *Broker) reloadRows(ctx context.Context, rows ...store.Credential) error {
	return b.reloadWithin(context.WithoutCancel(ctx), rows...)
}

// reloadWithin is reloadRows for a writer whose ctx says how long the reload
// may run on.
func (b *Broker) reloadWithin(ctx context.Context, rows ...store.Credential) error {
	b.reload.Lock()
	defer b.reload.Unlock()
	ctx, cancel := context.WithTimeout(ctx, reloadTimeout)
	defer cancel()
	err := b.load(ctx)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrNotLoaded, err)
		b.mu.Lock()
		b.behind = true
		for _, row := range rows {
			b.forget(row.AppID, row.Scope, row.OwnerID)
		}
		b.mu.Unlock()
	}
	return err
}

// forget takes what a write of the row of scope and owner on appID touched
// out of the cache, as reloadAfterWrite describes. The caller holds mu.
func (b *Broker) forget(appID, scope, owner string) {
	switch scope {
	case store.CredScopeUser:
		// The person's row stays present and unusable, with no payload
		// and no agents opt-in, so a caller refuses rather than falling
		// back to another row while the store may hold this one.
		if b.grants[appID] == nil {
			b.grants[appID] = map[string]cachedGrant{}
		}
		g := b.grants[appID][owner]
		g.payload, g.allowAgents = nil, false
		b.grants[appID][owner] = g
	case store.CredScopeListing:
		delete(b.listing, appID)
	default:
		// The server's row or a role's row. Both go, because a role
		// whose row is forgotten would fall back to the server's row.
		delete(b.appRow, appID)
		delete(b.byApp, appID)
	}
}

// load reads every app's credential rows and installs them. The caller
// holds reload.
func (b *Broker) load(ctx context.Context) error {
	roles, err := b.store.Roles().List(ctx)
	if err != nil {
		return fmt.Errorf("secrets: refresh roles: %w", err)
	}
	roleName := make(map[string]string, len(roles))
	for _, r := range roles {
		roleName[r.ID] = r.Name
	}

	apps, err := b.store.Apps().List(ctx)
	if err != nil {
		return fmt.Errorf("secrets: refresh apps: %w", err)
	}
	next := map[string][]cached{}
	nextApp := map[string]cached{}
	nextListing := map[string]cached{}
	nextGrants := map[string]map[string]cachedGrant{}
	for _, app := range apps {
		creds, err := b.store.Credentials().ListByApp(ctx, app.ID)
		if err != nil {
			return fmt.Errorf("secrets: refresh credentials for %s: %w", app.Name, err)
		}
		var cs []cached
		for _, c := range creds {
			switch {
			case c.Scope == store.CredScopeApp && isSharedKind(c.Kind):
				nextApp[app.ID] = cached{id: c.ID, kind: c.Kind, payload: c.EncPayload}
			case c.Scope == store.CredScopeListing && c.Kind == store.CredStatic:
				nextListing[app.ID] = cached{id: c.ID, kind: c.Kind, payload: c.EncPayload}
			case c.Scope == store.CredScopeRole && isSharedKind(c.Kind):
				name, ok := roleName[c.OwnerID]
				if !ok {
					continue // orphaned owner; unreachable is safer than guessing
				}
				cs = append(cs, cached{id: c.ID, kind: c.Kind, roleName: name, payload: c.EncPayload})
			case c.Scope == store.CredScopeUser && isUserKind(c.Kind):
				var meta GrantMeta
				if err := json.Unmarshal([]byte(c.OAuthMeta), &meta); err != nil {
					continue // unreadable meta: treat as absent, deny later (fail closed)
				}
				if nextGrants[app.ID] == nil {
					nextGrants[app.ID] = map[string]cachedGrant{}
				}
				nextGrants[app.ID][c.OwnerID] = cachedGrant{
					id: c.ID, kind: c.Kind, payload: c.EncPayload,
					expiresAt: meta.ExpiresAt, allowAgents: meta.AllowAgents,
				}
			}
		}
		// Deterministic resolution order (documented: lexicographically
		// smallest role name wins ties).
		sort.Slice(cs, func(i, j int) bool { return cs[i].roleName < cs[j].roleName })
		if len(cs) > 0 {
			next[app.ID] = cs
		}
	}

	b.mu.Lock()
	b.byApp = next
	b.appRow = nextApp
	b.listing = nextListing
	b.grants = nextGrants
	b.behind = false
	b.mu.Unlock()
	return nil
}

// catchUp reloads the cache when the reload after a write failed, or a write
// failed that may have landed, and no reload succeeded since.
func (b *Broker) catchUp(ctx context.Context) error {
	b.mu.RLock()
	behind := b.behind
	b.mu.RUnlock()
	if !behind {
		return nil
	}
	return b.Refresh(ctx)
}

// AppSecret returns the app-level credential used for inventory and health:
// the server's own (app-scoped) secret when one is stored, else the first
// role row in role-name order, else nil. Its callers send the secret as it
// is, so it answers nil when the picked row was stored for service_token,
// which only ever gets or signs the server's own token. In-memory only
// (request-path safe).
func (b *Broker) AppSecret(appID string) *manager.Secret {
	b.mu.RLock()
	app, hasApp := b.appRow[appID]
	cs := b.byApp[appID]
	b.mu.RUnlock()
	row := app
	if !hasApp {
		if len(cs) == 0 {
			return nil
		}
		row = cs[0]
	}
	if row.kind != store.CredStatic {
		return nil
	}
	return b.decrypt(row)
}

// ForRole resolves the credential of a call that role let through, on a
// server whose credential kind is kind: the row of role when it has one,
// else the server's own row. Another role's row is never answered, even one
// the caller holds, because that role did not admit the call. An empty role
// takes the server's own row. When the picked row was stored for another
// kind it answers nil and the row's scope, store.CredScopeRole or
// store.CredScopeApp, and a role's row of another kind does not fall
// through to the server's row. No row, or a row that cannot be opened,
// answers nil and "". In-memory only.
func (b *Broker) ForRole(appID, role, kind string) (*manager.Secret, string) {
	b.mu.RLock()
	cs := b.byApp[appID]
	app, hasApp := b.appRow[appID]
	b.mu.RUnlock()
	row, scope, found := app, store.CredScopeApp, hasApp
	for _, c := range cs {
		if c.roleName == role {
			row, scope, found = c, store.CredScopeRole, true
			break
		}
	}
	if !found {
		return nil, ""
	}
	if row.kind != kind {
		return nil, scope
	}
	return b.decrypt(row), ""
}

func (b *Broker) decrypt(c cached) *manager.Secret {
	plain, err := b.provider.Open(c.payload)
	if err != nil {
		// Fail closed: an undecryptable credential resolves to nothing; the
		// caller denies rather than calling upstream uncredentialed.
		return nil
	}
	return &manager.Secret{ID: c.id, Value: string(plain)}
}

// Set seals and writes a secret of an app (control plane) as a row of
// kind, store.CredStatic or store.CredServiceToken, then refreshes the
// cache. An empty roleID stores the server's own secret (one app-scoped row
// owned by the app); a role id stores that role's override. The row of that
// scope and owner is replaced in place, whatever kind it held. Any other
// kind is refused and nothing is written.
func (b *Broker) Set(ctx context.Context, appID, roleID, kind, value string) (store.Credential, error) {
	if !isSharedKind(kind) {
		return store.Credential{}, fmt.Errorf("secrets: a server's or a role's secret is stored as %s or %s, not %q",
			store.CredStatic, store.CredServiceToken, kind)
	}
	scope, owner := staticScope(appID, roleID)
	return b.put(ctx, store.Credential{AppID: appID, Scope: scope, OwnerID: owner, Kind: kind}, []byte(value))
}

// put seals plain into c, writes c as the one row of its owner in one
// statement, then refreshes the cache.
func (b *Broker) put(ctx context.Context, c store.Credential, plain []byte) (store.Credential, error) {
	sealed, err := b.provider.Seal(plain)
	if err != nil {
		return store.Credential{}, err
	}
	c.EncPayload = sealed
	row, err := b.store.Credentials().Put(ctx, c)
	if err != nil {
		return store.Credential{}, err
	}
	return row, b.reloadAfterWrite(ctx, c.AppID, c.Scope, c.OwnerID)
}

// staticScope maps the optional role id of a static secret onto the row's
// scope and owner: the app itself when roleID is empty, else the role.
func staticScope(appID, roleID string) (scope, owner string) {
	if roleID == "" {
		return store.CredScopeApp, appID
	}
	return store.CredScopeRole, roleID
}

// isSharedKind reports whether a credential kind is that of a server's or
// a role's row: a static secret, sent as it is, or a service_token secret,
// which gets or signs the server's own token.
func isSharedKind(kind string) bool {
	return kind == store.CredStatic || kind == store.CredServiceToken
}

// isUserKind reports whether a credential kind is a user's own row: an
// OAuth grant or a pasted token.
func isUserKind(kind string) bool {
	return kind == store.CredOAuth || kind == store.CredToken
}

// ForUser resolves one user's own row for an app: the OAuth access token or
// the pasted token, with Present set whenever a row exists. The secret is
// nil when the user has no row, the row expired by its stored date, or the
// payload cannot be opened, and the caller denies in every nil case (fail
// closed). An expired OAuth grant comes back once the refresh worker
// rotates it. In-memory only (request-path safe).
func (b *Broker) ForUser(appID, userID string) manager.UserCredential {
	b.mu.RLock()
	g, ok := b.grants[appID][userID]
	b.mu.RUnlock()
	if !ok {
		return manager.UserCredential{}
	}
	out := manager.UserCredential{Present: true, ExpiresAt: g.expiresAt, AllowAgents: g.allowAgents}
	if g.expiresAt != nil && !time.Now().Before(*g.expiresAt) {
		return out
	}
	plain, err := b.provider.Open(g.payload)
	if err != nil {
		return out
	}
	value := string(plain)
	if g.kind == store.CredOAuth {
		var grant Grant
		if err := json.Unmarshal(plain, &grant); err != nil || grant.AccessToken == "" {
			return out
		}
		value = grant.AccessToken
	}
	out.Secret = &manager.Secret{ID: g.id, Value: value}
	return out
}

// SetToken seals and upserts one user's pasted token for an app (control
// plane: the connect token lane), then refreshes the cache. The meta
// carries the expiry the user typed, who set the row and the agents opt-in.
// It answers store.ErrOwnerNotActive, and stores nothing, when the user's
// account is not active.
func (b *Broker) SetToken(ctx context.Context, appID, userID, value string, meta GrantMeta) (store.Credential, error) {
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return store.Credential{}, err
	}
	return b.put(ctx, userRow(appID, userID, store.CredToken, metaJSON), []byte(value))
}

// SetAllowAgents records the owner's opt-in on their own row for an app,
// whichever user kind it is, then refreshes the cache. It answers
// store.ErrNotFound when the user has no row on the app. A row that changed
// between the read and the write, as when it is renewed or stored again at
// the same moment, is read again, rowTries times at most, so the opt-in
// lands beside the newest value and never puts an older one back.
func (b *Broker) SetAllowAgents(ctx context.Context, appID, userID string, allow bool) (store.Credential, error) {
	for range rowTries {
		c, err := b.heldRow(ctx, appID, userID)
		if err != nil {
			return store.Credential{}, err
		}
		var meta GrantMeta
		if c.OAuthMeta != "" {
			if err := json.Unmarshal([]byte(c.OAuthMeta), &meta); err != nil {
				return store.Credential{}, fmt.Errorf("secrets: read row meta: %w", err)
			}
		}
		meta.AllowAgents = allow
		metaJSON, err := json.Marshal(meta)
		if err != nil {
			return store.Credential{}, err
		}
		next := c
		next.OAuthMeta = string(metaJSON)
		row, err := b.store.Credentials().Update(ctx, c, next)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Credential{}, err
		}
		return row, b.reloadAfterWrite(ctx, appID, store.CredScopeUser, userID)
	}
	return store.Credential{}, errRowMoving
}

// heldRow reads one user's own row on an app from the store, or answers
// store.ErrNotFound when the user holds none.
func (b *Broker) heldRow(ctx context.Context, appID, userID string) (store.Credential, error) {
	rows, err := b.store.Credentials().ListByApp(ctx, appID)
	if err != nil {
		return store.Credential{}, err
	}
	for _, c := range rows {
		if c.Scope == store.CredScopeUser && c.OwnerID == userID && isUserKind(c.Kind) {
			return c, nil
		}
	}
	return store.Credential{}, store.ErrNotFound
}

// UserRow describes one user's own row on an app without its value: the
// row id, its kind, the meta, a fingerprint of a pasted token (empty on an
// OAuth grant) and when it was last set.
type UserRow struct {
	ID          string
	Kind        string
	Meta        GrantMeta
	Fingerprint string
	SetAt       time.Time
}

// UserRowFor lists one user's own row on an app (control plane), or ok
// false when none exists. A payload that cannot be opened lists with an
// empty fingerprint rather than hiding the row.
func (b *Broker) UserRowFor(ctx context.Context, appID, userID string) (UserRow, bool, error) {
	rows, err := b.store.Credentials().ListByApp(ctx, appID)
	if err != nil {
		return UserRow{}, false, err
	}
	for _, c := range rows {
		if c.Scope != store.CredScopeUser || c.OwnerID != userID || !isUserKind(c.Kind) {
			continue
		}
		out := UserRow{ID: c.ID, Kind: c.Kind, SetAt: c.CreatedAt}
		if c.RotatedAt != nil {
			out.SetAt = *c.RotatedAt
		}
		if c.OAuthMeta != "" {
			_ = json.Unmarshal([]byte(c.OAuthMeta), &out.Meta)
		}
		if c.Kind == store.CredToken {
			if plain, err := b.provider.Open(c.EncPayload); err == nil {
				out.Fingerprint = Fingerprint(string(plain))
			}
		}
		return out, true, nil
	}
	return UserRow{}, false, nil
}

// SetGrant seals and upserts one user's OAuth grant for an app (control
// plane: connect callback), then refreshes the cache. It answers
// store.ErrOwnerNotActive, and stores nothing, when the user's account is
// not active. The refresh worker stores a renewed grant with renewGrant.
func (b *Broker) SetGrant(ctx context.Context, appID, userID string, g Grant, meta GrantMeta) (store.Credential, error) {
	plain, err := json.Marshal(g) // #nosec G117 -- serialized only to be sealed by put below
	if err != nil {
		return store.Credential{}, err
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return store.Credential{}, err
	}
	return b.put(ctx, userRow(appID, userID, store.CredOAuth, metaJSON), plain)
}

// userRow is one user's own row on an app, of kind with metaJSON. A user
// holds one row per app whatever its kind, so put replaces a row of the
// other kind (the app's manifest changed kind) in place.
func userRow(appID, userID, kind string, metaJSON []byte) store.Credential {
	return store.Credential{AppID: appID, Scope: store.CredScopeUser, OwnerID: userID, Kind: kind, OAuthMeta: string(metaJSON)}
}

// DeleteGrant removes one user's own row for an app (disconnect), OAuth
// grant or pasted token, then refreshes the cache. Deleting an absent row
// is a no-op. A delete that failed may have landed with its answer lost, so
// the cache is refreshed then too.
func (b *Broker) DeleteGrant(ctx context.Context, appID, userID string) error {
	existing, err := b.store.Credentials().ListByApp(ctx, appID)
	if err != nil {
		return err
	}
	for _, c := range existing {
		if c.Scope == store.CredScopeUser && c.OwnerID == userID && isUserKind(c.Kind) {
			err := b.store.Credentials().Delete(ctx, c.ID)
			loaded := b.reloadAfterWrite(ctx, appID, store.CredScopeUser, userID)
			if err != nil {
				return err
			}
			return loaded
		}
	}
	return nil
}

// DeleteUserRows removes every own row of one user, on every app, in one
// statement, then refreshes the cache once. It answers the removed rows,
// also with ErrNotLoaded, and refreshes nothing when the user held none. On
// any other error the delete may have landed with its answer lost, so the
// user's rows answer no secret until the next reload reads what the store
// holds.
func (b *Broker) DeleteUserRows(ctx context.Context, userID string) ([]store.Credential, error) {
	rows, err := b.store.Credentials().DeleteByOwner(ctx, store.CredScopeUser, userID)
	if err != nil {
		b.forgetUser(userID)
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows, b.reloadRows(ctx, rows...)
}

// forgetUser takes every cached row of one user out of the answers and marks
// the cache behind. It waits for a reload under way, which may have read the
// rows ahead of the write that failed.
func (b *Broker) forgetUser(userID string) {
	b.reload.Lock()
	defer b.reload.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.behind = true
	for appID, users := range b.grants {
		if _, held := users[userID]; held {
			b.forget(appID, store.CredScopeUser, userID)
		}
	}
}
