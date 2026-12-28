package drafts

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The addresses of the server github in the tests of a stored secret.
const (
	ghAddress = "https://api.github.com/mcp"
	ghMoved   = "https://mcp.other.example/mcp"
)

// secretApp is the facts of a server of runtime at url, or of the program
// or the image a process runtime runs, with the credential kind and, on a
// caller kind, what its agents use.
func secretApp(runtime, url, credential, agents string) App {
	a := App{Runtime: runtime, Credential: credential, Agents: agents, Exposure: []string{"*"}}
	switch runtime {
	case runtimeCommand:
		a.Exec = "/usr/bin/github"
	case runtimeOCI:
		a.Image = "ghcr.io/acme/github:1"
	default:
		a.URL = url
	}
	if credential == CredentialOAuth {
		a.Provider = "keycloak"
	}
	return a
}

// secretRisks answers the server.* risk lines of a draft that turns the
// live server github into next, with its own secret stored for the kind own
// and the roles' secrets stored for the kinds of roles.
func secretRisks(t *testing.T, live, next App, own string, roles map[string]string, reverts string) []string {
	t.Helper()
	w := gainWorld()
	w.Providers = map[string]Provider{"keycloak": {Name: "keycloak"}}
	live.ID, live.Name, live.Status, live.AdminRole, live.RolePrefix = "a1", "github", "running", "mcp-admin-github", "github-"
	live.SharedSecret, live.SharedSecretKind = own != "", own
	live.RoleSecretKinds, live.RoleSecrets = roles, sortedKeys(roles)
	w.Apps["github"] = live
	d := stamped(w, appItem("github"))
	d.Reverts = reverts
	v := Check(w, d, CheckInput{Apps: map[string]App{"github": next}, Now: checkNow})
	if len(v.Refused) > 0 {
		t.Fatalf("refused: %q", findingLines(v.Refused))
	}
	return only(riskLines(v.Risks), "server.")
}

// TestStoredSecretSentSomewhereNew pins what a draft check says when a
// draft makes Straza take a stored secret somewhere it does not take it
// today: a server.secret-sent line that names the secret and the host, or
// the program or container that gets it, on every runtime. Each row runs
// again with no secret stored, where no such line comes. The server's own
// secret gets no second line where server.credential-host names it at a new
// host. A process gets one secret, the server's own or else that of the
// role whose name sorts first, and a health check of a remote server on a
// caller kind sends the same one, whatever its agents use. Where calls come
// to use that one at the same host, the line says that only the health check
// sends it there today.
func TestStoredSecretSentSomewhereNew(t *testing.T) {
	t.Parallel()
	const (
		remote, rest, command, oci = runtimeRemote, runtimeRest, runtimeCommand, runtimeOCI
		none, static               = CredentialNone, credentialStatic
		token, oauth               = CredentialToken, CredentialOAuth
		own, shared                = "own", AgentsShared
		stored                     = credentialStatic
		newHost                    = "server.new-host App/github (tick) github will be reached at mcp.other.example, a host no server uses today. | api.github.com/mcp | mcp.other.example/mcp"
		account                    = "server.shared-account App/github (tick) Calls to github will use one shared account instead of each person's own sign-in. | "
		agentsShare                = "server.agents-credential App/github (typed github) Agents with no sign-in of their own will use the shared account of github. | own | shared"
		agentsShareOAuth           = "server.agents-credential App/github (typed github) Agents with no sign-in of their own will use the shared account of github. | own keycloak | shared keycloak"
		runs                       = "server.runs-code App/github (typed github) Publishing starts /usr/bin/github on the Straza host as Straza's own user, now and after every restart. | "
		runsImage                  = "server.runs-code App/github (typed github) Publishing runs the container image ghcr.io/acme/github:1 on the Straza host, now and after every restart. | "
	)
	header := func(host, states string, secrets ...string) string {
		var out []string
		for _, s := range secrets {
			out = append(out, "Straza will send "+s+" to "+host+" in a header, which it does not send there today.")
		}
		return "server.secret-sent App/github (typed " + host + ") " + strings.Join(out, " ") + " | " + states
	}
	// called is header for the server's own secret that only a health check
	// sends to the host today, with the lines of the secrets sent there anew.
	called := func(states string, secrets ...string) string {
		line := header("api.github.com", states, append([]string{"github's stored secret"}, secrets...)...)
		return strings.Replace(line, "in a header, which it does not send there today.", "in a header with calls. Today only its health check sends it there.", 1)
	}
	process := func(what, states, secret string) string {
		return "server.secret-sent App/github (typed github) Straza will give " + secret + " to the " + what + ", which does not get it today. | " + states
	}
	const (
		program   = "program it starts"
		container = "container it runs"
		ownSecret = "github's stored secret"
		devSecret = "the secret stored for the role dev of github"
		readers   = "the secret stored for the role readers of github"
	)
	moves := func(to, sent, before, after string) string {
		return "server.new-host App/github (tick) The address of github moves to " + to + " on the same host" + sent + " | " + before + " | " + after
	}
	at := func(credential, agents string) App { return secretApp(remote, ghAddress, credential, agents) }
	url := func(u, credential, agents string) App { return secretApp(remote, u, credential, agents) }
	pass := func(a App) App { a.Auth = authPassthrough; return a }
	both := map[string]string{"readers": stored, "dev": stored}
	cases := []struct {
		name       string
		live, next App
		own        string
		roles      map[string]string
		want       []string
		// bare is what the same draft says with no secret stored.
		bare []string
	}{
		{"no credential turned static at the same address", at(none, ""), at(static, ""), stored, nil,
			[]string{header("api.github.com", "none | static api.github.com", ownSecret)}, nil},
		{"no credential turned static with a role's secret beside the server's", at(none, ""), at(static, ""), stored, both,
			[]string{header("api.github.com", "none | static api.github.com", ownSecret, devSecret, readers)}, nil},
		{"no credential turned static with a role's secret alone", at(none, ""), at(static, ""), "", map[string]string{"readers": stored},
			[]string{header("api.github.com", "none | static api.github.com", readers)}, nil},
		{"a caller's token turned static at the same address", at(token, own), at(static, ""), stored, nil,
			[]string{called("token | static api.github.com"), account + "token | shared"}, []string{account + "token | shared"}},
		{"a caller's sign-in turned static at the same address", at(oauth, own), at(static, ""), stored, nil,
			[]string{called("oauth | static api.github.com"), account + "oauth | shared"}, []string{account + "oauth | shared"}},
		{"agents switched to the shared account of a token server", at(token, own), at(token, shared), stored, nil,
			[]string{agentsShare, called("token | token api.github.com")}, []string{agentsShare}},
		{"agents switched to the shared account of a sign-in server, with a role's secret", at(oauth, own), at(oauth, shared), stored, map[string]string{"dev": stored},
			[]string{agentsShareOAuth, called("oauth | oauth api.github.com", devSecret)}, []string{agentsShareOAuth}},
		{"agents switched to the shared account of a server with two roles' secrets alone", at(token, own), at(token, shared), "", both,
			[]string{agentsShare, strings.Replace(header("api.github.com", "token | token api.github.com", devSecret, readers),
				"in a header, which it does not send there today.", "in a header with calls. Today only its health check sends it there.", 1)}, []string{agentsShare}},
		{"agents switched to the shared account of a rest server, which has no health check", secretApp(rest, ghAddress, token, own), secretApp(rest, ghAddress, token, shared), stored, nil,
			[]string{agentsShare, header("api.github.com", "token | token api.github.com", ownSecret)}, []string{agentsShare}},
		{"a new host with a caller's token and agents shared", at(token, shared), url(ghMoved, token, shared), stored, map[string]string{"dev": stored}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send every caller's own token to mcp.other.example, a host github has not used before. | api.github.com | token mcp.other.example",
			newHost, header("mcp.other.example", "token api.github.com | token mcp.other.example", ownSecret, devSecret)}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send every caller's own token to mcp.other.example, a host github has not used before. | api.github.com | token mcp.other.example",
			newHost}},
		{"a new host with a static secret names the server's own once", at(static, ""), url(ghMoved, static, ""), stored, nil, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | api.github.com | static mcp.other.example", newHost}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | api.github.com | static mcp.other.example", newHost}},
		{"a new host with a static secret still names each role's", at(static, ""), url(ghMoved, static, ""), stored, map[string]string{"dev": stored}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | api.github.com | static mcp.other.example",
			newHost, header("mcp.other.example", "static api.github.com | static mcp.other.example", devSecret)}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | api.github.com | static mcp.other.example", newHost}},
		{"no credential turned static at a new host names the server's own once", at(none, ""), url(ghMoved, static, ""), stored, nil, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | api.github.com | static mcp.other.example", newHost}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | api.github.com | static mcp.other.example", newHost}},
		{"the port alone changes", at(static, ""), url("https://api.github.com:8443/mcp", static, ""), stored, nil,
			[]string{moves(":8443/mcp", ", and Straza sends github's secret there.", "api.github.com/mcp", "api.github.com:8443/mcp")},
			[]string{moves(":8443/mcp", ", and Straza sends github's secret there.", "api.github.com/mcp", "api.github.com:8443/mcp")}},
		{"the path alone changes", at(static, ""), url("https://api.github.com/v2", static, ""), stored, both,
			[]string{moves("/v2", ", and Straza sends github's secret there.", "api.github.com/mcp", "api.github.com/v2")},
			[]string{moves("/v2", ", and Straza sends github's secret there.", "api.github.com/mcp", "api.github.com/v2")}},
		{"the path changes while agents share the account", at(token, shared), url("https://api.github.com/v2", token, shared), stored, nil,
			[]string{moves("/v2", ", and Straza sends every caller's own token and github's stored secret there.", "api.github.com/mcp", "api.github.com/v2")},
			[]string{moves("/v2", ", and Straza sends every caller's own token there.", "api.github.com/mcp", "api.github.com/v2")}},
		{"the path changes while agents share the secrets of two roles", at(oauth, shared), url("https://api.github.com/v2", oauth, shared), stored, both,
			[]string{moves("/v2", ", and Straza sends every caller's sign-in, github's stored secret and the secrets stored for 2 roles of github there.", "api.github.com/mcp", "api.github.com/v2")},
			[]string{moves("/v2", ", and Straza sends every caller's sign-in there.", "api.github.com/mcp", "api.github.com/v2")}},
		{"the path changes while agents share the secret of one role", at(token, shared), url("https://api.github.com/v2", token, shared), "", map[string]string{"dev": stored},
			[]string{moves("/v2", ", and Straza sends every caller's own token and the secret stored for the role dev of github there.", "api.github.com/mcp", "api.github.com/v2")},
			[]string{moves("/v2", ", and Straza sends every caller's own token there.", "api.github.com/mcp", "api.github.com/v2")}},
		{"the path changes with no credential", at(none, ""), url("https://api.github.com/v2", none, ""), stored, nil,
			[]string{moves("/v2", ".", "api.github.com/mcp", "api.github.com/v2")}, []string{moves("/v2", ".", "api.github.com/mcp", "api.github.com/v2")}},
		{"a capability in the path changes behind its mask", url("https://api.github.com/"+fakeCapability, static, ""), url("https://api.github.com/"+fakeCapability[12:]+fakeCapability[:12], static, ""), stored, nil,
			[]string{moves("/[REDACTED]", ", and Straza sends github's secret there.", "api.github.com/[REDACTED]", "api.github.com/[REDACTED]")},
			[]string{moves("/[REDACTED]", ", and Straza sends github's secret there.", "api.github.com/[REDACTED]", "api.github.com/[REDACTED]")}},
		{"the query alone changes", url(ghAddress+"?team=blue", static, ""), url(ghAddress+"?team=not-a-real-secret", static, ""), stored, nil,
			[]string{"server.new-host App/github (tick) The query of the address of github changes, and Straza sends github's secret there. | api.github.com/mcp | api.github.com/mcp"},
			[]string{"server.new-host App/github (tick) The query of the address of github changes, and Straza sends github's secret there. | api.github.com/mcp | api.github.com/mcp"}},
		{"the query alone changes with no credential", at(none, ""), url(ghAddress+"?not-a-real-secret", none, ""), stored, nil,
			[]string{"server.new-host App/github (tick) The query of the address of github changes. | api.github.com/mcp | api.github.com/mcp"},
			[]string{"server.new-host App/github (tick) The query of the address of github changes. | api.github.com/mcp | api.github.com/mcp"}},
		{"a remote server becomes a command", at(none, ""), secretApp(command, "", static, ""), stored, nil,
			[]string{runs + "remote https://api.github.com/mcp | command /usr/bin/github 0 args", process(program, "none | static command", ownSecret)},
			[]string{runs + "remote https://api.github.com/mcp | command /usr/bin/github 0 args"}},
		{"a remote server that sends its secret becomes a container", at(static, ""), secretApp(oci, "", static, ""), stored, both,
			[]string{runsImage + "remote https://api.github.com/mcp | oci ghcr.io/acme/github:1 sandbox default", process(container, "static api.github.com | static oci", ownSecret)},
			[]string{runsImage + "remote https://api.github.com/mcp | oci ghcr.io/acme/github:1 sandbox default"}},
		{"a rest server becomes a command", secretApp(rest, ghAddress, static, ""), secretApp(command, "", static, ""), stored, nil,
			[]string{runs + "- | command /usr/bin/github 0 args", process(program, "static api.github.com | static command", ownSecret)},
			[]string{runs + "- | command /usr/bin/github 0 args"}},
		{"a command that takes no secret comes to get it", secretApp(command, "", none, ""), secretApp(command, "", static, ""), stored, nil,
			[]string{process(program, "none | static command", ownSecret)}, nil},
		{"a command with no secret of its own gets the first role's", secretApp(command, "", none, ""), secretApp(command, "", static, ""), "", both,
			[]string{process(program, "none | static command", devSecret)}, nil},
		{"a container with no secret of its own gets the first role's", secretApp(oci, "", none, ""), secretApp(oci, "", static, ""), "", both,
			[]string{process(container, "none | static oci", devSecret)}, nil},
		{"a command whose own secret was saved for a token address gets none", secretApp(command, "", none, ""), secretApp(command, "", static, ""), credentialServiceToken, both, nil, nil},
		{"a command becomes a container", secretApp(command, "", static, ""), secretApp(oci, "", static, ""), stored, nil,
			[]string{runsImage + "command /usr/bin/github 0 args | oci ghcr.io/acme/github:1 sandbox default", process(container, "static command | static oci", ownSecret)},
			[]string{runsImage + "command /usr/bin/github 0 args | oci ghcr.io/acme/github:1 sandbox default"}},
		{"a command becomes a remote server, whose own secret is named once", secretApp(command, "", static, ""), url(ghMoved, static, ""), stored, both, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | - | static mcp.other.example",
			strings.Replace(newHost, "| api.github.com/mcp |", "| - |", 1),
			header("mcp.other.example", "static | static mcp.other.example", devSecret, readers)}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send github's secret to mcp.other.example, a host github has not used before. | - | static mcp.other.example",
			strings.Replace(newHost, "| api.github.com/mcp |", "| - |", 1)}},
		{"a remote server becomes a rest server on the same host", at(static, ""), secretApp(rest, "https://api.github.com/v1", static, ""), stored, both,
			[]string{moves("/v1", ", and Straza sends github's secret there.", "api.github.com/mcp", "api.github.com/v1")},
			[]string{moves("/v1", ", and Straza sends github's secret there.", "api.github.com/mcp", "api.github.com/v1")}},
		{"a remote server with no credential becomes a rest server that sends its secret", at(none, ""), secretApp(rest, ghAddress, static, ""), stored, nil,
			[]string{header("api.github.com", "none | static api.github.com", ownSecret)}, nil},
		{"a health check sends the server's secret once callers have tokens", at(none, ""), at(token, own), stored, both,
			[]string{header("api.github.com", "none | token api.github.com", ownSecret)}, nil},
		{"a health check sends the first role's secret when the server has none", at(none, ""), at(token, own), "", both,
			[]string{header("api.github.com", "none | token api.github.com", devSecret)}, nil},
		{"a health check sends the server's secret to a new host", at(token, own), url(ghMoved, token, own), stored, nil, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send every caller's own token to mcp.other.example, a host github has not used before. | api.github.com | token mcp.other.example",
			newHost, header("mcp.other.example", "token | token mcp.other.example", ownSecret)}, []string{
			"server.credential-host App/github (typed mcp.other.example) Straza will send every caller's own token to mcp.other.example, a host github has not used before. | api.github.com | token mcp.other.example", newHost}},
		{"a rest server gets no health check, so callers' tokens send no secret", secretApp(rest, ghAddress, none, ""), secretApp(rest, ghAddress, token, own), stored, both, nil, nil},
		{"a passthrough address turned into one that takes the secret", pass(at(static, "")), at(static, ""), stored, nil,
			[]string{header("api.github.com", "static | static api.github.com", ownSecret)}, nil},
		{"a passthrough address sends no stored secret", at(none, ""), pass(at(static, "")), stored, both, nil, nil},
		{"a static server that stays", at(static, ""), at(static, ""), stored, both, nil, nil},
		{"a server of callers' tokens that stays", at(token, own), at(token, own), stored, both, nil, nil},
		{"a command that stays", secretApp(command, "", static, ""), secretApp(command, "", static, ""), stored, both, nil, nil},
		{"a shared account turned static", at(token, shared), at(static, ""), stored, both, []string{account + "token | shared"}, []string{account + "token | shared"}},
		{"a static server turned into callers' tokens", at(static, ""), at(token, own), stored, both, nil, nil},
		{"a static server turned into no credential", at(static, ""), at(none, ""), stored, both, nil, nil},
		{"a secret saved for a token address", at(none, ""), at(static, ""), credentialServiceToken, map[string]string{"dev": credentialServiceToken}, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// An undo is a draft like any other, so it says the same.
			for _, reverts := range []string{"", "7"} {
				got := secretRisks(t, tc.live, tc.next, tc.own, tc.roles, reverts)
				if !sameLines(got, tc.want) {
					t.Errorf("Risks, reverting %q\n got %q\nwant %q", reverts, got, tc.want)
				}
				if strings.Contains(strings.Join(got, "\n"), "not-a-real-secret") {
					t.Errorf("a line carries the value of the query: %q", got)
				}
			}
			if got := secretRisks(t, tc.live, tc.next, "", nil, ""); !sameLines(got, tc.bare) {
				t.Errorf("Risks with no secret stored\n got %q\nwant %q", got, tc.bare)
			}
		})
	}
}

// TestNoStoredSecretMovesUnseen holds the property over every pair of a
// small set of servers: when the next state takes a stored secret to a
// place the live state does not, the list of risks is not empty, and at a
// new host or process it names a secret and that place. A server that does
// not change gets no server.secret-sent line. Where a secret goes is
// written beside each server by hand, from what the runtimes do, and not
// read from the code under test.
func TestNoStoredSecretMovesUnseen(t *testing.T) {
	t.Parallel()
	type state struct {
		name string
		app  App
		// own and dev are where the server's own secret and the role dev's
		// go: the host, port, path and query, the program or the container,
		// and empty for nowhere. alone is where dev's goes when the server
		// has no secret of its own.
		own, dev, alone string
		// place is how a line names a new host or process.
		place string
	}
	var states []state
	add := func(name string, app App, own, dev, alone, place string) {
		states = append(states, state{name, app, own, dev, alone, place})
	}
	for _, addr := range []struct{ url, at, host string }{
		{"https://api.github.com/mcp", "api.github.com/mcp", "api.github.com"},
		{"https://api.github.com/v2", "api.github.com/v2", "api.github.com"},
		{"https://api.github.com:8443/mcp", "api.github.com:8443/mcp", "api.github.com"},
		{"https://api.github.com/mcp?team=blue", "api.github.com/mcp?team=blue", "api.github.com"},
		{"https://mcp.other.example/mcp", "mcp.other.example/mcp", "mcp.other.example"},
		{"https://jira.example.com/mcp", "jira.example.com/mcp", "jira.example.com"},
	} {
		for _, runtime := range []string{runtimeRemote, runtimeRest} {
			if runtime == runtimeRest && strings.Contains(addr.url, "?") {
				continue // A rest server's base address holds no query.
			}
			name := func(what string) string { return runtime + " " + what + " at " + addr.at }
			probed := ""
			if runtime == runtimeRemote {
				probed = addr.at
			}
			add(name("none"), secretApp(runtime, addr.url, CredentialNone, ""), "", "", "", "")
			add(name("static"), secretApp(runtime, addr.url, credentialStatic, ""), addr.at, addr.at, addr.at, addr.host)
			add(name("token own"), secretApp(runtime, addr.url, CredentialToken, "own"), probed, "", probed, addr.host)
			add(name("oauth sponsor"), secretApp(runtime, addr.url, CredentialOAuth, agentsSponsor), probed, "", probed, addr.host)
			add(name("token shared"), secretApp(runtime, addr.url, CredentialToken, AgentsShared), addr.at, addr.at, addr.at, addr.host)
		}
	}
	passthrough := secretApp(runtimeRemote, ghAddress, credentialStatic, "")
	passthrough.Auth = authPassthrough
	add("remote passthrough", passthrough, "", "", "", "")
	add("rest service token", withApp(secretApp(runtimeRest, ghAddress, credentialServiceToken, ""), func(a *App) {
		a.TokenURL, a.TokenGrant = "https://login.github.com/token", grantSecret
	}), "", "", "", "")
	add("command none", secretApp(runtimeCommand, "", CredentialNone, ""), "", "", "", "")
	add("command static", secretApp(runtimeCommand, "", credentialStatic, ""), "program", "", "program", "the program it starts")
	add("oci none", secretApp(runtimeOCI, "", CredentialNone, ""), "", "", "", "")
	add("oci static", secretApp(runtimeOCI, "", credentialStatic, ""), "container", "", "container", "the container it runs")

	hostOnly := func(at string) string {
		return strings.FieldsFunc(at+"/", func(r rune) bool { return r == ':' || r == '/' })[0]
	}
	for _, stored := range []struct {
		name  string
		own   string
		roles map[string]string
		goes  func(state) []string
	}{
		{"the server's own", credentialStatic, nil, func(s state) []string { return []string{s.own} }},
		{"a role's", "", map[string]string{"dev": credentialStatic}, func(s state) []string { return []string{s.alone} }},
		{"both", credentialStatic, map[string]string{"dev": credentialStatic}, func(s state) []string { return []string{s.own, s.dev} }},
	} {
		t.Run(stored.name, func(t *testing.T) {
			t.Parallel()
			for _, live := range states {
				for _, next := range states {
					got := secretRisks(t, live.app, next.app, stored.own, stored.roles, "")
					lines, pair := strings.Join(got, "\n"), live.name+" to "+next.name
					if live.name == next.name && strings.Contains(lines, codeSecretSent) {
						t.Errorf("%s: the secret goes nowhere new, and the risks are %q", pair, got)
					}
					was, is := stored.goes(live), stored.goes(next)
					for i, to := range is {
						if to == "" || to == was[i] {
							continue
						}
						if len(got) == 0 {
							t.Errorf("%s: a stored secret goes to %s with no risk", pair, to)
							continue
						}
						moved := was[i] == "" || hostOnly(was[i]) != hostOnly(to)
						if named := func(l string) bool { return strings.Contains(l, "secret") && strings.Contains(l, next.place) }; moved && !slices.ContainsFunc(got, named) {
							t.Errorf("%s: no risk names a secret and %s: %q", pair, next.place, got)
						}
					}
				}
			}
		})
	}
}

// TestLoopbackNoteReadsTheSetting pins that the risk of a loopback address
// says what this deployment does with it, by apps.allowLoopbackUpstreams,
// for a base address and for a token address. It stays a risk and refuses
// nothing either way.
func TestLoopbackNoteReadsTheSetting(t *testing.T) {
	t.Parallel()
	const (
		dials   = " This deployment lets Straza dial a loopback address, because apps.allowLoopbackUpstreams is set."
		noCall  = " Straza does not dial a loopback address here, because apps.allowLoopbackUpstreams is not set, so every call to the server would fail."
		noToken = " Straza does not dial a loopback address here, because apps.allowLoopbackUpstreams is not set, so the server would get no token."
		base    = "server.unusual-host App/petstore (typed %[1]s) petstore is reached at %[1]s, a loopback address that Straza's own requests should not reach.%[2]s | - | %[1]s loopback"
		token   = "server.token-unusual-host App/petstore (typed %[1]s) The token address of petstore is at %[1]s, a loopback address that Straza's own requests should not reach.%[2]s | - | %[1]s loopback"
	)
	pet := restWorld().Apps["petstore"]
	for _, tc := range []struct {
		name    string
		allowed bool
		app     App
		code    string
		want    string
	}{
		{"a base address where the setting is on", true, withApp(pet, func(a *App) { a.URL = "http://127.0.0.1:9443/v2" }), codeUnusualHost, fmt.Sprintf(base, "127.0.0.1", dials)},
		{"a base address where the setting is off", false, withApp(pet, func(a *App) { a.URL = "http://127.0.0.1:9443/v2" }), codeUnusualHost, fmt.Sprintf(base, "127.0.0.1", noCall)},
		{"a remote server at a loopback name where the setting is off", false, secretApp(runtimeRemote, "http://localhost:3001/mcp", CredentialNone, ""), codeUnusualHost, fmt.Sprintf(base, "localhost", noCall)},
		{"a token address where the setting is on", true, withApp(pet, func(a *App) { a.TokenURL = "https://localhost:9443/token" }), codeTokenUnusualHost, fmt.Sprintf(token, "localhost", dials)},
		{"a token address where the setting is off", false, withApp(pet, func(a *App) { a.TokenURL = "https://localhost:9443/token" }), codeTokenUnusualHost, fmt.Sprintf(token, "localhost", noToken)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := restWorld()
			w.AllowLoopbackUpstreams = tc.allowed
			v := Check(w, stamped(w, appItem("petstore")), CheckInput{Apps: map[string]App{"petstore": tc.app}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(riskLines(v.Risks), tc.code); !sameLines(got, []string{tc.want}) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}
