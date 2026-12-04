package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/dpop"
	"github.com/strazahq/straza/internal/store"
)

// TestAdminRoutesRefuseCodingHarnessSessions pins that the admin plane is
// closed to a session that a coding harness checked in, whatever roles the
// user holds: the agent in that harness runs as the user and holds the
// session token. Login tokens and the sessions of the human clients pass on
// both admin guards.
func TestAdminRoutesRefuseCodingHarnessSessions(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	login := loginDeviceFlow(t, base, "kim", "hunter2!")
	session := func(harness string) string {
		t.Helper()
		tok, _ := checkinTokenAs(t, base, harness)
		return tok
	}

	tests := []struct {
		name   string
		bearer string
		want   int
		says   string
	}{
		{"login token", login, http.StatusOK, ""},
		{"console session", session("console"), http.StatusOK, ""},
		{"self-service session", session("self-service"), http.StatusOK, ""},
		{"claude-code session", session("claude-code"), http.StatusForbidden, `coding harness "claude-code"`},
		{"codex session", session("codex"), http.StatusForbidden, "run strazactl with STRAZA_API_TOKEN set to an admin API token"},
	}
	// One route per guard: the users list is behind requireAdmin, the apps
	// list behind requireServerAdmin.
	for _, route := range []string{"/v1/admin/users", "/v1/admin/apps"} {
		for _, tc := range tests {
			t.Run(route+" "+tc.name, func(t *testing.T) {
				var body json.RawMessage
				code := adminReq(t, http.MethodGet, base+route, tc.bearer, nil, &body)
				if code != tc.want {
					t.Fatalf("%s = %d %s, want %d", route, code, body, tc.want)
				}
				if tc.says == "" {
					return
				}
				var refusal struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(body, &refusal); err != nil || !strings.Contains(refusal.Error, tc.says) {
					t.Errorf("refusal %s must say %q", body, tc.says)
				}
			})
		}
	}
}

// getWithKey sends GET path with the key-bound session token under the
// DPoP scheme and a fresh proof of h's key, once more after a nonce
// challenge, and answers the status.
func getWithKey(t *testing.T, h *keyHolder, path, token string) int {
	t.Helper()
	for i := 0; i < 2; i++ {
		p, err := dpop.NewProof(h.priv, http.MethodGet, h.base+path, h.nonce, token, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodGet, h.base+path, nil)
		req.Header.Set("Authorization", "DPoP "+token)
		req.Header.Set(dpop.HeaderProof, p)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if n := resp.Header.Get(dpop.HeaderNonce); n != "" {
			h.nonce = n
		}
		if resp.StatusCode == http.StatusUnauthorized && strings.Contains(resp.Header.Get("WWW-Authenticate"), "use_dpop_nonce") {
			continue
		}
		return resp.StatusCode
	}
	t.Fatal("nonce challenge twice")
	return 0
}

// TestKeySessionWithEmptyHarnessNeverReachesTheAdminPlane pins that the
// holder of a person's machine key cannot reach the admin plane by leaving
// the harness name empty, which the admin plane refuses under a coding
// harness's name. A key check-in under an empty name is refused with 400
// and starts no session. A key session whose row holds no harness name, as
// an older strazad could write, is refused on the admin plane as the coding
// harness's session is.
func TestKeySessionWithEmptyHarnessNeverReachesTheAdminPlane(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	h := newKeyHolder(t, base)
	h.enroll(loginDeviceFlow(t, base, "kim", "hunter2!"), "sha256:k1")

	coding, _ := h.mustCheckin()
	if code := getWithKey(t, h, "/v1/admin/users", coding); code != http.StatusForbidden {
		t.Fatalf("claude-code key session on the admin plane = %d, want 403", code)
	}

	h.counter++
	body := h.checkinBody(h.counter)
	body["harness"] = map[string]string{"name": "", "version": ""}
	code, out := h.call("/v1/checkin", "", body)
	if code != http.StatusBadRequest || out["error"] != harnessNameMissingMsg || out["session_token"] != nil {
		t.Errorf("key check-in under an empty harness name = %d %v, want 400 with %q and no session", code, out, harnessNameMissingMsg)
	}

	ses, err := app.store.Sessions().Create(context.Background(), store.Session{
		UserID: kim.ID, DeviceID: h.device, AttestationLevel: "advisory",
	})
	if err != nil {
		t.Fatal(err)
	}
	empty, _, err := app.tokens.Mint(authn.Claims{Subject: kim.ID, Session: ses.ID, Device: h.device,
		Attestation: "advisory", CNF: h.thumbprint()})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/admin/users", "/v1/admin/api-tokens"} {
		if code := getWithKey(t, h, path, empty); code != http.StatusForbidden {
			t.Errorf("key session with no harness name on GET %s = %d, want 403 like the coding harness", path, code)
		}
	}
}

// TestAdminGuardsRefuseEverySessionButAHumanClients pins that requireAdmin,
// requireFullAdmin, requireServerAdmin and requireDrafts refuse a session
// by what the credential is: a person's session of any client but a human
// one is refused whatever its harness name, a name Straza does not know and
// no name included. No name is a session row an older strazad could write.
// A session refreshed with no harness keeps the name it started under and
// is refused. The person holds straza-admin, so only
// the harness refuses them. A console session, a self-service session, a login token
// and an admin API token with the scope full reach the handler. A refused
// write leaves one WARN line and one admin.refused record, and a refused
// read one WARN line and no record, as
// TestAdminRefusedChangeLogsAndRecordsOnce pins for claude-code.
func TestAdminGuardsRefuseEverySessionButAHumanClients(t *testing.T) {
	t.Parallel()
	logger, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = logger }})
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	session := func(harness string) string {
		t.Helper()
		tok, _ := checkinTokenAs(t, base, harness)
		return tok
	}
	console := session("console")
	_, noName := storedSession(t, app, kim.ID, "", "")
	_, rootToken := mintConnectToken(t, base, console, "root-token", "full")
	code, refresh := postJSON(t, base+"/v1/checkin", map[string]any{"session_token": session("claude-code"),
		"attestation": map[string]any{"managed": false, "hashes": map[string]string{"self": "sha256:x"}}})
	if code != http.StatusOK {
		t.Fatalf("refresh of a claude-code session with no harness = %d %v, want 200", code, refresh)
	}
	refreshed := refresh["session_token"].(string)

	reached := false
	handler := func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}
	guards := []struct {
		name string
		wrap func(http.HandlerFunc) http.HandlerFunc
	}{
		{"requireAdmin", app.requireAdmin},
		{"requireFullAdmin", app.requireFullAdmin},
		{"requireServerAdmin", app.requireServerAdmin},
		{"requireDrafts", func(next http.HandlerFunc) http.HandlerFunc {
			return app.requireDrafts(func(w http.ResponseWriter, r *http.Request, _ draftCaller) { next(w, r) })
		}},
	}
	mux := http.NewServeMux()
	for _, g := range guards {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			mux.HandleFunc(method+" /probe/"+g.name, g.wrap(handler))
		}
	}

	credentials := []struct {
		name, bearer string
		// harness is the name the refusal quotes, and refused says the
		// guard refuses the credential.
		harness string
		refused bool
	}{
		{"claude-code session", session("claude-code"), "claude-code", true},
		{"python-sdk session", session("python-sdk"), "python-sdk", true},
		{"session of a harness Straza does not know", session("acme-agent"), "acme-agent", true},
		{"session with no harness name", noName, "", true},
		{"claude-code session refreshed with no harness", refreshed, "claude-code", true},
		{"console session", console, "", false},
		{"self-service session", session("self-service"), "", false},
		{"login token", loginDeviceFlow(t, base, "kim", "hunter2!"), "", false},
		{"admin API token with the scope full", rootToken, "", false},
	}
	every := func(map[string]any) bool { return true }
	for _, g := range guards {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			route := method + " /probe/" + g.name
			for _, c := range credentials {
				t.Run(g.name+" "+method+" "+c.name, func(t *testing.T) {
					since := outboxSince(t, app)
					logs.Reset()
					reached = false
					req := httptest.NewRequest(method, base+"/probe/"+g.name, nil)
					req.Header.Set("Authorization", "Bearer "+c.bearer)
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, req)

					var refused []map[string]any
					var others []string
					for _, ev := range append(since("straza.audit.admin", every), since("straza.audit.authn", every)...) {
						if ev["action"] == actionAdminRefused {
							refused = append(refused, ev)
							continue
						}
						others = append(others, fmt.Sprint(ev["action"]))
					}
					var warns []string
					for _, line := range strings.Split(logs.String(), "\n") {
						if m := warnMsg.FindStringSubmatch(line); m != nil {
							warns = append(warns, m[1]+m[2])
						}
					}
					if len(others) != 0 {
						t.Errorf("other records %v, want none", others)
					}

					if !c.refused {
						if rec.Code != http.StatusNoContent || !reached {
							t.Fatalf("status %d, handler reached %v, want 204 from the handler (%s)", rec.Code, reached, rec.Body.String())
						}
						if len(refused) != 0 || len(warns) != 0 {
							t.Errorf("chained %v and logged WARN lines %q, want neither", refused, warns)
						}
						return
					}
					says := fmt.Sprintf(codingHarnessRefusal, c.harness)
					var answer struct {
						Error string `json:"error"`
					}
					_ = json.Unmarshal(rec.Body.Bytes(), &answer)
					if rec.Code != http.StatusForbidden || reached || answer.Error != says {
						t.Fatalf("status %d, handler reached %v, answer %q, want 403 with %q", rec.Code, reached, answer.Error, says)
					}
					wantWarns := []string{"coding-harness session refused on an admin route"}
					if method != http.MethodGet {
						wantWarns = []string{"admin change refused"}
					}
					if !slices.Equal(warns, wantWarns) {
						t.Errorf("WARN lines %q, want %q:\n%s", warns, wantWarns, logs.String())
					}
					if method == http.MethodGet {
						if len(refused) != 0 {
							t.Errorf("chained %v, want no admin.refused record for a refused read", refused)
						}
						return
					}
					want := map[string]any{"action": actionAdminRefused, "route": route, "httpStatus": 403,
						"actor": "kim", "actorId": kim.ID, "actorVia": "session", "reason": says}
					if len(refused) != 1 {
						t.Fatalf("chained %d admin.refused records, want exactly one: %v", len(refused), refused)
					}
					if got, want := mustJSON(refused[0]), mustJSON(want); string(got) != string(want) {
						t.Errorf("record\n got %s\nwant %s", got, want)
					}
				})
			}
		}
	}
}
