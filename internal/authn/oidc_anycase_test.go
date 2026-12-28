package authn

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// TestSignInNameInAnotherCase pins the match of a sign-in name to a user
// whose username differs only in upper and lower case: the user is linked as
// the holder of the exact name is and keeps its spelling, an exact name wins,
// and among several such users none is picked and none is created.
func TestSignInNameInAnotherCase(t *testing.T) {
	refused := func(t *testing.T, err error, names ...string) {
		t.Helper()
		var many *AmbiguousNameError
		if !errors.As(err, &many) || many.Username != names[0] {
			t.Errorf("error = %v, want an AmbiguousNameError for %s", err, names[0])
		}
	}
	for _, tc := range []struct {
		name, user string
		rows       []store.User
		protect    string
		bootstrap  string
		jit        bool
		want       string // the username of the row that signs in
		check      func(t *testing.T, err error)
	}{
		{name: "one user in another case is linked", user: "Ada", rows: []store.User{{Username: "ada"}}, want: "ada"},
		{name: "and no second one is made just in time", user: "Ada", rows: []store.User{{Username: "ada"}}, jit: true, want: "ada"},
		{name: "the exact name wins", user: "ada", rows: []store.User{{Username: "ADA"}, {Username: "ada"}}, jit: true, want: "ada"},
		{name: "two users in another case are never guessed", user: "kim", rows: []store.User{{Username: "Kim"}, {Username: "KIM"}}, jit: true,
			check: func(t *testing.T, err error) { refused(t, err, "kim") }},
		{name: "a user in another case that is linked elsewhere", user: "Ada", rows: []store.User{{Username: "ada", ExternalID: "another-subject"}}, jit: true,
			check: func(t *testing.T, err error) {
				var mismatch *LinkMismatchError
				if !errors.As(err, &mismatch) || mismatch.User.Username != "ada" {
					t.Errorf("error = %v, want a LinkMismatchError for ada", err)
				}
			}},
		{name: "the protected account in another case", user: "Break-Glass", rows: []store.User{{Username: "break-glass"}}, protect: "break-glass", jit: true,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrProtectedAccount) {
					t.Errorf("error = %v, want ErrProtectedAccount", err)
				}
			}},
		{name: "the protected account in another case with no row", user: "Break-Glass", protect: "break-glass", jit: true,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrProtectedAccount) {
					t.Errorf("error = %v, want ErrProtectedAccount", err)
				}
			}},
		{name: "an agent in another case", user: "Ada", rows: []store.User{{Username: "ada", UserType: store.UserTypeAgent}}, jit: true,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrUnknownIdentity) {
					t.Errorf("error = %v, want ErrUnknownIdentity", err)
				}
			}},
		{name: "a service in another case", user: "Ada", rows: []store.User{{Username: "ada", UserType: store.UserTypeService}}, jit: true,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrUnknownIdentity) {
					t.Errorf("error = %v, want ErrUnknownIdentity", err)
				}
			}},
		{name: "the first admin is named in its exact case only", user: "Root-Kim", bootstrap: "root-kim",
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrUnknownIdentity) {
					t.Errorf("error = %v, want ErrUnknownIdentity", err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			idp := newIDPFixture(t)
			users, dsn := platformUsersAt(t)
			ids := map[string]string{}
			for i, row := range tc.rows {
				name := row.Username
				row.Username = fmt.Sprintf("old-%d", i)
				u, err := users.Create(ctx, row)
				if err != nil {
					t.Fatal(err)
				}
				storetest.StoreUsername(t, dsn, u.ID, name)
				ids[name] = u.ID
			}
			before, err := users.List(ctx)
			if err != nil {
				t.Fatal(err)
			}
			v, err := newDiscovered(ctx, idp.srv.URL, "", "straza", users, tc.jit)
			if err != nil {
				t.Fatal(err)
			}
			v.ProtectedUsername, v.BootstrapUsername = tc.protect, tc.bootstrap
			u, err := v.VerifyLogin(ctx, idp.login(t, tc.user, "straza"))
			after, lerr := users.List(ctx)
			if lerr != nil || len(after) != len(before) {
				t.Errorf("%d users after the sign-in, %d before, %v, want no new one", len(after), len(before), lerr)
			}
			if tc.check != nil {
				if err == nil {
					t.Fatalf("signed in as %+v, want a refusal", u)
				}
				tc.check(t, err)
				for _, id := range ids {
					if u, err := users.GetByID(ctx, id); err != nil || u.ExternalID != "" && u.ExternalID != "another-subject" {
						t.Errorf("the refused sign-in left %+v, %v, want no link", u, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			stored, err := users.GetByID(ctx, ids[tc.want])
			if err != nil || u.ID != ids[tc.want] || stored.Username != tc.want || stored.ExternalID == "" {
				t.Errorf("signed in as %+v, stored %+v, %v, want the row of %s linked and with its spelling", u, stored, err, tc.want)
			}
		})
	}
}
