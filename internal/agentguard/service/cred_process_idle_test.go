package service

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// idleHour lets three windows sit unused and then sends, for a simulated hour,
// the list each of their bridges sends every ten minutes. send is one such
// request for a process. It returns the check-ins strazad accepted in the hour.
func idleHour(t *testing.T, r *credRig, send func(process string)) int {
	t.Helper()
	for i, p := range []string{p1, p2, p3} {
		r.play(t, "start w"+string(rune('1'+i))+" by "+p)
	}
	r.clock.Advance(10 * time.Minute)
	before, _ := r.checkins()
	for range 6 {
		for _, p := range []string{p1, p2, p3} {
			send(p)
			r.clock.Advance(30 * time.Second)
		}
		r.clock.Advance(9 * time.Minute)
	}
	after, _ := r.checkins()
	return after - before
}

// TestIdleWindowsCheckNothingIn pins what three windows that nobody uses cost
// in an hour. The periodic lists of their bridges check in nothing and reach
// strazad with nothing, where the same requests as calls would check in 18
// times. Bridges that no window names share one session of their own, which
// their lists renew as before.
func TestIdleWindowsCheckNothingIn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		periodic bool
		named    bool // the bridge names its process
		checkins int
		status   int
	}{
		{"periodic lists", true, true, 0, http.StatusNoContent},
		{"the same requests as calls", false, true, 18, http.StatusOK},
		{"periodic lists of bridges with no window", true, false, 6, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			got := idleHour(t, r, func(process string) {
				if !tc.named {
					process = ""
				}
				w := r.bridgeSends("claude-code", process, tc.periodic, strings.NewReader("{}"))
				if idle := w.Header().Get(localapi.HeaderIdle) != ""; w.Code != tc.status || idle != (tc.status == http.StatusNoContent) || idle && w.Body.Len() != 0 {
					t.Fatalf("a list answered %d, idle %v, %q", w.Code, idle, w.Body.String())
				}
			})
			if got != tc.checkins {
				t.Errorf("the hour cost %d check-ins, want %d", got, tc.checkins)
			}
			if tc.checkins == 0 && len(r.srv.gateway.calls) != 0 {
				t.Errorf("%d lists of idle windows reached strazad", len(r.srv.gateway.calls))
			}
			for _, line := range r.logs.messages() {
				if strings.Contains(line, "refusal") {
					t.Errorf("the service logged %q for a list nobody asked for", line)
				}
			}
		})
	}
}

// TestPeriodicListRenewsNothing pins that what the bridge sends by itself uses
// its window's session as it is: a list nobody asked for, the notice stream it
// opens again and the end of its gateway session. None of them renews a
// session that lapsed, runs out soon or is refused by strazad, so a window
// whose revoke this machine did not hear of does not start again by itself.
// The next call of the agent renews it. A revoked window answers its refusal.
func TestPeriodicListRenewsNothing(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		t.Run(method, func(t *testing.T) { periodicRenewsNothing(t, method) })
	}
}

func periodicRenewsNothing(t *testing.T, method string) {
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, r *credRig)
		status int
		after  int // the status of the agent's next call
		renews bool
	}{
		{"a live window", func(*testing.T, *credRig) {}, http.StatusOK, http.StatusOK, false},
		{"a window that runs out soon", func(_ *testing.T, r *credRig) { r.clock.Advance(tokenLife - 20*time.Second) },
			http.StatusOK, http.StatusOK, true},
		{"a lapsed window", func(t *testing.T, r *credRig) { r.play(t, "lapse") }, http.StatusNoContent, http.StatusOK, true},
		{"a lapsed window that strazad revoked since", func(t *testing.T, r *credRig) { r.play(t, "lapse"); r.srv.expireSessions() },
			http.StatusNoContent, http.StatusOK, true},
		{"a live window whose token strazad refuses", func(_ *testing.T, r *credRig) { r.srv.expireSessions() },
			http.StatusUnauthorized, http.StatusOK, true},
		{"a revoked window", func(t *testing.T, r *credRig) { r.play(t, "revoke w1") }, http.StatusForbidden, http.StatusForbidden, false},
		{"a revoked window that lapsed since", func(t *testing.T, r *credRig) { r.play(t, "revoke w1"); r.play(t, "lapse") },
			http.StatusForbidden, http.StatusForbidden, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			r.play(t, "start w1 by "+p1)
			tc.before(t, r)
			windows, refreshes := r.windows(alice), r.refreshesSent()
			_, checkins := r.checkins()
			for range 3 {
				w := r.bridgeAsks(method, "claude-code", p1, true, strings.NewReader(""))
				if w.Code != tc.status {
					t.Fatalf("the list answered %d %s, want %d", w.Code, w.Body.String(), tc.status)
				}
				if tc.status == http.StatusForbidden && refusalOf(t, w) != bridgeRefusal {
					t.Errorf("the list of a revoked window reads %s", w.Body.String())
				}
			}
			if now := r.windows(alice); !maps.Equal(now, windows) || r.refreshesSent() != refreshes {
				t.Errorf("the lists left the windows as %v after %d renewals, want them untouched as %v", now, r.refreshesSent()-refreshes, windows)
			}
			if _, n := r.checkins(); n != checkins || len(r.s.Status(alice).Sessions) != 1 {
				t.Errorf("the lists sent %d check-ins and left %d sessions, want none and the window alone", n-checkins, len(r.s.Status(alice).Sessions))
			}
			if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != tc.after {
				t.Fatalf("the agent's next call answered %d %s, want %d", w.Code, w.Body.String(), tc.after)
			}
			if now := r.windows(alice); maps.Equal(now, windows) == tc.renews {
				t.Errorf("the agent's next call left the window as %v from %v, want it renewed: %v", now, windows, tc.renews)
			}
			if tc.after == http.StatusOK {
				if w := r.bridgeAsks(method, "claude-code", p1, true, strings.NewReader("")); w.Code != http.StatusOK {
					t.Errorf("the list after the call answered %d, want 200", w.Code)
				}
			}
		})
	}
}

// TestBridgeStartWhoseRenewalFails pins the start of a bridge on a lapsed
// window that strazad does not renew. The start answers the failure, and never
// the session that is over. When strazad was too busy or gave no answer, its
// status is one after which the bridge waits and tries again. That includes
// something in front of strazad that answers for it, in whatever text. Once
// strazad answers, the next start goes through. A refusal of strazad keeps the
// status that ends the bridge. A session that is still valid is used all the
// same.
func TestBridgeStartWhoseRenewalFails(t *testing.T) {
	const (
		outOfReach = "Straza could not check in with the server at "
		noReason   = "The server answered this machine's check-in with HTTP "
		failed     = "The server could not start this session and answered HTTP "
	)
	away := func(h http.HandlerFunc) func(*credRig) {
		return func(r *credRig) { r.srv.with(func() { r.srv.lanes.away = h }) }
	}
	answers := func(status int, body string) func(*credRig) {
		return away(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		})
	}
	const page = "<html><body>try later</body></html>"
	for _, tc := range []struct {
		name   string
		steps  []string
		fault  func(r *credRig)
		status int
		says   string
		heals  bool
	}{
		{name: "strazad is too busy", steps: []string{"lapse"}, fault: func(r *credRig) {
			r.srv.with(func() { r.srv.lanes.checkinFail = http.StatusTooManyRequests })
		}, status: http.StatusTooManyRequests, says: "Straza: too many requests in flight.", heals: true},
		{name: "strazad fails", steps: []string{"lapse"}, fault: func(r *credRig) {
			r.srv.with(func() { r.srv.lanes.checkinFail = http.StatusInternalServerError })
		}, status: http.StatusBadGateway, says: "The server could not start this session and answered HTTP 500", heals: true},
		{name: "strazad cannot reach its database", steps: []string{"lapse"}, fault: func(r *credRig) {
			r.srv.with(func() { r.srv.lanes.checkinFail = http.StatusServiceUnavailable })
		}, status: http.StatusServiceUnavailable, says: failed + "503: Straza: ", heals: true},
		{name: "strazad is out of reach", steps: []string{"lapse"}, fault: func(r *credRig) { r.srv.srv.Close() },
			status: http.StatusServiceUnavailable, says: outOfReach},
		{name: "the connection closes at once", steps: []string{"lapse"}, fault: away(func(w http.ResponseWriter, _ *http.Request) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}), status: http.StatusServiceUnavailable, says: outOfReach, heals: true},
		{name: "nobody answers", steps: []string{"lapse"}, fault: func(r *credRig) {
			r.s.checkinTimeout = 200 * time.Millisecond
			away(func(_ http.ResponseWriter, req *http.Request) {
				_, _ = io.Copy(io.Discard, req.Body)
				<-req.Context().Done()
			})(r)
		}, status: http.StatusServiceUnavailable, says: outOfReach, heals: true},
		{name: "a proxy answers 502", steps: []string{"lapse"}, fault: answers(http.StatusBadGateway, page),
			status: http.StatusServiceUnavailable, says: noReason + "502", heals: true},
		{name: "a proxy answers 503", steps: []string{"lapse"}, fault: answers(http.StatusServiceUnavailable, page),
			status: http.StatusServiceUnavailable, says: noReason + "503", heals: true},
		{name: "a proxy answers 504 with no body", steps: []string{"lapse"}, fault: answers(http.StatusGatewayTimeout, ""),
			status: http.StatusServiceUnavailable, says: noReason + "504", heals: true},
		{name: "Cloudflare answers 521", steps: []string{"lapse"}, fault: answers(521, page),
			status: http.StatusServiceUnavailable, says: noReason + "521", heals: true},
		{name: "Cloudflare answers 524 with no body", steps: []string{"lapse"}, fault: answers(524, ""),
			status: http.StatusServiceUnavailable, says: noReason + "524", heals: true},
		{name: "Cloudflare answers 530 in JSON", steps: []string{"lapse"}, fault: answers(530, `{"error":"origin down"}`),
			status: http.StatusServiceUnavailable, says: failed + "530: origin down.", heals: true},
		{name: "a proxy answers 501", steps: []string{"lapse"}, fault: answers(http.StatusNotImplemented, page),
			status: http.StatusBadGateway, says: noReason + "501", heals: true},
		{name: "a proxy answers 499", steps: []string{"lapse"}, fault: answers(499, page),
			status: http.StatusBadGateway, says: noReason + "499", heals: true},
		{name: "a proxy answers 503 in JSON", steps: []string{"lapse"}, fault: answers(http.StatusServiceUnavailable, `{"error":"no healthy upstream"}`),
			status: http.StatusServiceUnavailable, says: failed + "503: no healthy upstream.", heals: true},
		{name: "a proxy is too busy", steps: []string{"lapse"}, fault: answers(http.StatusTooManyRequests, page),
			status: http.StatusServiceUnavailable, says: noReason + "429", heals: true},
		{name: "a proxy gave up waiting", steps: []string{"lapse"}, fault: answers(http.StatusRequestTimeout, ""),
			status: http.StatusServiceUnavailable, says: noReason + "408", heals: true},
		{name: "a proxy fails with a 500 page", steps: []string{"lapse"}, fault: answers(http.StatusInternalServerError, page),
			status: http.StatusBadGateway, says: noReason + "500", heals: true},
		{name: "a 404 page", steps: []string{"lapse"}, fault: answers(http.StatusNotFound, page),
			status: http.StatusBadGateway, says: noReason + "404", heals: true},
		{name: "strazad refuses the user", steps: []string{"lapse"}, fault: func(r *credRig) {
			r.srv.with(func() { r.srv.checkinRefuse = "this user is disabled." })
		}, status: http.StatusForbidden, says: revokedBridgeSentence("this user is disabled.")},
		{name: "strazad is too busy and the session runs on", steps: []string{"tick"}, fault: func(r *credRig) {
			r.clock.Advance(tokenLife - 30*time.Second)
			r.srv.with(func() { r.srv.lanes.refreshFail = http.StatusTooManyRequests })
		}, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			r.play(t, "start w1 by "+p1)
			for _, step := range tc.steps {
				r.play(t, step)
			}
			tc.fault(r)
			_, before := r.checkins()
			w := r.harnessStart("claude-code", "", p1)
			_, after := r.checkins()
			if w.Code != tc.status || tc.says != "" && !strings.HasPrefix(refusalOf(t, w), tc.says) {
				t.Fatalf("the start answered %d %s, want %d %q", w.Code, w.Body.String(), tc.status, tc.says)
			}
			// The nonce is stale after the hour, so one check-in is a challenge
			// and its retry. A second check-in would add a third request.
			if after-before > 2 {
				t.Errorf("one start sent %d check-in requests, want one check-in", after-before)
			}
			if !tc.heals {
				return
			}
			r.srv.with(func() { r.srv.lanes.checkinFail, r.srv.lanes.away = 0, nil })
			// A check-in whose answer was lost holds back the next one, which
			// is no reason for the bridge to end either.
			if w := r.harnessStart("claude-code", "", p1); w.Code != http.StatusOK && w.Code != http.StatusServiceUnavailable {
				t.Errorf("a start right after strazad is back answered %d %s", w.Code, w.Body.String())
			}
			r.clock.Advance(lostAnswerWait + time.Second)
			if w := r.harnessStart("claude-code", "", p1); w.Code != http.StatusOK {
				t.Fatalf("the next start answered %d %s", w.Code, w.Body.String())
			}
			if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != http.StatusOK || r.lastCall(t) != "w1" {
				t.Errorf("the call after it answered %d under %q", w.Code, r.lastCall(t))
			}
		})
	}
}

// TestRefusalOfABridgeNamesNoConnect pins the two sentences of a revoked
// session for callers that cannot start one: a bridge with a window reads no
// `straza connect`, which would not bring its window back, and a caller with
// none reads it as before.
func TestRefusalOfABridgeNamesNoConnect(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	r.play(t, "revoke w1")
	for process, want := range map[string]string{p1: bridgeRefusal, p2: namelessRefusal, "": namelessRefusal} {
		var w *httptest.ResponseRecorder
		if w = r.bridge("claude-code", process, strings.NewReader("{}")); w.Code != http.StatusForbidden || refusalOf(t, w) != want {
			t.Errorf("the bridge of process %q reads %d %s, want %q", process, w.Code, w.Body.String(), want)
		}
	}
	// What the sentence leaves out is true: a session of straza connect does
	// not bring the bridge of the window back, and the window's own start does.
	if w := r.harnessStart("claude-code", "", ""); w.Code != http.StatusOK {
		t.Fatalf("straza connect answered %d %s", w.Code, w.Body.String())
	}
	if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != http.StatusForbidden {
		t.Errorf("after straza connect the bridge of the revoked window answered %d", w.Code)
	}
	if w := r.bridge("claude-code", "", strings.NewReader("{}")); w.Code != http.StatusOK {
		t.Errorf("after straza connect a bridge with no window answered %d %s", w.Code, w.Body.String())
	}
	r.play(t, "start w2 by "+p1)
	if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != http.StatusOK || r.lastCall(t) != "w2" {
		t.Errorf("after the next window of the harness its bridge answered %d under %q", w.Code, r.lastCall(t))
	}
}

// TestIdleIsNoRefusal pins that the error of an idle window is no *Refused, so
// proxySession starts nothing for it and no other route words it.
func TestIdleIsNoRefusal(t *testing.T) {
	if errors.As(errWindowIdle, new(*Refused)) {
		t.Error("errWindowIdle is a refusal with a sentence")
	}
}
