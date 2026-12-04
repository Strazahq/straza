package approval

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// The Info line of a removed older registration of each kind, word for word,
// so that a reword fails here.
const (
	apnsReplacedLine        = "approval push: the device registered a new apns token, so its older apns registration was removed"
	fcmReplacedLine         = "approval push: the device registered a new fcm token, so its older fcm registration was removed"
	webpushReplacedLine     = "approval push: the device registered a new webpush endpoint, so its older webpush registration was removed"
	unifiedpushReplacedLine = "approval push: the device registered a new unifiedpush endpoint, so its older unifiedpush registration was removed"
)

// TestRegisterPushReplacesOldToken pins the route rule of RegisterPush: a new
// token or endpoint of any kind replaces the device's older one of that kind
// and writes one Info line without the token or the endpoint.
func TestRegisterPushReplacesOldToken(t *testing.T) {
	const (
		apnsLine = apnsReplacedLine
		fcmLine  = fcmReplacedLine
	)
	h := newHarness(t)
	attachPush(t, h, "ntfy.sh")
	h.svc.push.webpush = newTestWebPushSender(t, "", nil)
	uaPub, uaAuth := testSubscriptionKeys(t)
	p256dh := base64.RawURLEncoding.EncodeToString(uaPub)
	auth := base64.RawURLEncoding.EncodeToString(uaAuth)
	keyed := func(ep string) PushRegistration {
		return PushRegistration{Kind: "webpush", TokenOrEndpoint: ep, P256DH: p256dh, Auth: auth}
	}
	apns := func(tok string) PushRegistration { return PushRegistration{Kind: "apns", TokenOrEndpoint: tok} }
	fcm := func(tok string) PushRegistration { return PushRegistration{Kind: "fcm", TokenOrEndpoint: tok} }
	up := func(ep string) PushRegistration { return PushRegistration{Kind: "unifiedpush", TokenOrEndpoint: ep} }

	cases := []struct {
		name string
		regs []PushRegistration
		want []string // stored values left on the device
		kind string   // kind of the removal line, "" when none is written
		line string
	}{
		{"apns A then B leaves B", []PushRegistration{apns("apns-token-a"), apns("apns-token-b")},
			[]string{"apns-token-b"}, "apns", apnsLine},
		{"fcm A then B leaves B", []PushRegistration{fcm("fcm-token-a"), fcm("fcm-token-b")},
			[]string{"fcm-token-b"}, "fcm", fcmLine},
		{"the same apns token twice writes no line", []PushRegistration{apns("apns-token-a"), apns("apns-token-a")},
			[]string{"apns-token-a"}, "", ""},
		{"webpush A then B leaves B", []PushRegistration{keyed("https://ntfy.sh/w1"), keyed("https://ntfy.sh/w2")},
			[]string{encodeKeyedEndpoint("https://ntfy.sh/w2", p256dh, auth)}, "webpush", webpushReplacedLine},
		{"unifiedpush A then B leaves B", []PushRegistration{up("https://ntfy.sh/u1"), up("https://ntfy.sh/u2")},
			[]string{"https://ntfy.sh/u2"}, "unifiedpush", unifiedpushReplacedLine},
	}
	ctx := context.Background()
	u := h.seedUser(t, "kim")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := h.st.Approvers().InsertDevice(ctx, store.ApproverDevice{UserID: u.ID, Name: "phone"})
			if err != nil {
				t.Fatalf("InsertDevice: %v", err)
			}
			var buf bytes.Buffer
			h.svc.log = slog.New(slog.NewJSONHandler(&buf, nil))
			for _, reg := range tc.regs {
				if err := h.svc.RegisterPush(ctx, d.ID, reg); err != nil {
					t.Fatalf("RegisterPush %s %s: %v", reg.Kind, reg.TokenOrEndpoint, err)
				}
			}

			targets, err := h.st.Approvers().ListPushTargets(ctx)
			if err != nil {
				t.Fatalf("ListPushTargets: %v", err)
			}
			var got []string
			for _, x := range targets {
				if x.DeviceID == d.ID {
					got = append(got, x.TokenOrEndpoint)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("routes = %q, want %q", got, tc.want)
			}

			var removals []map[string]any
			for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				if l == "" {
					continue
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(l), &m); err != nil {
					t.Fatalf("log line %q: %v", l, err)
				}
				if msg, _ := m["msg"].(string); strings.Contains(msg, "registration was removed") {
					removals = append(removals, m)
				}
			}
			if tc.line == "" {
				if len(removals) != 0 {
					t.Errorf("removal lines = %v, want none", removals)
				}
				return
			}
			if len(removals) != 1 {
				t.Fatalf("removal lines = %v, want exactly one", removals)
			}
			m := removals[0]
			if m["level"] != "INFO" || m["msg"] != tc.line || m["device"] != d.ID || m["kind"] != tc.kind || m["removed"] != float64(1) {
				t.Errorf("removal line = %v, want INFO %q with device %s, kind %s and removed 1", m, tc.line, d.ID, tc.kind)
			}
			if strings.Contains(buf.String(), "-token-") || strings.Contains(buf.String(), "ntfy.sh/") {
				t.Errorf("the log holds a device token or endpoint:\n%s", buf.String())
			}
		})
	}
}

// TestRegisterPushOnePerKind pins one push route per kind and device for all
// four kinds, through RegisterPush and DeletePush. A then B leaves B alone,
// and A again leaves A alone. A route of another kind on the same device is
// kept, the same kind on another device is untouched, and a DELETE of the
// replaced value changes nothing.
func TestRegisterPushOnePerKind(t *testing.T) {
	h := newHarness(t)
	attachPush(t, h, "ntfy.sh")
	h.svc.push.webpush = newTestWebPushSender(t, "", nil)
	uaPub, uaAuth := testSubscriptionKeys(t)
	p256dh := base64.RawURLEncoding.EncodeToString(uaPub)
	auth := base64.RawURLEncoding.EncodeToString(uaAuth)
	reg := func(kind, value string) PushRegistration {
		if kind == "webpush" {
			return PushRegistration{Kind: kind, TokenOrEndpoint: value, P256DH: p256dh, Auth: auth}
		}
		return PushRegistration{Kind: kind, TokenOrEndpoint: value}
	}
	stored := func(r PushRegistration) string {
		if r.P256DH != "" {
			return r.Kind + " " + encodeKeyedEndpoint(r.TokenOrEndpoint, r.P256DH, r.Auth)
		}
		return r.Kind + " " + r.TokenOrEndpoint
	}
	cases := []struct {
		kind, a, b string
		other      PushRegistration // a route of another kind on the same device
	}{
		{"apns", "apns-route-a", "apns-route-b", reg("fcm", "fcm-route-kept")},
		{"fcm", "fcm-route-a", "fcm-route-b", reg("apns", "apns-route-kept")},
		{"webpush", "https://ntfy.sh/web-a", "https://ntfy.sh/web-b", reg("unifiedpush", "https://ntfy.sh/up-kept")},
		{"unifiedpush", "https://ntfy.sh/up-a", "https://ntfy.sh/up-b", reg("webpush", "https://ntfy.sh/web-kept")},
	}
	ctx := context.Background()
	u := h.seedUser(t, "kim")
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			newDevice := func() string {
				d, err := h.st.Approvers().InsertDevice(ctx, store.ApproverDevice{UserID: u.ID, Name: "phone"})
				if err != nil {
					t.Fatalf("InsertDevice: %v", err)
				}
				return d.ID
			}
			register := func(deviceID string, r PushRegistration) {
				t.Helper()
				if err := h.svc.RegisterPush(ctx, deviceID, r); err != nil {
					t.Fatalf("RegisterPush %s %s: %v", r.Kind, r.TokenOrEndpoint, err)
				}
			}
			expect := func(step, deviceID string, want ...string) {
				t.Helper()
				targets, err := h.st.Approvers().ListPushTargets(ctx)
				if err != nil {
					t.Fatalf("ListPushTargets: %v", err)
				}
				var got []string
				for _, x := range targets {
					if x.DeviceID == deviceID {
						got = append(got, x.Kind+" "+x.TokenOrEndpoint)
					}
				}
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Fatalf("%s: routes = %q, want %q", step, got, want)
				}
			}
			a, b := reg(tc.kind, tc.a), reg(tc.kind, tc.b)
			phone, neighbour := newDevice(), newDevice()
			register(neighbour, a)
			register(phone, tc.other)

			register(phone, a)
			expect("A", phone, stored(tc.other), stored(a))
			register(phone, b)
			expect("A then B", phone, stored(tc.other), stored(b))
			register(phone, a)
			expect("A then B then A", phone, stored(tc.other), stored(a))
			if err := h.svc.DeletePush(ctx, phone, b); err != nil {
				t.Fatalf("DeletePush of the replaced value: %v", err)
			}
			expect("DELETE of the replaced value", phone, stored(tc.other), stored(a))
			expect("the other device", neighbour, stored(a))
		})
	}
}
