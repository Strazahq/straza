package server

import (
	"context"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// TestGatewayRoleSecretPick pins, through the gateway's handler, which
// stored secret a call to a static rest server runs on for kim, who holds
// r1 with a secret of its own and r2 without one. A tool r1 reaches runs on
// r1's row, and its records name r1. A tool only r2 reaches is refused with
// the sentence that names r2 and never sent while the server has no row of
// its own, though r1's row exists. Once the server has its own row, that
// tool runs on it and r1's tool keeps r1's row.
func TestGatewayRoleSecretPick(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	api := newCallerAPI(t, map[string]string{"r1-secret": "r1", "server-secret": "the server"})
	kim := seedGatewayUser(t, app, "kim", "r1")
	r1, err := app.store.Roles().GetByName(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := app.store.Roles().Create(ctx, store.Role{Name: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: kim.ID, RoleID: r2.ID}); err != nil {
		t.Fatal(err)
	}
	app.resolver.Bump()
	const tools = "        - {name: one, access: read, description: Answers the caller., request: {method: GET, path: /one}}\n" +
		"        - {name: two, access: read, description: Answers the caller., request: {method: GET, path: /two}}\n" +
		"        - {name: three, access: read, description: Answers the caller., request: {method: GET, path: /three}}\n"
	mf, err := managerParse(t, restDoc("pick", api.URL, tools, petStatic))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.ToolBinding{
		{RoleID: r1.ID, AppID: row.ID, ToolMatcher: `["one", "three"]`},
		{RoleID: r2.ID, AppID: row.ID, ToolMatcher: `["two"]`},
	} {
		if _, err := app.store.ToolBindings().Create(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.refreshBindings(ctx); err != nil {
		t.Fatal(err)
	}
	catActivate(t, app, "pick-allow", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: pick-allow}
spec:
  match: {roles: [r1, r2]}
  rules:
    - id: pick-allow-all
      tools: [mcp.call]
      apps: [pick]
      effect: allow
`)
	catWaitRunning(t, app, "pick")
	r1Row, err := app.broker.Set(ctx, row.ID, r1.ID, store.CredStatic, "r1-secret")
	if err != nil {
		t.Fatal(err)
	}
	kimTok := sessionToken(t, base, "kim")

	runCallerRows(t, app, base, "pick", api, []callerRow{
		{name: "r1's tool", tok: kimTok, user: kim.ID, tool: "one", source: "shared", credID: r1Row.ID, outcome: "ok", status: 200, text: "caller r1", hits: 1},
		{name: "r2's tool with no row for r2 or the server", tok: kimTok, user: kim.ID, tool: "two",
			deny: "app pick requires a credential, and none is stored for the server or for the role r2, which lets you call this tool. " +
				"An administrator sets one with strazactl apps secret set pick, which asks for the value at a hidden prompt, or adds --role r2 to set it for that role alone"},
	})
	serverRow, err := app.broker.Set(ctx, row.ID, "", store.CredStatic, "server-secret")
	if err != nil {
		t.Fatal(err)
	}
	runCallerRows(t, app, base, "pick", api, []callerRow{
		{name: "r2's tool with a server row", tok: kimTok, user: kim.ID, tool: "two", source: "shared", credID: serverRow.ID, outcome: "ok", status: 200, text: "caller the server", hits: 1},
		{name: "r1's tool with a server row", tok: kimTok, user: kim.ID, tool: "three", source: "shared", credID: r1Row.ID, outcome: "ok", status: 200, text: "caller r1", hits: 1},
	})
	for tool, role := range map[string]string{"one": "r1", "two": "r2", "three": "r1"} {
		for _, d := range awaitMCPRecords(t, app, 1, isAllow(tool)) {
			if d["role"] != role {
				t.Errorf("the allow record of %s names the role %v, want %s", tool, d["role"], role)
			}
		}
	}
	deny := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["toolName"] == "two" && d["effect"] == "deny" })[0]
	if deny["role"] != "r2" {
		t.Errorf("the deny record of two names the role %v, want r2", deny["role"])
	}
}
