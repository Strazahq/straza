package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestCredentialPut pins Put, the one statement that writes the row of an
// owner: a first put inserts it, a put over it replaces its kind, payload
// and meta in place, keeps its id and created_at and sets rotated_at, an
// empty meta is stored as {}, and a put of another owner leaves it alone.
func TestCredentialPut(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		app := mustApp(t, s, "put-api")
		steps := []struct {
			what string
			put  Credential
			// same names the step whose row this put replaces, "" for an
			// insert, and metaHas a text the stored meta holds.
			same    string
			metaHas string
			rows    int
		}{
			{what: "a first put inserts the server's row",
				put:     Credential{Scope: CredScopeApp, OwnerID: app.ID, Kind: CredStatic, EncPayload: []byte("first stored value")},
				metaHas: "{}", rows: 1},
			{what: "a put of the server's row replaces its kind and payload in place",
				put:  Credential{Scope: CredScopeApp, OwnerID: app.ID, Kind: CredServiceToken, EncPayload: []byte("second stored value")},
				same: "a first put inserts the server's row", metaHas: "{}", rows: 1},
			{what: "a put of a person inserts their row beside the server's",
				put:     Credential{Scope: CredScopeUser, OwnerID: "user-ann", Kind: CredToken, EncPayload: []byte("a pasted value"), OAuthMeta: `{"setBy":"user-kim"}`},
				metaHas: "user-kim", rows: 2},
			{what: "a put of the person's row of the other kind replaces it in place",
				put:  Credential{Scope: CredScopeUser, OwnerID: "user-ann", Kind: CredOAuth, EncPayload: []byte("a granted value"), OAuthMeta: `{"provider":"github"}`},
				same: "a put of a person inserts their row beside the server's", metaHas: "github", rows: 2},
			{what: "a put of a role inserts its row beside the server's",
				put:     Credential{Scope: CredScopeRole, OwnerID: "role-dev", Kind: CredStatic, EncPayload: []byte("a role's value")},
				metaHas: "{}", rows: 3},
			{what: "a put of the listing row, owned by the server, inserts it",
				put:     Credential{Scope: CredScopeListing, OwnerID: app.ID, Kind: CredStatic, EncPayload: []byte("a listing value")},
				metaHas: "{}", rows: 4},
			{what: "a put with an empty meta over a meta stores {}",
				put:  Credential{Scope: CredScopeUser, OwnerID: "user-ann", Kind: CredOAuth, EncPayload: []byte("a granted value again")},
				same: "a put of a person inserts their row beside the server's", metaHas: "{}", rows: 4},
		}
		first := map[string]Credential{}
		for _, st := range steps {
			st.put.AppID = app.ID
			before := time.Now().Add(-time.Second)
			got, err := s.Credentials().Put(ctx, st.put)
			if err != nil {
				t.Fatalf("%s: Put = %v", st.what, err)
			}
			stored, err := s.Credentials().GetByID(ctx, got.ID)
			if err != nil {
				t.Fatalf("%s: the row Put answered is not stored: %v", st.what, err)
			}
			if got.ID != stored.ID || !got.CreatedAt.Equal(stored.CreatedAt) || got.Kind != stored.Kind ||
				string(got.EncPayload) != string(stored.EncPayload) || (got.RotatedAt == nil) != (stored.RotatedAt == nil) {
				t.Errorf("%s: Put answered %+v, the store reads %+v", st.what, got, stored)
			}
			if got.AppID != app.ID || got.Scope != st.put.Scope || got.OwnerID != st.put.OwnerID || got.Kind != st.put.Kind ||
				string(got.EncPayload) != string(st.put.EncPayload) || !strings.Contains(stored.OAuthMeta, st.metaHas) {
				t.Errorf("%s: the row reads %+v with meta %q, want the put's owner, kind and payload and a meta with %q", st.what, got, stored.OAuthMeta, st.metaHas)
			}
			if st.same == "" {
				if got.RotatedAt != nil {
					t.Errorf("%s: a new row reads rotated at %v, want never", st.what, got.RotatedAt)
				}
				first[st.what] = got
			} else {
				was := first[st.same]
				if got.ID != was.ID || !got.CreatedAt.Equal(was.CreatedAt) {
					t.Errorf("%s: the row is %s created %v, want %s created %v kept", st.what, got.ID, got.CreatedAt, was.ID, was.CreatedAt)
				}
				if got.RotatedAt == nil || got.RotatedAt.Before(before) || got.RotatedAt.Before(got.CreatedAt) {
					t.Errorf("%s: rotated at %v, want now", st.what, got.RotatedAt)
				}
			}
			rows, err := s.Credentials().ListByApp(ctx, app.ID)
			if err != nil || len(rows) != st.rows {
				t.Errorf("%s: %d rows, %v; want %d", st.what, len(rows), err, st.rows)
			}
		}
		server, err := s.Credentials().GetByID(ctx, first["a first put inserts the server's row"].ID)
		if err != nil || string(server.EncPayload) != "second stored value" || server.Kind != CredServiceToken {
			t.Errorf("the server's row after the puts of other owners reads %+v, %v; want its last put", server, err)
		}
	})
}

// TestCredentialUpdateMatchesKind pins that Update writes only the row of
// the id and the kind it was read with. A row that a put replaced in place
// with the other kind since then answers not found and keeps what the put
// wrote, so a stale read never gives a row the payload of its old kind.
func TestCredentialUpdateMatchesKind(t *testing.T) {
	cases := []struct {
		name    string
		between string // the kind a put of the owner writes between read and update, "" for none
		ok      bool
	}{
		{"an update of the row as it was read", "", true},
		{"an update after a put of the same kind", CredOAuth, true},
		{"an update after a put of the other kind", CredToken, false},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for i, tc := range cases {
			app := mustApp(t, s, fmt.Sprintf("update-api-%d", i))
			put := func(kind, payload string) Credential {
				t.Helper()
				row, err := s.Credentials().Put(ctx, Credential{AppID: app.ID, Scope: CredScopeUser, OwnerID: "user-ann", Kind: kind, EncPayload: []byte(payload)})
				if err != nil {
					t.Fatal(err)
				}
				return row
			}
			read := put(CredOAuth, "the grant as read")
			want := read
			if tc.between != "" {
				want = put(tc.between, "the value put in between")
			}
			stale := read
			stale.EncPayload, stale.OAuthMeta = []byte("the grant written back"), `{"allowAgents":true}`
			_, err := s.Credentials().Update(ctx, stale)
			if got := err == nil; got != tc.ok || (!tc.ok && !errors.Is(err, ErrNotFound)) {
				t.Errorf("%s: Update = %v, want stored %v or not found", tc.name, err, tc.ok)
			}
			if tc.ok {
				want.Kind, want.EncPayload = read.Kind, stale.EncPayload
			}
			row, err := s.Credentials().GetByID(ctx, read.ID)
			if err != nil || row.Kind != want.Kind || string(row.EncPayload) != string(want.EncPayload) {
				t.Errorf("%s: the row reads %s %q, %v; want %s %q", tc.name, row.Kind, row.EncPayload, err, want.Kind, want.EncPayload)
			}
		}
	})
}

// TestCredentialPutAtOnce pins that many puts of one owner at once leave
// exactly one row, and that every put answers that row. It runs on
// Postgres too, where the puts run on separate connections.
func TestCredentialPutAtOnce(t *testing.T) {
	cases := []struct {
		what  string
		scope string
		owner string // "" is the server itself
		kinds []string
	}{
		{"the server's own row", CredScopeApp, "", []string{CredStatic, CredServiceToken}},
		{"a role's row", CredScopeRole, "role-dev", []string{CredStatic, CredServiceToken}},
		{"a person's row", CredScopeUser, "user-ann", []string{CredToken, CredOAuth}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for i, tc := range cases {
			app := mustApp(t, s, fmt.Sprintf("at-once-%d", i))
			owner := tc.owner
			if owner == "" {
				owner = app.ID
			}
			const n = 16
			ids := make([]string, n)
			errs := make([]error, n)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for j := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					row, err := s.Credentials().Put(ctx, Credential{AppID: app.ID, Scope: tc.scope, OwnerID: owner,
						Kind: tc.kinds[j%len(tc.kinds)], EncPayload: []byte(fmt.Sprintf("stored value number %d", j))})
					ids[j], errs[j] = row.ID, err
				}()
			}
			close(start)
			wg.Wait()
			rows, err := s.Credentials().ListByApp(ctx, app.ID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("%s: %d rows after %d puts at once, %v; want 1", tc.what, len(rows), n, err)
			}
			for j := range n {
				if errs[j] != nil || ids[j] != rows[0].ID {
					t.Errorf("%s: put %d answered %s, %v; want the one row %s", tc.what, j, ids[j], errs[j], rows[0].ID)
				}
			}
		}
	})
}
