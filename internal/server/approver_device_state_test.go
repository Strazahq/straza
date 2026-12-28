package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// The answers and records of a new approver device, word for word, so that
// a reword fails here. A %s is a time in UTC.
const (
	pendingSays = "This device cannot approve yet, because it waits to be allowed. " +
		"Allow it in the Straza app on your phone before %s, or pair it again after that."
	enrollWaitingSays = "This device was not paired, because another device already waits to be allowed. " +
		"If that device is not in your hand, deny it in the Straza app on your phone. You can pair this device with a new code after %s."
	enrollEndedSays = "This device was not paired, because the device that was denied or cancelled still holds the one place for a new device. " +
		"You can pair this device with a new code after %s."
	mintWaitingSays = "Straza did not make a code, because another device already waits to be allowed. " +
		"If that device is not in your hand, deny it in the Straza app on your phone. You can make a new code after %s."
	mintEndedSays = "Straza did not make a code, because the device that was denied or cancelled still holds the one place for a new device. " +
		"You can make a new code after %s."
	browserSays = "A browser cannot allow a new device, because it does not ask for your fingerprint, face or screen lock. " +
		"Allow the device in the Straza app on your phone."
	nobodyWaitsSays = "This device no longer waits, so this answer changed nothing. " +
		"It was denied, cancelled or removed, or its 15 minutes ran out. To pair it, make a new code once its 15 minutes are over."
	badVerdictSays    = "Straza did not allow or deny the device, because the request said neither. Update the Straza app and try again."
	removeOnPhoneSays = "Straza did not remove %s, because a phone is removed in the Straza app on that phone. " +
		"If you lost the phone, ask your admin to remove it."
	removeWaitingSays = "Straza did not remove %s, because it waits to be allowed. " +
		"If it is not in your hand, deny it in the Straza app on the phone that you already have."
	placeHeld      = "another device waits to be allowed"
	placeHeldEnded = "a device that was denied or cancelled holds the waiting place"
)

// app39 are the headers of the first app that can confirm a device.
var app39 = map[string]string{"X-Straza-App-Version": "0.1.31", "X-Straza-App-Build": "39"}

// newDevice is one approver device of a test with its token and key.
type newDevice struct {
	store.ApproverDevice
	token string
	priv  *ecdsa.PrivateKey
}

// putDevice stores a device with a key and a token of its own, enrolled age
// ago.
func putDevice(t *testing.T, app *App, d store.ApproverDevice, age time.Duration) newDevice {
	t.Helper()
	priv, spki := genApproverKey(t)
	d.PublicKey, d.CreatedAt = spki, time.Now().Add(-age)
	if d.Name == "" {
		d.Name = "new-" + d.Platform
	}
	d, err := app.store.Approvers().InsertDevice(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := app.tokens.MintApproverToken(d.UserID, d.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return newDevice{d, tok, priv}
}

// phone39 stores an allowed phone of user that can confirm a device: it has
// the app for it and called strazad after its enrollment.
func phone39(t *testing.T, app *App, user store.User, name string) newDevice {
	t.Helper()
	return putDevice(t, app, store.ApproverDevice{UserID: user.ID, Name: name, Platform: "ios", AppVersion: "0.1.31", AppBuild: 39, LastSeenAt: anHourAgo()}, 24*time.Hour)
}

// anHourAgo is the last call of a phone in use.
func anHourAgo() *time.Time {
	at := time.Now().Add(-time.Hour)
	return &at
}

// deviceState is the state of a device's row, and "gone" for no row.
func deviceState(t *testing.T, app *App, id string) string {
	t.Helper()
	d, err := app.store.Approvers().GetDevice(context.Background(), id)
	if errors.Is(err, store.ErrNotFound) {
		return "gone"
	}
	if err != nil {
		t.Fatal(err)
	}
	return d.State
}

// spkiFingerprint is the hex SHA-256 of a base64 public key's bytes.
func spkiFingerprint(t *testing.T, spki string) string {
	t.Helper()
	der, err := base64.StdEncoding.DecodeString(spki)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// verdictBody is the phone's signed answer to dev, over the message of the
// contract written out here.
func verdictBody(t *testing.T, phone, dev newDevice, verdict string) map[string]any {
	t.Helper()
	ts := time.Now().Unix()
	msg := fmt.Sprintf("straza-approver-allow-v1\n%s\n%s\n%s\n%d", verdict, dev.ID, spkiFingerprint(t, dev.PublicKey), ts)
	return map[string]any{"verdict": verdict, "ts": ts, "signature": signText(t, phone.priv, msg)}
}

// signText signs the SHA-256 of msg with priv, in base64, as the app does.
func signText(t *testing.T, priv *ecdsa.PrivateKey, msg string) string {
	t.Helper()
	d := sha256.Sum256([]byte(msg))
	sig, err := ecdsa.SignASN1(rand.Reader, priv, d[:])
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

// answerDevice posts the phone's signed verdict on dev.
func answerDevice(t *testing.T, base string, phone, dev newDevice, verdict string) (int, map[string]any) {
	t.Helper()
	code, _, out := appCall(t, "POST", base+"/v1/approver/device-requests/"+dev.ID, phone.token, app39, verdictBody(t, phone, dev, verdict))
	return code, out
}

// endMintCooldown lets userID mint again at once.
func endMintCooldown(app *App, userID string) {
	app.selfEnrollMu.Lock()
	defer app.selfEnrollMu.Unlock()
	delete(app.selfEnrollLast, userID)
}

// wantRecords fails unless got holds exactly want, as recordsDuring writes
// them.
func wantRecords(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s wrote\n got %s\nwant %s", what, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
}

func adminRecord(data map[string]any) string {
	return "straza.audit.admin " + string(mustJSON(data))
}

func identityRecord(data map[string]any) string {
	return "straza.identity.updated " + string(mustJSON(data))
}

// TestWaitingDeviceRoutes is the table of every approver route for a device
// that waits, for one that waited out its 15 minutes before the sweep ran
// and for an ended one. A waiting device never reads 401, which would make
// its app delete the key, and no route but its push routes and its own
// removal serves it. A waiting device's call marks it as seen, because its
// app holds the pairing, and writes nothing else to its row.
func TestWaitingDeviceRoutes(t *testing.T) {
	t.Parallel()
	push := map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-route"}
	routes := []struct {
		method, path string
		body         any
		waiting      int // what a waiting device reads
	}{
		{"GET", "/v1/approver/pending", nil, http.StatusForbidden},
		{"GET", "/v1/approver/pending?scope=mine", nil, http.StatusForbidden},
		{"POST", "/v1/approver/decide", map[string]any{"request_id": "x", "verdict": "approve"}, http.StatusForbidden},
		{"GET", "/v1/approver/history", nil, http.StatusForbidden},
		{"GET", "/v1/approver/device-requests", nil, http.StatusForbidden},
		{"POST", "/v1/approver/device-requests/{own}", map[string]any{"verdict": "allow"}, http.StatusForbidden},
		{"PUT", "/v1/approver/push", push, http.StatusOK},
		{"DELETE", "/v1/approver/push", push, http.StatusOK},
		{"DELETE", "/v1/approver/enrollment", nil, http.StatusNoContent},
	}
	app, base := testApp(t)
	covered := map[string]bool{}
	for _, rt := range routes {
		covered[rt.method+" "+strings.ReplaceAll(strings.Split(rt.path, "?")[0], "{own}", "{id}")] = true
	}
	for _, rt := range app.routeTable() {
		open := rt.pattern == "/v1/approver/enroll" || strings.HasPrefix(rt.pattern, "/v1/approver/refresh")
		if strings.HasPrefix(rt.pattern, "/v1/approver/") && !open && !covered[rt.method+" "+rt.pattern] {
			t.Errorf("%s %s takes an approver token and has no row here", rt.method, rt.pattern)
		}
	}
	for _, platform := range []string{"android", "browser"} {
		for _, rt := range routes {
			for _, st := range []struct {
				name, state string
				age         time.Duration
				want        int
			}{
				{"waiting", store.ApproverPending, time.Minute, rt.waiting},
				{"past its 15 minutes", store.ApproverPending, 15 * time.Minute, http.StatusUnauthorized},
				{"ended", store.ApproverEnded, time.Minute, http.StatusUnauthorized},
			} {
				t.Run(platform+" "+st.name+" "+rt.method+" "+rt.path, func(t *testing.T) {
					u := mkHuman(t, app, strings.NewReplacer("/", "-", " ", "-", "?", "-", "=", "-").Replace(t.Name()))
					dev := putDevice(t, app, store.ApproverDevice{UserID: u.ID, Platform: platform, State: st.state}, st.age)
					// Build 1 is under the minimum of 29. The state is judged
					// first, so a waiting device never reads 426 here. The
					// browser comes with its person signed in.
					hdr := map[string]string{"X-Straza-App-Version": "0.0.1", "X-Straza-App-Build": "1"}
					if platform == "browser" {
						hdr["Straza-Session"] = signedInAs(t, app, u.ID)
					}
					code, _, out := appCall(t, rt.method, base+strings.ReplaceAll(rt.path, "{own}", dev.ID), dev.token, hdr, rt.body)
					if code != st.want {
						t.Fatalf("= %d %v, want %d", code, out, st.want)
					}
					switch code {
					case http.StatusForbidden:
						until := dev.CreatedAt.Add(15 * time.Minute).UTC().Truncate(time.Second)
						if out["code"] != "device_pending" || out["pending_until"] != until.Format(time.RFC3339) ||
							out["error"] != fmt.Sprintf(pendingSays, until.Format("2006-01-02 15:04:05 UTC")) || len(out) != 3 {
							t.Errorf("answer = %v, want the sentence, the code and the time %s", out, until)
						}
					case http.StatusUnauthorized:
						if out["code"] != codeDeviceRevoked {
							t.Errorf("answer = %v, want the code %s", out, codeDeviceRevoked)
						}
					}
					if rt.path == "/v1/approver/enrollment" {
						return
					}
					row, err := app.store.Approvers().GetDevice(context.Background(), dev.ID)
					if err != nil || row.State != st.state || row.AppVersion != "" || row.AppBuild != 0 || (row.LastSeenAt != nil) != (st.name == "waiting") {
						t.Errorf("the row after the call = %+v, %v; want it untouched, and seen only while it waits", row, err)
					}
				})
			}
		}
	}
}

// TestWaitingRefusalRecordOnce pins the straza.audit.authn login failure of
// a waiting device: one for the twenty polls of one token, also when the
// device registers a push route between them, and none for a device that
// stopped waiting.
func TestWaitingRefusalRecordOnce(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	dev := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "android", State: store.ApproverPending}, time.Minute)
	for i := range 20 {
		if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", dev.token, app39, nil); code != http.StatusForbidden {
			t.Fatalf("poll %d = %d %v", i, code, out)
		}
		if code, _, out := appCall(t, "PUT", base+"/v1/approver/push", dev.token, app39,
			map[string]any{"kind": "fcm", "token_or_endpoint": "fcm-lin"}); code != http.StatusOK {
			t.Fatalf("push %d = %d %v", i, code, out)
		}
	}
	if won, err := app.store.Approvers().SetDeviceState(context.Background(), dev.ID, "pending", "ended"); err != nil || !won {
		t.Fatal(won, err)
	}
	if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", dev.token, app39, nil); code != http.StatusUnauthorized {
		t.Fatalf("an ended device's poll = %d %v", code, out)
	}
	got := outboxDataFor(t, app, "straza.audit.authn")
	want := map[string]any{"action": "login", "outcome": "failure", "via": "approver-token", "user": "lin", "userId": lin.ID,
		"device": dev.ID, "reason": "the approver device waits to be allowed"}
	if len(got) != 1 {
		t.Fatalf("authn records = %d %v, want one", len(got), got)
	}
	for k, v := range want {
		if got[0][k] != v {
			t.Errorf("record %s = %v, want %v", k, got[0][k], v)
		}
	}
}

// TestApproverEnrollAnswerState pins the answer, the record and the event of
// an enrollment: 201 with a token in both states, the state on each, and the
// end of the wait for a waiting device alone.
func TestApproverEnrollAnswerState(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	enroll := func(platform, state, reason string) map[string]any {
		t.Helper()
		var code int
		var out map[string]any
		records := recordsDuring(t, app, func() { code, out, _ = postEnroll(t, app, base, lin.ID, platform, app39) })
		id, _ := out["approver_device_id"].(string)
		if code != http.StatusCreated || id == "" || out["device_token"] == "" || out["state"] != state {
			t.Fatalf("enroll %s = %d %v, want 201 with a token and the state %s", platform, code, out, state)
		}
		wantRecords(t, "the enrollment", records,
			adminRecord(map[string]any{"action": "approver.enroll", "actor": "lin", "actorId": lin.ID, "actorVia": "enroll-token",
				"target": id, "device": id, "user": lin.ID, "username": "lin", "platform": platform, "name": "kim-" + platform,
				"state": state, "reason": reason}),
			identityRecord(map[string]any{"action": "approver-enroll", "user": lin.ID, "device": id, "state": state}))
		if raw := string(mustJSON(out)); strings.Contains(raw, "fingerprint") {
			t.Errorf("the answer carries a fingerprint: %s", raw)
		}
		return out
	}
	first := enroll("ios", "allowed", "the person has no allowed phone")
	if _, has := first["pending_until"]; has {
		t.Errorf("an allowed device's answer carries pending_until: %v", first)
	}
	own, _ := first["device_token"].(string)
	if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", own, app39, nil); code != http.StatusOK {
		t.Fatalf("the phone's first poll = %d %v", code, out)
	}
	second := enroll("browser", "pending", "the person has a phone that can confirm it")
	until, err := time.Parse(time.RFC3339, fmt.Sprint(second["pending_until"]))
	if left := time.Until(until); err != nil || left < 14*time.Minute || left > 15*time.Minute {
		t.Errorf("pending_until = %v, %v; want 15 minutes ahead", second["pending_until"], err)
	}
	tok, _ := second["device_token"].(string)
	if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", tok, withSession(signedInAs(t, app, lin.ID)), nil); code != http.StatusForbidden || out["pending_until"] != second["pending_until"] {
		t.Errorf("the new device's first poll = %d %v, want 403 with the enrollment's time", code, out)
	}

	// A person whose phones all run an older app pairs as before.
	max := mkHuman(t, app, "max")
	putDevice(t, app, store.ApproverDevice{UserID: max.ID, Platform: "android", AppVersion: "0.1.30", AppBuild: 38}, time.Hour)
	if code, out, _ := postEnroll(t, app, base, max.ID, "browser", nil); code != http.StatusCreated || out["state"] != "allowed" {
		t.Errorf("enroll beside a phone of build 38 = %d %v, want an allowed device", code, out)
	}
}

// TestEnrollRingsThePhone pins that an enrollment that waits rings the phone
// that can confirm it, and that one that is allowed at once rings nobody. The
// phone's route refuses the connection, so the attempt alone is seen.
func TestEnrollRingsThePhone(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) { c.Approval.Push.AllowedPushHosts = []string{"127.0.0.1"} })
	lin := mkHuman(t, app, "lin")
	attempts := func() bool {
		t.Helper()
		chans, err := app.approval.ChannelStatuses(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(chans, func(c approval.ChannelStatus) bool { return c.Name == "push" })
		if i < 0 || !chans[i].Configured {
			t.Fatalf("channels = %+v, want push configured", chans)
		}
		return chans[i].LastDelivery != nil
	}
	_, token, _ := enrollPlatform(t, app, base, lin.ID, "android", app39)
	if code, _, out := appCall(t, "PUT", base+"/v1/approver/push", token, app39,
		map[string]any{"kind": "unifiedpush", "token_or_endpoint": "https://127.0.0.1:1/lin"}); code != http.StatusOK {
		t.Fatalf("push route = %d %v", code, out)
	}
	if attempts() {
		t.Error("the first phone's own enrollment rang somebody")
	}
	if code, out, _ := postEnroll(t, app, base, lin.ID, "browser", nil); code != http.StatusCreated || out["state"] != "pending" {
		t.Fatalf("enroll = %d %v, want a waiting browser", code, out)
	}
	for deadline := time.Now().Add(10 * time.Second); !attempts(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no push was tried within ten seconds of the enrollment")
		}
	}
}

// placeHolder is one way a new device holds its person's waiting place.
type placeHolder struct {
	name     string
	platform string
	end      func(t *testing.T, base string, phone, holder newDevice, session string)
	enroll   string // what an enrollment answers
	mint     string // what a mint answers
	reason   string // what the record of either refusal gives
}

// placeHolders are a device that waits and the three ways its wait ends
// while it keeps the place.
var placeHolders = []placeHolder{
	{"while it waits", "android", nil, enrollWaitingSays, mintWaitingSays, placeHeld},
	{"after the phone denied it", "android", func(t *testing.T, base string, phone, holder newDevice, _ string) {
		if code, out := answerDevice(t, base, phone, holder, "deny"); code != http.StatusOK {
			t.Fatalf("deny = %d %v", code, out)
		}
	}, enrollEndedSays, mintEndedSays, placeHeldEnded},
	{"after it cancelled itself", "android", func(t *testing.T, base string, _, holder newDevice, _ string) {
		if code, _, out := appCall(t, "DELETE", base+"/v1/approver/enrollment", holder.token, app39, nil); code != http.StatusNoContent {
			t.Fatalf("cancel = %d %v", code, out)
		}
	}, enrollEndedSays, mintEndedSays, placeHeldEnded},
	{"after the page removed it", "browser", func(t *testing.T, base string, _, holder newDevice, session string) {
		if code := adminReq(t, "DELETE", base+"/v1/self/devices/"+holder.ID, session, nil, nil); code != http.StatusNoContent {
			t.Fatalf("the page's removal = %d", code)
		}
	}, enrollEndedSays, mintEndedSays, placeHeldEnded},
}

// TestEnrollWaitingPlaceRoute pins the 409 of an enrollment while the place
// is held, whoever ended the wait of its holder, and its record: one for the
// twenty refusals of one code and one more for another code.
func TestEnrollWaitingPlaceRoute(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	for _, tc := range placeHolders {
		t.Run(tc.name, func(t *testing.T) {
			u := mkHuman(t, app, strings.ReplaceAll(tc.name, " ", "-"))
			_, session := storedSession(t, app, u.ID, "", "self-service")
			phone := phone39(t, app, u, "phone")
			holder := putDevice(t, app, store.ApproverDevice{UserID: u.ID, Platform: tc.platform, State: store.ApproverPending}, time.Minute)
			if tc.end != nil {
				tc.end(t, base, phone, holder, session)
			}
			until := holder.CreatedAt.Add(15 * time.Minute).UTC().Truncate(time.Second)
			enroll := func(code string) (int, map[string]any) {
				_, spki := genApproverKey(t)
				status, _, out := appCall(t, "POST", base+"/v1/approver/enroll", "", app39, map[string]any{
					"enroll_token": code,
					"device":       map[string]any{"name": "Pixel 9", "platform": "android", "public_key": spki},
				})
				return status, out
			}
			code := func() string {
				grant, err := app.approval.MintEnrollToken(context.Background(), u.ID, "mobile")
				if err != nil {
					t.Fatal(err)
				}
				return grant.Token
			}
			one := code()
			var status int
			var out map[string]any
			refusal := adminRecord(map[string]any{"action": "approver.enroll.refused", "actor": u.Username, "actorId": u.ID, "actorVia": "enroll-token",
				"user": u.ID, "username": u.Username, "platform": "android", "name": "Pixel 9", "reason": tc.reason})
			wantRecords(t, "twenty refusals of one code", recordsDuring(t, app, func() {
				for range 20 {
					status, out = enroll(one)
					if status != http.StatusConflict || out["code"] != "device_waiting" || out["wait_until"] != until.Format(time.RFC3339) ||
						out["error"] != fmt.Sprintf(tc.enroll, until.Format("2006-01-02 15:04:05 UTC")) || len(out) != 3 {
						t.Fatalf("enroll = %d %v, want 409 device_waiting until %s", status, out, until)
					}
				}
			}), refusal)
			wantRecords(t, "a refusal of another code", recordsDuring(t, app, func() { enroll(code()) }), refusal)

			// The code is unspent, so it pairs a device once the place is free.
			if err := app.store.Approvers().DeleteDevice(context.Background(), holder.ID); err != nil {
				t.Fatal(err)
			}
			if status, out = enroll(one); status != http.StatusCreated || out["state"] != "pending" {
				t.Errorf("the refused code after the place freed = %d %v, want a waiting device", status, out)
			}
		})
	}
}

// TestEnrollCodesSpentAtOnce pins that codes a person's sign-in made first
// and spends at the same instant leave one new device waiting: the others
// answer 409 device_waiting and stay unspent.
func TestEnrollCodesSpentAtOnce(t *testing.T) {
	t.Parallel()
	const codes = 40
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	phone39(t, app, lin, "phone")
	bodies, hashes := make([]map[string]any, codes), make([]string, codes)
	for i := range codes {
		grant, err := app.approval.MintEnrollToken(context.Background(), lin.ID, "browser")
		if err != nil {
			t.Fatal(err)
		}
		_, spki := genApproverKey(t)
		bodies[i] = map[string]any{"enroll_token": grant.Token, "device": map[string]any{"name": "Edge", "platform": "browser", "public_key": spki}}
		sum := sha256.Sum256([]byte(grant.Token))
		hashes[i] = hex.EncodeToString(sum[:])
	}
	var wg sync.WaitGroup
	start, answers := make(chan struct{}), make([]string, codes)
	for i := range codes {
		wg.Go(func() {
			<-start
			code, _, out := appCall(t, "POST", base+"/v1/approver/enroll", "", nil, bodies[i])
			answers[i] = fmt.Sprint(code, " ", out["state"], " ", out["code"])
		})
	}
	close(start)
	wg.Wait()
	got := map[string]int{}
	for _, a := range answers {
		got[a]++
	}
	if len(got) != 2 || got["201 pending <nil>"] != 1 || got["409 <nil> device_waiting"] != codes-1 {
		t.Errorf("the answers = %v, want one 201 pending and %d times 409 device_waiting", got, codes-1)
	}
	if waiting, err := app.store.Approvers().ListWaitingDevices(context.Background(), lin.ID); err != nil || len(waiting) != 1 {
		t.Errorf("%d devices wait, %v; want one", len(waiting), err)
	}
	unspent := 0
	for _, h := range hashes {
		tok, err := app.store.Approvers().GetEnrollToken(context.Background(), h)
		if err != nil {
			t.Fatal(err)
		}
		if tok.UsedAt == nil {
			unspent++
		}
	}
	if unspent != codes-1 {
		t.Errorf("%d codes are unspent, want %d", unspent, codes-1)
	}
}

// TestEnrollNameEverywhere pins that every surface carries the name strazad
// kept: the enrollment's record, the refusal's record, the person's list and
// the list the confirming phone reads.
func TestEnrollNameEverywhere(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	phone := phone39(t, app, lin, "phone")
	enroll := func(name string, want int) []string {
		t.Helper()
		grant, err := app.approval.MintEnrollToken(context.Background(), lin.ID, "browser")
		if err != nil {
			t.Fatal(err)
		}
		_, spki := genApproverKey(t)
		return recordsDuring(t, app, func() {
			code, _, out := appCall(t, "POST", base+"/v1/approver/enroll", "", nil, map[string]any{
				"enroll_token": grant.Token, "device": map[string]any{"name": name, "platform": "browser", "public_key": spki}})
			if code != want {
				t.Fatalf("enroll as %q = %d %v, want %d", name, code, out, want)
			}
		})
	}
	const sent, kept = "\u202eLena's iPhone\x00\n", "Lena's iPhone"
	surfaces := map[string]string{
		"approver.enroll":         strings.Join(enroll(sent, http.StatusCreated), "\n"),
		"approver.enroll.refused": strings.Join(enroll(sent, http.StatusConflict), "\n"),
	}
	for what, call := range map[string][2]string{
		"the person's list": {"/v1/self/devices", session},
		"the phone's list":  {"/v1/approver/device-requests", phone.token},
	} {
		_, _, out := appCall(t, "GET", base+call[0], call[1], app39, nil)
		surfaces[what] = string(mustJSON(out))
	}
	for what, raw := range surfaces {
		if !strings.Contains(raw, `"name":`+string(mustJSON(kept))) || strings.Contains(raw, "202e") || strings.Contains(raw, "\u202e") {
			t.Errorf("%s = %s, want the name %q", what, raw, kept)
		}
	}
}

// TestDeviceListUnreadable pins the two steps that read a person's devices
// and cannot. An enrollment answers 503, stores nothing and leaves the code
// good, because the state of the new device is not known. A removal of the
// last phone stands, logs that the waiting device stayed, and leaves it to
// the sweep.
func TestDeviceListUnreadable(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, base, faults := testAppFaultLog(t, log)
	lin := mkHuman(t, app, "lin")
	phone := phone39(t, app, lin, "phone")
	grant, err := app.approval.MintEnrollToken(context.Background(), lin.ID, "browser")
	if err != nil {
		t.Fatal(err)
	}
	_, spki := genApproverKey(t)
	body := map[string]any{"enroll_token": grant.Token, "device": map[string]any{"name": "Edge", "platform": "browser", "public_key": spki}}

	faults.arm("approvers-list", pgDown)
	code, _, out := appCall(t, "POST", base+"/v1/approver/enroll", "", nil, body)
	faults.disarm()
	if code != http.StatusServiceUnavailable || out["code"] != codeServiceUnavailable {
		t.Errorf("enroll while the devices cannot be read = %d %v, want 503 %s", code, out, codeServiceUnavailable)
	}
	code, _, out = appCall(t, "POST", base+"/v1/approver/enroll", "", nil, body)
	if code != http.StatusCreated || out["state"] != "pending" {
		t.Fatalf("the same code afterwards = %d %v, want a waiting device", code, out)
	}
	waits, _ := out["approver_device_id"].(string)

	faults.arm("approvers-list", pgDown)
	code, _, out = appCall(t, "DELETE", base+"/v1/approver/enrollment", phone.token, app39, nil)
	faults.disarm()
	if a, b := deviceState(t, app, phone.ID), deviceState(t, app, waits); code != http.StatusNoContent || a != "gone" || b != "pending" {
		t.Errorf("the removal = %d %v and leaves the phone %s and the new device %s, want 204, gone and pending", code, out, a, b)
	}
	if line := "approver: the person's last phone that can confirm a device was removed, and the devices that waited for it could not be removed with it. " +
		"No action is needed. They cannot approve, and strazad removes them when their 15 minutes are over."; !strings.Contains(buf.String(), line) {
		t.Errorf("the log lacks the line %q", line)
	}
}

// TestMintWaitingPlace pins the 409 of the self mint while the place is
// held: it starts the cooldown as a mint does, makes no code, and twenty of
// them write one record for one waiting device.
func TestMintWaitingPlace(t *testing.T) {
	t.Parallel()
	app, base, faults := testAppFault(t)
	lin := mkHuman(t, app, "lin")
	grantAdmin(t, app, lin.ID)
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	mint := func(channel string) (int, http.Header, map[string]any) {
		return appCall(t, "POST", base+"/v1/approvals/self/enroll-token", session, nil, map[string]any{"channel": channel})
	}
	phone39(t, app, lin, "phone")
	holder := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverPending}, time.Minute)
	until := holder.CreatedAt.Add(15 * time.Minute).UTC().Truncate(time.Second)

	refusal := func(reason string) string {
		return adminRecord(map[string]any{"action": "enroll-token.refused", "actor": "lin", "actorId": lin.ID, "actorVia": "session",
			"target": lin.ID, "user": lin.ID, "username": "lin", "reason": reason})
	}
	wantRecords(t, "twenty refused mints", recordsDuring(t, app, func() {
		for i := range 20 {
			code, _, out := mint([]string{"mobile", "browser"}[i%2])
			if code != http.StatusConflict || out["code"] != "device_waiting" || out["wait_until"] != until.Format(time.RFC3339) ||
				out["error"] != fmt.Sprintf(mintWaitingSays, until.Format("2006-01-02 15:04:05 UTC")) || len(out) != 3 {
				t.Fatalf("mint = %d %v, want 409 device_waiting until %s", code, out, until)
			}
			if code, hdr, out := mint("browser"); code != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
				t.Fatalf("a mint right after the refusal = %d %v, want the cooldown's 429", code, out)
			}
			endMintCooldown(app, lin.ID)
		}
	}), refusal(placeHeld))

	// An unreadable device list makes no code, because the place cannot be
	// told free.
	faults.arm("approvers-list", errors.New("database is locked"))
	if code, _, out := mint("browser"); code != http.StatusInternalServerError || out["enroll_token"] != nil {
		t.Errorf("a mint whose device read fails = %d %v, want 500 and no code", code, out)
	}
	faults.disarm()
	endMintCooldown(app, lin.ID)

	// Another device that holds the place writes a record of its own.
	if err := app.store.Approvers().DeleteDevice(context.Background(), holder.ID); err != nil {
		t.Fatal(err)
	}
	putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverEnded}, 2*time.Minute)
	wantRecords(t, "a refusal for the next holder", recordsDuring(t, app, func() { mint("browser") }), refusal(placeHeldEnded))
	endMintCooldown(app, lin.ID)
	noEvents := func(store.ApproverDevice) ([]store.OutboxEvent, error) { return nil, nil }
	if _, err := app.store.Approvers().DeleteWaitingOf(context.Background(), lin.ID, noEvents); err != nil {
		t.Fatal(err)
	}
	if code, _, out := mint("browser"); code != http.StatusOK || out["enroll_token"] == "" {
		t.Errorf("a mint with the place free = %d %v, want a code", code, out)
	}
}

// TestMintWaitingPlaceSays pins the sentence of the self mint and the reason
// of its record for each way the place is held. The time is the one the
// place frees at.
func TestMintWaitingPlaceSays(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	for _, tc := range placeHolders {
		t.Run(tc.name, func(t *testing.T) {
			u := mkHuman(t, app, strings.ReplaceAll(tc.name, " ", "-"))
			grantAdmin(t, app, u.ID)
			_, session := storedSession(t, app, u.ID, "", "self-service")
			phone := phone39(t, app, u, "phone")
			holder := putDevice(t, app, store.ApproverDevice{UserID: u.ID, Platform: tc.platform, State: store.ApproverPending}, time.Minute)
			if tc.end != nil {
				tc.end(t, base, phone, holder, session)
			}
			until := holder.CreatedAt.Add(15 * time.Minute).UTC().Truncate(time.Second)
			wantRecords(t, "the refused mints", recordsDuring(t, app, func() {
				for _, channel := range []string{"mobile", "browser"} {
					code, _, out := appCall(t, "POST", base+"/v1/approvals/self/enroll-token", session, nil, map[string]any{"channel": channel})
					if code != http.StatusConflict || out["code"] != "device_waiting" || out["wait_until"] != until.Format(time.RFC3339) ||
						out["error"] != fmt.Sprintf(tc.mint, until.Format("2006-01-02 15:04:05 UTC")) || len(out) != 3 {
						t.Errorf("mint for %s = %d %v, want 409 device_waiting until %s", channel, code, out, until)
					}
					endMintCooldown(app, u.ID)
				}
			}), adminRecord(map[string]any{"action": "enroll-token.refused", "actor": u.Username, "actorId": u.ID, "actorVia": "session",
				"target": u.ID, "user": u.ID, "username": u.Username, "reason": tc.reason}))
		})
	}
}

// TestEndedPlaceFrees pins that both sentences about an ended device keep
// their word: once its 15 minutes are over, and before the sweep took its
// row, the person makes a new code and pairs a device with it.
func TestEndedPlaceFrees(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	grantAdmin(t, app, lin.ID)
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	phone39(t, app, lin, "phone")
	ended := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverEnded}, 15*time.Minute)
	code, _, out := appCall(t, "POST", base+"/v1/approvals/self/enroll-token", session, nil, map[string]any{"channel": "browser"})
	if code != http.StatusOK || out["enroll_token"] == nil {
		t.Fatalf("a mint after the time = %d %v, want a code", code, out)
	}
	_, spki := genApproverKey(t)
	code, _, out = appCall(t, "POST", base+"/v1/approver/enroll", "", nil, map[string]any{
		"enroll_token": out["enroll_token"], "device": map[string]any{"name": "Edge", "platform": "browser", "public_key": spki},
	})
	if code != http.StatusCreated || out["state"] != "pending" {
		t.Errorf("the new code = %d %v, want a waiting device", code, out)
	}
	if got := deviceState(t, app, ended.ID); got != "ended" {
		t.Errorf("the ended row reads %q, want it still there", got)
	}
}

// TestDeviceRequestsRoute pins the list a phone reads: the fields of a row,
// the browser's refusal, and 426 for a phone under build 29 while one of
// build 30, whose app asks, is served.
func TestDeviceRequestsRoute(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin, max := mkHuman(t, app, "lin"), mkHuman(t, app, "max")
	phone := phone39(t, app, lin, "phone")
	browser := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser"}, time.Hour)
	get := func(token string, hdr map[string]string) (int, http.Header, map[string]any) {
		return appCall(t, "GET", base+"/v1/approver/device-requests", token, hdr, nil)
	}
	if code, _, out := get(phone.token, app39); code != http.StatusOK || string(mustJSON(out)) != `{"devices":[]}` {
		t.Errorf("with nothing waiting = %d %v, want an empty list", code, out)
	}
	waits := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Name: "Chrome on macOS", Platform: "browser", State: store.ApproverPending}, time.Minute)
	putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "ios", State: store.ApproverEnded}, time.Minute)
	putDevice(t, app, store.ApproverDevice{UserID: max.ID, Platform: "ios", State: store.ApproverPending}, time.Minute)

	want := string(mustJSON(map[string]any{"devices": []any{map[string]any{
		"id": waits.ID, "name": "Chrome on macOS", "platform": "browser",
		"created_at":      waits.CreatedAt.UTC().Format(time.RFC3339Nano),
		"pending_until":   waits.CreatedAt.Add(15 * time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339),
		"key_fingerprint": spkiFingerprint(t, waits.PublicKey),
	}}}))
	wantRecords(t, "the list", recordsDuring(t, app, func() {
		for _, hdr := range []map[string]string{app39, appBuild("30"), appBuild("29")} {
			if code, _, out := get(phone.token, hdr); code != http.StatusOK || string(mustJSON(out)) != want {
				t.Errorf("GET with %v = %d %s, want %s", hdr, code, mustJSON(out), want)
			}
		}
	}))
	if code, _, out := get(browser.token, withSession(signedInAs(t, app, lin.ID))); code != http.StatusForbidden || out["code"] != codeNotAuthorized || out["error"] != browserSays {
		t.Errorf("a browser = %d %v, want 403 %q", code, out, browserSays)
	}
	code, hdr, out := get(phone.token, appBuild("28"))
	requireOutdated(t, "a phone of build 28", code, hdr, out)
}

// TestDeviceRequestDecideRoute pins the answer to a new device over the
// route: allow and deny with their one record and one event, and every
// refusal with its status, code and sentence and no record at all.
func TestDeviceRequestDecideRoute(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	phone := phone39(t, app, lin, "Pixel 7")
	browser := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser"}, time.Hour)
	wait := func(name string) newDevice {
		return putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Name: name, Platform: "android", State: store.ApproverPending}, time.Minute)
	}
	signedIn := withSession(signedInAs(t, app, lin.ID))
	post := func(token, id string, body any) (int, http.Header, map[string]any) {
		return appCall(t, "POST", base+"/v1/approver/device-requests/"+id, token, signedIn, body)
	}

	for _, tc := range []struct{ verdict, state, reason string }{
		{"allow", "allowed", "allowed on the person's phone"},
		{"deny", "ended", "denied on the person's phone"},
	} {
		dev := wait("Pixel 8 " + tc.verdict)
		event := map[string]any{"action": "approver-device-allowed", "device": dev.ID, "user": lin.ID}
		if tc.verdict == "deny" {
			event = map[string]any{"action": "approver-device-revoked", "device": dev.ID, "user": lin.ID, "via": "denied"}
		}
		wantRecords(t, tc.verdict, recordsDuring(t, app, func() {
			code, out := answerDevice(t, base, phone, dev, tc.verdict)
			if code != http.StatusOK || string(mustJSON(out)) != `{"state":"`+tc.state+`"}` {
				t.Errorf("%s = %d %v, want 200 with the state %s", tc.verdict, code, out, tc.state)
			}
		}), identityRecord(event), adminRecord(map[string]any{
			"action": "approver.allow", "actor": "lin", "actorId": lin.ID, "actorVia": "approver-token",
			"target": dev.ID, "device": dev.ID, "user": lin.ID, "username": "lin", "platform": "android", "name": dev.Name,
			"by": phone.ID, "byName": "Pixel 7", "fingerprint": "sha256:" + spkiFingerprint(t, dev.PublicKey),
			"decision": tc.verdict, "reason": tc.reason,
		}))
		want := map[string]int{"allowed": http.StatusOK, "ended": http.StatusUnauthorized}[tc.state]
		if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", dev.token, app39, nil); code != want {
			t.Errorf("the device's poll after %s = %d %v, want %d", tc.verdict, code, out, want)
		}
	}

	allowed := wait("already allowed")
	if code, out := answerDevice(t, base, phone, allowed, "allow"); code != http.StatusOK {
		t.Fatalf("allow = %d %v", code, out)
	}
	dev, other := wait("Pixel 9"), wait("Pixel 10")
	stale := verdictBody(t, phone, dev, "allow")
	stale["ts"] = time.Now().Add(-6 * time.Minute).Unix()
	good := verdictBody(t, phone, dev, "allow")
	for _, tc := range []struct {
		name, token, id string
		body            any
		status          int
		code, says      string
	}{
		{"a browser", browser.token, dev.ID, verdictBody(t, browser, dev, "allow"), http.StatusForbidden, codeNotAuthorized, browserSays},
		{"the waiting device itself", dev.token, dev.ID, verdictBody(t, dev, dev, "allow"), http.StatusForbidden, "device_pending", ""},
		{"an unknown id", phone.token, "apd_gone", good, http.StatusNotFound, "", nobodyWaitsSays},
		{"a verdict of approve", phone.token, dev.ID, verdictBody(t, phone, dev, "approve"), http.StatusBadRequest, "", badVerdictSays},
		{"an empty body", phone.token, dev.ID, map[string]any{}, http.StatusBadRequest, "", badVerdictSays},
		{"a body that is no object", phone.token, dev.ID, []int{1}, http.StatusBadRequest, "", "malformed JSON body"},
		{"a stale time", phone.token, dev.ID, stale, http.StatusUnauthorized, "challenge_rejected", "approval: decision timestamp outside the acceptable window"},
		{"a signature for another device", phone.token, other.ID, good, http.StatusUnauthorized, "challenge_rejected", "approval: decision signature verification failed"},
		{"a device already allowed", phone.token, allowed.ID, verdictBody(t, phone, allowed, "deny"), http.StatusConflict, "", ""},
	} {
		wantRecords(t, tc.name, slices.DeleteFunc(recordsDuring(t, app, func() {
			code, _, out := post(tc.token, tc.id, tc.body)
			got, _ := out["code"].(string)
			if code != tc.status || got != tc.code || (tc.says != "" && out["error"] != tc.says) {
				t.Errorf("%s = %d %v, want %d %q %q", tc.name, code, out, tc.status, tc.code, tc.says)
			}
			if tc.status == http.StatusConflict && string(mustJSON(out)) != `{"state":"allowed"}` {
				t.Errorf("%s = %v, want the state allowed alone", tc.name, out)
			}
			if strings.Contains(string(mustJSON(out)), spkiFingerprint(t, dev.PublicKey)) {
				t.Errorf("%s: the answer carries the fingerprint: %v", tc.name, out)
			}
		}), func(rec string) bool { return strings.Contains(rec, "the approver device waits to be allowed") }))
	}
	if a, b := deviceState(t, app, dev.ID), deviceState(t, app, other.ID); a != "pending" || b != "pending" {
		t.Errorf("the devices of the refused answers read %s and %s, want both waiting", a, b)
	}
}

// TestSelfDeviceDeleteByPlatform pins what the self-service page removes: an
// allowed browser goes, a waiting one turns ended, and a phone, allowed or
// waiting, is refused with one approver.revoke.refused record. A device that
// stopped waiting reads as gone.
func TestSelfDeviceDeleteByPlatform(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	who := map[string]any{"actor": "lin", "actorId": lin.ID, "actorVia": "session", "user": lin.ID, "username": "lin"}
	record := func(id string, more map[string]any) string {
		data := map[string]any{"target": id, "device": id}
		for _, m := range []map[string]any{who, more} {
			for k, v := range m {
				data[k] = v
			}
		}
		return adminRecord(data)
	}
	for _, tc := range []struct {
		name, platform, label, state string
		age                          time.Duration
		status                       int
		code, says, after            string
		via, reason                  string // of the event and the record of a removal
	}{
		{name: "an allowed phone", platform: "android", label: "Pixel 8", state: "allowed", age: time.Hour,
			status: http.StatusForbidden, code: "remove_on_phone", says: fmt.Sprintf(removeOnPhoneSays, "Pixel 8"), after: "allowed"},
		{name: "a waiting phone", platform: "ios", label: "iPhone 17", state: "pending", age: time.Minute,
			status: http.StatusForbidden, code: "remove_on_phone", says: fmt.Sprintf(removeWaitingSays, "iPhone 17"), after: "pending"},
		{name: "an allowed browser", platform: "browser", label: "Edge", state: "allowed", age: time.Hour,
			status: http.StatusNoContent, after: "gone", via: "self", reason: "removed by the person"},
		{name: "a waiting browser", platform: "browser", label: "Chrome", state: "pending", age: time.Minute,
			status: http.StatusNoContent, after: "ended", via: "cancelled", reason: "the waiting device was cancelled before it was allowed"},
		{name: "an ended browser", platform: "browser", label: "Chrome", state: "ended", age: time.Minute,
			status: http.StatusNotFound, says: selfDeviceMissing, after: "ended"},
		{name: "an ended phone", platform: "ios", label: "iPhone 17", state: "ended", age: time.Minute,
			status: http.StatusNotFound, says: selfDeviceMissing, after: "ended"},
		{name: "a waiting browser past its 15 minutes", platform: "browser", label: "Chrome", state: "pending", age: 15 * time.Minute,
			status: http.StatusNotFound, says: selfDeviceMissing, after: "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dev := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Name: tc.label, Platform: tc.platform, State: tc.state}, tc.age)
			var want []string
			switch {
			case tc.reason != "":
				want = []string{
					identityRecord(map[string]any{"action": "approver-device-revoked", "device": dev.ID, "user": lin.ID, "via": tc.via}),
					record(dev.ID, map[string]any{"action": "approver.revoke", "reason": tc.reason}),
				}
			case tc.code != "":
				want = []string{record(dev.ID, map[string]any{"action": "approver.revoke.refused", "via": "self",
					"reason": "a phone is removed only on the phone or by an admin"})}
			}
			wantRecords(t, tc.name, recordsDuring(t, app, func() {
				code, _, out := appCall(t, "DELETE", base+"/v1/self/devices/"+dev.ID, session, nil, nil)
				got, _ := out["code"].(string)
				if code != tc.status || got != tc.code || (tc.says != "" && out["error"] != tc.says) {
					t.Errorf("= %d %v, want %d %q %q", code, out, tc.status, tc.code, tc.says)
				}
			}), want...)
			if got := deviceState(t, app, dev.ID); got != tc.after {
				t.Errorf("the device reads %q after it, want %q", got, tc.after)
			}
		})
	}
	nameless := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Name: " ", Platform: "ios"}, time.Hour)
	if _, _, out := appCall(t, "DELETE", base+"/v1/self/devices/"+nameless.ID, session, nil, nil); out["error"] != fmt.Sprintf(removeOnPhoneSays, "this phone") {
		t.Errorf("a phone without a name = %v, want the sentence to say this phone", out)
	}
}

// TestLastPhoneDropsWaiting pins that the devices that wait go with the
// person's last phone that can confirm them, by an admin's revoke and by the
// phone's own removal, each waiting one with one record under the actor of
// that removal and an ended one without. With such a phone left they stay.
func TestLastPhoneDropsWaiting(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	adminSession, _ := checkinToken(t, app, base)
	byAdmin := func(t *testing.T, d newDevice) {
		if code := adminReq(t, "DELETE", base+"/v1/admin/approvers/"+d.ID, adminSession, nil, nil); code != http.StatusOK {
			t.Fatalf("admin revoke = %d", code)
		}
	}
	byItself := func(t *testing.T, d newDevice) {
		if code, _, out := appCall(t, "DELETE", base+"/v1/approver/enrollment", d.token, app39, nil); code != http.StatusNoContent {
			t.Fatalf("self removal = %d %v", code, out)
		}
	}
	phone := func(build int) store.ApproverDevice {
		return store.ApproverDevice{Platform: "android", AppBuild: build, LastSeenAt: anHourAgo()}
	}
	neverCalled := store.ApproverDevice{Platform: "android", AppBuild: 39}
	browser := store.ApproverDevice{Platform: "browser"}
	for i, tc := range []struct {
		name    string
		removed store.ApproverDevice
		left    []store.ApproverDevice
		remove  func(*testing.T, newDevice)
		drops   bool
	}{
		{"an admin revokes the only phone", phone(39), nil, byAdmin, true},
		{"the only phone removes itself", phone(39), nil, byItself, true},
		{"a browser is left", phone(39), []store.ApproverDevice{browser}, byAdmin, true},
		{"a phone with an older app is left", phone(39), []store.ApproverDevice{phone(38)}, byItself, true},
		{"a phone that never called is left", phone(39), []store.ApproverDevice{neverCalled}, byAdmin, true},
		{"a phone that never called goes and the other stays", neverCalled, []store.ApproverDevice{phone(39)}, byAdmin, false},
		{"a second phone is left, admin", phone(39), []store.ApproverDevice{phone(40)}, byAdmin, false},
		{"a second phone is left, itself", phone(39), []store.ApproverDevice{phone(39)}, byItself, false},
		{"an older phone goes and the new one stays", phone(30), []store.ApproverDevice{phone(39)}, byAdmin, false},
		{"a browser goes and the phone stays", browser, []store.ApproverDevice{phone(39)}, byItself, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := mkHuman(t, app, fmt.Sprintf("person-%d", i))
			tc.removed.UserID = u.ID
			removed := putDevice(t, app, tc.removed, time.Hour)
			for _, d := range tc.left {
				d.UserID = u.ID
				putDevice(t, app, d, time.Hour)
			}
			waits := putDevice(t, app, store.ApproverDevice{UserID: u.ID, Platform: "ios", State: store.ApproverPending}, time.Minute)
			ended := putDevice(t, app, store.ApproverDevice{UserID: u.ID, Platform: "ios", State: store.ApproverEnded}, 2*time.Minute)
			foreign := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: "ios", State: store.ApproverPending}, time.Minute)

			var about []string
			for _, rec := range recordsDuring(t, app, func() { tc.remove(t, removed) }) {
				if strings.Contains(rec, waits.ID) || strings.Contains(rec, ended.ID) {
					about = append(about, rec)
				}
			}
			if deviceState(t, app, foreign.ID) != "pending" {
				t.Error("another person's waiting device went too")
			}
			if !tc.drops {
				if a, b := deviceState(t, app, waits.ID), deviceState(t, app, ended.ID); a != "pending" || b != "ended" || len(about) != 0 {
					t.Errorf("the devices read %s and %s with records %v, want both left alone", a, b, about)
				}
				return
			}
			if a, b := deviceState(t, app, waits.ID), deviceState(t, app, ended.ID); a != "gone" || b != "gone" {
				t.Errorf("the devices read %s and %s, want both gone", a, b)
			}
			actor := map[string]any{"actor": "kim", "actorId": kim.ID, "actorVia": "session"}
			if strings.Contains(tc.name, "itself") || strings.Contains(tc.name, "older app") {
				actor = map[string]any{"actor": u.Username, "actorId": u.ID, "actorVia": "approver-token"}
			}
			rec := map[string]any{"action": "approver.revoke", "target": waits.ID, "device": waits.ID, "user": u.ID,
				"username": u.Username, "reason": "the person's last phone that can confirm a device was removed"}
			for k, v := range actor {
				rec[k] = v
			}
			wantRecords(t, tc.name, about,
				identityRecord(map[string]any{"action": "approver-device-revoked", "device": waits.ID, "user": u.ID, "via": "last-phone"}),
				adminRecord(rec))
		})
	}
}

// TestSelfUnenrollWhileWaiting pins that a waiting device that removes itself
// stops waiting, keeps the place and writes one record, and that a device
// that a phone allowed at the same moment is removed after all.
func TestSelfUnenrollWhileWaiting(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	phone39(t, app, lin, "phone")
	for _, platform := range []string{"ios", "browser"} {
		dev := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: platform, State: store.ApproverPending}, time.Minute)
		wantRecords(t, "the "+platform+"'s removal", recordsDuring(t, app, func() {
			if code, _, out := appCall(t, "DELETE", base+"/v1/approver/enrollment", dev.token, nil, nil); code != http.StatusNoContent {
				t.Fatalf("%s: removal = %d %v", platform, code, out)
			}
		}),
			identityRecord(map[string]any{"action": "approver-device-revoked", "device": dev.ID, "user": lin.ID, "via": "cancelled"}),
			adminRecord(map[string]any{"action": "approver.revoke", "actor": "lin", "actorId": lin.ID, "actorVia": "approver-token",
				"target": dev.ID, "device": dev.ID, "user": lin.ID, "username": "lin",
				"reason": "the waiting device was cancelled before it was allowed"}))
		if got := deviceState(t, app, dev.ID); got != "ended" {
			t.Errorf("%s: the device reads %q, want ended", platform, got)
		}
		if code, _, out := appCall(t, "DELETE", base+"/v1/approver/enrollment", dev.token, nil, nil); code != http.StatusUnauthorized || out["code"] != codeDeviceRevoked {
			t.Errorf("%s: a second removal = %d %v, want 401 %s", platform, code, out, codeDeviceRevoked)
		}
	}
}

// crossedState is a store whose first change of an approver device from
// pending finds that a phone moved the device to to a moment before.
type crossedState struct {
	store.Store
	to string
}

func (s crossedState) Approvers() store.ApproverRepo {
	return crossedApprovers{s.Store.Approvers(), s.to}
}

type crossedApprovers struct {
	store.ApproverRepo
	to string
}

func (r crossedApprovers) SetDeviceState(ctx context.Context, id, from, to string, events ...store.OutboxEvent) (bool, error) {
	if _, err := r.ApproverRepo.SetDeviceState(ctx, id, from, r.to); err != nil {
		return false, err
	}
	return r.ApproverRepo.SetDeviceState(ctx, id, from, to, events...)
}

// TestRetireCrossesAnAnswer pins a removal of a waiting device that crosses
// the phone's answer: a device allowed at that moment is deleted, and one
// denied at that moment keeps its row, so the waiting place stays held.
func TestRetireCrossesAnAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ to, after string }{
		{store.ApproverAllowed, "gone"},
		{store.ApproverEnded, "ended"},
	} {
		app, _ := testAppPreRun(t, []func(*App){func(a *App) { a.store = crossedState{a.store, tc.to} }})
		lin := mkHuman(t, app, "lin")
		dev := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverPending}, time.Minute)
		was, err := app.retireDevice(context.Background(), dev.ID, "lin")
		if got := deviceState(t, app, dev.ID); got != tc.after {
			t.Errorf("%s at the same moment: the device reads %q, want %q", tc.to, got, tc.after)
		}
		if tc.to == store.ApproverAllowed && (err != nil || was.State != store.ApproverAllowed) {
			t.Errorf("allowed at the same moment: retireDevice = %+v, %v; want the allowed device removed", was, err)
		}
		if tc.to == store.ApproverEnded && !errors.Is(err, store.ErrNotFound) {
			t.Errorf("denied at the same moment: retireDevice = %+v, %v; want ErrNotFound", was, err)
		}
	}
}

// TestWaitExpiredRecords pins the records of a device that nobody allowed in
// time: one approver.revoke and one event, with no actor, written by the
// delete that the approval service's sweep runs with its hook.
func TestWaitExpiredRecords(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	lin := mkHuman(t, app, "lin")
	if app.approval.OnWaitExpired == nil {
		t.Fatal("the approval service has no OnWaitExpired, so a swept device writes no record")
	}
	for _, tc := range []struct {
		name, user string
		named      map[string]any
	}{
		{"a device of lin", lin.ID, map[string]any{"user": lin.ID, "username": "lin"}},
		{"a device whose owner is gone", "u-gone", map[string]any{"user": "u-gone"}},
	} {
		dev := putDevice(t, app, store.ApproverDevice{UserID: tc.user, Platform: "browser", State: store.ApproverPending}, 16*time.Minute)
		// The actor of the context must not reach the record.
		ctx := withActor(context.Background(), auditActor{Name: "someone", ID: "x", Via: "session"})
		rec := map[string]any{"action": "approver.revoke", "target": dev.ID, "device": dev.ID, "reason": "the device was not allowed within 15 minutes"}
		for k, v := range tc.named {
			rec[k] = v
		}
		wantRecords(t, tc.name, recordsDuring(t, app, func() {
			gone, err := app.store.Approvers().DeleteWaitingBefore(ctx, time.Now().Add(-approval.PendingDeviceWait), func(d store.ApproverDevice) ([]store.OutboxEvent, error) {
				return app.approval.OnWaitExpired(ctx, d)
			})
			if err != nil || len(gone) != 1 || gone[0].ID != dev.ID {
				t.Errorf("%s: the sweep's delete = %v, %v, want the device", tc.name, gone, err)
			}
		}),
			identityRecord(map[string]any{"action": "approver-device-revoked", "device": dev.ID, "user": tc.user, "via": "expired"}),
			adminRecord(rec))
	}
}

// TestSelfDevicesState pins the state on the person's own list: a waiting
// device with the end of its wait, an allowed one without, and none that
// stopped waiting. No row carries the fingerprint of a key.
func TestSelfDevicesState(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	phone := phone39(t, app, lin, "phone")
	waits := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverPending}, time.Minute)
	putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverEnded}, time.Minute)
	putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverPending}, 16*time.Minute)

	var out struct {
		Devices []map[string]any `json:"devices"`
	}
	if code := adminReq(t, "GET", base+"/v1/self/devices", session, nil, &out); code != http.StatusOK || len(out.Devices) != 2 {
		t.Fatalf("list = %d %v, want the waiting browser and the phone", code, out.Devices)
	}
	first, second := out.Devices[0], out.Devices[1]
	until := waits.CreatedAt.Add(15 * time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339)
	if first["id"] != waits.ID || first["state"] != "pending" || first["pending_until"] != until {
		t.Errorf("the waiting row = %v, want pending until %s", first, until)
	}
	if _, has := second["pending_until"]; second["id"] != phone.ID || second["state"] != "allowed" || has {
		t.Errorf("the allowed row = %v, want allowed and no time", second)
	}
	if raw := string(mustJSON(out.Devices)); strings.Contains(raw, spkiFingerprint(t, waits.PublicKey)) || strings.Contains(raw, "fingerprint") {
		t.Errorf("the list carries a fingerprint: %s", raw)
	}
}

// TestApproversListState pins the state on the admin list, the ended device
// included, and that an admin's revoke of it frees the waiting place.
func TestApproversListState(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	adminSession, _ := checkinToken(t, app, base)
	lin := mkHuman(t, app, "lin")
	phone := phone39(t, app, lin, "phone")
	waits := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverPending}, 2*time.Minute)
	ended := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverEnded}, time.Minute)
	var rows []map[string]any
	if code := adminReq(t, "GET", base+"/v1/admin/approvers?user=lin", adminSession, nil, &rows); code != http.StatusOK || len(rows) != 3 {
		t.Fatalf("list = %d %v, want three rows", code, rows)
	}
	for i, want := range []newDevice{phone, waits, ended} {
		until, has := rows[i]["pending_until"]
		if rows[i]["id"] != want.ID || rows[i]["state"] != want.State || has != (want.State != "allowed") ||
			(has && until != want.CreatedAt.Add(15*time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339)) {
			t.Errorf("row %d = %v, want %s in the state %s", i, rows[i], want.Name, want.State)
		}
	}
	for _, d := range []newDevice{ended, waits} {
		if _, held, err := app.approval.WaitingPlace(context.Background(), lin.ID); err != nil || !held {
			t.Fatalf("the waiting place before the revoke = %v, %v; want it held", held, err)
		}
		if code := adminReq(t, "DELETE", base+"/v1/admin/approvers/"+d.ID, adminSession, nil, nil); code != http.StatusOK {
			t.Fatalf("revoke of a device in the state %s = %d", d.State, code)
		}
	}
	if _, held, err := app.approval.WaitingPlace(context.Background(), lin.ID); err != nil || held {
		t.Errorf("the waiting place after the revokes = %v, %v; want it free", held, err)
	}
	if got := deviceState(t, app, phone.ID); got != "allowed" {
		t.Errorf("the phone reads %q after the revokes, want allowed", got)
	}
}

// TestListsCanConfirm pins can_confirm on the person's own list and on the
// admin list: a boolean on every row, true only for an allowed phone whose
// app is new enough. The person's list leaves the ended device out.
func TestListsCanConfirm(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	adminSession, _ := checkinToken(t, app, base)
	lin := mkHuman(t, app, "lin")
	_, session := storedSession(t, app, lin.ID, "", "self-service")

	want, own := map[string]any{}, 0
	for i, tc := range []struct {
		name string
		dev  store.ApproverDevice
		can  bool
	}{
		{"an iPhone of build 39", store.ApproverDevice{Platform: "ios", AppBuild: 39, LastSeenAt: anHourAgo()}, true},
		{"an Android phone of build 39", store.ApproverDevice{Platform: "android", AppBuild: 39, LastSeenAt: anHourAgo()}, true},
		{"a phone of a later build", store.ApproverDevice{Platform: "ios", AppBuild: 40, LastSeenAt: anHourAgo()}, true},
		{"a phone of build 39 that never called", store.ApproverDevice{Platform: "ios", AppBuild: 39}, false},
		{"a phone of build 38", store.ApproverDevice{Platform: "ios", AppBuild: 38, LastSeenAt: anHourAgo()}, false},
		{"a phone that reported no build", store.ApproverDevice{Platform: "android"}, false},
		{"a waiting phone of build 39", store.ApproverDevice{Platform: "ios", AppBuild: 39, LastSeenAt: anHourAgo(), State: store.ApproverPending}, false},
		{"an ended phone of build 39", store.ApproverDevice{Platform: "ios", AppBuild: 39, LastSeenAt: anHourAgo(), State: store.ApproverEnded}, false},
		{"a browser", store.ApproverDevice{Platform: "browser"}, false},
		{"a browser that claims build 39", store.ApproverDevice{Platform: "browser", AppBuild: 39, LastSeenAt: anHourAgo()}, false},
	} {
		tc.dev.UserID, tc.dev.Name = lin.ID, tc.name
		if tc.dev.AppBuild > 0 {
			tc.dev.AppVersion = "0.1.31"
		}
		putDevice(t, app, tc.dev, time.Duration(i+1)*time.Second)
		want[tc.name] = tc.can
		if tc.dev.State != store.ApproverEnded {
			own++
		}
	}
	check := func(list string, rows []map[string]any, count int) {
		t.Helper()
		if len(rows) != count {
			t.Errorf("%s has %d rows, want %d", list, len(rows), count)
		}
		for _, row := range rows {
			if can, has := row["can_confirm"]; !has || can != want[fmt.Sprint(row["name"])] {
				t.Errorf("%s: %v carries can_confirm %v (present %v), want %v", list, row["name"], can, has, want[fmt.Sprint(row["name"])])
			}
		}
	}
	var out struct {
		Devices []map[string]any `json:"devices"`
	}
	if code := adminReq(t, "GET", base+"/v1/self/devices", session, nil, &out); code != http.StatusOK {
		t.Fatalf("the person's list = %d", code)
	}
	check("the person's list", out.Devices, own)
	var rows []map[string]any
	if code := adminReq(t, "GET", base+"/v1/admin/approvers?user=lin", adminSession, nil, &rows); code != http.StatusOK {
		t.Fatalf("the admin list = %d", code)
	}
	check("the admin list", rows, len(want))
}

// TestPhoneCountsOnceItCalled pins that a phone can confirm a device once it
// has called strazad after its enrollment, by any route its token or its key
// opens. Until then the answer of its enrollment may be lost with its key,
// so it does not hold back the person's next device.
func TestPhoneCountsOnceItCalled(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	call := func(method, path string, body any, status int) func(*testing.T, newDevice) {
		return func(t *testing.T, d newDevice) {
			if code, _, out := appCall(t, method, base+path, d.token, app39, body); code != status {
				t.Fatalf("%s %s = %d %v, want %d", method, path, code, out, status)
			}
		}
	}
	renew := func(t *testing.T, d newDevice) {
		_, _, ch := appCall(t, "POST", base+"/v1/approver/refresh/challenge", "", nil, map[string]any{"approver_device_id": d.ID})
		challenge, _ := ch["challenge"].(string)
		if code, _, out := appCall(t, "POST", base+"/v1/approver/refresh", "", nil, map[string]any{"approver_device_id": d.ID,
			"challenge": challenge, "signature": signApproverRefresh(t, d.priv, d.ID, challenge)}); code != http.StatusOK {
			t.Fatalf("renewal = %d %v", code, out)
		}
	}
	for i, tc := range []struct {
		name   string
		calls  []func(*testing.T, newDevice)
		counts bool
	}{
		{"the enrollment alone", nil, false},
		{"its queue", []func(*testing.T, newDevice){call("GET", "/v1/approver/pending", nil, 200)}, true},
		{"its own requests", []func(*testing.T, newDevice){call("GET", "/v1/approver/pending?scope=mine", nil, 200)}, true},
		{"its history", []func(*testing.T, newDevice){call("GET", "/v1/approver/history", nil, 200)}, true},
		{"the new devices", []func(*testing.T, newDevice){call("GET", "/v1/approver/device-requests", nil, 200)}, true},
		{"a push route", []func(*testing.T, newDevice){call("DELETE", "/v1/approver/push", map[string]any{"kind": "fcm", "token_or_endpoint": "x"}, 200)}, true},
		{"a renewal and nothing else", []func(*testing.T, newDevice){renew}, true},
		{"a challenge for a renewal, which anyone can ask for", []func(*testing.T, newDevice){func(t *testing.T, d newDevice) {
			appCall(t, "POST", base+"/v1/approver/refresh/challenge", "", nil, map[string]any{"approver_device_id": d.ID})
		}}, false},
		{"a renewal with another key", []func(*testing.T, newDevice){func(t *testing.T, d newDevice) {
			other, _ := genApproverKey(t)
			_, _, ch := appCall(t, "POST", base+"/v1/approver/refresh/challenge", "", nil, map[string]any{"approver_device_id": d.ID})
			challenge, _ := ch["challenge"].(string)
			if code, _, out := appCall(t, "POST", base+"/v1/approver/refresh", "", nil, map[string]any{"approver_device_id": d.ID,
				"challenge": challenge, "signature": signApproverRefresh(t, other, d.ID, challenge)}); code != http.StatusUnauthorized {
				t.Fatalf("a renewal with another key = %d %v", code, out)
			}
		}}, false},
		{"a call with a token that is not its own", []func(*testing.T, newDevice){func(t *testing.T, d newDevice) {
			d.token += "x"
			call("GET", "/v1/approver/pending", nil, http.StatusUnauthorized)(t, d)
		}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := mkHuman(t, app, fmt.Sprintf("person-%d", i))
			_, session := storedSession(t, app, u.ID, "", "self-service")
			id, token, priv := enrollPlatform(t, app, base, u.ID, "android", app39)
			for _, c := range tc.calls {
				c(t, newDevice{store.ApproverDevice{ID: id}, token, priv})
			}
			var out struct {
				Devices []map[string]any `json:"devices"`
			}
			if code := adminReq(t, "GET", base+"/v1/self/devices", session, nil, &out); code != http.StatusOK || len(out.Devices) != 1 || out.Devices[0]["can_confirm"] != tc.counts {
				t.Errorf("the list = %d %v, want can_confirm %v", code, out.Devices, tc.counts)
			}
			want := map[bool]string{true: "pending", false: "allowed"}[tc.counts]
			reason := map[bool]string{true: "the person has a phone that can confirm it", false: "no phone of the person runs an app that can confirm a device"}[tc.counts]
			records := recordsDuring(t, app, func() {
				if code, out, _ := postEnroll(t, app, base, u.ID, "android", app39); code != http.StatusCreated || out["state"] != want {
					t.Errorf("the next device = %d %v, want it %s", code, out, want)
				}
			})
			if !strings.Contains(strings.Join(records, " "), `"reason":"`+reason+`"`) {
				t.Errorf("the records %v lack the reason %q", records, reason)
			}
		})
	}

	// Only the first call and a read of the queue move the last-seen time.
	u := mkHuman(t, app, "in-use")
	inUse := phone39(t, app, u, "in use")
	for _, tc := range []struct {
		path  string
		moves bool
	}{{"/v1/approver/history", false}, {"/v1/approver/pending", true}} {
		call("GET", tc.path, nil, http.StatusOK)(t, inUse)
		if row, err := app.store.Approvers().GetDevice(context.Background(), inUse.ID); err != nil || (time.Since(*row.LastSeenAt) < time.Minute) != tc.moves {
			t.Errorf("after GET %s the phone was seen %v, %v; want it moved %v", tc.path, row.LastSeenAt, err, tc.moves)
		}
	}

	// The polls of a phone while it waited count once it is allowed, and a
	// phone that was allowed before its first call does not count.
	for _, polled := range []bool{true, false} {
		u := mkHuman(t, app, fmt.Sprintf("waited-%v", polled))
		first := phone39(t, app, u, "first")
		id, token, priv := enrollPlatform(t, app, base, u.ID, "android", app39)
		second, err := app.store.Approvers().GetDevice(context.Background(), id)
		if err != nil || second.State != store.ApproverPending {
			t.Fatalf("the second phone = %+v, %v; want it waiting", second, err)
		}
		if polled {
			call("GET", "/v1/approver/pending", nil, http.StatusForbidden)(t, newDevice{second, token, priv})
		}
		if code, out := answerDevice(t, base, first, newDevice{second, token, priv}, "allow"); code != http.StatusOK {
			t.Fatalf("allow = %d %v", code, out)
		}
		if err := app.store.Approvers().DeleteDevice(context.Background(), first.ID); err != nil {
			t.Fatal(err)
		}
		want := map[bool]string{true: "pending", false: "allowed"}[polled]
		if code, out, _ := postEnroll(t, app, base, u.ID, "android", app39); code != http.StatusCreated || out["state"] != want {
			t.Errorf("polled while it waited %v: the next device = %d %v, want it %s", polled, code, out, want)
		}
	}
}

// TestCanConfirmFollowsTheApp pins that an updated app turns can_confirm on
// with its next call, so the pages stop asking for an update.
func TestCanConfirmFollowsTheApp(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	lin := mkHuman(t, app, "lin")
	_, session := storedSession(t, app, lin.ID, "", "self-service")
	phone := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "ios", AppVersion: "0.1.30", AppBuild: 38}, time.Hour)
	can := func() any {
		var out struct {
			Devices []map[string]any `json:"devices"`
		}
		if code := adminReq(t, "GET", base+"/v1/self/devices", session, nil, &out); code != http.StatusOK || len(out.Devices) != 1 {
			t.Fatalf("list = %d %v, want the phone", code, out.Devices)
		}
		return out.Devices[0]["can_confirm"]
	}
	if got := can(); got != false {
		t.Errorf("can_confirm of build 38 = %v, want false", got)
	}
	if code, _, out := appCall(t, "GET", base+"/v1/approver/pending", phone.token, app39, nil); code != http.StatusOK {
		t.Fatalf("the updated app's call = %d %v", code, out)
	}
	if got := can(); got != true {
		t.Errorf("can_confirm after the update = %v, want true", got)
	}
}

// TestDraftsHoldersCountAllowed pins that the drafting tools count only the
// approver devices that may approve.
func TestDraftsHoldersCountAllowed(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	ctx := context.Background()
	lin := mkHuman(t, app, "lin")
	role, err := app.store.Roles().Create(ctx, store.Role{Name: "w-approvers", Kind: store.RoleKindApplication})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: lin.ID, RoleID: role.ID}); err != nil {
		t.Fatal(err)
	}
	devices := func() int {
		t.Helper()
		w, err := app.readWorld(ctx)
		if err != nil {
			t.Fatal(err)
		}
		hs := w.Holders["w-approvers"]
		if len(hs) != 1 {
			t.Fatalf("holders = %+v, want lin", hs)
		}
		return hs[0].Devices
	}
	putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "ios", State: store.ApproverPending}, time.Minute)
	putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "ios", State: store.ApproverEnded}, time.Minute)
	if n := devices(); n != 0 {
		t.Errorf("a person whose devices wait or ended holds %d approver devices, want 0", n)
	}
	putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser"}, time.Minute)
	if n := devices(); n != 1 {
		t.Errorf("with one allowed browser the person holds %d approver devices, want 1", n)
	}
}

// TestDeactivationRemovesWaiting pins that a SCIM deactivation and an admin's
// user delete take a person's waiting and ended devices with the others, and
// that a revive is not refused by one.
func TestDeactivationRemovesWaiting(t *testing.T) {
	t.Parallel()
	app, base, token := scimTestSetup(t)
	seed := func(uid string) []newDevice {
		return []newDevice{
			putDevice(t, app, store.ApproverDevice{UserID: uid, Platform: "ios", AppBuild: 39}, time.Hour),
			putDevice(t, app, store.ApproverDevice{UserID: uid, Platform: "ios", State: store.ApproverPending}, time.Minute),
			putDevice(t, app, store.ApproverDevice{UserID: uid, Platform: "browser", State: store.ApproverEnded}, 2*time.Minute),
		}
	}
	gone := func(what string, devs []newDevice) {
		t.Helper()
		for _, d := range devs {
			if got := deviceState(t, app, d.ID); got != "gone" {
				t.Errorf("%s left a device in the state %s", what, got)
			}
			n := 0
			for _, ev := range adminAuditEvents(t, app) {
				if ev["action"] == "approver.revoke" && ev["device"] == d.ID {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%s wrote %d approver.revoke records of a device in the state %s, want 1", what, n, d.State)
			}
		}
	}
	uid := scimCreateUser(t, base, token, `{"userName":"leaver@x.io","externalId":"idm-1","active":true}`)
	devs := seed(uid)
	scimPatch(t, base, token, uid, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
		"Operations":[{"op":"replace","path":"active","value":false}]}`)
	gone("the deactivation", devs)
	code, out := scimReq(t, "POST", base, token, "/scim/v2/Users", `{"userName":"leaver@x.io","externalId":"idm-1","active":true}`)
	if code != http.StatusCreated || out["id"] != uid {
		t.Errorf("the revive = %d %v, want 201", code, out)
	}

	kim := mkHuman(t, app, "kim-admin")
	grantAdmin(t, app, kim.ID)
	_, session := storedSession(t, app, kim.ID, "", "console")
	pia := mkHuman(t, app, "pia")
	devs = seed(pia.ID)
	if code := adminReq(t, "DELETE", base+"/v1/admin/users/"+pia.ID, session, nil, nil); code != http.StatusOK {
		t.Fatalf("user delete = %d", code)
	}
	gone("the user delete", devs)
}
