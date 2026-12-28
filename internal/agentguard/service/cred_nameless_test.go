package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestNamelessCallAfterA401 pins a request and a decide of a caller that
// names no window when strazad answers the live window it was given with a
// 401, as after a restart, or before the push of a revoke arrives. The window
// is left as it is, and the call goes on with a session of the caller's own,
// with another live window, or is refused when a revoke came after everything
// left had started. So the revoke of the window, once it is heard, still
// refuses the caller.
func TestNamelessCallAfterA401(t *testing.T) {
	ctx := context.Background()
	request := func(body func() io.Reader) func(*credStore, Session) (int, error) {
		return func(s *credStore, ses Session) (int, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, ses.ServerURL+"/v1/echo", body())
			if err != nil {
				return 0, err
			}
			resp, err := s.Transport(ses).RoundTrip(req)
			if err != nil {
				return 0, err
			}
			_ = resp.Body.Close()
			return resp.StatusCode, nil
		}
	}
	small := request(func() io.Reader { return bytes.NewReader([]byte("{}")) })
	large := request(func() io.Reader { return io.NopCloser(bytes.NewReader(make([]byte, maxReplayBody+1))) })
	decide := func(s *credStore, ses Session) (int, error) {
		out, err := s.Decide(ctx, ses, toolPre, "", "", nil)
		if err == nil && !out.Bounced {
			err = errors.New("the decide went through with no bounce")
		}
		return out.Status, err
	}
	type setup func(t *testing.T, r *credRig)
	later := func(t *testing.T, r *credRig) { // a window that started later was revoked
		r.clock.Advance(time.Second)
		if _, err := r.start(alice, "w2"); err != nil {
			t.Fatal(err)
		}
		r.revokeWindow(t, alice, "w2")
	}
	rows := []struct {
		name    string
		first   string // a window started before w1
		before  setup  // runs before strazad forgets the tokens
		after   setup  // runs after it
		call    func(*credStore, Session) (int, error)
		status  int    // the call's answer
		refused string // the call is refused with this sentence
		next    string // the window the next call gets
		again   string // the next call is refused with this sentence
		checkin int    // check-ins of the call and the next one
	}{
		{name: "a request", call: small, status: http.StatusOK, checkin: 1},
		{name: "a decide", call: decide, status: http.StatusOK, checkin: 1},
		{name: "a request too large to send twice", call: large, status: http.StatusUnauthorized, checkin: 1},
		{name: "a request, with a later window revoked", before: later, call: small, refused: namelessRefusal, again: namelessRefusal},
		{name: "a request, with another live window", first: "w0", after: func(t *testing.T, r *credRig) {
			ses, err := r.s.Session(ctx, alice, localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w0"}, false)
			if err != nil {
				t.Fatal(err)
			}
			r.renewNow(t, ses)
		}, call: small, status: http.StatusOK, next: "w0"},
		{name: "a request, with a check-in refused for good", after: func(_ *testing.T, r *credRig) {
			r.srv.with(func() { r.srv.checkinRefuse = "this user is disabled." })
		}, call: small, refused: revokedNamelessSentence("this user is disabled.", "claude-code"),
			again: revokedNamelessSentence("this user is disabled.", "claude-code"), checkin: 1},
		{name: "a request, with a check-in whose answer is lost", after: func(_ *testing.T, r *credRig) {
			r.srv.with(func() { r.srv.drop = func(int64) bool { return true } })
		}, call: small, status: http.StatusUnauthorized, next: "w1", checkin: 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			for _, id := range []string{row.first, "w1"} {
				if id == "" {
					continue
				}
				if _, err := r.start(alice, id); err != nil {
					t.Fatal(err)
				}
				r.clock.Advance(time.Second)
			}
			if row.before != nil {
				row.before(t, r)
			}
			api := newAPI(r.s, Options{})
			ses, err := api.proxySession(ctx, alice, bridgeLane)
			if err != nil || ses.Harness.Session != "w1" {
				t.Fatalf("the lookup got window %q and %v, want w1", ses.Harness.Session, err)
			}
			r.waitStream(t, alice, "w1")
			r.srv.expireSessions()
			if row.after != nil {
				row.after(t, r)
			}
			windows := r.windows(alice)
			_, before := r.checkins()
			status, err := row.call(r.s, ses)
			var refused *Refused
			switch {
			case row.refused != "" && (!errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Sentence != row.refused):
				t.Fatalf("the call answered %d and %v, want the refusal %q", status, err, row.refused)
			case row.refused == "" && (err != nil || status != row.status):
				t.Fatalf("the call answered %d and %v, want %d", status, err, row.status)
			}
			if now := r.windows(alice); !maps.Equal(now, windows) {
				t.Errorf("the call left the windows as %v, want them untouched as %v", now, windows)
			}
			next, err := api.proxySession(ctx, alice, bridgeLane)
			switch {
			case row.again != "" && (!errors.As(err, &refused) || refused.Sentence != row.again):
				t.Fatalf("the next call got window %q and %v, want the refusal %q", next.Harness.Session, err, row.again)
			case row.again == "" && (err != nil || next.Harness.Session != row.next):
				t.Fatalf("the next call got window %q and %v, want window %q", next.Harness.Session, err, row.next)
			}
			if _, after := r.checkins(); after-before != row.checkin {
				t.Errorf("the calls sent %d check-ins, want %d", after-before, row.checkin)
			}
			if row.next == "w0" || row.again != "" {
				return
			}
			r.revokeWindow(t, alice, "w1")
			if got, err := api.proxySession(ctx, alice, bridgeLane); !errors.As(err, &refused) || refused.Sentence != namelessRefusal {
				t.Errorf("after the revoke of w1 the caller got session %q of window %q and %v, want the revoked refusal", got.ID, got.Harness.Session, err)
			}
		})
	}
}

// TestRevokeDuringANamelessCheckin pins a revoke that is heard while a check-in
// of a caller that names no window is on its way: a request that got a 401
// from the window, and the start `straza mcp` sends beside a lapsed window.
// The session counts as started when it was asked for, so the revoke refuses
// the caller, on that request too, until the next start.
func TestRevokeDuringANamelessCheckin(t *testing.T) {
	ctx := context.Background()
	for _, row := range []struct {
		name    string
		before  func(r *credRig)
		call    func(r *credRig, ses Session) error
		refused bool // the call itself is refused
	}{
		{"a request after a 401", func(r *credRig) { r.srv.expireSessions() }, func(r *credRig, ses Session) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, ses.ServerURL+"/v1/echo", nil)
			if err != nil {
				return err
			}
			resp, err := r.s.Transport(ses).RoundTrip(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			return err
		}, true},
		{"a call beside a lapsed window", func(r *credRig) { r.clock.Advance(tokenLife) }, func(r *credRig, _ Session) error {
			_, err := r.s.Session(ctx, alice, bridgeLane, false)
			return err
		}, true},
		{"the start of a bridge", func(r *credRig) { r.clock.Advance(tokenLife) }, func(r *credRig, _ Session) error {
			_, err := r.s.Session(ctx, alice, bridgeLane, true)
			return err
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			// The first check-in is w1's, the second waits for release.
			asked, release := make(chan struct{}), make(chan struct{})
			r.srv.delay = func(counter int64) <-chan struct{} {
				if counter != 2 {
					return nil
				}
				close(asked)
				return release
			}
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			ses, err := r.s.Session(ctx, alice, bridgeLane, false)
			if err != nil {
				t.Fatal(err)
			}
			row.before(r)
			done := make(chan error, 1)
			go func() { done <- row.call(r, ses) }()
			select {
			case <-asked:
			case err := <-done:
				t.Fatalf("the call ended with %v before its check-in", err)
			}
			r.revokeWindow(t, alice, "w1")
			close(release)
			var refused *Refused
			if err := <-done; row.refused && (!errors.As(err, &refused) || refused.Sentence != namelessRefusal) || !row.refused && err != nil {
				t.Errorf("the call ended with %v, want the revoked refusal %v", err, row.refused)
			}
			if got, err := r.s.Session(ctx, alice, bridgeLane, false); !errors.As(err, &refused) || refused.Sentence != namelessRefusal {
				t.Errorf("the next call got session %q of window %q and %v, want the revoked refusal", got.ID, got.Harness.Session, err)
			}
			if _, err := r.s.Session(ctx, alice, bridgeLane, true); err != nil {
				t.Fatal(err)
			}
			if got, err := r.s.Session(ctx, alice, bridgeLane, false); err != nil || got.Harness.Session != "" {
				t.Errorf("after the next start the caller got window %q and %v, want its own session", got.Harness.Session, err)
			}
		})
	}
}

// TestNamelessCallWithoutStrazad pins what a caller that names no window
// reads where only a lapsed window is held and strazad cannot be reached: the
// sentence and the status of a server out of reach, marked as not sent.
func TestNamelessCallWithoutStrazad(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	r.clock.Advance(time.Hour)
	r.srv.srv.CloseClientConnections()
	r.srv.srv.Close()
	w := httptest.NewRecorder()
	newAPI(r.s, Options{}).routes().ServeHTTP(w, asCaller(proxyReq(http.MethodPost, localapi.RouteMCP, "{}"), alice.UID))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get(localapi.HeaderNotSent) == "" ||
		!bytes.Contains(w.Body.Bytes(), []byte("The Straza background service could not reach the Straza server at "+r.srv.serverURL())) {
		t.Errorf("answer = %d %q with the not-sent mark %q, want the 503 of a server out of reach",
			w.Code, w.Body.String(), w.Header().Get(localapi.HeaderNotSent))
	}
}

// TestRevokedSentenceByHarness pins that only a claude-code caller that names
// no window reads of `straza connect`, which starts a claude-code session, on
// the bridge and on the git door.
func TestRevokedSentenceByHarness(t *testing.T) {
	const others = "session revoked (kill-switch push from the server). Nothing runs under it until a new session starts. " +
		"If only this session was revoked, the user starts a new one by opening a new window of the harness. " +
		"If the device or user was disabled, that is refused until an administrator re-enables it. Inform the user and stop."
	for _, row := range []struct{ harness, want string }{{"claude-code", namelessRefusal}, {"codex", others}, {"gemini", others}} {
		for door, req := range map[string]*http.Request{
			"bridge": proxyReq(http.MethodPost, localapi.RouteMCP, "{}"),
			"git":    doorReq(http.MethodPost, localapi.RouteGitResolve, ""),
		} {
			t.Run(row.harness+" on the "+door, func(t *testing.T) {
				r := newCredRig(t)
				r.enroll(alice)
				if _, err := r.s.Session(context.Background(), alice, localapi.Harness{Name: row.harness, Version: "1.0", Session: "w1"}, true); err != nil {
					t.Fatal(err)
				}
				if !r.revokeHeld(alice, sessKey{row.harness, "w1"}) {
					t.Fatal("no session held for w1")
				}
				req.Header.Set(localapi.HeaderHarness, row.harness)
				req.Header.Del(localapi.HeaderHarnessSession)
				w := httptest.NewRecorder()
				newAPI(r.s, Options{}).routes().ServeHTTP(w, asCaller(req, alice.UID))
				if w.Code != http.StatusForbidden || refusalOf(t, w) != row.want {
					t.Errorf("answer = %d %q, want 403 %q", w.Code, w.Body.String(), row.want)
				}
			})
		}
	}
}

// TestNamelessCallsInRandomOrders runs the bridge lane after each step of
// random orders of starts, revokes, uses, lapses, restarts and clock steps.
// The lane never changes a window. It never gets a revoked or an expired
// session, and never a nameless one unless a session started after the last
// revoke. It works right after `straza connect`. A git command that names no
// window waits for an approval meanwhile. It changes no window either, never
// asks on a revoked session, and stays on its session while strazad takes the
// token. strazad has no push lane here, whose streams renew windows on their own
// when the clock steps.
func TestNamelessCallsInRandomOrders(t *testing.T) {
	ctx := context.Background()
	for seed := int64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewSource(seed)) // #nosec G404 -- a test's order of steps
		r := newCredRig(t)
		r.srv.with(func() {
			r.srv.pushRefuse = http.StatusNotFound
			r.srv.git.repos, r.srv.git.pending = map[string]string{"acme/pay-api": "Acme/pay-api"}, 1<<20
		})
		r.enroll(alice)
		api := newAPI(r.s, Options{})
		var grant *grantTransport // the waiting git command, and the session it asked on
		askedOn, dead := "", map[string]bool{}
		var steps []string
		started, revokedAt := 0, map[string]int{} // step numbers, 0 for never
		nameless := ""                            // the lane's last nameless session
		bridge := func(mustWork bool) {
			t.Helper()
			windows := r.windows(alice)
			got, err := api.proxySession(ctx, alice, bridgeLane)
			var refused *Refused
			last := 0
			for _, at := range revokedAt {
				last = max(last, at)
			}
			switch id := got.Harness.Session; {
			case err != nil && (!errors.As(err, &refused) || refused.Status != http.StatusForbidden || mustWork):
				t.Errorf("seed %d %q: the lane got %v", seed, steps, err)
			case err == nil && revokedAt[id] != 0 && (id != "" || got.ID == nameless):
				t.Errorf("seed %d %q: the lane got the revoked session of window %q", seed, steps, id)
			case err == nil && !got.ExpiresAt.After(r.clock.Now()):
				t.Errorf("seed %d %q: the lane got a session of window %q that expired at %v", seed, steps, id, got.ExpiresAt)
			case err == nil && id == "" && last > started:
				t.Errorf("seed %d %q: the lane got a nameless session after the revoke of step %d, with the last start at step %d", seed, steps, last, started)
			}
			if err == nil && got.Harness.Session == "" {
				nameless = got.ID
				delete(revokedAt, "")
			}
			if now := r.windows(alice); !maps.Equal(now, windows) {
				t.Errorf("seed %d %q: the lane's call left the windows as %v, want %v", seed, steps, now, windows)
			}
		}
		ask := func() {
			t.Helper()
			keeps := grant.kept.token != "" && r.clock.Now().Before(grant.kept.until) && !dead[askedOn]
			windows, wait := r.windows(alice), 0
			ans, err := postJSON(ctx, r.s.strazadClient(r.srv.serverURL(), grant), "/v1/grants",
				gitBody{Upstream: gitRepoURL, Op: gitFetch, WaitSeconds: &wait})
			if now := r.windows(alice); !maps.Equal(now, windows) {
				t.Errorf("seed %d %q: the git command left the windows as %v, want %v", seed, steps, now, windows)
			}
			if err != nil {
				if keeps || !errors.As(err, new(*Refused)) {
					t.Errorf("seed %d %q: the git command on session %q got %v", seed, steps, askedOn, err)
				}
				grant = nil
				return
			}
			var on string
			r.srv.with(func() { on = r.srv.git.askedBy[len(r.srv.git.askedBy)-1] })
			if ans.status != http.StatusAccepted || dead[on] || keeps && on != askedOn {
				t.Errorf("seed %d %q: the git command went from session %q to %q with %d, revoked %v", seed, steps, askedOn, on, ans.status, dead[on])
			}
			askedOn = on
		}
		for i := 1; i <= 30; i++ {
			id := fmt.Sprintf("w%d", rng.Intn(3))
			window := localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: id}
			switch op := rng.Intn(12); op {
			case 0, 1:
				steps = append(steps, "start "+id)
				if _, err := r.start(alice, id); err != nil {
					t.Fatalf("seed %d %q: %v", seed, steps, err)
				}
				started = i
				delete(revokedAt, id)
			case 2, 3, 4:
				if op == 4 {
					id = ""
				}
				steps = append(steps, "revoke "+id)
				for _, ss := range r.s.Status(alice).Sessions {
					if ss.Harness.Session == id {
						dead[ss.SessionID] = true
					}
				}
				if revokedAt[id] == 0 && r.revokeHeld(alice, sessKey{"claude-code", id}) {
					revokedAt[id] = i
				}
			case 5:
				steps = append(steps, "connect")
				ses, err := r.s.Session(ctx, alice, bridgeLane, true)
				if err != nil {
					t.Fatalf("seed %d %q: %v", seed, steps, err)
				}
				started = i
				if ses.Harness.Session == "" {
					delete(revokedAt, "")
				}
				bridge(true)
			case 6:
				d := time.Duration(rng.Intn(400)) * time.Second
				steps = append(steps, "advance "+d.String())
				r.clock.Advance(d)
			case 7:
				steps = append(steps, "clock back")
				r.clock.Advance(-time.Duration(rng.Intn(600)) * time.Second)
			case 8:
				steps = append(steps, "restart")
				r.restart()
				api, grant = newAPI(r.s, Options{}), nil
			case 9, 10:
				if grant == nil {
					ses, err := r.s.Session(ctx, alice, bridgeLane, false)
					if err != nil {
						break // refused, as the lane's own check says
					}
					steps = append(steps, "git asks")
					grant = &grantTransport{sessionTransport: sessionTransport{s: r.s, ses: ses}}
				}
				steps = append(steps, "git waits")
				ask()
			case 11:
				steps = append(steps, "use "+id)
				if _, err := r.s.Session(ctx, alice, window, false); err == nil && revokedAt[id] != 0 {
					t.Errorf("seed %d %q: the revoked window works", seed, steps)
				}
			}
			bridge(false)
		}
		r.stop()
	}
}
