package server

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// goneValue is the value of every secret these tests store.
const goneValue = "not-a-real-secret"

// goneRecords renders the records of the newest published draft that tell of
// a secret, a role or a server that went, in order, and checks that each of
// them names the draft and its publisher kim.
func goneRecords(t *testing.T, f *draftsFixture) []string {
	t.Helper()
	d, _ := f.newestDraft(t)
	var out []string
	for _, ev := range adminAuditEvents(t, f.app) {
		action, _ := ev["action"].(string)
		if ev["draft"] != fmt.Sprint(d.ID) || !slices.Contains([]string{"apps.secret.remove", "roles.delete", "apps.remove", "apps.install"}, action) {
			continue
		}
		if ev["actor"] != "kim" {
			t.Errorf("the record %v names the actor %v, want kim", ev, ev["actor"])
		}
		line := action
		for _, key := range []string{"app", "role", "scope", "reason", "connectionsRemoved"} {
			if v, ok := ev[key]; ok {
				line += fmt.Sprintf(" %s=%v", key, v)
			}
		}
		out = append(out, line)
	}
	return out
}

// setSecret stores goneValue for the server, or for role on it.
func setSecret(t *testing.T, f *draftsFixture, app store.App, roleID string) {
	t.Helper()
	if _, err := f.app.broker.Set(context.Background(), app.ID, roleID, store.CredStatic, goneValue); err != nil {
		t.Fatal(err)
	}
}

// TestRemovedSecretsAreRecorded pins the records of the stored secrets that
// go with a role or a server, over the direct routes and over a published
// draft: one apps.secret.remove for each secret with its server, its role
// and why it went, all before the record of the role or the server it went
// with, the people's own connections as one number on apps.remove, and no
// value and no sealed text in any record.
func TestRemovedSecretsAreRecorded(t *testing.T) {
	t.Parallel()
	remove := func(path string) func(t *testing.T, f *draftsFixture) {
		return func(t *testing.T, f *draftsFixture) {
			if code := adminReq(t, http.MethodDelete, f.base+path, f.root, nil, nil); code != http.StatusOK {
				t.Fatalf("DELETE %s = %d", path, code)
			}
		}
	}
	adminGone := []string{"roles.delete role=mcp-admin-jira reason=removed with the server jira"}
	cases := []struct {
		name string
		// setup stores the secrets, and publish removes what holds them.
		setup   func(t *testing.T, f *draftsFixture)
		publish func(t *testing.T, f *draftsFixture)
		want    []string
	}{
		{
			name: "a role with a secret for two servers",
			setup: func(t *testing.T, f *draftsFixture) {
				gone, kept := mkRole(t, f, "gone", store.RoleKindBusiness), mkRole(t, f, "kept", store.RoleKindBusiness)
				setSecret(t, f, f.jira, gone.ID)
				setSecret(t, f, f.github, gone.ID)
				setSecret(t, f, f.github, kept.ID)
				setSecret(t, f, f.github, "")
			},
			publish: func(t *testing.T, f *draftsFixture) {
				gone, err := f.app.store.Roles().GetByName(context.Background(), "gone")
				if err != nil {
					t.Fatal(err)
				}
				remove("/v1/admin/roles/"+gone.ID)(t, f)
			},
			want: []string{"apps.secret.remove app=github role=gone reason=role deleted", "apps.secret.remove app=jira role=gone reason=role deleted",
				"roles.delete role=gone"},
		},
		{
			name:    "a server with no secret and no connection",
			setup:   func(*testing.T, *draftsFixture) {},
			publish: remove("/v1/admin/apps/jira"),
			want:    append(slices.Clone(adminGone), "apps.remove app=jira"),
		},
		{
			name: "a server with a secret of every scope",
			setup: func(t *testing.T, f *draftsFixture) {
				setSecret(t, f, f.jira, "")
				setSecret(t, f, f.jira, mkRole(t, f, "devs", store.RoleKindBusiness).ID)
				setSecret(t, f, f.jira, mkOwnedRole(t, f, "jira-readers", f.jira).ID)
				setSecret(t, f, f.jira, f.jira.AdminRoleID)
				if _, err := f.app.broker.SetListing(context.Background(), f.jira.ID, goneValue); err != nil {
					t.Fatal(err)
				}
				for i := range 5 {
					u := mkHuman(t, f.app, fmt.Sprintf("person-%d", i), "kept-out")
					if _, err := f.app.broker.SetToken(context.Background(), f.jira.ID, u.ID, goneValue, secrets.GrantMeta{}); err != nil {
						t.Fatal(err)
					}
				}
			},
			publish: remove("/v1/admin/apps/jira"),
			want: []string{
				"apps.secret.remove app=jira role= reason=server removed",
				"apps.secret.remove app=jira role= scope=listing reason=server removed",
				"apps.secret.remove app=jira role=devs reason=server removed",
				"apps.secret.remove app=jira role=mcp-admin-jira reason=server removed",
				adminGone[0],
				"apps.secret.remove app=jira role=jira-readers reason=server removed",
				"roles.delete role=jira-readers reason=removed with the server jira",
				"apps.remove app=jira connectionsRemoved=5",
			},
		},
		{
			name: "a role and its server in one draft",
			setup: func(t *testing.T, f *draftsFixture) {
				setSecret(t, f, f.jira, "")
				setSecret(t, f, f.jira, mkRole(t, f, "gone", store.RoleKindBusiness).ID)
			},
			publish: func(t *testing.T, f *draftsFixture) {
				a := f.create(t, f.root, removalDoc("App", "jira"), removalDoc("Role", "gone"))
				if code, p := f.publishAll(t, f.root, a.Draft.ID); code != http.StatusOK {
					t.Fatalf("publish = %d %q", code, p.Error)
				}
			},
			want: []string{
				"apps.secret.remove app=jira role= reason=server removed", adminGone[0], "apps.remove app=jira",
				"apps.secret.remove app=jira role=gone reason=role deleted", "roles.delete role=gone",
			},
		},
		{
			name: "a server published again under the name of a removed one that got a secret since",
			setup: func(t *testing.T, f *draftsFixture) {
				remove("/v1/admin/apps/jira")(t, f)
				for scope, owner := range map[string]string{store.CredScopeApp: f.jira.ID, store.CredScopeUser: "u-late"} {
					if _, err := f.app.store.Credentials().Create(context.Background(), store.Credential{AppID: f.jira.ID, Scope: scope,
						OwnerID: owner, Kind: store.CredStatic, EncPayload: []byte("sealed " + goneValue)}); err != nil {
						t.Fatal(err)
					}
				}
			},
			publish: func(t *testing.T, f *draftsFixture) {
				a := f.create(t, f.root, draftApp("jira", "https://elsewhere.example/mcp", "The Jira server."))
				if code, p := f.publishAll(t, f.root, a.Draft.ID); code != http.StatusOK {
					t.Fatalf("publish = %d %q", code, p.Error)
				}
			},
			want: []string{"apps.secret.remove app=jira role= reason=server removed", "apps.install app=jira"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDraftsFixture(t, nil)
			mkRole(t, f, "kept-out", store.RoleKindBusiness)
			tc.setup(t, f)
			var sealed []string
			for _, app := range []store.App{f.jira, f.github} {
				rows, err := f.app.store.Credentials().ListByApp(context.Background(), app.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range rows {
					sealed = append(sealed, base64.StdEncoding.EncodeToString(c.EncPayload), string(c.EncPayload))
				}
			}
			tc.publish(t, f)
			if got := goneRecords(t, f); !slices.Equal(got, tc.want) {
				t.Errorf("the publish recorded\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			for _, ev := range adminAuditEvents(t, f.app) {
				raw, _ := json.Marshal(ev)
				for _, secret := range append(sealed, goneValue) {
					if strings.Contains(string(raw), secret) {
						t.Fatalf("a record carries a secret or its sealed text: %s", raw)
					}
				}
			}
		})
	}
}

// TestRefusedRemovalRecordsNoSecret pins that a publish that the database
// refuses at its last write, after the secrets were deleted and the records
// written, leaves the secrets stored and no record of them.
func TestRefusedRemovalRecordsNoSecret(t *testing.T) {
	t.Parallel()
	f := newDraftsFixture(t, nil)
	setSecret(t, f, f.jira, "")
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(f.app.cfg.SQLitePath()))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER refuse_publish BEFORE UPDATE OF state ON drafts WHEN NEW.state = 'published'
		BEGIN SELECT RAISE(ABORT, 'the test refuses the publish'); END`); err != nil {
		t.Fatal(err)
	}
	before := len(adminAuditEvents(t, f.app))
	if code := adminReq(t, http.MethodDelete, f.base+"/v1/admin/apps/jira", f.root, nil, nil); code < 500 {
		t.Fatalf("the removal answered %d, want the database's refusal", code)
	}
	for _, ev := range adminAuditEvents(t, f.app)[before:] {
		if ev["action"] == "apps.secret.remove" || ev["action"] == "apps.remove" {
			t.Errorf("the refused publish recorded %v", ev)
		}
	}
	if rows, err := f.app.store.Credentials().ListByApp(context.Background(), f.jira.ID); err != nil || len(rows) != 1 {
		t.Errorf("%d secrets of jira are stored after the refused removal, %v; want the one", len(rows), err)
	}
}
