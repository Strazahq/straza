package manager

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// TestStoredRowOfAnotherKind pins that a call runs only on a stored row
// saved for the kind its server reads: static for a server that sends a
// stored secret and for an agent that falls back to the shared secret, and
// service_token for a server that gets its own token. The row of the
// granting role dev is read, else the server's row, and never the row of
// another role. A row saved for the other kind refuses the call with the
// sentence that names that row, and it does not fall through to the
// server's row. A refused call hands out no secret and asks the token
// address for nothing.
func TestStoredRowOfAnotherKind(t *testing.T) {
	t.Parallel()
	const header = `inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}`
	agent := Caller{UserID: "u-joe", User: "joe", GrantingRole: "dev", Agent: true, Session: "ses-1"}
	servers := []struct {
		name          string
		cred          func(tokenURL string) string
		caller        Caller
		reads, other  string
		onRole, onApp string // the refusals of a row saved for the other kind
		used          string // the refusal of a row the call reads, empty when the call runs
	}{
		{name: "a static server", cred: func(string) string { return restBearer }, caller: kim, reads: CredentialStatic, other: CredentialServiceToken,
			onRole: "MCP server api sends a stored secret, and the one stored for the role dev, which lets you call this tool, was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api --role dev, which asks for the value at a hidden prompt",
			onApp:  "MCP server api sends a stored secret, and the one stored for the server was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
		{name: "a server with a client secret", cred: func(u string) string { return serviceCred("secret", u) }, caller: kim, reads: CredentialServiceToken, other: CredentialStatic,
			onRole: "MCP server api gets its own token with a client secret, and the secret stored for the role dev, which lets you call this tool, was saved to be sent as it is, so Straza does not use it at the token address. An administrator stores the client secret again with strazactl apps secret set api --role dev, which asks for the value at a hidden prompt",
			onApp:  "MCP server api gets its own token with a client secret, and the secret stored for the server was saved to be sent as it is, so Straza does not use it at the token address. An administrator stores the client secret again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
		{name: "a server with a private key", cred: func(u string) string { return serviceCred("assertion", u) }, caller: kim, reads: CredentialServiceToken, other: CredentialStatic,
			onRole: `MCP server api gets its own token with a private key, and the secret stored for the role dev, which lets you call this tool, was saved to be sent as it is, so Straza does not sign with it. An administrator pastes the key on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api --role dev`,
			onApp:  `MCP server api gets its own token with a private key, and the secret stored for the server was saved to be sent as it is, so Straza does not sign with it. An administrator pastes the key on the server's page in the console, or sets it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set api`,
			used:   fmt.Sprintf(tokenKey, "api", "api")},
		{name: "an agent on a token server's shared secret", cred: func(string) string { return "{kind: token, agents: shared, " + header + "}" }, caller: agent, reads: CredentialStatic, other: CredentialServiceToken,
			onRole: "agent joe has no token for app api, and the secret stored for the role dev, which lets it call this tool, was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api --role dev, which asks for the value at a hidden prompt",
			onApp:  "agent joe has no token for app api, and the shared secret stored for the server was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
		{name: "an agent on an oauth server's shared secret", cred: func(string) string {
			return "{kind: oauth, agents: shared, oauth: {provider: keycloak}, " + header + "}"
		}, caller: agent, reads: CredentialStatic, other: CredentialServiceToken,
			onRole: "agent joe has no api sign-in of its own, and the secret stored for the role dev, which lets it call this tool, was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api --role dev, which asks for the value at a hidden prompt",
			onApp:  "agent joe has no api sign-in of its own, and the shared secret stored for the server was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set api, which asks for the value at a hidden prompt"},
	}
	// Each setup names the rows by their scope, the role's name or "" for
	// the server's, and whether each was saved for the kind the server
	// reads. want is the id of the row the call runs on, or role or app for
	// the refusal that names that row.
	const same, other = true, false
	setups := []struct {
		name string
		rows map[string]bool
		want string
	}{
		{"dev's row saved for the kind read", map[string]bool{"dev": same}, "row-dev"},
		{"dev's row saved for the other kind", map[string]bool{"dev": other}, "role"},
		{"the server's row saved for the kind read", map[string]bool{"": same}, "row-server"},
		{"the server's row saved for the other kind", map[string]bool{"": other}, "app"},
		{"dev's row saved for the other kind beside the server's row saved for the kind read", map[string]bool{"dev": other, "": same}, "role"},
		{"another role's row saved for the other kind beside the server's row saved for the kind read", map[string]bool{"ops": other, "": same}, "row-server"},
	}
	for _, srv := range servers {
		for _, su := range setups {
			t.Run(srv.name+", "+su.name, func(t *testing.T) {
				t.Parallel()
				secrets := &roleSecrets{roles: map[string]*Secret{}, kinds: map[string]string{}}
				for scope, saved := range su.rows {
					row := &Secret{ID: "row-" + scope, Value: "the stored secret of " + scope}
					if scope == "" {
						row = &Secret{ID: "row-server", Value: "the stored secret of the server"}
						secrets.server = row
					} else {
						secrets.roles[scope] = row
					}
					secrets.kinds[scope] = srv.other
					if saved {
						secrets.kinds[scope] = srv.reads
					}
				}
				addr := newTokenAddr(t, issueToken("the token"))
				mgr := serviceManager(t, secrets, "https://api.example.com", srv.cred(addr.url()), restOKTool)
				refusal := map[string]string{"role": srv.onRole, "app": srv.onApp}[su.want]
				// A stored key that cannot be read is found only when it signs the
				// request of a token, so CredentialReady does not name it.
				if ready, err := mgr.CredentialReady("api", srv.caller); errText(err) != refusal || ready.Secret != nil || addr.count() != 0 {
					t.Errorf("CredentialReady = %+v, %v after %d token requests\nwant %q and no request", ready, err, addr.count(), refusal)
				}
				if refusal == "" {
					refusal = srv.used
				}
				res, err := mgr.Credential(context.Background(), "api", srv.caller)
				switch {
				case refusal != "":
					if err == nil || err.Error() != refusal || res.Secret != nil {
						t.Errorf("Credential = %+v, %v\nwant %q", res, err, refusal)
					}
					if n := addr.count(); n != 0 {
						t.Errorf("the token address got %d requests, want none", n)
					}
				case err != nil || res.Secret == nil || res.Secret.ID != su.want || res.Source != SourceShared:
					t.Errorf("Credential = %+v, %v, want the row %s with the source shared", res, err, su.want)
				case srv.reads == CredentialServiceToken && (res.Secret.Value != "the token" || addr.count() != 1):
					t.Errorf("Credential carries %q after %d token requests, want the token from one", res.Secret.Value, addr.count())
				}
			})
		}
	}
}

// TestServiceTokenProbeEchoes pins the echo check of the tool list of a
// rest server that gets its own token with a client secret, whose document
// quotes the stored client secret in the description of the tool quoted.
// The probe reads the server's own row saved for the token address, which
// drops quoted. A row the probe does not read leaves quoted listed: the
// server's row saved to be sent, and a role's row alone.
func TestServiceTokenProbeEchoes(t *testing.T) {
	t.Parallel()
	const secret = "the client secret of api"
	row := &Secret{ID: "row-server", Value: secret}
	quoted := "{name: quoted, access: read, description: 'Sends the secret " + secret + ".', request: {method: GET, path: /quoted}}"
	rows := []struct {
		name    string
		secrets *roleSecrets
		want    []string
	}{
		{"a broker that answers the server's row whatever its kind, as before rows recorded one", &roleSecrets{server: row}, []string{"items_get"}},
		{"the server's row saved for the token address", &roleSecrets{server: row, kinds: map[string]string{"": CredentialServiceToken}}, []string{"items_get"}},
		{"the server's row saved to be sent", &roleSecrets{server: row, kinds: map[string]string{"": CredentialStatic}}, []string{"items_get", "quoted"}},
		{"only a role's row saved for the token address", &roleSecrets{roles: map[string]*Secret{"dev": row}, kinds: map[string]string{"dev": CredentialServiceToken}}, []string{"items_get", "quoted"}},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := newTokenAddr(t, issueToken("the token"))
			mgr := serviceManager(t, tc.secrets, "https://api.example.com", serviceCred("secret", addr.url()), restOKTool, quoted)
			view, _ := mgr.View("api")
			if !slices.Equal(view.Offered, tc.want) {
				t.Errorf("the tool list = %v, want %v", view.Offered, tc.want)
			}
			if n := addr.count(); n != 0 {
				t.Errorf("the probe asked the token address %d times, want never", n)
			}
		})
	}
}
