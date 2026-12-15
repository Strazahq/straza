package secrets

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// kindRig is one store and broker with the roles dev and ops, and a fresh
// server for each case.
type kindRig struct {
	st       store.Store
	broker   *Broker
	dev, ops store.Role
	n        int
}

func newKindRig(t *testing.T) *kindRig {
	t.Helper()
	ctx := context.Background()
	st := testStore(t)
	r := &kindRig{st: st, broker: NewBroker(st, testKEK(t))}
	var err error
	if r.dev, err = st.Roles().Create(ctx, store.Role{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	if r.ops, err = st.Roles().Create(ctx, store.Role{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	return r
}

// server stores a new server and answers its id.
func (r *kindRig) server(t *testing.T) string {
	t.Helper()
	r.n++
	app, err := r.st.Apps().Create(context.Background(), store.App{Name: fmt.Sprintf("kind-api-%d", r.n), RuntimeKind: "rest"})
	if err != nil {
		t.Fatal(err)
	}
	return app.ID
}

// set stores value under kind for roleID on appID, the server's own row
// when roleID is empty, and skips an empty kind.
func (r *kindRig) set(t *testing.T, appID, roleID, kind, value string) store.Credential {
	t.Helper()
	if kind == "" {
		return store.Credential{}
	}
	row, err := r.broker.Set(context.Background(), appID, roleID, kind, value)
	if err != nil {
		t.Fatalf("Set(%s, %q) = %v", kind, value, err)
	}
	return row
}

// TestBrokerForRoleKind pins that ForRole answers a row only to the kind it
// was stored for. It picks the row a call of the role runs on, the role's
// row, else the server's own, and answers it opened when its kind is the
// kind asked for. A row stored for the other kind answers nil and its scope,
// and a role's row of the other kind does not fall through to the server's
// row. With no row it answers nil and no scope, and the row of ops, which
// always holds the kind asked for, is never answered to a call of dev.
func TestBrokerForRoleKind(t *testing.T) {
	const st, static = store.CredServiceToken, store.CredStatic
	cases := []struct {
		name          string
		stored, asked string
		place         string // the role's, the server's or none
		role          string
		want, scope   string
	}{
		{"a static role row asked for static", static, static, "role", "dev", "the role's value", ""},
		{"a static role row asked for service_token", static, st, "role", "dev", "", store.CredScopeRole},
		{"a service_token role row asked for static", st, static, "role", "dev", "", store.CredScopeRole},
		{"a service_token role row asked for service_token", st, st, "role", "dev", "the role's value", ""},
		{"a static server row asked for static", static, static, "server", "dev", "the server's value", ""},
		{"a static server row asked for service_token", static, st, "server", "dev", "", store.CredScopeApp},
		{"a service_token server row asked for static", st, static, "server", "dev", "", store.CredScopeApp},
		{"a service_token server row asked for service_token", st, st, "server", "dev", "the server's value", ""},
		{"no row asked for static", static, static, "none", "dev", "", ""},
		{"no row asked for service_token", st, st, "none", "dev", "", ""},
		{"no granting role takes the server's row", st, st, "server", "", "the server's value", ""},
		{"no granting role and a server row of the other kind", st, static, "server", "", "", store.CredScopeApp},
	}
	r := newKindRig(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			appID := r.server(t)
			r.set(t, appID, r.ops.ID, tc.asked, "the other role's value")
			switch tc.place {
			case "role":
				r.set(t, appID, r.dev.ID, tc.stored, "the role's value")
				r.set(t, appID, "", tc.asked, "the server's value")
			case "server":
				r.set(t, appID, "", tc.stored, "the server's value")
			}
			got, scope := r.broker.ForRole(appID, tc.role, tc.asked)
			if value(got) != tc.want || scope != tc.scope {
				t.Errorf("ForRole(%q, %s) = %q, %q; want %q, %q", tc.role, tc.asked, value(got), scope, tc.want, tc.scope)
			}
		})
	}

	// A row sealed under another key cannot be opened and answers nil
	// with no scope, as before.
	appID := r.server(t)
	r.set(t, appID, "", st, "the server's value")
	other := NewBroker(r.st, testKEK(t))
	if err := other.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, scope := other.ForRole(appID, "dev", st); got != nil || scope != "" {
		t.Errorf("an unopenable row answered %+v, %q; want nil and no scope", got, scope)
	}
}

// TestBrokerAppSecretKind pins that AppSecret, whose callers send the
// secret as it is, answers only a static row. It picks the server's row,
// else the first role row by name, and answers nil when that row was stored
// for service_token, even with a static row of another owner beside it.
func TestBrokerAppSecretKind(t *testing.T) {
	const st, static = store.CredServiceToken, store.CredStatic
	cases := []struct {
		name             string
		server, dev, ops string // the kind of each row, "" for none
		want             string
	}{
		{"a static server row", static, "", "", "the server's value"},
		{"a service_token server row", st, "", "", ""},
		{"a service_token server row beside a static role row", st, static, "", ""},
		{"a static server row beside a service_token role row", static, st, "", "the server's value"},
		{"a static first role row", "", static, st, "dev's value"},
		{"a service_token first role row beside a static second", "", st, static, ""},
		{"no row", "", "", "", ""},
	}
	r := newKindRig(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			appID := r.server(t)
			r.set(t, appID, "", tc.server, "the server's value")
			r.set(t, appID, r.dev.ID, tc.dev, "dev's value")
			r.set(t, appID, r.ops.ID, tc.ops, "ops's value")
			if got := value(r.broker.AppSecret(appID)); got != tc.want {
				t.Errorf("AppSecret = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestBrokerSetKind pins the writes of a server's and a role's row. Set
// refuses a kind other than static and service_token and writes nothing.
// Set over a row of the other kind replaces it in place, so the row keeps
// its id and answers only the new kind. Remove deletes a row whatever its
// kind, and Statics lists both kinds with each row's kind.
func TestBrokerSetKind(t *testing.T) {
	ctx := context.Background()
	r := newKindRig(t)

	refused := r.server(t)
	for _, kind := range []string{"", store.CredOAuth, store.CredToken, "bogus"} {
		if _, err := r.broker.Set(ctx, refused, "", kind, "a refused value"); err == nil {
			t.Errorf("Set with the kind %q stored a row, want it refused", kind)
		}
		if _, err := r.broker.Set(ctx, refused, r.dev.ID, kind, "a refused value"); err == nil {
			t.Errorf("Set of a role with the kind %q stored a row, want it refused", kind)
		}
	}
	if rows, err := r.st.Credentials().ListByApp(ctx, refused); err != nil || len(rows) != 0 {
		t.Errorf("after the refused kinds, %d rows, %v; want none", len(rows), err)
	}

	replaces := []struct {
		name      string
		role      string
		from, to  string
		scopeLeft string
	}{
		{"the server's row from static to service_token", "", store.CredStatic, store.CredServiceToken, store.CredScopeApp},
		{"the server's row from service_token to static", "", store.CredServiceToken, store.CredStatic, store.CredScopeApp},
		{"a role's row from static to service_token", "dev", store.CredStatic, store.CredServiceToken, store.CredScopeRole},
		{"a role's row from service_token to static", "dev", store.CredServiceToken, store.CredStatic, store.CredScopeRole},
	}
	for _, tc := range replaces {
		t.Run(tc.name, func(t *testing.T) {
			appID := r.server(t)
			roleID := ""
			if tc.role != "" {
				roleID = r.dev.ID
			}
			was := r.set(t, appID, roleID, tc.from, "the first value")
			next := r.set(t, appID, roleID, tc.to, "the second value")
			if next.ID != was.ID || next.Kind != tc.to {
				t.Errorf("the second Set wrote %s of kind %s, want %s replaced in place as %s", next.ID, next.Kind, was.ID, tc.to)
			}
			if rows, err := r.st.Credentials().ListByApp(ctx, appID); err != nil || len(rows) != 1 {
				t.Errorf("%d rows, %v; want 1", len(rows), err)
			}
			if got, scope := r.broker.ForRole(appID, "dev", tc.to); value(got) != "the second value" || scope != "" {
				t.Errorf("ForRole(%s) = %q, %q; want the second value", tc.to, value(got), scope)
			}
			if got, scope := r.broker.ForRole(appID, "dev", tc.from); got != nil || scope != tc.scopeLeft {
				t.Errorf("ForRole(%s) = %q, %q; want nil and %s", tc.from, value(got), scope, tc.scopeLeft)
			}
		})
	}

	appID := r.server(t)
	r.set(t, appID, "", store.CredStatic, "the server's value")
	r.set(t, appID, r.dev.ID, store.CredServiceToken, "dev's value")
	statics, err := r.broker.Statics(ctx, appID)
	if err != nil || len(statics) != 2 {
		t.Fatalf("Statics = %+v, %v; want two rows", statics, err)
	}
	if statics[0].Scope != store.CredScopeApp || statics[0].Kind != store.CredStatic ||
		statics[1].RoleID != r.dev.ID || statics[1].Kind != store.CredServiceToken || statics[1].Fingerprint != Fingerprint("dev's value") {
		t.Errorf("Statics = %+v, want the static server row, then dev's service_token row", statics)
	}
	if _, err := r.broker.Remove(ctx, appID, r.dev.ID); err != nil {
		t.Fatalf("Remove of a service_token row = %v", err)
	}
	if got, scope := r.broker.ForRole(appID, "dev", store.CredServiceToken); got != nil || scope != store.CredScopeApp {
		t.Errorf("after the remove, ForRole = %q, %q; want the server's static row named by its scope", value(got), scope)
	}
	if _, err := r.broker.Remove(ctx, appID, r.dev.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a second Remove = %v, want ErrNotFound", err)
	}
	if statics, _ := r.broker.Statics(ctx, appID); len(statics) != 1 {
		t.Errorf("Statics after the remove = %+v, want the server's row alone", statics)
	}
}

// TestBrokerSetAtOnce pins that Set calls at once for one owner, on a real
// SQLite store, leave one row, and that the cache then answers that row.
func TestBrokerSetAtOnce(t *testing.T) {
	ctx := context.Background()
	r := newKindRig(t)
	for _, owner := range []struct{ name, roleID string }{{"the server's own row", ""}, {"a role's row", "dev"}} {
		t.Run(owner.name, func(t *testing.T) {
			appID := r.server(t)
			roleID := ""
			if owner.roleID != "" {
				roleID = r.dev.ID
			}
			const n = 8
			errs := make([]error, n)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, errs[i] = r.broker.Set(ctx, appID, roleID, store.CredStatic, fmt.Sprintf("stored value number %d", i))
				}()
			}
			close(start)
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Errorf("Set %d = %v", i, err)
				}
			}
			rows, err := r.st.Credentials().ListByApp(ctx, appID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("%d rows after %d Set calls at once, %v; want 1", len(rows), n, err)
			}
			plain, err := r.broker.provider.Open(rows[0].EncPayload)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := r.broker.ForRole(appID, "dev", store.CredStatic); value(got) != string(plain) {
				t.Errorf("the cache answers %q, the store holds %q", value(got), plain)
			}
		})
	}
}

// holdingStore is a store whose next ListByApp, once armed, reads its rows
// and then waits for release before it answers them, so that one reload
// can be held between its read and its swap.
type holdingStore struct {
	store.Store
	armed   atomic.Bool
	read    chan struct{}
	release chan struct{}
}

func (h *holdingStore) Credentials() store.CredentialRepo {
	return holdingCredentials{h.Store.Credentials(), h}
}

type holdingCredentials struct {
	store.CredentialRepo
	h *holdingStore
}

func (c holdingCredentials) ListByApp(ctx context.Context, appID string) ([]store.Credential, error) {
	rows, err := c.CredentialRepo.ListByApp(ctx, appID)
	if c.h.armed.CompareAndSwap(true, false) {
		close(c.h.read)
		<-c.h.release
	}
	return rows, err
}

// TestBrokerRefreshOrder pins that two reloads at once install the newer
// state last. The first reload reads the server's row and is held before
// its swap, while a remove deletes the row and runs a second reload. Once
// the first is let go, the removed secret must not be answered.
func TestBrokerRefreshOrder(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	h := &holdingStore{Store: st, read: make(chan struct{}), release: make(chan struct{})}
	broker := NewBroker(h, testKEK(t))
	app, err := st.Apps().Create(ctx, store.App{Name: "order-api", RuntimeKind: "remote"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Set(ctx, app.ID, "", store.CredStatic, "first stored value"); err != nil {
		t.Fatal(err)
	}

	h.armed.Store(true)
	first := make(chan error, 1)
	go func() { first <- broker.Refresh(ctx) }()
	<-h.read
	second := make(chan error, 1)
	go func() {
		_, err := broker.Remove(ctx, app.ID, "")
		second <- err
	}()
	// Without one reload at a time the second reload ends here, before the
	// first swaps. With it the second waits for the first, so the wait
	// runs out and the first is let go.
	var secondErr error
	done := false
	select {
	case secondErr = <-second:
		done = true
	case <-time.After(200 * time.Millisecond):
	}
	close(h.release)
	if err := <-first; err != nil {
		t.Fatalf("the first reload = %v", err)
	}
	if !done {
		secondErr = <-second
	}
	if secondErr != nil {
		t.Fatalf("the remove = %v", secondErr)
	}
	if got, scope := broker.ForRole(app.ID, "", store.CredStatic); got != nil || scope != "" {
		t.Errorf("after both reloads ForRole answers %q, %q; want the removed secret gone", value(got), scope)
	}
	if got := broker.AppSecret(app.ID); got != nil {
		t.Errorf("after both reloads AppSecret answers %q; want the removed secret gone", got.Value)
	}
}
