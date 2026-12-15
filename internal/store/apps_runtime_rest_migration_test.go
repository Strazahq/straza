package store

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// TestAppsRuntimeRestMigration pins migration 54 on both drivers. At 54 a
// server of the runtime kind rest is stored. The move down deletes every
// rest server, a removed one included, with the rows that hang on it: its
// access rows, its credential rows, its object list and objects, its admin
// role and the roles it owns, with their memberships, edges and pack
// bindings. A remote server and its rows stay as they were, and so does a
// role that only held access on the rest server. Below 54 a rest row is
// refused, at 54 again it is stored, and the other checks, keys and
// defaults of the table hold on both sides.
func TestAppsRuntimeRestMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 54 {
			t.Fatalf("newest migration = %d, want 54 or later", head)
		}
		for v := head; v > 54; v-- {
			if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
				t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
			}
		}

		ada, err := s.Users().Create(ctx, User{Username: "ada@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		lead, err := s.Roles().Create(ctx, Role{Name: "lead"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sq.exec(ctx, `INSERT INTO knowledge_packs (id, name, created_at, updated_at) VALUES ($1, $2, $3, $4)`,
			"pack-1", "runbook", sq.tArg(now()), sq.tArg(now())); err != nil {
			t.Fatal(err)
		}

		// server is what one kind's seed stores: the server, a removed
		// server of the same kind, a role the server owns and a role that
		// holds access on it.
		type server struct {
			app, gone   App
			owned, user Role
		}
		seed := func(kind string) server {
			t.Helper()
			var sv server
			var err error
			sv.app, err = s.Apps().Create(ctx, App{Name: kind + "-api", Version: "1.0.0", RuntimeKind: kind,
				Manifest: `{"straza":{"runtime":{"kind":"` + kind + `"}}}`, Source: AppSourceAPI})
			if err != nil {
				t.Fatalf("store a %s server at 54: %v", kind, err)
			}
			if sv.owned, _, err = s.Roles().CreateOwned(ctx, Role{Name: kind + "-readers", OwnerAppID: sv.app.ID}, `["get_*"]`); err != nil {
				t.Fatal(err)
			}
			if sv.user, err = s.Roles().Create(ctx, Role{Name: kind + "-users"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ToolBindings().Create(ctx, ToolBinding{RoleID: sv.user.ID, AppID: sv.app.ID, ToolMatcher: `["*"]`}); err != nil {
				t.Fatal(err)
			}
			mustCred(t, s, Credential{AppID: sv.app.ID, Scope: CredScopeApp, OwnerID: sv.app.ID, Kind: "static"})
			ol, t0 := s.ObjectLists(), now()
			if err := ol.Ensure(ctx, sv.app.ID, "repo", "h1", t0); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := ol.Claim(ctx, sv.app.ID, "pod-a", t0, t0.Add(time.Minute)); err != nil || !ok {
				t.Fatalf("claim = %v, %v", ok, err)
			}
			if _, err := ol.Replace(ctx, sv.app.ID, "pod-a", "h1", "l1", []ListedObject{{ID: "1", Value: "org/" + kind, Attributes: "{}"}},
				Listing{Outcome: ObjectsOK, At: t0, Due: t0}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Roles().Assign(ctx, RoleAssignment{SubjectKind: SubjectUser, SubjectID: ada.ID, RoleID: sv.app.AdminRoleID}); err != nil {
				t.Fatal(err)
			}
			if err := s.Roles().AddImplication(ctx, lead.ID, sv.owned.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := sq.exec(ctx, `INSERT INTO pack_bindings (role_id, pack_id) VALUES ($1, $2)`, sv.app.AdminRoleID, "pack-1"); err != nil {
				t.Fatal(err)
			}
			if sv.gone, err = s.Apps().Create(ctx, App{Name: kind + "-old", RuntimeKind: kind}); err != nil {
				t.Fatalf("store a second %s server at 54: %v", kind, err)
			}
			if err := s.Apps().SoftDelete(ctx, sv.gone.ID); err != nil {
				t.Fatal(err)
			}
			// The row is compared as the store reads it back, not as Create
			// answered it.
			if sv.app, err = s.Apps().GetByID(ctx, sv.app.ID); err != nil {
				t.Fatal(err)
			}
			return sv
		}
		rest, remote := seed("rest"), seed("remote")

		count := func(query string, arg string) int {
			t.Helper()
			var n int
			if err := sq.queryRow(ctx, query, arg).Scan(&n); err != nil {
				t.Fatalf("%s with %s: %v", query, arg, err)
			}
			return n
		}
		// keysClean answers the first row PRAGMA foreign_key_check names on
		// SQLite, and "" when there is none or the store is Postgres, whose
		// keys are enforced on every write.
		keysClean := func() string {
			t.Helper()
			if sq.d != dialectSQLite {
				return ""
			}
			rows, err := sq.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			if !rows.Next() {
				return ""
			}
			var table, rowid, parent, fkid any
			_ = rows.Scan(&table, &rowid, &parent, &fkid)
			return fmt.Sprintf("table %v row %v -> %v", table, rowid, parent)
		}
		indexQuery := `SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'apps' AND indexname = $1`
		if sq.d == dialectSQLite {
			indexQuery = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'apps' AND name = $1`
		}
		// writes stores servers at a version and wants each refused or kept.
		// An empty name is made from the kind and the version.
		writes := []struct {
			at                         uint
			name, kind, status, source string
			ok                         bool
		}{
			{at: 53, kind: "rest", ok: false},
			{at: 53, kind: "remote", ok: true},
			{at: 53, kind: "oci", ok: true},
			{at: 53, kind: "command", ok: true},
			{at: 53, kind: "bogus", ok: false},
			{at: 53, kind: "remote", status: "asleep", ok: false},
			{at: 53, kind: "remote", source: "bogus", ok: false},
			{at: 53, name: "remote-api", kind: "remote", ok: false},
			{at: 54, kind: "rest", ok: true},
			{at: 54, kind: "bogus", ok: false},
			{at: 54, kind: "remote", status: "asleep", ok: false},
			{at: 54, kind: "remote", source: "bogus", ok: false},
			{at: 54, name: "remote-api", kind: "remote", ok: false},
		}
		write := func(at uint) {
			t.Helper()
			for i, w := range writes {
				if w.at != at {
					continue
				}
				name := w.name
				if name == "" {
					name = fmt.Sprintf("w%d-%s-%d", i, w.kind, at)
				}
				_, err := s.Apps().Create(ctx, App{Name: name, RuntimeKind: w.kind, Status: w.status, Source: w.source})
				if got := err == nil; got != w.ok {
					t.Errorf("at %d, a server named %s of kind %q, status %q and source %q stored = %v (%v), want %v",
						at, name, w.kind, w.status, w.source, got, err, w.ok)
				}
			}
		}
		// defaults inserts a row that names only the columns with no default
		// and wants every other column at its default.
		defaults := func(at uint) {
			t.Helper()
			id := fmt.Sprintf("raw-%d", at)
			if _, err := sq.exec(ctx, `INSERT INTO apps (id, name, runtime_kind, created_at, updated_at) VALUES ($1, $2, 'remote', $3, $4)`,
				id, id, sq.tArg(now()), sq.tArg(now())); err != nil {
				t.Fatalf("at %d, a row with its defaults: %v", at, err)
			}
			var version, manifest, status, source string
			var admin sql.NullString
			var gone bool
			if err := sq.queryRow(ctx, `SELECT version, manifest, status, source, admin_role_id, deleted_at IS NOT NULL FROM apps WHERE id = $1`, id).
				Scan(&version, &manifest, &status, &source, &admin, &gone); err != nil {
				t.Fatal(err)
			}
			if version != "" || manifest != "{}" || status != "pending" || source != "api" || admin.Valid || gone {
				t.Errorf("at %d, the defaults read %q, %q, %q, %q, %+v, deleted %v; want '', {}, pending, api, NULL, not deleted",
					at, version, manifest, status, source, admin, gone)
			}
		}

		if got, err := sq.MigrateTo(ctx, 53); err != nil || got != 53 {
			t.Fatalf("MigrateTo(53) = %d, %v", got, err)
		}
		app := func(sv server) string { return sv.app.ID }
		admin := func(sv server) string { return sv.app.AdminRoleID }
		owned := func(sv server) string { return sv.owned.ID }
		user := func(sv server) string { return sv.user.ID }
		checks := []struct {
			what         string
			query        string
			arg          func(sv server) string
			rest, remote int
		}{
			{"the server", `SELECT COUNT(*) FROM apps WHERE id = $1`, app, 0, 1},
			{"the removed server", `SELECT COUNT(*) FROM apps WHERE id = $1 AND deleted_at IS NOT NULL`,
				func(sv server) string { return sv.gone.ID }, 0, 1},
			{"the removed server's admin role", `SELECT COUNT(*) FROM roles WHERE id = $1`,
				func(sv server) string { return sv.gone.AdminRoleID }, 0, 1},
			{"the access rows on the server", `SELECT COUNT(*) FROM tool_bindings WHERE app_id = $1`, app, 0, 2},
			{"the credential rows", `SELECT COUNT(*) FROM credentials WHERE app_id = $1`, app, 0, 1},
			{"the object list", `SELECT COUNT(*) FROM object_lists WHERE app_id = $1`, app, 0, 1},
			{"the objects", `SELECT COUNT(*) FROM objects WHERE app_id = $1`, app, 0, 1},
			{"the admin role", `SELECT COUNT(*) FROM roles WHERE id = $1`, admin, 0, 1},
			{"the admin role's memberships", `SELECT COUNT(*) FROM role_assignments WHERE role_id = $1`, admin, 0, 1},
			{"the admin role's pack bindings", `SELECT COUNT(*) FROM pack_bindings WHERE role_id = $1`, admin, 0, 1},
			{"the owned role", `SELECT COUNT(*) FROM roles WHERE id = $1`, owned, 0, 1},
			{"the owned role's access row", `SELECT COUNT(*) FROM tool_bindings WHERE role_id = $1`, owned, 0, 1},
			{"the edge to the owned role", `SELECT COUNT(*) FROM role_implications WHERE implies_role_id = $1`, owned, 0, 1},
			{"the role with access", `SELECT COUNT(*) FROM roles WHERE id = $1`, user, 1, 1},
			{"the role with access, its access row", `SELECT COUNT(*) FROM tool_bindings WHERE role_id = $1`, user, 0, 1},
			{"the role that implies the owned role", `SELECT COUNT(*) FROM roles WHERE id = $1`,
				func(server) string { return lead.ID }, 1, 1},
			{"the member", `SELECT COUNT(*) FROM users WHERE id = $1`, func(server) string { return ada.ID }, 1, 1},
		}
		for _, c := range checks {
			for _, k := range []struct {
				kind string
				sv   server
				want int
			}{{"rest", rest, c.rest}, {"remote", remote, c.remote}} {
				if got := count(c.query, c.arg(k.sv)); got != k.want {
					t.Errorf("after the move down, %s of the %s server: %d rows, want %d", c.what, k.kind, got, k.want)
				}
			}
		}
		if got, err := s.Apps().GetByID(ctx, remote.app.ID); err != nil || got != remote.app {
			t.Errorf("the remote server after the move down = %+v, %v; want %+v", got, err, remote.app)
		}
		if bad := keysClean(); bad != "" {
			t.Errorf("after the move down, foreign_key_check names %s", bad)
		}
		if n := count(indexQuery, "idx_apps_admin_role"); n != 1 {
			t.Errorf("after the move down, idx_apps_admin_role found %d times, want 1", n)
		}
		write(53)
		defaults(53)

		if got, err := sq.MigrateTo(ctx, 54); err != nil || got != 54 {
			t.Fatalf("MigrateTo(54) = %d, %v", got, err)
		}
		if got, err := s.Apps().GetByID(ctx, remote.app.ID); err != nil || got != remote.app {
			t.Errorf("the remote server after the move up = %+v, %v; want %+v", got, err, remote.app)
		}
		if bad := keysClean(); bad != "" {
			t.Errorf("after the move up, foreign_key_check names %s", bad)
		}
		if n := count(indexQuery, "idx_apps_admin_role"); n != 1 {
			t.Errorf("after the move up, idx_apps_admin_role found %d times, want 1", n)
		}
		write(54)
		defaults(54)
		if head > 54 {
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(head) again = %d, %v", got, err)
			}
		}
	})
}
