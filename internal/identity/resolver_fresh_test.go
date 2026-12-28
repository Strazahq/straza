package identity

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestResolveRolesFreshReadsTheStore pins the read a check-in mints from: it
// answers the roles the store holds although the cache holds an answer from
// before a write whose Bump never reached this resolver, as on a replica
// that has not heard the identity event yet. Its answer replaces the cached
// one while the epoch it read in holds, and is not cached when a Bump landed
// during the read.
func TestResolveRolesFreshReadsTheStore(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	kim, _ := s.Users().Create(ctx, store.User{Username: "kim"})
	dev, _ := s.Roles().Create(ctx, store.Role{Name: "dev"})
	night, _ := s.Roles().Create(ctx, store.Role{Name: "night"})
	mustAssign(t, s, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: kim.ID, RoleID: dev.ID})
	mustAssign(t, s, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: kim.ID, RoleID: night.ID})
	roles := &bumpingRoles{RoleRepo: s.Roles()}
	r := NewResolver(bumpingStore{Store: s, roles: roles})
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	setNight := func(held bool) func(t *testing.T) {
		return func(t *testing.T) {
			if held {
				mustAssign(t, s, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: kim.ID, RoleID: night.ID})
				return
			}
			asg, err := s.Roles().ListAssignments(ctx, store.SubjectUser, kim.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range asg {
				if a.RoleID == night.ID {
					if err := s.Roles().Unassign(ctx, a.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	bumpDuringRead := func(t *testing.T) {
		setNight(true)(t)
		roles.afterList = func() { roles.afterList = nil; r.Bump() }
	}
	cached, fresh := r.ResolveRolesUntil, r.ResolveRolesFresh
	// The rows run in order on one resolver, each reading the cache the rows
	// before it left.
	for _, tc := range []struct {
		name   string
		before func(t *testing.T)
		read   func(context.Context, string, time.Time) ([]store.Role, time.Time, error)
		want   []string
	}{
		{name: "the first read fills the cache", read: cached, want: []string{"dev", "night"}},
		{name: "the cache keeps the roles of before a write whose Bump never came", before: setNight(false),
			read: cached, want: []string{"dev", "night"}},
		{name: "a fresh read answers the store over the cache", read: fresh, want: []string{"dev"}},
		{name: "the fresh answer replaced the cached one", read: cached, want: []string{"dev"}},
		{name: "a fresh read across a Bump answers what it read", before: bumpDuringRead, read: fresh, want: []string{"dev", "night"}},
		{name: "a fresh read across a Bump cached nothing", before: setNight(false), read: cached, want: []string{"dev"}},
	} {
		if tc.before != nil {
			tc.before(t)
		}
		resolved, _, err := tc.read(ctx, kim.ID, t0)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := names(resolved); !slices.Equal(got, tc.want) {
			t.Errorf("%s: roles = %v, want %v", tc.name, got, tc.want)
		}
	}
}
