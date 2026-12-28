package server

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The answers and the records of a browser without a signed-in session of
// its person, word for word, so that a reword fails here.
const (
	sessionRequiredSays  = "Sign in to Straza in this browser to see and answer approvals."
	sessionOtherUserSays = "This browser is set up for another user. Remove it under Devices, then set it up again."
	noSessionReason      = "browser without a signed-in session"
	otherSessionReason   = "browser with another person's session"
)

// withSession is the app headers of build 39 with the session token tok, and
// without the session header for "".
func withSession(tok string) map[string]string {
	h := map[string]string{"X-Straza-App-Version": "0.1.31", "X-Straza-App-Build": "39"}
	if tok != "" {
		h["Straza-Session"] = tok
	}
	return h
}

// signedInAs stores a live self-service session of userID and answers its
// token.
func signedInAs(t *testing.T, app *App, userID string) string {
	t.Helper()
	_, tok := storedSession(t, app, userID, "", "self-service")
	return tok
}

// browserRoute is one route that shows or answers a request, with the answer
// a device reads once its session passes: a browser, and a phone.
type browserRoute struct {
	name           string
	browser, phone int
	call           func(t *testing.T, dev newDevice, hdr map[string]string) (int, http.Header, map[string]any)
}

// browserRoutes are the five routes of requireCurrentApp. rec is the request
// the decision answers, over a challenge of the device's own.
func browserRoutes(t *testing.T, app *App, base string, rec approval.Record) []browserRoute {
	t.Helper()
	get := func(path string) func(*testing.T, newDevice, map[string]string) (int, http.Header, map[string]any) {
		return func(t *testing.T, dev newDevice, hdr map[string]string) (int, http.Header, map[string]any) {
			return appCall(t, "GET", base+path, dev.token, hdr, nil)
		}
	}
	return []browserRoute{
		{"pending", 200, 200, get("/v1/approver/pending")},
		{"history", 200, 200, get("/v1/approver/history")},
		{"device-requests", 403, 200, get("/v1/approver/device-requests")},
		{"device-requests/{id}", 403, 404, func(t *testing.T, dev newDevice, hdr map[string]string) (int, http.Header, map[string]any) {
			return appCall(t, "POST", base+"/v1/approver/device-requests/apd_none", dev.token, hdr,
				map[string]any{"verdict": "allow", "ts": time.Now().Unix(), "signature": "AA=="})
		}},
		{"decide", 200, 200, func(t *testing.T, dev newDevice, hdr map[string]string) (int, http.Header, map[string]any) {
			ch := "challenge-of-" + dev.ID
			insertChallenge(t, app, dev.ID, rec.ID, ch)
			return appCall(t, "POST", base+"/v1/approver/decide", dev.token, hdr, approveBody(t, dev.priv, rec.ID, ch))
		}},
	}
}

// requestOf raises a request for the holders of the role dev, in a session
// and for a user of name, because both have a rate limit.
func requestOf(t *testing.T, app *App, name string) approval.Record {
	t.Helper()
	rec, err := app.approval.Request(context.Background(), approval.RequestInput{
		SessionID: "s-" + name, UserID: "u-" + name, Username: "nova", RuleID: "r-1", SetName: "g",
		ArgvHash: "sha256:" + name, Lane: "hook", Summary: "shell.exec: deploy-prod",
		Spec: policy.ApproveSpec{Roles: []string{"dev"}, TimeoutSeconds: 90, RetryTTLSeconds: 60},
	})
	if err != nil {
		t.Fatalf("raise a request: %v", err)
	}
	return rec
}

// approveBody is a signed approval of recID over challenge.
func approveBody(t *testing.T, priv *ecdsa.PrivateKey, recID, challenge string) map[string]any {
	t.Helper()
	ts := time.Now().Unix()
	return decideBodyFor(recID, "approve", challenge, signApprover(t, priv, recID, "approve", challenge, ts), ts)
}

// requireSessionRefusal asserts a refusal with status, code and sentence and
// nothing else, and with no code that makes a client drop or renew its key.
func requireSessionRefusal(t *testing.T, what string, code int, out map[string]any, status int, wantCode, says string) {
	t.Helper()
	if code != status || out["code"] != wantCode || out["error"] != says || len(out) != 2 {
		t.Errorf("%s = %d %v, want %d %s %q", what, code, out, status, wantCode, says)
	}
}

// TestBrowserNeedsSignedInPerson is the table of what a device brings to the
// five routes that show or answer a request. A device that is no phone
// passes with a live session of its own person that a browser sign-in
// opened, and with nothing else. A refusal leaves the request pending and
// the device's row unwritten. A phone is not asked for a session.
func TestBrowserNeedsSignedInPerson(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	max := mkHuman(t, app, "max")
	ctx := context.Background()

	session := func(userID, harness string) func(*testing.T) string {
		return func(t *testing.T) string {
			_, tok := storedSession(t, app, userID, "", harness)
			return tok
		}
	}
	// over is a session of kim that status ended, which no denylist holds.
	over := func(status string) func(*testing.T) string {
		return func(t *testing.T) string {
			id, tok := storedSession(t, app, kim.ID, "", "self-service")
			if err := app.store.Sessions().SetStatus(ctx, id, status); err != nil {
				t.Fatal(err)
			}
			return tok
		}
	}
	const passes, required, other = "", codeSessionRequired, codeSessionOtherUser
	cases := []struct {
		name     string
		platform string
		session  func(*testing.T) string // nil sends no header
		want     string                  // the code of the refusal
	}{
		{"a phone without the header", "android", nil, passes},
		{"an iPhone without the header", "ios", nil, passes},
		{"a phone with another person's session", "android", session(max.ID, "self-service"), passes},
		{"a self-service session of the same person", "browser", session(kim.ID, "self-service"), passes},
		{"a console session of the same person", "browser", session(kim.ID, "console"), passes},
		{"an unknown platform with a session", "linux", session(kim.ID, "self-service"), passes},
		{"an unknown platform without the header", "linux", nil, required},
		{"no header", "browser", nil, required},
		{"an empty header", "browser", func(*testing.T) string { return " " }, required},
		{"garbage", "browser", func(*testing.T) string { return "not-a-token" }, required},
		{"the scheme word before the token", "browser", func(t *testing.T) string { return "Bearer " + signedInAs(t, app, kim.ID) }, required},
		{"an expired token", "browser", func(t *testing.T) string {
			id, _ := storedSession(t, app, kim.ID, "", "self-service")
			return signedSessionToken(t, app, base, id, time.Now().Add(-time.Hour))
		}, required},
		{"an ID token, which names no session", "browser", func(t *testing.T) string {
			return loginDeviceFlow(t, base, "kim", "hunter2!")
		}, required},
		{"the approver token of a device", "browser", func(t *testing.T) string {
			tok, err := app.tokens.MintApproverToken(kim.ID, "apd_any", time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			return tok
		}, required},
		{"a session that strazad does not know", "browser", func(t *testing.T) string {
			return mintSnapshotSession(t, app, kim.ID, "ses-none")
		}, required},
		{"an ended session", "browser", over(store.SessionClosed), required},
		{"a revoked session", "browser", over(store.SessionRevoked), required},
		{"a session on the denylist alone", "browser", func(t *testing.T) string {
			id, tok := storedSession(t, app, kim.ID, "", "self-service")
			app.denylist.revokeSession(id)
			return tok
		}, required},
		{"a session on a revoked device", "browser", func(t *testing.T) string {
			row, _ := mintDevice(t, app, kim.ID, store.DeviceClientHuman, "cli:kim-left")
			_, tok := storedSession(t, app, kim.ID, row.ID, "self-service")
			app.denylist.RevokeDevice(row.ID)
			return tok
		}, required},
		{"an agent harness of the same person", "browser", session(kim.ID, "claude-code"), required},
		{"a harness without a name of the same person", "browser", session(kim.ID, ""), required},
		{"a session bound to a key", "browser", func(t *testing.T) string {
			id, _ := storedSession(t, app, kim.ID, "", "console")
			return bindToken(t, app, authn.Claims{Subject: kim.ID, Session: id, Harness: "console/1"}, newProofKey(t))
		}, required},
		{"another person's console session", "browser", session(max.ID, "console"), other},
		{"another person's self-service session", "browser", session(max.ID, "self-service"), other},
		{"an agent harness of another person", "browser", session(max.ID, "claude-code"), required},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := requestOf(t, app, tc.name)
			for _, route := range browserRoutes(t, app, base, rec) {
				dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: tc.platform}, time.Hour)
				tok := ""
				if tc.session != nil {
					tok = tc.session(t)
				}
				code, _, out := route.call(t, dev, withSession(tok))
				row, err := app.store.Approvers().GetDevice(ctx, dev.ID)
				if err != nil {
					t.Fatal(err)
				}
				switch tc.want {
				case passes:
					want := route.browser
					if tc.platform == "android" || tc.platform == "ios" {
						want = route.phone
					}
					if code != want || out["code"] == codeSessionRequired || out["code"] == codeSessionOtherUser {
						t.Errorf("%s = %d %v, want %d", route.name, code, out, want)
					}
					continue
				case required:
					requireSessionRefusal(t, route.name, code, out, http.StatusUnauthorized, "session_required", sessionRequiredSays)
				case other:
					requireSessionRefusal(t, route.name, code, out, http.StatusForbidden, "session_other_user", sessionOtherUserSays)
				}
				if row.LastSeenAt != nil || row.AppVersion != "" || row.AppBuild != 0 {
					t.Errorf("%s wrote the row of the refused device: %+v", route.name, row)
				}
				if got, err := app.approval.Get(ctx, rec.ID); err != nil || got.State != approval.StatePending {
					t.Errorf("the request after the refused %s = %q %v, want pending", route.name, got.State, err)
				}
			}
		})
	}

	// Last, because the block holds for every later call of max.
	t.Run("a blocked user", func(t *testing.T) {
		tok := signedInAs(t, app, max.ID)
		app.denylist.revokeUser(max.ID)
		for _, route := range browserRoutes(t, app, base, requestOf(t, app, "blocked")) {
			dev := putDevice(t, app, store.ApproverDevice{UserID: max.ID, Platform: "browser"}, time.Hour)
			if code, _, out := route.call(t, dev, withSession(tok)); code != http.StatusUnauthorized || out["code"] != codeUserInactive {
				t.Errorf("%s = %d %v, want 401 user_inactive", route.name, code, out)
			}
		}
	})
}

// TestBrowserSessionOfNonPerson pins that the session of an account that is
// no person opens nothing, as on the routes of requirePersonClient, when the
// account was a person at its sign-in.
func TestBrowserSessionOfNonPerson(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	tok := signedInAs(t, app, kim.ID)
	dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "browser"}, time.Hour)
	kim.UserType = store.UserTypeService
	if _, err := app.store.Users().Update(context.Background(), kim); err != nil {
		t.Fatal(err)
	}
	code, _, out := appCall(t, "GET", base+"/v1/approver/pending", dev.token, withSession(tok), nil)
	requireSessionRefusal(t, "pending", code, out, http.StatusUnauthorized, "session_required", sessionRequiredSays)
}

// TestRefusedBrowserDecisionSpendsNoChallenge pins that a decision refused
// for its session spends no challenge: the same signed body decides once the
// person is signed in.
func TestRefusedBrowserDecisionSpendsNoChallenge(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	max := mkHuman(t, app, "max")
	rec := seedApproval(t, app, "u-other", []string{"dev"})
	dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "browser"}, time.Hour)
	const ch = "kept-challenge"
	insertChallenge(t, app, dev.ID, rec.ID, ch)
	body := approveBody(t, dev.priv, rec.ID, ch)
	for _, step := range []struct {
		name, session string
		want          int
		state         approval.State
	}{
		{"signed out", "", http.StatusUnauthorized, approval.StatePending},
		{"another person", signedInAs(t, app, max.ID), http.StatusForbidden, approval.StatePending},
		{"the person", signedInAs(t, app, kim.ID), http.StatusOK, approval.StateApproved},
	} {
		if code, _, out := appCall(t, "POST", base+"/v1/approver/decide", dev.token, withSession(step.session), body); code != step.want {
			t.Fatalf("%s: decide = %d %v, want %d", step.name, code, out, step.want)
		}
		if got, err := app.approval.Get(context.Background(), rec.ID); err != nil || got.State != step.state {
			t.Fatalf("%s: the request reads %q %v, want %s", step.name, got.State, err, step.state)
		}
	}
}

// TestBrowserRoutesOpenWithoutSession pins the routes that show no request
// and answer none, which a browser reaches with its device alone: the push
// routes, the removal of itself and the two refresh routes.
func TestBrowserRoutesOpenWithoutSession(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	push := map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-route-one"}
	dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "browser"}, time.Hour)
	for _, step := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"PUT", "/v1/approver/push", push, http.StatusOK},
		{"DELETE", "/v1/approver/push", push, http.StatusOK},
		{"POST", "/v1/approver/refresh/challenge", map[string]any{"approver_device_id": dev.ID}, http.StatusOK},
	} {
		if code, _, out := appCall(t, step.method, base+step.path, dev.token, nil, step.body); code != step.want {
			t.Errorf("%s %s without a session = %d %v, want %d", step.method, step.path, code, out, step.want)
		}
	}
	renewed := mustRefresh(t, base, dev.ID, dev.priv)
	if code, _, out := appCall(t, "DELETE", base+"/v1/approver/enrollment", renewed, nil, nil); code != http.StatusNoContent {
		t.Errorf("DELETE /v1/approver/enrollment without a session = %d %v, want 204", code, out)
	}
}

// TestWaitingBrowserNeedsSession pins the order of the two refusals of a
// browser that waits to be allowed: without a session it reads
// session_required, and with one device_pending as before.
func TestWaitingBrowserNeedsSession(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "browser", State: store.ApproverPending}, time.Minute)
	code, _, out := appCall(t, "GET", base+"/v1/approver/pending", dev.token, nil, nil)
	requireSessionRefusal(t, "a waiting browser", code, out, http.StatusUnauthorized, "session_required", sessionRequiredSays)
	code, _, out = appCall(t, "GET", base+"/v1/approver/pending", dev.token, withSession(signedInAs(t, app, kim.ID)), nil)
	if code != http.StatusForbidden || out["code"] != codeDevicePending {
		t.Errorf("a waiting browser with a session = %d %v, want 403 device_pending", code, out)
	}
}

// TestBrowserSessionOutage pins that a store outage at the session's read is
// answered as the gate answers one, 503 service_unavailable with no record,
// so that the page keeps its session. An error with the store up refuses.
func TestBrowserSessionOutage(t *testing.T) {
	t.Parallel()
	app, base, fs := testAppFault(t)
	kim := seedIdentity(t, app)
	dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "browser"}, time.Hour)
	hdr := withSession(signedInAs(t, app, kim.ID))
	fs.arm("sessions", pgDown)
	code, h, out := appCall(t, "GET", base+"/v1/approver/pending", dev.token, hdr, nil)
	requireOutage(t, "the session read", code, h, out)
	if out["code"] != codeServiceUnavailable {
		t.Errorf("code = %v, want service_unavailable", out["code"])
	}
	if got := authnFailures(t, app, kim.ID, ""); len(got) != 0 {
		t.Errorf("the outage wrote %v, want no record", got)
	}
	fs.arm("sessions", errors.New("boom"))
	code, _, out = appCall(t, "GET", base+"/v1/approver/pending", dev.token, hdr, nil)
	fs.disarm()
	requireSessionRefusal(t, "an unreadable session", code, out, http.StatusUnauthorized, "session_required", sessionRequiredSays)
	if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", dev.token, hdr, nil); code != http.StatusOK {
		t.Errorf("after the outage = %d %v, want 200", code, out)
	}
}

// hourLater lets the marks of the records that stand for an hour run out.
func hourLater(app *App) {
	app.waitRefused.mu.Lock()
	defer app.waitRefused.mu.Unlock()
	for k, until := range app.waitRefused.until {
		app.waitRefused.until[k] = until.Add(-time.Hour)
	}
}

// TestBrowserSessionRefusalAuditOnce pins the straza.audit.authn login
// failure of the two refusals: one record per device and reason in an hour,
// with via approver-token, the user, the device, the reason and the
// sourceIp, and no session, harness or approvalId, and no second record of
// the session that was judged. Nothing but time lets the next refusal write
// again, whatever the device does in between. Each record reaches the chain
// once.
func TestBrowserSessionRefusalAuditOnce(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	max := mkHuman(t, app, "max")
	own, others := signedInAs(t, app, kim.ID), signedInAs(t, app, max.ID)
	endedID, ended := storedSession(t, app, kim.ID, "", "self-service")
	if err := app.store.Sessions().SetStatus(context.Background(), endedID, store.SessionRevoked); err != nil {
		t.Fatal(err)
	}
	// push, renew and hour stand among the sessions for what is no poll: a
	// push route the device registers, a renewal of its token, and an hour
	// that passes.
	const push, renew, hour = "push", "renew", "hour"
	total := map[string]int{}
	for _, tc := range []struct {
		name     string
		sessions []string // the session of each poll
		want     []string // the reasons of the records, oldest first
	}{
		{"three polls without a session", []string{"", "", ""}, []string{noSessionReason}},
		{"three polls with a revoked session", []string{ended, ended, ended}, []string{noSessionReason}},
		{"three polls with another person's session", []string{others, others, others}, []string{otherSessionReason}},
		{"without a session, then another person's", []string{"", "", others, others}, []string{noSessionReason, otherSessionReason}},
		{"a signed-in tab polls beside one that is not", []string{"", own, "", own, ""}, []string{noSessionReason}},
		{"a push route between the polls", []string{"", push, "", push, ""}, []string{noSessionReason}},
		{"a renewed token between the polls", []string{"", renew, "", renew, ""}, []string{noSessionReason}},
		{"the two reasons in turn", []string{"", others, "", others}, []string{noSessionReason, otherSessionReason}},
		{"an hour later", []string{"", own, hour, "", ""}, []string{noSessionReason, noSessionReason}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "browser"}, time.Hour)
			var got []map[string]any
			records := recordsDuring(t, app, func() {
				for _, tok := range tc.sessions {
					switch tok {
					case push:
						if code, _, out := appCall(t, "PUT", base+"/v1/approver/push", dev.token, nil,
							map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-route-one"}); code != http.StatusOK {
							t.Fatalf("PUT push = %d %v", code, out)
						}
					case renew:
						dev.token = mustRefresh(t, base, dev.ID, dev.priv)
					case hour:
						hourLater(app)
					default:
						appCall(t, "GET", base+"/v1/approver/pending", dev.token, withSession(tok), nil)
					}
				}
			})
			for _, d := range authnFailures(t, app, kim.ID, "") {
				if d["device"] == dev.ID {
					got = append(got, d)
				}
			}
			if len(records) != len(tc.want) || len(got) != len(tc.want) {
				t.Fatalf("the polls wrote %v, want the reasons %v", records, tc.want)
			}
			reasons := map[string]int{}
			for _, d := range got {
				reason, _ := d["reason"].(string)
				reasons[reason]++
				total[reason]++
				for k, want := range map[string]any{"action": "login", "outcome": "failure", "via": "approver-token", "user": "kim", "userId": kim.ID} {
					if d[k] != want {
						t.Errorf("record %s = %v, want %v (record %v)", k, d[k], want, d)
					}
				}
				if ip, _ := d["sourceIp"].(string); ip == "" {
					t.Errorf("the record carries no sourceIp: %v", d)
				}
				for _, k := range []string{"session", "harness", "approvalId"} {
					if _, has := d[k]; has {
						t.Errorf("the record carries %s, which this refusal does not name: %v", k, d)
					}
				}
			}
			for _, reason := range tc.want {
				reasons[reason]--
			}
			for reason, n := range reasons {
				if n != 0 {
					t.Errorf("reason %q is off by %d from %v", reason, n, tc.want)
				}
			}
		})
	}
	// The chain is written in order, so once the barrier record is on it
	// every record before it is too.
	const barrier = "barrier"
	app.emitAuthnLogin(httptest.NewRequest("GET", "/", nil), "failure", authnFields{Reason: barrier})
	waitAuthn(t, app, barrier, func(d map[string]any) bool { return d["reason"] == barrier })
	for reason, want := range total {
		if n := countAuthn(t, app, func(d map[string]any) bool { return d["reason"] == reason }); n != want {
			t.Errorf("the chain holds %d records with the reason %q, want %d", n, reason, want)
		}
	}
}

// TestBrowserSessionRefusalsAtOnceWriteOne pins that polls of one browser
// that are refused together write one record, and that they write none while
// the write fails, which leaves the next refusal to write it.
func TestBrowserSessionRefusalsAtOnceWriteOne(t *testing.T) {
	t.Parallel()
	app, base, fs := testAppFault(t)
	kim := seedIdentity(t, app)
	for _, failFirst := range []bool{false, true} {
		dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "browser"}, time.Hour)
		if failFirst {
			fs.arm("outbox:straza.audit.authn", errors.New("outbox insert failed"))
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { appCall(t, "GET", base+"/v1/approver/pending", dev.token, nil, nil) })
		}
		wg.Wait()
		if failFirst {
			fs.disarm()
			if got := refusalRecords(t, app, noSessionReason, dev.ID, kim.ID); got != 0 {
				t.Errorf("refusals whose writes failed wrote %d records, want 0", got)
			}
			for range 2 {
				appCall(t, "GET", base+"/v1/approver/pending", dev.token, nil, nil)
			}
		}
		if got := refusalRecords(t, app, noSessionReason, dev.ID, kim.ID); got != 1 {
			t.Errorf("records with failing writes %v = %d, want 1", failFirst, got)
		}
	}
}
