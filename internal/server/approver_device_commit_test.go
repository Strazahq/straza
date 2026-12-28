package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// confirmLostSays is the reason of the approver.confirm-lost record.
const confirmLostSays = "the phone reports an app that cannot confirm a device"

// errConnLost is a write whose answer the connection lost.
var errConnLost = errors.New("unexpected EOF")

// ConsumeEnrollToken calls the hook the test set as onSpend once the code
// is spent.
func (a faultApprovers) ConsumeEnrollToken(ctx context.Context, hash string, at time.Time) (store.ApproverEnrollToken, error) {
	tok, err := a.ApproverRepo.ConsumeEnrollToken(ctx, hash, at)
	a.f.call(&a.f.onSpend)
	return tok, err
}

// hook sets the hook at to call, which nil clears.
func (f *faultStore) hook(at *func(), call func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*at = call
}

// call runs the hook at, if a test set one.
func (f *faultStore) call(at *func()) {
	f.mu.Lock()
	hook := *at
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// SetDeviceState fails while "approvers.state" is armed, before it runs.
// While "approvers.state.lost" is armed it commits and then answers the
// armed error. The hook onState runs first.
func (a faultApprovers) SetDeviceState(ctx context.Context, id, from, to string, events ...store.OutboxEvent) (bool, error) {
	a.f.call(&a.f.onState)
	if err := a.f.fault("approvers.state"); err != nil {
		return false, err
	}
	won, err := a.ApproverRepo.SetDeviceState(ctx, id, from, to, events...)
	if lost := a.f.fault("approvers.state.lost"); err == nil && lost != nil {
		return false, lost
	}
	return won, err
}

// serveCall runs one request with ctx in this process, so that a test ends
// the request's context at an exact step.
func serveCall(ctx context.Context, app *App, method, path, bearer string, body any) (int, map[string]any) {
	raw := mustJSON(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw)).WithContext(ctx)
	for k, v := range app39 {
		req.Header.Set(k, v)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	app.http.Handler.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// TestEnrollStandsWithItsRecord pins that a new device never stands without
// its approver.enroll record: not when the client leaves once its code is
// spent, not when the store loses the answer of the insert or cannot be
// read after it, and a device that was not stored writes none.
func TestEnrollStandsWithItsRecord(t *testing.T) {
	t.Parallel()
	app, _, faults := testAppFault(t)
	for _, tc := range []struct {
		name    string
		faults  []string
		leaves  bool
		status  int
		devices int
	}{
		{name: "the client leaves once the code is spent", leaves: true, status: http.StatusCreated, devices: 1},
		{name: "the insert lands and its answer is lost", faults: []string{"approvers.insert.lost"}, status: http.StatusCreated, devices: 1},
		{name: "both at once", faults: []string{"approvers.insert.lost"}, leaves: true, status: http.StatusCreated, devices: 1},
		{name: "the insert fails", faults: []string{"approvers.insert"}, status: http.StatusServiceUnavailable},
		{name: "the insert lands and the row cannot be read", faults: []string{"approvers.insert.lost", "approvers"},
			status: http.StatusServiceUnavailable, devices: 1},
	} {
		lin := mkHuman(t, app, "lin-"+strings.ReplaceAll(tc.name, " ", "-"))
		phone39(t, app, lin, "phone")
		grant, err := app.approval.MintEnrollToken(context.Background(), lin.ID, "mobile")
		if err != nil {
			t.Fatal(err)
		}
		_, spki := genApproverKey(t)
		ctx, cancel := context.WithCancel(context.Background())
		if tc.leaves {
			faults.hook(&faults.onSpend, cancel)
		}
		for _, f := range tc.faults {
			faults.arm(f, pgDown)
		}
		var status int
		var out map[string]any
		records := recordsDuring(t, app, func() {
			status, out = serveCall(ctx, app, "POST", "/v1/approver/enroll", "", map[string]any{
				"enroll_token": grant.Token, "device": map[string]any{"name": "Pixel 8", "platform": "android", "public_key": spki},
			})
		})
		cancel()
		faults.hook(&faults.onSpend, nil)
		faults.disarm()
		if status != tc.status {
			t.Errorf("%s: enroll = %d %v, want %d", tc.name, status, out, tc.status)
		}
		devs, err := app.store.Approvers().ListWaitingDevices(context.Background(), lin.ID)
		if err != nil || len(devs) != tc.devices {
			t.Fatalf("%s: %d new devices stand, %v; want %d", tc.name, len(devs), err, tc.devices)
		}
		if tc.devices == 0 {
			wantRecords(t, tc.name, records)
		} else {
			id := devs[0].ID
			want := []string{
				adminRecord(map[string]any{"action": "approver.enroll", "actor": lin.Username, "actorId": lin.ID, "actorVia": "enroll-token",
					"target": id, "device": id, "user": lin.ID, "username": lin.Username, "platform": "android", "name": "Pixel 8",
					"state": "pending", "reason": "the person has a phone that can confirm it"}),
			}
			if status != http.StatusCreated {
				wantRecords(t, tc.name, records, want...)
				continue
			}
			wantRecords(t, tc.name, records, append(want,
				identityRecord(map[string]any{"action": "approver-enroll", "user": lin.ID, "device": id, "state": "pending"}))...)
			if devs[0].TokenID == "" {
				t.Errorf("%s: the row names no token, so it accepts any token of the device", tc.name)
			}
			if out["approver_device_id"] != id || out["device_token"] == nil {
				t.Errorf("%s: the answer = %v, want the device and its token", tc.name, out)
			}
		}
	}
}

// TestDeviceVerdictStandsWithItsRecord pins one approver.allow record and
// one event for one change, whatever the store and the client do: with the
// answer lost, with the client gone, and for the phone's retry.
func TestDeviceVerdictStandsWithItsRecord(t *testing.T) {
	t.Parallel()
	app, base, faults := testAppFault(t)
	lin := mkHuman(t, app, "lin")
	phone := phone39(t, app, lin, "Pixel 7")
	for _, tc := range []struct {
		name, verdict, fault string
		leaves               bool
		status               int
		state                string // of the device after the call
		retry                int
	}{
		{"an allow whose answer was lost", "allow", "approvers.state.lost", false, http.StatusOK, "allowed", http.StatusConflict},
		{"a deny whose answer was lost", "deny", "approvers.state.lost", false, http.StatusOK, "ended", http.StatusNotFound},
		{"an allow whose write failed", "allow", "approvers.state", false, http.StatusServiceUnavailable, "pending", http.StatusOK},
		{"an allow by a phone that left", "allow", "", true, http.StatusOK, "allowed", http.StatusConflict},
	} {
		dev := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "android", State: store.ApproverPending}, time.Minute)
		path := "/v1/approver/device-requests/" + dev.ID
		body := verdictBody(t, phone, dev, tc.verdict)
		event := map[string]any{"action": "approver-device-allowed", "device": dev.ID, "user": lin.ID}
		reason := "allowed on the person's phone"
		if tc.verdict == "deny" {
			event = map[string]any{"action": "approver-device-revoked", "device": dev.ID, "user": lin.ID, "via": "denied"}
			reason = "denied on the person's phone"
		}
		records := recordsDuring(t, app, func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.leaves {
				faults.hook(&faults.onState, cancel)
			}
			if tc.fault != "" {
				faults.arm(tc.fault, pgDown)
			}
			status, out := serveCall(ctx, app, "POST", path, phone.token, body)
			faults.disarm()
			faults.hook(&faults.onState, nil)
			if status != tc.status || (status == http.StatusOK && out["state"] != tc.state) {
				t.Errorf("%s = %d %v, want %d and the state %s", tc.name, status, out, tc.status, tc.state)
			}
			if got := deviceState(t, app, dev.ID); got != tc.state {
				t.Errorf("%s: the device reads %q, want %q", tc.name, got, tc.state)
			}
			if code, _, out := appCall(t, "POST", base+path, phone.token, app39, body); code != tc.retry {
				t.Errorf("%s: the retry = %d %v, want %d", tc.name, code, out, tc.retry)
			}
		})
		wantRecords(t, tc.name, records, identityRecord(event), adminRecord(map[string]any{
			"action": "approver.allow", "actor": "lin", "actorId": lin.ID, "actorVia": "approver-token",
			"target": dev.ID, "device": dev.ID, "user": lin.ID, "username": "lin", "platform": "android", "name": dev.Name,
			"by": phone.ID, "byName": "Pixel 7", "fingerprint": "sha256:" + spkiFingerprint(t, dev.PublicKey),
			"decision": tc.verdict, "reason": reason,
		}))
	}
}

// TestRetireStandsWithItsRecord pins the cancel of a device that waits, by
// itself and on the page: one record and one event for one change with the
// answer lost or the client gone, and none, with a sentence that is true of a device that
// waits, when the write failed.
func TestRetireStandsWithItsRecord(t *testing.T) {
	t.Parallel()
	app, _, faults := testAppFault(t)
	lin := mkHuman(t, app, "lin")
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	const (
		stillWaits    = "Straza could not remove the device, so it still waits to be allowed. Try again. If it keeps failing, ask your Straza administrator to remove it in the console."
		stillApproves = "Straza could not remove the device, so it can still approve requests. Try again. If it keeps failing, ask your Straza administrator to remove it in the console."
	)
	for _, tc := range []struct {
		name, state, fault string
		self               bool // the device itself, with its token
		leaves             bool // the client is gone before the write
		status             int
		says, reads        string
		reason             string
	}{
		{"its own cancel, with the answer lost", "pending", "approvers.state.lost", true, false, http.StatusNoContent, "", "ended", "the waiting device was cancelled before it was allowed"},
		{"the page's cancel, with the answer lost", "pending", "approvers.state.lost", false, false, http.StatusNoContent, "", "ended", "the waiting device was cancelled before it was allowed"},
		{"its own cancel, with the write failed", "pending", "approvers.state", true, false, http.StatusInternalServerError, "could not retire enrollment", "pending", ""},
		{"the page's cancel, with the write failed", "pending", "approvers.state", false, false, http.StatusInternalServerError, stillWaits, "pending", ""},
		{"the page's removal of an allowed browser, with the delete failed", "allowed", "approvers.delete", false, false, http.StatusInternalServerError, stillApproves, "allowed", ""},
		{"its own cancel, by a client that left", "pending", "", true, true, http.StatusNoContent, "", "ended", "the waiting device was cancelled before it was allowed"},
		{"the page's removal of an allowed browser, by a client that left", "allowed", "", false, true, http.StatusNoContent, "", "gone", "removed by the person"},
	} {
		dev := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: tc.state}, time.Minute)
		path, bearer, via := "/v1/self/devices/"+dev.ID, session, "session"
		if tc.self {
			path, bearer, via = "/v1/approver/enrollment", dev.token, "approver-token"
		}
		var want []string
		if tc.reason != "" {
			ended := "cancelled"
			if tc.state == "allowed" {
				ended = "self"
			}
			want = []string{
				identityRecord(map[string]any{"action": "approver-device-revoked", "device": dev.ID, "user": lin.ID, "via": ended}),
				adminRecord(map[string]any{"action": "approver.revoke", "actor": "lin", "actorId": lin.ID, "actorVia": via,
					"target": dev.ID, "device": dev.ID, "user": lin.ID, "username": "lin", "reason": tc.reason}),
			}
		}
		wantRecords(t, tc.name, recordsDuring(t, app, func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.leaves {
				faults.hook(&faults.onState, cancel)
			}
			faults.arm(tc.fault, errConnLost)
			code, out := serveCall(ctx, app, "DELETE", path, bearer, nil)
			faults.disarm()
			faults.hook(&faults.onState, nil)
			said, _ := out["error"].(string)
			if code != tc.status || said != tc.says {
				t.Errorf("%s = %d %v, want %d %q", tc.name, code, out, tc.status, tc.says)
			}
		}), want...)
		if got := deviceState(t, app, dev.ID); got != tc.reads {
			t.Errorf("%s: the device reads %q, want %q", tc.name, got, tc.reads)
		}
	}
}

// TestConfirmLostRecord pins the record of a phone whose reported build
// falls below the one that can confirm a device: one for each fall, on any
// approver route, and none for any other report. The person's next device
// then pairs at once, so that somebody who went back to an older app is not
// locked out.
func TestConfirmLostRecord(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	report := func(build string) map[string]string {
		return map[string]string{"X-Straza-App-Version": "0.1." + build, "X-Straza-App-Build": build}
	}
	push := map[string]any{"kind": "fcm", "token_or_endpoint": "none"}
	session := signedInAs(t, app, lin.ID) // which the browser needs, or its build would never be read
	for _, tc := range []struct {
		name         string
		dev          store.ApproverDevice
		method, path string
		body         any
		builds       []string
		falls        [][2]int
	}{
		{"39 to 38", store.ApproverDevice{Platform: "ios", AppBuild: 39}, "GET", "/v1/approver/pending", nil, []string{"38"}, [][2]int{{39, 38}}},
		{"41 to 30 on the push route", store.ApproverDevice{Platform: "android", AppBuild: 41}, "DELETE", "/v1/approver/push", push, []string{"30"}, [][2]int{{41, 30}}},
		{"a build the queue refuses", store.ApproverDevice{Platform: "ios", AppBuild: 39}, "GET", "/v1/approver/history", nil, []string{"12"}, [][2]int{{39, 12}}},
		{"twenty reports of one fall", store.ApproverDevice{Platform: "ios", AppBuild: 39}, "GET", "/v1/approver/pending", nil,
			slices.Repeat([]string{"38"}, 20), [][2]int{{39, 38}}},
		{"it falls further", store.ApproverDevice{Platform: "ios", AppBuild: 39}, "GET", "/v1/approver/pending", nil, []string{"38", "37", "36"}, [][2]int{{39, 38}}},
		{"it falls, rises and falls again", store.ApproverDevice{Platform: "ios", AppBuild: 39}, "GET", "/v1/approver/pending", nil,
			[]string{"38", "40", "35"}, [][2]int{{39, 38}, {40, 35}}},
		{"it stays at 39 or later", store.ApproverDevice{Platform: "ios", AppBuild: 41}, "GET", "/v1/approver/pending", nil, []string{"40", "39", "42"}, nil},
		{"it was below 39 before", store.ApproverDevice{Platform: "ios", AppBuild: 38}, "GET", "/v1/approver/pending", nil, []string{"37", "30"}, nil},
		{"it reported no build before", store.ApproverDevice{Platform: "ios"}, "GET", "/v1/approver/pending", nil, []string{"30"}, nil},
		{"it reports no valid build", store.ApproverDevice{Platform: "ios", AppBuild: 39}, "GET", "/v1/approver/push", nil, []string{"38x", "0", ""}, nil},
		{"a browser", store.ApproverDevice{Platform: "browser", AppBuild: 39}, "GET", "/v1/approver/pending", nil, []string{"12"}, nil},
		{"a phone that waits", store.ApproverDevice{Platform: "ios", AppBuild: 39, State: store.ApproverPending}, "GET", "/v1/approver/pending", nil, []string{"30"}, nil},
	} {
		tc.dev.UserID, tc.dev.Name = lin.ID, tc.name
		dev := putDevice(t, app, tc.dev, time.Hour)
		var want []string
		for _, f := range tc.falls {
			want = append(want, adminRecord(map[string]any{"action": "approver.confirm-lost", "actor": "lin", "actorId": lin.ID, "actorVia": "approver-token",
				"target": dev.ID, "device": dev.ID, "user": lin.ID, "username": "lin", "platform": tc.dev.Platform, "name": tc.name,
				"previousAppBuild": f[0], "appBuild": f[1], "reason": confirmLostSays}))
		}
		got := recordsDuring(t, app, func() {
			for _, b := range tc.builds {
				hdr := report(b)
				hdr["Straza-Session"] = session
				appCall(t, tc.method, base+tc.path, dev.token, hdr, tc.body)
			}
		})
		wantRecords(t, tc.name, slices.DeleteFunc(got, func(rec string) bool { return strings.HasPrefix(rec, "straza.audit.authn ") }), want...)
	}

	max := mkHuman(t, app, "max")
	phone := phone39(t, app, max, "phone")
	appCall(t, "GET", base+"/v1/approver/pending", phone.token, report("38"), nil)
	if code, out, _ := postEnroll(t, app, base, max.ID, "android", app39); code != http.StatusCreated || out["state"] != "allowed" {
		t.Errorf("the next device after the fall = %d %v, want it allowed", code, out)
	}
}

// TestConfirmLostOnce pins that of calls that report a fall at the same
// instant one lowers the build and one record stands, and that a fall whose
// record the outbox refuses does not lower the build.
func TestConfirmLostOnce(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	phone := phone39(t, app, lin, "phone")
	records := recordsDuring(t, app, func() {
		var wg sync.WaitGroup
		for i := range 24 {
			hdr := map[string]string{"X-Straza-App-Version": "0.1.0", "X-Straza-App-Build": fmt.Sprint(30 + i%9)}
			wg.Go(func() { appCall(t, "GET", base+"/v1/approver/pending", phone.token, hdr, nil) })
		}
		wg.Wait()
	})
	if len(records) != 1 || !strings.Contains(records[0], `"previousAppBuild":39`) {
		t.Errorf("24 calls at once wrote %v, want one record of the fall from 39", records)
	}

	// A request whose gate read the row before another one changed it.
	stale := phone39(t, app, lin, "crossed")
	row, err := app.store.Approvers().GetDevice(context.Background(), stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	records = recordsDuring(t, app, func() {
		app.recordDeviceApp(context.Background(), row, "lin", "0.1.38", 38)
		app.recordDeviceApp(context.Background(), row, "lin", "0.1.37", 37)
	})
	if now, err := app.store.Approvers().GetDevice(context.Background(), stale.ID); err != nil || now.AppBuild != 38 || len(records) != 1 {
		t.Errorf("two crossed reports leave the build %d, %v and %d records, want 38 and one", now.AppBuild, err, len(records))
	}
}

// TestPhoneRemovalRefusedOnce pins one approver.revoke.refused record for a
// phone while its mark lives, however often the page asks, and one of its
// own for another phone.
func TestPhoneRemovalRefusedOnce(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	first := phone39(t, app, lin, "Pixel 7")
	second := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Name: "Pixel 8", Platform: "android", State: store.ApproverPending}, time.Minute)
	refusal := func(dev newDevice) string {
		return adminRecord(map[string]any{"action": "approver.revoke.refused", "actor": "lin", "actorId": lin.ID, "actorVia": "session",
			"target": dev.ID, "device": dev.ID, "user": lin.ID, "username": "lin", "via": "self", "reason": "a phone is removed only on the phone or by an admin"})
	}
	loop := func(dev newDevice, says string) func() {
		return func() {
			for range 20 {
				code, _, out := appCall(t, "DELETE", base+"/v1/self/devices/"+dev.ID, session, nil, nil)
				if code != http.StatusForbidden || out["code"] != "remove_on_phone" || out["error"] != says {
					t.Fatalf("the removal of %s = %d %v, want 403 %q", dev.Name, code, out, says)
				}
			}
		}
	}
	wantRecords(t, "twenty removals of one phone", recordsDuring(t, app, loop(first, fmt.Sprintf(removeOnPhoneSays, "Pixel 7"))), refusal(first))
	wantRecords(t, "twenty of another, which waits", recordsDuring(t, app, loop(second, fmt.Sprintf(removeWaitingSays, "Pixel 8"))), refusal(second))

	// The mark of the first ran out.
	app.waitRefused.mu.Lock()
	for k := range app.waitRefused.until {
		app.waitRefused.until[k] = time.Now().Add(-time.Second)
	}
	app.waitRefused.mu.Unlock()
	wantRecords(t, "after its mark ran out", recordsDuring(t, app, loop(first, fmt.Sprintf(removeOnPhoneSays, "Pixel 7"))), refusal(first))
}

// TestWaitingRefusalOncePerDevice pins one device_pending record for a
// device that waits, however often it renews its token, and one of its own
// for another device.
func TestWaitingRefusalOncePerDevice(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	records := recordsDuring(t, app, func() {
		for range 2 {
			waits := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "android", State: store.ApproverPending}, time.Minute)
			token := waits.token
			for round := range 8 {
				if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", token, app39, nil); code != http.StatusForbidden || out["code"] != "device_pending" {
					t.Fatalf("poll %d = %d %v, want 403 device_pending", round, code, out)
				}
				_, _, ch := appCall(t, "POST", base+"/v1/approver/refresh/challenge", "", nil, map[string]any{"approver_device_id": waits.ID})
				challenge, _ := ch["challenge"].(string)
				_, _, out := appCall(t, "POST", base+"/v1/approver/refresh", "", nil, map[string]any{"approver_device_id": waits.ID,
					"challenge": challenge, "signature": signApproverRefresh(t, waits.priv, waits.ID, challenge)})
				if token, _ = out["device_token"].(string); token == "" {
					t.Fatalf("renewal %d = %v, want a token", round, out)
				}
			}
		}
	})
	if len(records) != 2 || !strings.HasPrefix(records[0], "straza.audit.authn ") || !strings.HasPrefix(records[1], "straza.audit.authn ") {
		t.Errorf("two waiting devices that renew wrote %d records %v, want one login failure each", len(records), records)
	}
}
