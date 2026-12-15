package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// TestConnectFinishRefusedRecord pins the admin.refused record of POST
// /v1/connect/callback (spec/events revision 86). A state another user
// started writes exactly one, with the signed-in user as actor on the session
// lane, the route, 403, the id of the MCP server the state names as target
// and the fixed reason, beside its oauth.connect.refused event. Every other
// answer of the route writes none: a refused session, a malformed body or
// state, a server that is gone or takes no sign-in of its own, a code the
// provider rejects and a sign-in that lands.
func TestConnectFinishRefusedRecord(t *testing.T) {
	t.Parallel()
	gh := startGithubMock(t)
	provider := startOAuthProviderMock(t, 0)
	app, base := testApp(t, withOAuthGithub(provider))
	ctx := context.Background()
	alice := seedGatewayUser(t, app, "alice", "dev")
	ivan := seedGatewayUser(t, app, "ivan", "dev")
	lars := seedGatewayUser(t, app, "lars", "dev")
	github := installOAuthGithubApp(t, app, gh.URL)
	plain, err := app.store.Apps().Create(ctx, store.App{Name: "plain", RuntimeKind: "remote", Manifest: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	aliceTok := sessionToken(t, base, "alice")
	larsTok := sessionToken(t, base, "lars")
	app.denylist.revokeUser(lars.ID)

	const gone = "01a14dd5-81eb-76d2-b8ad-de5c87259abf"
	state := func(userID, appID string) string {
		s, err := app.tokens.MintConnectState(userID, appID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fixed := func(code, st string) func(*testing.T) map[string]string {
		return func(*testing.T) map[string]string { return map[string]string{"code": code, "state": st} }
	}
	signIn := func(t *testing.T) map[string]string {
		authorize, _, _ := startConnect(t, base, aliceTok)
		resp, _ := browserReturn(t, authorize, provider, "alice")
		handed := handedOver(t, resp)
		return map[string]string{"code": handed.Get("code"), "state": handed.Get("state")}
	}

	cases := []struct {
		name   string
		tok    string
		body   func(*testing.T) map[string]string
		status int
		target string // the record's target; empty wants no record
	}{
		{"a state another user started", aliceTok, fixed("c", state(ivan.ID, github.ID)), http.StatusForbidden, github.ID},
		{"another user's state for a server that is gone", aliceTok, fixed("c", state(ivan.ID, gone)), http.StatusForbidden, gone},
		{"no session", "", fixed("c", state(ivan.ID, github.ID)), http.StatusUnauthorized, ""},
		{"a locked user's session", larsTok, fixed("c", state(ivan.ID, github.ID)), http.StatusForbidden, ""},
		{"no code", aliceTok, fixed("", state(alice.ID, github.ID)), http.StatusBadRequest, ""},
		{"a garbage state", aliceTok, fixed("c", "not-a-state"), http.StatusBadRequest, ""},
		{"an own state for a server that is gone", aliceTok, fixed("c", state(alice.ID, gone)), http.StatusBadRequest, ""},
		{"an own state for a server without a sign-in of its own", aliceTok, fixed("c", state(alice.ID, plain.ID)), http.StatusBadRequest, ""},
		{"a code the provider rejects", aliceTok, fixed("made-up", state(alice.ID, github.ID)), http.StatusBadGateway, ""},
		{"an own sign-in that lands", aliceTok, signIn, http.StatusOK, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body(t)
			var status int
			added := recordsDuring(t, app, func() { status, _ = finishConnect(t, base, tc.tok, body) })
			if status != tc.status {
				t.Fatalf("finish = %d, want %d", status, tc.status)
			}
			var refused []map[string]any
			connectRefused := 0
			for _, line := range added {
				subject, raw, _ := strings.Cut(line, " ")
				var data map[string]any
				if err := json.Unmarshal([]byte(raw), &data); err != nil {
					t.Fatal(err)
				}
				switch {
				case subject == "straza.audit.admin" && data["action"] == actionAdminRefused:
					refused = append(refused, data)
				case subject == "straza.identity.updated" && data["action"] == "oauth.connect.refused":
					connectRefused++
				}
			}
			if tc.target == "" {
				if len(refused) != 0 {
					t.Errorf("admin.refused records = %v, want none", refused)
				}
				return
			}
			if len(refused) != 1 {
				t.Fatalf("admin.refused records = %d %v, want exactly one", len(refused), refused)
			}
			want := map[string]any{"action": actionAdminRefused, "actor": "alice", "actorId": alice.ID, "actorVia": "session",
				"route": "POST /v1/connect/callback", "httpStatus": http.StatusForbidden, "target": tc.target,
				"reason": "the state names another user"}
			if string(mustJSON(refused[0])) != string(mustJSON(want)) {
				t.Errorf("the record\n got %s\nwant %s", mustJSON(refused[0]), mustJSON(want))
			}
			if connectRefused != 1 {
				t.Errorf("oauth.connect.refused events = %d, want 1 beside the record", connectRefused)
			}
		})
	}
}
