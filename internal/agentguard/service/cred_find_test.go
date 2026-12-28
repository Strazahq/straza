package service

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// bridgeLane is how `straza mcp`, `straza connect` and a git helper in a
// plain terminal name themselves: the harness and no window.
var bridgeLane = localapi.Harness{Name: "claude-code", Version: "mcp"}

// The refusals of a revoked session by a push, word for word, for a caller
// that named its window and for one that named none.
const (
	pushReason   = "kill-switch push from the server"
	namedRefusal = "session revoked (kill-switch push from the server). Tool calls stay denied until a new session " +
		"starts and checks in again. If only this session was revoked, that check-in starts a new session. " +
		"If the device or user was disabled, the check-in is refused until an administrator re-enables it. " +
		"Inform the user and stop."
	namelessRefusal = "session revoked (kill-switch push from the server). Nothing runs under it until a new session starts. " +
		"If only this session was revoked, the user starts a new one by opening a new window of the harness or by running `straza connect` in a terminal. " +
		"If the device or user was disabled, that is refused until an administrator re-enables it. Inform the user and stop."
)

// revokeWindow marks the session c holds for claude-code window id revoked,
// as a push does.
func (r *credRig) revokeWindow(t *testing.T, c Caller, id string) {
	t.Helper()
	if !r.revokeHeld(c, sessKey{"claude-code", id}) {
		t.Fatalf("no session held for window %q", id)
	}
}

// revokeHeld is revokeWindow for the window k names, and reports whether c
// holds a session for it.
func (r *credRig) revokeHeld(c Caller, k sessKey) bool {
	a := r.s.account(c.UID)
	a.mu.Lock()
	hs := a.sessions[k]
	a.mu.Unlock()
	if hs == nil {
		return false
	}
	r.s.revoke(a, hs, a.copyOf(hs).ID, pushReason)
	return true
}

// windows returns the id and the expiry of every window c holds a session
// for, the nameless ones left out.
func (r *credRig) windows(c Caller) map[string]string {
	out := map[string]string{}
	for _, ss := range r.s.Status(c).Sessions {
		if ss.Harness.Session != "" {
			out[ss.Harness.Session] = ss.SessionID + " " + ss.ExpiresAt.String()
		}
	}
	return out
}

// TestCredBridgeSessionBesideARevokedWindow pins which session the bridge
// lane, which names no window, gets when it checked in a session of its own
// before the window's session-start hook ran, or was given an older window
// to go by. It uses a live window as it is, and never renews one. A revoke
// refuses it for good once no window is live, also when the nameless session
// was refreshed, checked in again or read back at a restart of the service,
// until a session starts after the last revoke, as `straza connect` starts
// one. The nameless session is used beside windows that only lapsed, and one
// is checked in where nothing else is left. The order of starts and revokes
// holds on a clock that steps back. The refused bridge checks nothing in.
func TestCredBridgeSessionBesideARevokedWindow(t *testing.T) {
	rows := []struct {
		name string
		// steps are "bridge", a call of the bridge lane, "connect", the start
		// `straza connect` and a starting `straza mcp` send, "connect w1", one
		// that must get w1, "start w1", "use w1", the lookup of w1's own
		// hook, "revoke w1", "refresh" of the nameless session after 200 s,
		// "checkin again" of it, "checkin again w1", "tick" of 10 s, "late" of
		// 280 s, "wait" of 10 minutes, "lapse" of an hour, "clock back" by half
		// an hour,
		// "restart" of the service, and "restart from an older file", whose
		// sessions carry no time of their start or their revoke.
		steps   []string
		refused bool
		want    string // the window whose session the bridge gets
		checkin bool   // that session comes from a new key check-in
	}{
		{name: "a live window takes over from the older nameless session",
			steps: []string{"bridge", "tick", "start w1"}, want: "w1"},
		{name: "the revoke of the window refuses the bridge",
			steps: []string{"bridge", "tick", "start w1", "revoke w1"}, refused: true},
		{name: "the bridge goes to a second live window",
			steps: []string{"bridge", "tick", "start w1", "tick", "start w2", "revoke w1"}, want: "w2"},
		{name: "and is refused once that one is revoked too",
			steps: []string{"bridge", "tick", "start w1", "tick", "start w2", "revoke w1", "revoke w2"}, refused: true},
		{name: "straza connect after the revoke works",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "tick", "connect"}, want: ""},
		{name: "straza connect after the revoke works with no nameless session before",
			steps: []string{"start w1", "revoke w1", "tick", "connect"}, want: ""},
		{name: "and its session is checked in again once it lapsed",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "tick", "connect", "lapse"}, want: "", checkin: true},
		{name: "a new window after the revoke works",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "tick", "start w2"}, want: "w2"},
		{name: "a lapsed window leaves the live nameless session in place",
			steps: []string{"bridge", "tick", "start w1", "refresh", "refresh"}, want: ""},
		{name: "a lapsed window that started before the revoke of another is not renewed",
			steps: []string{"bridge", "tick", "start w1", "tick", "start w2", "revoke w1", "refresh", "refresh"}, refused: true},
		{name: "a bridge that starts beside a lapsed window gets no hold on it",
			steps: []string{"start w0", "lapse", "connect", "tick", "start w1", "tick", "revoke w1"}, refused: true},
		{name: "nor does a call of a running bridge",
			steps: []string{"start w0", "lapse", "bridge", "tick", "start w1", "tick", "revoke w1"}, refused: true},
		{name: "nor beside a window that is used again and lapses",
			steps: []string{"start w0", "tick", "start w1", "revoke w1", "use w0", "lapse"}, refused: true},
		{name: "a lapsed window alone",
			steps: []string{"start w0", "lapse"}, want: "", checkin: true},
		{name: "a lapsed window that started after the revoke of another",
			steps: []string{"start w1", "revoke w1", "tick", "start w2", "lapse"}, want: "", checkin: true},
		{name: "a window near its expiry is used as it is",
			steps: []string{"start w1", "tick", "late"}, want: "w1"},
		{name: "a window that is used again takes over from the nameless session",
			steps: []string{"start w0", "lapse", "bridge", "use w0"}, want: "w0"},
		{name: "a bridge that starts beside a live window renews nothing",
			steps: []string{"start w1", "late", "connect w1"}, want: "w1"},
		{name: "a refresh of the nameless session does not undo the revoke",
			steps: []string{"bridge", "tick", "start w1", "refresh", "revoke w1"}, refused: true},
		{name: "nor does a refresh after the revoke",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "refresh", "refresh"}, refused: true},
		{name: "nor a nameless session that lapsed after the window",
			steps: []string{"bridge", "tick", "start w1", "refresh", "revoke w1", "lapse"}, refused: true},
		{name: "a new check-in of the nameless session does not undo the revoke",
			steps: []string{"bridge", "tick", "start w1", "tick", "checkin again", "revoke w1"}, refused: true},
		{name: "a new check-in of the window keeps its revoke",
			steps: []string{"bridge", "tick", "start w1", "tick", "checkin again w1", "revoke w1"}, refused: true},
		{name: "a restart before the revoke",
			steps: []string{"bridge", "tick", "start w1", "tick", "checkin again", "restart", "revoke w1"}, refused: true},
		{name: "a restart after the revoke",
			steps: []string{"bridge", "tick", "start w1", "tick", "checkin again", "revoke w1", "restart"}, refused: true},
		{name: "a restart after straza connect",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "tick", "connect", "restart"}, want: ""},
		{name: "a window older than the straza connect session is revoked after it",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "tick", "use w2", "tick", "revoke w2"}, refused: true},
		{name: "and a new straza connect works",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "use w2", "revoke w2", "tick", "connect"}, want: ""},
		{name: "a restart between straza connect and the later revoke",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "restart", "use w2", "revoke w2"}, refused: true},
		{name: "a restart after the later revoke",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "use w2", "revoke w2", "restart"}, refused: true},
		{name: "a restart after the later revoke and a new straza connect",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "use w2", "revoke w2", "restart", "tick", "connect"}, want: ""},
		{name: "and a restart after that",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "use w2", "revoke w2", "tick", "connect", "restart"}, want: ""},
		{name: "a second window started and revoked after straza connect",
			steps: []string{"start w1", "revoke w1", "tick", "connect", "tick", "start w2", "tick", "revoke w2"}, refused: true},
		{name: "and straza connect after both revokes",
			steps: []string{"start w1", "revoke w1", "tick", "connect", "tick", "start w2", "tick", "revoke w2", "tick", "connect"}, want: ""},
		{name: "a revoke heard twice keeps its first time",
			steps: []string{"start w1", "revoke w1", "tick", "connect", "tick", "revoke w1"}, want: ""},
		{name: "straza connect in the same instant as the revoke before it",
			steps: []string{"start w1", "revoke w1", "connect"}, want: ""},
		{name: "straza connect in the same instant as the revoke after it",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "use w2", "revoke w2"}, refused: true},
		{name: "the clock steps back between the revoke and straza connect",
			steps: []string{"start w1", "revoke w1", "clock back", "connect"}, want: ""},
		{name: "the clock steps back at a restart between the revoke and straza connect",
			steps: []string{"start w1", "revoke w1", "restart", "clock back", "connect", "restart"}, want: ""},
		{name: "and the straza connect session is checked in again once it lapsed",
			steps: []string{"start w1", "revoke w1", "clock back", "connect", "wait"}, want: "", checkin: true},
		{name: "the clock steps back between straza connect and a later revoke",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "clock back", "use w2", "revoke w2"}, refused: true},
		{name: "the clock steps back at a restart between straza connect and a later revoke",
			steps: []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "restart", "clock back", "use w2", "revoke w2", "restart"}, refused: true},
		{name: "a sessions file with no start times",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "restart from an older file"}, refused: true},
		{name: "a sessions file with no start times after straza connect",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "tick", "connect", "restart from an older file"}, refused: true},
		{name: "and the next straza connect works",
			steps: []string{"bridge", "tick", "start w1", "revoke w1", "tick", "connect", "restart from an older file", "connect"}, want: ""},
		{name: "a sessions file with no times, the nameless session checked in again after the window started",
			steps:   []string{"bridge", "tick", "start w1", "tick", "checkin again", "revoke w1", "restart from an older file"},
			refused: true},
		{name: "a sessions file with no times read twice",
			steps: []string{"start w1", "revoke w1", "restart from an older file", "tick", "connect", "restart"}, want: ""},
		{name: "a sessions file with no times, a window checked in again after straza connect and then revoked",
			steps:   []string{"start w2", "tick", "start w1", "revoke w1", "lapse", "connect", "tick", "use w2", "revoke w2", "restart from an older file"},
			refused: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			r := newCredRig(t)
			r.enroll(alice)
			a := newAPI(r.s, Options{})
			ids, held := map[string]string{}, map[string]Session{}
			hold := func(window string, ses Session, err error) {
				t.Helper()
				if err != nil || ses.Harness.Session != window {
					t.Fatalf("got session %q of window %q and %v, want one of window %q", ses.ID, ses.Harness.Session, err, window)
				}
				ids[window], held[window] = ses.ID, ses
				r.waitStream(t, alice, window)
			}
			for _, st := range row.steps {
				switch {
				case st == "bridge":
					ses, err := a.proxySession(ctx, alice, bridgeLane)
					hold("", ses, err)
				case st == "connect", st == "connect w1":
					_, before := r.checkins()
					ses, err := r.s.Session(ctx, alice, bridgeLane, true)
					hold(strings.TrimSpace(strings.TrimPrefix(st, "connect")), ses, err)
					if _, after := r.checkins(); ses.Harness.Session != "" && (after != before || !ses.Reused) {
						t.Fatalf("the start sent %d check-ins and got a reused session %v, want the live window as it is", after-before, ses.Reused)
					}
				case strings.HasPrefix(st, "start "):
					id := strings.TrimPrefix(st, "start ")
					ses, err := r.start(alice, id)
					hold(id, ses, err)
				case strings.HasPrefix(st, "revoke "):
					r.revokeWindow(t, alice, strings.TrimPrefix(st, "revoke "))
				case st == "tick":
					r.clock.Advance(10 * time.Second)
				case st == "refresh":
					r.clock.Advance(200 * time.Second)
					if ses := r.renewNow(t, held[""]); ses.ID != ids[""] || !ses.ExpiresAt.Equal(r.clock.Now().Add(tokenLife)) {
						t.Fatalf("the refresh left session %q until %v, want %q for a whole token life", ses.ID, ses.ExpiresAt, ids[""])
					}
				case strings.HasPrefix(st, "checkin again"):
					id := strings.TrimSpace(strings.TrimPrefix(st, "checkin again"))
					r.srv.expireSessions()
					ses := r.renewNow(t, held[id])
					if ses.ID == ids[id] || !ses.IssuedAt.Equal(r.clock.Now()) {
						t.Fatalf("the refused refresh left session %q of %v, want a new one from now", ses.ID, ses.IssuedAt)
					}
					ids[id] = ses.ID
				case strings.HasPrefix(st, "use "):
					id := strings.TrimPrefix(st, "use ")
					ses, err := r.s.Session(ctx, alice, localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: id}, false)
					hold(id, ses, err)
				case st == "lapse":
					r.clock.Advance(time.Hour)
				case st == "late":
					r.clock.Advance(tokenLife - 20*time.Second)
				case st == "wait":
					r.clock.Advance(10 * time.Minute)
				case st == "clock back":
					r.clock.Advance(-30 * time.Minute)
				case st == "restart":
					r.restart()
					a = newAPI(r.s, Options{})
				case st == "restart from an older file":
					r.stop()
					r.editSaved(t, alice, func(saved *savedSessions) {
						for i := range saved.Sessions {
							saved.Sessions[i].StartedAt, saved.Sessions[i].RevokedAt = time.Time{}, time.Time{}
						}
					})
					r.open()
					a = newAPI(r.s, Options{})
				default:
					t.Fatalf("unknown step %q", st)
				}
			}
			_, before := r.checkins()
			windows := r.windows(alice)
			got, err := a.proxySession(ctx, alice, bridgeLane)
			_, after := r.checkins()
			if now := r.windows(alice); !maps.Equal(now, windows) {
				t.Errorf("the bridge's call left the windows as %v, want them untouched as %v", now, windows)
			}
			if row.refused {
				var refused *Refused
				for range 4 {
					if !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Sentence != namelessRefusal {
						t.Fatalf("the bridge got session %q of window %q and %v, want the revoked refusal", got.ID, got.Harness.Session, err)
					}
					// The refusal holds while the bridge goes on calling.
					r.clock.Advance(200 * time.Second)
					got, err = a.proxySession(ctx, alice, bridgeLane)
					_, after = r.checkins()
				}
			} else if err != nil || got.Harness.Session != row.want || !got.ExpiresAt.After(r.clock.Now()) {
				t.Fatalf("the bridge got session %q of window %q and %v, want a live session of window %q", got.ID, got.Harness.Session, err, row.want)
			}
			if (after > before) != row.checkin {
				t.Errorf("the bridge's call sent %d check-ins, want one: %v", after-before, row.checkin)
			}
			if !row.refused && !row.checkin && got.ID != ids[row.want] {
				t.Errorf("the bridge got session %q, want the held %q", got.ID, ids[row.want])
			}
		})
	}
}

// TestStampOrdersByWallTime pins that a stamp is the wall time and carries no
// monotonic reading, which a restart would lose, and that it comes after
// every earlier one.
func TestStampOrdersByWallTime(t *testing.T) {
	now := time.Now()
	wall := now.Round(0)
	a := &account{}
	for _, step := range []struct {
		name      string
		now, want time.Time
	}{
		{"the first", now, wall},
		{"the same instant", now, wall.Add(1)},
		{"an hour on", now.Add(time.Hour), wall.Add(time.Hour)},
		{"the clock an hour back", now, wall.Add(time.Hour + 1)},
	} {
		if got := a.stamp(step.now); got != step.want {
			t.Errorf("%s: stamp %v, want %v", step.name, got, step.want)
		}
	}
}

// TestRevokedSentenceByCaller pins the sentence each caller of a revoked
// session reads, on every door. A caller that named its window reads that
// tool calls stay denied until the window starts again. A caller that named
// none, such as git in a plain terminal, cannot start one that way, so it
// reads what the user does instead. That holds also when the revoke comes
// between the lookup of the session and its use.
func TestRevokedSentenceByCaller(t *testing.T) {
	ctx := context.Background()
	window := localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w1"}
	noWindow := localapi.Harness{Name: "claude-code", Version: "2.1.0"}
	shell := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "ls"}
	git := func(path, body string, named bool) *http.Request {
		method := http.MethodPost
		if strings.Contains(path, "info/refs") {
			method = http.MethodGet
		}
		req := doorReq(method, path, body)
		if !named {
			req.Header.Del(localapi.HeaderHarnessSession)
		}
		return req
	}
	route := func(req *http.Request) func(*testing.T, *api) string {
		return func(t *testing.T, a *api) string {
			w := httptest.NewRecorder()
			a.routes().ServeHTTP(w, asCaller(req, alice.UID))
			if w.Code != http.StatusForbidden {
				t.Fatalf("answer = %d %q, want 403", w.Code, w.Body.String())
			}
			return refusalOf(t, w)
		}
	}
	post := func(path string, body any) func(*testing.T, *api) string {
		return func(t *testing.T, a *api) string {
			w := serveAs(a, alice.UID, http.MethodPost, path, body)
			if w.Code != http.StatusForbidden {
				t.Fatalf("answer = %d %q, want 403", w.Code, w.Body.String())
			}
			return refusalOf(t, w)
		}
	}
	rows := []struct {
		name string
		call func(*testing.T, *api) string
		want string
	}{
		{"git resolve from a plain terminal", route(git(localapi.RouteGitResolve, "", false)), namelessRefusal},
		{"git resolve in the window", route(git(localapi.RouteGitResolve, "", true)), namedRefusal},
		{"a git grant from a plain terminal", route(git(localapi.RouteGitGrant, `{"op":"fetch"}`, false)), namelessRefusal},
		{"a git grant in the window", route(git(localapi.RouteGitGrant, `{"op":"fetch"}`, true)), namedRefusal},
		{"a git fetch from a plain terminal", route(git(localapi.RouteGit+"info/refs?service=git-upload-pack", "", false)), namelessRefusal},
		{"straza mcp", route(proxyReq(http.MethodPost, localapi.RouteMCP, "{}")), namelessRefusal},
		{"a connect call", route(proxyReq(http.MethodGet, strings.TrimSuffix(localapi.RouteConnect, "/"), "")), namelessRefusal},
		{"a tool call of the window's hook", post(localapi.RouteDecide, localapi.DecideRequest{Harness: window, Event: shell}), namedRefusal},
		{"a tool call of a hook that names no window", post(localapi.RouteDecide, localapi.DecideRequest{Harness: noWindow, Event: shell}), namelessRefusal},
		{"a capture of the window's hook", post(localapi.RouteCapture,
			localapi.CaptureRequest{Harness: window, Kind: localapi.CapturePrompt, Text: "hi"}), namedRefusal},
		{"a capture that names no window", post(localapi.RouteCapture,
			localapi.CaptureRequest{Harness: noWindow, Kind: localapi.CapturePrompt, Text: "hi"}), namelessRefusal},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			r.revokeWindow(t, alice, "w1")
			if got := row.call(t, newAPI(r.s, Options{})); got != row.want {
				t.Errorf("the caller reads\n%s\nwant\n%s", got, row.want)
			}
		})
	}

	uses := []struct {
		name string
		use  func(*credStore, Session) error
	}{
		{"a decide", func(s *credStore, ses Session) error {
			_, err := s.Decide(ctx, ses, shell, "", "", nil)
			return err
		}},
		{"a proxied request", func(s *credStore, ses Session) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, ses.ServerURL+"/v1/echo", nil)
			if err != nil {
				return err
			}
			resp, err := s.Transport(ses).RoundTrip(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			return err
		}},
		{"a git resolve", func(s *credStore, ses Session) error {
			_, err := s.GitResolve(ctx, ses, gitRepoURL)
			return err
		}},
	}
	for _, lookup := range []struct {
		name string
		h    localapi.Harness
		want string
	}{{"that named the window", window, namedRefusal}, {"that named none", noWindow, namelessRefusal}} {
		for _, use := range uses {
			t.Run(use.name+" after a revoke that came behind a lookup "+lookup.name, func(t *testing.T) {
				r := newCredRig(t)
				r.enroll(alice)
				if _, err := r.start(alice, "w1"); err != nil {
					t.Fatal(err)
				}
				r.waitStream(t, alice, "w1")
				ses, err := r.s.Session(ctx, alice, lookup.h, false)
				if err != nil || ses.Harness.Session != "w1" {
					t.Fatalf("lookup: window %q and %v, want w1", ses.Harness.Session, err)
				}
				r.revokeWindow(t, alice, "w1")
				var refused *Refused
				if err := use.use(r.s, ses); !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Sentence != lookup.want {
					t.Errorf("the caller reads\n%v\nwant\n%s", err, lookup.want)
				}
			})
		}
	}
}

// TestStartThatChecksInAgainCountsAsAStart pins that a window the harness
// starts again after another window's revoke counts as started then, when the
// start checked in a new session, also once the window sits unused. A window
// that only refreshed its session does not.
func TestStartThatChecksInAgainCountsAsAStart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		idle    time.Duration // from the revoke to the start of w2
		again   bool          // the start checks in again
		refused bool
	}{
		{"the window had lapsed", time.Hour, true, false},
		{"the window was live", 30 * time.Second, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.srv.with(func() { r.srv.pushRefuse = 404 })
			r.enroll(alice)
			first, err := r.start(alice, "w2")
			if err != nil {
				t.Fatal(err)
			}
			r.clock.Advance(time.Second)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.clock.Advance(time.Second)
			r.revokeWindow(t, alice, "w1")
			r.clock.Advance(tc.idle)
			again, err := r.start(alice, "w2")
			if err != nil || (again.ID != first.ID) != tc.again {
				t.Fatalf("the start of w2 got session %q after %q and %v", again.ID, first.ID, err)
			}
			r.clock.Advance(6 * time.Minute)
			_, err = newAPI(r.s, Options{}).proxySession(context.Background(), alice, bridgeLane)
			var refused *Refused
			if errors.As(err, &refused) != tc.refused {
				t.Errorf("six minutes after the start a caller that names no window got %v, want refused %v", err, tc.refused)
			}
		})
	}
}

// TestStartRefreshesARefusedToken pins that a start of a window whose token
// strazad has just refused does not go on with that token, however young.
func TestStartRefreshesARefusedToken(t *testing.T) {
	r := newCredRig(t)
	r.srv.with(func() { r.srv.pushRefuse = 404 })
	r.enroll(alice)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	a := r.s.account(alice.UID)
	hs := a.sessions[sessKey{"claude-code", "w1"}]
	old := a.tokenOf(hs)
	a.reject(hs, old)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	if _, usable := a.usable(hs, r.clock.Now()); !usable || a.tokenOf(hs) == old {
		t.Error("the start kept the token that strazad refused")
	}
}
