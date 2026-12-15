package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// decideRefusedData lists the straza.audit.approval records with the phase
// decide-refused, oldest first.
func decideRefusedData(t *testing.T, app *App) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, d := range outboxDataFor(t, app, "straza.audit.approval") {
		if d["phase"] == "decide-refused" {
			out = append(out, d)
		}
	}
	return out
}

// openRequest opens a pending request that requesterID raised under spec,
// as a confirm record when confirm is set, with a session and a call of its
// own named by argv.
func openRequest(t *testing.T, app *App, requesterID, argv string, spec policy.ApproveSpec, confirm bool) approval.Record {
	t.Helper()
	spec.TimeoutSeconds, spec.RetryTTLSeconds = 90, 60
	rec, err := app.approval.Request(context.Background(), approval.RequestInput{
		SessionID: "s-" + argv, UserID: requesterID, Username: "nova", RuleID: "r-1", SetName: "g",
		ArgvHash: "sha256:" + argv, Lane: "hook", Summary: "shell.exec: deploy-prod",
		Spec: spec, Confirm: confirm,
	})
	if err != nil {
		t.Fatalf("open request: %v", err)
	}
	return rec
}

// TestDecideRefusedOnTheRoutes pins the decide-refused record of spec/events
// revision 86 on the console's approve and deny routes and on the signed
// decision of a phone: each refusal by the rule of the decision answers 403
// and writes exactly one record that names the request, the
// person, the verdict, the lane and the reason, and no decider. The request
// stays pending.
func TestDecideRefusedOnTheRoutes(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app) // kim holds the role dev
	console, _ := checkinTokenAs(t, base, "console")
	priv, deviceID, phone := enrollApprover(t, app, kim.ID)

	cases := []struct {
		name      string
		requester string
		spec      policy.ApproveSpec
		confirm   bool
		lane      string
		verdict   string
		words     string // the 403's sentence, "" for the sentence of err
		err       error
		reason    string
	}{
		{"own request on the console", kim.ID, policy.ApproveSpec{Roles: []string{"dev"}}, false, "console", "approved", "", approval.ErrSelfApproval, "own request"},
		{"own request on a phone", kim.ID, policy.ApproveSpec{Roles: []string{"dev"}}, false, "phone", "denied", "", approval.ErrSelfApproval, "own request"},
		{"not an approver on the console", "u-other", policy.ApproveSpec{Roles: []string{"auditor"}}, false, "console", "denied", "", approval.ErrNotApprover, "not an approver for this rule"},
		{"not an approver on a phone", "u-other", policy.ApproveSpec{Roles: []string{"auditor"}}, false, "phone", "approved", "", approval.ErrNotApprover, "not an approver for this rule"},
		{"not the requester on the console", "u-other", policy.ApproveSpec{Roles: []string{"dev"}}, true, "console", "approved", "", approval.ErrNotRequester, "not the requester"},
		{"not the requester on a phone", "u-other", policy.ApproveSpec{Roles: []string{"dev"}}, true, "phone", "denied", "", approval.ErrNotRequester, "not the requester"},
		{"own decision without a signature on the console", kim.ID, policy.ApproveSpec{Roles: []string{"dev"}, SelfApproval: true}, false, "console", "denied", app.unsignedOwnDecisionMessage(), approval.ErrUnsignedOwnDecision, "own decision without a signature"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := openRequest(t, app, tc.requester, tc.name, tc.spec, tc.confirm)
			before := len(decideRefusedData(t, app))
			var out decideErrBody
			if tc.lane == "console" {
				route := map[string]string{"approved": "/approve", "denied": "/deny"}[tc.verdict]
				if code := adminReq(t, http.MethodPost, base+"/v1/admin/approvals/"+rec.ID+route, console, nil, &out); code != http.StatusForbidden {
					t.Fatalf("console %s = %d, want 403", tc.verdict, code)
				}
			} else {
				wire := map[string]string{"approved": "approve", "denied": "deny"}[tc.verdict]
				ch := "refused-challenge-" + string(rune('a'+i))
				insertChallenge(t, app, deviceID, rec.ID, ch)
				ts := time.Now().Unix()
				body := decideBodyFor(rec.ID, wire, ch, signApprover(t, priv, rec.ID, wire, ch, ts), ts)
				if code := adminReq(t, http.MethodPost, base+"/v1/approver/decide", phone, body, &out); code != http.StatusForbidden || out.Code != codeNotAuthorized {
					t.Fatalf("signed %s = %d %q, want 403 %s", tc.verdict, code, out.Code, codeNotAuthorized)
				}
			}
			words := tc.words
			if words == "" {
				words = tc.err.Error()
			}
			if out.Error != words {
				t.Errorf("403 reads %q, want %q", out.Error, words)
			}

			got := decideRefusedData(t, app)
			if len(got) != before+1 {
				t.Fatalf("%d decide-refused records, want exactly 1", len(got)-before)
			}
			want := map[string]any{
				"phase": "decide-refused", "approvalId": rec.ID, "session": "s-" + tc.name, "user": tc.requester, "rule": "r-1",
				"set": "g", "lane": "hook", "summary": "shell.exec: deploy-prod", "state": "pending",
				"channel": tc.lane, "triedBy": kim.ID, "verdict": tc.verdict, "reason": tc.reason,
			}
			last := got[len(got)-1]
			if len(last) != len(want) {
				t.Errorf("record %v, want exactly %v", last, want)
			}
			for k, v := range want {
				if last[k] != v {
					t.Errorf("record %s = %v, want %v", k, last[k], v)
				}
			}
			if cur, err := app.approval.Get(context.Background(), rec.ID); err != nil || cur.State != approval.StatePending {
				t.Errorf("the request reads %s (%v), want pending", cur.State, err)
			}
		})
	}
}

// TestDecideRefusedNotForANonPerson pins that a decider who is not a person
// writes no decide-refused record, and that the console's approve route and
// the signed decision keep writing their login failure record.
func TestDecideRefusedNotForANonPerson(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	hash, err := testPasswordHash("hunter2!")
	if err != nil {
		t.Fatal(err)
	}
	pia, err := app.store.Users().Create(ctx, store.User{Username: "pia", PasswordHash: hash, UserType: store.UserTypeHuman})
	if err != nil {
		t.Fatal(err)
	}
	grantAdmin(t, app, pia.ID)
	piaSession, _ := sessionAs(t, base, "pia", "console")
	priv, deviceID, phone := enrollApprover(t, app, pia.ID)
	pia.UserType = store.UserTypeAgent
	if _, err := app.store.Users().Update(ctx, pia); err != nil {
		t.Fatal(err)
	}
	app.resolver.Bump()
	dev := policy.ApproveSpec{Roles: []string{"dev"}}

	cases := []struct {
		name   string
		rec    approval.Record
		lane   string
		reason string // the login failure it writes, "" for none
	}{
		{"the console's approve route", openRequest(t, app, kim.ID, "console", dev, false), "console",
			"only a person can use the admin API or decide a request"},
		{"a signed decision on a request it may not decide", openRequest(t, app, kim.ID, "phone", dev, false), "phone",
			"only a person can decide a request"},
		{"a signed decision on its own request", openRequest(t, app, pia.ID, "own", dev, false), "phone", ""},
		{"a signed decision on a person's confirm record", openRequest(t, app, kim.ID, "confirm", dev, true), "phone", ""},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(authnFailures(t, app, pia.ID, ""))
			var code int
			if tc.lane == "console" {
				code = adminReq(t, http.MethodPost, base+"/v1/admin/approvals/"+tc.rec.ID+"/approve", piaSession, nil, nil)
			} else {
				ch := "non-person-challenge-" + string(rune('a'+i))
				insertChallenge(t, app, deviceID, tc.rec.ID, ch)
				ts := time.Now().Unix()
				code = adminReq(t, http.MethodPost, base+"/v1/approver/decide", phone,
					decideBodyFor(tc.rec.ID, "approve", ch, signApprover(t, priv, tc.rec.ID, "approve", ch, ts), ts), nil)
			}
			if code != http.StatusForbidden {
				t.Fatalf("decision = %d, want 403", code)
			}
			if got := decideRefusedData(t, app); len(got) != 0 {
				t.Errorf("a non-person wrote decide-refused records: %v", got)
			}
			got := authnFailures(t, app, pia.ID, "")[before:]
			switch {
			case tc.reason == "" && len(got) != 0:
				t.Errorf("login failures %v, want none", got)
			case tc.reason != "" && (len(got) != 1 || got[0]["reason"] != tc.reason):
				t.Errorf("login failures %v, want exactly one with the reason %q", got, tc.reason)
			}
			if cur, _ := app.approval.Get(ctx, tc.rec.ID); cur.State != approval.StatePending {
				t.Errorf("the request reads %s, want pending", cur.State)
			}
		})
	}
}

// TestCodingHarnessRefusalRecord pins the login failure of spec/events
// revision 86 on the six routes that only a person's own client may use: a
// session that a coding harness checked in is answered 403, and
// each refused request writes one straza.audit.authn login failure with the
// fields the spec names, approvalId on approve and deny. A console or a
// self-service session and an ID token write none.
func TestCodingHarnessRefusalRecord(t *testing.T) {
	t.Parallel()
	const reason = "a coding harness cannot decide a request"
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)

	cases := []struct {
		name    string
		harness string // "" signs in with an ID token
		refused bool
	}{
		{"claude-code", "claude-code", true},
		{"codex", "codex", true},
		{"console", "console", false},
		{"self-service", "self-service", false},
		{"an ID token", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bearer, session := "", ""
			if tc.harness == "" {
				bearer = loginDeviceFlow(t, base, "kim", "hunter2!")
			} else {
				bearer, session = checkinTokenAs(t, base, tc.harness)
			}
			rec := seedApproval(t, app, "u-other-"+tc.name, []string{"dev"})
			routes := []struct {
				method, path string
				body         any
				approvalID   string
			}{
				{http.MethodPost, "/v1/admin/approvals/" + rec.ID + "/approve", nil, rec.ID},
				{http.MethodPost, "/v1/admin/approvals/" + rec.ID + "/deny", nil, rec.ID},
				{http.MethodPost, "/v1/approvals/self/enroll-token", map[string]string{"channel": "browser"}, ""},
				{http.MethodGet, "/v1/self/devices", nil, ""},
				{http.MethodDelete, "/v1/self/devices/no-such-device", nil, ""},
				{http.MethodGet, "/v1/self/requests", nil, ""},
			}
			for _, rt := range routes {
				for try := range 2 {
					before := len(authnFailures(t, app, kim.ID, reason))
					code, _, out := callJSON(t, rt.method, base+rt.path, bearer, rt.body)
					got := authnFailures(t, app, kim.ID, reason)[before:]
					if !tc.refused {
						if code == http.StatusForbidden || len(got) != 0 {
							t.Errorf("%s %s = %d with records %v, want no refusal and no record", rt.method, rt.path, code, got)
						}
						continue
					}
					if msg, _ := out["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, tc.harness) {
						t.Errorf("%s %s = %d %v, want the 403 that names %s", rt.method, rt.path, code, out, tc.harness)
					}
					if len(got) != 1 {
						t.Fatalf("%s %s, try %d, wrote %d records, want exactly 1", rt.method, rt.path, try, len(got))
					}
					want := map[string]any{
						"action": "login", "outcome": "failure", "via": "session-token", "user": "kim", "userId": kim.ID,
						"session": session, "harness": tc.harness + "/2.1.0", "reason": reason, "sourceIp": "127.0.0.1",
						"userAgent": "Go-http-client/1.1",
					}
					if rt.approvalID != "" {
						want["approvalId"] = rt.approvalID
					}
					if len(got[0]) != len(want) {
						t.Errorf("%s %s record %v, want exactly %v", rt.method, rt.path, got[0], want)
					}
					for k, v := range want {
						if got[0][k] != v {
							t.Errorf("%s %s record %s = %v, want %v", rt.method, rt.path, k, got[0][k], v)
						}
					}
				}
			}
		})
	}
}

// TestCodingHarnessRecordApprovalIDForm pins that the login failure of a
// coding harness on approve and deny carries the path's id as approvalId
// only when it has the form of an approval id, which the refusal checks
// without looking the request up. Any other id is left out of the record,
// and the 403 and the rest of the record stay.
func TestCodingHarnessRecordApprovalIDForm(t *testing.T) {
	t.Parallel()
	const reason = "a coding harness cannot decide a request"
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	bearer, session := checkinTokenAs(t, base, "claude-code")
	rec := seedApproval(t, app, "u-other", []string{"dev"})

	cases := []struct {
		name, id, route string
		rides           bool
	}{
		{"the id of a request", rec.ID, "approve", true},
		{"a well-formed id of no request", "01a2e1bf-7777-7abc-9def-000000000044", "deny", true},
		{"a long id", strings.Repeat("A", 60000), "approve", false},
		{"an id with control bytes", rec.ID[:30] + "%0A%1B[31m", "deny", false},
		{"an id of the right length and the wrong form", strings.Repeat("a", 36), "approve", false},
		{"the id of a request in capitals", strings.ToUpper(rec.ID), "deny", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(authnFailures(t, app, kim.ID, reason))
			code, _, out := callJSON(t, http.MethodPost, base+"/v1/admin/approvals/"+tc.id+"/"+tc.route, bearer, nil)
			if msg, _ := out["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, "claude-code") {
				t.Errorf("%s = %d %v, want the 403 that names claude-code", tc.route, code, out)
			}
			got := authnFailures(t, app, kim.ID, reason)[before:]
			if len(got) != 1 {
				t.Fatalf("%d records, want exactly 1", len(got))
			}
			if got[0]["via"] != "session-token" || got[0]["session"] != session || got[0]["harness"] != "claude-code/2.1.0" {
				t.Errorf("record %v lost the fields of the session", got[0])
			}
			id, carried := got[0]["approvalId"]
			switch {
			case tc.rides && id != tc.id:
				t.Errorf("approvalId = %v, want %s", id, tc.id)
			case !tc.rides && carried:
				t.Errorf("the record carries the approvalId %.80q, want it left out", id)
			}
		})
	}
}
