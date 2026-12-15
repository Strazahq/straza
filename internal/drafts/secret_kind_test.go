package drafts

import (
	"strings"
	"testing"
)

// TestStoredSecretKind pins what a draft check says of a stored secret
// saved for the other credential type than the server reads after the
// draft. A server of kind service_token reads a row saved for the token
// address, and kind static or a caller kind whose agents fall back to the
// shared secret reads a row saved to be sent. Every other kind reads
// nothing. The server's row and each role's row of the other type is a
// ready.secret-other-kind warning, a role's only while its access row
// names the server, since no call elsewhere reads it and the secret route
// refuses to store it again. On a caller kind it says that only an
// agent that falls back is refused, since a person runs on their own.
// server.secret-sent counts the server's row and each role's row saved to
// be sent, once a draft makes a rest server send what it did not, so a
// service token turned static with only a row saved for the token address
// raises no risk. A grant that turns from an assertion to the secret
// still does.
func TestStoredSecretKind(t *testing.T) {
	t.Parallel()
	pet := restWorld().Apps["petstore"]
	static := func(a *App) {
		a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = credentialStatic, "", "", nil, "header"
	}
	token := func(agents string) func(*App) {
		return func(a *App) {
			a.Credential, a.Agents, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = CredentialToken, agents, "", "", nil, "header"
		}
	}
	oauth := func(a *App) {
		a.Credential, a.Agents, a.Provider, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = CredentialOAuth, AgentsShared, "keycloak", "", "", nil, "header"
	}
	none := func(a *App) { a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes = CredentialNone, "", "", nil }
	stored := func(kind string, roles map[string]string, change func(*App)) func(*App) {
		return func(a *App) {
			a.SharedSecret, a.SharedSecretKind, a.RoleSecretKinds = kind != "", kind, roles
			a.RoleSecrets = sortedKeys(roles)
			if change != nil {
				change(a)
			}
		}
	}
	const (
		serverRow = "ready.secret-other-kind App/petstore petstore's stored secret was saved for the other credential type. Every call fails until it is stored again. | After publishing, run strazactl apps secret set petstore."
		opsRow    = "ready.secret-other-kind App/petstore The secret stored for the role petstore-ops of petstore was saved for the other credential type. Calls that petstore-ops lets through fail until it is stored again. | After publishing, run strazactl apps secret set petstore --role petstore-ops."
		readerRow = "ready.secret-other-kind App/petstore The secret stored for the role petstore-readers of petstore was saved for the other credential type. Calls that petstore-readers lets through fail until it is stored again. | After publishing, run strazactl apps secret set petstore --role petstore-readers."
		agentRow  = "ready.secret-other-kind App/petstore petstore's shared secret was saved for the other credential type. An agent that falls back to it is refused until it is stored again. | After publishing, run strazactl apps secret set petstore."
		agentOps  = "ready.secret-other-kind App/petstore The secret stored for the role petstore-ops of petstore was saved for the other credential type. An agent that falls back to it on a call that petstore-ops lets through is refused until it is stored again. | After publishing, run strazactl apps secret set petstore --role petstore-ops."
		sentRisk  = "server.secret-sent App/petstore (typed api.petstore.example) Straza will send petstore's stored secret to api.petstore.example in a header, which it does not send there today. | "
	)
	// sent is the one server.secret-sent line of a draft, its sentences
	// folded in order, with its two states. roleSent is the sentence of a
	// role's row saved to be sent.
	sent := func(states string, sentences ...string) string {
		return "server.secret-sent App/petstore (typed api.petstore.example) " + strings.Join(sentences, " ") + " | " + states
	}
	const ownSent = "Straza will send petstore's stored secret to api.petstore.example in a header, which it does not send there today."
	roleSent := func(role string) string {
		return "Straza will send the secret stored for the role " + role + " of petstore to api.petstore.example in a header, which it does not send there today."
	}
	auditRow := "ready.secret-other-kind App/petstore The secret stored for the role petstore-audit of petstore was saved for the other credential type. " +
		"Calls that petstore-audit lets through fail until it is stored again. | After publishing, run strazactl apps secret set petstore --role petstore-audit."
	ops := map[string]string{"petstore-ops": credentialStatic}
	cases := []struct {
		name     string
		live     func(*App)
		app      App
		warnings []string
		risks    []string
	}{
		{"a service token turned static, its secret saved for the token address", stored(credentialServiceToken, nil, nil),
			withApp(pet, static), []string{serverRow}, nil},
		{"a service token turned into a token whose agents share it", stored(credentialServiceToken, nil, nil),
			withApp(pet, token(AgentsShared)), []string{agentRow}, nil},
		{"a service token turned into an oauth sign-in whose agents share it", stored(credentialServiceToken, nil, nil),
			withApp(pet, oauth), []string{agentRow}, nil},
		{"a service token turned into a token whose agents share it, with a role row of each type",
			stored(credentialServiceToken, map[string]string{"petstore-readers": credentialStatic, "petstore-ops": credentialServiceToken}, nil),
			withApp(pet, token(AgentsShared)), []string{agentRow, agentOps}, []string{sent("service_token | token api.petstore.example", roleSent("petstore-readers"))}},
		{"a service token turned static, a role's row saved to be sent, the server's saved for the token address", stored(credentialServiceToken, ops, nil),
			withApp(pet, static), []string{serverRow}, []string{sent("service_token | static api.petstore.example", roleSent("petstore-ops"))}},
		{"a service token turned static, a role's row saved to be sent and no server row", stored("", ops, nil),
			withApp(pet, static), nil, []string{sent("service_token | static api.petstore.example", roleSent("petstore-ops"))}},
		{"no credential turned static, a role's row saved to be sent and no server row", stored("", ops, none),
			withApp(pet, static), nil, []string{sent("none | static api.petstore.example", roleSent("petstore-ops"))}},
		{"no credential turned static, the server's row and two roles' rows saved to be sent beside one saved for a token address",
			stored(credentialStatic, map[string]string{"petstore-readers": credentialStatic, "petstore-ops": credentialStatic, "petstore-audit": credentialServiceToken}, none),
			withApp(pet, static), []string{auditRow}, []string{sent("none | static api.petstore.example", ownSent, roleSent("petstore-ops"), roleSent("petstore-readers"))}},
		{"a service token that stays, its secret saved for the token address", stored(credentialServiceToken, nil, nil), pet, nil, nil},
		{"a static server turned service token, its secret saved to be sent", stored(credentialStatic, nil, static), pet, []string{serverRow}, nil},
		{"a static server that stays, its secret saved to be sent", stored(credentialStatic, nil, static), withApp(pet, static), nil, nil},
		{"no credential and a secret saved to be sent turned static", stored(credentialStatic, nil, none),
			withApp(pet, static), nil, []string{sentRisk + "none | static api.petstore.example"}},
		{"no credential and a secret saved for the token address turned static", stored(credentialServiceToken, nil, none),
			withApp(pet, static), []string{serverRow}, nil},
		{"a token whose agents come to share a secret saved to be sent", stored(credentialStatic, nil, token("own")),
			withApp(pet, token(AgentsShared)), nil, []string{sentRisk + "token | token api.petstore.example"}},
		{"a token whose agents come to share a secret saved for the token address", stored(credentialServiceToken, nil, token("own")),
			withApp(pet, token(AgentsShared)), []string{agentRow}, nil},
		{"a token whose agents keep their own, with rows of both types", stored(credentialServiceToken, map[string]string{"petstore-ops": credentialStatic}, token("own")),
			withApp(pet, token("own")), nil, nil},
		{"no credential, with rows of both types", stored(credentialStatic, map[string]string{"petstore-ops": credentialServiceToken}, none),
			withApp(pet, none), nil, nil},
		{"a service token with role rows saved to be sent", stored(credentialServiceToken, map[string]string{"petstore-readers": credentialStatic, "petstore-ops": credentialStatic}, nil),
			pet, []string{opsRow, readerRow}, nil},
		{"a static server with one role row of each type", stored(credentialStatic, map[string]string{"petstore-readers": credentialStatic, "petstore-ops": credentialServiceToken}, static),
			withApp(pet, static), []string{opsRow}, nil},
		{"a static server whose role row was saved for the token address and no server row", stored("", map[string]string{"petstore-ops": credentialServiceToken}, static),
			withApp(pet, static), []string{opsRow}, nil},
		{"a grant that turns from an assertion to the secret", stored(credentialServiceToken, nil, func(a *App) { a.TokenGrant = grantAssertion }), pet, nil, []string{
			"server.secret-sent App/petstore (typed login.petstore.example) Straza will send the client secret of petstore itself to login.petstore.example, the token address, where it sent only an assertion signed with a private key. A stored private key is not sent, and calls fail until the client secret is stored. | assertion login.petstore.example | secret login.petstore.example"}},
		{"a static server with rows saved for the token address of a role of it, a role with no access row and a role of another server",
			stored("", map[string]string{"petstore-ops": credentialServiceToken, "idle": credentialServiceToken, "mail-ops": credentialServiceToken}, static),
			withApp(pet, static), []string{opsRow}, nil},
		{"a service token turned static, its secret and the rows of a role with no access row and a role of another server saved for the token address",
			stored(credentialServiceToken, map[string]string{"idle": credentialServiceToken, "mail-ops": credentialServiceToken}, nil),
			withApp(pet, static), []string{serverRow}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			w.Providers = map[string]Provider{"keycloak": {Name: "keycloak"}}
			// The roles of petstore reach it, idle reaches no server and
			// mail-ops reaches mail.
			for _, role := range []string{"petstore-ops", "petstore-readers", "petstore-audit"} {
				w.Access[role] = Access{Server: "petstore"}
			}
			w.Access["mail-ops"] = Access{Server: "mail"}
			live := w.Apps["petstore"]
			tc.live(&live)
			w.Apps["petstore"] = live
			item := appItem("petstore")
			v := Check(w, stamped(w, item), CheckInput{Apps: map[string]App{"petstore": tc.app}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(warningLines(v.Warnings), "ready.secret-other-kind"); !sameLines(got, tc.warnings) {
				t.Errorf("Warnings\n got %q\nwant %q", got, tc.warnings)
			}
			if got := only(riskLines(v.Risks), "server.secret-sent"); !sameLines(got, tc.risks) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.risks)
			}
		})
	}
}
