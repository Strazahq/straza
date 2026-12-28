package server

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
)

func linesWith(logs *syncBuffer, msg string) []string {
	var out []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "msg="+strconv.Quote(msg)) {
			out = append(out, line)
		}
	}
	return out
}

// TestPushRefusalLine pins the one Info line of each refused live
// connection: the reason in fixed words, the user, the session and the
// device of a token that verified, and never the token.
func TestPushRefusalLine(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	app, base, _ := testAppFaultLog(t, log)
	kim := seedIdentity(t, app)
	token, sessionID := checkinToken(t, app, base)
	other, _ := testApp(t)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	app.denylist.revokeSession("ses-revoked")
	signed := func(app *App, session string, ttl time.Duration) string {
		return signedSessionToken(t, app, base, session, time.Now().Add(ttl))
	}

	for _, tc := range []struct {
		name, token, answer, reason, who string
	}{
		{"no token", "", "session token rejected", "session token rejected: the request carried none", ""},
		{"a token that is no token", "wat_garbage", "session token rejected", "session token rejected: it does not verify", ""},
		{"a changed token", token[:len(token)-6] + "AAAAAA", "session token rejected", "session token rejected: it does not verify", ""},
		{"an expired token", signed(app, "ses-old", -time.Hour), "session token rejected", "session token rejected: it has expired", " user=user-1 session=ses-old device=dev-1"},
		{"an expired token under another server's key", signed(other, "ses-forged", -time.Hour), "session token rejected", "session token rejected: it does not verify", ""},
		{"an ID token, which names no session", idToken, "session token rejected", "session token rejected: it names no session", " user=" + kim.ID},
		{"a revoked session", signed(app, "ses-revoked", time.Hour), "session revoked", "session revoked", " user=user-1 session=ses-revoked device=dev-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			req, _ := http.NewRequest(http.MethodGet, base+"/v1/push", nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			_ = jsonNewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized || body["error"] != tc.answer {
				t.Fatalf("answer = %d %v, want 401 %q", resp.StatusCode, body, tc.answer)
			}
			lines := linesWith(logs, pushRefusedLog)
			want := " reason=" + strconv.Quote(tc.reason) + tc.who
			if len(lines) != 1 || !strings.Contains(lines[0], "level=INFO") || !strings.HasSuffix(lines[0], want) {
				t.Errorf("lines = %q, want one at INFO that ends in %q", lines, want)
			}
			if tc.token != "" && strings.Contains(logs.String(), tc.token[len(tc.token)-10:]) {
				t.Errorf("the log holds the token: %s", logs.String())
			}
		})
	}
	logs.Reset()
	_, cancel, resp := sseStream(t, base, token)
	defer cancel()
	if resp.StatusCode != http.StatusOK || len(linesWith(logs, pushRefusedLog)) != 0 {
		t.Errorf("an accepted connection of session %s = %d with the lines %q", sessionID, resp.StatusCode, linesWith(logs, pushRefusedLog))
	}
}

// TestPushRefusalsBounded pins the bound of a wave: 20 lines in a minute,
// and one line with the count of the others once the minute is over, whether
// another refusal comes or not.
func TestPushRefusalsBounded(t *testing.T) {
	t.Parallel()
	type step struct {
		at      time.Duration // since the first refusal
		refuse  int           // refusals at that time, or
		fire    bool          // the timer of the minute
		own     int           // the lines of their own since the start
		summary []int         // the counts of the lines about the others since the start
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"as many as get a line", []step{
			{0, 20, false, 20, nil},
			{2 * time.Minute, 1, false, 21, nil},
		}},
		{"one more, and then none", []step{
			{0, 21, false, 20, nil},
			{time.Minute, 0, true, 20, []int{1}},
		}},
		{"a wave, and then none", []step{
			{0, 1, false, 1, nil},
			{30 * time.Second, 5000, false, 20, nil},
			{time.Minute, 0, true, 20, []int{4981}},
		}},
		{"a refusal before the timer of the minute", []step{
			{0, 25, false, 20, nil},
			{time.Minute, 1, false, 21, []int{5}},
			{time.Minute + time.Second, 0, true, 21, []int{5}},
		}},
		{"two waves", []step{
			{0, 25, false, 20, nil},
			{time.Minute, 0, true, 20, []int{5}},
			{time.Minute + time.Second, 23, false, 40, []int{5}},
			{2*time.Minute + time.Second, 0, true, 40, []int{5, 3}},
		}},
		{"a late timer inside the next wave", []step{
			{0, 25, false, 20, nil},
			{time.Minute, 30, false, 40, []int{5}},
			{time.Minute + time.Second, 0, true, 40, []int{5}},
			{2 * time.Minute, 0, true, 40, []int{5, 10}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, logs := captureLogger()
			start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
			now := start
			var timers []func()
			var due []time.Time
			p := newPushRefusals(log)
			p.now = func() time.Time { return now }
			p.after = func(d time.Duration, f func()) { timers, due = append(timers, f), append(due, now.Add(d)) }
			for i, s := range tc.steps {
				now = start.Add(s.at)
				for range s.refuse {
					p.refuse(log, "session revoked", authn.Claims{})
				}
				if s.fire {
					if len(timers) == 0 || due[0].After(now) {
						t.Fatalf("step %d: no timer is due at %s: %v", i, s.at, due)
					}
					timers[0]()
					timers, due = timers[1:], due[1:]
				}
				if own := len(linesWith(logs, pushRefusedLog)); own != s.own {
					t.Errorf("step %d: %d lines of their own, want %d", i, own, s.own)
				}
				others := linesWith(logs, pushRefusedMoreLog)
				if len(others) != len(s.summary) {
					t.Fatalf("step %d: the lines about the others are %q, want the counts %v", i, others, s.summary)
				}
				for j, n := range s.summary {
					if !strings.HasSuffix(others[j], " count="+strconv.Itoa(n)) || !strings.Contains(others[j], "level=INFO") {
						t.Errorf("step %d: line = %q, want the count %d at INFO", i, others[j], n)
					}
				}
			}
		})
	}
}
