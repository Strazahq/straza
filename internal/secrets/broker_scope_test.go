package secrets

import (
	"context"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// TestBrokerAppScope pins the server's own secret: Set with no role stores
// one app-scoped row and rotates it in place, AppSecret prefers that row
// over every role row, and ForRole resolves the granting role's row, else
// the app row, else nothing, and never another role's row.
func TestBrokerAppScope(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	broker := NewBroker(st, testKEK(t))

	app, err := st.Apps().Create(ctx, store.App{Name: "scout-tools", RuntimeKind: "remote"})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := st.Roles().Create(ctx, store.Role{Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	ops, err := st.Roles().Create(ctx, store.Role{Name: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Set(ctx, app.ID, dev.ID, store.CredStatic, "dev-token"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Set(ctx, app.ID, ops.ID, store.CredStatic, "ops-token"); err != nil {
		t.Fatal(err)
	}

	// Before the app row exists the first role row serves health checks,
	// and a call whose granting role has no row resolves nothing.
	if s := broker.AppSecret(app.ID); s == nil || s.Value != "dev-token" {
		t.Errorf("app secret before the app row = %+v", s)
	}
	pick := func(phase string, cases []struct{ name, granting, want string }) {
		t.Helper()
		for _, tc := range cases {
			t.Run(phase+": "+tc.name, func(t *testing.T) {
				if got := forStatic(broker, app.ID, tc.granting); got != tc.want {
					t.Errorf("ForRole(%q) = %q, want %q", tc.granting, got, tc.want)
				}
			})
		}
	}
	pick("no app row", []struct{ name, granting, want string }{
		{"the granting role's row", "ops", "ops-token"},
		{"a granting role without a row answers nil, not another role's row", "finance", ""},
		{"an empty role answers nil, not the first role row by name", "", ""},
	})

	appRow, err := broker.Set(ctx, app.ID, "", store.CredStatic, "server-token")
	if err != nil {
		t.Fatal(err)
	}
	if appRow.Scope != store.CredScopeApp || appRow.OwnerID != app.ID || appRow.Kind != store.CredStatic {
		t.Fatalf("app row = %+v, want scope app owned by the app", appRow)
	}

	pick("with the app row", []struct{ name, granting, want string }{
		{"the granting role's row, though another sorts first", "ops", "ops-token"},
		{"the granting role's row", "dev", "dev-token"},
		{"a granting role without a row answers the app row, not another role's row", "finance", "server-token"},
		{"an empty role answers the app row", "", "server-token"},
	})
	if s := broker.AppSecret(app.ID); s == nil || s.Value != "server-token" || s.ID != appRow.ID {
		t.Errorf("app secret = %+v, want the app row", s)
	}

	// Rotation of the app row is in place.
	if _, err := broker.Set(ctx, app.ID, "", store.CredStatic, "server-token-2"); err != nil {
		t.Fatal(err)
	}
	if s := broker.AppSecret(app.ID); s == nil || s.Value != "server-token-2" {
		t.Errorf("rotated app secret = %+v", s)
	}
	creds, err := st.Credentials().ListByApp(ctx, app.ID)
	if err != nil || len(creds) != 3 {
		t.Fatalf("credential rows = %d err=%v, want 3 (two roles, one app row)", len(creds), err)
	}
	if s, _ := broker.ForRole("nonexistent-app", "", store.CredStatic); s != nil {
		t.Errorf("unknown app resolved %+v", s)
	}

	// The listing names every static row, app row first, with a fingerprint
	// of the plaintext and never the value.
	statics, err := broker.Statics(ctx, app.ID)
	if err != nil || len(statics) != 3 {
		t.Fatalf("statics = %+v err=%v, want 3 rows", statics, err)
	}
	if statics[0].Scope != store.CredScopeApp || statics[0].RoleID != "" || statics[0].Fingerprint != Fingerprint("server-token-2") {
		t.Errorf("app row listing = %+v", statics[0])
	}
	if statics[1].Scope != store.CredScopeRole || statics[1].RoleID != dev.ID || statics[1].Fingerprint != Fingerprint("dev-token") {
		t.Errorf("dev row listing = %+v", statics[1])
	}
	if len(Fingerprint("x")) != 4 {
		t.Errorf("fingerprint length = %d, want 4 hex characters", len(Fingerprint("x")))
	}

	// Removing the app row falls health checks back to the first role row;
	// removing a role row falls its sessions back to the app row or nothing.
	if _, err := broker.Remove(ctx, app.ID, ""); err != nil {
		t.Fatal(err)
	}
	if s := broker.AppSecret(app.ID); s == nil || s.Value != "dev-token" {
		t.Errorf("app secret after removing the app row = %+v", s)
	}
	if _, err := broker.Remove(ctx, app.ID, ""); err == nil {
		t.Error("removing an absent app row did not answer not found")
	}
	if _, err := broker.Remove(ctx, app.ID, dev.ID); err != nil {
		t.Fatal(err)
	}
	if s, _ := broker.ForRole(app.ID, "dev", store.CredStatic); s != nil {
		t.Errorf("dev resolved a secret after its row was removed: %+v", s)
	}
}
