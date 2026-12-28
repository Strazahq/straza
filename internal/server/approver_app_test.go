package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// The answers, the record and the log line of the approver app tests, word
// for word, so that a reword fails here.
const (
	outdatedMsg = "The request was refused because this version of the Straza approver app is older than this Straza deployment accepts. " +
		"Update the app, then open it again. Your pairing and key are kept."
	outdatedReason = "the approver app is older than strazad accepts"
	enrollUsedMsg  = "This code was already used. If that was not you, deny the new device in the Straza app on your phone, or ask your admin to remove it. " +
		"Make a new code to pair this device."
	renewUnrecordedLog = "approver decide: the decision is recorded, and the id of the fresh approver token could not be recorded, " +
		"so the token was not handed out and the device keeps its current one. No action is needed. " +
		"The device renews with its key when that token expires."
)

// appCall sends one request with the app headers in hdr and no others.
// adminReq and callJSON send build 29 on every request, so the tests of the
// minimum build use this one.
func appCall(t *testing.T, method, url, bearer string, hdr map[string]string, body any) (int, http.Header, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, resp.Header, out
}

// appBuild is the build header alone.
func appBuild(v string) map[string]string { return map[string]string{"X-Straza-App-Build": v} }

// postEnroll enrolls a fresh P-256 device of platform for userID over
// POST /v1/approver/enroll with the app headers in hdr, and answers the
// status, the body and the key.
func postEnroll(t *testing.T, app *App, base, userID, platform string, hdr map[string]string) (int, map[string]any, *ecdsa.PrivateKey) {
	t.Helper()
	channel := approval.EnrollChannelMobile
	if platform == "browser" {
		channel = approval.EnrollChannelBrowser
	}
	grant, err := app.approval.MintEnrollToken(context.Background(), userID, channel)
	if err != nil {
		t.Fatalf("mint enroll token: %v", err)
	}
	priv, spki := genApproverKey(t)
	code, _, out := appCall(t, "POST", base+"/v1/approver/enroll", "", hdr, map[string]any{
		"enroll_token": grant.Token,
		"device": map[string]any{
			"name": "kim-" + platform, "platform": platform, "key_alg": "ecdsa-p256",
			"public_key": spki, "key_security_level": "strongbox",
			"attestation": map[string]any{"kind": "none"},
		},
	})
	return code, out, priv
}

// enrollPlatform is postEnroll for an enrollment that must succeed, and
// answers the device id, its token and its key.
func enrollPlatform(t *testing.T, app *App, base, userID, platform string, hdr map[string]string) (deviceID, token string, priv *ecdsa.PrivateKey) {
	t.Helper()
	code, out, priv := postEnroll(t, app, base, userID, platform, hdr)
	deviceID, _ = out["approver_device_id"].(string)
	token, _ = out["device_token"].(string)
	if code != http.StatusCreated || deviceID == "" || token == "" {
		t.Fatalf("enroll %s = %d %v, want 201 with a device and a token", platform, code, out)
	}
	return deviceID, token, priv
}

// requireOutdated asserts the refusal of an outdated app: 426 with the
// sentence, the code app_outdated and min_app_build 29 and nothing else, no
// Upgrade header, and never a 401, which can make the app destroy its key.
func requireOutdated(t *testing.T, what string, code int, hdr http.Header, out map[string]any) {
	t.Helper()
	if code == http.StatusUnauthorized {
		t.Fatalf("%s answered 401, which can make the app destroy its key: %v", what, out)
	}
	if code != http.StatusUpgradeRequired || out["error"] != outdatedMsg || out["code"] != "app_outdated" ||
		out["min_app_build"] != float64(29) || len(out) != 3 {
		t.Fatalf("%s = %d %v, want 426 with %q, code app_outdated and min_app_build 29 alone", what, code, out, outdatedMsg)
	}
	if u := hdr.Get("Upgrade"); u != "" {
		t.Fatalf("%s carries the Upgrade header %q, and there is no protocol to name", what, u)
	}
}

// TestApproverAppFloor pins the minimum app build of 29. A phone, a device
// of platform android or ios, whose build header is missing, is not 1 to 9
// decimal digits of value 1 or more, or is below 29 is refused with 426
// app_outdated on pending, history and decide, after the checks of the
// token, the device, the user and the current token, and a refused decision
// records nothing. A browser is never judged by its build, and its rows come
// with its person signed in. The push routes, removal, enroll and both
// refresh routes accept a phone without headers.
func TestApproverAppFloor(t *testing.T) {
	t.Parallel()
	type env struct {
		app      *App
		base     string
		user     store.User
		deviceID string
		token    string
		priv     *ecdsa.PrivateKey
		rec      approval.Record
	}
	type call func(*testing.T, env, map[string]string) (int, http.Header, map[string]any)
	get := func(path string) call {
		return func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
			return appCall(t, "GET", e.base+path, e.token, h, nil)
		}
	}
	pending, history := get("/v1/approver/pending"), get("/v1/approver/history")
	decide := func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
		const ch = "floor-challenge-nonce"
		insertChallenge(t, e.app, e.deviceID, e.rec.ID, ch)
		ts := time.Now().Unix()
		body := decideBodyFor(e.rec.ID, "approve", ch, signApprover(t, e.priv, e.rec.ID, "approve", ch, ts), ts)
		return appCall(t, "POST", e.base+"/v1/approver/decide", e.token, h, body)
	}
	push := map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-route-one"}
	pushPut := func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
		return appCall(t, "PUT", e.base+"/v1/approver/push", e.token, h, push)
	}
	pushDelete := func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
		return appCall(t, "DELETE", e.base+"/v1/approver/push", e.token, h, push)
	}
	unenroll := func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
		return appCall(t, "DELETE", e.base+"/v1/approver/enrollment", e.token, h, nil)
	}
	enroll := func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
		code, out, _ := postEnroll(t, e.app, e.base, e.user.ID, "android", h)
		return code, nil, out
	}
	refreshChallenge := func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
		return appCall(t, "POST", e.base+"/v1/approver/refresh/challenge", "", h, map[string]any{"approver_device_id": e.deviceID})
	}
	refresh := func(t *testing.T, e env, h map[string]string) (int, http.Header, map[string]any) {
		code, _, ch := refreshChallenge(t, e, h)
		challenge, _ := ch["challenge"].(string)
		if code != http.StatusOK || challenge == "" {
			t.Fatalf("refresh challenge = %d %v", code, ch)
		}
		return appCall(t, "POST", e.base+"/v1/approver/refresh", "", h, map[string]any{
			"approver_device_id": e.deviceID, "challenge": challenge,
			"signature": signApproverRefresh(t, e.priv, e.deviceID, challenge),
		})
	}
	revoke := func(t *testing.T, e env) {
		if err := e.app.store.Approvers().DeleteDevice(context.Background(), e.deviceID); err != nil {
			t.Fatal(err)
		}
	}
	disable := func(t *testing.T, e env) {
		u := e.user
		u.Status = store.UserDisabled
		if _, err := e.app.store.Users().Update(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	// replace renews the device, which then uses its new token once, so
	// the token it replaced is refused.
	replace := func(t *testing.T, e env) {
		if code := adminReq(t, "GET", e.base+"/v1/approver/history", mustRefresh(t, e.base, e.deviceID, e.priv), nil, nil); code != http.StatusOK {
			t.Fatalf("history with the new token = %d", code)
		}
	}

	const outdated = http.StatusUpgradeRequired
	cases := []struct {
		name     string
		platform string
		hdr      map[string]string
		arrange  func(*testing.T, env)
		call     call
		want     int
		wantCode string // the code of a 401
		// wantTTL asks for expires_in 604800, the 7 days of an approver token.
		wantTTL bool
	}{
		{name: "android without headers on pending", platform: "android", call: pending, want: outdated},
		{name: "ios with build 28 on decide", platform: "ios", hdr: appBuild("28"), call: decide, want: outdated},
		{name: "android with build 28 on pending", platform: "android", hdr: appBuild("28"), call: pending, want: outdated},
		{name: "android with build 29 on pending", platform: "android", hdr: appBuild("29"), call: pending, want: http.StatusOK},
		{name: "ios with build 29 on decide", platform: "ios", hdr: appBuild("29"), call: decide, want: http.StatusOK},
		{name: "android with build 30 on history", platform: "android", hdr: appBuild("30"), call: history, want: http.StatusOK},
		{name: "android with build 29abc on history", platform: "android", hdr: appBuild("29abc"), call: history, want: outdated},
		{name: "android with build 0 on history", platform: "android", hdr: appBuild("0"), call: history, want: outdated},
		{name: "android with build -1 on history", platform: "android", hdr: appBuild("-1"), call: history, want: outdated},
		{name: "android with build +29 on history", platform: "android", hdr: appBuild("+29"), call: history, want: outdated},
		{name: "android with a build of 10 digits on history", platform: "android", hdr: appBuild("2147483648"), call: history, want: outdated},
		{name: "android with build 999999999 on pending", platform: "android", hdr: appBuild("999999999"), call: pending, want: http.StatusOK},
		{name: "android with build 0029 on pending", platform: "android", hdr: appBuild("0029"), call: pending, want: http.StatusOK},
		{name: "android with a version header alone on pending", platform: "android",
			hdr: map[string]string{"X-Straza-App-Version": "0.1.27"}, call: pending, want: outdated},
		{name: "ios without headers on history", platform: "ios", call: history, want: outdated},
		{name: "browser without app headers on pending", platform: "browser", call: pending, want: http.StatusOK},
		{name: "browser without app headers on decide", platform: "browser", call: decide, want: http.StatusOK},
		{name: "browser with build 1 on history", platform: "browser", hdr: appBuild("1"), call: history, want: http.StatusOK},
		{name: "android without headers on PUT push", platform: "android", call: pushPut, want: http.StatusOK},
		{name: "android without headers on DELETE push", platform: "android", call: pushDelete, want: http.StatusOK},
		{name: "android without headers on DELETE enrollment", platform: "android", call: unenroll, want: http.StatusNoContent},
		{name: "android without headers on enroll", platform: "android", call: enroll, want: http.StatusCreated, wantTTL: true},
		{name: "android without headers on refresh challenge", platform: "android", call: refreshChallenge, want: http.StatusOK},
		{name: "android without headers on refresh", platform: "android", call: refresh, want: http.StatusOK, wantTTL: true},
		{name: "a revoked android device without headers", platform: "android", arrange: revoke, call: pending,
			want: http.StatusUnauthorized, wantCode: codeDeviceRevoked},
		{name: "an inactive user's android device without headers", platform: "android", arrange: disable, call: pending,
			want: http.StatusUnauthorized, wantCode: codeUserInactive},
		{name: "a replaced token of an android device without headers", platform: "android", arrange: replace, call: pending,
			want: http.StatusUnauthorized, wantCode: codeTokenExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t)
			kim := seedIdentity(t, app)
			deviceID, token, priv := enrollPlatform(t, app, base, kim.ID, tc.platform, nil)
			e := env{app: app, base: base, user: kim, deviceID: deviceID, token: token, priv: priv,
				rec: seedApproval(t, app, "u-other", []string{"dev"})}
			if tc.arrange != nil {
				tc.arrange(t, e)
			}
			sent := tc.hdr
			if tc.platform == "browser" {
				sent = map[string]string{"Straza-Session": signedInAs(t, app, kim.ID)}
				maps.Copy(sent, tc.hdr)
			}
			code, hdr, out := tc.call(t, e, sent)
			if tc.want == outdated {
				requireOutdated(t, tc.name, code, hdr, out)
				rec, err := app.approval.Get(context.Background(), e.rec.ID)
				if err != nil || rec.State != approval.StatePending {
					t.Fatalf("request after the refusal = %q %v, want pending", rec.State, err)
				}
				return
			}
			if code != tc.want {
				t.Fatalf("%s = %d %v, want %d", tc.name, code, out, tc.want)
			}
			if tc.wantCode != "" && out["code"] != tc.wantCode {
				t.Fatalf("%s code = %v, want %s", tc.name, out["code"], tc.wantCode)
			}
			if tc.wantTTL && out["expires_in"] != float64(604800) {
				t.Fatalf("%s expires_in = %v, want 604800", tc.name, out["expires_in"])
			}
		})
	}
}

// TestApproverAppFloorAuditOnce pins the straza.audit.authn login failure of
// an outdated app: one record per approver token until a request of that
// token is accepted, with via approver-token, the user, the userId, the
// device, the reason and the sourceIp, and no session, harness or
// approvalId, and a record whose write failed is written by the next
// refusal, with a log line.
func TestApproverAppFloorAuditOnce(t *testing.T) {
	t.Parallel()
	const failLine = "approver auth: the app_outdated refusal record could not be written; the next refused request writes it"
	const outbox = "outbox:straza.audit.authn"
	log, buf := captureLogger()
	app, base, fs := testAppFaultLog(t, log)
	kim := seedIdentity(t, app)
	rec := seedApproval(t, app, "u-other", []string{"dev"})
	type device struct {
		id, token string
		priv      *ecdsa.PrivateKey
	}
	refused := func(t *testing.T, d *device) {
		t.Helper()
		code, hdr, out := appCall(t, "GET", base+"/v1/approver/pending", d.token, nil, nil)
		requireOutdated(t, "pending", code, hdr, out)
	}
	nonce := 0
	refusedDecide := func(t *testing.T, d *device) {
		t.Helper()
		nonce++
		ch := fmt.Sprintf("audit-once-nonce-%d", nonce)
		insertChallenge(t, app, d.id, rec.ID, ch)
		ts := time.Now().Unix()
		body := decideBodyFor(rec.ID, "approve", ch, signApprover(t, d.priv, rec.ID, "approve", ch, ts), ts)
		code, hdr, out := appCall(t, "POST", base+"/v1/approver/decide", d.token, nil, body)
		requireOutdated(t, "decide", code, hdr, out)
	}
	accepted := func(t *testing.T, d *device) {
		t.Helper()
		if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", d.token, appBuild("29"), nil); code != http.StatusOK {
			t.Fatalf("pending with build 29 = %d %v, want 200", code, out)
		}
	}
	pushPut := func(t *testing.T, d *device) {
		t.Helper()
		push := map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-route-" + d.id}
		if code, _, out := appCall(t, "PUT", base+"/v1/approver/push", d.token, nil, push); code != http.StatusOK {
			t.Fatalf("push PUT without headers = %d %v, want 200", code, out)
		}
	}
	renew := func(t *testing.T, d *device) { d.token = mustRefresh(t, base, d.id, d.priv) }
	refusedUnwritten := func(t *testing.T, d *device) {
		fs.arm(outbox, errors.New("outbox insert failed"))
		defer fs.arm(outbox, nil)
		refused(t, d)
	}
	type step = func(*testing.T, *device)
	cases := []struct {
		name  string
		steps []step
		want  int // records of the device
	}{
		{"three refused polls of one token write one record", []step{refused, refused, refused}, 1},
		{"an accepted request between two refusals lets the second write a record", []step{refused, accepted, refused}, 2},
		{"a refused poll, an accepted push PUT and a refused poll write two records", []step{refused, pushPut, refused}, 2},
		{"a new token writes its own record", []step{refused, refused, renew, refused, refused}, 2},
		{"refused decisions write the same record once", []step{refusedDecide, refusedDecide, refused}, 1},
		{"a record whose write failed is written by the next refusal", []step{refusedUnwritten, refused, refused}, 1},
	}
	total := 0
	// The rows run in turn, because the outbox fault is the app's.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, token, priv := enrollPlatform(t, app, base, kim.ID, "android", nil)
			d := &device{id: id, token: token, priv: priv}
			for _, s := range tc.steps {
				s(t, d)
			}
			var got []map[string]any
			for _, rec := range outboxDataFor(t, app, "straza.audit.authn") {
				if rec["reason"] == outdatedReason && rec["device"] == id {
					got = append(got, rec)
				}
			}
			if len(got) != tc.want {
				t.Fatalf("records = %d, want %d: %v", len(got), tc.want, got)
			}
			fields := map[string]any{"action": "login", "outcome": "failure", "via": approverTokenVia,
				"user": "kim", "userId": kim.ID, "device": id, "reason": outdatedReason}
			for _, r := range got {
				for k, v := range fields {
					if r[k] != v {
						t.Errorf("record %s = %v, want %v (record %v)", k, r[k], v, r)
					}
				}
				if ip, _ := r["sourceIp"].(string); ip == "" {
					t.Errorf("record carries no sourceIp, though the phone's connection produced it: %v", r)
				}
				for _, k := range []string{"session", "harness", "approvalId"} {
					if _, ok := r[k]; ok {
						t.Errorf("record carries %s, which this refusal does not name: %v", k, r)
					}
				}
			}
			total += tc.want
		})
	}
	if !strings.Contains(buf.String(), failLine) {
		t.Errorf("the failed write logged no line %q:\n%s", failLine, buf.String())
	}
	// The chain is written in order, so once the barrier record is on it
	// every record before it is too.
	const barrier = "barrier"
	app.emitAuthnLogin(httptest.NewRequest("GET", "/", nil), "failure", authnFields{Reason: barrier})
	waitAuthn(t, app, barrier, func(d map[string]any) bool { return d["reason"] == barrier })
	if n := countAuthn(t, app, func(d map[string]any) bool { return d["reason"] == outdatedReason }); n != total {
		t.Fatalf("records on the chain = %d, want %d, exactly one per record in the outbox", n, total)
	}
}

// countAppWrites is a store that counts the approver device app writes, so
// that a test sees a request that writes the row and one that does not.
type countAppWrites struct {
	store.Store
	n atomic.Int32
}

func (s *countAppWrites) Approvers() store.ApproverRepo {
	return countAppWritesApprovers{s.Store.Approvers(), s}
}

type countAppWritesApprovers struct {
	store.ApproverRepo
	s *countAppWrites
}

func (r countAppWritesApprovers) SetDeviceApp(ctx context.Context, id string, from int, version string, build int, events ...store.OutboxEvent) (bool, error) {
	r.s.n.Add(1)
	return r.ApproverRepo.SetDeviceApp(ctx, id, from, version, build, events...)
}

// TestApproverAppVersionRecorded pins how strazad keeps the app version and
// build a device reports, as a pair. The headers at enroll reach the admin
// list. A valid pair that differs from the row writes the row once, and the
// same pair again writes nothing. When either header is missing or invalid,
// nothing is stored, the row keeps the pair it had, and the request is
// served. A device that reported no valid pair has neither field on the
// list.
func TestApproverAppVersionRecorded(t *testing.T) {
	t.Parallel()
	hook := &countAppWrites{}
	app, base := testAppPreRun(t, []func(*App){func(a *App) { hook.Store = a.store; a.store = hook }})
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	adminTok, _ := checkinToken(t, app, base)
	listed := func(t *testing.T, deviceID string) map[string]any {
		t.Helper()
		var rows []map[string]any
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/approvers", adminTok, nil, &rows); code != http.StatusOK {
			t.Fatalf("admin list = %d", code)
		}
		for _, row := range rows {
			if row["id"] == deviceID {
				return row
			}
		}
		t.Fatalf("device %s is not on the admin list: %v", deviceID, rows)
		return nil
	}
	// reported is the two app headers.
	reported := func(version, build string) map[string]string {
		return map[string]string{"X-Straza-App-Version": version, "X-Straza-App-Build": build}
	}

	deviceID, token, _ := enrollPlatform(t, app, base, kim.ID, "android", reported("0.1.27", "29"))
	if row := listed(t, deviceID); row["app_version"] != "0.1.27" || row["app_build"] != float64(29) {
		t.Fatalf("after enroll the list shows %v and %v, want 0.1.27 and 29", row["app_version"], row["app_build"])
	}
	if n := hook.n.Load(); n != 0 {
		t.Fatalf("enroll wrote the app %d times apart from the insert, want 0", n)
	}
	for _, hdr := range []map[string]string{nil, appBuild("29"), reported("0.1.27", "29abc"), reported("0.1 27", "29")} {
		silent, _, _ := enrollPlatform(t, app, base, kim.ID, "android", hdr)
		if row := listed(t, silent); row["app_version"] != nil || row["app_build"] != nil {
			t.Fatalf("a device enrolled with %v shows %v and %v, want neither field", hdr, row["app_version"], row["app_build"])
		}
	}
	if n := hook.n.Load(); n != 0 {
		t.Fatalf("enrollments without a valid pair wrote the app %d times, want 0", n)
	}

	push := map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-route-one"}
	cases := []struct {
		name         string
		method, path string
		body         any
		hdr          map[string]string
		// inProcess serves the request without the wire, for a value that
		// an HTTP client refuses to send.
		inProcess bool
		want      int
		version   string // the version on the list after the request
		build     int    // the build on the list after the request
		writes    int32
	}{
		{"the same values on pending write nothing", "GET", "/v1/approver/pending", nil,
			reported("0.1.27", "29"), false, http.StatusOK, "0.1.27", 29, 0},
		{"a changed build on pending updates it", "GET", "/v1/approver/pending", nil,
			reported("0.1.27", "30"), false, http.StatusOK, "0.1.27", 30, 1},
		{"the same value again writes nothing", "GET", "/v1/approver/pending", nil,
			reported("0.1.27", "30"), false, http.StatusOK, "0.1.27", 30, 0},
		{"a changed version with the same build updates the pair", "GET", "/v1/approver/history", nil,
			reported("0.1.28", "30"), false, http.StatusOK, "0.1.28", 30, 1},
		{"a version of 33 characters stores nothing beside a new build", "GET", "/v1/approver/pending", nil,
			reported(strings.Repeat("1", 33), "31"), false, http.StatusOK, "0.1.28", 30, 0},
		{"a version with a space stores nothing beside a new build", "GET", "/v1/approver/pending", nil,
			reported("0.1 .29", "31"), false, http.StatusOK, "0.1.28", 30, 0},
		{"a version with a NUL stores nothing beside a new build", "GET", "/v1/approver/pending", nil,
			reported("0.1.29\x00", "31"), true, http.StatusOK, "0.1.28", 30, 0},
		{"a new build alone stores nothing", "GET", "/v1/approver/pending", nil,
			appBuild("31"), false, http.StatusOK, "0.1.28", 30, 0},
		{"an invalid build stores nothing beside a new version", "PUT", "/v1/approver/push", push,
			reported("0.1.29", "30abc"), false, http.StatusOK, "0.1.28", 30, 0},
		{"a new version alone stores nothing", "PUT", "/v1/approver/push", push,
			map[string]string{"X-Straza-App-Version": "0.1.29"}, false, http.StatusOK, "0.1.28", 30, 0},
		{"no headers write nothing", "DELETE", "/v1/approver/push", push,
			nil, false, http.StatusOK, "0.1.28", 30, 0},
		{"a refused request records the build it reported", "GET", "/v1/approver/pending", nil,
			reported("0.1.27", "28"), false, http.StatusUpgradeRequired, "0.1.27", 28, 1},
	}
	// The rows run in turn on one device, each from the row the last left.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := hook.n.Load()
			var code int
			if tc.inProcess {
				req := httptest.NewRequest(tc.method, tc.path, nil)
				req.Header.Set("Authorization", "Bearer "+token)
				for k, v := range tc.hdr {
					req.Header[k] = []string{v}
				}
				rec := httptest.NewRecorder()
				app.http.Handler.ServeHTTP(rec, req)
				code = rec.Code
			} else {
				code, _, _ = appCall(t, tc.method, base+tc.path, token, tc.hdr, tc.body)
			}
			if code != tc.want {
				t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, code, tc.want)
			}
			if n := hook.n.Load() - before; n != tc.writes {
				t.Fatalf("app writes = %d, want %d", n, tc.writes)
			}
			if row := listed(t, deviceID); row["app_version"] != tc.version || row["app_build"] != float64(tc.build) {
				t.Fatalf("the list shows %v and %v, want %s and %d", row["app_version"], row["app_build"], tc.version, tc.build)
			}
		})
	}
}

// TestApproverDecideRenewToken pins the fresh approver token of a signed
// decision. renew_token true on a decision that succeeds answers a token
// good for 604800 seconds with the deployment's project, and the token
// becomes the device's current one, so the token it replaced answers
// token_expired once the device has used the fresh one. Without
// renew_token, with a bearer that is not the current token, or on a
// decision that fails, nothing is minted and no project is answered. A
// token whose id strazad could not record is held back with a log line,
// and the answer stays 200.
func TestApproverDecideRenewToken(t *testing.T) {
	t.Parallel()
	type env struct {
		app      *App
		base     string
		deviceID string
		token    string
		priv     *ecdsa.PrivateKey
		rec      approval.Record
		hdr      map[string]string // the app headers and the person's session, which a phone is not asked for
	}
	signed := func(t *testing.T, e env, ch string, ts int64, renew any) map[string]any {
		body := decideBodyFor(e.rec.ID, "approve", ch, signApprover(t, e.priv, e.rec.ID, "approve", ch, ts), ts)
		if renew != nil {
			body["renew_token"] = renew
		}
		return body
	}
	// fresh decides the request with a challenge from the decidable feed.
	fresh := func(renew any) func(*testing.T, env) map[string]any {
		return func(t *testing.T, e env) map[string]any {
			return signed(t, e, decidableChallenge(t, e.base, e.token, e.rec.ID, e.hdr), time.Now().Unix(), renew)
		}
	}
	// resolved approves the request, then denies it, which answers 409.
	resolved := func(t *testing.T, e env) map[string]any {
		if code, _, out := callJSON(t, "POST", e.base+"/v1/approver/decide", e.token, fresh(nil)(t, e)); code != http.StatusOK {
			t.Fatalf("first decision = %d %v", code, out)
		}
		const ch = "resolved-challenge-nonce"
		insertChallenge(t, e.app, e.deviceID, e.rec.ID, ch)
		ts := time.Now().Unix()
		body := decideBodyFor(e.rec.ID, "deny", ch, signApprover(t, e.priv, e.rec.ID, "deny", ch, ts), ts)
		body["renew_token"] = true
		return body
	}
	// repeated approves the request twice, and the second, idempotent
	// decision answers 200.
	repeated := func(t *testing.T, e env) map[string]any {
		if code, _, out := callJSON(t, "POST", e.base+"/v1/approver/decide", e.token, fresh(nil)(t, e)); code != http.StatusOK {
			t.Fatalf("first decision = %d %v", code, out)
		}
		insertChallenge(t, e.app, e.deviceID, e.rec.ID, "repeated-challenge-nonce")
		return signed(t, e, "repeated-challenge-nonce", time.Now().Unix(), true)
	}
	stale := func(t *testing.T, e env) map[string]any {
		return signed(t, e, decidableChallenge(t, e.base, e.token, e.rec.ID), time.Now().Add(-10*time.Minute).Unix(), true)
	}
	forged := func(t *testing.T, e env) map[string]any {
		body := fresh(true)(t, e)
		other, _ := genApproverKey(t)
		ts := body["ts"].(int64)
		body["signature"] = signApprover(t, other, e.rec.ID, "approve", body["challenge"].(string), ts)
		return body
	}
	cases := []struct {
		name     string
		platform string
		roles    []string // the roles that decide the request
		body     func(*testing.T, env) map[string]any
		fault    error // the write of the token id fails with it
		want     int
		wantCode string
		minted   bool
		logged   bool
	}{
		{name: "renew_token true answers a fresh token", platform: "android", body: fresh(true), want: http.StatusOK, minted: true},
		{name: "renew_token true on a browser answers a fresh token", platform: "browser", body: fresh(true), want: http.StatusOK, minted: true},
		{name: "renew_token absent answers the state alone", platform: "android", body: fresh(nil), want: http.StatusOK},
		{name: "renew_token false answers the state alone", platform: "android", body: fresh(false), want: http.StatusOK},
		{name: "renew_token true with a bearer a refresh replaced answers the state alone", platform: "android",
			body: func(t *testing.T, e env) map[string]any {
				body := fresh(true)(t, e)
				mustRefresh(t, e.base, e.deviceID, e.priv)
				return body
			}, want: http.StatusOK},
		{name: "an idempotent repeat of the decision answers a fresh token", platform: "android", body: repeated,
			want: http.StatusOK, minted: true},
		{name: "a 409 mints nothing", platform: "android", body: resolved, want: http.StatusConflict},
		{name: "a 403 not_authorized mints nothing", platform: "android", roles: []string{"auditor"},
			body: func(t *testing.T, e env) map[string]any {
				insertChallenge(t, e.app, e.deviceID, e.rec.ID, "not-approver-challenge-nonce")
				return signed(t, e, "not-approver-challenge-nonce", time.Now().Unix(), true)
			}, want: http.StatusForbidden, wantCode: codeNotAuthorized},
		{name: "a 401 challenge_rejected for a bad signature mints nothing", platform: "android", body: forged,
			want: http.StatusUnauthorized, wantCode: codeChallengeRejected},
		{name: "a 401 challenge_rejected for a stale timestamp mints nothing", platform: "android", body: stale,
			want: http.StatusUnauthorized, wantCode: codeChallengeRejected},
		{name: "a failed write of the token id answers the state alone", platform: "android", body: fresh(true),
			fault: errors.New("token id write failed"), want: http.StatusOK, logged: true},
		{name: "a device row gone at the write answers the state alone", platform: "android", body: fresh(true),
			fault: store.ErrNotFound, want: http.StatusOK, logged: true},
		{name: "a store outage at the write answers the state alone", platform: "android", body: fresh(true),
			fault: pgDown, want: http.StatusOK, logged: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, buf := captureLogger()
			app, base, fs := testAppFaultLog(t, log)
			kim := seedIdentity(t, app)
			deviceID, old, priv := enrollPlatform(t, app, base, kim.ID, tc.platform, appBuild("29"))
			roles := tc.roles
			if roles == nil {
				roles = []string{"dev"}
			}
			e := env{app: app, base: base, deviceID: deviceID, token: old, priv: priv,
				rec: seedApproval(t, app, "u-other", roles), hdr: withSession(signedInAs(t, app, kim.ID))}
			body := tc.body(t, e)
			before := deviceTokenID(t, app, deviceID)
			if tc.fault != nil {
				fs.arm("approvers.settoken", tc.fault)
			}
			code, _, out := appCall(t, "POST", base+"/v1/approver/decide", old, e.hdr, body)
			fs.disarm()
			if code != tc.want {
				t.Fatalf("decide = %d %v, want %d", code, out, tc.want)
			}
			if tc.wantCode != "" && out["code"] != tc.wantCode {
				t.Fatalf("decide code = %v, want %s", out["code"], tc.wantCode)
			}
			if !tc.minted {
				for _, k := range []string{"device_token", "expires_in", "project"} {
					if _, ok := out[k]; ok {
						t.Fatalf("decide answered %s: %v", k, out)
					}
				}
				if code == http.StatusOK && (out["state"] != "approved" || len(out) != 1) {
					t.Fatalf("decide = %v, want the state approved alone", out)
				}
				if got := deviceTokenID(t, app, deviceID); got != before {
					t.Fatalf("the row names token %q after the decision, want %q as before", got, before)
				}
				if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", old, e.hdr, nil); code != http.StatusOK {
					t.Fatalf("pending with the token held before the decision = %d %v, want 200", code, out)
				}
			} else {
				renewed, _ := out["device_token"].(string)
				if out["state"] != "approved" || renewed == "" || out["expires_in"] != float64(604800) || len(out) != 4 {
					t.Fatalf("decide = %v, want the state approved, a device_token, expires_in 604800 and project", out)
				}
				ref := app.projectRef()
				requireProject(t, "decide", out, ref.ID, ref.Name)
				if got, want := deviceTokenID(t, app, deviceID), tokenJTI(t, app, renewed); got != want {
					t.Fatalf("the row names token %q, want the fresh token %q", got, want)
				}
				if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", renewed, e.hdr, nil); code != http.StatusOK {
					t.Fatalf("pending with the fresh token = %d %v, want 200", code, out)
				}
				code, _, out := appCall(t, "GET", base+"/v1/approver/pending", old, e.hdr, nil)
				requireSuperseded(t, "pending with the token the fresh one replaced", code, out)
			}
			var lines []string
			for _, l := range strings.Split(buf.String(), "\n") {
				if strings.Contains(l, renewUnrecordedLog) {
					lines = append(lines, l)
				}
			}
			if !tc.logged {
				if len(lines) != 0 {
					t.Fatalf("the log holds %q: %v", renewUnrecordedLog, lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("lines %q = %d, want 1:\n%s", renewUnrecordedLog, len(lines), buf.String())
			}
			for _, want := range []string{"level=WARN", "device=" + deviceID, "user=" + kim.ID, "err="} {
				if !strings.Contains(lines[0], want) {
					t.Fatalf("the line lacks %s: %s", want, lines[0])
				}
			}
		})
	}
}

// TestApproverEnrollTokenUsed pins the answers of an enroll code that does
// not enroll. A used code answers 401 enroll_token_used with the sentence
// and writes no record, also when a channel mismatch spent it. An expired
// unused, an unknown and a missing code answer the plain 401. A used code
// with a bad key answers 400 and stays used.
func TestApproverEnrollTokenUsed(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	ctx := context.Background()
	_, spki := genApproverKey(t)
	post := func(t *testing.T, code, platform, key string) (int, map[string]any) {
		t.Helper()
		status, _, out := callJSON(t, "POST", base+"/v1/approver/enroll", "", map[string]any{
			"enroll_token": code,
			"device": map[string]any{
				"name": "kim-pixel", "platform": platform, "key_alg": "ecdsa-p256",
				"public_key": key, "key_security_level": "strongbox",
				"attestation": map[string]any{"kind": "none"},
			},
		})
		return status, out
	}
	mint := func(t *testing.T) string {
		t.Helper()
		grant, err := app.approval.MintEnrollToken(ctx, kim.ID, approval.EnrollChannelMobile)
		if err != nil {
			t.Fatal(err)
		}
		return grant.Token
	}
	spend := func(t *testing.T, code, platform string, want int) {
		t.Helper()
		if status, out := post(t, code, platform, spki); status != want {
			t.Fatalf("the post that spends the code = %d %v, want %d", status, out, want)
		}
	}
	used := func(t *testing.T) string {
		code := mint(t)
		spend(t, code, "android", http.StatusCreated)
		return code
	}
	expired := func(t *testing.T) string {
		code := "expired-unused-enroll-code"
		sum := sha256.Sum256([]byte(code))
		now := time.Now().UTC()
		if _, err := app.store.Approvers().InsertEnrollToken(ctx, store.ApproverEnrollToken{
			TokenHash: hex.EncodeToString(sum[:]), UserID: kim.ID, Channel: approval.EnrollChannelMobile,
			CreatedAt: now.Add(-20 * time.Minute), ExpiresAt: now.Add(-10 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		return code
	}
	mismatched := func(t *testing.T) string {
		code := mint(t)
		spend(t, code, "browser", http.StatusUnauthorized)
		return code
	}
	cases := []struct {
		name     string
		code     func(*testing.T) string
		key      string
		want     int
		wantCode string
		wantMsg  string
	}{
		{"the second post of one code", used, spki, http.StatusUnauthorized, "enroll_token_used", enrollUsedMsg},
		{"a code a channel mismatch spent", mismatched, spki, http.StatusUnauthorized, "enroll_token_used", enrollUsedMsg},
		{"an expired unused code", expired, spki, http.StatusUnauthorized, "", approval.ErrEnrollTokenInvalid.Error()},
		{"an unknown code", func(*testing.T) string { return "unknown-enroll-code" }, spki,
			http.StatusUnauthorized, "", approval.ErrEnrollTokenInvalid.Error()},
		{"no code", func(*testing.T) string { return "" }, spki, http.StatusUnauthorized, "", approval.ErrEnrollTokenInvalid.Error()},
		{"a used code with a bad key", used, "not a key", http.StatusBadRequest, "", approval.ErrBadKey.Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := tc.code(t)
			head, err := app.store.Outbox().Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			status, out := post(t, code, "android", tc.key)
			if status != tc.want || out["error"] != tc.wantMsg {
				t.Fatalf("enroll = %d %v, want %d with %q", status, out, tc.want, tc.wantMsg)
			}
			if got, _ := out["code"].(string); got != tc.wantCode {
				t.Fatalf("enroll code = %q, want %q", got, tc.wantCode)
			}
			if now, _ := app.store.Outbox().Head(ctx); now != head {
				t.Fatalf("the refused enrollment wrote an outbox row: head %q, was %q", now, head)
			}
			if tc.want == http.StatusBadRequest {
				if status, out := post(t, code, "android", spki); status != http.StatusUnauthorized || out["code"] != "enroll_token_used" {
					t.Fatalf("the code after the bad key = %d %v, want 401 enroll_token_used", status, out)
				}
			}
		})
	}
}

// TestApproverAppHeaders pins the forms of the two app headers. A version is
// 1 to 32 characters from letters, digits, dot, plus, underscore and
// hyphen. A build is 1 to 9 decimal digits of value 1 or more. Any other
// value reads as none: an empty version and build 0.
func TestApproverAppHeaders(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		version, build string
		set            bool
		wantVersion    string
		wantBuild      int
	}{
		{"none sent", "", "", false, "", 0},
		{"a store version and build", "0.1.27", "29", true, "0.1.27", 29},
		{"every allowed character", "1.0.0-beta_2+Build.7", "1", true, "1.0.0-beta_2+Build.7", 1},
		{"32 characters", strings.Repeat("a", 32), "999999999", true, strings.Repeat("a", 32), 999999999},
		{"33 characters", strings.Repeat("a", 33), "29", true, "", 29},
		{"empty values", "", "", true, "", 0},
		{"a space", "0.1 27", " 29", true, "", 0},
		{"a NUL", "0.1.27\x00", "29\x00", true, "", 0},
		{"a newline", "0.1.27\n", "29\n", true, "", 0},
		{"markup", "<b>0.1</b>", "2e1", true, "", 0},
		{"a letter outside ASCII", "0.1.27é", "２９", true, "", 0},
		{"leading zeros", "0.1.27", "0029", true, "0.1.27", 29},
		{"a sign", "0.1.27", "+29", true, "0.1.27", 0},
		{"a negative build", "0.1.27", "-1", true, "0.1.27", 0},
		{"build 0", "0.1.27", "0", true, "0.1.27", 0},
		{"nine zeros", "0.1.27", "000000000", true, "0.1.27", 0},
		{"ten digits", "0.1.27", "1000000000", true, "0.1.27", 0},
		{"a build with letters", "0.1.27", "29abc", true, "0.1.27", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/v1/approver/pending", nil)
			if tc.set {
				r.Header["X-Straza-App-Version"] = []string{tc.version}
				r.Header["X-Straza-App-Build"] = []string{tc.build}
			}
			if v, b := approverAppHeaders(r); v != tc.wantVersion || b != tc.wantBuild {
				t.Fatalf("approverAppHeaders = %q, %d, want %q, %d", v, b, tc.wantVersion, tc.wantBuild)
			}
		})
	}
}

// TestKeyRetireAfterApproverLife pins how long a retiring session signing
// key keeps verifying: the longer of the device credential life and the 30
// days an approver token minted before the 7-day life can live, plus one
// reload interval.
func TestKeyRetireAfterApproverLife(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	cases := []struct {
		name           string
		deviceTokenTTL time.Duration
		want           time.Duration
	}{
		{"the default device credential life of 720 hours", 0, 720*time.Hour + authn.KeyReloadInterval},
		{"a device credential life of 24 hours", day, 30*day + authn.KeyReloadInterval},
		{"a device credential life of 10 days", 10 * day, 30*day + authn.KeyReloadInterval},
		{"a device credential life of 40 days", 40 * day, 40*day + authn.KeyReloadInterval},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &App{cfg: config.Config{Governance: config.Governance{DeviceTokenTTL: tc.deviceTokenTTL}}}
			if got := a.keyRetireAfter(); got != tc.want {
				t.Fatalf("keyRetireAfter = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRetiredKeyKeepsEarlierApproverToken pins that an approver token that
// the build before the 7-day life minted with its 30 days still verifies
// after the key that signed it went through a rotation, while the token
// has life left, whatever governance.deviceTokenTTL says.
func TestRetiredKeyKeepsEarlierApproverToken(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	cases := []struct {
		name           string
		deviceTokenTTL time.Duration
	}{
		{"governance.deviceTokenTTL at its default", 0},
		{"governance.deviceTokenTTL at 24 hours", day},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t, func(c *config.Config) { c.Governance.DeviceTokenTTL = tc.deviceTokenTTL })
			ctx := context.Background()
			kim := seedIdentity(t, app)
			deviceID, _, _ := enrollPlatform(t, app, base, kim.ID, "android", nil)
			// The token of the earlier build, 30 days, as the device's current one.
			old, err := app.tokens.MintApproverToken(kim.ID, deviceID, 30*day)
			if err != nil {
				t.Fatal(err)
			}
			if err := app.store.Approvers().SetDeviceTokenID(ctx, deviceID, tokenJTI(t, app, old), ""); err != nil {
				t.Fatal(err)
			}
			if code, _, out := callJSON(t, "GET", base+"/v1/approver/pending", old, nil); code != http.StatusOK {
				t.Fatalf("pending before the rotation = %d %v", code, out)
			}
			if _, err := app.tokens.Stage(ctx); err != nil {
				t.Fatal(err)
			}
			app.sessionKeyStep(ctx, time.Now().Add(2*authn.KeyReloadInterval+time.Second))
			// Eight days after the rotation the token has 22 days of life left.
			app.sessionKeyStep(ctx, time.Now().Add(8*day))
			app.sessionKeyStep(ctx, time.Now().Add(8*day))
			if code, _, out := callJSON(t, "GET", base+"/v1/approver/pending", old, nil); code != http.StatusOK {
				t.Fatalf("pending 8 days after a rotation with a token that has 22 days left = %d %v, want 200", code, out)
			}
		})
	}
}

// refusalRecords counts the straza.audit.authn records in the outbox with
// reason that name deviceID or, for a record without a device, its user.
func refusalRecords(t *testing.T, app *App, reason, deviceID, userID string) int {
	t.Helper()
	n := 0
	for _, rec := range outboxDataFor(t, app, "straza.audit.authn") {
		if rec["reason"] != reason {
			continue
		}
		if dev, ok := rec["device"]; (ok && dev == deviceID) || (!ok && rec["userId"] == userID) {
			n++
		}
	}
	return n
}

// TestApproverRefusalsAtOnceWriteOne pins that refusals of one approver
// token that arrive together, as the polls of an outdated phone and a
// browser tab do, write one record, for an outdated app and for a locked
// user, and that refusals that arrive together while the write fails write
// none and leave the next refusal to write it.
func TestApproverRefusalsAtOnceWriteOne(t *testing.T) {
	t.Parallel()
	const n = 8
	cases := []struct {
		name      string
		locked    bool              // the user is locked, so the refusal is user_inactive
		hdr       map[string]string // the app headers of each poll
		reason    string
		failFirst bool // the outbox refuses the writes of the n refusals
	}{
		{"eight outdated polls at once write one record", false, nil, outdatedReason, false},
		{"eight outdated polls at once while the write fails write none, and the next writes it", false, nil, outdatedReason, true},
		{"eight polls of a locked user at once write one record", true, appBuild("29"), "user is locked", false},
		{"eight polls of a locked user at once while the write fails write none, and the next writes it", true, appBuild("29"), "user is locked", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base, fs := testAppFault(t)
			kim := seedIdentity(t, app)
			deviceID, token, _ := enrollPlatform(t, app, base, kim.ID, "android", nil)
			if tc.locked {
				app.denylist.revokeUser(kim.ID)
			}
			poll := func() {
				code, _, out := appCall(t, "GET", base+"/v1/approver/pending", token, tc.hdr, nil)
				if code != http.StatusUpgradeRequired && code != http.StatusUnauthorized {
					t.Errorf("pending = %d %v, want a refusal", code, out)
				}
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
					poll()
				}()
			}
			close(start)
			wg.Wait()
			if tc.failFirst {
				fs.disarm()
				if got := refusalRecords(t, app, tc.reason, deviceID, kim.ID); got != 0 {
					t.Fatalf("refusals whose writes failed wrote %d records, want 0", got)
				}
				poll()
				poll()
			}
			if got := refusalRecords(t, app, tc.reason, deviceID, kim.ID); got != 1 {
				t.Fatalf("records = %d, want 1", got)
			}
		})
	}
}

// TestApproverRefusalMemoryPerDevice pins that the memory of refusals holds
// at most one entry per device: a phone that renews and is refused again,
// and a device whose locked user presents one token after another, write a
// record per token and leave one entry, and an accepted request of the
// device removes it.
func TestApproverRefusalMemoryPerDevice(t *testing.T) {
	t.Parallel()
	const rounds = 20
	entries := func(app *App) int {
		n := 0
		app.approverRefused.Range(func(_, _ any) bool { n++; return true })
		return n
	}
	cases := []struct {
		name string
		// run refuses the device's requests and answers the reason and the
		// records it wants.
		run func(t *testing.T, app *App, base string, kim store.User, deviceID, token string, priv *ecdsa.PrivateKey) (string, int)
	}{
		{"a phone that renews and is refused again", func(t *testing.T, _ *App, base string, _ store.User, deviceID, token string, priv *ecdsa.PrivateKey) (string, int) {
			for i := 0; i < rounds; i++ {
				code, hdr, out := appCall(t, "GET", base+"/v1/approver/pending", token, nil, nil)
				requireOutdated(t, "pending", code, hdr, out)
				token = mustRefresh(t, base, deviceID, priv)
			}
			return outdatedReason, rounds
		}},
		{"a locked user's device that presents one token after another", func(t *testing.T, app *App, base string, kim store.User, deviceID, _ string, _ *ecdsa.PrivateKey) (string, int) {
			app.denylist.revokeUser(kim.ID)
			for i := 0; i < rounds; i++ {
				tok, err := app.tokens.MintApproverToken(kim.ID, deviceID, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", tok, appBuild("29"), nil); code != http.StatusUnauthorized || out["code"] != codeUserInactive {
					t.Fatalf("pending = %d %v, want 401 %s", code, out, codeUserInactive)
				}
			}
			app.denylist.allowUser(kim.ID)
			return "user is locked", rounds
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t)
			kim := seedIdentity(t, app)
			deviceID, token, priv := enrollPlatform(t, app, base, kim.ID, "android", nil)
			reason, want := tc.run(t, app, base, kim, deviceID, token, priv)
			if got := refusalRecords(t, app, reason, deviceID, kim.ID); got != want {
				t.Fatalf("records = %d, want %d, one per token", got, want)
			}
			if n := entries(app); n != 1 {
				t.Fatalf("the memory holds %d entries for one device, want 1", n)
			}
			current := mustRefresh(t, base, deviceID, priv)
			if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", current, appBuild("29"), nil); code != http.StatusOK {
				t.Fatalf("pending with build 29 = %d %v, want 200", code, out)
			}
			if n := entries(app); n != 0 {
				t.Fatalf("the memory holds %d entries after an accepted request, want 0", n)
			}
		})
	}
}

// TestApproverEnrollStoreFailure pins the answer of an enrollment whose
// device insert fails: 503 service_unavailable with Retry-After for an
// outage, and 500 service_unavailable with the outage sentence and a
// correlation id for any other failure, never the cause.
func TestApproverEnrollStoreFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		err   error
		check func(*testing.T, int, http.Header, map[string]any)
	}{
		{"a store outage", pgDown, func(t *testing.T, code int, hdr http.Header, out map[string]any) {
			requireOutage(t, "enroll", code, hdr, out)
			if out["code"] != codeServiceUnavailable {
				t.Fatalf("enroll code = %v, want %s", out["code"], codeServiceUnavailable)
			}
		}},
		{"any other store error", errors.New("boom: no such column: app_version"), func(t *testing.T, code int, _ http.Header, out map[string]any) {
			requireUnexpected500(t, "enroll", code, out)
			if strings.Contains(fmt.Sprint(out), "boom") {
				t.Fatalf("the answer leaks the cause: %v", out)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, base, fs := testAppFault(t)
			kim := seedIdentity(t, app)
			grant, err := app.approval.MintEnrollToken(context.Background(), kim.ID, approval.EnrollChannelMobile)
			if err != nil {
				t.Fatal(err)
			}
			_, spki := genApproverKey(t)
			fs.arm("approvers.insert", tc.err)
			code, hdr, out := appCall(t, "POST", base+"/v1/approver/enroll", "", appBuild("29"), map[string]any{
				"enroll_token": grant.Token,
				"device": map[string]any{
					"name": "kim-android", "platform": "android", "key_alg": "ecdsa-p256",
					"public_key": spki, "key_security_level": "strongbox",
					"attestation": map[string]any{"kind": "none"},
				},
			})
			tc.check(t, code, hdr, out)
		})
	}
}

// TestApproverColumnsMissingAnswerUnavailable pins a server of this build
// that runs while migration 49 is moved down: every approver route a phone
// calls with its bearer, and enroll, answer service_unavailable, never
// device_revoked.
func TestApproverColumnsMissingAnswerUnavailable(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	deviceID, tok, priv := enrollPlatform(t, app, base, kim.ID, "android", appBuild("29"))
	rec := seedApproval(t, app, "u-other", []string{"dev"})
	const ch = "columns-missing-challenge-nonce"
	insertChallenge(t, app, deviceID, rec.ID, ch)
	grant, err := app.approval.MintEnrollToken(context.Background(), kim.ID, approval.EnrollChannelMobile)
	if err != nil {
		t.Fatal(err)
	}
	mover, ok := app.store.(interface {
		MigrateTo(ctx context.Context, version uint) (uint, error)
	})
	if !ok {
		t.Fatal("the test store cannot move its schema")
	}
	moveSchemaDown(t, mover, 48)
	ts := time.Now().Unix()
	push := map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-route-one"}
	_, spki := genApproverKey(t)
	routes := []struct {
		name, method, path, bearer string
		body                       any
	}{
		{"pending", "GET", "/v1/approver/pending", tok, nil},
		{"history", "GET", "/v1/approver/history", tok, nil},
		{"decide", "POST", "/v1/approver/decide", tok,
			decideBodyFor(rec.ID, "approve", ch, signApprover(t, priv, rec.ID, "approve", ch, ts), ts)},
		{"push put", "PUT", "/v1/approver/push", tok, push},
		{"push delete", "DELETE", "/v1/approver/push", tok, push},
		{"unenroll", "DELETE", "/v1/approver/enrollment", tok, nil},
		{"enroll", "POST", "/v1/approver/enroll", "", map[string]any{
			"enroll_token": grant.Token,
			"device": map[string]any{
				"name": "kim-second", "platform": "android", "key_alg": "ecdsa-p256",
				"public_key": spki, "key_security_level": "strongbox",
				"attestation": map[string]any{"kind": "none"},
			},
		}},
	}
	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			code, _, out := callJSON(t, rt.method, base+rt.path, rt.bearer, rt.body)
			requireUnexpected500(t, rt.name+" below migration 49", code, out)
		})
	}
}

// moveSchemaDown moves the test store's schema down to target from wherever
// the newest migration stands. A move down takes one migration per run, and
// a refused longer move answers the version the database is at, so the
// steps start one below that.
func moveSchemaDown(t *testing.T, mover interface {
	MigrateTo(ctx context.Context, version uint) (uint, error)
}, target uint) {
	t.Helper()
	cur, err := mover.MigrateTo(context.Background(), target)
	if err == nil {
		return
	}
	if cur <= target {
		t.Fatalf("MigrateTo(%d) = %d, %v", target, cur, err)
	}
	for v := cur - 1; v >= target; v-- {
		if got, err := mover.MigrateTo(context.Background(), v); err != nil || got != v {
			t.Fatalf("MigrateTo(%d) = %d, %v", v, got, err)
		}
	}
}
