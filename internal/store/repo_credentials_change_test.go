package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestCredentialUpdateWritesOnlyTheRowRead pins that Update writes a row
// only while it still is the row that was read: the same id, kind, payload
// and meta. A row that anyone changed, replaced or removed since then
// answers not found and stays as they left it, so a slow writer never puts
// an older value back and never brings a removed row back.
func TestCredentialUpdateWritesOnlyTheRowRead(t *testing.T) {
	const readMeta = `{"provider":"github","allowAgents":true}`
	cases := []struct {
		name string
		// between changes the row after it was read. It answers whether the
		// row still exists.
		between func(ctx context.Context, s Store, read Credential) (bool, error)
		ok      bool
	}{
		{"the row as it was read", nil, true},
		{"a replace of the same kind", func(ctx context.Context, s Store, read Credential) (bool, error) {
			_, err := s.Credentials().Put(ctx, Credential{AppID: read.AppID, Scope: read.Scope, OwnerID: read.OwnerID, Kind: CredOAuth,
				EncPayload: []byte("a newer grant"), OAuthMeta: readMeta})
			return true, err
		}, false},
		{"a replace of the other kind", func(ctx context.Context, s Store, read Credential) (bool, error) {
			_, err := s.Credentials().Put(ctx, Credential{AppID: read.AppID, Scope: read.Scope, OwnerID: read.OwnerID, Kind: CredToken,
				EncPayload: read.EncPayload, OAuthMeta: readMeta})
			return true, err
		}, false},
		{"a change of the meta alone", func(ctx context.Context, s Store, read Credential) (bool, error) {
			next := read
			next.OAuthMeta = `{"provider":"github","allowAgents":false}`
			_, err := s.Credentials().Update(ctx, read, next)
			return true, err
		}, false},
		{"a change of the payload alone", func(ctx context.Context, s Store, read Credential) (bool, error) {
			next := read
			next.EncPayload = []byte("a newer grant")
			_, err := s.Credentials().Update(ctx, read, next)
			return true, err
		}, false},
		{"a remove", func(ctx context.Context, s Store, read Credential) (bool, error) {
			return false, s.Credentials().Delete(ctx, read.ID)
		}, false},
		{"a remove and a new row of the same person", func(ctx context.Context, s Store, read Credential) (bool, error) {
			if err := s.Credentials().Delete(ctx, read.ID); err != nil {
				return false, err
			}
			_, err := s.Credentials().Put(ctx, Credential{AppID: read.AppID, Scope: read.Scope, OwnerID: read.OwnerID, Kind: CredOAuth,
				EncPayload: read.EncPayload, OAuthMeta: readMeta})
			return false, err
		}, false},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		seedUserIDs(t, s, "user-ann")
		for i, tc := range cases {
			app := mustApp(t, s, fmt.Sprintf("update-api-%d", i))
			put, err := s.Credentials().Put(ctx, Credential{AppID: app.ID, Scope: CredScopeUser, OwnerID: "user-ann", Kind: CredOAuth,
				EncPayload: []byte("the grant as read"), OAuthMeta: readMeta})
			if err != nil {
				t.Fatal(err)
			}
			read, err := s.Credentials().GetByID(ctx, put.ID)
			if err != nil {
				t.Fatal(err)
			}
			exists := true
			if tc.between != nil {
				if exists, err = tc.between(ctx, s, read); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
			}
			left, _ := s.Credentials().ListByApp(ctx, app.ID)

			next := read
			next.EncPayload, next.OAuthMeta = []byte("the grant written back"), `{"provider":"github"}`
			before := time.Now().Add(-time.Second)
			got, err := s.Credentials().Update(ctx, read, next)
			if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, ErrNotFound)) {
				t.Errorf("%s: Update = %v, want stored %v or not found", tc.name, err, tc.ok)
			}
			after, err := s.Credentials().ListByApp(ctx, app.ID)
			if err != nil || len(after) != 1 {
				if len(after) != len(left) {
					t.Errorf("%s: %d rows after the update, %v; want %d", tc.name, len(after), err, len(left))
				}
				continue
			}
			if _, err := s.Credentials().GetByID(ctx, read.ID); (err == nil) != exists {
				t.Errorf("%s: the row that was read answers %v, want it to exist %v", tc.name, err, exists)
			}
			if !tc.ok {
				if string(after[0].EncPayload) != string(left[0].EncPayload) || after[0].OAuthMeta != left[0].OAuthMeta || after[0].Kind != left[0].Kind {
					t.Errorf("%s: the row reads %s %q %s after a refused update, want %s %q %s", tc.name, after[0].Kind, after[0].EncPayload,
						after[0].OAuthMeta, left[0].Kind, left[0].EncPayload, left[0].OAuthMeta)
				}
				continue
			}
			if got.ID != read.ID || string(got.EncPayload) != "the grant written back" || got.OAuthMeta != after[0].OAuthMeta ||
				string(after[0].EncPayload) != "the grant written back" || got.RotatedAt == nil || got.RotatedAt.Before(before) || !got.CreatedAt.Equal(read.CreatedAt) {
				t.Errorf("%s: Update answered %+v and the row reads %+v, want the new payload and meta on the row that was read", tc.name, got, after[0])
			}
		}
	})
}

// TestCredentialPutNeedsAnActiveOwner pins that a person's own row is
// stored only while the person's account is active: a put for a disabled, a
// removed or an unknown account answers ErrOwnerNotActive, inserts nothing
// and leaves a row the person holds as it was. A row of the server, of a
// role or of the listing names no account, so nothing is asked of it.
func TestCredentialPutNeedsAnActiveOwner(t *testing.T) {
	disabled, active := UserDisabled, UserActive
	status := func(status *string) func(ctx context.Context, s Store) error {
		return func(ctx context.Context, s Store) error {
			_, err := s.Users().UpdateFields(ctx, "user-ann", UserFields{Status: status}, nil)
			return err
		}
	}
	cases := []struct {
		name   string
		scope  string
		owner  string // "" is the server itself
		held   bool   // the person holds a row before the account changes
		before func(ctx context.Context, s Store) error
		ok     bool
	}{
		{name: "an active account", scope: CredScopeUser, owner: "user-ann", ok: true},
		{name: "an active account that holds a row", scope: CredScopeUser, owner: "user-ann", held: true, ok: true},
		{name: "a disabled account", scope: CredScopeUser, owner: "user-ann", before: status(&disabled)},
		{name: "a disabled account that holds a row", scope: CredScopeUser, owner: "user-ann", held: true, before: status(&disabled)},
		{name: "an account that was enabled again", scope: CredScopeUser, owner: "user-ann", before: func(ctx context.Context, s Store) error {
			return errors.Join(status(&disabled)(ctx, s), status(&active)(ctx, s))
		}, ok: true},
		{name: "a removed account that holds a row", scope: CredScopeUser, owner: "user-ann", held: true, before: func(ctx context.Context, s Store) error {
			_, err := s.Users().SoftDelete(ctx, "user-ann", nil)
			return err
		}},
		{name: "an id no account has", scope: CredScopeUser, owner: "user-nobody"},
		{name: "the server's own row", scope: CredScopeApp, ok: true},
		{name: "a role's row", scope: CredScopeRole, owner: "role-dev", ok: true},
		{name: "the listing row", scope: CredScopeListing, ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ctx := context.Background()
				seedUserIDs(t, s, "user-ann", "user-bob")
				app := mustApp(t, s, "owner-api")
				owner := tc.owner
				if owner == "" {
					owner = app.ID
				}
				c := Credential{AppID: app.ID, Scope: tc.scope, OwnerID: owner, Kind: CredStatic, EncPayload: []byte("the first value")}
				if tc.held {
					if _, err := s.Credentials().Put(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				if tc.before != nil {
					if err := tc.before(ctx, s); err != nil {
						t.Fatal(err)
					}
				}
				c.EncPayload = []byte("the second value")
				got, err := s.Credentials().Put(ctx, c)
				if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, ErrOwnerNotActive)) {
					t.Errorf("Put = %v, want stored %v or ErrOwnerNotActive", err, tc.ok)
				}
				want := ""
				switch {
				case tc.ok:
					want = "the second value"
				case tc.held:
					want = "the first value"
				}
				rows, err := s.Credentials().ListByApp(ctx, app.ID)
				if err != nil {
					t.Fatal(err)
				}
				have := ""
				if len(rows) == 1 {
					have = string(rows[0].EncPayload)
				}
				if len(rows) > 1 || have != want || (tc.ok && got.ID != rows[0].ID) {
					t.Errorf("the store holds %d rows with %q, want %q", len(rows), have, want)
				}
			})
		})
	}
}

// TestCredentialPutWaitsForADeactivation pins, on Postgres, that a put for
// a person waits for a write that holds the person's account: it stores
// nothing when that write ends as a deactivation, and stores the row when
// the write is rolled back. Without the wait the put would read the account
// as active, land after the deactivation listed the person's rows, and leave
// a row that nobody removes. SQLite runs one statement at a time, so there
// is nothing to wait for.
func TestCredentialPutWaitsForADeactivation(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		sq := s.(*sqlStore)
		if sq.d != dialectPostgres {
			t.Skip("SQLite runs one statement at a time")
		}
		ctx := context.Background()
		seedUserIDs(t, s, "user-ann")
		for _, commits := range []bool{true, false} {
			app := mustApp(t, s, fmt.Sprintf("wait-api-%v", commits))
			tx, err := sq.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET status = 'disabled' WHERE id = 'user-ann'`); err != nil {
				t.Fatal(err)
			}
			got := make(chan error, 1)
			go func() {
				_, err := s.Credentials().Put(ctx, Credential{AppID: app.ID, Scope: CredScopeUser, OwnerID: "user-ann", Kind: CredToken, EncPayload: []byte("a pasted value")})
				got <- err
			}()
			select {
			case err := <-got:
				t.Errorf("deactivation committed %v: the put answered %v while the account was held, want it to wait", commits, err)
				_ = tx.Rollback()
				continue
			case <-time.After(300 * time.Millisecond):
			}
			end := tx.Rollback
			if commits {
				end = tx.Commit
			}
			if err := end(); err != nil {
				t.Fatal(err)
			}
			err = <-got
			rows, listErr := s.Credentials().ListByApp(ctx, app.ID)
			if listErr != nil {
				t.Fatal(listErr)
			}
			if commits && (!errors.Is(err, ErrOwnerNotActive) || len(rows) != 0) {
				t.Errorf("after the deactivation committed the put answered %v with %d rows, want ErrOwnerNotActive and none", err, len(rows))
			}
			if !commits && (err != nil || len(rows) != 1) {
				t.Errorf("after the deactivation was rolled back the put answered %v with %d rows, want the row stored", err, len(rows))
			}
			if _, err := sq.db.ExecContext(ctx, `UPDATE users SET status = 'active' WHERE id = 'user-ann'`); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// TestCredentialDeleteByOwner pins the one statement that removes every row
// of one scope and owner across servers: it answers the rows it removed,
// oldest first, and leaves the rows of another owner and of another scope
// with the same owner id. With nothing to remove it answers no row and no
// error.
func TestCredentialDeleteByOwner(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		seedUserIDs(t, s, "user-ann", "user-bob")
		put := func(app App, scope, owner, kind, payload string) string {
			t.Helper()
			row, err := s.Credentials().Put(ctx, Credential{AppID: app.ID, Scope: scope, OwnerID: owner, Kind: kind, EncPayload: []byte(payload)})
			if err != nil {
				t.Fatal(err)
			}
			return row.ID
		}
		one, two, three := mustApp(t, s, "one"), mustApp(t, s, "two"), mustApp(t, s, "three")
		first := put(two, CredScopeUser, "user-ann", CredOAuth, "ann on two")
		second := put(one, CredScopeUser, "user-ann", CredToken, "ann on one")
		third := put(three, CredScopeUser, "user-ann", CredOAuth, "ann on three")
		bob := put(one, CredScopeUser, "user-bob", CredOAuth, "bob on one")
		role := put(one, CredScopeRole, "user-ann", CredStatic, "a role whose id is ann's")
		server := put(one, CredScopeApp, one.ID, CredStatic, "the server's own")

		for _, tc := range []struct {
			name, scope, owner string
			want               []string
		}{
			{"a person with rows on three servers", CredScopeUser, "user-ann", []string{first, second, third}},
			{"the same person again", CredScopeUser, "user-ann", nil},
			{"an id nobody has", CredScopeUser, "user-nobody", nil},
		} {
			got, err := s.Credentials().DeleteByOwner(ctx, tc.scope, tc.owner)
			if err != nil {
				t.Fatalf("%s: DeleteByOwner = %v", tc.name, err)
			}
			var ids []string
			for _, row := range got {
				ids = append(ids, row.ID)
				if row.OwnerID != tc.owner || row.Scope != tc.scope || row.AppID == "" || row.Kind == "" {
					t.Errorf("%s: answered the row %+v, want the removed row as it was", tc.name, row)
				}
			}
			if !slices.Equal(ids, tc.want) {
				t.Errorf("%s: removed %v, want %v", tc.name, ids, tc.want)
			}
		}
		for what, id := range map[string]string{"bob's row": bob, "the role's row": role, "the server's row": server} {
			if _, err := s.Credentials().GetByID(ctx, id); err != nil {
				t.Errorf("%s after the removal of ann's rows: %v, want it kept", what, err)
			}
		}
		for _, id := range []string{first, second, third} {
			if _, err := s.Credentials().GetByID(ctx, id); !errors.Is(err, ErrNotFound) {
				t.Errorf("ann's row %s after the removal: %v, want not found", id, err)
			}
		}
	})
}
