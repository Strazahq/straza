package store

import (
	"context"
	"fmt"
	"reflect"
	"testing"
)

// storeSecret stores one credential row of scope for owner on the server
// app and answers its id.
func storeSecret(t *testing.T, s Store, app App, scope, owner string) string {
	t.Helper()
	c, err := s.Credentials().Create(context.Background(), Credential{AppID: app.ID, Scope: scope, OwnerID: owner,
		Kind: CredStatic, EncPayload: []byte("not-a-real-secret")})
	if err != nil {
		t.Fatalf("store the %s row of %s on %s: %v", scope, owner, app.Name, err)
	}
	return c.ID
}

// secretsWorld is the servers demo and other, the global roles developer
// and writer, and demo-readers, which demo owns.
type secretsWorld struct {
	demo, other                App
	developer, writer, readers Role
}

func seedSecretsWorld(t *testing.T, s Store) secretsWorld {
	t.Helper()
	ctx := context.Background()
	seedServers(t, s, "demo", "other")
	seedRoles(t, s, "developer", "writer")
	var w secretsWorld
	w.demo, _ = s.Apps().GetByName(ctx, "demo")
	w.other, _ = s.Apps().GetByName(ctx, "other")
	w.developer, _ = s.Roles().GetByName(ctx, "developer")
	w.writer, _ = s.Roles().GetByName(ctx, "writer")
	var err error
	if w.readers, _, err = s.Roles().CreateOwned(ctx, Role{Name: "demo-readers", OwnerAppID: w.demo.ID}, `["get_*"]`); err != nil {
		t.Fatal(err)
	}
	return w
}

// TestPublishNamesTheSecretsThatWent pins what a publish reports of the
// credential rows its removals deleted, on both drivers: each stored secret
// once, by its server, its role and its scope, on the outcome of the role
// or the server it went with, and the people's own connections of a removed
// server as one number.
func TestPublishNamesTheSecretsThatWent(t *testing.T) {
	type went struct {
		secrets     []RemovedSecret
		connections int
	}
	cases := []struct {
		name string
		// setup stores the rows and answers the items of the publish.
		setup func(t *testing.T, s Store, w secretsWorld) []PlanItem
		want  map[ObjectRef]went
		// left is the number of credential rows the publish leaves.
		left int
	}{
		{
			name: "a role with a secret for two servers",
			setup: func(t *testing.T, s Store, w secretsWorld) []PlanItem {
				storeSecret(t, s, w.other, CredScopeRole, w.developer.ID)
				storeSecret(t, s, w.demo, CredScopeRole, w.developer.ID)
				storeSecret(t, s, w.demo, CredScopeRole, w.writer.ID)
				storeSecret(t, s, w.demo, CredScopeApp, w.demo.ID)
				storeSecret(t, s, w.demo, CredScopeUser, w.developer.ID)
				return []PlanItem{removal(kindRole, "developer")}
			},
			want: map[ObjectRef]went{{kindRole, "developer"}: {secrets: []RemovedSecret{
				{App: "demo", Role: "developer", Scope: CredScopeRole}, {App: "other", Role: "developer", Scope: CredScopeRole}}}},
			left: 3,
		},
		{
			name:  "a role with no secret",
			setup: func(*testing.T, Store, secretsWorld) []PlanItem { return []PlanItem{removal(kindRole, "developer")} },
			want:  map[ObjectRef]went{{kindRole, "developer"}: {}},
		},
		{
			name: "a server with a secret of every scope, and its owned role with one of its own",
			setup: func(t *testing.T, s Store, w secretsWorld) []PlanItem {
				storeSecret(t, s, w.demo, CredScopeRole, w.writer.ID)
				storeSecret(t, s, w.demo, CredScopeRole, w.developer.ID)
				storeSecret(t, s, w.demo, CredScopeRole, w.demo.AdminRoleID)
				storeSecret(t, s, w.demo, CredScopeRole, w.readers.ID)
				storeSecret(t, s, w.demo, CredScopeListing, w.demo.ID)
				storeSecret(t, s, w.demo, CredScopeApp, w.demo.ID)
				for i := range 7 {
					storeSecret(t, s, w.demo, CredScopeUser, fmt.Sprintf("u-%d", i))
				}
				storeSecret(t, s, w.other, CredScopeApp, w.other.ID)
				storeSecret(t, s, w.other, CredScopeUser, "u-1")
				return []PlanItem{removal(kindApp, "demo"), impliedRemoval("demo-readers")}
			},
			want: map[ObjectRef]went{
				{kindApp, "demo"}: {secrets: []RemovedSecret{
					{App: "demo", Scope: CredScopeApp}, {App: "demo", Scope: CredScopeListing},
					{App: "demo", Role: "developer", Scope: CredScopeRole}, {App: "demo", Role: "mcp-admin-demo", Scope: CredScopeRole},
					{App: "demo", Role: "writer", Scope: CredScopeRole}}, connections: 7},
				{kindRole, "demo-readers"}: {secrets: []RemovedSecret{{App: "demo", Role: "demo-readers", Scope: CredScopeRole}}},
			},
			left: 2,
		},
		{
			name: "a role and the server its secret is for, both removed in one draft",
			setup: func(t *testing.T, s Store, w secretsWorld) []PlanItem {
				storeSecret(t, s, w.demo, CredScopeRole, w.developer.ID)
				storeSecret(t, s, w.demo, CredScopeApp, w.demo.ID)
				return []PlanItem{removal(kindApp, "demo"), removal(kindRole, "developer"), impliedRemoval("demo-readers")}
			},
			want: map[ObjectRef]went{
				{kindApp, "demo"}:          {secrets: []RemovedSecret{{App: "demo", Scope: CredScopeApp}}},
				{kindRole, "developer"}:    {secrets: []RemovedSecret{{App: "demo", Role: "developer", Scope: CredScopeRole}}},
				{kindRole, "demo-readers"}: {},
			},
		},
		{
			name: "a server whose admin role holds a secret for another server",
			setup: func(t *testing.T, s Store, w secretsWorld) []PlanItem {
				storeSecret(t, s, w.other, CredScopeRole, w.demo.AdminRoleID)
				storeSecret(t, s, w.demo, CredScopeApp, w.demo.ID)
				return []PlanItem{removal(kindApp, "demo"), impliedRemoval("demo-readers")}
			},
			want: map[ObjectRef]went{
				{kindApp, "demo"}: {secrets: []RemovedSecret{{App: "demo", Scope: CredScopeApp},
					{App: "other", Role: "mcp-admin-demo", Scope: CredScopeRole}}},
				{kindRole, "demo-readers"}: {},
			},
		},
		{
			// An older release left the secret of a role it deleted, so no
			// role has the id any more.
			name: "a secret of a role that is gone is named by the role's id",
			setup: func(t *testing.T, s Store, w secretsWorld) []PlanItem {
				storeSecret(t, s, w.demo, CredScopeRole, "id-of-a-gone-role")
				return []PlanItem{removal(kindApp, "demo"), impliedRemoval("demo-readers")}
			},
			want: map[ObjectRef]went{
				{kindApp, "demo"}:          {secrets: []RemovedSecret{{App: "demo", Role: "id-of-a-gone-role", Scope: CredScopeRole}}},
				{kindRole, "demo-readers"}: {},
			},
		},
		{
			name: "a server published again under its name after secrets were stored on the removed one",
			setup: func(t *testing.T, s Store, w secretsWorld) []PlanItem {
				mustPublish(t, s, planOf(t, s, removal(kindApp, "demo"), impliedRemoval("demo-readers")))
				storeSecret(t, s, w.demo, CredScopeApp, w.demo.ID)
				storeSecret(t, s, w.demo, CredScopeRole, w.developer.ID)
				storeSecret(t, s, w.demo, CredScopeUser, "u-late")
				return []PlanItem{appPut("demo", manifestFor("demo", "https://elsewhere.example/mcp"))}
			},
			want: map[ObjectRef]went{{kindApp, "demo"}: {secrets: []RemovedSecret{{App: "demo", Scope: CredScopeApp},
				{App: "demo", Role: "developer", Scope: CredScopeRole}}, connections: 1}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				plan := planOf(t, s, tc.setup(t, s, seedSecretsWorld(t, s))...)
				res := mustPublish(t, s, plan)
				got := map[ObjectRef]went{}
				for _, o := range res.Items {
					got[o.Ref] = went{o.Secrets, o.Connections}
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("the outcomes name the secrets %+v, want %+v", got, tc.want)
				}
				var left int
				if err := s.(*sqlStore).queryRow(context.Background(), `SELECT COUNT(*) FROM credentials`).Scan(&left); err != nil || left != tc.left {
					t.Errorf("%d credential rows left, %v; want %d", left, err, tc.left)
				}
			})
		})
	}
}
