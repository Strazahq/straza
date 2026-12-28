package drafts

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// restTool is a tool of a rest server whose request key is its request
// words followed by extra.
func restTool(name, access, request, extra string) RestTool {
	return RestTool{Name: name, Access: access, Request: request, Key: request + extra}
}

// restApp is the facts of a rest server at base with tools, whose
// credential is none, or service_token with grant at token when token is
// set. Its offered tools and their hints follow from the tools, as the
// server reads them from the document.
func restApp(base, grant, token string, tools ...RestTool) App {
	a := App{Runtime: runtimeRest, URL: base, Credential: CredentialNone, Exposure: []string{"*"}, Tools: tools, Offered: []string{}}
	if token != "" {
		a.Credential, a.TokenGrant, a.TokenURL = credentialServiceToken, grant, token
	}
	for _, t := range tools {
		a.Offered = append(a.Offered, t.Name)
		if t.Access == "read" {
			a.ReadOnly = append(a.ReadOnly, t.Name)
			continue
		}
		if a.Destructive == nil {
			a.Destructive = map[string]bool{}
		}
		a.Destructive[t.Name] = t.Access == "destructive"
	}
	slices.Sort(a.Offered)
	slices.Sort(a.ReadOnly)
	return a
}

// The live rest server petstore of restWorld: its base address, its token
// address and its tools.
const (
	petBase  = "https://api.petstore.example/v2"
	petToken = "https://login.petstore.example/oauth/token"
)

var petTools = []RestTool{
	restTool("add_pet", "write", "POST /pets", ` "json"`),
	restTool("delete_pet", "destructive", "DELETE /pets/{petId}", ` "path petId"`),
	restTool("list_pets", "read", "GET /pets", ` "query limit"`),
}

// restWorld is gainWorld with two live rest servers: petstore, whose own
// secret is stored for its token address at login.petstore.example,
// where it asks for the scope pets, and mail, which signs an assertion for
// its token address at login.mail.example.
func restWorld() World {
	w := gainWorld()
	pet := restApp(petBase, "secret", petToken, petTools...)
	pet.ID, pet.Name, pet.Status, pet.AdminRole, pet.RolePrefix, pet.SharedSecret = "a3", "petstore", "running", "mcp-admin-petstore", "petstore-", true
	pet.TokenScopes, pet.SharedSecretKind = []string{"pets"}, credentialServiceToken
	mail := restApp("https://api.mail.example/v1", "assertion", "https://login.mail.example/token", restTool("send", "write", "POST /send", ""))
	mail.ID, mail.Name, mail.Status, mail.AdminRole, mail.RolePrefix = "a4", "mail", "running", "mcp-admin-mail", "mail-"
	w.Apps["petstore"], w.Apps["mail"] = pet, mail
	w.Fingerprints["App/petstore"], w.Fingerprints["App/mail"] = "fp-App/petstore", "fp-App/mail"
	return w
}

// withApp is a with change applied, its tools cloned first.
func withApp(a App, change func(*App)) App {
	a.Tools = slices.Clone(a.Tools)
	change(&a)
	return a
}

// TestRestHostRisks pins the risks of the addresses of a rest server. Its
// base address meets the rules of a remote server's address, and its
// service_token credential sends the server's own token there. The token
// address meets the same rules under codes of its own, so one
// acknowledgment never covers both addresses, also when both are on one
// host. A host no server uses counts the addresses of remote and rest
// servers for a base address, and the token addresses as well for a token
// address. A rest server whose addresses did not change raises none.
func TestRestHostRisks(t *testing.T) {
	t.Parallel()
	pet := restWorld().Apps["petstore"]
	graph := func(base, grant, token string) App {
		return restApp(base, grant, token, restTool("me", "read", "GET /me", ""))
	}
	moved := func(change func(*App)) App { return withApp(pet, change) }
	const loginToken = "https://login.example.com/tenant/oauth2/v2.0/token"
	cases := []struct {
		name string
		live func(*App)
		item Item
		app  App
		want []string
	}{
		{"a new rest server sends its token and its secret to two new hosts", nil, appItem("graph"), graph("https://graph.example.com/v1.0", "secret", loginToken), []string{
			"server.credential-host App/graph (typed graph.example.com) Straza will send graph's own token to graph.example.com, a host graph has not used before. | - | service_token graph.example.com",
			"server.new-host App/graph (tick) graph will be reached at graph.example.com, a host no server uses today. | - | graph.example.com/v1.0",
			"server.token-credential-host App/graph (typed login.example.com) Straza will send graph's secret to login.example.com, the token address, a host graph has not used before. | - | secret login.example.com",
			"server.token-new-host App/graph (tick) The token address of graph is at login.example.com, a host no server uses today. | - | login.example.com/tenant/oauth2/v2.0/token"}},
		{"an assertion grant", nil, appItem("graph"), graph("https://graph.example.com/v1.0", "assertion", loginToken), []string{
			"server.credential-host App/graph (typed graph.example.com) Straza will send graph's own token to graph.example.com, a host graph has not used before. | - | service_token graph.example.com",
			"server.new-host App/graph (tick) graph will be reached at graph.example.com, a host no server uses today. | - | graph.example.com/v1.0",
			"server.token-credential-host App/graph (typed login.example.com) Straza will send an assertion signed with graph's secret to login.example.com, the token address, a host graph has not used before. | - | assertion login.example.com",
			"server.token-new-host App/graph (tick) The token address of graph is at login.example.com, a host no server uses today. | - | login.example.com/tenant/oauth2/v2.0/token"}},
		{"the two addresses on one host stand apart", nil, appItem("graph"), graph("https://api.example.com/v1", "secret", "https://api.example.com/oauth/token"), []string{
			"server.credential-host App/graph (typed api.example.com) Straza will send graph's own token to api.example.com, a host graph has not used before. | - | service_token api.example.com",
			"server.new-host App/graph (tick) graph will be reached at api.example.com, a host no server uses today. | - | api.example.com/v1",
			"server.token-credential-host App/graph (typed api.example.com) Straza will send graph's secret to api.example.com, the token address, a host graph has not used before. | - | secret api.example.com",
			"server.token-new-host App/graph (tick) The token address of graph is at api.example.com, a host no server uses today. | - | api.example.com/oauth/token"}},
		{"a token address that moves on the same host", nil, appItem("petstore"), moved(func(a *App) { a.TokenURL = "https://login.petstore.example/oauth2/token" }), []string{
			"server.token-new-host App/petstore (tick) The token address of petstore moves to /oauth2/token on the same host. | login.petstore.example/oauth/token | login.petstore.example/oauth2/token"}},
		{"an Okta token address that moves on the same host shows both paths as written",
			func(a *App) { a.TokenURL = "https://login.petstore.example/oauth2/" + testOktaID + "/v1/token" }, appItem("petstore"),
			moved(func(a *App) { a.TokenURL = "https://login.petstore.example/oauth2/aus3pQ7rT9wX2yZ5kM8n/v1/token" }), []string{
				"server.token-new-host App/petstore (tick) The token address of petstore moves to /oauth2/aus3pQ7rT9wX2yZ5kM8n/v1/token on the same host. | " +
					"login.petstore.example/oauth2/" + testOktaID + "/v1/token | login.petstore.example/oauth2/aus3pQ7rT9wX2yZ5kM8n/v1/token"}},
		{"a token address at a host a remote server's address uses", nil, appItem("petstore"), moved(func(a *App) { a.TokenURL = "https://api.github.com/login/oauth/token" }), []string{
			"server.token-credential-host App/petstore (typed api.github.com) Straza will send petstore's secret to api.github.com, the token address, a host petstore has not used before. | login.petstore.example | secret api.github.com"}},
		{"a token address at a host another server's token address uses", nil, appItem("petstore"), moved(func(a *App) { a.TokenURL = "https://login.mail.example/other/token" }), []string{
			"server.token-credential-host App/petstore (typed login.mail.example) Straza will send petstore's secret to login.mail.example, the token address, a host petstore has not used before. | login.petstore.example | secret login.mail.example"}},
		{"a base address at a host only a token address uses", nil, appItem("petstore"), moved(func(a *App) { a.URL = "https://login.mail.example/api" }), []string{
			"server.credential-host App/petstore (typed login.mail.example) Straza will send petstore's own token to login.mail.example, a host petstore has not used before. | api.petstore.example | service_token login.mail.example",
			"server.new-host App/petstore (tick) petstore will be reached at login.mail.example, a host no server uses today. | api.petstore.example/v2 | login.mail.example/api"}},
		{"a remote server at a host a rest server's base address uses", nil, appItem("mirror"),
			App{Runtime: runtimeRemote, URL: "https://api.petstore.example/mcp", Credential: CredentialNone, Exposure: []string{"*"}}, nil},
		{"a base address over plain http on the same host", nil, appItem("petstore"), moved(func(a *App) { a.URL = "http://api.petstore.example/v2" }), []string{
			"server.plain-http App/petstore (typed api.petstore.example) petstore will be reached over plain http at api.petstore.example, not https. Every call and petstore's own token travel unencrypted. | https://api.petstore.example/v2 | http://api.petstore.example/v2"}},
		{"a token address over plain http on the same host", func(a *App) { a.TokenURL = "https://localhost:9443/token" }, appItem("petstore"),
			moved(func(a *App) { a.TokenURL = "http://localhost:9443/token" }), []string{
				"server.token-plain-http App/petstore (typed localhost) The token address of petstore will be reached over plain http at localhost, not https. petstore's secret travels unencrypted. | https://localhost:9443/token | http://localhost:9443/token"}},
		{"a token address over plain http with an assertion", func(a *App) { a.TokenURL, a.TokenGrant = "https://localhost:9443/token", "assertion" }, appItem("petstore"),
			moved(func(a *App) { a.TokenURL, a.TokenGrant = "http://localhost:9443/token", "assertion" }), []string{
				"server.token-plain-http App/petstore (typed localhost) The token address of petstore will be reached over plain http at localhost, not https. An assertion signed with petstore's secret travels unencrypted. | https://localhost:9443/token | http://localhost:9443/token"}},
		{"a static secret in place of a service token at the same base address", nil, appItem("petstore"),
			moved(func(a *App) {
				a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = credentialStatic, "", "", nil, "header"
			}), nil},
		{"mail's grant turns from an assertion to the secret", nil, appItem("mail"), withApp(restWorld().Apps["mail"], func(a *App) { a.TokenGrant = "secret" }), []string{
			"server.secret-sent App/mail (typed login.mail.example) Straza will send the client secret of mail itself to login.mail.example, the token address, where it sent only an assertion signed with a private key. A stored private key is not sent, and calls fail until the client secret is stored. | assertion login.mail.example | secret login.mail.example"}},
		{"a grant that turns from an assertion to the secret", func(a *App) { a.TokenGrant = "assertion" }, appItem("petstore"), pet, []string{
			"server.secret-sent App/petstore (typed login.petstore.example) Straza will send the client secret of petstore itself to login.petstore.example, the token address, where it sent only an assertion signed with a private key. A stored private key is not sent, and calls fail until the client secret is stored. | assertion login.petstore.example | secret login.petstore.example"}},
		{"a token address at a metadata address", nil, appItem("petstore"), moved(func(a *App) { a.TokenURL = "https://169.254.169.254/token" }), []string{
			"server.token-credential-host App/petstore (typed 169.254.169.254) Straza will send petstore's secret to 169.254.169.254, the token address, a host petstore has not used before. | login.petstore.example | secret 169.254.169.254",
			"server.token-new-host App/petstore (tick) The token address of petstore is at 169.254.169.254, a host no server uses today. | login.petstore.example/oauth/token | 169.254.169.254/token",
			"server.token-unusual-host App/petstore (typed 169.254.169.254) The token address of petstore is at 169.254.169.254, a cloud metadata address that Straza's own requests should not reach. Straza does not dial such an address, so the server would get no token until its token address changes. | - | 169.254.169.254 cloud metadata"}},
		{"a token address at a loopback name keeps the loopback note", nil, appItem("petstore"), moved(func(a *App) { a.TokenURL = "https://localhost:9443/token" }), []string{
			"server.token-credential-host App/petstore (typed localhost) Straza will send petstore's secret to localhost, the token address, a host petstore has not used before. | login.petstore.example | secret localhost",
			"server.token-new-host App/petstore (tick) The token address of petstore is at localhost, a host no server uses today. | login.petstore.example/oauth/token | localhost:9443/token",
			"server.token-unusual-host App/petstore (typed localhost) The token address of petstore is at localhost, a loopback address that Straza's own requests should not reach. Straza does not dial a loopback address here, because apps.allowLoopbackUpstreams is not set, so the server would get no token. | - | localhost loopback"}},
		{"a token address at a punycode name", nil, appItem("petstore"), moved(func(a *App) { a.TokenURL = "https://xn--mnchen-3ya.de/token" }), []string{
			"server.token-credential-host App/petstore (typed xn--mnchen-3ya.de) Straza will send petstore's secret to xn--mnchen-3ya.de, the token address, a host petstore has not used before. | login.petstore.example | secret xn--mnchen-3ya.de",
			"server.token-new-host App/petstore (tick) The token address of petstore is at xn--mnchen-3ya.de, a host no server uses today. | login.petstore.example/oauth/token | xn--mnchen-3ya.de/token",
			"server.token-unusual-host App/petstore (typed xn--mnchen-3ya.de) The token address of petstore is at xn--mnchen-3ya.de, a name with a punycode label that reads münchen.de. | - | xn--mnchen-3ya.de punycode"}},
		{"a static rest server that switches to a service token", func(a *App) { a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes = credentialStatic, "", "", nil }, appItem("petstore"), pet, []string{
			"server.scopes-wider App/petstore (typed petstore) petstore will ask for the scope pets when it gets its own token at login.petstore.example, beyond what it asks for today, so the token Straza gets for petstore can do more. | - | pets",
			"server.token-credential-host App/petstore (typed login.petstore.example) Straza will send petstore's secret to login.petstore.example, the token address, a host petstore has not used before. | - | secret login.petstore.example",
			"server.token-new-host App/petstore (tick) The token address of petstore is at login.petstore.example, a host no server uses today. | - | login.petstore.example/oauth/token"}},
		{"a grant that changes at the same token address", nil, appItem("petstore"), moved(func(a *App) { a.TokenGrant = "assertion" }), nil},
		{"a fixed header the routes mask moves with the base address", func(a *App) { a.MaskedHeaders = []string{"X-Tenant"} }, appItem("petstore"),
			moved(func(a *App) { a.URL, a.MaskedHeaders = "https://api2.petstore.example/v2", []string{"X-Tenant"} }), []string{
				"server.credential-host App/petstore (typed api2.petstore.example) Straza will send petstore's own token to api2.petstore.example, a host petstore has not used before. " +
					"Straza will send the fixed header X-Tenant of petstore to api2.petstore.example, a host petstore has not used before. | api.petstore.example | headers X-Tenant api2.petstore.example; service_token api2.petstore.example",
				"server.new-host App/petstore (tick) petstore will be reached at api2.petstore.example, a host no server uses today. | api.petstore.example/v2 | api2.petstore.example/v2"}},
		{"two fixed headers the routes mask on a new server with no credential", nil, appItem("graph"),
			withApp(graph("https://graph.example.com/v1.0", "", ""), func(a *App) { a.MaskedHeaders = []string{"X-Api-Key", "X-Tenant"} }), []string{
				"server.credential-host App/graph (typed graph.example.com) Straza will send the fixed headers X-Api-Key and X-Tenant of graph to graph.example.com, a host graph has not used before. | - | headers X-Api-Key, X-Tenant graph.example.com",
				"server.new-host App/graph (tick) graph will be reached at graph.example.com, a host no server uses today. | - | graph.example.com/v1.0"}},
		{"a fixed header the routes mask on the same host", func(a *App) { a.MaskedHeaders = []string{"X-Tenant"} }, appItem("petstore"),
			moved(func(a *App) { a.URL, a.MaskedHeaders = "https://api.petstore.example/v3", []string{"X-Tenant"} }), []string{
				"server.new-host App/petstore (tick) The address of petstore moves to /v3 on the same host, and Straza sends petstore's own token there. | api.petstore.example/v2 | api.petstore.example/v3"}},
		{"a service token turned into a token whose agents share the server's account", nil, appItem("petstore"), moved(func(a *App) {
			a.Credential, a.Agents, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = CredentialToken, AgentsShared, "", "", nil, "header"
		}), []string{
			"server.agents-credential App/petstore (typed petstore) Agents with no sign-in of their own will use the shared account of petstore. | - | shared"}},
		{"a service token turned into no credential", nil, appItem("petstore"),
			moved(func(a *App) { a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes = CredentialNone, "", "", nil }), nil},
		{"no credential and a stored secret turned static", func(a *App) {
			a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes, a.SharedSecretKind = CredentialNone, "", "", nil, credentialStatic
		}, appItem("petstore"),
			moved(func(a *App) {
				a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = credentialStatic, "", "", nil, "header"
			}), []string{
				"server.secret-sent App/petstore (typed api.petstore.example) Straza will send petstore's stored secret to api.petstore.example in a header, which it does not send there today. | none | static api.petstore.example"}},
		{"no credential and no stored secret turned static", func(a *App) {
			a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes, a.SharedSecret = CredentialNone, "", "", nil, false
		}, appItem("petstore"), moved(func(a *App) {
			a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = credentialStatic, "", "", nil, "header"
		}), nil},
		{"a token whose agents come to share the stored secret", func(a *App) {
			a.Credential, a.Agents, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = CredentialToken, "own", "", "", nil, "header"
			a.SharedSecretKind = credentialStatic
		}, appItem("petstore"), moved(func(a *App) {
			a.Credential, a.Agents, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = CredentialToken, AgentsShared, "", "", nil, "header"
		}), []string{
			"server.agents-credential App/petstore (typed petstore) Agents with no sign-in of their own will use the shared account of petstore. | own | shared",
			"server.secret-sent App/petstore (typed api.petstore.example) Straza will send petstore's stored secret to api.petstore.example in a header, which it does not send there today. | token | token api.petstore.example"}},
		{"a static secret that stays", func(a *App) { a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes = credentialStatic, "", "", nil }, appItem("petstore"),
			moved(func(a *App) {
				a.Credential, a.TokenGrant, a.TokenURL, a.TokenScopes, a.InjectAs = credentialStatic, "", "", nil, "header"
			}), nil},
		{"a rest server whose addresses and tools did not change", nil, appItem("petstore"), pet, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			if tc.live != nil {
				live := w.Apps["petstore"]
				tc.live(&live)
				w.Apps["petstore"] = live
			}
			v := Check(w, stamped(w, tc.item), CheckInput{Apps: map[string]App{tc.item.Name: tc.app}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(riskLines(v.Risks), "server."); !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestRestToolChanged pins server.tool-changed: a tool that keeps its name
// and changes its request key or its access is a ticked risk with one line
// for each tool, by the first case that fits: the method or the path, then
// the access, then anything else in the request key. At most ten tools get
// a line, and one more line counts the rest. A tool added or removed, and a
// tool that changes nothing, raise none.
func TestRestToolChanged(t *testing.T) {
	t.Parallel()
	pet := restWorld().Apps["petstore"]
	tool := func(change func(map[string]*RestTool)) App {
		return withApp(pet, func(a *App) {
			byName := map[string]*RestTool{}
			for i := range a.Tools {
				byName[a.Tools[i].Name] = &a.Tools[i]
			}
			change(byName)
		})
	}
	request := func(t *RestTool, words string) { t.Request, t.Key = words, words+strings.TrimPrefix(t.Key, t.Request) }
	cases := []struct {
		name string
		app  App
		want []string
	}{
		{"a path changes", tool(func(m map[string]*RestTool) { request(m["add_pet"], "POST /pets/new") }), []string{
			"server.tool-changed App/petstore (tick) The tool add_pet of petstore keeps its name and changes its request from POST /pets to POST /pets/new. | add_pet POST /pets | add_pet POST /pets/new"}},
		{"a method changes", tool(func(m map[string]*RestTool) { request(m["add_pet"], "PUT /pets") }), []string{
			"server.tool-changed App/petstore (tick) The tool add_pet of petstore keeps its name and changes its request from POST /pets to PUT /pets. | add_pet POST /pets | add_pet PUT /pets"}},
		{"the access changes", tool(func(m map[string]*RestTool) { m["list_pets"].Access = "write" }), []string{
			"server.tool-changed App/petstore (tick) The tool list_pets of petstore keeps its name and changes from read to write. | list_pets read | list_pets write"}},
		{"the values of the parameters change", tool(func(m map[string]*RestTool) { m["delete_pet"].Key += ` "fixed"` }), []string{
			"server.tool-changed App/petstore (tick) The tool delete_pet of petstore keeps its name and changes what its arguments may hold. | delete_pet DELETE /pets/{petId} | delete_pet DELETE /pets/{petId}"}},
		{"the path, the access and the values change, and the path names it", tool(func(m map[string]*RestTool) {
			request(m["add_pet"], "POST /animals")
			m["add_pet"].Access, m["add_pet"].Key = "destructive", m["add_pet"].Key+` "enum"`
		}), []string{
			"server.tool-changed App/petstore (tick) The tool add_pet of petstore keeps its name and changes its request from POST /pets to POST /animals. | add_pet POST /pets | add_pet POST /animals"}},
		{"the access and the values change, and the access names it", tool(func(m map[string]*RestTool) {
			m["list_pets"].Access, m["list_pets"].Key = "write", m["list_pets"].Key+` "enum"`
		}), []string{
			"server.tool-changed App/petstore (tick) The tool list_pets of petstore keeps its name and changes from read to write. | list_pets read | list_pets write"}},
		{"a tool added and a tool removed", withApp(pet, func(a *App) {
			a.Tools = append(a.Tools[1:], restTool("update_pet", "write", "PUT /pets/{petId}", ""))
		}), nil},
		{"nothing changes", pet, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			v := Check(w, stamped(w, appItem("petstore")), CheckInput{Apps: map[string]App{"petstore": tc.app}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(riskLines(v.Risks), codeToolChanged); !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}

	for _, count := range []struct {
		tools int
		last  string
	}{
		{11, "1 more tool of petstore keeps its name and changes its request."},
		{12, "2 more tools of petstore keep their names and change their requests."},
	} {
		t.Run(fmt.Sprintf("ten lines and a count of the rest of %d", count.tools), func(t *testing.T) {
			var before, after []RestTool
			var sentences, was, will []string
			for i := 1; i <= count.tools; i++ {
				name := fmt.Sprintf("t%02d", i)
				before = append(before, restTool(name, "read", "GET /a/"+name, ""))
				after = append(after, restTool(name, "read", "GET /b/"+name, ""))
				if i <= 10 {
					sentences = append(sentences, fmt.Sprintf("The tool %s of petstore keeps its name and changes its request from GET /a/%s to GET /b/%s.", name, name, name))
					was, will = append(was, name+" GET /a/"+name), append(will, name+" GET /b/"+name)
				}
			}
			sentences = append(sentences, count.last)
			w := restWorld()
			live := w.Apps["petstore"]
			live.Tools = before
			w.Apps["petstore"] = live
			v := Check(w, stamped(w, appItem("petstore")), CheckInput{Apps: map[string]App{"petstore": withApp(pet, func(a *App) { a.Tools = after })}, Now: checkNow})
			want := []string{"server.tool-changed App/petstore (tick) " + strings.Join(sentences, " ") + " | " + strings.Join(was, "; ") + " | " + strings.Join(will, "; ")}
			if got := only(riskLines(v.Risks), codeToolChanged); !reflect.DeepEqual(got, want) {
				t.Errorf("Risks\n got %q\nwant %q", got, want)
			}
		})
	}
}

// TestRestToolListsComeFromTheDocument pins that a rest server's tools and
// their hints come from its document: Overlay keeps the lists of the
// document and not the live ones, a Contact's list changes none of them,
// no note says the tool names are unknown, and a tool the document adds
// shows in what a role gains.
func TestRestToolListsComeFromTheDocument(t *testing.T) {
	t.Parallel()
	w := restWorld()
	w.Roles["pets"] = Role{ID: "r9", Name: "pets", Kind: RoleKindApplication, Plane: PlaneAccess}
	w.Access["pets"] = Access{ID: "b9", Server: "petstore", Tools: []string{"*"}}
	w.Holders["pets"] = []Holder{{Username: "carol", UserType: "human", AgencyMode: "interactive"}}
	w.Fingerprints["Role/pets"] = "fp-Role/pets"
	next := restApp(petBase, "secret", petToken, append(slices.Clone(petTools), restTool("update_pet", "destructive", "PUT /pets/{petId}", ""))...)
	after := w.Overlay(stamped(w, appItem("petstore")), map[string]App{"petstore": next}).Apps["petstore"]
	if !reflect.DeepEqual(after.Offered, next.Offered) || !reflect.DeepEqual(after.ReadOnly, next.ReadOnly) || !reflect.DeepEqual(after.Destructive, next.Destructive) {
		t.Errorf("Overlay kept %v %v %v, want the document's %v %v %v", after.Offered, after.ReadOnly, after.Destructive, next.Offered, next.ReadOnly, next.Destructive)
	}
	v := Check(w, stamped(w, appItem("petstore")), CheckInput{Apps: map[string]App{"petstore": next},
		Contacted: map[string][]string{"App/petstore": {"something_else"}}, Now: checkNow})
	if len(v.Refused) > 0 {
		t.Fatalf("refused: %q", findingLines(v.Refused))
	}
	if got := gainLines(v.Gains); !reflect.DeepEqual(got, []string{"pets petstore/update_pet not-reachable>runs carol"}) {
		t.Errorf("Gains %q, want update_pet for pets alone", got)
	}
	for _, f := range v.Unchecked {
		if f.Code == codeUncheckedTools {
			t.Errorf("a rest server's check notes unknown tool names: %s", f.Sentence)
		}
	}
	v = Check(w, stamped(w, appItem("fresh")), CheckInput{Apps: map[string]App{"fresh": restApp("https://api.fresh.example", "", "", petTools...)}, Now: checkNow})
	if got := only(findingLines(v.Unchecked), codeUncheckedTools); len(got) > 0 {
		t.Errorf("a new rest server's check notes unknown tool names: %q", got)
	}
}

// TestRestHeadersChanged pins server.headers-changed: a live rest server
// whose fixed headers change raises one ticked line that names each header
// added, removed or changed, sorted by name without regard to case, the
// first ten by name and the rest counted. A header whose name changes only
// its case and keeps its value changes nothing, and neither does a new
// server or a server whose headers stay.
func TestRestHeadersChanged(t *testing.T) {
	t.Parallel()
	many := map[string]string{}
	for i := 1; i <= 12; i++ {
		many[fmt.Sprintf("X-H%02d", i)] = "d"
	}
	cases := []struct {
		name       string
		live, next map[string]string
		item       Item
		want       []string
	}{
		{"a header added", nil, map[string]string{"X-HTTP-Method-Override": "d1"}, appItem("petstore"), []string{
			"server.headers-changed App/petstore (tick) petstore changes the headers it sends on every request: X-HTTP-Method-Override added. | - | X-HTTP-Method-Override"}},
		{"headers added, removed and changed", map[string]string{"Notion-Version": "a", "X-Old": "b", "x-trace": "c"},
			map[string]string{"Notion-Version": "a2", "X-New": "n", "X-TRACE": "c"}, appItem("petstore"), []string{
				"server.headers-changed App/petstore (tick) petstore changes the headers it sends on every request: Notion-Version changed, X-New added and X-Old removed. | Notion-Version, X-Old, x-trace | Notion-Version, X-New, X-TRACE"}},
		{"ten headers named and the rest counted", nil, many, appItem("petstore"), []string{
			"server.headers-changed App/petstore (tick) petstore changes the headers it sends on every request: X-H01 added, X-H02 added, X-H03 added, X-H04 added, X-H05 added, X-H06 added, X-H07 added, X-H08 added, X-H09 added, X-H10 added and 2 more. | - | " +
				"X-H01, X-H02, X-H03, X-H04, X-H05, X-H06, X-H07, X-H08, X-H09, X-H10, X-H11, X-H12"}},
		{"a name that changes only its case", map[string]string{"x-api-version": "v"}, map[string]string{"X-Api-Version": "v"}, appItem("petstore"), nil},
		{"headers that stay", map[string]string{"X-Api-Version": "v"}, map[string]string{"X-Api-Version": "v"}, appItem("petstore"), nil},
		{"a new server with headers", nil, map[string]string{"X-Api-Version": "v"}, appItem("fresh"), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			live := w.Apps["petstore"]
			live.Headers = tc.live
			w.Apps["petstore"] = live
			next := withApp(live, func(a *App) { a.Headers = tc.next })
			v := Check(w, stamped(w, tc.item), CheckInput{Apps: map[string]App{tc.item.Name: next}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(riskLines(v.Risks), codeHeadersChanged); !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestRestTokenScopesWider pins server.scopes-wider for a service token: a
// live server that comes to ask, when it gets its own token, for a scope it
// does not ask for today raises the typed line, worded as the line for a
// person's sign-in words its scopes. Fewer scopes raise none.
func TestRestTokenScopesWider(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		scopes []string
		want   []string
	}{
		{"one scope added", []string{"pets", "stores"}, []string{
			"server.scopes-wider App/petstore (typed petstore) petstore will ask for the scope stores when it gets its own token at login.petstore.example, beyond what it asks for today, so the token Straza gets for petstore can do more. | pets | pets, stores"}},
		{"two scopes added", []string{"pets", "stores", "orders"}, []string{
			"server.scopes-wider App/petstore (typed petstore) petstore will ask for the scopes orders and stores when it gets its own token at login.petstore.example, beyond what it asks for today, so the token Straza gets for petstore can do more. | pets | orders, pets, stores"}},
		{"a scope taken away", nil, nil},
		{"the same scopes", []string{"pets"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			next := withApp(w.Apps["petstore"], func(a *App) { a.TokenScopes = tc.scopes })
			v := Check(w, stamped(w, appItem("petstore")), CheckInput{Apps: map[string]App{"petstore": next}, Now: checkNow})
			if got := only(riskLines(v.Risks), codeScopesWider); !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestRestSecretScan pins the secret scan of a rest document's fixed values:
// a value in a header of runtime.rest.headers, and a parameter's fixed
// value, are refused when the header's name or the parameter's effective
// wire name, its name or else its key, marks a secret, with the scan's
// sentence for a value under such a name. Such a document never reaches a
// check, so a key in a header cannot move to another host with it.
func TestRestSecretScan(t *testing.T) {
	t.Parallel()
	doc := func(headers, params string) Item {
		return intakeServer("    kind: rest\n    rest:\n      baseUrl: https://api.example.com\n" + headers +
			"      tools:\n        - name: list\n          access: read\n          description: List.\n          request: {method: GET, path: /items}\n" + params)
	}
	const (
		sentence = "In the server github, %s holds a value, and its name marks it as a secret. A draft cannot carry a secret, because every reviewer reads the draft and its history keeps it."
		fix      = "Remove the value. If the server needs the secret, publish the draft without it, then store it with strazactl apps secret set github, which asks for the value at a hidden prompt, and set credential.inject so Straza adds it for you."
	)
	refused := func(paths ...string) []string {
		var out []string
		for _, p := range paths {
			out = append(out, "secret.value App/github "+fmt.Sprintf(sentence, p)+" | "+fix)
		}
		return out
	}
	cases := []struct {
		name string
		item Item
		want []string
	}{
		{"a key in a fixed header", doc("      headers:\n        - {name: DD-APPLICATION-KEY, value: hunter22}\n", ""),
			refused("straza.runtime.rest.headers[DD-APPLICATION-KEY].value")},
		{"a fixed value under a parameter named as a secret", doc("", "          params:\n            api_key: {in: query, type: string, fixed: hunter22}\n"),
			refused("straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"a fixed value whose wire name marks a secret", doc("", "          params:\n            account: {in: header, name: X-Api-Key, type: string, fixed: hunter22}\n"),
			refused("straza.runtime.rest.tools[0].params.account.fixed")},
		{"each fixed value of a list under a secret's name", doc("", "          params:\n            api_key: {in: query, type: string, list: comma, fixed: [hunter22, hunter33]}\n"),
			refused("straza.runtime.rest.tools[0].params.api_key.fixed[0]", "straza.runtime.rest.tools[0].params.api_key.fixed[1]")},
		{"a wire name that marks no secret beside a key that does", doc("", "          params:\n            api_key: {in: query, name: kind, type: string, fixed: dog}\n"), nil},
		{"a fixed value under a plain name", doc("", "          params:\n            kind: {in: query, type: string, fixed: dog}\n"), nil},
		{"a fixed header under a plain name", doc("      headers:\n        - {name: Notion-Version, value: 2022-06-28}\n", ""), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := only(warningLines(Intake(Draft{Items: []Item{tc.item}}, person)), "secret.value")
			if !sameLines(got, tc.want) {
				t.Errorf("Intake\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestRestAgentIntake pins the agent rules for a rest server: an agent may
// propose one, and the plain ASCII host rule reads its base address and its
// token address with the sentence it has for a remote server's address.
func TestRestAgentIntake(t *testing.T) {
	t.Parallel()
	doc := func(base, token string) Item {
		return intakeServer("    kind: rest\n    rest:\n      baseUrl: " + base + "\n      tools: []\n  credential:\n    kind: service_token\n" +
			"    serviceToken: {grant: secret, tokenUrl: '" + token + "', clientId: c1}\n")
	}
	host := func(h string) string {
		return "agent.ascii-host App/github The host " + h + " holds a letter from another alphabet, і (U+0456), which can pass for a familiar name."
	}
	cases := []struct {
		name string
		item Item
		want []string
	}{
		{"a rest server at plain ASCII hosts", doc("https://api.github.com", "https://github.com/login/oauth/access_token"), nil},
		{"a base address with a letter from another alphabet", doc("https://api.gіthub.com", "https://github.com/login/oauth/access_token"), []string{host("api.gіthub.com")}},
		{"a token address with a letter from another alphabet", doc("https://api.github.com", "https://gіthub.com/login/oauth/access_token"), []string{host("gіthub.com")}},
		{"both addresses at one such host", doc("https://gіthub.com/api", "https://gіthub.com/token"), []string{host("gіthub.com")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := Intake(Draft{Door: DoorAgent, Items: []Item{tc.item}}, agent)
			if got := only(findingLines(fs), "agent."); !sameLines(got, tc.want) {
				t.Errorf("Intake\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestRestWarnings pins the warnings of a rest server: a service_token
// server whose secret is not stored yet, and the parameters with neither a
// description nor a fixed value, counted in one sentence.
func TestRestWarnings(t *testing.T) {
	t.Parallel()
	graph := restApp("https://graph.example.com/v1.0", "secret", "https://login.example.com/token", restTool("me", "read", "GET /me", ""))
	undescribed := func(n int) App { return withApp(graph, func(a *App) { a.UndescribedParams = n }) }
	cases := []struct {
		name   string
		item   Item
		app    App
		prefix string
		want   []string
	}{
		{"a service token server with no secret", appItem("graph"), graph, codeSecretMissing, []string{
			"ready.secret-missing App/graph graph has no secret yet. Every call fails until one is stored. | After publishing, run strazactl apps secret set graph."}},
		{"a service token server whose secret is stored", appItem("petstore"), restWorld().Apps["petstore"], codeSecretMissing, nil},
		{"three parameters without a description", appItem("graph"), undescribed(3), codeUndescribed, []string{
			"ready.params-undescribed App/graph 3 parameters of graph have no description, so an agent has to guess what they take. | Write one line for each, or publish as it is."}},
		{"one parameter without a description", appItem("graph"), undescribed(1), codeUndescribed, []string{
			"ready.params-undescribed App/graph 1 parameter of graph has no description, so an agent has to guess what it takes. | Write one line for each, or publish as it is."}},
		{"every parameter described or fixed", appItem("graph"), undescribed(0), codeUndescribed, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			v := Check(w, stamped(w, tc.item), CheckInput{Apps: map[string]App{tc.item.Name: tc.app}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(warningLines(v.Warnings), tc.prefix); !sameLines(got, tc.want) {
				t.Errorf("Warnings\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestRestNeeds pins the standing a rest server's change needs: a change to
// or from credential.kind service_token, or of a field under
// credential.serviceToken, needs apps:write or the MCP admin role, as a
// change under straza.runtime does, and a change of the exposure alone may
// also be made by the server's admin role.
func TestRestNeeds(t *testing.T) {
	t.Parallel()
	const (
		runtime = `"runtime":{"kind":"rest","rest":{"baseUrl":"https://api.petstore.example/v2","tools":[{"name":"list_pets","access":"read","description":"List.","request":{"method":"GET","path":"/pets"}}]}}`
		token   = `"credential":{"kind":"service_token","serviceToken":{"grant":"secret","tokenUrl":"https://login.petstore.example/oauth/token","clientId":"c1","scopes":["pets"]}}`
		static  = `"credential":{"kind":"static","inject":{"as":"header","name":"Authorization","template":"Bearer {{secret}}"}}`
		admin   = "the scope apps:write, the role straza-global-mcp-admin, or the server's admin role mcp-admin-petstore"
	)
	manifest := func(parts ...string) string { return `{"straza":{` + strings.Join(parts, ",") + `}}` }
	cases := []struct {
		name       string
		live, next string
		want       string
	}{
		{"nothing changes", manifest(runtime, token), manifest(runtime, token), admin},
		{"the exposure changes", manifest(runtime, token), manifest(runtime, token, `"exposure":{"tools":["list_*"]}`), admin},
		{"the token address changes", manifest(runtime, token), manifest(runtime, strings.Replace(token, "/oauth/token", "/oauth2/token", 1)), needApps},
		{"the grant changes", manifest(runtime, token), manifest(runtime, strings.Replace(token, `"secret"`, `"assertion"`, 1)), needApps},
		{"the client id changes", manifest(runtime, token), manifest(runtime, strings.Replace(token, `"c1"`, `"c2"`, 1)), needApps},
		{"the scopes change", manifest(runtime, token), manifest(runtime, strings.Replace(token, `["pets"]`, `["pets","stores"]`, 1)), needApps},
		{"a switch from a service token to a static secret", manifest(runtime, token), manifest(runtime, static), needApps},
		{"a switch from a static secret to a service token", manifest(runtime, static), manifest(runtime, token), needApps},
		{"a static secret's exposure changes", manifest(runtime, static), manifest(runtime, static, `"exposure":{"tools":["list_*"]}`), admin},
		{"a tool changes", manifest(runtime, token), manifest(strings.Replace(runtime, `"/pets"`, `"/animals"`, 1), token), needApps},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			live := w.Apps["petstore"]
			live.Manifest = tc.live
			w.Apps["petstore"] = live
			next := withApp(live, func(a *App) { a.Manifest = tc.next })
			v := Check(w, stamped(w, appItem("petstore")), CheckInput{Apps: map[string]App{"petstore": next}, Now: checkNow})
			if want := []Need{{Object: "App/petstore", Standing: tc.want}}; !reflect.DeepEqual(v.Needs, want) {
				t.Errorf("Needs %+v, want %+v", v.Needs, want)
			}
		})
	}
}

// TestRestDocumentOfAliasedParamsIsRefusedAtIntake pins the refusal of a rest
// document that is small on the wire and large in memory: 200 tools that
// alias one mapping of 64 parameters, each with a description of 512
// characters, are refused by the draft reader's limit on expanded text, with
// its sentence, before any parser decodes the document.
func TestRestDocumentOfAliasedParamsIsRefusedAtIntake(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("apiVersion: straza.dev/v1beta1\nkind: App\nmetadata:\n  name: big\nserver:\n  name: example/big\n  version: \"1.0.0\"\n" +
		"straza:\n  runtime:\n    kind: rest\n    rest:\n      baseUrl: https://api.example.com\n      tools:\n")
	description := strings.Repeat("d", 512)
	for i := range 200 {
		fmt.Fprintf(&b, "        - name: t%03d\n          access: read\n          description: Reads.\n          request: {method: GET, path: /x}\n", i)
		if i > 0 {
			b.WriteString("          params: *p\n")
			continue
		}
		b.WriteString("          params: &p\n")
		for j := range 64 {
			fmt.Fprintf(&b, "            p%02d: {in: query, type: string, description: %s}\n", j, description)
		}
	}
	doc := b.String()
	if len(doc) >= 512<<10 {
		t.Fatalf("the document is %d bytes on the wire, want it under the 512 KiB of a rest document", len(doc))
	}
	rd, fs := ReadYAML(doc)
	want := []Finding{{Code: codeDraftYAML, Class: ClassRefused, Sentence: "The draft holds more than 2 MiB of text, counting what its aliases repeat.", Fix: "Split it into smaller drafts."}}
	if rd != nil || !reflect.DeepEqual(fs, want) {
		t.Errorf("ReadYAML = %v, %+v, want no Read and %+v", rd != nil, fs, want)
	}
}
