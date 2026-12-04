package approval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// traceSecrets are the strings no push trace line may carry: the device
// token and endpoint path of the test routes, the stored subscription key
// marker, the relay deployment token and the FCM bearer of the fakes.
var traceSecrets = []string{"DEVICE-SECRET", "/push/", "p256dh", "wpt_test1", "ya29.test-bearer"}

func traceTarget(kind, tokenOrEndpoint string) store.ApproverPushTarget {
	return store.ApproverPushTarget{
		ApproverPush: store.ApproverPush{DeviceID: "apd_trace", Kind: kind, TokenOrEndpoint: tokenOrEndpoint},
		UserID:       "u-trace",
	}
}

func statusServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestPushSentLine pins one trace line per send on each of the five lanes:
// an accepted send writes exactly one sent line, a failed send exactly one
// failure line, both with the approval, the push, the device and the person,
// and no line carries a device token, an endpoint path or a relay token.
func TestPushSentLine(t *testing.T) {
	cases := []struct {
		name    string
		push    string
		via     string
		failMsg string
		// build wires the lane into p, answering the route and the apns_id
		// the line must carry ("" means none), read after the send.
		build func(t *testing.T, fail bool, p *pushDelivery) (store.ApproverPushTarget, func() string)
	}{
		{"relay apns with apns_id", pushKindDecide, "relay", "approval push: relay send failed",
			func(t *testing.T, fail bool, p *pushDelivery) (store.ApproverPushTarget, func() string) {
				rs := newRelayTestServer(t)
				rs.pushResponse = map[string]any{"delivered": true, "downstream_status": 200, "apns_id": "APNS-ID-ONE"}
				want := "APNS-ID-ONE"
				if fail {
					rs.pushResponse = map[string]any{"delivered": false, "downstream_status": 429,
						"reason": "TooManyProviderTokenUpdates", "apns_id": "APNS-ID-TWO"}
					want = "APNS-ID-TWO"
				}
				r, err := newRelaySender(testRelayCfg(t, rs.srv.URL), &http.Client{Timeout: pushTimeout}, discardLog())
				if err != nil {
					t.Fatal(err)
				}
				p.relay = r
				return traceTarget("apns", "DEVICE-SECRET"), func() string { return want }
			}},
		{"relay fcm without apns_id", pushKindDecide, "relay", "approval push: relay send failed",
			func(t *testing.T, fail bool, p *pushDelivery) (store.ApproverPushTarget, func() string) {
				rs := newRelayTestServer(t)
				if fail {
					rs.pushStatus = http.StatusBadGateway
				}
				r, err := newRelaySender(testRelayCfg(t, rs.srv.URL), &http.Client{Timeout: pushTimeout}, discardLog())
				if err != nil {
					t.Fatal(err)
				}
				p.relay = r
				return traceTarget("fcm", "DEVICE-SECRET"), func() string { return "" }
			}},
		{"direct apns", pushKindDecide, "apns", "approval push: apns send failed",
			func(t *testing.T, fail bool, p *pushDelivery) (store.ApproverPushTarget, func() string) {
				srv, ch := newAPNSTestServer(t, func(_ int, w http.ResponseWriter) {
					if fail {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write([]byte(`{"reason":"InternalServerError"}`))
						return
					}
					w.WriteHeader(http.StatusOK)
				})
				s := newTestAPNSSender(t)
				attachAPNSServer(s, srv)
				p.apns = s
				return traceTarget("apns", "DEVICE-SECRET"), func() string {
					select {
					case c := <-ch:
						return c.header.Get("apns-id")
					default:
						t.Fatal("the APNs fake saw no request")
						return ""
					}
				}
			}},
		{"direct fcm", pushKindDecide, "fcm", "approval push: fcm send failed",
			func(t *testing.T, fail bool, p *pushDelivery) (store.ApproverPushTarget, func() string) {
				fs := newFCMTestServer(t)
				saPath, _ := writeServiceAccount(t, fs.srv.URL+"/token")
				f, err := newFCMSender(config.FCMPush{Enabled: true, ServiceAccountFile: saPath, ProjectID: "straza-proj"},
					&http.Client{Timeout: pushTimeout})
				if err != nil {
					t.Fatal(err)
				}
				f.sendEndpoint = fs.srv.URL + "/send"
				if fail {
					f.sendEndpoint = statusServer(t, http.StatusInternalServerError).URL
				}
				p.fcm = f
				return traceTarget("fcm", "DEVICE-SECRET"), func() string { return "" }
			}},
		{"keyed webpush", pushKindDecide, "webpush", "approval push: webpush send failed",
			func(t *testing.T, fail bool, p *pushDelivery) (store.ApproverPushTarget, func() string) {
				status := http.StatusCreated
				if fail {
					status = http.StatusInternalServerError
				}
				srv, _ := newCaptureServer(t, status)
				p.httpc = srv.Client()
				p.allowedHosts = map[string]struct{}{"127.0.0.1": {}}
				p.webpush = newTestWebPushSender(t, "", nil)
				uaPub, uaAuth := testSubscriptionKeys(t)
				ep := encodeKeyedEndpoint(srv.URL+"/push/DEVICE-SECRET",
					base64.RawURLEncoding.EncodeToString(uaPub), base64.RawURLEncoding.EncodeToString(uaAuth))
				return traceTarget("webpush", ep), func() string { return "" }
			}},
		{"legacy unifiedpush", pushKindStatus, "unifiedpush", "approval push: unifiedpush send failed",
			func(t *testing.T, fail bool, p *pushDelivery) (store.ApproverPushTarget, func() string) {
				status := http.StatusOK
				if fail {
					status = http.StatusInternalServerError
				}
				srv, _ := newCaptureServer(t, status)
				p.httpc = srv.Client()
				p.allowedHosts = map[string]struct{}{"127.0.0.1": {}}
				return traceTarget("unifiedpush", srv.URL+"/push/DEVICE-SECRET"), func() string { return "" }
			}},
	}
	for _, c := range cases {
		for _, fail := range []bool{false, true} {
			name := c.name + " sent"
			if fail {
				name = c.name + " failed"
			}
			t.Run(name, func(t *testing.T) {
				logs := &traceLog{}
				p := &pushDelivery{svc: &Service{now: time.Now}, log: logs.logger(),
					httpc: &http.Client{Timeout: pushTimeout}}
				reg, apnsID := c.build(t, fail, p)
				err := p.sendOne(reg, c.push, "apr-trace", time.Now().Add(time.Minute))

				sent := logs.lines(t, "approval push: sent")
				warns := logs.atLevel(t, "WARN")
				var line map[string]any
				switch {
				case !fail && (err != nil || len(sent) != 1 || len(warns) != 0):
					t.Fatalf("err = %v, sent lines %d, warn lines %d, want nil, 1, 0:\n%s", err, len(sent), len(warns), logs.String())
				case fail && (err == nil || len(sent) != 0 || len(warns) != 1):
					t.Fatalf("err = %v, sent lines %d, warn lines %d, want an error, 0, 1:\n%s", err, len(sent), len(warns), logs.String())
				case fail:
					line = warns[0]
					if line["msg"] != c.failMsg {
						t.Errorf("failure line = %q, want %q", line["msg"], c.failMsg)
					}
					if s, _ := line["err"].(string); s == "" {
						t.Errorf("failure line has no err: %v", line)
					}
				default:
					line = sent[0]
					if line["level"] != "INFO" {
						t.Errorf("sent line level = %v, want INFO", line["level"])
					}
				}
				want := map[string]string{"id": "apr-trace", "push": c.push, "device": reg.DeviceID,
					"user": reg.UserID, "kind": reg.Kind, "via": c.via}
				for k, v := range want {
					if line[k] != v {
						t.Errorf("%s = %v, want %q in %v", k, line[k], v, line)
					}
				}
				gotID, _ := line["apns_id"].(string)
				if wantID := apnsID(); gotID != wantID {
					t.Errorf("apns_id = %q, want %q", gotID, wantID)
				}
				for _, s := range traceSecrets {
					if strings.Contains(logs.String(), s) {
						t.Errorf("a log line carries %q:\n%s", s, logs.String())
					}
				}
			})
		}
	}
}

// TestPushNoSenderWarns pins that an apns or fcm route which no sender can
// serve is a Warn that names the fix, once per route.
func TestPushNoSenderWarns(t *testing.T) {
	cases := []struct{ kind, msg string }{
		{"apns", "approval push: an apns route exists, but strazad has no APNs key and the relay is off, so this device is not notified. Turn on approval.push.relay or set approval.push.apns.keyFile"},
		{"fcm", "approval push: an fcm route exists, but strazad has no Firebase sender and the relay is off, so this device is not notified. Turn on approval.push.relay or set approval.push.fcm"},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			logs := &traceLog{}
			p := &pushDelivery{svc: &Service{now: time.Now}, log: logs.logger()}
			reg := traceTarget(c.kind, "DEVICE-SECRET")
			p.deliverOne(reg, pushKindDecide, "apr-nosender", time.Time{})
			warns := logs.atLevel(t, "WARN")
			if len(warns) != 1 {
				t.Fatalf("warn lines = %d, want 1:\n%s", len(warns), logs.String())
			}
			w := warns[0]
			if w["msg"] != c.msg {
				t.Errorf("msg = %q, want %q", w["msg"], c.msg)
			}
			if msg, _ := w["msg"].(string); !strings.Contains(msg, "approval.push.relay") {
				t.Errorf("msg = %q, want it to name approval.push.relay", msg)
			}
			if w["id"] != "apr-nosender" || w["device"] != reg.DeviceID {
				t.Errorf("line = %v, want id apr-nosender and device %s", w, reg.DeviceID)
			}
			if strings.Contains(logs.String(), "DEVICE-SECRET") {
				t.Errorf("a log line carries the device token:\n%s", logs.String())
			}
		})
	}
}

// TestPushAnnounceSummary pins the one announced line per decide request and
// the reasons behind each skipped person. nova requests and holds the role,
// kim holds the role, mallory holds none and robot is an agent with the role.
// A gone user was deleted and kept an approver device, which is a skip. A
// store fault on a user read skips the user too and counts in lookup_failed.
func TestPushAnnounceSummary(t *testing.T) {
	const (
		agent     = "agent or service account"
		requester = "requester, and the request is not self-approvable"
		confirm   = "confirm request of another person"
		notInPool = "not in the decide pool"
		deleted   = "person deleted"
	)
	roles := []string{"sec-approvers"}
	cases := []struct {
		name     string
		trigger  string
		rec      Record   // UserID is filled with nova's id
		gone     int      // people deleted while their approver device stays
		faulted  []string // usernames whose user read fails with a store fault
		eligible int
		failed   int
		skips    map[string]string // username to reason
	}{
		{"non-self record", "created", Record{ID: "apr-a", RuleID: "rule-a", ApproverRoles: roles}, 0, nil, 1, 0,
			map[string]string{"nova": requester, "mallory": notInPool, "robot": agent}},
		{"self-approval record", "created", Record{ID: "apr-b", RuleID: "rule-b", ApproverRoles: roles, SelfApproval: true}, 0, nil, 2, 0,
			map[string]string{"mallory": notInPool, "robot": agent}},
		{"confirm record", "created", Record{ID: "apr-c", RuleID: "rule-c", Mode: policy.ModeConfirm}, 0, nil, 1, 0,
			map[string]string{"kim": confirm, "mallory": confirm, "robot": agent}},
		{"reminder of a non-self record", "reminder", Record{ID: "apr-d", RuleID: "rule-d", ApproverRoles: roles}, 0, nil, 1, 0,
			map[string]string{"nova": requester, "mallory": notInPool, "robot": agent}},
		{"a user whose row is gone", "created", Record{ID: "apr-e", RuleID: "rule-e", ApproverRoles: roles}, 1, nil, 1, 0,
			map[string]string{"nova": requester, "mallory": notInPool, "robot": agent, "gone-0": deleted}},
		{"two users whose rows are gone", "created", Record{ID: "apr-f", RuleID: "rule-f", ApproverRoles: roles}, 2, nil, 1, 0,
			map[string]string{"nova": requester, "mallory": notInPool, "robot": agent, "gone-0": deleted, "gone-1": deleted}},
		{"a store fault on one user", "created", Record{ID: "apr-g", RuleID: "rule-g", ApproverRoles: roles}, 0, []string{"mallory"}, 1, 1,
			map[string]string{"nova": requester, "robot": agent}},
		{"a store fault on two users", "created", Record{ID: "apr-h", RuleID: "rule-h", ApproverRoles: roles}, 0, []string{"mallory", "kim"}, 0, 2,
			map[string]string{"nova": requester, "robot": agent}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			rec := attachPush(t, h)
			logs := &traceLog{}
			h.svc.push.log = logs.logger()
			ids := map[string]string{}
			for _, u := range []store.User{
				h.seedUser(t, "nova", roles...), h.seedUser(t, "kim", roles...),
				h.seedUser(t, "mallory"), h.seedNHI(t, "robot", roles...),
			} {
				ids[u.ID] = u.Username
				h.seedPushDevice(t, u.ID, "unifiedpush", "https://ntfy.sh/"+u.Username)
			}
			for i := range c.gone {
				u := h.seedUser(t, fmt.Sprintf("gone-%d", i), roles...)
				ids[u.ID] = u.Username
				h.seedPushDevice(t, u.ID, "unifiedpush", "https://ntfy.sh/"+u.Username)
				if _, err := h.st.Users().SoftDelete(context.Background(), u.ID, nil); err != nil {
					t.Fatalf("SoftDelete: %v", err)
				}
			}
			fault := &userFaultStore{Store: h.st, ids: map[string]bool{}, err: pgDown}
			r := c.rec
			for id, name := range ids {
				if name == "nova" {
					r.UserID = id
				}
				for _, f := range c.faulted {
					fault.ids[id] = fault.ids[id] || name == f
				}
			}
			h.svc.st = fault
			if c.trigger == "reminder" {
				h.svc.push.reminder(r)
			} else {
				h.svc.push.created(r)
			}
			routes := len(drainNow(rec))

			all := logs.all(t)
			if len(all) == 0 || all[len(all)-1]["msg"] != "approval push decide: announced" {
				t.Fatalf("the request does not end with the announced line:\n%s", logs.String())
			}
			announced := logs.lines(t, "approval push decide: announced")
			if len(announced) != 1 {
				t.Fatalf("announced lines = %d, want 1:\n%s", len(announced), logs.String())
			}
			a := announced[0]
			want := map[string]any{"level": "INFO", "id": r.ID, "rule": r.RuleID, "trigger": c.trigger,
				"users_with_route": float64(4 + c.gone), "eligible": float64(c.eligible),
				"routes": float64(c.eligible), "lookup_failed": float64(c.failed)}
			for k, v := range want {
				if a[k] != v {
					t.Errorf("%s = %v, want %v in %v", k, a[k], v, a)
				}
			}
			if routes != c.eligible {
				t.Errorf("routes pushed = %d, want %d", routes, c.eligible)
			}

			skipped := logs.lines(t, "approval push decide: user skipped")
			got := map[string]string{}
			for _, s := range skipped {
				if s["level"] != "DEBUG" || s["id"] != r.ID {
					t.Errorf("skip line = %v, want DEBUG with id %s", s, r.ID)
				}
				user, _ := s["user"].(string)
				reason, _ := s["reason"].(string)
				got[ids[user]] = reason
			}
			if len(skipped) != len(c.skips) || fmt.Sprint(got) != fmt.Sprint(c.skips) {
				t.Errorf("skips = %v (%d lines), want %v", got, len(skipped), c.skips)
			}

			failed := logs.lines(t, "approval push decide: strazad could not read some people, so they get no push for this request. Check that the database answers")
			wantFailed := 0
			if c.failed > 0 {
				wantFailed = 1
			}
			if len(failed) != wantFailed {
				t.Fatalf("lookup Warn lines = %d, want %d:\n%s", len(failed), wantFailed, logs.String())
			}
			if wantFailed == 1 {
				f := failed[0]
				if f["level"] != "WARN" || f["id"] != r.ID || f["failed"] != float64(c.failed) {
					t.Errorf("lookup Warn = %v, want WARN, id %s, failed %d", f, r.ID, c.failed)
				}
				if s, _ := f["err"].(string); s == "" {
					t.Errorf("lookup Warn has no err: %v", f)
				}
			}
		})
	}
}

// userFaultStore fails the user read of the ids in ids with err, a store fault
// that hits some people of one request and not others.
type userFaultStore struct {
	store.Store
	ids map[string]bool
	err error
}

func (f *userFaultStore) Users() store.UserRepo {
	return userFaultUsers{UserRepo: f.Store.Users(), ids: f.ids, err: f.err}
}

type userFaultUsers struct {
	store.UserRepo
	ids map[string]bool
	err error
}

func (u userFaultUsers) GetByID(ctx context.Context, id string) (store.User, error) {
	if u.ids[id] {
		return store.User{}, u.err
	}
	return u.UserRepo.GetByID(ctx, id)
}

// traceLog captures a logger's JSON lines so a test can assert the fields of
// the push trace lines. Safe for the sender goroutines that log into it.
type traceLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *traceLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(b)
}

func (l *traceLog) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (l *traceLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// all answers every captured line, parsed, in the order written.
func (l *traceLog) all(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(l.String()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line is not JSON: %v: %s", err, sc.Text())
		}
		out = append(out, m)
	}
	return out
}

// lines answers the captured lines whose message is msg.
func (l *traceLog) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range l.all(t) {
		if m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}

// atLevel answers the captured lines at level, such as "WARN".
func (l *traceLog) atLevel(t *testing.T, level string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range l.all(t) {
		if m["level"] == level {
			out = append(out, m)
		}
	}
	return out
}
