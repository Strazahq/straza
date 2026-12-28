package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/jsonlimit"
	"github.com/strazahq/straza/internal/policy"
)

// decideTooLarge is strazad's refusal of a decision whose input is over a
// limit of one request.
const decideTooLarge = "Straza: this tool call was not decided, because its input holds more than 100,000 values, the most Straza takes for one decision. Split the input into smaller calls."

// decideBusy is strazad's refusal of a decision while its memory budget for
// requests in flight is full, and the deny's reason of a 429 that carries
// no sentence of strazad's.
const decideBusy = "Straza: this tool call was not decided, because the Straza server is handling as many large requests as its memory allows right now. Try the call again in a few seconds."

// TestDecideRefusalByStatus pins what each refusal of /v1/decide does to the
// session and the deny: a 413 is the call's own, so no re-check-in is tried
// and the deny's reason is strazad's sentence as it stands. A 401 renews the
// session once and asks again, and every other refusal keeps its wording of
// a refused session. None of them is asked again otherwise. A
// 429 is TestDecideBusy's.
func TestDecideRefusalByStatus(t *testing.T) {
	const action, tail = "an approval-gated action", "Denied (fail-closed)"
	rows := []struct {
		name    string
		status  int
		msg     string
		renewed bool
		asks    int
		reason  string
	}{
		{"413 denies with the server's sentence", http.StatusRequestEntityTooLarge, decideTooLarge, false, 1, decideTooLarge},
		{"400 keeps the refused session", http.StatusBadRequest, "event.kind is required", false, 1,
			"Straza: the server refused this session for an approval-gated action (event.kind is required) and re-checkin could not restore it. Denied (fail-closed); restart the session or run `straza doctor`"},
		{"401 renews once and asks again", http.StatusUnauthorized, "session token rejected", true, 2,
			"Straza: the server refused this session for an approval-gated action (session token rejected) and re-checkin could not restore it. Denied (fail-closed); restart the session or run `straza doctor`"},
		{"403 keeps the refused session", http.StatusForbidden, "Straza: this session has been revoked.", false, 1,
			"Straza: the server refused this session for an approval-gated action (this session has been revoked.) and re-checkin could not restore it. Denied (fail-closed); restart the session or run `straza doctor`"},
		{"503 keeps the refused session", http.StatusServiceUnavailable, "", false, 1,
			"Straza: the server refused this session for an approval-gated action (HTTP 503) and re-checkin could not restore it. Denied (fail-closed); restart the session or run `straza doctor`"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			r.srv.mu.Lock()
			r.srv.decideStatus, r.srv.decideMsg = row.status, row.msg
			refreshes, checkins, asks := r.srv.refreshes, len(r.srv.received), len(r.srv.decideAt)
			r.srv.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := r.s.Decide(ctx, ses, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec}, "", "", nil)
			var refuse *agentguard.StatusError
			if !errors.As(err, &refuse) || refuse.Status != row.status {
				t.Fatalf("decide error = %v, want strazad's %d", err, row.status)
			}
			r.srv.mu.Lock()
			renewals := r.srv.refreshes - refreshes + len(r.srv.received) - checkins
			asks = len(r.srv.decideAt) - asks
			r.srv.mu.Unlock()
			if out.Bounced != row.renewed || (renewals > 0) != row.renewed {
				t.Errorf("bounced %v after %d renewals, want a renewal %v", out.Bounced, renewals, row.renewed)
			}
			if asks != row.asks {
				t.Errorf("strazad answered %d decides, want %d", asks, row.asks)
			}
			if got := onlineDenyReason(err, action, tail); got != row.reason {
				t.Errorf("reason = %q, want %q", got, row.reason)
			}
		})
	}
}

// TestDecideBusy pins what a 429 from /v1/decide does: the service waits
// the answer's Retry-After, at most 2 seconds, and asks again at most two
// more times inside the call's deadline. It never renews the session or
// checks in, so the next call of the session is decided as usual. A 429 on
// the last ask denies with strazad's sentence, or with serverBusy when the
// answer carried none. The asks go over a real socket, whose delays belong
// to the machine, so the rows hold no upper bound on a wait.
// TestDecideBusyWaits pins each wait to the instant.
func TestDecideBusy(t *testing.T) {
	const action, tail = "an approval-gated action", "Denied (fail-closed)"
	rows := []struct {
		name     string
		busy     int           // 429s strazad answers before it decides
		msg      string        // the 429's sentence, no body when empty
		after    string        // the 429's Retry-After
		deadline time.Duration // the decide call's
		asks     int           // decides strazad answered
		wait     time.Duration // between two asks, at least
		reason   string        // the deny's, empty for strazad's allow
	}{
		{"a 429 then a 200 is decided by the 200", 1, decideBusy, "1", 10 * time.Second, 2, time.Second, ""},
		{"three 429s deny with strazad's sentence", 3, decideBusy, "1", 10 * time.Second, 3, time.Second, decideBusy},
		{"three 429s with no body deny with the fallback sentence", 3, "", "1", 10 * time.Second, 3, time.Second, serverBusy},
		{"a Retry-After of 60 waits 2 seconds", 1, decideBusy, "60", 10 * time.Second, 2, 2 * time.Second, ""},
		// The deadline lies just inside the wait, so the first ask has as much
		// time for its answer as Decide itself gives one.
		{"a deadline shorter than the wait denies at the deadline", 3, decideBusy, "2", 1900 * time.Millisecond, 1, 0, decideBusy},
	}
	ev := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			var refreshes, checkins, tokens int
			r.srv.with(func() {
				r.srv.decideBusy, r.srv.busyMsg, r.srv.busyAfter = row.busy, row.msg, row.after
				refreshes, checkins, tokens = r.srv.refreshes, len(r.srv.received), r.srv.tokens
				r.srv.decideAt = nil
			})
			began := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), row.deadline)
			defer cancel()
			out, err := r.s.Decide(ctx, ses, ev, "", "", nil)
			took := time.Since(began)
			if row.reason == "" {
				if err != nil || out.Answer.Effect != policy.EffectAllow {
					t.Fatalf("decide = %+v, %v, want strazad's allow", out.Answer, err)
				}
			} else {
				var refuse *agentguard.StatusError
				if !errors.As(err, &refuse) || refuse.Status != http.StatusTooManyRequests {
					t.Fatalf("decide error = %v, want strazad's 429", err)
				}
				if got := onlineDenyReason(err, action, tail); got != row.reason {
					t.Errorf("reason = %q, want %q", got, row.reason)
				}
			}
			if row.deadline < 10*time.Second && took < row.deadline {
				t.Errorf("decide took %v, want it to wait until the deadline of %v", took, row.deadline)
			}
			var at []time.Time
			r.srv.with(func() { at = append(at, r.srv.decideAt...) })
			if len(at) != row.asks {
				t.Fatalf("strazad answered %d decides, want %d", len(at), row.asks)
			}
			for i := 1; i < len(at); i++ {
				if gap := at[i].Sub(at[i-1]); gap < row.wait {
					t.Errorf("ask %d came %v after the one before, want at least %v", i+1, gap, row.wait)
				}
			}
			// The session stays as it was: the next call is decided by
			// strazad's 200 with no renewal.
			r.srv.with(func() { r.srv.decideBusy = 0 })
			next, err := r.s.Decide(context.Background(), ses, ev, "", "", nil)
			if err != nil || next.Answer.Effect != policy.EffectAllow || next.Bounced || out.Bounced {
				t.Errorf("next decide = %+v, %v, bounced %v then %v, want strazad's allow with no renewal",
					next.Answer, err, out.Bounced, next.Bounced)
			}
			r.srv.with(func() {
				if n := r.srv.refreshes - refreshes + len(r.srv.received) - checkins + r.srv.tokens - tokens; n != 0 {
					t.Errorf("a 429 started %d renewals or check-ins, want none", n)
				}
			})
			if got := len(r.s.Status(alice).Sessions); got != 1 {
				t.Errorf("alice holds %d sessions, want her one", got)
			}
		})
	}
}

// TestDecideBusyAfterABounce pins that the ask after a 401 bounce is asked
// again on a 429 too: the 401 renews the session once, and the 200 that
// follows the 429 decides.
func TestDecideBusyAfterABounce(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	ses, err := r.start(alice, "w1")
	if err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	r.srv.expireSessions()
	r.srv.with(func() { r.srv.decideBusy, r.srv.busyMsg, r.srv.busyAfter, r.srv.decideAt = 1, decideBusy, "1", nil })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := r.s.Decide(ctx, ses, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec}, "", "", nil)
	if err != nil || out.Answer.Effect != policy.EffectAllow || !out.Bounced {
		t.Fatalf("decide = %+v, %v, bounced %v, want strazad's allow after one bounce", out.Answer, err, out.Bounced)
	}
	r.srv.with(func() {
		if at := r.srv.decideAt; len(at) != 2 || at[1].Sub(at[0]) < time.Second {
			t.Errorf("strazad answered the renewed token at %v, want the 429 and the 200 a second apart", at)
		}
	})
}

// TestOnlineDenyReasonOnA429 pins the deny of a 429 that is left after the
// retries: strazad's own sentence passes as it stands, and a 429 without
// one, from strazad with no body or from something in front of it, gets
// serverBusy and never the wording of a refused session.
func TestOnlineDenyReasonOnA429(t *testing.T) {
	const own = "Straza: a sentence strazad wrote for this 429."
	rows := []struct {
		name, msg, want string
	}{
		{"strazad's sentence", own, own},
		{"no body", "HTTP 429", serverBusy},
		{"a proxy's sentence", "rate limited. Retry shortly", serverBusy},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			err := fmt.Errorf("/v1/decide: %w", &agentguard.StatusError{Status: http.StatusTooManyRequests, Msg: row.msg})
			if got := onlineDenyReason(err, "a server-checked action", "Denied (run `straza doctor`)"); got != row.want {
				t.Errorf("reason = %q, want %q", got, row.want)
			}
		})
	}
}

// TestOnlineDenyOnTooLarge pins the deny the service gives for a gated call
// strazad refused with 413, or with 429 after the retries: fail closed, on
// the local rule, with strazad's sentence as the reason and no claim about
// the session.
func TestOnlineDenyOnTooLarge(t *testing.T) {
	doc := `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: online-gate}
spec:
  match: {roles: [dev]}
  rules:
    - id: gated-shell
      tools: [shell.exec]
      effect: allow
      mode: serverCheck
`
	for _, row := range []struct {
		status int
		msg    string
	}{
		{http.StatusRequestEntityTooLarge, decideTooLarge},
		{http.StatusTooManyRequests, decideBusy},
	} {
		f := gateDouble(t, 900, time.Hour, Renewal{})
		f.engine = apiEngine(t, doc, 900)
		f.decide = refusedBy(row.status, row.msg)
		a, _ := testAPI(f, false)
		ans := decideVia(t, a, shellReq("make "+strings.Repeat("x", 64)))
		if d := ans.Decision; d.Effect != policy.EffectDeny || d.RuleID != "gated-shell" || d.Reason != row.msg {
			t.Errorf("%d: decision = %+v, want a deny by gated-shell with strazad's sentence", row.status, d)
		}
		if j := ans.Journal; !j.FailClosed || j.Escalation != "server" || j.Status != row.status {
			t.Errorf("%d: journal = %+v, want the server lane, fail closed, with the status", row.status, j)
		}
	}
}

// TestCheckinBodiesStayUnderTheDoorLimits pins that every check-in the
// service sends, the key lane, the ID-token lane and the refresh, holds
// fewer than twenty values and nests at most eight deep, the sizes the
// sentences of strazad's check-in limits name. The attestation is the
// largest measureAttestation builds, a managed one with three hashes, and
// this machine's own.
func TestCheckinBodiesStayUnderTheDoorLimits(t *testing.T) {
	hash := "sha256:" + strings.Repeat("ab", 32)
	managed := agentguard.Attestation{Managed: true, Platform: "linux/amd64",
		Hashes: map[string]string{"self": hash, "config": hash, "hooks.claude-code": hash}}
	bodies := map[string]any{
		"the key lane, managed": keyCheckinBody{DeviceID: "dev-1", Counter: 42, Harness: harnessBody{Name: "claude-code", Version: "2.1.0"},
			Attestation: managed, Client: clientStamp{Version: "2.3.0", Commit: strings.Repeat("c", 40)}, Host: "build-host", Folder: "~/work/project", Conversation: "w1"},
		"the key lane, this machine": keyCheckinBody{DeviceID: "dev-1", Counter: 42, Harness: harnessBody{Name: "claude-code", Version: "2.1.0"},
			Attestation: measureAttestation("claude-code"), Client: clientStamp{Version: "2.3.0", Commit: "abc"}, Host: "build-host", Folder: "~", Conversation: "w1"},
	}
	for name, body := range bodies {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		checkUnderDoorLimits(t, name, raw)
	}
	sent := make(chan []byte, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sent <- raw
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"session_id":"s","session_token":"t"}`)
	}))
	t.Cleanup(srv.Close)
	api := agentguard.NewClient(srv.URL)
	ctx := context.Background()
	if _, err := api.Checkin(ctx, "id-token", "dev-1", "claude-code", "2.1.0", managed, "build-host", "~/work/project", "w1"); err != nil {
		t.Fatal(err)
	}
	checkUnderDoorLimits(t, "the ID-token lane", <-sent)
	if _, err := api.Refresh(ctx, "session-token", "claude-code", "2.1.0", managed); err != nil {
		t.Fatal(err)
	}
	checkUnderDoorLimits(t, "the refresh", <-sent)
}

// checkUnderDoorLimits fails when raw holds twenty values or more, or nests
// past eight levels.
func checkUnderDoorLimits(t *testing.T, name string, raw []byte) {
	t.Helper()
	if got := jsonlimit.Scan(raw, 19, 8); got != jsonlimit.None {
		t.Errorf("%s holds twenty values or more, or nests past eight levels (%s): %s", name, got, raw)
	}
}

// TestOnlineDenyReasonOnAForeign413 pins that a 413 without strazad's own
// sentence, as a proxy in front of strazad answers one, is not passed on
// as a bare status and keeps the wording of a refused session.
func TestOnlineDenyReasonOnAForeign413(t *testing.T) {
	err := &agentguard.StatusError{Status: http.StatusRequestEntityTooLarge, Msg: "HTTP 413"}
	got := onlineDenyReason(err, "shell.exec", "")
	if !strings.HasPrefix(got, "Straza: the server refused this session for shell.exec (HTTP 413)") {
		t.Errorf("reason = %q, want the wording of a refused session with the status in it", got)
	}
}
