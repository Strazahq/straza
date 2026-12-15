package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestScopeRefusal pins the sentence that refuses a caller a route whose
// scope its grants lack, on a read and on a write: an admin API token is
// told that its scopes cannot change and how to mint one that holds the
// scope, and a person's session to ask for a role that grants it. The
// admin API's guard answers it on the wire, and the drafts guard builds the
// same words for a write, so a direct route and its draft cannot drift
// apart. A person whose roles open no area keeps its own sentence.
func TestScopeRefusal(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	_, token := mintConnectToken(t, base, root, "auditor", "audit:read")
	mkHuman(t, app, "mia", MCPAdminRole)
	session := loginDeviceFlow(t, base, "mia", "hunter2!")

	const (
		tokenWords = "this admin API token lacks the scope %s, which this route needs. " +
			"A token's scopes cannot be changed, so mint one that holds it in the console under Settings, API tokens, " +
			"or with strazactl api-token create --name NAME --scope %s."
		sessionWords = "your admin roles lack the scope %s, which this route needs. Ask an administrator for a role that grants it."
	)
	auditor, mia := adminAPICaller("auditor", "audit:read"), personCaller("mia", "apps:read", "apps:write")
	nora := personCaller("nora")
	rows := []struct {
		name string
		// bearer and method are the request the admin API's guard refuses
		// on /v1/admin/users, or "" for a row of the drafts guard alone.
		bearer, method string
		// drafts is the drafts guard's caller of the same standing, refused
		// a write on the identity area, or nil for a read.
		drafts *draftCaller
		want   string
	}{
		{"an admin API token on a read", token, http.MethodGet, nil,
			fmt.Sprintf(tokenWords, "identity:read", "identity:read")},
		{"an admin API token on a write", token, http.MethodPost, &auditor,
			fmt.Sprintf(tokenWords, "identity:write", "identity:write")},
		{"a person's session on a read", session, http.MethodGet, nil,
			fmt.Sprintf(sessionWords, "identity:read")},
		{"a person's session on a write", session, http.MethodPost, &mia,
			fmt.Sprintf(sessionWords, "identity:write")},
		{"a person whose roles open no area", "", "", &nora, areaRefusalNoGrants},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.bearer != "" {
				var body any
				if row.method == http.MethodPost {
					body = map[string]any{}
				}
				var answer map[string]any
				code := adminReq(t, row.method, base+"/v1/admin/users", row.bearer, body, &answer)
				if code != http.StatusForbidden || len(answer) != 1 || answer["error"] != row.want {
					t.Errorf("%s /v1/admin/users = %d %v, want 403 with the one field error %q", row.method, code, answer, row.want)
				}
			}
			if row.drafts != nil {
				if got := row.drafts.areaRefusal("identity"); got != row.want {
					t.Errorf("the drafts guard says %q, want %q", got, row.want)
				}
			}
		})
	}
	// A curl user reads the raw body, so the command must reach it as
	// written, with no character the JSON encoder escapes.
	req, err := http.NewRequest(http.MethodGet, base+"/v1/admin/users", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if want := "strazactl api-token create --name NAME --scope identity:read."; !strings.Contains(string(raw), want) {
		t.Errorf("raw body %s, want it to hold %q as written", raw, want)
	}
}
