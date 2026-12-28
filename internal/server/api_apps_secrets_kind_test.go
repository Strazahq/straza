package server

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// TestDelegatedAdminCannotSendAClientSecret: a rest server got its own token
// with a stored client secret. A holder of the full apps grant moves it to
// each caller's own token with agents own, which sends no stored secret.
// The server's delegated admin then sets agents to shared. That change must
// not make Straza send the client secret, stored for the token address, to
// the API in a header for every agent.
func TestDelegatedAdminCannotSendAClientSecret(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	mkHuman(t, app, "max", MCPAdminRole)
	maxTok := loginDeviceFlow(t, base, "max", "hunter2!")
	post := func(bearer, doc string) (int, string) {
		t.Helper()
		code, raw, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps", bearer, "application/yaml", []byte(doc))
		return code, string(raw)
	}
	if code, raw := post(maxTok, restDoc("petstore", petBase, petList, petToken)); code != http.StatusCreated {
		t.Fatalf("max installs petstore = %d %s", code, raw)
	}
	row, err := app.store.Apps().GetByName(ctx, "petstore")
	if err != nil {
		t.Fatal(err)
	}
	adminRole, err := app.store.Roles().GetByID(ctx, row.AdminRoleID)
	if err != nil {
		t.Fatal(err)
	}
	mkHuman(t, app, "erin", adminRole.Name)
	erinTok := loginDeviceFlow(t, base, "erin", "hunter2!")

	const clientSecret = "client-secret-of-the-token-address"
	if _, err := app.broker.Set(ctx, row.ID, "", store.CredServiceToken, clientSecret); err != nil {
		t.Fatal(err)
	}
	if code, raw := post(maxTok, restDoc("petstore", petBase, petList, petTok+"    agents: own\n")); code != http.StatusCreated {
		t.Fatalf("max moves petstore to each caller's own token = %d %s", code, raw)
	}
	code, raw := post(erinTok, restDoc("petstore", petBase, petList, petTok+"    agents: shared\n"))
	t.Logf("erin sets agents to shared = %d %s", code, raw)

	got, err := app.manager.Credential(ctx, "petstore", manager.Caller{UserID: "agent-joe", User: "joe", Agent: true, GrantingRole: "dev"})
	if err == nil && got.Secret != nil && got.Secret.Value == clientSecret {
		t.Errorf("after the delegated admin's change (HTTP %d) an agent's call resolves the client secret that was stored for the token address, source %s, so Straza sends it to the API in a header",
			code, got.Source)
	}
}

// TestDelegatedAdminStaticAfterNone is the same path without a caller kind:
// the holder of the full apps grant moves the server to no credential, and
// the delegated admin then sets the kind static. A call must still not
// resolve the client secret stored for the token address.
func TestDelegatedAdminStaticAfterNone(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	mkHuman(t, app, "max", MCPAdminRole)
	maxTok := loginDeviceFlow(t, base, "max", "hunter2!")
	post := func(bearer, doc string) (int, string) {
		t.Helper()
		code, raw, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps", bearer, "application/yaml", []byte(doc))
		return code, string(raw)
	}
	if code, raw := post(maxTok, restDoc("petstore", petBase, petList, petToken)); code != http.StatusCreated {
		t.Fatalf("max installs petstore = %d %s", code, raw)
	}
	row, err := app.store.Apps().GetByName(ctx, "petstore")
	if err != nil {
		t.Fatal(err)
	}
	adminRole, err := app.store.Roles().GetByID(ctx, row.AdminRoleID)
	if err != nil {
		t.Fatal(err)
	}
	mkHuman(t, app, "erin", adminRole.Name)
	erinTok := loginDeviceFlow(t, base, "erin", "hunter2!")
	const clientSecret = "client-secret-of-the-token-address"
	if _, err := app.broker.Set(ctx, row.ID, "", store.CredServiceToken, clientSecret); err != nil {
		t.Fatal(err)
	}
	if code, raw := post(maxTok, restDoc("petstore", petBase, petList, "")); code != http.StatusCreated {
		t.Fatalf("max moves petstore to no credential = %d %s", code, raw)
	}
	code, raw := post(erinTok, restDoc("petstore", petBase, petList, petStatic))
	t.Logf("erin sets the kind static = %d %s", code, raw)
	got, err := app.manager.Credential(ctx, "petstore", manager.Caller{UserID: "u-ann", User: "ann", GrantingRole: "dev"})
	if err == nil && got.Secret != nil && got.Secret.Value == clientSecret {
		t.Errorf("after the delegated admin's change (HTTP %d) a call resolves the client secret that was stored for the token address, source %s", code, got.Source)
	}
}

// TestGatewayRowOfAnotherKind pins, through the gateway's handler, the calls
// of ann to a static rest server whose stored rows were saved for a token
// address: the row of r1, which lets her call one, and the server's own
// row, which two runs on, since r2 holds none. Each call is refused with the
// sentence that names its row, nothing reaches the API, and each refusal
// leaves exactly one deny record with ann, the tool, the granting role, the
// allowing rule and the sentence. Stored again through the set route, the
// server's row is saved for kind static, the list says so, and two runs on
// it while r1's row stays as it was.
func TestGatewayRowOfAnotherKind(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	kimTok := loginDeviceFlow(t, base, "kim", "hunter2!")
	api := newCallerAPI(t, map[string]string{"the stored secret of pick": "the server"})
	ann := seedGatewayUser(t, app, "ann", "r1")
	r1, err := app.store.Roles().GetByName(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := app.store.Roles().Create(ctx, store.Role{Name: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: ann.ID, RoleID: r2.ID}); err != nil {
		t.Fatal(err)
	}
	app.resolver.Bump()
	const tools = "        - {name: one, access: read, description: Answers the caller., request: {method: GET, path: /one}}\n" +
		"        - {name: two, access: read, description: Answers the caller., request: {method: GET, path: /two}}\n"
	mf, err := managerParse(t, restDoc("pick", api.URL, tools, petStatic))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.ToolBinding{
		{RoleID: r1.ID, AppID: row.ID, ToolMatcher: `["one"]`},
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
	for roleID, value := range map[string]string{r1.ID: "the client secret of r1", "": "the client secret of pick"} {
		if _, err := app.broker.Set(ctx, row.ID, roleID, store.CredServiceToken, value); err != nil {
			t.Fatal(err)
		}
	}
	annTok := sessionToken(t, base, "ann")

	runCallerRows(t, app, base, "pick", api, []callerRow{
		{name: "r1's tool on r1's row", tok: annTok, user: ann.ID, tool: "one",
			deny: "MCP server pick sends a stored secret, and the one stored for the role r1, which lets you call this tool, was saved for the server's own token, so Straza does not send it. " +
				"An administrator stores it again with strazactl apps secret set pick --role r1, which asks for the value at a hidden prompt"},
		{name: "r2's tool on the server's row", tok: annTok, user: ann.ID, tool: "two",
			deny: "MCP server pick sends a stored secret, and the one stored for the server was saved for the server's own token, so Straza does not send it. " +
				"An administrator stores it again with strazactl apps secret set pick, which asks for the value at a hidden prompt"},
	})
	for tool, role := range map[string]string{"one": "r1", "two": "r2"} {
		deny := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["toolName"] == tool && d["effect"] == "deny" })[0]
		if deny["role"] != role || deny["app"] != "pick" {
			t.Errorf("the deny record of %s = %v, want the role %s and the server pick", tool, deny, role)
		}
	}

	var set map[string]any
	if code := adminReq(t, http.MethodPost, base+"/v1/admin/apps/pick/secrets", kimTok, map[string]any{"value": "the stored secret of pick"}, &set); code != http.StatusCreated {
		t.Fatalf("storing the server's secret again = %d %v", code, set)
	}
	var list []map[string]any
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps/pick/secrets", kimTok, nil, &list); code != http.StatusOK {
		t.Fatalf("listing the secrets = %d %v", code, list)
	}
	kinds := map[string]any{}
	for _, s := range list {
		kinds[s["scope"].(string)+" "+s["role"].(string)] = s["kind"]
	}
	if want := map[string]any{"app ": store.CredStatic, "role r1": store.CredServiceToken}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("the listed kinds = %v, want %v", kinds, want)
	}
	runCallerRows(t, app, base, "pick", api, []callerRow{
		{name: "r2's tool on the server's row stored again", tok: annTok, user: ann.ID, tool: "two", source: "shared", credID: set["id"].(string),
			outcome: "ok", status: 200, text: "caller the server", hits: 1},
	})
}
