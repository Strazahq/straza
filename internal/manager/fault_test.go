package manager

import (
	"context"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestCredentialServerFault pins the credential refusals that a failure of
// this strazad causes: a client credentials lane it started without and an
// own row it cannot open, the caller's or the sponsor's. ServerFault finds
// each, and each keeps the sentence its row pins. A refusal the caller or the
// sponsor can fix, such as an expired row or no row at all, is no server
// fault.
func TestCredentialServerFault(t *testing.T) {
	const page = "https://straza.example/self-service/credentials"
	past := time.Now().Add(-time.Hour)
	human := Caller{UserID: "alice", User: "alice"}
	agent := Caller{UserID: "joe", User: "joe-java-developer-agent", Agent: true, Sponsor: "alice", SponsorID: "alice", Session: "ses-1"}
	rows := []struct {
		name, kind, agents string
		caller             Caller
		users              map[string]UserCredential
		noLane             bool
		fault              bool
		want               string
	}{
		{"the client credentials lane is missing", CredentialOAuth, AgentsClientCredentials, agent, nil, true, true,
			"agent joe-java-developer-agent could not get a github token, because this strazad started without its client credentials lane. An administrator reads the strazad log from its start"},
		{"an own token this server cannot open", CredentialToken, "", human, map[string]UserCredential{"alice": {Present: true}}, false, true,
			"your token for app github cannot be opened by this server. Paste it again on your credentials page at " + page},
		{"an own sign-in this server cannot open", CredentialOAuth, "", human, map[string]UserCredential{"alice": {Present: true}}, false, true,
			"your sign-in for app github cannot be opened by this server. Sign in again on your credentials page at " + page},
		{"a sponsor's token this server cannot open", CredentialToken, AgentsSponsor, agent, map[string]UserCredential{"alice": {Present: true, AllowAgents: true}}, false, true,
			"alice's token for app github cannot be opened by this server. alice pastes it again on their credentials page at " + page},
		{"an expired own token", CredentialToken, "", human, map[string]UserCredential{"alice": {Present: true, ExpiresAt: &past}}, false, false,
			"your token for app github expired on " + past.UTC().Format("2006-01-02") + " (as it was recorded). Paste a new one on your credentials page at " + page},
		{"no own token", CredentialToken, "", human, nil, false, false,
			"MCP server github needs your own token and none is stored for you. Run straza connect github, or paste one on your credentials page at " + page},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			secrets := &tableSecrets{shared: map[string]*Secret{}, users: map[string]map[string]UserCredential{"app-1": row.users}}
			opts := Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, ConnectPageURL: page, ClientTokens: &tableTokens{}}
			if row.noLane {
				opts.ClientTokens = nil
			}
			mgr := New(opts)
			mgr.byName["github"] = &instance{
				app:      store.App{ID: "app-1", Name: "github"},
				manifest: callerManifest(row.kind, row.agents, RuntimeRemote),
				runtime:  NewRemoteRuntime("github", RemoteSpec{URL: "http://127.0.0.1:9/mcp"}, nil, nil),
			}
			_, err := mgr.Credential(context.Background(), "github", row.caller)
			if err == nil || err.Error() != row.want || ServerFault(err) != row.fault {
				t.Errorf("err = %v, server fault %v, want %q, server fault %v", err, err != nil && ServerFault(err), row.want, row.fault)
			}
		})
	}
}
