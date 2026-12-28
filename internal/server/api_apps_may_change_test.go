package server

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// pinnedServer is the App document of the remote server name at url, which
// pins repos, so a role may cover every one of them.
func pinnedServer(name, url, description string) string {
	return draftApp(name, url, description) + "  objects:\n    type: repo\n    list: {tool: repo_list}\n    tools:\n      pr_create: {argument: repo}\n"
}

// TestMayChangeIsWhatTheChangeRouteAnswers pins may_change and
// may_cover_every of the servers list against the routes, with
// admin.serverAdminsCoverEvery on and off. For every kind of caller, a row
// reads may_change true exactly when POST /v1/admin/apps takes that
// caller's change of the server, and false when it answers 403. It reads
// may_cover_every true exactly when the caller can give a role of the
// server every object: by making the role, or by giving a role with no row
// its access row. A caller whose list
// leaves a server out, or who may not read the list, is refused the change
// too, but for an admin API token that may write servers and not read them.
// The fingerprint is answered on exactly the rows that read true, because it
// is made of the manifest unmasked and would confirm a guess at a value the
// row masks.
func TestMayChangeIsWhatTheChangeRouteAnswers(t *testing.T) {
	t.Parallel()
	for name, setting := range map[string]bool{"server admins cover every": true, "only global admins cover every": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testMayChange(t, setting)
		})
	}
}

func testMayChange(t *testing.T, setting bool) {
	f := newDraftsFixture(t, nil, func(c *config.Config) {
		c.Admin.ServerAdminsCoverEvery = setting
		c.Admin.RoleAreas["auditors"] = []string{"apps:read", "audit:read"}
		c.Admin.RoleAreas["app-writers"] = []string{"apps:write"}
		c.Admin.RoleAreas["app-owners"] = []string{"apps:read", "apps:write"}
		c.Admin.RoleAreas["role-writers"] = []string{"identity:read", "identity:write"}
	})
	ctx := context.Background()
	// The address holds nothing Straza masks, so a server's own admin sends
	// it back as it is stored.
	servers := map[string]store.App{
		"github": putServer(t, f.app, pinnedServer("github", "https://api.github.example/mcp", "The GitHub server.")),
		"jira":   putServer(t, f.app, pinnedServer("jira", "https://jira.example/mcp", "The Jira server.")),
	}
	for _, name := range []string{"auditors", "app-writers", "app-owners", "role-writers"} {
		if _, err := f.app.store.Roles().Create(ctx, store.Role{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	githubAdmin := f.adminRole(t, f.github)
	team := mkRole(t, f, "github-team", store.RoleKindBusiness)
	minted, err := f.app.store.Roles().GetByName(ctx, githubAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.store.Roles().AddImplication(ctx, team.ID, minted.ID); err != nil {
		t.Fatal(err)
	}
	person := func(name string, roles ...string) string {
		mkHuman(t, f.app, name, roles...)
		return loginDeviceFlow(t, f.base, name, "hunter2!")
	}
	token := func(name, scope string) string {
		raw, _ := f.mintToken(t, name, scope)
		return raw
	}
	bot, err := f.app.store.Users().GetByUsername(ctx, "bot")
	if err != nil {
		t.Fatal(err)
	}
	grantAdmin(t, f.app, bot.ID)

	const yes, no, absent = "true", "false", "absent"
	for i, tc := range []struct {
		name, bearer string
		list         int
		// github and jira are may_change of each row, and whether the change
		// of a server the list leaves out is taken.
		github, jira string
		taken        bool
	}{
		{"root", f.root, http.StatusOK, yes, yes, false},
		{"root on a console session", f.console, http.StatusOK, yes, yes, false},
		{"the global MCP admin", person("gwen", MCPAdminRole), http.StatusOK, yes, yes, false},
		{"apps:read and apps:write", person("owen", "app-owners"), http.StatusOK, yes, yes, false},
		{"apps:write alone", person("will", "app-writers"), http.StatusOK, yes, yes, false},
		{"apps:read alone", person("rita", "auditors"), http.StatusOK, no, no, false},
		{"a server's own admin", f.erin, http.StatusOK, yes, absent, false},
		{"a server's own admin with apps:read", person("enid", githubAdmin, "auditors"), http.StatusOK, yes, no, false},
		{"the same through a business role that implies it", person("tess", "github-team", "auditors"), http.StatusOK, yes, no, false},
		{"identity:write with apps:read", f.nell, http.StatusOK, no, no, false},
		{"a server's own admin with identity:write", person("ivan", githubAdmin, "role-writers"), http.StatusOK, yes, absent, false},
		{"a delegated area other than servers", f.ada, http.StatusForbidden, absent, absent, false},
		{"no admin role", person("nora"), http.StatusForbidden, absent, absent, false},
		{"a token with full", token("all", "full"), http.StatusOK, yes, yes, false},
		{"a token with apps:read", token("reads", "apps:read"), http.StatusOK, no, no, false},
		{"a token with apps:read and identity:write", token("roles", "apps:read,identity:write"), http.StatusOK, no, no, false},
		{"a token with apps:read and apps:write", token("both", "apps:read,apps:write"), http.StatusOK, yes, yes, false},
		{"a token with apps:write", token("writes", "apps:write"), http.StatusForbidden, absent, absent, true},
		{"a token with the drafts scopes", token("drafts", "drafts:read,drafts:write"), http.StatusForbidden, absent, absent, false},
		{"an AI agent holding root", f.bot, http.StatusForbidden, absent, absent, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := map[string]map[string]any{}
			if tc.list == http.StatusOK {
				rows["github"], rows["jira"] = f.listed(t, tc.bearer, "github"), f.listed(t, tc.bearer, "jira")
			} else if code := adminReq(t, http.MethodGet, f.base+"/v1/admin/apps", tc.bearer, nil, nil); code != tc.list {
				t.Errorf("the list = %d, want %d", code, tc.list)
			}
			for _, server := range []struct{ name, url, want string }{
				{"github", "https://api.github.example/mcp", tc.github},
				{"jira", "https://jira.example/mcp", tc.jira},
			} {
				got := absent
				if row := rows[server.name]; row != nil {
					got = no
					if may, ok := row["may_change"].(bool); !ok {
						t.Errorf("%s carries may_change %v, want true or false", server.name, row["may_change"])
					} else if may {
						got = yes
					}
					if fp, ok := row["fingerprint"].(string); !ok || (fp != "") != (got == yes) {
						t.Errorf("%s carries the fingerprint %v beside may_change %s", server.name, row["fingerprint"], got)
					}
				}
				if got != server.want {
					t.Errorf("may_change of %s = %s, want %s", server.name, got, server.want)
				}
				if row := rows[server.name]; row != nil {
					if covers := f.coversEvery(t, tc.bearer, servers[server.name], i); row["may_cover_every"] != covers {
						t.Errorf("may_cover_every of %s = %v, and the routes answer %v", server.name, row["may_cover_every"], covers)
					}
				}
				doc := pinnedServer(server.name, server.url, "Changed by "+tc.name+".")
				code, answer := f.send(t, tc.bearer, directReq{method: http.MethodPost, path: "/v1/admin/apps", ctype: "application/yaml", body: []byte(doc)})
				want := http.StatusForbidden
				if server.want == yes || tc.taken {
					want = http.StatusCreated
				}
				if code != want {
					t.Errorf("the change of %s = %d %s, want %d", server.name, code, answer, want)
				}
			}
		})
	}
}

// coversEvery reports whether bearer can give a role of server every object
// of its pinned type: by making one, or by the access row of an owned role
// that has none. n keeps the names of the roles apart.
func (f *draftsFixture) coversEvery(t *testing.T, bearer string, server store.App, n int) bool {
	t.Helper()
	made := fmt.Sprintf("%s-made-%d", server.Name, n)
	every := map[string]any{"every": true}
	if code := adminReq(t, http.MethodPost, f.base+"/v1/admin/roles", bearer,
		map[string]any{"name": made, "server": server.Name, "tools": []string{"pr_create"}, "covers": every}, nil); code == http.StatusCreated {
		return true
	}
	bare := mkOwnedRole(t, f, fmt.Sprintf("%s-bare-%d", server.Name, n), server)
	return adminReq(t, http.MethodPost, f.base+"/v1/admin/apps/"+server.ID+"/bindings", bearer,
		map[string]any{"role": bare.Name, "tools": []string{"pr_create"}, "covers": every}, nil) == http.StatusCreated
}
