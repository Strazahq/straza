package drafts

import (
	"reflect"
	"testing"
)

// TestCheckRefusesCommandServers: a server that refuses command servers
// refuses a draft that puts one, with the sentence and the fix the manager's
// CheckRuntime answers, and passes a remote server. A server that runs
// command servers passes the same draft. Every World passes a rest server
// of each credential kind, a caller's sign-in through a provider the World
// has.
func TestCheckRefusesCommandServers(t *testing.T) {
	t.Parallel()
	command := App{Runtime: "command", Exec: "/usr/local/bin/files-mcp", Credential: CredentialNone}
	remote := App{Runtime: "remote", URL: "https://files.example.com", Credential: CredentialNone}
	rest := func(cred string) App {
		app := App{Runtime: "rest", URL: "https://api.files.example.com/v1", Credential: cred, Offered: []string{"list"}, ReadOnly: []string{"list"},
			Tools: []RestTool{{Name: "list", Access: "read", Request: "GET /files", Key: "GET /files"}}}
		if cred == CredentialOAuth {
			app.Provider = "entra"
		}
		return app
	}
	refused := []Finding{{Code: "app.runtime", Class: ClassRefused, Object: "App/files",
		Sentence: "files runs as a command, which this server refuses under the enterprise profile, because the process would run inside Straza with access to its keys and database.",
		Fix:      "Run the server as its own service or pod and add it as a remote server over HTTP."}}
	cases := []struct {
		name   string
		refuse bool
		app    App
		want   []Finding
	}{
		{"enterprise refuses a command server", true, command, refused},
		{"enterprise passes a remote server", true, remote, []Finding{}},
		{"standalone passes a command server", false, command, []Finding{}},
		{"standalone passes a rest server with a service token", false, rest(credentialServiceToken), []Finding{}},
		{"enterprise passes a rest server with a service token", true, rest(credentialServiceToken), []Finding{}},
		{"enterprise passes a rest server with each caller's sign-in", true, rest(CredentialOAuth), []Finding{}},
		{"standalone passes a rest server with each caller's sign-in", false, rest(CredentialOAuth), []Finding{}},
		{"standalone passes a rest server with each caller's token", false, rest(CredentialToken), []Finding{}},
		{"enterprise passes a rest server with each caller's token", true, rest(CredentialToken), []Finding{}},
		{"standalone passes a rest server with no credential", false, rest(CredentialNone), []Finding{}},
		{"enterprise passes a rest server with no credential", true, rest(CredentialNone), []Finding{}},
		{"standalone passes a rest server with a static secret", false, rest(credentialStatic), []Finding{}},
		{"standalone passes a remote server", false, remote, []Finding{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := checkWorld()
			w.RefuseCommand = tc.refuse
			d := stamped(w, appPut("files"))
			v := Check(w, d, CheckInput{Apps: map[string]App{"files": tc.app}, Now: checkNow})
			if !reflect.DeepEqual(v.Refused, tc.want) {
				t.Errorf("Refused\n got %+v\nwant %+v", v.Refused, tc.want)
			}
			// A check stops at its first refusal, so a refused server shows
			// the refusal and no risk or warning line.
			if len(tc.want) > 0 && (len(v.Risks) > 0 || len(v.Warnings) > 0) {
				t.Errorf("a refused check answered risks %q and warnings %q", riskLines(v.Risks), findingLines(v.Warnings))
			}
		})
	}
}
