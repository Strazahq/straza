package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// signInAgent is the User-Agent of the browser the sign-in tests post as.
const signInAgent = "Mozilla/5.0 (straza-test) Firefox/142.0"

// noRedirect answers a redirect instead of following it.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// passwordSubmit posts a username and a password to the built-in issuer's
// page, /oidc/authorize or /oidc/device, with agent as the User-Agent, or
// with none when agent is empty. It answers the device code of the grant
// the device page submit names, and "" on the authorize page.
func passwordSubmit(t *testing.T, base, page, username, password, agent string) string {
	t.Helper()
	form := url.Values{"username": {username}, "password": {password}}
	var deviceCode string
	if page == "/oidc/authorize" {
		sum := sha256.Sum256([]byte("a code verifier the test never sends"))
		for k, v := range map[string]string{
			"response_type": "code", "client_id": "straza", "redirect_uri": "http://127.0.0.1:43123/callback",
			"state": "state-1", "nonce": "nonce-1", "code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]),
			"code_challenge_method": "S256",
		} {
			form.Set(k, v)
		}
	} else {
		resp, err := http.PostForm(base+"/oidc/device_authorization", url.Values{"client_id": {"straza"}})
		if err != nil {
			t.Fatal(err)
		}
		var auth map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&auth)
		_ = resp.Body.Close()
		form.Set("user_code", auth["user_code"].(string))
		deviceCode = auth["device_code"].(string)
	}
	req, err := http.NewRequest(http.MethodPost, base+page, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// An empty User-Agent sends none.
	req.Header.Set("User-Agent", agent)
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return deviceCode
}

// TestEmergencySignInRecord pins the chained alarm of an emergency sign-in
// (spec/events revision 86): each password of the break-glass account that
// the built-in issuer accepts, on the authorize page or on the device code
// page and in both profiles, writes exactly one straza.audit.authn login
// success with via password, user, userId, sourceIp and userAgent when the
// request carried one, and no session, harness or reason, before any code
// or grant is redeemed. A refused password writes its failure record and
// no success. Another account's accepted password writes no
// record at submit. The check-in that follows writes its own success via
// id-token. The Warn line and the straza.identity.updated alarm stay.
func TestEmergencySignInRecord(t *testing.T) {
	t.Parallel()
	type submit struct{ page, user, password, agent string }
	// rec is one expected password-lane record: a success or a failure,
	// sent with agent as the User-Agent.
	type rec struct{ outcome, agent string }
	const bgPassword = "vaulted-secret"
	cases := []struct {
		name       string
		enterprise bool
		submits    []submit
		checkin    bool // the last device page submit is redeemed and checked in
		want       []rec
		wantIDTok  int // login successes via id-token
		wantAlarms int // straza.identity.updated breakglass.login events
	}{
		{name: "an accepted emergency password on the authorize page", enterprise: true,
			submits: []submit{{"/oidc/authorize", BreakGlassUsername, bgPassword, signInAgent}},
			want:    []rec{{"success", signInAgent}}, wantAlarms: 1},
		{name: "an accepted emergency password on the device code page", enterprise: true,
			submits: []submit{{"/oidc/device", BreakGlassUsername, bgPassword, signInAgent}},
			want:    []rec{{"success", signInAgent}}, wantAlarms: 1},
		{name: "an accepted emergency password on the standalone authorize page",
			submits: []submit{{"/oidc/authorize", BreakGlassUsername, bgPassword, signInAgent}},
			want:    []rec{{"success", signInAgent}}, wantAlarms: 1},
		{name: "an accepted emergency password on the standalone device code page",
			submits: []submit{{"/oidc/device", BreakGlassUsername, bgPassword, signInAgent}},
			want:    []rec{{"success", signInAgent}}, wantAlarms: 1},
		{name: "an accepted emergency password sent with no user agent", enterprise: true,
			submits: []submit{{"/oidc/authorize", BreakGlassUsername, bgPassword, ""}},
			want:    []rec{{"success", ""}}, wantAlarms: 1},
		{name: "two accepted emergency passwords write two records", enterprise: true,
			submits: []submit{{"/oidc/authorize", BreakGlassUsername, bgPassword, signInAgent}, {"/oidc/device", BreakGlassUsername, bgPassword, signInAgent}},
			want:    []rec{{"success", signInAgent}, {"success", signInAgent}}, wantAlarms: 2},
		{name: "a refused emergency password on the authorize page", enterprise: true,
			submits: []submit{{"/oidc/authorize", BreakGlassUsername, "guess", signInAgent}},
			want:    []rec{{"failure", signInAgent}}},
		{name: "a refused emergency password on the device code page", enterprise: true,
			submits: []submit{{"/oidc/device", BreakGlassUsername, "guess", signInAgent}},
			want:    []rec{{"failure", signInAgent}}},
		{name: "another account's accepted password on the standalone authorize page",
			submits: []submit{{"/oidc/authorize", "kim", "hunter2!", signInAgent}}},
		{name: "another account's accepted password on the standalone device code page",
			submits: []submit{{"/oidc/device", "kim", "hunter2!", signInAgent}}},
		{name: "the check-in that follows writes its own success via id-token", enterprise: true,
			submits: []submit{{"/oidc/device", BreakGlassUsername, bgPassword, signInAgent}}, checkin: true,
			want: []rec{{"success", signInAgent}}, wantIDTok: 1, wantAlarms: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t, func(cfg *config.Config) {
				if tc.enterprise {
					cfg.Profile = config.ProfileEnterprise
				}
			})
			bg := setPasswordDirect(t, app, BreakGlassUsername, bgPassword)
			seedIdentity(t, app) // kim, password hunter2!
			since := outboxSince(t, app)

			var deviceCode string
			for _, s := range tc.submits {
				deviceCode = passwordSubmit(t, base, s.page, s.user, s.password, s.agent)
			}
			if tc.checkin {
				var tok map[string]any
				resp, err := http.PostForm(base+"/oidc/token", url.Values{
					"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
					"device_code": {deviceCode}, "client_id": {"straza"},
				})
				if err != nil {
					t.Fatal(err)
				}
				_ = json.NewDecoder(resp.Body).Decode(&tok)
				_ = resp.Body.Close()
				idToken, _ := tok["id_token"].(string)
				code, body := postJSON(t, base+"/v1/checkin", map[string]any{
					"id_token":    idToken,
					"harness":     map[string]string{"name": "console", "version": "1"},
					"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
				})
				if code != http.StatusOK {
					t.Fatalf("checkin = %d %v", code, body)
				}
			}

			var want []string
			for _, w := range tc.want {
				m := map[string]any{"action": "login", "outcome": w.outcome, "via": "password", "user": BreakGlassUsername, "sourceIp": "127.0.0.1"}
				if w.outcome == "success" {
					m["userId"] = bg.ID
				} else {
					m["reason"] = "invalid username or password"
				}
				if w.agent != "" {
					m["userAgent"] = w.agent
				}
				raw, _ := json.Marshal(m)
				want = append(want, string(raw))
			}
			var got []string
			idTok, other := 0, 0
			for _, d := range since("straza.audit.authn", func(map[string]any) bool { return true }) {
				switch d["via"] {
				case "password":
					raw, _ := json.Marshal(d)
					got = append(got, string(raw))
				case "id-token":
					if d["outcome"] == "success" && d["user"] == BreakGlassUsername && d["userId"] == bg.ID {
						idTok++
						continue
					}
					other++
				default:
					other++
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("password records\n got %v\nwant %v", got, want)
			}
			if idTok != tc.wantIDTok || other != 0 {
				t.Errorf("id-token successes = %d with %d other authn records, want %d and none", idTok, other, tc.wantIDTok)
			}
			alarms := 0
			for _, d := range since("straza.identity.updated", func(d map[string]any) bool { return d["action"] == "breakglass.login" }) {
				if d["id"] != bg.ID {
					t.Errorf("alarm names %v, want the break-glass row %s", d["id"], bg.ID)
				}
				alarms++
			}
			if alarms != tc.wantAlarms {
				t.Errorf("breakglass.login alarms = %d, want %d", alarms, tc.wantAlarms)
			}
		})
	}
}

// TestSignInCreatedRecord pins the user.create record of a user row that a
// sign-in creates (spec/events revision 86): a person provisioned just in
// time, and the first admin that oidc.bootstrapAdmin names with no row yet.
// It is written exactly once, with origin sign-in and the person as actor
// with actorVia login, and with no userType or reason. A later sign-in, a
// sign-in that links a row that exists, a refused sign-in and the users
// strazad creates at start write none. The first admin's roles.assign
// still carries no actor.
func TestSignInCreatedRecord(t *testing.T) {
	t.Parallel()
	idpApp, idpBase := testApp(t)
	seedIdentity(t, idpApp) // kim exists at the IdP only
	checkin := func(base, idToken string) int {
		code, _ := postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token":    idToken,
			"harness":     map[string]string{"name": "console", "version": "dev"},
			"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
		})
		return code
	}
	enroll := func(base, idToken string) int {
		code, _ := postJSON(t, base+"/v1/enroll", map[string]any{"id_token": idToken, "client_kind": "human"})
		return code
	}
	cases := []struct {
		name       string
		enterprise bool
		idp        bool // the platform signs people in at the IdP
		jit        bool
		bootstrap  string
		row        bool // kim holds a row before the first sign-in
		lane       func(base, idToken string) int
		signIns    int
		wantCode   int
		wantCreate int // user.create records
		wantAssign int // roles.assign records
	}{
		{name: "a just-in-time sign-in creates the person", idp: true, jit: true,
			lane: checkin, signIns: 1, wantCode: http.StatusOK, wantCreate: 1},
		{name: "a second sign-in of that person writes none", idp: true, jit: true,
			lane: checkin, signIns: 2, wantCode: http.StatusOK, wantCreate: 1},
		{name: "a bearer enrol that creates the person and is then refused", idp: true, jit: true,
			lane: enroll, signIns: 1, wantCode: http.StatusForbidden, wantCreate: 1},
		{name: "the first admin from oidc.bootstrapAdmin with no row yet", enterprise: true, idp: true, bootstrap: "kim",
			lane: checkin, signIns: 1, wantCode: http.StatusOK, wantCreate: 1, wantAssign: 1},
		{name: "the first admin who holds a row already", enterprise: true, idp: true, bootstrap: "kim", row: true,
			lane: checkin, signIns: 1, wantCode: http.StatusOK, wantAssign: 1},
		{name: "a sign-in that is not provisioned", enterprise: true, idp: true,
			lane: checkin, signIns: 1, wantCode: http.StatusUnauthorized},
		{name: "the users strazad creates at start, standalone"},
		{name: "the users strazad creates at start, enterprise", enterprise: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			platform, base := testApp(t, func(cfg *config.Config) {
				if tc.enterprise {
					cfg.Profile = config.ProfileEnterprise
				}
				if tc.idp {
					cfg.OIDC.Issuer = idpBase
					cfg.OIDC.ClientID = "straza"
					cfg.OIDC.JITProvision = tc.jit
					cfg.OIDC.BootstrapAdmin = tc.bootstrap
				}
			})
			if tc.row {
				if _, err := platform.store.Users().Create(ctx, store.User{Username: "kim", Email: "kim@x.io"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := platform.store.Users().GetByUsername(ctx, BreakGlassUsername); err != nil {
				t.Fatalf("the break-glass row strazad creates at start: %v", err)
			}
			if _, err := platform.store.Users().GetByUsername(ctx, "admin"); !tc.enterprise && err != nil {
				t.Fatalf("the first admin strazad creates at a standalone start: %v", err)
			}
			for i := range tc.signIns {
				if code := tc.lane(base, loginDeviceFlow(t, idpBase, "kim", "hunter2!")); code != tc.wantCode {
					t.Fatalf("sign-in %d = %d, want %d", i+1, code, tc.wantCode)
				}
			}

			var creates, assigns []map[string]any
			for _, d := range adminAuditEvents(t, platform) {
				switch d["action"] {
				case actionUserCreate:
					creates = append(creates, d)
				case actionRolesAssign:
					assigns = append(assigns, d)
				}
			}
			if len(creates) != tc.wantCreate {
				t.Fatalf("user.create records = %v, want %d", creates, tc.wantCreate)
			}
			if len(assigns) != tc.wantAssign {
				t.Fatalf("roles.assign records = %v, want %d", assigns, tc.wantAssign)
			}
			if tc.wantCreate == 1 {
				kim, err := platform.store.Users().GetByUsername(ctx, "kim")
				if err != nil {
					t.Fatal(err)
				}
				gotJSON, _ := json.Marshal(creates[0])
				wantJSON, _ := json.Marshal(map[string]any{
					"action": "user.create", "actor": "kim", "actorId": kim.ID, "actorVia": "login",
					"target": kim.ID, "user": kim.ID, "username": "kim", "kind": "human", "origin": "sign-in",
				})
				if string(gotJSON) != string(wantJSON) {
					t.Errorf("user.create record\n got %s\nwant %s", gotJSON, wantJSON)
				}
			}
			for _, a := range assigns {
				for _, key := range []string{"actor", "actorId", "actorVia"} {
					if v, ok := a[key]; ok {
						t.Errorf("roles.assign %s = %v, want no actor on a sign-in's grant", key, v)
					}
				}
			}
		})
	}
}
