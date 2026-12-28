package manager

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestManifestCallerKinds pins the credential grammar of the caller kinds:
// token is a kind of its own, agents is valid only with a caller kind and
// takes own, sponsor, shared or client_credentials, the last with kind oauth
// only because the provider issues the token, and a caller kind on a command
// or oci runtime is refused at parse time, because one process is one
// identity. Each inject refusal is pinned whole: it says what failed, why,
// and what to set.
func TestManifestCallerKinds(t *testing.T) {
	const remote = `
    kind: remote
    remote: {url: https://example.com/mcp}`
	const command = `
    kind: command
    command: {exec: npx, args: ["-y", "example-mcp"]}`
	const oci = `
    kind: oci
    oci: {image: example/mcp:1}`
	doc := func(runtime, credential string) []byte {
		return []byte(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: callers}
server: {name: example/callers, version: "1.0.0"}
straza:
  runtime:` + runtime + `
  credential:` + credential)
	}
	header := `
    inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}`
	env := `
    inject: {as: env, name: TOKEN}`
	cases := []struct {
		name       string
		runtime    string
		credential string
		wantErr    string
		wantAgents string
	}{
		{name: "token on remote", runtime: remote, credential: "\n    kind: token" + header, wantAgents: AgentsOwn},
		{name: "token with sponsor fallback", runtime: remote, credential: "\n    kind: token\n    agents: sponsor" + header, wantAgents: AgentsSponsor},
		{name: "oauth with shared fallback", runtime: remote, credential: "\n    kind: oauth\n    agents: shared\n    oauth: {provider: github}" + header, wantAgents: AgentsShared},
		{name: "token without inject", runtime: remote, credential: "\n    kind: token", wantErr: `credential.kind token needs an inject block, because Straza must know where the secret goes on each call. Add credential.inject, for example as: header, name: Authorization, template: "Bearer {{secret}}" on a remote or rest runtime, or as: env, name: API_TOKEN on a command or oci runtime`},
		{name: "inject without a name", runtime: remote, credential: "\n    kind: static\n    inject: {as: header, template: \"Bearer {{secret}}\"}", wantErr: "credential.inject.name is empty, so Straza does not know which header or environment variable carries the secret. Set it, for example Authorization for a header or API_TOKEN for an environment variable"},
		{name: "template without the placeholder", runtime: remote, credential: "\n    kind: static\n    inject: {as: header, name: Authorization, template: \"Bearer token\"}", wantErr: `credential.inject.template does not contain {{secret}}, so the secret would never be sent. Put {{secret}} where the secret goes, for example "Bearer {{secret}}", or leave template out to send the secret as it is`},
		{name: "header inject on command", runtime: command, credential: "\n    kind: static" + header, wantErr: "credential.inject.as header needs a remote or rest runtime, because a command or oci runtime starts a process that reads an environment variable and gets no request headers. Use as: env with the variable name the process reads, for example API_TOKEN"},
		{name: "env inject on remote", runtime: remote, credential: "\n    kind: static" + env, wantErr: "credential.inject.as env does not work on a remote runtime, because an HTTP server reads the secret from a request header and Straza starts no process there. Use as: header with the header name the server reads, for example Authorization"},
		{name: "unknown inject as", runtime: remote, credential: "\n    kind: static\n    inject: {as: query, name: key}", wantErr: `credential.inject.as must be header or env, got "query", so Straza does not know where the secret goes. Use header on a remote or rest runtime, because the secret travels in a request header, or env on a command or oci runtime, because the process reads an environment variable`},
		{name: "token with an oauth block", runtime: remote, credential: "\n    kind: token\n    oauth: {provider: github}" + header, wantErr: "credential.oauth is forbidden with kind token"},
		{name: "unknown agents value", runtime: remote, credential: "\n    kind: token\n    agents: everyone" + header, wantErr: `credential.agents must be own|sponsor|shared|client_credentials, got "everyone"`},
		{name: "oauth with client credentials", runtime: remote, credential: "\n    kind: oauth\n    agents: client_credentials\n    oauth: {provider: keycloak}" + header, wantAgents: AgentsClientCredentials},
		{name: "client credentials on token", runtime: remote, credential: "\n    kind: token\n    agents: client_credentials" + header, wantErr: "credential.agents client_credentials needs kind oauth, because the provider named under oauth.provider issues each agent's token. Use kind oauth, or set credential.agents to own, sponsor or shared"},
		{name: "client credentials on command", runtime: command, credential: "\n    kind: oauth\n    agents: client_credentials\n    oauth: {provider: keycloak}" + env, wantErr: "credential.kind oauth gives each caller their own credential, which a command runtime cannot take"},
		{name: "client credentials on oci", runtime: oci, credential: "\n    kind: oauth\n    agents: client_credentials\n    oauth: {provider: keycloak}" + env, wantErr: "credential.kind oauth gives each caller their own credential, which a oci runtime cannot take"},
		{name: "agents on static", runtime: remote, credential: "\n    kind: static\n    agents: shared" + header, wantErr: "credential.agents is only valid with kind oauth or token"},
		{name: "agents on none", runtime: remote, credential: "\n    kind: none\n    agents: own", wantErr: "credential.agents is only valid with kind oauth or token"},
		{name: "token on command", runtime: command, credential: "\n    kind: token" + env, wantErr: "credential.kind token gives each caller their own credential, which a command runtime cannot take: it is one process and one identity"},
		{name: "oauth on oci", runtime: oci, credential: "\n    kind: oauth\n    oauth: {provider: github}" + env, wantErr: "credential.kind oauth gives each caller their own credential, which a oci runtime cannot take"},
		{name: "static on command still fine", runtime: command, credential: "\n    kind: static" + env},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := Parse(doc(tc.runtime, tc.credential))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if got := m.AgentsSource(); got != tc.wantAgents {
				t.Errorf("AgentsSource = %q, want %q", got, tc.wantAgents)
			}
		})
	}
}

// tableSecrets is a SecretSource scripted per app: one shared row and one
// own row per user.
type tableSecrets struct {
	shared map[string]*Secret
	users  map[string]map[string]UserCredential
}

func (s *tableSecrets) AppSecret(appID string) *Secret               { return s.shared[appID] }
func (s *tableSecrets) ForRole(appID, _, _ string) (*Secret, string) { return s.shared[appID], "" }
func (s *tableSecrets) ForUser(appID, userID string) UserCredential  { return s.users[appID][userID] }

// tableTokens is a ClientTokens double that records every request and
// answers a token named after the call count, or the scripted error.
type tableTokens struct {
	requests []ClientTokenRequest
	err      error
	// readyErr is what Ready answers, and asked the requests it was asked
	// about.
	readyErr error
	asked    []ClientTokenRequest
}

func (t *tableTokens) Ready(r ClientTokenRequest) error {
	t.asked = append(t.asked, r)
	return t.readyErr
}

func (t *tableTokens) Token(_ context.Context, r ClientTokenRequest) (string, error) {
	t.requests = append(t.requests, r)
	if t.err != nil {
		return "", t.err
	}
	return "client-tok-" + string(rune('0'+len(t.requests))), nil
}

// TestCredentialResolution is the three-source table: a static app runs on
// the shared row; a caller-kind app runs on the caller's own row, denies an
// expired or unopenable own row without falling through, denies a human
// with no row, and lets an agent with no row follow credential.agents
// (own denies, sponsor needs the sponsor's usable row and opt-in, shared
// takes the static rows). A caller kind on a process runtime never
// resolves an own or sponsor row, and a rest server resolves one as a remote
// server does. Every deny is pinned whole: it names the MCP servers page for
// the person who must act and strazactl only for an administrator. On agents
// client_credentials an agent with no row runs on its own client's token,
// asked for under the session's username, with the Entra agent identity its
// check-in read beside it, and every other row proves by its fetch count that
// nobody else asks. CredentialReady answers each deny in the same words before
// that, asks for no token and hands out no secret.
func TestCredentialResolution(t *testing.T) {
	const page = "https://straza.example/self-service/credentials"
	const admin = "strazactl connect github --user joe-java-developer-agent"
	past := time.Now().Add(-time.Hour)
	day := past.UTC().Format("2006-01-02")
	ok := &Secret{ID: "own-1", Value: "tok-own"}
	sponsorOK := &Secret{ID: "sp-1", Value: "tok-sponsor"}
	shared := &Secret{ID: "shared-1", Value: "tok-shared"}

	type row = UserCredential
	human := Caller{UserID: "alice", User: "alice", GrantingRole: "dev"}
	agent := Caller{UserID: "joe", User: "joe-java-developer-agent", GrantingRole: "dev", Agent: true, Sponsor: "alice", SponsorID: "alice"}
	orphan := Caller{UserID: "joe", User: "joe-java-developer-agent", GrantingRole: "dev", Agent: true}
	// The client credentials callers carry a session, and a role named like
	// another agent, which must never become the client id.
	agentCC := Caller{UserID: "joe", User: "joe-java-developer-agent", GrantingRole: "sam-sre-agent", Agent: true, Sponsor: "alice", SponsorID: "alice", Session: "ses-1"}
	orphanCC := Caller{UserID: "joe", User: "joe-java-developer-agent", GrantingRole: "dev", Agent: true, Session: "ses-1"}
	humanCC := Caller{UserID: "alice", User: "alice", GrantingRole: "dev", Session: "ses-2"}
	joeRequest := ClientTokenRequest{Provider: "keycloak", Server: "github", ServerID: "app-1", UserID: "joe", ClientID: "joe-java-developer-agent", Session: "ses-1"}
	const entraID = "dc013442-beba-4440-919b-b7abb594e67f"
	agentEntra, humanEntra := agentCC, humanCC
	agentEntra.EntraAgentID, humanEntra.EntraAgentID = entraID, entraID
	joeEntraRequest := joeRequest
	joeEntraRequest.EntraAgentID = entraID
	const refused = "agent joe-java-developer-agent could not get a github token. keycloak refused the client joe-java-developer-agent: invalid_client."

	cases := []struct {
		name       string
		kind       string
		agents     string
		runtime    string
		caller     Caller
		shared     *Secret
		users      map[string]row
		noPage     bool
		tokensErr  error
		readyErr   error
		noLane     bool
		wantSource string
		wantOwner  string
		wantID     string
		wantFetch  *ClientTokenRequest
		wantErr    string
		wantFault  bool
	}{
		{name: "none kind resolves nothing", kind: CredentialNone, runtime: RuntimeRemote, caller: human},
		{name: "static runs on the shared row", kind: CredentialStatic, runtime: RuntimeRemote, caller: human, shared: shared, wantSource: SourceShared},
		{name: "static without a row denies", kind: CredentialStatic, runtime: RuntimeRemote, caller: human,
			wantErr: "app github requires a credential, and none is stored for the server or for the role dev, which lets you call this tool. An administrator sets one with strazactl apps secret set github, which asks for the value at a hidden prompt, or adds --role dev to set it for that role alone"},
		{name: "own row wins", kind: CredentialToken, runtime: RuntimeRemote, caller: human, users: map[string]row{"alice": {Secret: ok, Present: true}}, wantSource: SourceOwn},
		{name: "expired own row denies, never falls through", kind: CredentialToken, agents: AgentsShared, runtime: RuntimeRemote, caller: agent, shared: shared,
			users:   map[string]row{"joe": {Present: true, ExpiresAt: &past}},
			wantErr: "your token for app github expired on " + day + " (as it was recorded). Paste a new one on your MCP servers page at " + page},
		{name: "unopenable own row denies", kind: CredentialToken, runtime: RuntimeRemote, caller: human, users: map[string]row{"alice": {Present: true}},
			wantErr: "your token for app github cannot be opened by this server. Paste it again on your MCP servers page at " + page},
		{name: "human with no token row denies", kind: CredentialToken, agents: AgentsShared, runtime: RuntimeRemote, caller: human, shared: shared,
			wantErr: "MCP server github needs your own token and none is stored for you. Run straza connect github, or paste one on your MCP servers page at " + page},
		{name: "human with no oauth row denies", kind: CredentialOAuth, runtime: RuntimeRemote, caller: human,
			wantErr: "MCP server github needs your own keycloak sign-in and you have not connected. Run straza connect github, or sign in on your MCP servers page at " + page},
		{name: "a bare manager names the page without a URL", kind: CredentialToken, runtime: RuntimeRemote, caller: human, noPage: true,
			wantErr: "MCP server github needs your own token and none is stored for you. Run straza connect github, or paste one on your MCP servers page"},
		{name: "agent on agents own denies", kind: CredentialToken, agents: AgentsOwn, runtime: RuntimeRemote, caller: agent,
			wantErr: "agent joe-java-developer-agent has no token for app github. Its sponsor alice sets one on their MCP servers page at " + page + ", or an administrator sets it with " + admin},
		{name: "agent on agents own without a sponsor", kind: CredentialToken, agents: AgentsOwn, runtime: RuntimeRemote, caller: orphan,
			wantErr: "agent joe-java-developer-agent has no token for app github. An administrator sets one with " + admin},
		{name: "agent without a sponsor", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRemote, caller: orphan,
			wantErr: "agent joe-java-developer-agent has no token for app github and no sponsor whose connection it could use. An administrator sets one with " + admin},
		{name: "sponsor row with opt-in", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			users: map[string]row{"alice": {Secret: sponsorOK, Present: true, AllowAgents: true}}, wantSource: SourceSponsor, wantOwner: "alice"},
		{name: "sponsor row without opt-in", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			users:   map[string]row{"alice": {Secret: sponsorOK, Present: true}},
			wantErr: "agent joe-java-developer-agent has no token for app github, and its sponsor alice has not allowed agents on their github connection. alice allows it on their MCP servers page at " + page + ", or an administrator sets the agent's own with " + admin},
		{name: "sponsor without a row", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			wantErr: "agent joe-java-developer-agent has no token for app github, and its sponsor alice has no github connection either. alice connects on their MCP servers page at " + page + " and allows agents there, or an administrator sets the agent's own with " + admin},
		{name: "sponsor row expired", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			users:   map[string]row{"alice": {Present: true, ExpiresAt: &past, AllowAgents: true}},
			wantErr: "alice's token for app github expired on " + day + " (as it was recorded). alice pastes a new one on their MCP servers page at " + page},
		{name: "sponsor row unopenable", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			users:   map[string]row{"alice": {Present: true, AllowAgents: true}},
			wantErr: "alice's token for app github cannot be opened by this server. alice pastes it again on their MCP servers page at " + page},
		{name: "oauth agent on agents own denies", kind: CredentialOAuth, agents: AgentsOwn, runtime: RuntimeRemote, caller: agent,
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own. An agent cannot sign in through a browser. An administrator sets credential.agents on github to sponsor so it runs on alice's sign-in once alice allows it, or to shared or client_credentials"},
		{name: "oauth agent on agents own without a sponsor", kind: CredentialOAuth, agents: AgentsOwn, runtime: RuntimeRemote, caller: orphan,
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own. An agent cannot sign in through a browser. An administrator sets credential.agents on github to shared or client_credentials"},
		{name: "oauth agent without a sponsor", kind: CredentialOAuth, agents: AgentsSponsor, runtime: RuntimeRemote, caller: orphan,
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own and no sponsor whose connection it could use. An agent cannot sign in through a browser. An administrator sets credential.agents on github to shared or client_credentials"},
		{name: "oauth sponsor row without opt-in", kind: CredentialOAuth, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			users:   map[string]row{"alice": {Secret: sponsorOK, Present: true}},
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own, and its sponsor alice has not allowed agents on their github connection. alice allows it on their MCP servers page at " + page},
		{name: "oauth sponsor without a row", kind: CredentialOAuth, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own, and its sponsor alice has no github connection either. alice connects on their MCP servers page at " + page + " and allows agents there"},
		{name: "oauth agent on agents shared without a shared row", kind: CredentialOAuth, agents: AgentsShared, runtime: RuntimeRemote, caller: agent,
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own and no shared secret is set for the server. An administrator sets a shared one with strazactl apps secret set github, which asks for the value at a hidden prompt"},
		{name: "oauth sponsor row expired", kind: CredentialOAuth, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			users:   map[string]row{"alice": {Present: true, ExpiresAt: &past, AllowAgents: true}},
			wantErr: "alice's sign-in for app github expired on " + day + " (as it was recorded). alice signs in again on their MCP servers page at " + page},
		{name: "oauth own row expired", kind: CredentialOAuth, runtime: RuntimeRemote, caller: human,
			users:   map[string]row{"alice": {Present: true, ExpiresAt: &past}},
			wantErr: "your sign-in for app github expired on " + day + " (as it was recorded). Sign in again on your MCP servers page at " + page},
		{name: "oauth own row unopenable", kind: CredentialOAuth, runtime: RuntimeRemote, caller: human,
			users:   map[string]row{"alice": {Present: true}},
			wantErr: "your sign-in for app github cannot be opened by this server. Sign in again on your MCP servers page at " + page},
		{name: "agent own row beats the sponsor's", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRemote, caller: agent,
			users: map[string]row{"joe": {Secret: ok, Present: true}, "alice": {Secret: sponsorOK, Present: true, AllowAgents: true}}, wantSource: SourceOwn},
		{name: "agent on agents shared", kind: CredentialToken, agents: AgentsShared, runtime: RuntimeRemote, caller: agent, shared: shared, wantSource: SourceShared},
		{name: "agent on agents shared without a shared row", kind: CredentialToken, agents: AgentsShared, runtime: RuntimeRemote, caller: agent,
			wantErr: "agent joe-java-developer-agent has no token for app github and no shared secret is set for the server. Its sponsor alice sets one on their MCP servers page at " + page + ", or an administrator sets it with " + admin + ", or a shared one with strazactl apps secret set github, which asks for the value at a hidden prompt"},
		{name: "token on a command runtime never resolves", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeCommand, caller: agent,
			users:   map[string]row{"joe": {Secret: ok, Present: true}, "alice": {Secret: sponsorOK, Present: true, AllowAgents: true}},
			wantErr: "app github runs as one command process and cannot carry a credential per caller. Its manifest must use kind static"},
		{name: "oauth on an oci runtime never resolves", kind: CredentialOAuth, agents: AgentsShared, runtime: RuntimeOCI, caller: human, shared: shared,
			users:   map[string]row{"alice": {Secret: ok, Present: true}},
			wantErr: "app github runs as one oci process and cannot carry a credential per caller. Its manifest must use kind static"},
		{name: "client credentials: an agent runs on its own client's token", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentCC,
			wantSource: SourceClientCredentials, wantID: "client_credentials:app-1:joe", wantFetch: &joeRequest},
		{name: "client credentials: an agent without a sponsor needs none", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: orphanCC,
			wantSource: SourceClientCredentials, wantID: "client_credentials:app-1:joe", wantFetch: &joeRequest},
		{name: "client credentials: an agent's Entra agent identity rides along", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentEntra,
			wantSource: SourceClientCredentials, wantID: "client_credentials:app-1:joe", wantFetch: &joeEntraRequest},
		{name: "client credentials: a person with an Entra agent identity is never asked for", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: humanEntra,
			wantErr: "MCP server github needs your own keycloak sign-in and you have not connected. Run straza connect github, or sign in on your MCP servers page at " + page},
		{name: "client credentials: a person is untouched", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: humanCC,
			wantErr: "MCP server github needs your own keycloak sign-in and you have not connected. Run straza connect github, or sign in on your MCP servers page at " + page},
		{name: "client credentials: a person keeps their own sign-in", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: humanCC,
			users: map[string]row{"alice": {Secret: ok, Present: true}}, wantSource: SourceOwn},
		{name: "client credentials: an agent's stored sign-in wins", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentCC,
			users: map[string]row{"joe": {Secret: ok, Present: true}}, wantSource: SourceOwn},
		{name: "client credentials: an agent's expired sign-in denies and nothing is fetched", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentCC,
			users:   map[string]row{"joe": {Present: true, ExpiresAt: &past}},
			wantErr: "your sign-in for app github expired on " + day + " (as it was recorded). Sign in again on your MCP servers page at " + page},
		{name: "client credentials: the sponsor's sign-in is never used", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentCC,
			users:      map[string]row{"alice": {Secret: sponsorOK, Present: true, AllowAgents: true}},
			wantSource: SourceClientCredentials, wantID: "client_credentials:app-1:joe", wantFetch: &joeRequest},
		{name: "client credentials: a refusal passes through whole", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentCC,
			tokensErr: errors.New(refused), wantFetch: &joeRequest, wantErr: refused},
		{name: "client credentials: a refusal known before the provider is asked", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentEntra,
			tokensErr: errors.New(refused), readyErr: errors.New(refused), wantFetch: &joeEntraRequest, wantErr: refused},
		{name: "client credentials on a command runtime never resolves", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeCommand, caller: agentCC,
			wantErr: "app github runs as one command process and cannot carry a credential per caller. Its manifest must use kind static"},
		{name: "client credentials without the lane denies", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRemote, caller: agentCC, noLane: true,
			wantErr: "agent joe-java-developer-agent could not get a github token, because this strazad started without its client credentials lane. An administrator reads the strazad log from its start"},
		{name: "token on an oci runtime with a usable own row never resolves", kind: CredentialToken, runtime: RuntimeOCI, caller: human,
			users:   map[string]row{"alice": {Secret: ok, Present: true}},
			wantErr: "app github runs as one oci process and cannot carry a credential per caller. Its manifest must use kind static"},
		{name: "rest: own row wins, token", kind: CredentialToken, runtime: RuntimeRest, caller: human, users: map[string]row{"alice": {Secret: ok, Present: true}}, wantSource: SourceOwn},
		{name: "rest: own row wins, oauth", kind: CredentialOAuth, runtime: RuntimeRest, caller: human, users: map[string]row{"alice": {Secret: ok, Present: true}}, wantSource: SourceOwn},
		{name: "rest: no token row denies", kind: CredentialToken, runtime: RuntimeRest, caller: human,
			wantErr: "MCP server github needs your own token and none is stored for you. Run straza connect github, or paste one on your MCP servers page at " + page},
		{name: "rest: no oauth row denies", kind: CredentialOAuth, runtime: RuntimeRest, caller: human,
			wantErr: "MCP server github needs your own keycloak sign-in and you have not connected. Run straza connect github, or sign in on your MCP servers page at " + page},
		{name: "rest: expired own row denies", kind: CredentialToken, runtime: RuntimeRest, caller: human,
			users:   map[string]row{"alice": {Present: true, ExpiresAt: &past}},
			wantErr: "your token for app github expired on " + day + " (as it was recorded). Paste a new one on your MCP servers page at " + page},
		{name: "rest: unopenable own row denies", kind: CredentialToken, runtime: RuntimeRest, caller: human, users: map[string]row{"alice": {Present: true}},
			wantErr: "your token for app github cannot be opened by this server. Paste it again on your MCP servers page at " + page, wantFault: true},
		{name: "rest: sponsor with opt-in", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRest, caller: agent,
			users: map[string]row{"alice": {Secret: sponsorOK, Present: true, AllowAgents: true}}, wantSource: SourceSponsor, wantOwner: "alice"},
		{name: "rest: sponsor without opt-in", kind: CredentialToken, agents: AgentsSponsor, runtime: RuntimeRest, caller: agent,
			users:   map[string]row{"alice": {Secret: sponsorOK, Present: true}},
			wantErr: "agent joe-java-developer-agent has no token for app github, and its sponsor alice has not allowed agents on their github connection. alice allows it on their MCP servers page at " + page + ", or an administrator sets the agent's own with " + admin},
		{name: "rest: oauth sponsor without opt-in", kind: CredentialOAuth, agents: AgentsSponsor, runtime: RuntimeRest, caller: agent,
			users:   map[string]row{"alice": {Secret: sponsorOK, Present: true}},
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own, and its sponsor alice has not allowed agents on their github connection. alice allows it on their MCP servers page at " + page},
		{name: "rest: agents shared", kind: CredentialToken, agents: AgentsShared, runtime: RuntimeRest, caller: agent, shared: shared, wantSource: SourceShared},
		{name: "rest: agents shared, no shared row, oauth", kind: CredentialOAuth, agents: AgentsShared, runtime: RuntimeRest, caller: agent,
			wantErr: "agent joe-java-developer-agent has no github sign-in of its own and no shared secret is set for the server. An administrator sets a shared one with strazactl apps secret set github, which asks for the value at a hidden prompt"},
		{name: "rest: client credentials", kind: CredentialOAuth, agents: AgentsClientCredentials, runtime: RuntimeRest, caller: agentCC,
			wantSource: SourceClientCredentials, wantID: "client_credentials:app-1:joe", wantFetch: &joeRequest},
		{name: "rest: agents own denies", kind: CredentialToken, agents: AgentsOwn, runtime: RuntimeRest, caller: agent,
			wantErr: "agent joe-java-developer-agent has no token for app github. Its sponsor alice sets one on their MCP servers page at " + page + ", or an administrator sets it with " + admin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			secrets := &tableSecrets{shared: map[string]*Secret{}, users: map[string]map[string]UserCredential{}}
			if tc.shared != nil {
				secrets.shared["app-1"] = tc.shared
			}
			secrets.users["app-1"] = tc.users
			tokens := &tableTokens{err: tc.tokensErr, readyErr: tc.readyErr}
			opts := Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, ConnectPageURL: page, ClientTokens: tokens}
			if tc.noPage {
				opts.ConnectPageURL = ""
			}
			if tc.noLane {
				opts.ClientTokens = nil
			}
			mgr := New(opts)
			mf := callerManifest(tc.kind, tc.agents, tc.runtime)
			var rt Runtime = NewRemoteRuntime("github", RemoteSpec{URL: "http://127.0.0.1:9/mcp"}, nil, nil)
			if tc.runtime == RuntimeRest {
				rt = NewRestRuntime("github", *mf.Straza.Runtime.Rest, mf.Straza.Credential.Inject, nil)
			}
			mgr.byName["github"] = &instance{app: store.App{ID: "app-1", Name: "github"}, manifest: mf, runtime: rt}
			wantReady := tc.wantErr
			if tc.wantFetch != nil {
				wantReady = errText(tc.readyErr) // the provider can refuse too, and it is not asked
			}
			ready, err := mgr.CredentialReady("github", tc.caller)
			if errText(err) != wantReady || ready.Secret != nil || len(tokens.requests) != 0 {
				t.Errorf("CredentialReady = %+v, %v after %d token requests\nwant %q and no request", ready, err, len(tokens.requests), wantReady)
			}
			if tc.wantFetch != nil && (len(tokens.asked) != 1 || tokens.asked[0] != *tc.wantFetch) {
				t.Errorf("Ready was asked about %+v, want exactly %+v", tokens.asked, *tc.wantFetch)
			}
			if err == nil && tc.wantFetch == nil && (ready.Source != tc.wantSource || ready.Owner != tc.wantOwner) {
				t.Errorf("CredentialReady names the source %q of %q, want %q of %q", ready.Source, ready.Owner, tc.wantSource, tc.wantOwner)
			}
			if tc.wantFault && !ServerFault(err) {
				t.Errorf("ServerFault(%v) = false, want a fault of this server", err)
			}
			got, err := mgr.Credential(context.Background(), "github", tc.caller)
			switch {
			case tc.wantFetch == nil && len(tokens.requests) != 0:
				t.Errorf("a token was asked for on a path that must never ask: %+v", tokens.requests)
			case tc.wantFetch != nil && (len(tokens.requests) != 1 || tokens.requests[0] != *tc.wantFetch):
				t.Errorf("token requests = %+v, want exactly %+v", tokens.requests, *tc.wantFetch)
			}
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if tc.noPage && strings.Contains(err.Error(), " at ") {
					t.Errorf("a bare manager rendered a page URL: %v", err)
				}
				if got.Secret != nil {
					t.Errorf("a deny handed out a secret: %+v", got)
				}
				if tc.wantFault && !ServerFault(err) {
					t.Errorf("ServerFault(%v) = false, want a fault of this server", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Credential: %v", err)
			}
			if got.Source != tc.wantSource || got.Owner != tc.wantOwner {
				t.Errorf("resolved source %q owner %q, want %q %q", got.Source, got.Owner, tc.wantSource, tc.wantOwner)
			}
			if tc.wantSource != "" && got.Secret == nil {
				t.Error("resolved without a secret")
			}
			if tc.wantID != "" && (got.Secret.ID != tc.wantID || got.Secret.Value != "client-tok-1") {
				t.Errorf("secret = %s with value %q, want %s with the fetched token", got.Secret.ID, got.Secret.Value, tc.wantID)
			}
		})
	}
}

// callerManifest builds a manifest struct directly, bypassing Parse, so the
// resolver's own runtime check is exercised on combinations Parse refuses.
func callerManifest(kind, agents, runtime string) Manifest {
	m := Manifest{
		APIVersion: APIVersion, Kind: "App", Metadata: Metadata{Name: "github"},
		Server: map[string]any{"name": "straza.test/github", "version": "1.0.0"},
		Straza: Extensions{Runtime: RuntimeSpec{Kind: runtime}},
	}
	switch runtime {
	case RuntimeRemote:
		m.Straza.Runtime.Remote = &RemoteSpec{URL: "http://127.0.0.1:9/mcp"}
	case RuntimeCommand:
		m.Straza.Runtime.Command = &CommandSpec{Exec: "npx"}
	case RuntimeOCI:
		m.Straza.Runtime.OCI = &OCISpec{Image: "example/mcp:1"}
	case RuntimeRest:
		m.Straza.Runtime.Rest = &RestSpec{BaseURL: "http://127.0.0.1:9/v1", Tools: []RestTool{restTool("items_get", "read", "GET", "/items")}}
	}
	if kind != CredentialNone {
		m.Straza.Credential = &CredentialSpec{Kind: kind, Agents: agents, Inject: &InjectSpec{As: InjectHeader, Name: "Authorization", Template: "Bearer {{secret}}"}}
		if kind == CredentialOAuth {
			m.Straza.Credential.OAuth = &OAuthSpec{Provider: "keycloak"}
		}
	}
	return m
}

// TestSharedCredentialByRuntime pins the stored secret a static server's
// call runs on, for a caller let through by the role r-b. A remote or rest
// server answers r-b's row, else the server's row, and never another role's
// row, and with neither it denies with the sentence that names r-b. A
// command or oci process runs every call on the secret it started with,
// AppSecret's, so the call answers that row whatever r-b holds, and with no
// row at all it denies with the sentence that names no role.
func TestSharedCredentialByRuntime(t *testing.T) {
	ra := &Secret{ID: "row-r-a", Value: "secret of r-a"}
	rb := &Secret{ID: "row-r-b", Value: "secret of r-b"}
	server := &Secret{ID: "row-server", Value: "secret of the server"}
	const withRole = "app github requires a credential, and none is stored for the server or for the role r-b, which lets you call this tool. " +
		"An administrator sets one with strazactl apps secret set github, which asks for the value at a hidden prompt, or adds --role r-b to set it for that role alone"
	const noRole = "app github requires a credential and none is stored for the server. " +
		"An administrator sets one with strazactl apps secret set github, which asks for the value at a hidden prompt"
	setups := []struct {
		name          string
		server        *Secret
		roles         map[string]*Secret
		process, call *Secret // the row a process runtime and a remote or rest runtime answer
		processErr    string
		callErr       string
	}{
		{name: "role rows r-a and r-b only", roles: map[string]*Secret{"r-a": ra, "r-b": rb}, process: ra, call: rb},
		{name: "a server row and r-a's row", server: server, roles: map[string]*Secret{"r-a": ra}, process: server, call: server},
		{name: "no row at all", processErr: noRole, callErr: withRole},
		{name: "a server row and rows of r-a and r-b", server: server, roles: map[string]*Secret{"r-a": ra, "r-b": rb}, process: server, call: rb},
		{name: "r-a's row only", roles: map[string]*Secret{"r-a": ra}, process: ra, callErr: withRole},
	}
	for _, runtime := range []string{RuntimeCommand, RuntimeOCI, RuntimeRemote, RuntimeRest} {
		for _, su := range setups {
			t.Run(runtime+": "+su.name, func(t *testing.T) {
				want, wantErr := su.call, su.callErr
				process := runtime == RuntimeCommand || runtime == RuntimeOCI
				if process {
					want, wantErr = su.process, su.processErr
				}
				mgr := New(Options{Store: testStore(t), Secrets: &roleSecrets{server: su.server, roles: su.roles}, HealthInterval: time.Hour})
				mf := callerManifest(CredentialStatic, "", runtime)
				var rt Runtime = NewRemoteRuntime("github", RemoteSpec{URL: "http://127.0.0.1:9/mcp"}, nil, nil)
				if runtime == RuntimeRest {
					rt = NewRestRuntime("github", *mf.Straza.Runtime.Rest, mf.Straza.Credential.Inject, nil)
				}
				inst := &instance{app: store.App{ID: "app-1", Name: "github"}, manifest: mf, runtime: rt}
				if _, _, row := mgr.commandEnvSecret(inst); process && row != nil {
					inst.spawnRow = &Secret{ID: row.ID} // as the spawn records the row it injects
				}
				mgr.byName["github"] = inst
				if ready, err := mgr.CredentialReady("github", Caller{UserID: "u-kim", User: "kim", GrantingRole: "r-b"}); errText(err) != wantErr || ready.Secret != nil {
					t.Errorf("CredentialReady = %+v, %v\nwant %q", ready, err, wantErr)
				}
				got, err := mgr.Credential(context.Background(), "github", Caller{UserID: "u-kim", User: "kim", GrantingRole: "r-b"})
				if wantErr != "" {
					if err == nil || err.Error() != wantErr || got.Secret != nil {
						t.Errorf("Credential = %+v, %v\nwant the deny %q", got, err, wantErr)
					}
					return
				}
				if err != nil || got.Secret == nil || got.Secret.ID != want.ID || (!process && got.Secret.Value != want.Value) || got.Source != SourceShared {
					t.Errorf("Credential = %+v, %v, want the row %s with the source shared", got, err, want.ID)
				}
			})
		}
	}
}

// TestProcessCallNamesItsStartRow pins the stored row that a call of a
// command or oci server names: the row its process was started with, whose
// value the process carries. SecretUpdated starts the process again when a
// start would now use another row or another value, so after a new server
// row, a server row set over a role's, a server row removed while a role
// row remains and a secret set again in place, a call names the row that
// counts now. A process stopped and started again names the row of the new
// start. The call's credential passes Manager.Call.
func TestProcessCallNamesItsStartRow(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	old := DefaultDockerBin
	DefaultDockerBin = exe
	t.Cleanup(func() { DefaultDockerBin = old })
	rowOld := &Secret{ID: "row-old", Value: "value-of-row-old"}
	ra := &Secret{ID: "row-r-a", Value: "secret of r-a"}
	server := &Secret{ID: "row-server", Value: "secret of the server"}
	rowNew := &Secret{ID: "row-new", Value: "value-of-row-new"}
	again := &Secret{ID: server.ID, Value: "secret of the server, set again"}
	setServer := func(s *roleSecrets, v *Secret) {
		s.mu.Lock()
		s.server = v
		s.mu.Unlock()
	}
	updated := func(t *testing.T, mgr *Manager, appID string) {
		t.Helper()
		mgr.SecretUpdated(context.Background(), appID)
		waitStatus(t, mgr, "proc", StatusRunning)
	}
	rows := []struct {
		name, runtime string
		server        *Secret
		roles         map[string]*Secret
		after         func(t *testing.T, mgr *Manager, s *roleSecrets, appID string)
		want          *Secret
	}{
		{name: "a new server row after the start", runtime: RuntimeCommand, server: rowOld, want: rowNew,
			after: func(t *testing.T, mgr *Manager, s *roleSecrets, appID string) {
				setServer(s, rowNew)
				updated(t, mgr, appID)
			}},
		{name: "a server row set after a start on a role's row", runtime: RuntimeCommand, roles: map[string]*Secret{"r-a": ra}, want: server,
			after: func(t *testing.T, mgr *Manager, s *roleSecrets, appID string) {
				setServer(s, server)
				updated(t, mgr, appID)
			}},
		{name: "the server row removed while a role row remains", runtime: RuntimeCommand, server: server, roles: map[string]*Secret{"r-a": ra}, want: ra,
			after: func(t *testing.T, mgr *Manager, s *roleSecrets, appID string) {
				setServer(s, nil)
				updated(t, mgr, appID)
			}},
		{name: "the secret set again in place", runtime: RuntimeCommand, server: server, want: again,
			after: func(t *testing.T, mgr *Manager, s *roleSecrets, appID string) {
				setServer(s, again)
				updated(t, mgr, appID)
			}},
		{name: "a stopped process started again", runtime: RuntimeCommand, roles: map[string]*Secret{"r-a": ra}, want: server,
			after: func(t *testing.T, mgr *Manager, s *roleSecrets, _ string) {
				setServer(s, server)
				if _, err := mgr.Disable(context.Background(), "proc"); err != nil {
					t.Fatal(err)
				}
				if _, err := mgr.Enable(context.Background(), "proc"); err != nil {
					t.Fatal(err)
				}
				waitStatus(t, mgr, "proc", StatusRunning)
			}},
		{name: "an oci server row set after a start on a role's row", runtime: RuntimeOCI, roles: map[string]*Secret{"r-a": ra}, want: server,
			after: func(t *testing.T, mgr *Manager, s *roleSecrets, appID string) {
				setServer(s, server)
				updated(t, mgr, appID)
			}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			secrets := &roleSecrets{server: row.server, roles: row.roles}
			mgr := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour})
			t.Cleanup(mgr.stopAll)
			spec := helperSpec(t)
			rt := RuntimeSpec{Kind: RuntimeCommand, Command: &spec}
			if row.runtime == RuntimeOCI {
				rt = RuntimeSpec{Kind: RuntimeOCI, OCI: &OCISpec{Image: "straza.test/fake-image", Sandbox: "none", Env: spec.Env}}
			}
			raw, err := (Manifest{
				APIVersion: APIVersion, Kind: "App", Metadata: Metadata{Name: "proc"},
				Server: map[string]any{"name": "straza.test/proc", "version": "1.0.0"},
				Straza: Extensions{Runtime: rt, Credential: &CredentialSpec{Kind: CredentialStatic, Inject: &InjectSpec{As: InjectEnv, Name: "GITHUB_TOKEN"}}},
			}).YAML()
			if err != nil {
				t.Fatal(err)
			}
			mf, err := Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			app, err := mgr.Install(ctx, mf, store.AppSourceAPI)
			if err != nil {
				t.Fatal(err)
			}
			waitStatus(t, mgr, "proc", StatusRunning)
			row.after(t, mgr, secrets, app.ID)

			got, err := mgr.Credential(ctx, "proc", Caller{UserID: "u-kim", User: "kim", GrantingRole: "r-b"})
			if err != nil || got.Secret == nil || got.Secret.ID != row.want.ID || got.Source != SourceShared {
				t.Fatalf("Credential = %+v %+v, %v, want the row %s with the source shared", got, got.Secret, err, row.want.ID)
			}
			mgr.mu.RLock()
			inst := mgr.byName["proc"]
			mgr.mu.RUnlock()
			res, err := inst.runtime.Call(ctx, CallInput{Tool: "env", Args: []byte(`{"name":"GITHUB_TOKEN"}`), Secret: got.Secret})
			if carried := strings.Join(restTexts(res), ""); err != nil || carried != row.want.Value {
				t.Errorf("the process carries %q, %v, want the value of %s", carried, err, row.want.ID)
			}
			res, err = mgr.Call(ctx, "ses-1", "", "proc", "echo", []byte(`{"text":"hi"}`), got.Secret, nil)
			if text := strings.Join(restTexts(res), ""); err != nil || text != "echo: hi" {
				t.Errorf("a call on the credential = %q, %v, want echo: hi", text, err)
			}
		})
	}
}

// TestProbeWithByRuntime: the paste-time probe tests a token against a
// remote server and answers tested; a rest server answers untested with no
// error and sends no request, because an API has no request safe to send as
// a test; a process runtime answers untested with the one-identity sentence.
func TestProbeWithByRuntime(t *testing.T) {
	mgr, _ := testManager(t)
	ctx := context.Background()
	mgr.byName["proc"] = &instance{
		app:      store.App{ID: "app-2", Name: "proc"},
		manifest: helperManifest(t, "proc", nil),
		runtime:  NewCommandRuntime("proc", helperSpec(t), nil, NewRing(8)),
	}
	api := newRestAPI(t, answerWith(200, "fine"))
	if _, err := mgr.Install(ctx, restManifest(t, api.URL, `{kind: token, inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}}`, restOKTool), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "api", StatusRunning)
	up := newUpstreamEcho(t)
	far := callerManifest(CredentialToken, "", RuntimeRemote)
	far.Metadata.Name, far.Straza.Runtime.Remote.URL = "far", up.URL
	if _, err := mgr.Install(ctx, far, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "far", StatusRunning)
	rows := []struct {
		name, app string
		tested    bool
		wantErr   string
	}{
		{"a command server", "proc", false, "app proc runs as one process and cannot take a credential per caller"},
		{"a rest server", "api", false, ""},
		{"a remote server", "far", true, ""},
	}
	for _, row := range rows {
		tested, err := mgr.ProbeWith(ctx, row.app, &Secret{ID: "probe", Value: "tok-pasted"})
		if tested != row.tested || errText(err) != row.wantErr {
			t.Errorf("%s: ProbeWith = %v, %v, want %v, %q", row.name, tested, err, row.tested, row.wantErr)
		}
	}
	if n := api.hits.Load(); n != 0 {
		t.Errorf("the rest server's API got %d requests, want 0", n)
	}
	if !up.sawAuth("Bearer tok-pasted") {
		t.Error("the remote server never saw the pasted token")
	}
}

// staticRemoteManifest builds a validated remote manifest whose credential is
// the server's own static secret, injected as a header.
func staticRemoteManifest(t *testing.T, name, url string) Manifest {
	t.Helper()
	mf, err := Parse([]byte("apiVersion: straza.dev/v1beta1\n" +
		"kind: App\n" +
		"metadata: {name: " + name + "}\n" +
		"server: {name: straza.test/" + name + ", version: \"1.0.0\"}\n" +
		"straza:\n" +
		"  runtime:\n" +
		"    kind: remote\n" +
		"    remote: {url: " + url + "}\n" +
		"  credential:\n" +
		"    kind: static\n" +
		"    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"))
	if err != nil {
		t.Fatalf("static remote manifest invalid: %v", err)
	}
	return mf
}

// TestCredentiallessHealthReason pins the health reason of a server whose
// manifest takes a secret that nobody has set. The operator reads one plain
// sentence, the same one after the install probe and after the liveness ping,
// because the reason is printed straight after "Health: degraded," and in the
// REASON column of apps list, where a package name or a probe phase would
// read as noise.
func TestCredentiallessHealthReason(t *testing.T) {
	mgr, _ := testManager(t)
	ctx := context.Background()
	const want = "requires a credential and none is stored"

	if _, err := mgr.Install(ctx, staticRemoteManifest(t, "scout-tools", "http://127.0.0.1:9/mcp"), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	if got := waitStatus(t, mgr, "scout-tools", StatusDegraded).Detail; got != want {
		t.Errorf("reason after the install probe = %q, want %q", got, want)
	}
	pinged, ok := mgr.HealthCheckOne(ctx, "scout-tools")
	if !ok {
		t.Fatal("HealthCheckOne: an installed app reported not managed")
	}
	if pinged.Detail != want {
		t.Errorf("reason after the liveness ping = %q, want %q", pinged.Detail, want)
	}
}
