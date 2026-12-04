package server

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// graceEnv is one enrolled phone of kim and the key that signs for it.
type graceEnv struct {
	app      *App
	base     string
	kim      store.User
	deviceID string
	priv     *ecdsa.PrivateKey
}

// newGraceEnv enrolls a phone for kim over HTTP and answers the token of
// the enroll answer.
func newGraceEnv(t *testing.T) (graceEnv, string) {
	t.Helper()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	deviceID, tok, priv := enrollDeviceHTTP(t, app, base, kim.ID)
	return graceEnv{app: app, base: base, kim: kim, deviceID: deviceID, priv: priv}, tok
}

// decideBody seeds a request of requester that kim decides, binds a
// challenge for it to the device in the store, so that no request carries
// a token to fetch it, and answers the signed approval.
func (e graceEnv) decideBody(t *testing.T, requester string, renew bool) map[string]any {
	t.Helper()
	rec := seedApproval(t, e.app, requester, []string{"dev"})
	ch := "grace challenge of " + requester
	insertChallenge(t, e.app, e.deviceID, rec.ID, ch)
	ts := time.Now().Unix()
	body := decideBodyFor(rec.ID, "approve", ch, signApprover(t, e.priv, rec.ID, "approve", ch, ts), ts)
	if renew {
		body["renew_token"] = true
	}
	return body
}

// decide posts body with tok, asserts that the decision is recorded, and
// answers the fresh token, "" for none.
func (e graceEnv) decide(t *testing.T, tok string, body map[string]any) string {
	t.Helper()
	code, _, out := callJSON(t, "POST", e.base+"/v1/approver/decide", tok, body)
	if code != http.StatusOK || out["state"] != "approved" {
		t.Fatalf("decide = %d %v, want 200 with the state approved", code, out)
	}
	fresh, _ := out["device_token"].(string)
	_, expires := out["expires_in"]
	_, project := out["project"]
	if expires != (fresh != "") || project != (fresh != "") {
		t.Fatalf("decide = %v, want expires_in and project exactly when device_token is there", out)
	}
	return fresh
}

// decideRenew approves a new request of requester with tok, asks for a
// fresh token, and answers it, "" for none.
func (e graceEnv) decideRenew(t *testing.T, tok, requester string) string {
	t.Helper()
	return e.decide(t, tok, e.decideBody(t, requester, true))
}

// pending calls GET /v1/approver/pending with tok and asserts the answer:
// 200, or the refusal of a replaced token for 401.
func (e graceEnv) pending(t *testing.T, what, tok string, want int) {
	t.Helper()
	code, _, out := callJSON(t, "GET", e.base+"/v1/approver/pending", tok, nil)
	if want == http.StatusUnauthorized {
		requireSuperseded(t, what, code, out)
	} else if code != want {
		t.Fatalf("%s = %d %v, want %d", what, code, out, want)
	}
}

// rowTokens asserts the current and the replaced token the device row
// names, given as the tokens whose ids it must hold.
func (e graceEnv) rowTokens(t *testing.T, current, replaced string) {
	t.Helper()
	d, err := e.app.store.Approvers().GetDevice(context.Background(), e.deviceID)
	if err != nil || d.TokenID != tokenJTI(t, e.app, current) || d.PrevTokenID != tokenJTI(t, e.app, replaced) {
		t.Fatalf("the row names token %q and replaced %q, %v; want %q and %q",
			d.TokenID, d.PrevTokenID, err, tokenJTI(t, e.app, current), tokenJTI(t, e.app, replaced))
	}
}

// TestApproverGraceTokenRoutes pins that the token a refresh replaced opens
// every route that takes an approver token and writes no record, until one
// accepted request with the new token, on any of those routes, after which
// it is refused at once and its refusal writes its record.
func TestApproverGraceTokenRoutes(t *testing.T) {
	t.Parallel()
	push := map[string]any{"kind": "fcm", "token_or_endpoint": "tok-1"}
	cases := []struct {
		name, method, path string
		// body builds the request body for a call with tok.
		body func(t *testing.T, e graceEnv, tok, requester string) any
		want int
		// ends tries the new token's first use on this route as well. The
		// unenrollment removes the device, so it cannot.
		ends bool
	}{
		{name: "GET pending", method: "GET", path: "/v1/approver/pending", want: http.StatusOK, ends: true},
		{name: "GET history", method: "GET", path: "/v1/approver/history", want: http.StatusOK, ends: true},
		{name: "POST decide", method: "POST", path: "/v1/approver/decide", want: http.StatusOK, ends: true,
			body: func(t *testing.T, e graceEnv, _, requester string) any { return e.decideBody(t, requester, false) }},
		{name: "PUT push", method: "PUT", path: "/v1/approver/push", want: http.StatusOK, ends: true,
			body: func(*testing.T, graceEnv, string, string) any { return push }},
		{name: "DELETE push", method: "DELETE", path: "/v1/approver/push", want: http.StatusOK, ends: true,
			body: func(t *testing.T, e graceEnv, tok, _ string) any {
				if code := adminReq(t, "PUT", e.base+"/v1/approver/push", tok, push, nil); code != http.StatusOK {
					t.Fatalf("register push = %d", code)
				}
				return push
			}},
		{name: "DELETE enrollment", method: "DELETE", path: "/v1/approver/enrollment", want: http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, prev := newGraceEnv(t)
			current := mustRefresh(t, e.base, e.deviceID, e.priv)
			call := func(tok, requester string) (int, map[string]any) {
				var body any
				if tc.body != nil {
					body = tc.body(t, e, tok, requester)
				}
				code, _, out := callJSON(t, tc.method, e.base+tc.path, tok, body)
				return code, out
			}
			if code, out := call(prev, "u-first"); code != tc.want {
				t.Fatalf("%s with the previous token = %d %v, want %d", tc.name, code, out, tc.want)
			}
			if n := refusalRecords(t, e.app, supersededReason, e.deviceID, e.kim.ID); n != 0 {
				t.Fatalf("records of a replaced token after its accepted request = %d, want 0", n)
			}
			if !tc.ends {
				return
			}
			if code, out := call(current, "u-second"); code != tc.want {
				t.Fatalf("%s with the new token = %d %v, want %d", tc.name, code, out, tc.want)
			}
			e.pending(t, "pending with the previous token after the new one's first use", prev, http.StatusUnauthorized)
			if n := refusalRecords(t, e.app, supersededReason, e.deviceID, e.kim.ID); n != 1 {
				t.Fatalf("records of a replaced token after its refusal = %d, want 1", n)
			}
		})
	}
}

// TestApproverGraceTokenSuccession pins which tokens of a device open the
// approver routes around renewals whose answers are lost, and which
// decisions that ask for a fresh token get one: only those that carry the
// device's current token.
func TestApproverGraceTokenSuccession(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(*testing.T, graceEnv, string)
	}{
		{"after two refreshes whose answers are lost the token held before both works until the device shows the newest", func(t *testing.T, e graceEnv, t0 string) {
			t1 := mustRefresh(t, e.base, e.deviceID, e.priv)
			t2 := mustRefresh(t, e.base, e.deviceID, e.priv)
			e.rowTokens(t, t2, t0)
			e.pending(t, "pending with the token held before both refreshes", t0, http.StatusOK)
			e.pending(t, "pending with the newest token", t2, http.StatusOK)
			e.pending(t, "pending with the token held before after the newest one's first use", t0, http.StatusUnauthorized)
			e.pending(t, "pending with the first refresh's token", t1, http.StatusUnauthorized)
		}},
		{"a token two renewals back is refused once the device has shown a newer one", func(t *testing.T, e graceEnv, t0 string) {
			t1 := mustRefresh(t, e.base, e.deviceID, e.priv)
			e.pending(t, "pending with the first refresh's token", t1, http.StatusOK)
			t2 := mustRefresh(t, e.base, e.deviceID, e.priv)
			e.pending(t, "pending with the token two renewals back", t0, http.StatusUnauthorized)
			e.pending(t, "pending with the token the device showed last", t1, http.StatusOK)
			e.pending(t, "pending with the newest token", t2, http.StatusOK)
			e.pending(t, "pending with the replaced token after the newest one's first use", t1, http.StatusUnauthorized)
		}},
		{"after a decision whose answer is lost and a refresh whose answer is lost the token held before both works", func(t *testing.T, e graceEnv, t0 string) {
			if fresh := e.decideRenew(t, t0, "u-one"); fresh == "" {
				t.Fatal("the decision answered no token")
			}
			e.pending(t, "pending with the token held before after the lost decision answer", t0, http.StatusOK)
			t2 := mustRefresh(t, e.base, e.deviceID, e.priv)
			e.rowTokens(t, t2, t0)
			e.pending(t, "pending with the token held before both", t0, http.StatusOK)
		}},
		{"a decision with the replaced token is recorded, gets no token and ends no token", func(t *testing.T, e graceEnv, t0 string) {
			t1 := mustRefresh(t, e.base, e.deviceID, e.priv) // the answer never reaches the device
			if fresh := e.decideRenew(t, t0, "u-one"); fresh != "" {
				t.Fatalf("a decision with the replaced token answered a token")
			}
			e.rowTokens(t, t1, t0)
			e.pending(t, "pending with the bearer of the decision", t0, http.StatusOK)
			e.pending(t, "pending with the refresh's token", t1, http.StatusOK)
		}},
		{"a decision sent with a token that a decision sent with it replaced first gets no token, and the first one's token works", func(t *testing.T, e graceEnv, t0 string) {
			late := e.decideBody(t, "u-two", true) // signed and sent at once, held up on the network
			t1 := e.decideRenew(t, t0, "u-one")
			if t1 == "" {
				t.Fatal("the first decision answered no token")
			}
			if fresh := e.decide(t, t0, late); fresh != "" {
				t.Fatal("the late decision answered a token")
			}
			e.rowTokens(t, t1, t0)
			e.pending(t, "pending with the first decision's token", t1, http.StatusOK)
		}},
		{"a decision sent with the token a refresh replaced first gets no token, and both tokens work", func(t *testing.T, e graceEnv, t0 string) {
			late := e.decideBody(t, "u-one", true)
			t1 := mustRefresh(t, e.base, e.deviceID, e.priv)
			if fresh := e.decide(t, t0, late); fresh != "" {
				t.Fatal("the late decision answered a token")
			}
			e.pending(t, "pending with the decision's bearer", t0, http.StatusOK)
			e.pending(t, "pending with the refresh's token", t1, http.StatusOK)
		}},
		{"a 426 to the current token of an outdated app does not end the grace", func(t *testing.T, e graceEnv, t0 string) {
			t1 := mustRefresh(t, e.base, e.deviceID, e.priv)
			if code, _, out := appCall(t, "GET", e.base+"/v1/approver/pending", t1, appBuild("1"), nil); code != http.StatusUpgradeRequired {
				t.Fatalf("pending with the current token and build 1 = %d %v, want 426", code, out)
			}
			e.pending(t, "pending with the replaced token after the 426", t0, http.StatusOK)
			e.pending(t, "pending with the current token", t1, http.StatusOK)
			e.pending(t, "pending with the replaced token after the current one's first use", t0, http.StatusUnauthorized)
		}},
		// The one case the grace leaves to the key: a token the device
		// received and never used, then a renewal whose answer is lost.
		{"a new token never used and a lost refresh answer leave a refused token, and the key renews it", func(t *testing.T, e graceEnv, t0 string) {
			t1 := e.decideRenew(t, t0, "u-one")
			if t1 == "" {
				t.Fatal("the decision answered no token")
			}
			mustRefresh(t, e.base, e.deviceID, e.priv) // the answer never reaches the device
			e.pending(t, "pending with the token received and never used", t1, http.StatusUnauthorized)
			e.pending(t, "pending with the token of the renewal by key", mustRefresh(t, e.base, e.deviceID, e.priv), http.StatusOK)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, t0 := newGraceEnv(t)
			tc.run(t, e, t0)
		})
	}
}

// newLegacyGraceEnv is newGraceEnv for a device enrolled by an older
// strazad, whose row names no current token.
func newLegacyGraceEnv(t *testing.T) (graceEnv, string) {
	t.Helper()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	priv, deviceID, tok := enrollApprover(t, app, kim.ID)
	if got := deviceTokenID(t, app, deviceID); got != "" {
		t.Fatalf("a row enrolled through the service names token %q, want none", got)
	}
	return graceEnv{app: app, base: base, kim: kim, deviceID: deviceID, priv: priv}, tok
}

// TestApproverGraceNoCurrentToken pins that a device whose row names no
// current token, as a device enrolled by an older strazad has, gets a fresh
// token from its first decision that asks for one. The row then names that
// token, with the decision's bearer as the replaced one, which works until
// the device uses the fresh token.
func TestApproverGraceNoCurrentToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(*testing.T, graceEnv, string)
	}{
		{"a decision with renew_token returns a token, and the bearer works until the device uses it", func(t *testing.T, e graceEnv, t0 string) {
			t1 := e.decideRenew(t, t0, "u-one")
			if t1 == "" {
				t.Fatal("the decision answered no token")
			}
			e.rowTokens(t, t1, t0)
			e.pending(t, "pending with the bearer of the decision", t0, http.StatusOK)
			e.pending(t, "pending with the fresh token", t1, http.StatusOK)
			e.pending(t, "pending with the bearer after the fresh token's first use", t0, http.StatusUnauthorized)
		}},
		{"a decision without renew_token leaves the row naming no token", func(t *testing.T, e graceEnv, t0 string) {
			if fresh := e.decide(t, t0, e.decideBody(t, "u-one", false)); fresh != "" {
				t.Fatal("a decision without renew_token answered a token")
			}
			if got := deviceTokenID(t, e.app, e.deviceID); got != "" {
				t.Fatalf("the row names token %q, want none", got)
			}
			e.pending(t, "pending with the bearer", t0, http.StatusOK)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, t0 := newLegacyGraceEnv(t)
			tc.run(t, e, t0)
		})
	}
}

// TestApproverGraceDecisionsAtOnce pins that two or three decisions that
// ask for a fresh token with the current token at the same moment all
// answer 200 and exactly one carries a token, and that whichever answer the
// device reads first it holds a token that works: its bearer until it
// reads the answer with the token, and that token from then on. It also
// pins the case where the answer with the token is lost. A row that names
// no current token gives exactly one token as well.
func TestApproverGraceDecisionsAtOnce(t *testing.T) {
	t.Parallel()
	for _, n := range []int{2, 3} {
		for _, legacy := range []bool{false, true} {
			name := fmt.Sprintf("%d decisions", n)
			newEnv := newGraceEnv
			if legacy {
				name, newEnv = name+" on a row that names no token", newLegacyGraceEnv
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				e, t0 := newEnv(t)
				var wg sync.WaitGroup
				codes, fresh := make([]int, n), make([]string, n)
				start := make(chan struct{})
				for i := 0; i < n; i++ {
					body := e.decideBody(t, fmt.Sprintf("u-at-once-%d", i), true)
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						var out map[string]any
						codes[i], _, out = callJSON(t, "POST", e.base+"/v1/approver/decide", t0, body)
						fresh[i], _ = out["device_token"].(string)
					}()
				}
				close(start)
				wg.Wait()
				tn, tokens := "", 0
				for i := range codes {
					if codes[i] != http.StatusOK {
						t.Fatalf("decisions = %v, want all 200", codes)
					}
					if fresh[i] != "" {
						tn, tokens = fresh[i], tokens+1
					}
				}
				if tokens != 1 {
					t.Fatalf("decisions answered %d tokens, want exactly 1", tokens)
				}
				e.pending(t, "pending with the bearer before the answer with the token", t0, http.StatusOK)
				e.pending(t, "pending with the token of the decision", tn, http.StatusOK)
				e.pending(t, "pending with the bearer after the token's first use", t0, http.StatusUnauthorized)
			})
		}
	}
}

// TestApproverGraceClearFails pins that a request with the current token
// whose end of the previous token's grace cannot be written is answered as
// usual and logs the failure, and that the previous token is then still
// accepted until a later request with the current token ends its grace.
func TestApproverGraceClearFails(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, base, fs := testAppFaultLog(t, log)
	kim := seedIdentity(t, app)
	deviceID, t0, priv := enrollDeviceHTTP(t, app, base, kim.ID)
	t1 := mustRefresh(t, base, deviceID, priv)
	e := graceEnv{app: app, base: base}
	fs.arm("approvers.clearprev", errors.New("clear failed"))
	e.pending(t, "pending with the current token while the clear fails", t1, http.StatusOK)
	fs.disarm()
	if n := strings.Count(buf.String(), approverGraceNotEndedLog); n != 1 {
		t.Fatalf("log lines %q = %d, want 1: %s", approverGraceNotEndedLog, n, buf.String())
	}
	e.pending(t, "pending with the previous token after the failed clear", t0, http.StatusOK)
	e.pending(t, "pending with the current token", t1, http.StatusOK)
	e.pending(t, "pending with the previous token after the clear", t0, http.StatusUnauthorized)
}
