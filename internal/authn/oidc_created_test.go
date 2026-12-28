package authn

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// failCreateUsers is a UserRepo whose every insert fails.
type failCreateUsers struct{ store.UserRepo }

func (failCreateUsers) Create(context.Context, store.User) (store.User, error) {
	return store.User{}, errors.New("the database refused the write")
}

type createdCtxKey struct{}

// TestSignInCreatedHook pins the Created hook: it fires once, with the
// sign-in's context and the row the sign-in inserted, when a sign-in
// creates a user, a person provisioned just in time or the first admin
// BootstrapUsername names. A later sign-in of that person, a sign-in that
// finds or links a row, a refused sign-in and a failed insert fire none.
func TestSignInCreatedHook(t *testing.T) {
	cases := []struct {
		name      string
		jit       bool
		bootstrap string
		protect   string
		row       string // a row the platform holds before the sign-in
		failWrite bool   // every insert fails
		user      string // the identity that signs in
		signIns   int
		wantFires int
	}{
		{name: "a just-in-time sign-in creates the person", jit: true, user: "ext-kim", signIns: 1, wantFires: 1},
		{name: "a second sign-in of that person", jit: true, user: "ext-kim", signIns: 2, wantFires: 1},
		{name: "the first admin with no row yet", bootstrap: "root-kim", user: "root-kim", signIns: 1, wantFires: 1},
		{name: "the first admin with a row already", bootstrap: "root-kim", row: "root-kim", user: "root-kim", signIns: 1},
		{name: "a person linked by username", jit: true, row: "ext-lee", user: "ext-lee", signIns: 1},
		{name: "an identity that is not provisioned", user: "ext-kim", signIns: 1},
		{name: "an identity that names the protected account", jit: true, protect: "break-glass", user: "break-glass", signIns: 1},
		{name: "an insert that fails", jit: true, failWrite: true, user: "ext-kim", signIns: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), createdCtxKey{}, tc.name)
			idp := newIDPFixture(t)
			users := platformUsers(t)
			if tc.row != "" {
				if _, err := users.Create(ctx, store.User{Username: tc.row}); err != nil {
					t.Fatal(err)
				}
			}
			repo := users
			if tc.failWrite {
				repo = failCreateUsers{users}
			}
			v, err := newDiscovered(ctx, idp.srv.URL, "", "straza", repo, tc.jit)
			if err != nil {
				t.Fatal(err)
			}
			v.BootstrapUsername, v.ProtectedUsername = tc.bootstrap, tc.protect
			var created []store.User
			v.Created = func(hctx context.Context, u store.User) {
				if hctx.Value(createdCtxKey{}) != tc.name {
					t.Error("Created got another context than the sign-in's")
				}
				created = append(created, u)
			}

			var first store.User
			for i := range tc.signIns {
				u, err := v.VerifyLogin(ctx, idp.login(t, tc.user, "straza"))
				if i == 0 {
					first = u
				}
				if tc.wantFires > 0 && err != nil {
					t.Fatalf("sign-in %d: %v", i+1, err)
				}
			}
			if len(created) != tc.wantFires {
				t.Fatalf("Created fired %d times: %+v, want %d", len(created), created, tc.wantFires)
			}
			if tc.wantFires == 0 {
				return
			}
			got := created[0]
			stored, err := users.GetByUsername(ctx, tc.user)
			if err != nil {
				t.Fatal(err)
			}
			if got.ID == "" || got.ID != first.ID || got.ID != stored.ID || got.Username != tc.user || got.ExternalID == "" || got.ExternalID != stored.ExternalID {
				t.Errorf("Created saw %+v, want the inserted row %+v that the sign-in returned", got, stored)
			}
		})
	}
}

// contextUsers is a UserRepo double for the insert of a sign-in. After the
// lookup by username, the last read before the insert, it calls endRequest.
// Its Create answers the error of the context it is given once that context
// has ended, and stores the row otherwise. With block set, Create waits for
// its context to end, or for 15 seconds when the context never does.
type contextUsers struct {
	store.UserRepo
	endRequest func()
	block      bool

	mu       sync.Mutex
	deadline time.Duration // how far ahead the insert's deadline was, 0 for none
	ended    error         // what ended a blocked insert
}

func (u *contextUsers) GetByUsernameAnyCase(ctx context.Context, username string) (store.User, error) {
	got, err := u.UserRepo.GetByUsernameAnyCase(ctx, username)
	if u.endRequest != nil {
		u.endRequest()
	}
	return got, err
}

func (u *contextUsers) Create(ctx context.Context, in store.User) (store.User, error) {
	u.mu.Lock()
	if dl, ok := ctx.Deadline(); ok {
		u.deadline = time.Until(dl)
	}
	u.mu.Unlock()
	if u.block {
		select {
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
		u.mu.Lock()
		u.ended = ctx.Err()
		u.mu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return store.User{}, err
	}
	if u.block {
		return store.User{}, errors.New("the insert was never bounded")
	}
	return u.UserRepo.Create(ctx, in)
}

// TestSignInInsertOutlivesTheRequest pins the context of the insert of a
// user row that a sign-in creates. A request that ends before the insert
// does not cancel it, so the row is stored, Created fires once and the
// sign-in returns the user. The insert is bounded at signInInsertTimeout,
// so a store that never answers fails the sign-in and fires no Created.
func TestSignInInsertOutlivesTheRequest(t *testing.T) {
	cases := []struct {
		name       string
		endRequest bool // the request's context ends before the insert
		block      bool // the store answers no insert
		wantRow    bool
	}{
		{name: "the request ends before the insert", endRequest: true, wantRow: true},
		{name: "the insert is bounded", block: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			idp := newIDPFixture(t)
			users := platformUsers(t)
			double := &contextUsers{UserRepo: users, block: tc.block}
			v, err := newDiscovered(ctx, idp.srv.URL, "", "straza", double, true)
			if err != nil {
				t.Fatal(err)
			}
			var created []store.User
			v.Created = func(_ context.Context, u store.User) { created = append(created, u) }
			idToken := idp.login(t, "ext-kim", "straza")
			if tc.endRequest {
				double.endRequest = cancel
			}

			got, err := v.VerifyLogin(ctx, idToken)
			if tc.endRequest && ctx.Err() == nil {
				t.Fatal("the request's context did not end, so the row proves nothing")
			}
			double.mu.Lock()
			deadline, ended := double.deadline, double.ended
			double.mu.Unlock()
			if deadline <= signInInsertTimeout-time.Second || deadline > signInInsertTimeout {
				t.Errorf("the insert's deadline was %s ahead, want about %s", deadline, signInInsertTimeout)
			}
			stored, rerr := users.GetByUsername(context.Background(), "ext-kim")
			if !tc.wantRow {
				if !errors.Is(ended, context.DeadlineExceeded) {
					t.Errorf("the blocked insert ended with %v, want its deadline", ended)
				}
				if err == nil || len(created) != 0 || rerr == nil {
					t.Errorf("sign-in = %+v, %v with %d Created calls and the row read %v, want a failure, none and no row", got, err, len(created), rerr)
				}
				return
			}
			if err != nil || rerr != nil {
				t.Fatalf("sign-in = %v and the row read %v, want the row stored and the user returned", err, rerr)
			}
			if len(created) != 1 || created[0].ID != stored.ID || got.ID != stored.ID {
				t.Errorf("Created saw %+v and the sign-in returned %s, want the stored row %s once", created, got.ID, stored.ID)
			}
		})
	}
}
