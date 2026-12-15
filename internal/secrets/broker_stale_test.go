package secrets

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// afterWriteStore runs after once a credential write has landed, and fails
// every ListByApp while broken is set. It plays a request that ends, the
// way a client that disconnects or a proxy that times out ends it, or a
// store read that fails, between a write and the reload after it. It runs
// afterList once, after the next ListByApp has read its rows.
type afterWriteStore struct {
	store.Store
	after     func()
	afterList func()
	broken    atomic.Bool
}

func (s *afterWriteStore) Credentials() store.CredentialRepo {
	return afterWriteCreds{s.Store.Credentials(), s}
}

type afterWriteCreds struct {
	store.CredentialRepo
	s *afterWriteStore
}

func (r afterWriteCreds) Put(ctx context.Context, c store.Credential) (store.Credential, error) {
	row, err := r.CredentialRepo.Put(ctx, c)
	if r.s.after != nil {
		r.s.after()
	}
	return row, err
}

func (r afterWriteCreds) Update(ctx context.Context, c store.Credential) (store.Credential, error) {
	row, err := r.CredentialRepo.Update(ctx, c)
	if r.s.after != nil {
		r.s.after()
	}
	return row, err
}

func (r afterWriteCreds) Delete(ctx context.Context, id string) error {
	err := r.CredentialRepo.Delete(ctx, id)
	if r.s.after != nil {
		r.s.after()
	}
	return err
}

func (r afterWriteCreds) ListByApp(ctx context.Context, appID string) ([]store.Credential, error) {
	if r.s.broken.Load() {
		return nil, errors.New("the store read failed")
	}
	rows, err := r.CredentialRepo.ListByApp(ctx, appID)
	if f := r.s.afterList; f != nil && err == nil {
		r.s.afterList = nil
		f()
	}
	return rows, err
}

// TestStaleUpdateOnARowReplacedInPlace pins that a row replaced in place
// by a row of the other kind is not then given the payload of the kind it
// held before. SetAllowAgents reads the person's grant, their pasted token
// replaces the grant in place with the same id, and the update of
// SetAllowAgents must then find no row, so the token is what is sent.
func TestStaleUpdateOnARowReplacedInPlace(t *testing.T) {
	ctx := context.Background()
	s := &afterWriteStore{Store: testStore(t)}
	broker := NewBroker(s, testKEK(t))
	app, err := s.Apps().Create(ctx, store.App{Name: "swap-api", RuntimeKind: "rest"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.SetGrant(ctx, app.ID, "user-ann", Grant{AccessToken: "access words", RefreshToken: "renewal words"}, GrantMeta{Provider: "p"}); err != nil {
		t.Fatal(err)
	}
	s.afterList = func() {
		if _, err := broker.SetToken(ctx, app.ID, "user-ann", "pasted words", GrantMeta{}); err != nil {
			t.Errorf("SetToken: %v", err)
		}
	}
	_, err = broker.SetAllowAgents(ctx, app.ID, "user-ann", true)
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetAllowAgents over a row replaced in place answered %v, want not found", err)
	}
	if got := broker.ForUser(app.ID, "user-ann"); value(got.Secret) != "pasted words" || got.AllowAgents {
		t.Errorf("the person's row answers %q with the opt-in %v, want the pasted token without the opt-in", value(got.Secret), got.AllowAgents)
	}
}

// TestChangedSecretNotAnsweredAfterFailedReload pins that once a replace
// or a remove has landed in the store, the process that made it never
// answers the value it replaced. When the request ends after the write, the
// reload still runs and answers the new state. When a store read fails in
// the reload, the change answers the error and the process answers no
// secret for what the write touched until a later reload succeeds, while
// another server's secret is still answered. A person's row then reads as
// present with no secret. A retried remove finds no row, and no old value
// is left in memory.
func TestChangedSecretNotAnsweredAfterFailedReload(t *testing.T) {
	server := func(b *Broker, appID string) []string {
		got, _ := b.ForRole(appID, "", store.CredStatic)
		return []string{value(got), value(b.AppSecret(appID))}
	}
	person := func(b *Broker, appID string) []string {
		got := b.ForUser(appID, "user-ann")
		if got.Present && got.Secret == nil {
			return []string{"present with no secret"}
		}
		return []string{value(got.Secret)}
	}
	listing := func(b *Broker, appID string) []string { return []string{value(b.ListingSecret(appID))} }
	remove := func(ctx context.Context, b *Broker, appID string) error {
		_, err := b.Remove(ctx, appID, "")
		return err
	}
	replace := func(ctx context.Context, b *Broker, appID string) error {
		_, err := b.Set(ctx, appID, "", store.CredStatic, "the new value")
		return err
	}
	disconnect := func(ctx context.Context, b *Broker, appID string) error { return b.DeleteGrant(ctx, appID, "user-ann") }
	unlist := func(ctx context.Context, b *Broker, appID string) error { return b.DeleteListing(ctx, appID) }
	cases := []struct {
		name       string
		ends       bool // the request ends after the write, else the store read after it fails
		change     func(ctx context.Context, b *Broker, appID string) error
		read       func(b *Broker, appID string) []string
		now, later string // what read answers after the change, and after a later reload
		retry      bool   // a retried remove answers not found
	}{
		{"a remove whose request ends after the delete", true, remove, server, "", "", true},
		{"a replace whose request ends after the write", true, replace, server, "the new value", "the new value", false},
		{"a remove whose reload fails on a store read", false, remove, server, "", "", true},
		{"a replace whose reload fails on a store read", false, replace, server, "", "the new value", false},
		{"a disconnect whose request ends after the delete", true, disconnect, person, "", "", false},
		{"a disconnect whose reload fails on a store read", false, disconnect, person, "present with no secret", "", false},
		{"a listing delete whose request ends after the delete", true, unlist, listing, "", "", false},
		{"a listing delete whose reload fails on a store read", false, unlist, listing, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bg := context.Background()
			st := testStore(t)
			s := &afterWriteStore{Store: st}
			b := NewBroker(s, testKEK(t))
			var ids []string
			for _, name := range []string{"stale-api", "other-api"} {
				app, err := st.Apps().Create(bg, store.App{Name: name, RuntimeKind: "remote"})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, app.ID)
				if _, err := b.Set(bg, app.ID, "", store.CredStatic, "the old value of "+name); err != nil {
					t.Fatal(err)
				}
			}
			appID, otherID := ids[0], ids[1]
			if _, err := b.SetListing(bg, appID, "the old listing value"); err != nil {
				t.Fatal(err)
			}
			if _, err := b.SetToken(bg, appID, "user-ann", "the old pasted value", GrantMeta{}); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			s.after = func() { s.broken.Store(true) }
			if tc.ends {
				s.after = cancel
			}
			err := tc.change(ctx, b, appID)
			s.after = nil
			if failed := err != nil; failed == tc.ends {
				t.Errorf("the change answered %v, want an error only when the reload failed", err)
			}
			want := func(when, value string) {
				t.Helper()
				for _, got := range tc.read(b, appID) {
					if got != value {
						t.Errorf("%s, the process answers %q, want %q", when, got, value)
					}
				}
			}
			want("after the change", tc.now)
			if got, _ := b.ForRole(otherID, "", store.CredStatic); value(got) != "the old value of other-api" {
				t.Errorf("after the change, the other server answers %q, want its own value", value(got))
			}
			s.broken.Store(false)
			if tc.retry {
				if _, err := b.Remove(bg, appID, ""); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("the retried remove answered %v, want not found", err)
				}
				want("after the retried remove", tc.now)
			}
			if err := b.Refresh(bg); err != nil {
				t.Fatal(err)
			}
			want("after a later reload", tc.later)
		})
	}
}

// TestFailedReloadForgetsOnlyWhatTheWriteTouched pins that a reload that
// fails after a write forgets only what the write touched. A person's
// write leaves that person's row present and unusable, with no secret and
// no agents opt-in, so a caller refuses rather than falling back to another
// row. A write of the server's or a role's row forgets the server's row and
// every role's row, because a role whose row is forgotten would otherwise
// fall back to the server's secret. A listing write forgets the listing
// secret. Everything else of the server is still answered, so one failed
// read does not refuse every call to it, and a later reload that succeeds
// answers what the store holds.
func TestFailedReloadForgetsOnlyWhatTheWriteTouched(t *testing.T) {
	const server, dev, list, ann, bob = "the server's value", "dev's value", "the listing value", "ann's value", "bob's value"
	cases := []struct {
		name   string
		change func(ctx context.Context, b *Broker, appID, devID string) error
		// want and later are the server's row, dev's row, the listing row,
		// ann's row and bob's row, after the failed reload and after a
		// later one. gone and optedIn are ann's row after the later reload.
		want, later   [5]string
		gone, optedIn bool
	}{
		{name: "ann pastes a token", change: func(ctx context.Context, b *Broker, appID, _ string) error {
			_, err := b.SetToken(ctx, appID, "user-ann", "ann's new value", GrantMeta{})
			return err
		}, want: [5]string{server, dev, list, "", bob}, later: [5]string{server, dev, list, "ann's new value", bob}},
		{name: "the renewal worker writes ann's grant", change: func(ctx context.Context, b *Broker, appID, _ string) error {
			_, err := b.SetGrant(ctx, appID, "user-ann", Grant{AccessToken: "ann's renewed value"}, GrantMeta{Provider: "p"})
			return err
		}, want: [5]string{server, dev, list, "", bob}, later: [5]string{server, dev, list, "ann's renewed value", bob}},
		{name: "ann lets her agents use her row", change: func(ctx context.Context, b *Broker, appID, _ string) error {
			_, err := b.SetAllowAgents(ctx, appID, "user-ann", true)
			return err
		}, want: [5]string{server, dev, list, "", bob}, later: [5]string{server, dev, list, ann, bob}, optedIn: true},
		{name: "ann disconnects", change: func(ctx context.Context, b *Broker, appID, _ string) error {
			return b.DeleteGrant(ctx, appID, "user-ann")
		}, want: [5]string{server, dev, list, "", bob}, later: [5]string{server, dev, list, "", bob}, gone: true},
		{name: "dev's row is replaced", change: func(ctx context.Context, b *Broker, appID, devID string) error {
			_, err := b.Set(ctx, appID, devID, store.CredStatic, "dev's new value")
			return err
		}, want: [5]string{"", "", list, ann, bob}, later: [5]string{server, "dev's new value", list, ann, bob}},
		{name: "dev's row is removed", change: func(ctx context.Context, b *Broker, appID, devID string) error {
			_, err := b.Remove(ctx, appID, devID)
			return err
		}, want: [5]string{"", "", list, ann, bob}, later: [5]string{server, server, list, ann, bob}},
		{name: "the server's row is replaced", change: func(ctx context.Context, b *Broker, appID, _ string) error {
			_, err := b.Set(ctx, appID, "", store.CredStatic, "the server's new value")
			return err
		}, want: [5]string{"", "", list, ann, bob}, later: [5]string{"the server's new value", dev, list, ann, bob}},
		{name: "the listing row is replaced", change: func(ctx context.Context, b *Broker, appID, _ string) error {
			_, err := b.SetListing(ctx, appID, "the new listing value")
			return err
		}, want: [5]string{server, dev, "", ann, bob}, later: [5]string{server, dev, "the new listing value", ann, bob}},
		{name: "the listing row is deleted", change: func(ctx context.Context, b *Broker, appID, _ string) error {
			return b.DeleteListing(ctx, appID)
		}, want: [5]string{server, dev, "", ann, bob}, later: [5]string{server, dev, "", ann, bob}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bg := context.Background()
			s := &afterWriteStore{Store: testStore(t)}
			b := NewBroker(s, testKEK(t))
			app, err := s.Apps().Create(bg, store.App{Name: "evict-api", RuntimeKind: "remote"})
			if err != nil {
				t.Fatal(err)
			}
			role, err := s.Roles().Create(bg, store.Role{Name: "dev"})
			if err != nil {
				t.Fatal(err)
			}
			for _, set := range []func() error{
				func() error { _, err := b.Set(bg, app.ID, "", store.CredStatic, server); return err },
				func() error { _, err := b.Set(bg, app.ID, role.ID, store.CredStatic, dev); return err },
				func() error { _, err := b.SetListing(bg, app.ID, list); return err },
				func() error { _, err := b.SetToken(bg, app.ID, "user-ann", ann, GrantMeta{}); return err },
				func() error { _, err := b.SetToken(bg, app.ID, "user-bob", bob, GrantMeta{}); return err },
			} {
				if err := set(); err != nil {
					t.Fatal(err)
				}
			}

			s.after = func() { s.broken.Store(true) }
			err = tc.change(bg, b, app.ID, role.ID)
			s.after = nil
			s.broken.Store(false)
			if err == nil {
				t.Fatal("the change answered no error, want the failed reload")
			}
			answers := func() [5]string {
				fromServer, _ := b.ForRole(app.ID, "", store.CredStatic)
				fromDev, _ := b.ForRole(app.ID, "dev", store.CredStatic)
				return [5]string{value(fromServer), value(fromDev), value(b.ListingSecret(app.ID)),
					value(b.ForUser(app.ID, "user-ann").Secret), value(b.ForUser(app.ID, "user-bob").Secret)}
			}
			if got := answers(); got != tc.want {
				t.Errorf("after the failed reload the process answers %q, want %q", got, tc.want)
			}
			if got := b.ForUser(app.ID, "user-ann"); !got.Present || got.AllowAgents {
				t.Errorf("after the failed reload ann's row reads present %v and opted in %v, want present and not opted in", got.Present, got.AllowAgents)
			}

			if err := b.Refresh(bg); err != nil {
				t.Fatal(err)
			}
			if got := answers(); got != tc.later {
				t.Errorf("after a later reload the process answers %q, want %q", got, tc.later)
			}
			if got := b.ForUser(app.ID, "user-ann"); got.Present == tc.gone || got.AllowAgents != tc.optedIn {
				t.Errorf("after a later reload ann's row reads present %v and opted in %v, want present %v and opted in %v",
					got.Present, got.AllowAgents, !tc.gone, tc.optedIn)
			}
		})
	}
}

// TestFailedReloadOfAPersonsFirstRow pins that a person who held no row on
// a server with no rows at all, and whose first write is followed by a
// failed reload, reads as present with no secret and no agents opt-in,
// because the store may hold the row now.
func TestFailedReloadOfAPersonsFirstRow(t *testing.T) {
	bg := context.Background()
	s := &afterWriteStore{Store: testStore(t)}
	b := NewBroker(s, testKEK(t))
	app, err := s.Apps().Create(bg, store.App{Name: "first-api", RuntimeKind: "remote"})
	if err != nil {
		t.Fatal(err)
	}
	s.after = func() { s.broken.Store(true) }
	_, err = b.SetToken(bg, app.ID, "user-cy", "cy's first value", GrantMeta{AllowAgents: true})
	s.after = nil
	s.broken.Store(false)
	if err == nil {
		t.Fatal("the first write answered no error, want the failed reload")
	}
	if got := b.ForUser(app.ID, "user-cy"); !got.Present || got.Secret != nil || got.AllowAgents {
		t.Errorf("cy's row reads present %v, secret %q and opted in %v; want present with no secret and no opt-in",
			got.Present, value(got.Secret), got.AllowAgents)
	}
}
