package server

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// The answers to a replaced approver token and to a renewal whose token id
// could not be recorded, word for word, so that a reword fails here.
const (
	supersededMsg        = "This approver token was replaced by a newer one for the same device, so strazad no longer accepts it. Use the newer token, or renew with the device key at POST /v1/approver/refresh."
	supersededReason     = "the approver token was replaced by a newer one"
	refreshUnrecordedMsg = "strazad could not record the renewed approver token, so it handed none out, and the device's token is as it was before this renewal. Renew again in a minute. If it fails again, an administrator finds the cause in the strazad log under the correlation id of this answer."
)

// enrollDeviceHTTP enrolls a fresh P-256 phone for userID over
// POST /v1/approver/enroll and returns its id, the token of the enroll
// answer and the key that signs for it. The enroll code comes from the
// approval service, which keeps clear of the self route's per-user cooldown.
func enrollDeviceHTTP(t *testing.T, app *App, base, userID string) (deviceID, token string, priv *ecdsa.PrivateKey) {
	t.Helper()
	grant, err := app.approval.MintEnrollToken(context.Background(), userID, approval.EnrollChannelMobile)
	if err != nil {
		t.Fatalf("mint enroll token: %v", err)
	}
	priv, spki := genApproverKey(t)
	code, _, out := callJSON(t, "POST", base+"/v1/approver/enroll", "", map[string]any{
		"enroll_token": grant.Token,
		"device": map[string]any{
			"name": "kim-pixel", "platform": "android", "key_alg": "ecdsa-p256",
			"public_key": spki, "key_security_level": "strongbox",
			"attestation": map[string]any{"kind": "none"},
		},
	})
	deviceID, _ = out["approver_device_id"].(string)
	token, _ = out["device_token"].(string)
	if code != http.StatusCreated || deviceID == "" || token == "" {
		t.Fatalf("enroll = %d %v, want 201 with a device and a token", code, out)
	}
	return deviceID, token, priv
}

// postRefresh renews deviceID with its key: a fresh refresh challenge,
// signed with priv and posted to POST /v1/approver/refresh.
func postRefresh(t *testing.T, base, deviceID string, priv *ecdsa.PrivateKey) (int, http.Header, map[string]any) {
	t.Helper()
	code, _, ch := callJSON(t, "POST", base+"/v1/approver/refresh/challenge", "", map[string]any{"approver_device_id": deviceID})
	challenge, _ := ch["challenge"].(string)
	if code != http.StatusOK || challenge == "" {
		t.Fatalf("refresh challenge = %d %v", code, ch)
	}
	return callJSON(t, "POST", base+"/v1/approver/refresh", "", map[string]any{
		"approver_device_id": deviceID, "challenge": challenge,
		"signature": signApproverRefresh(t, priv, deviceID, challenge),
	})
}

// mustRefresh is postRefresh for a renewal that must succeed, and answers
// the new token.
func mustRefresh(t *testing.T, base, deviceID string, priv *ecdsa.PrivateKey) string {
	t.Helper()
	code, _, out := postRefresh(t, base, deviceID, priv)
	tok, _ := out["device_token"].(string)
	if code != http.StatusOK || tok == "" {
		t.Fatalf("refresh = %d %v, want 200 with a token", code, out)
	}
	return tok
}

// tokenJTI answers the id of an approver token the server minted.
func tokenJTI(t *testing.T, app *App, tok string) string {
	t.Helper()
	c, err := app.tokens.VerifyApproverToken(tok)
	if err != nil {
		t.Fatalf("verify approver token: %v", err)
	}
	return c.JTI
}

// deviceTokenID answers the token id the device row names.
func deviceTokenID(t *testing.T, app *App, deviceID string) string {
	t.Helper()
	d, err := app.store.Approvers().GetDevice(context.Background(), deviceID)
	if err != nil {
		t.Fatalf("read device %s: %v", deviceID, err)
	}
	return d.TokenID
}

// requireSuperseded asserts the refusal of a replaced token: 401 with the
// code token_expired and the sentence that names the newer token.
func requireSuperseded(t *testing.T, what string, code int, out map[string]any) {
	t.Helper()
	if code != http.StatusUnauthorized || out["code"] != codeTokenExpired || out["error"] != supersededMsg {
		t.Fatalf("%s = %d %v, want 401 %s with %q", what, code, out, codeTokenExpired, supersededMsg)
	}
}

// TestApproverSupersededToken pins that every route that takes an approver
// token refuses the token a refresh replaced, once the device has used the
// newer token, with 401 token_expired and the sentence that names the newer
// token, and changes nothing, while the newer token opens the same route.
func TestApproverSupersededToken(t *testing.T) {
	t.Parallel()
	type env struct {
		app      *App
		base     string
		userID   string
		deviceID string
		priv     *ecdsa.PrivateKey
		rec      approval.Record
		current  string
	}
	pushRoutes := func(t *testing.T, e env) int {
		t.Helper()
		devs, err := e.app.store.Approvers().ListDevices(context.Background(), e.userID)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range devs {
			if d.ID == e.deviceID {
				return d.PushRoutes
			}
		}
		t.Fatalf("device %s is not listed", e.deviceID)
		return 0
	}
	push := map[string]any{"kind": "fcm", "token_or_endpoint": "tok-1"}
	cases := []struct {
		name, method, path string
		// body builds the request body once, with the current token.
		body func(*testing.T, env) any
		// arrange runs before the two calls, with the current token.
		arrange func(*testing.T, env)
		// unchanged asserts the state that the refused call leaves.
		unchanged func(*testing.T, env)
		want      int
	}{
		{name: "GET pending", method: "GET", path: "/v1/approver/pending", want: http.StatusOK},
		{name: "GET history", method: "GET", path: "/v1/approver/history", want: http.StatusOK},
		{name: "POST decide", method: "POST", path: "/v1/approver/decide", want: http.StatusOK,
			body: func(t *testing.T, e env) any {
				ch := decidableChallenge(t, e.base, e.current, e.rec.ID)
				ts := time.Now().Unix()
				return decideBodyFor(e.rec.ID, "approve", ch, signApprover(t, e.priv, e.rec.ID, "approve", ch, ts), ts)
			},
			unchanged: func(t *testing.T, e env) {
				rec, err := e.app.approval.Get(context.Background(), e.rec.ID)
				if err != nil || rec.State != approval.StatePending {
					t.Fatalf("request after the refused decision = %q %v, want pending", rec.State, err)
				}
			}},
		{name: "PUT push", method: "PUT", path: "/v1/approver/push", want: http.StatusOK,
			body: func(*testing.T, env) any { return push },
			unchanged: func(t *testing.T, e env) {
				if n := pushRoutes(t, e); n != 0 {
					t.Fatalf("push routes after the refused registration = %d, want 0", n)
				}
			}},
		{name: "DELETE push", method: "DELETE", path: "/v1/approver/push", want: http.StatusOK,
			body: func(*testing.T, env) any { return push },
			arrange: func(t *testing.T, e env) {
				if code := adminReq(t, "PUT", e.base+"/v1/approver/push", e.current, push, nil); code != http.StatusOK {
					t.Fatalf("register push = %d", code)
				}
			},
			unchanged: func(t *testing.T, e env) {
				if n := pushRoutes(t, e); n != 1 {
					t.Fatalf("push routes after the refused removal = %d, want 1", n)
				}
			}},
		{name: "DELETE enrollment", method: "DELETE", path: "/v1/approver/enrollment", want: http.StatusNoContent,
			unchanged: func(t *testing.T, e env) {
				if _, err := e.app.store.Approvers().GetDevice(context.Background(), e.deviceID); err != nil {
					t.Fatalf("device row after the refused unenrollment: %v", err)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t)
			kim := seedIdentity(t, app)
			deviceID, old, priv := enrollDeviceHTTP(t, app, base, kim.ID)
			e := env{app: app, base: base, userID: kim.ID, deviceID: deviceID, priv: priv,
				rec: seedApproval(t, app, "u-other", []string{"dev"})}
			e.current = mustRefresh(t, base, deviceID, priv)
			// The device uses the newer token once, which ends the grace of
			// the token it replaced.
			if code := adminReq(t, "GET", base+"/v1/approver/history", e.current, nil, nil); code != http.StatusOK {
				t.Fatalf("history with the newer token = %d", code)
			}
			if tc.arrange != nil {
				tc.arrange(t, e)
			}
			var body any
			if tc.body != nil {
				body = tc.body(t, e)
			}
			code, _, out := callJSON(t, tc.method, base+tc.path, old, body)
			requireSuperseded(t, tc.name+" with the replaced token", code, out)
			if tc.unchanged != nil {
				tc.unchanged(t, e)
			}
			if code, _, out := callJSON(t, tc.method, base+tc.path, e.current, body); code != tc.want {
				t.Fatalf("%s with the newer token = %d %v, want %d", tc.name, code, out, tc.want)
			}
		})
	}
}

// TestApproverTokenSuccession pins which token of a device opens the
// approver routes: the token of the last enroll or refresh, the token that
// one replaced until the device first uses it, and on a row that names no
// token, as a device enrolled by an older strazad has, any token of the
// device until its first refresh.
func TestApproverTokenSuccession(t *testing.T) {
	t.Parallel()
	// A step renews with the device key, or calls GET pending with the token
	// at index call of the tokens the device holds, in minting order.
	type step struct {
		refresh bool
		lost    bool // the refresh answer never reaches the device
		call    int
		want    int
	}
	renew := step{refresh: true}
	lost := step{refresh: true, lost: true}
	call := func(i, want int) step { return step{call: i, want: want} }
	cases := []struct {
		name string
		// legacy enrolls through the service, which leaves the row's token
		// id empty, and mints a second token for the device.
		legacy bool
		steps  []step
	}{
		{"the enroll token opens pending at once", false, []step{call(0, 200)}},
		{"a refresh replaces the enroll token at the new token's first use", false, []step{renew, call(0, 200), call(1, 200), call(0, 401)}},
		{"a second refresh replaces the first refresh's token once the device used it", false, []step{renew, call(1, 200), renew, call(0, 401), call(1, 200), call(2, 200), call(1, 401)}},
		{"a lost refresh answer leaves the old token accepted until the device uses a later refresh's token", false, []step{lost, call(0, 200), renew, call(0, 200), call(2, 200), call(0, 401)}},
		{"a row with an empty column accepts any token of its device", true, []step{call(0, 200), call(1, 200), call(0, 200)}},
		{"that row refuses the older tokens after its first refresh", true, []step{renew, call(0, 401), call(1, 401), call(2, 200)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t)
			kim := seedIdentity(t, app)
			var (
				deviceID string
				priv     *ecdsa.PrivateKey
				tokens   []string
			)
			if tc.legacy {
				p, id, tok := enrollApprover(t, app, kim.ID)
				second, err := app.tokens.MintApproverToken(kim.ID, id, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				priv, deviceID, tokens = p, id, []string{tok, second}
				if got := deviceTokenID(t, app, id); got != "" {
					t.Fatalf("a row enrolled through the service names token %q, want none", got)
				}
			} else {
				id, tok, p := enrollDeviceHTTP(t, app, base, kim.ID)
				priv, deviceID, tokens = p, id, []string{tok}
			}
			last, renewed := tokens[len(tokens)-1], false
			for i, s := range tc.steps {
				if s.refresh {
					tok := mustRefresh(t, base, deviceID, priv)
					last, renewed = tok, true
					if s.lost {
						tok = ""
					}
					tokens = append(tokens, tok)
					continue
				}
				code, _, out := callJSON(t, "GET", base+"/v1/approver/pending", tokens[s.call], nil)
				what := fmt.Sprintf("step %d, pending with token %d", i, s.call)
				if s.want == http.StatusUnauthorized {
					requireSuperseded(t, what, code, out)
				} else if code != s.want {
					t.Fatalf("%s = %d %v, want %d", what, code, out, s.want)
				}
			}
			want := ""
			if !tc.legacy || renewed {
				want = tokenJTI(t, app, last)
			}
			if got := deviceTokenID(t, app, deviceID); got != want {
				t.Fatalf("the row names token %q, want %q, the id of the token minted last", got, want)
			}
		})
	}
}

// TestApproverSupersededPrecedence pins where the check of the current token
// sits in requireApprover. A replaced token of a user who is not active
// answers user_inactive, of a device that is gone device_revoked, and a
// replaced token that fails verification keeps the code of the
// verification. No case answers device_revoked unless the device row is
// gone.
func TestApproverSupersededPrecedence(t *testing.T) {
	t.Parallel()
	type env struct {
		app      *App
		user     store.User
		deviceID string
		old      string
	}
	cases := []struct {
		name string
		// present arranges the case and answers the token to present.
		present  func(*testing.T, env) string
		wantCode string
		wantMsg  string
		rowGone  bool
	}{
		{name: "user disabled", wantCode: codeUserInactive, wantMsg: "user is not active",
			present: func(t *testing.T, e env) string {
				u := e.user
				u.Status = store.UserDisabled
				if _, err := e.app.store.Users().Update(context.Background(), u); err != nil {
					t.Fatal(err)
				}
				return e.old
			}},
		{name: "user locked", wantCode: codeUserInactive, wantMsg: "user is not active",
			present: func(_ *testing.T, e env) string {
				e.app.denylist.revokeUser(e.user.ID)
				return e.old
			}},
		{name: "device row gone", wantCode: codeDeviceRevoked, wantMsg: "approver device revoked. Re-enroll", rowGone: true,
			present: func(t *testing.T, e env) string {
				if err := e.app.store.Approvers().DeleteDevice(context.Background(), e.deviceID); err != nil {
					t.Fatal(err)
				}
				return e.old
			}},
		{name: "expired", wantCode: codeTokenExpired, wantMsg: "approver token rejected",
			present: func(t *testing.T, e env) string {
				tok, err := e.app.tokens.MintApproverToken(e.user.ID, e.deviceID, -time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				return tok
			}},
		{name: "signature altered", wantCode: codeTokenInvalid, wantMsg: "approver token rejected",
			present: func(_ *testing.T, e env) string {
				dot := strings.LastIndex(e.old, ".")
				flip := byte('A')
				if e.old[dot+1] == 'A' {
					flip = 'B'
				}
				return e.old[:dot+1] + string(flip) + e.old[dot+2:]
			}},
		{name: "active", wantCode: codeTokenExpired, wantMsg: supersededMsg,
			present: func(_ *testing.T, e env) string { return e.old }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t)
			kim := seedIdentity(t, app)
			deviceID, old, priv := enrollDeviceHTTP(t, app, base, kim.ID)
			// The device uses its new token once, so the old one is refused.
			if code := adminReq(t, "GET", base+"/v1/approver/history", mustRefresh(t, base, deviceID, priv), nil, nil); code != http.StatusOK {
				t.Fatalf("history with the new token = %d", code)
			}
			tok := tc.present(t, env{app: app, user: kim, deviceID: deviceID, old: old})
			code, _, out := callJSON(t, "GET", base+"/v1/approver/pending", tok, nil)
			if code != http.StatusUnauthorized || out["code"] != tc.wantCode || out["error"] != tc.wantMsg {
				t.Fatalf("pending = %d %v, want 401 %s with %q", code, out, tc.wantCode, tc.wantMsg)
			}
			if out["code"] == codeDeviceRevoked && !tc.rowGone {
				t.Fatalf("a replaced token answered device_revoked while the row stands, and the app would destroy its key")
			}
		})
	}
}

// TestApproverSupersededWritesOneLoginFailure pins the straza.audit.authn
// login failure of a replaced approver token: one record per device and
// replaced token however often the token is presented, with via
// approver-token, the user, the userId, the device, the reason and the
// sourceIp, and no session, harness or approvalId. The current token writes
// none, and a record whose write failed is written by the next refusal.
func TestApproverSupersededWritesOneLoginFailure(t *testing.T) {
	t.Parallel()
	app, base, fs := testAppFault(t)
	kim := seedIdentity(t, app)
	deviceID, a, priv := enrollDeviceHTTP(t, app, base, kim.ID)
	b := mustRefresh(t, base, deviceID, priv)
	call := func(tok string, want int) {
		t.Helper()
		code, _, out := callJSON(t, "GET", base+"/v1/approver/pending", tok, nil)
		if want == http.StatusUnauthorized {
			requireSuperseded(t, "pending", code, out)
		} else if code != want {
			t.Fatalf("pending = %d %v, want %d", code, out, want)
		}
	}
	// The device uses each new token once, which ends the grace of the
	// token it replaced.
	call(b, http.StatusOK)
	// The refusal writes its record before it answers, so the outbox holds
	// every record of a phase when the phase ends.
	inOutbox := func() int {
		t.Helper()
		rows, err := app.store.Outbox().ListRecent(context.Background(), 1000)
		if err != nil {
			t.Fatalf("list outbox: %v", err)
		}
		n := 0
		for _, row := range rows {
			if row.Subject == "straza.audit.authn" && strings.Contains(row.CE, supersededReason) {
				n++
			}
		}
		return n
	}
	const outbox = "outbox:straza.audit.authn"
	phases := []struct {
		name string
		run  func()
		want int // records of a replaced token after the phase
	}{
		{"three requests with the replaced token write one record", func() {
			call(a, http.StatusUnauthorized)
			call(a, http.StatusUnauthorized)
			call(a, http.StatusUnauthorized)
		}, 1},
		{"a request with the current token writes none", func() { call(b, http.StatusOK) }, 1},
		{"a second refresh and two requests with the token it replaced write one more", func() {
			call(mustRefresh(t, base, deviceID, priv), http.StatusOK)
			call(b, http.StatusUnauthorized)
			call(b, http.StatusUnauthorized)
		}, 2},
		{"the first replaced token presented again writes again, because a replica remembers one token per device", func() {
			call(a, http.StatusUnauthorized)
		}, 3},
		{"a failed insert writes nothing", func() {
			fs.arm(outbox, errors.New("outbox insert failed"))
			call(b, http.StatusUnauthorized)
			fs.arm(outbox, nil)
		}, 3},
		{"and the next refusal writes it", func() { call(b, http.StatusUnauthorized) }, 4},
	}
	for _, p := range phases {
		p.run()
		if n := inOutbox(); n != p.want {
			t.Fatalf("%s: records = %d, want %d", p.name, n, p.want)
		}
	}
	// The chain is written in order, so once the barrier record is on it
	// every record before it is too.
	const barrier = "barrier"
	app.emitAuthnLogin(httptest.NewRequest("GET", "/", nil), "failure", authnFields{Reason: barrier})
	waitAuthn(t, app, barrier, func(d map[string]any) bool { return d["reason"] == barrier })
	var got []map[string]any
	for _, d := range authnData(t, app) {
		if d["reason"] == supersededReason {
			got = append(got, d)
		}
	}
	if want := phases[len(phases)-1].want; len(got) != want {
		t.Fatalf("records on the chain = %d, want %d: %v", len(got), want, got)
	}
	fields := map[string]any{"action": "login", "outcome": "failure", "via": approverTokenVia,
		"user": "kim", "userId": kim.ID, "device": deviceID, "reason": supersededReason}
	for _, d := range got {
		for k, v := range fields {
			if d[k] != v {
				t.Errorf("record %s = %v, want %v (record %v)", k, d[k], v, d)
			}
		}
		if ip, _ := d["sourceIp"].(string); ip == "" {
			t.Errorf("record carries no sourceIp, though the device's connection produced it: %v", d)
		}
		for _, k := range []string{"session", "harness", "approvalId"} {
			if _, ok := d[k]; ok {
				t.Errorf("record carries %s, which a replaced token's refusal does not know: %v", k, d)
			}
		}
	}
}

// TestApproverRefreshTokenWriteFails pins the answers when strazad cannot
// record the id of a token it minted. A refresh hands out no token: a store
// outage answers 503 service_unavailable with Retry-After, a device row
// that is gone answers 401 device_revoked, and any other error answers 500
// with the sentence that the device's token is as it was, and the previous
// token still opens pending. An enroll hands out its token anyway, because
// the row then names no token and accepts any token of the device.
func TestApproverRefreshTokenWriteFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		err   error
		check func(*testing.T, int, http.Header, map[string]any)
	}{
		{"the store is unavailable", pgDown, func(t *testing.T, code int, hdr http.Header, out map[string]any) {
			requireOutage(t, "refresh", code, hdr, out)
			if out["code"] != codeServiceUnavailable {
				t.Fatalf("refresh code = %v, want %s", out["code"], codeServiceUnavailable)
			}
		}},
		{"the device row is gone", store.ErrNotFound, func(t *testing.T, code int, _ http.Header, out map[string]any) {
			if code != http.StatusUnauthorized || out["code"] != codeDeviceRevoked {
				t.Fatalf("refresh = %d %v, want 401 %s", code, out, codeDeviceRevoked)
			}
		}},
		{"any other store error", errors.New("boom"), func(t *testing.T, code int, _ http.Header, out map[string]any) {
			if code != http.StatusInternalServerError || out["code"] != codeServiceUnavailable || out["error"] != refreshUnrecordedMsg {
				t.Fatalf("refresh = %d %v, want 500 %s with %q", code, out, codeServiceUnavailable, refreshUnrecordedMsg)
			}
			if id, _ := out["correlation_id"].(string); id == "" {
				t.Fatalf("the 500 carries no correlation id, which its sentence sends the administrator to: %v", out)
			}
			if strings.Contains(fmt.Sprint(out), "boom") {
				t.Fatalf("the 500 leaks the cause: %v", out)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base, fs := testAppFault(t)
			kim := seedIdentity(t, app)
			deviceID, prev, priv := enrollDeviceHTTP(t, app, base, kim.ID)
			fs.arm("approvers.settoken", tc.err)
			code, hdr, out := postRefresh(t, base, deviceID, priv)
			tc.check(t, code, hdr, out)
			if _, ok := out["device_token"]; ok {
				t.Fatalf("the failed refresh handed out a token: %v", out)
			}
			// An enroll under the same fault answers 201 with a token.
			newID, newTok, _ := enrollDeviceHTTP(t, app, base, kim.ID)
			fs.disarm()

			if got, want := deviceTokenID(t, app, deviceID), tokenJTI(t, app, prev); got != want {
				t.Fatalf("after the failed refresh the row names %q, want the previous token %q", got, want)
			}
			if code := adminReq(t, "GET", base+"/v1/approver/pending", prev, nil, nil); code != http.StatusOK {
				t.Fatalf("pending with the previous token after the failed refresh = %d, want 200", code)
			}
			if got := deviceTokenID(t, app, newID); got != "" {
				t.Fatalf("after the failed write the enrolled row names %q, want none", got)
			}
			if code := adminReq(t, "GET", base+"/v1/approver/pending", newTok, nil, nil); code != http.StatusOK {
				t.Fatalf("pending with the enroll token = %d, want 200", code)
			}
		})
	}
}

// TestRequireApproverDeviceReadErrors pins the answers of requireApprover's
// device read. Only a device row that is gone or that names another user
// answers 401 device_revoked, which makes the app destroy its key. A store
// outage answers 503 service_unavailable with Retry-After, and any other
// store error, while the store answers its ping, answers 500
// service_unavailable with the outage sentence and without the cause.
func TestRequireApproverDeviceReadErrors(t *testing.T) {
	t.Parallel()
	app, base, fs := testAppFault(t)
	kim := seedIdentity(t, app)
	deviceID, tok, _ := enrollDeviceHTTP(t, app, base, kim.ID)
	lin, err := app.store.Users().Create(context.Background(), store.User{Username: "lin", Email: "lin@x.io"})
	if err != nil {
		t.Fatal(err)
	}
	ghost, err := app.tokens.MintApproverToken(kim.ID, "apd_ghost", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := app.tokens.MintApproverToken(lin.ID, deviceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	revoked := func(t *testing.T, code int, _ http.Header, out map[string]any) {
		if code != http.StatusUnauthorized || out["code"] != codeDeviceRevoked {
			t.Fatalf("pending = %d %v, want 401 %s", code, out, codeDeviceRevoked)
		}
	}
	cases := []struct {
		name  string
		token string
		fault error
		check func(*testing.T, int, http.Header, map[string]any)
	}{
		{"a missing row", ghost, nil, revoked},
		{"a row of another user", foreign, nil, revoked},
		{"a store outage", tok, pgDown, func(t *testing.T, code int, hdr http.Header, out map[string]any) {
			requireOutage(t, "pending", code, hdr, out)
			if out["code"] != codeServiceUnavailable {
				t.Fatalf("pending code = %v, want %s", out["code"], codeServiceUnavailable)
			}
		}},
		{"an unexpected store error while the store answers its ping", tok, errors.New("boom: no such column: token_id"),
			func(t *testing.T, code int, _ http.Header, out map[string]any) {
				if code != http.StatusInternalServerError || out["code"] != codeServiceUnavailable || out["error"] != loginOutageBody {
					t.Fatalf("pending = %d %v, want 500 %s with %q, never device_revoked", code, out, codeServiceUnavailable, loginOutageBody)
				}
				if id, _ := out["correlation_id"].(string); id == "" {
					t.Fatalf("the 500 carries no correlation id: %v", out)
				}
				if s := fmt.Sprint(out); strings.Contains(s, "boom") || strings.Contains(s, "token_id") {
					t.Fatalf("the 500 leaks the cause: %v", out)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.fault != nil {
				fs.arm("approvers", tc.fault)
				defer fs.disarm()
			}
			code, hdr, out := callJSON(t, "GET", base+"/v1/approver/pending", tc.token, nil)
			tc.check(t, code, hdr, out)
		})
	}
	if code := adminReq(t, "GET", base+"/v1/approver/pending", tok, nil, nil); code != http.StatusOK {
		t.Fatalf("pending with the device's token on a healthy store = %d, want 200", code)
	}
}

// requireUnexpected500 asserts the answer to a store error that is neither
// an outage nor a missing row: 500 service_unavailable with the outage
// sentence and a correlation id, and no word of the cause.
func requireUnexpected500(t *testing.T, what string, code int, out map[string]any) {
	t.Helper()
	if code != http.StatusInternalServerError || out["code"] != codeServiceUnavailable || out["error"] != loginOutageBody {
		t.Fatalf("%s = %d %v, want 500 %s with %q", what, code, out, codeServiceUnavailable, loginOutageBody)
	}
	if id, _ := out["correlation_id"].(string); id == "" {
		t.Fatalf("%s: the 500 carries no correlation id: %v", what, out)
	}
	if s := fmt.Sprint(out); strings.Contains(s, "token_id") || strings.Contains(s, "SQL") {
		t.Fatalf("%s: the 500 leaks the cause: %v", what, out)
	}
}

// TestApproverRefreshDeviceReadErrors pins the answers of the device read on
// the two refresh routes, which take no bearer. Only a device row that is
// gone answers 404 on the challenge and 401 device_revoked on the refresh,
// the two answers that make an app destroy its key. A store outage answers
// 503 service_unavailable with Retry-After, and any other store error, while
// the store answers its ping, answers 500 service_unavailable with the
// outage sentence and without the cause.
func TestApproverRefreshDeviceReadErrors(t *testing.T) {
	t.Parallel()
	app, base, fs := testAppFault(t)
	kim := seedIdentity(t, app)
	deviceID, _, priv := enrollDeviceHTTP(t, app, base, kim.ID)
	routes := []struct {
		name, path string
		// body builds the request body before the fault is armed.
		body func(t *testing.T, id string) map[string]any
	}{
		{"challenge", "/v1/approver/refresh/challenge", func(_ *testing.T, id string) map[string]any {
			return map[string]any{"approver_device_id": id}
		}},
		{"refresh", "/v1/approver/refresh", func(t *testing.T, id string) map[string]any {
			body := map[string]any{"approver_device_id": id, "challenge": "c", "signature": "x"}
			if id == deviceID {
				// A real signed refresh, so that only the device read fails.
				_, _, ch := callJSON(t, "POST", base+"/v1/approver/refresh/challenge", "", map[string]any{"approver_device_id": id})
				challenge, _ := ch["challenge"].(string)
				if challenge == "" {
					t.Fatalf("refresh challenge = %v", ch)
				}
				body["challenge"], body["signature"] = challenge, signApproverRefresh(t, priv, id, challenge)
			}
			return body
		}},
	}
	cases := []struct {
		name  string
		id    string
		fault error
		check func(t *testing.T, route string, code int, hdr http.Header, out map[string]any)
	}{
		{"a missing row", "apd_ghost", nil, func(t *testing.T, route string, code int, _ http.Header, out map[string]any) {
			if route == "challenge" && (code != http.StatusNotFound || out["error"] != "no such approver device") {
				t.Fatalf("challenge = %d %v, want 404", code, out)
			}
			if route == "refresh" && (code != http.StatusUnauthorized || out["code"] != codeDeviceRevoked) {
				t.Fatalf("refresh = %d %v, want 401 %s", code, out, codeDeviceRevoked)
			}
		}},
		{"a store outage", deviceID, pgDown, func(t *testing.T, route string, code int, hdr http.Header, out map[string]any) {
			requireOutage(t, route, code, hdr, out)
			if out["code"] != codeServiceUnavailable {
				t.Fatalf("%s code = %v, want %s", route, out["code"], codeServiceUnavailable)
			}
		}},
		{"an unexpected store error while the store answers its ping", deviceID, errors.New("SQL logic error: no such column: token_id (1)"),
			func(t *testing.T, route string, code int, _ http.Header, out map[string]any) {
				requireUnexpected500(t, route, code, out)
			}},
	}
	for _, tc := range cases {
		for _, rt := range routes {
			t.Run(tc.name+"/"+rt.name, func(t *testing.T) {
				body := rt.body(t, tc.id)
				if tc.fault != nil {
					fs.arm("approvers", tc.fault)
					defer fs.disarm()
				}
				code, hdr, out := callJSON(t, "POST", base+rt.path, "", body)
				tc.check(t, rt.name, code, hdr, out)
			})
		}
	}
}

// TestApproverColumnMissingKeepsKeys pins, on a real store, that a server of
// this build that runs while migration 48 is moved down fails every device
// read, and that the three routes a device polls or renews on answer 500
// service_unavailable, never 404 or device_revoked.
func TestApproverColumnMissingKeepsKeys(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	deviceID, tok, priv := enrollDeviceHTTP(t, app, base, kim.ID)
	_, _, ch := callJSON(t, "POST", base+"/v1/approver/refresh/challenge", "", map[string]any{"approver_device_id": deviceID})
	challenge, _ := ch["challenge"].(string)
	if challenge == "" {
		t.Fatalf("refresh challenge = %v", ch)
	}
	mover, ok := app.store.(interface {
		MigrateTo(ctx context.Context, version uint) (uint, error)
	})
	if !ok {
		t.Fatal("the test store cannot move its schema")
	}
	// A move down takes one migration per run, so 47 is reached through 51,
	// 50, 49 and 48.
	for _, v := range []uint{51, 50, 49, 48, 47} {
		if got, err := mover.MigrateTo(context.Background(), v); err != nil || got != v {
			t.Fatalf("MigrateTo(%d) = %d, %v", v, got, err)
		}
	}
	routes := []struct {
		name, method, path, bearer string
		body                       any
	}{
		{"pending", "GET", "/v1/approver/pending", tok, nil},
		{"challenge", "POST", "/v1/approver/refresh/challenge", "", map[string]any{"approver_device_id": deviceID}},
		{"refresh", "POST", "/v1/approver/refresh", "", map[string]any{"approver_device_id": deviceID,
			"challenge": challenge, "signature": signApproverRefresh(t, priv, deviceID, challenge)}},
	}
	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			code, _, out := callJSON(t, rt.method, base+rt.path, rt.bearer, rt.body)
			requireUnexpected500(t, rt.name+" below migration 48", code, out)
		})
	}
}

// TestApproverSupersededConcurrentRefusalsWriteOne pins that refusals of one
// replaced token that arrive together, as the polls of two stale browser
// tabs do, write one record, and that refusals that arrive together while
// the write fails write none and leave the next refusal to write it.
func TestApproverSupersededConcurrentRefusalsWriteOne(t *testing.T) {
	t.Parallel()
	const n = 8
	cases := []struct {
		name      string
		failFirst bool // the outbox refuses the writes of the n refusals
		want      int  // records after the n refusals and, with failFirst, one more
	}{
		{"eight refusals at once write one record", false, 1},
		{"eight refusals at once while the write fails write none, and the next refusal writes it", true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base, fs := testAppFault(t)
			kim := seedIdentity(t, app)
			deviceID, old, priv := enrollDeviceHTTP(t, app, base, kim.ID)
			mustRefresh(t, base, deviceID, priv)
			claims, err := app.tokens.VerifyApproverToken(old)
			if err != nil {
				t.Fatal(err)
			}
			refuse := func() {
				app.auditApproverSuperseded(httptest.NewRequest("GET", "/v1/approver/pending", nil), kim, claims)
			}
			records := func() int {
				t.Helper()
				rows, err := app.store.Outbox().ListRecent(context.Background(), 1000)
				if err != nil {
					t.Fatalf("list outbox: %v", err)
				}
				got := 0
				for _, row := range rows {
					if row.Subject == "straza.audit.authn" && strings.Contains(row.CE, supersededReason) {
						got++
					}
				}
				return got
			}
			if tc.failFirst {
				fs.arm("outbox:straza.audit.authn", errors.New("outbox insert failed"))
			}
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					refuse()
				}()
			}
			close(start)
			wg.Wait()
			if tc.failFirst {
				fs.disarm()
				if got := records(); got != 0 {
					t.Fatalf("refusals whose writes failed wrote %d records, want 0", got)
				}
				refuse()
			}
			if got := records(); got != tc.want {
				t.Fatalf("records = %d, want %d", got, tc.want)
			}
		})
	}
}
