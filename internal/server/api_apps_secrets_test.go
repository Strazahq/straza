package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// withKeycloakProvider configures one oauth provider so oauth-kind manifests
// install in tests.
func withKeycloakProvider(c *config.Config) {
	c.OAuth.Providers = map[string]config.OAuthProvider{"keycloak": {
		ClientID: "straza", ClientSecret: "kc-client-secret-NEVER-LEAK",
		AuthURL: "http://kc/auth", TokenURL: "http://kc/token", Scopes: []string{"openid"},
	}}
}

// seedAccessRoles creates one role of every kind the secret and binding
// handlers refuse or accept: an application role, a business role and an
// approver role (the control-plane role exists from bootstrap).
func seedAccessRoles(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	for _, r := range []store.Role{
		{Name: "scout-role", Kind: store.RoleKindApplication},
		{Name: "biz", Kind: store.RoleKindBusiness},
		{Name: "sec-approvers", Kind: store.RoleKindApprover},
	} {
		if _, err := app.store.Roles().Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAppSecretsAPI pins the server's own secret on the wire: set without a
// role stores the app row, a role of the server stores its override, the
// kind and role refusals answer their pinned sentences, an application
// role with no access row or with the access row of another server is
// refused for kim and for echoapp's own admin erin alike, every refusal
// writes no record, the listing carries fingerprints and never a value,
// the two delete routes remove one row each, a role's row stored for a
// role of another server is still removed, and every write leaves one
// admin record with the actor.
func TestAppSecretsAPI(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, withKeycloakProvider)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	seedAccessRoles(t, app)
	up := startEchoUpstream(t)

	install := func(name, credential string) {
		t.Helper()
		mf := fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: %s}
server: {name: straza.test/%s, version: "1.0.0"}
straza:
  runtime:
    kind: remote
    remote: {url: %q}
%s`, name, name, up.URL, credential)
		if code := rawReq(t, "POST", base+"/v1/admin/apps", bearer, "application/yaml", []byte(mf), nil); code != http.StatusCreated {
			t.Fatalf("install %s = %d", name, code)
		}
	}
	install("echoapp", `
  credential:
    kind: static
    inject: {as: header, name: X-Demo-Key, template: "{{secret}}"}
`)
	install("noneapp", "")
	install("oauthapp", `
  credential:
    kind: oauth
    oauth: {provider: keycloak}
    inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}
`)

	// echoapp-callers reaches echoapp and oauthapp-callers oauthapp, and
	// scout-role reaches no server. erin administers echoapp alone.
	ctx := context.Background()
	echo, oauth := mustApp(t, app, "echoapp"), mustApp(t, app, "oauthapp")
	for _, server := range []store.App{echo, oauth} {
		role, err := app.store.Roles().Create(ctx, store.Role{Name: server.Name + "-callers", Kind: store.RoleKindApplication, OwnerAppID: server.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.store.ToolBindings().Create(ctx, store.ToolBinding{RoleID: role.ID, AppID: server.ID, ToolMatcher: `["*"]`}); err != nil {
			t.Fatal(err)
		}
	}
	echoAdmin, err := app.store.Roles().GetByID(ctx, echo.AdminRoleID)
	if err != nil {
		t.Fatal(err)
	}
	mkHuman(t, app, "erin", echoAdmin.Name)
	erin := loginDeviceFlow(t, base, "erin", "hunter2!")

	const value = "sk-demo-NEVER-LEAK-4711"
	set := func(appName, as string, body map[string]any) (int, map[string]any) {
		t.Helper()
		var out map[string]any
		code := adminReq(t, "POST", base+"/v1/admin/apps/"+appName+"/secrets", as, body, &out)
		return code, out
	}
	noAccess := func(role string) string {
		return "The secret was not stored. " + role + " gives no access to echoapp and no call there would read it. Store it for a role of echoapp."
	}
	cases := []struct {
		name     string
		app      string
		as       string
		body     map[string]any
		wantCode int
		wantErr  string
	}{
		{name: "server's own secret", app: "echoapp", body: map[string]any{"value": value}, wantCode: http.StatusCreated},
		{name: "a role of this server", app: "echoapp", body: map[string]any{"value": value + "-role", "role": "echoapp-callers"}, wantCode: http.StatusCreated},
		{name: "an application role with no access row refused", app: "echoapp", body: map[string]any{"value": value + "-role", "role": "scout-role"}, wantCode: http.StatusBadRequest,
			wantErr: noAccess("scout-role")},
		{name: "an application role of another server refused", app: "echoapp", body: map[string]any{"value": value + "-role", "role": "oauthapp-callers"}, wantCode: http.StatusBadRequest,
			wantErr: noAccess("oauthapp-callers")},
		{name: "an application role of another server refused for the server's own admin", app: "echoapp", as: erin,
			body: map[string]any{"value": value + "-role", "role": "oauthapp-callers"}, wantCode: http.StatusBadRequest, wantErr: noAccess("oauthapp-callers")},
		{name: "business role refused", app: "echoapp", body: map[string]any{"value": value, "role": "biz"}, wantCode: http.StatusBadRequest,
			wantErr: "business role: it composes application roles and reaches tools through them. Set the secret for an application role instead, or for the server itself."},
		{name: "approver role refused", app: "echoapp", body: map[string]any{"value": value, "role": "sec-approvers"}, wantCode: http.StatusBadRequest,
			wantErr: "approver role: it decides approval requests and cannot hold a secret"},
		{name: "control-plane role refused", app: "echoapp", body: map[string]any{"value": value, "role": "straza-admin"}, wantCode: http.StatusBadRequest,
			wantErr: "Straza role: it governs Straza itself and cannot hold a secret"},
		{name: "unknown role", app: "echoapp", body: map[string]any{"value": value, "role": "scout-rol"}, wantCode: http.StatusNotFound,
			wantErr: `role "scout-rol" does not exist. Pick one from strazactl roles list, or create one on its MCP server with strazactl roles create <server>-<word> --app <server> --tools <tool,...>.`},
		{name: "kind none refused", app: "noneapp", body: map[string]any{"value": value}, wantCode: http.StatusBadRequest,
			wantErr: "the MCP server noneapp declares no credential (credential.kind none), so a secret would never be used. Change the manifest's credential block first."},
		{name: "kind oauth refused", app: "oauthapp", body: map[string]any{"value": value}, wantCode: http.StatusBadRequest,
			wantErr: "the MCP server oauthapp uses each caller's own sign-in (credential.kind oauth) and lets no agent use a shared account (credential.agents own), so a static secret would never be used. Set credential.agents: shared in the manifest first."},
		{name: "value required", app: "echoapp", body: map[string]any{"role": "scout-role"}, wantCode: http.StatusBadRequest, wantErr: "value is required"},
	}
	every := func(map[string]any) bool { return true }
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			as := bearer
			if tc.as != "" {
				as = tc.as
			}
			since := outboxSince(t, app)
			code, out := set(tc.app, as, tc.body)
			if code != tc.wantCode {
				t.Fatalf("code = %d %v, want %d", code, out, tc.wantCode)
			}
			if tc.wantErr != "" && out["error"] != tc.wantErr {
				t.Errorf("error = %q\nwant %q", out["error"], tc.wantErr)
			}
			if records := append(since("straza.audit.admin", every), since("straza.apps.updated", every)...); code != http.StatusCreated && len(records) != 0 {
				t.Errorf("the refusal wrote the records %v, want none", records)
			}
			if code == http.StatusCreated {
				wantScope, wantRole := "app", ""
				if r, _ := tc.body["role"].(string); r != "" {
					wantScope, wantRole = "role", r
				}
				if out["scope"] != wantScope || out["role"] != wantRole || out["fingerprint"] != secrets.Fingerprint(tc.body["value"].(string)) {
					t.Errorf("response = %v, want scope %s role %q with the fingerprint", out, wantScope, wantRole)
				}
			}
			if raw, _ := json.Marshal(out); strings.Contains(string(raw), value) {
				t.Fatal("SECRET LEAKED into the response")
			}
		})
	}

	// The apps list carries the manifest as the stored JSON object and the
	// remote URL, and the manifest never carries the secret.
	var apps []appPayload
	if code := adminReq(t, "GET", base+"/v1/admin/apps", bearer, nil, &apps); code != http.StatusOK {
		t.Fatalf("list apps = %d", code)
	}
	for _, p := range apps {
		if p.Name != "echoapp" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(p.Manifest, &obj); err != nil || obj["kind"] != "App" || obj["straza"] == nil {
			t.Errorf("echoapp manifest = %s (%v), want the app.yaml object", p.Manifest, err)
		}
		if p.URL != up.URL || !strings.Contains(string(p.Manifest), "X-Demo-Key") {
			t.Errorf("echoapp row = url %q manifest %s", p.URL, p.Manifest)
		}
		if strings.Contains(string(p.Manifest), "NEVER-LEAK") {
			t.Fatal("SECRET LEAKED into the manifest object")
		}
	}

	var listed []secretPayload
	if code := adminReq(t, "GET", base+"/v1/admin/apps/echoapp/secrets", bearer, nil, &listed); code != http.StatusOK {
		t.Fatalf("list secrets = %d", code)
	}
	if len(listed) != 2 || listed[0].Scope != "app" || listed[0].Fingerprint != secrets.Fingerprint(value) ||
		listed[1].Scope != "role" || listed[1].Role != "echoapp-callers" || listed[1].Kind != "static" || listed[1].SetAt == "" {
		t.Errorf("listing = %+v", listed)
	}
	if raw, _ := json.Marshal(listed); strings.Contains(string(raw), "NEVER-LEAK") {
		t.Fatal("SECRET LEAKED into the listing")
	}

	var out map[string]any
	if code := adminReq(t, "DELETE", base+"/v1/admin/apps/echoapp/secrets/echoapp-callers", bearer, nil, &out); code != http.StatusOK || out["status"] != "deleted" {
		t.Errorf("delete role secret = %d %v", code, out)
	}
	if code := adminReq(t, "DELETE", base+"/v1/admin/apps/echoapp/secrets/echoapp-callers", bearer, nil, &out); code != http.StatusNotFound ||
		out["error"] != "no secret is stored for the MCP server echoapp (role echoapp-callers)" {
		t.Errorf("delete absent role secret = %d %v", code, out)
	}
	if code := adminReq(t, "DELETE", base+"/v1/admin/apps/echoapp/secrets/scout-rol", bearer, nil, &out); code != http.StatusNotFound ||
		!strings.HasPrefix(out["error"].(string), `role "scout-rol" does not exist.`) {
		t.Errorf("delete secret of unknown role = %d %v", code, out)
	}
	if code := adminReq(t, "DELETE", base+"/v1/admin/apps/echoapp/secrets", bearer, nil, &out); code != http.StatusOK {
		t.Errorf("delete app secret = %d %v", code, out)
	}
	if code := adminReq(t, "DELETE", base+"/v1/admin/apps/echoapp/secrets", bearer, nil, &out); code != http.StatusNotFound ||
		out["error"] != "no secret is stored for the MCP server echoapp (the server's own secret)" {
		t.Errorf("delete absent app secret = %d %v", code, out)
	}
	listed = nil
	if code := adminReq(t, "GET", base+"/v1/admin/apps/echoapp/secrets", bearer, nil, &listed); code != http.StatusOK || len(listed) != 0 {
		t.Errorf("listing after deletes = %d %+v", code, listed)
	}

	// One admin record per write, with the actor; the value in none of them.
	sets, removes := 0, 0
	for _, ev := range adminAuditEvents(t, app) {
		if raw, _ := json.Marshal(ev); strings.Contains(string(raw), "NEVER-LEAK") {
			t.Fatal("SECRET LEAKED into an admin record")
		}
		switch ev["action"] {
		case "apps.secret.set":
			sets++
		case "apps.secret.remove":
			removes++
			if ev["actor"] != "kim" || ev["app"] != "echoapp" {
				t.Errorf("secret.remove record = %v", ev)
			}
		}
	}
	if sets != 2 || removes != 2 {
		t.Errorf("secret records: set %d remove %d, want 2 and 2", sets, removes)
	}

	// A row of a role of another server, such as one an older release
	// stored without an access row, is still removed.
	if _, err := app.broker.Set(ctx, echo.ID, mustRole(t, app, "oauthapp-callers").ID, store.CredStatic, "a secret no call reads"); err != nil {
		t.Fatal(err)
	}
	if code := adminReq(t, "DELETE", base+"/v1/admin/apps/echoapp/secrets/oauthapp-callers", bearer, nil, &out); code != http.StatusOK || out["status"] != "deleted" {
		t.Errorf("delete the secret of a role of another server = %d %v", code, out)
	}
	listed = nil
	if code := adminReq(t, "GET", base+"/v1/admin/apps/echoapp/secrets", bearer, nil, &listed); code != http.StatusOK || len(listed) != 0 {
		t.Errorf("listing after the delete of a role of another server = %d %+v", code, listed)
	}
}

// TestAppSecretGoesWithItsRole pins that a role deleted through the admin
// route takes its stored secret with it: the server's listing then holds
// the server's own row alone, with no row of the role and no role row
// whose role name is empty.
func TestAppSecretGoesWithItsRole(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	pet := putServer(t, app, restDoc("petstore", petBase, petList, petStatic))
	ctx := context.Background()
	scout, err := app.store.Roles().Create(ctx, store.Role{Name: "petstore-scout", Kind: store.RoleKindApplication, OwnerAppID: pet.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.ToolBindings().Create(ctx, store.ToolBinding{RoleID: scout.ID, AppID: pet.ID, ToolMatcher: `["*"]`}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []map[string]any{{"value": "the server's own secret"}, {"value": "the scout's secret", "role": scout.Name}} {
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/apps/petstore/secrets", bearer, body, nil); code != http.StatusCreated {
			t.Fatalf("storing %v = %d", body, code)
		}
	}
	var out map[string]any
	if code := adminReq(t, http.MethodDelete, base+"/v1/admin/roles/"+scout.ID, bearer, nil, &out); code != http.StatusOK || out["status"] != "deleted" {
		t.Fatalf("delete the role = %d %v", code, out)
	}
	var listed []secretPayload
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps/petstore/secrets", bearer, nil, &listed); code != http.StatusOK {
		t.Fatalf("list secrets = %d", code)
	}
	for _, s := range listed {
		if s.Role == scout.Name || (s.Scope == store.CredScopeRole && s.Role == "") {
			t.Errorf("the listing holds %+v after the role's deletion; want no row of the role and no role row without a role name", s)
		}
	}
	if len(listed) != 1 || listed[0].Scope != store.CredScopeApp {
		t.Errorf("listing = %+v, want the server's own row alone", listed)
	}
}

// TestAppSecretSetChecksAPrivateKey pins the secret route on a rest server
// that gets its own token with grant assertion. A private key in PEM form,
// the same key with its line breaks removed, and Google's key file of the
// document's client are stored, for the server's row and for a role's. A
// cut paste, a client secret and a key file of another client answer 400
// with the sentence, change no row, write no record and carry no part of
// the key, also over a key stored before. A server whose grant is secret
// stores a client secret.
func TestAppSecretSetChecksAPrivateKey(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	seedAccessRoles(t, app)
	const email = "sa@p.iam.gserviceaccount.com"
	keyed := strings.NewReplacer("grant: secret", "grant: assertion", "clientId: c1", "clientId: "+email).Replace(petToken)
	gplay := putServer(t, app, restDoc("gplay", petBase, petList, keyed))
	petstore := putServer(t, app, restDoc("petstore", petBase, petList, petToken))
	// scout-role reaches gplay and petstore-scout petstore, so a role's
	// secret has a use on each.
	ctx := context.Background()
	petScout, err := app.store.Roles().Create(ctx, store.Role{Name: "petstore-scout", Kind: store.RoleKindApplication, OwnerAppID: petstore.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.ToolBinding{{RoleID: mustRole(t, app, "scout-role").ID, AppID: gplay.ID, ToolMatcher: `["*"]`}, {RoleID: petScout.ID, AppID: petstore.ID, ToolMatcher: `["*"]`}} {
		if _, err := app.store.ToolBindings().Create(ctx, b); err != nil {
			t.Fatal(err)
		}
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	body := base64.StdEncoding.EncodeToString(der)
	keyFile := func(of string) string {
		t.Helper()
		out, err := json.MarshalIndent(map[string]string{"type": "service_account", "project_id": "p", "private_key": pemText, "client_email": of}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return string(out) + "\n"
	}
	const unreadable = "gplay takes a private key, and the value is not one Straza can read. Store an RSA private key in PEM form, or Google's key file as it was downloaded."
	const other = "This key file belongs to other@p.iam.gserviceaccount.com, and gplay asks for its token as sa@p.iam.gserviceaccount.com. " +
		"Store the key file of that client, or change clientId in the server document."
	type row struct {
		name, role, server, value string
		code                      int
		says                      string
	}
	var cases []row
	for _, role := range []string{"", "scout-role"} {
		of, petRole := " for the server's row", ""
		if role != "" {
			of, petRole = " for the role's row", petScout.Name
		}
		cases = append(cases,
			row{"a cut paste" + of, role, "gplay", "{", http.StatusBadRequest, unreadable},
			row{"a client secret" + of, role, "gplay", "s3cr3t-NEVER-LEAK", http.StatusBadRequest, unreadable},
			row{"a key file of another client" + of, role, "gplay", keyFile("other@p.iam.gserviceaccount.com"), http.StatusBadRequest, other},
			row{"a PEM" + of, role, "gplay", pemText, http.StatusCreated, ""},
			row{"a PEM with its line breaks removed" + of, role, "gplay", strings.ReplaceAll(pemText, "\n", ""), http.StatusCreated, ""},
			row{"a cut PEM over a stored key" + of, role, "gplay", "-----BEGIN PRIVATE KEY-----", http.StatusBadRequest, unreadable},
			row{"Google's key file of the same client" + of, role, "gplay", keyFile(email), http.StatusCreated, ""},
			row{"a client secret on a server whose grant is secret" + of, petRole, "petstore", "s3cr3t-NEVER-LEAK", http.StatusCreated, ""},
		)
	}
	listed := func(server string) []secretPayload {
		t.Helper()
		var out []secretPayload
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps/"+server+"/secrets", bearer, nil, &out); code != http.StatusOK {
			t.Fatalf("list the secrets of %s = %d", server, code)
		}
		return out
	}
	every := func(map[string]any) bool { return true }
	for _, tc := range cases {
		before := listed(tc.server)
		since := outboxSince(t, app)
		raw, err := json.Marshal(map[string]any{"role": tc.role, "value": tc.value})
		if err != nil {
			t.Fatal(err)
		}
		code, answer, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps/"+tc.server+"/secrets", bearer, "application/json", raw)
		var got struct {
			Error       string `json:"error"`
			Scope       string `json:"scope"`
			Role        string `json:"role"`
			Fingerprint string `json:"fingerprint"`
		}
		_ = json.Unmarshal(answer, &got)
		if code != tc.code || got.Error != tc.says {
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, got.Error, tc.code, tc.says)
		}
		if len(tc.value) > 1 && strings.Contains(string(answer), tc.value) {
			t.Errorf("%s: the answer %s holds the value", tc.name, answer)
		}
		for i := 0; i+16 <= len(body); i++ {
			if strings.Contains(string(answer), body[i:i+16]) {
				t.Errorf("%s: the answer %s holds a part of the key", tc.name, answer)
				break
			}
		}
		records := since("straza.audit.admin", every)
		if tc.code != http.StatusCreated {
			if after := listed(tc.server); !reflect.DeepEqual(after, before) || len(records) != 0 {
				t.Errorf("%s: the secrets went from %+v to %+v with the records %v, want no change and no record", tc.name, before, after, records)
			}
			continue
		}
		wantScope := "app"
		if tc.role != "" {
			wantScope = "role"
		}
		if got.Scope != wantScope || got.Role != tc.role || got.Fingerprint != secrets.Fingerprint(tc.value) || len(records) != 1 || records[0]["action"] != "apps.secret.set" {
			t.Errorf("%s: answered %+v with the records %v, want scope %s, role %q, the value's fingerprint and one apps.secret.set record", tc.name, got, records, wantScope, tc.role)
		}
	}
}
