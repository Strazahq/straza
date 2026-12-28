package service

import (
	"bytes"
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// fakeMCP is strazad's MCP route: the server session of every request it
// took, and how many more it answers with the 401 of a session whose state it
// lost, which it gives before it runs anything. forged puts the service's own
// marks on its answers. tools, when set, is the list it answers a tools/list
// with.
type fakeMCP struct {
	calls   []string
	expired int
	forged  bool
	tools   []string
}

func (f *fakeStrazad) serveMCP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	for _, h := range []string{localapi.HeaderHarnessProcess, localapi.HeaderPeriodic} {
		if got := r.Header.Get(h); got != "" {
			f.t.Errorf("strazad got %s %q, which stays on this machine", h, got)
		}
	}
	f.mu.Lock()
	if f.gateway.forged {
		w.Header().Set(localapi.HeaderRenewed, localapi.RenewedRefused)
		w.Header().Set(localapi.HeaderIdle, "1")
		w.Header().Set(localapi.HeaderNotSent, "1")
	}
	f.mu.Unlock()
	ses, ok := f.bound(w, r)
	if !ok {
		return
	}
	f.mu.Lock()
	expired, tools := f.gateway.expired > 0, f.gateway.tools
	if expired {
		f.gateway.expired--
	} else {
		f.gateway.calls = append(f.gateway.calls, ses.id)
	}
	f.mu.Unlock()
	if expired {
		f.fail(w, http.StatusUnauthorized, agentguard.SessionStateExpired)
		return
	}
	if tools != nil && bytes.Contains(body, []byte("tools/list")) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, toolsAnswer(tools...))
		return
	}
	f.ok(w, map[string]string{"ran": "yes"})
}

// bridge sends one request of alice's `straza mcp` for harness through the
// service's MCP route, with process as the harness process it names, empty for
// an older one, and body as its body.
func (r *credRig) bridge(harness, process string, body io.Reader) *httptest.ResponseRecorder {
	return r.bridgeSends(harness, process, false, body)
}

// bridgeSends is bridge, with periodic for a list that no call asked for.
func (r *credRig) bridgeSends(harness, process string, periodic bool, body io.Reader) *httptest.ResponseRecorder {
	return r.bridgeAsks(http.MethodPost, harness, process, periodic, body)
}

// bridgeAsks is bridgeSends with method.
func (r *credRig) bridgeAsks(method, harness, process string, periodic bool, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, localapi.BaseURL+localapi.RouteMCP, body)
	req.Header.Set(localapi.HeaderHarness, harness)
	req.Header.Set(localapi.HeaderHarnessVersion, "mcp")
	if process != "" {
		req.Header.Set(localapi.HeaderHarnessProcess, process)
	}
	if periodic {
		req.Header.Set(localapi.HeaderPeriodic, "1")
	}
	w := httptest.NewRecorder()
	newAPI(r.s, Options{}).routes().ServeHTTP(w, asCaller(req, alice.UID))
	return w
}

// lastCall returns the window whose session strazad took the last MCP request
// under.
func (r *credRig) lastCall(t *testing.T) string {
	t.Helper()
	r.srv.mu.Lock()
	calls := slices.Clone(r.srv.gateway.calls)
	r.srv.mu.Unlock()
	if len(calls) == 0 {
		t.Fatal("no MCP request reached strazad")
	}
	for _, ss := range r.s.Status(alice).Sessions {
		if ss.SessionID == calls[len(calls)-1] {
			return ss.Harness.Session
		}
	}
	t.Fatalf("strazad took the request under %q, which the service does not hold", calls[len(calls)-1])
	return ""
}

// harnessStart sends the session start of a harness's hook, or of its bridge
// when window is empty, which names process.
func (r *credRig) harnessStart(harness, window, process string) *httptest.ResponseRecorder {
	version := "2.1.0"
	if window == "" {
		version = "mcp"
	}
	return serveAs(newAPI(r.s, Options{}), alice.UID, http.MethodPost, localapi.RouteSessions, localapi.SessionRequest{
		Harness: localapi.Harness{Name: harness, Version: version, Session: window}, Process: process})
}

// play runs one step of a process table and reports whether it knew it:
//   - "start w1 by p1", a session start of claude-code's window w1 from the
//     harness process p1, or without by of an older hook, and "start codex:t1
//     by p1" for another harness
//   - "revoke w1", "restart" of the service, and "restart from an older file",
//     whose sessions name no process
//   - "tick" of 10 s, "lapse" of an hour, and "clock back" by half an hour
//   - "renew w1", so that window expires last
func (r *credRig) play(t *testing.T, step string) {
	t.Helper()
	word, rest, _ := strings.Cut(step, " ")
	switch {
	case word == "start":
		window, process, _ := strings.Cut(rest, " by ")
		harness := "claude-code"
		if h, id, ok := strings.Cut(window, ":"); ok {
			harness, window = h, id
		}
		if w := r.harnessStart(harness, window, process); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step, w.Code, w.Body.String())
		}
		r.waitStream(t, alice, window)
	case word == "revoke":
		r.revokeWindow(t, alice, rest)
	case word == "renew":
		ses, err := r.s.Session(context.Background(), alice, localapi.Harness{Name: "claude-code", Session: rest}, false)
		if err != nil {
			t.Fatal(err)
		}
		r.renewNow(t, ses)
	case step == "tick":
		r.clock.Advance(10 * time.Second)
	case step == "lapse":
		r.clock.Advance(time.Hour)
	case step == "clock back":
		r.clock.Advance(-30 * time.Minute)
	case step == "restart":
		r.restart()
	case step == "restart from an older file":
		r.stop()
		r.editSaved(t, alice, func(saved *savedSessions) {
			for i := range saved.Sessions {
				saved.Sessions[i].Process, saved.Sessions[i].BoundAt = "", time.Time{}
			}
		})
		r.open()
	default:
		t.Fatalf("unknown step %q", step)
	}
}

// bridgeRefusal is what the `straza mcp` of a window reads after a push
// revoked it, word for word. `straza connect` brings that window nothing, so
// the sentence does not name it.
const bridgeRefusal = "session revoked (kill-switch push from the server). Nothing runs under it until a new session starts. " +
	"If only this session was revoked, the user starts a new one by opening a new window of the harness. " +
	"If the device or user was disabled, that is refused until an administrator re-enables it. Inform the user and stop."

// The processes of the tables below, each as a client names it.
const (
	p1    = "101@1766480000000000000"
	p2    = "202@1766480001000000000"
	again = "101@1766489999000000000" // the id of p1, used again later
	p3    = "303@1766480002000000000"
)

// TestBridgeGetsTheWindowOfItsProcess pins the window whose session strazad
// sees on a request of `straza mcp`: the one its harness process runs, which
// is the one that process started last, or the refusal when that one was
// revoked, whatever other windows live. Only that window is renewed. Where no
// window names the process, and for an older bridge or an older hook, the
// usable window that expires last is used as before.
func TestBridgeGetsTheWindowOfItsProcess(t *testing.T) {
	type call struct {
		process string // the process the bridge names, empty for an older one
		want    string // the window whose session strazad sees
		refused bool
		checkin bool // the call checked in a new session
	}
	rows := []struct {
		name  string
		steps []string
		calls []call
	}{
		{"two live windows",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2},
			[]call{{process: p1, want: "w1"}, {process: p2, want: "w2"}, {process: p1, want: "w1"}}},
		{"two live windows, the first one expiring last",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "tick", "renew w1"},
			[]call{{process: p1, want: "w1"}, {process: p2, want: "w2"}}},
		{"a cleared window, the old one expiring last",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "tick", "renew w1"},
			[]call{{process: p1, want: "w2"}}},
		{"a cleared window whose old one was revoked",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "revoke w1"},
			[]call{{process: p1, want: "w2"}}},
		{"a cleared window that was revoked, the old one live",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "revoke w2"},
			[]call{{process: p1, refused: true}}},
		{"a return to the older window while it is live",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "start w1 by " + p1},
			[]call{{process: p1, want: "w1"}}},
		{"a return to the older window after it lapsed",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "lapse", "start w1 by " + p1, "renew w2"},
			[]call{{process: p1, want: "w1"}}},
		{"a return to the older window and a restart",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "start w1 by " + p1, "restart"},
			[]call{{process: p1, want: "w1"}}},
		{"a return to the older window on a clock that stepped back",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "clock back", "start w1 by " + p1},
			[]call{{process: p1, want: "w1"}}},
		{"a clear on a clock that stepped back at a restart",
			[]string{"start w1 by " + p1, "restart", "clock back", "start w2 by " + p1},
			[]call{{process: p1, want: "w2"}}},
		{"a return, then a clear on a clock that stepped back at a restart",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p1, "tick", "start w1 by " + p1, "restart", "clock back", "start w2 by " + p1},
			[]call{{process: p1, want: "w2"}}},
		{"a revoked window beside a live one of another process",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w1"},
			[]call{{process: p1, refused: true}, {process: p2, want: "w2"}, {process: p1, refused: true}}},
		{"a revoked window that started again",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w1", "tick", "start w1 by " + p1, "renew w2"},
			[]call{{process: p1, want: "w1"}}},
		{"a window that another process took up",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "tick", "start w1 by " + p3, "tick", "renew w2"},
			[]call{{process: p3, want: "w1"}, {process: p1, want: "w2"}}},
		{"a lapsed window of the process",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "lapse", "renew w2"},
			[]call{{process: p1, want: "w1", checkin: true}, {process: p1, want: "w1"}}},
		{"a lapsed window of another process",
			[]string{"start w1 by " + p1, "lapse"},
			[]call{{process: p2, want: "", checkin: true}}},
		{"a process that no window names",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2},
			[]call{{process: p3, want: "w2"}}},
		{"a process that names itself in no known way",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2},
			[]call{{process: strings.Repeat("9", localapi.ProcessMax+1), want: "w2"}}},
		{"a process id that is used again",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w1"},
			[]call{{process: again, want: "w2"}, {process: p1, refused: true}}},
		{"an older bridge",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w1"},
			[]call{{want: "w2"}}},
		{"an older hook",
			[]string{"start w1", "tick", "start w2"},
			[]call{{process: p1, want: "w2"}}},
		{"an agent that an agent started in its window",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w2"},
			[]call{{process: p1, want: "w1"}, {process: p2, refused: true}}},
		{"an agent started in a window of an older hook",
			[]string{"start w1", "tick", "start w2 by " + p2, "tick", "renew w1", "revoke w2"},
			[]call{{process: p1, want: "w1"}}},
		{"a program that started the harness, beside its revoked window",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w1"},
			[]call{{process: p3, want: "w2"}}},
		{"a program that started the harness, after its window lapsed",
			[]string{"start w1 by " + p1, "lapse"},
			[]call{{process: p3, want: "", checkin: true}}},
		{"a window of another harness",
			[]string{"start w1 by " + p2, "tick", "start codex:t1 by " + p1},
			[]call{{process: p1, want: "w1"}}},
		{"a restart",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "restart"},
			[]call{{process: p1, want: "w1"}, {process: p2, want: "w2"}}},
		{"a restart after a revoke",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w1", "restart"},
			[]call{{process: p1, refused: true}, {process: p2, want: "w2"}}},
		{"a sessions file from before the process was kept",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "restart from an older file"},
			[]call{{process: p1, want: "w2"}}},
		{"and the next start of the window",
			[]string{"start w1 by " + p1, "tick", "start w2 by " + p2, "restart from an older file", "start w1 by " + p1, "renew w2"},
			[]call{{process: p1, want: "w1"}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			for _, step := range row.steps {
				r.play(t, step)
			}
			for i, c := range row.calls {
				windows := r.windows(alice)
				_, before := r.checkins()
				w := r.bridge("claude-code", c.process, strings.NewReader("{}"))
				_, after := r.checkins()
				now := r.windows(alice)
				if c.checkin {
					delete(windows, c.want)
					delete(now, c.want)
				}
				if !maps.Equal(now, windows) {
					t.Errorf("call %d left the windows as %v, want them untouched as %v", i+1, now, windows)
				}
				if (after > before) != c.checkin {
					t.Errorf("call %d sent %d check-ins, want one: %v", i+1, after-before, c.checkin)
				}
				if c.refused {
					if w.Code != http.StatusForbidden || refusalOf(t, w) != bridgeRefusal || w.Header().Get(localapi.HeaderNotSent) == "" {
						t.Errorf("call %d answered %d %q, want the refusal that tells a person what to do", i+1, w.Code, w.Body.String())
					}
					continue
				}
				if w.Code != http.StatusOK {
					t.Fatalf("call %d answered %d %q", i+1, w.Code, w.Body.String())
				}
				if got := r.lastCall(t); got != c.want {
					t.Errorf("call %d reached strazad under window %q, want %q", i+1, got, c.want)
				}
			}
		})
	}
}

// TestBridgeBeforeItsWindow pins a `straza mcp` that starts before the session
// start hook of its window: it runs on a session of its own, and the next
// request after the hook goes to the window. The session of its own never
// counts as a window of the process.
func TestBridgeBeforeItsWindow(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	call := func(want string) {
		t.Helper()
		if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != http.StatusOK {
			t.Fatalf("the bridge's call answered %d %s", w.Code, w.Body.String())
		}
		if got := r.lastCall(t); got != want {
			t.Errorf("the bridge's call reached strazad under window %q, want %q", got, want)
		}
	}
	// Two bridges of one harness, so the second start reuses the session of the
	// first one.
	for range 2 {
		if w := r.harnessStart("claude-code", "", p1); w.Code != http.StatusOK {
			t.Fatalf("a bridge's start answered %d %s", w.Code, w.Body.String())
		}
	}
	call("")
	if hs := r.s.account(alice.UID).sessions[sessKey{"claude-code", ""}]; hs == nil || hs.process != "" {
		t.Errorf("the bridge's own session is held as %+v, want one that names no process", hs)
	}
	r.play(t, "start w2 by "+p2)
	call("w2")
	r.play(t, "start w1 by "+p1)
	r.play(t, "tick")
	r.play(t, "renew w2")
	call("w1")
}

// TestBridgeStartOfItsWindow pins the session start of `straza mcp`, which
// names no window and its parent process. A live window of that process is
// reused, a lapsed one checked in again, and a revoked one answers the
// refusal and stays revoked, also while another window lives. Where no window
// names the process, the start checks in a session as before, also after
// another window's revoke.
func TestBridgeStartOfItsWindow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		steps   []string
		process string
		window  string // the window whose session the start answers
		reused  bool
		refused bool
		checkin bool
	}{
		{name: "a live window", steps: []string{"start w1 by " + p1, "tick", "start w2 by " + p2}, process: p1, window: "w1", reused: true},
		{name: "a lapsed window", steps: []string{"start w1 by " + p1, "tick", "start w2 by " + p2, "lapse", "renew w2"},
			process: p1, window: "w1", checkin: true},
		{name: "a revoked window", steps: []string{"start w1 by " + p1, "revoke w1"}, process: p1, refused: true},
		{name: "a revoked window beside a live one", steps: []string{"start w1 by " + p1, "tick", "start w2 by " + p2, "revoke w1"},
			process: p1, refused: true},
		{name: "a new process after a revoke", steps: []string{"start w1 by " + p1, "revoke w1", "tick"}, process: p2, checkin: true},
		{name: "a new process beside a live window", steps: []string{"start w1 by " + p1}, process: p2, window: "w1", reused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			for _, step := range tc.steps {
				r.play(t, step)
			}
			_, before := r.checkins()
			w := r.harnessStart("claude-code", "", tc.process)
			if _, after := r.checkins(); (after > before) != tc.checkin {
				t.Errorf("the start sent %d check-ins, want one: %v", after-before, tc.checkin)
			}
			if tc.refused {
				if w.Code != http.StatusForbidden || refusalOf(t, w) != bridgeRefusal {
					t.Errorf("the start answered %d %q, want the revoked refusal", w.Code, w.Body.String())
				}
				if w := r.bridge("claude-code", tc.process, strings.NewReader("{}")); w.Code != http.StatusForbidden {
					t.Errorf("a call after the refused start answered %d, want the refusal to hold", w.Code)
				}
				return
			}
			if w.Code != http.StatusOK {
				t.Fatalf("the start answered %d %s", w.Code, w.Body.String())
			}
			got, reused := sessionOf(t, r, w)
			if got != tc.window || reused != tc.reused {
				t.Errorf("the start answered window %q, reused %v, want %q and %v", got, reused, tc.window, tc.reused)
			}
		})
	}
}

// sessionOf returns the window of the session that w, the answer to a session
// start, names, and whether the start reused it.
func sessionOf(t *testing.T, r *credRig, w *httptest.ResponseRecorder) (string, bool) {
	t.Helper()
	for _, ss := range r.s.Status(alice).Sessions {
		if strings.Contains(w.Body.String(), `"`+ss.SessionID+`"`) {
			return ss.Harness.Session, strings.Contains(w.Body.String(), `"reused":true`)
		}
	}
	t.Fatalf("the service holds no session of the answer %s", w.Body.String())
	return "", false
}

// TestBridgeAfterARefusedToken pins what a role change or a restart of strazad
// does to a bridge: strazad answers its call with a 401, the window's own
// session is renewed, and the call goes through under it. The bridge opens no
// second session, so the revoke of the window stops its calls.
func TestBridgeAfterARefusedToken(t *testing.T) {
	for _, tc := range []struct {
		name string
		lose func(f *fakeStrazad)
		same bool // the window keeps its server session
	}{
		{"strazad lost the state of the session", func(f *fakeStrazad) { f.with(func() { f.gateway.expired = 1 }) }, true},
		{"strazad no longer takes the token", func(f *fakeStrazad) { f.expireSessions() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			r.play(t, "start w1 by "+p1)
			first := r.s.Status(alice).Sessions[0].SessionID
			tc.lose(r.srv)
			for range 2 {
				if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != http.StatusOK || w.Header().Get(localapi.HeaderRenewed) != "" {
					t.Fatalf("the call answered %d %s, marked %q", w.Code, w.Body.String(), w.Header().Get(localapi.HeaderRenewed))
				}
			}
			held := r.s.Status(alice).Sessions
			if len(held) != 1 || held[0].Harness.Session != "w1" || held[0].Harness.Version != "2.1.0" || (held[0].SessionID == first) != tc.same {
				t.Fatalf("the service holds %+v, want the window's own session alone", held)
			}
			if got := r.lastCall(t); got != "w1" {
				t.Errorf("the call reached strazad under window %q, want w1", got)
			}
			r.waitStream(t, alice, "w1")
			r.srv.pushEvents <- "revocation"
			waitFor(t, "the revocation", func() bool { return r.s.Status(alice).Sessions[0].Revoked != "" })
			before := len(r.srv.gateway.calls)
			if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != http.StatusForbidden || refusalOf(t, w) != bridgeRefusal {
				t.Errorf("after the revoke of the window the bridge's call answered %d %s", w.Code, w.Body.String())
			}
			if n := len(r.srv.gateway.calls); n != before {
				t.Errorf("the refused call reached strazad")
			}
		})
	}
}

// TestRevokedBetweenLookupAndUse pins that a bridge reads the refusal of a
// window's bridge also when the revoke of its window comes after the lookup,
// by a push or by the refusal of the renewal the request itself needs.
func TestRevokedBetweenLookupAndUse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revoke func(t *testing.T, r *credRig)
		want   string
	}{
		{"a push", func(t *testing.T, r *credRig) { r.revokeWindow(t, alice, "w1") }, bridgeRefusal},
		{"a refused renewal", func(t *testing.T, r *credRig) {
			r.play(t, "lapse")
			r.srv.with(func() { r.srv.checkinRefuse = "this user is disabled." })
		}, revokedBridgeSentence("this user is disabled.")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			r.play(t, "start w1 by "+p1)
			c := alice
			c.Process = p1
			ses, err := newAPI(r.s, Options{}).proxySession(context.Background(), c, bridgeLane)
			if err != nil || ses.Harness.Session != "w1" || ses.Nameless || !ses.ByProcess {
				t.Fatalf("the lookup got %+v and %v, want w1 by its process", ses, err)
			}
			tc.revoke(t, r)
			req := httptest.NewRequest(http.MethodGet, ses.ServerURL+"/mcp", nil)
			if _, err := r.s.Transport(ses).RoundTrip(req); err == nil || err.Error() != tc.want {
				t.Errorf("the request answered %v, want %q", err, tc.want)
			}
		})
	}
}

// TestBridgeWhoseRenewalIsRefused pins that a bridge reads the refusal of a
// caller that named no window also when its own call renews the lapsed window
// and strazad refuses that for good.
func TestBridgeWhoseRenewalIsRefused(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	r.play(t, "lapse")
	r.srv.with(func() { r.srv.checkinRefuse = "this user is disabled." })
	want := revokedBridgeSentence("this user is disabled.")
	for range 2 {
		if w := r.bridge("claude-code", p1, strings.NewReader("{}")); w.Code != http.StatusForbidden || refusalOf(t, w) != want {
			t.Errorf("the bridge reads %d %s, want 403 %q", w.Code, w.Body.String(), want)
		}
	}
}

// TestConcurrentStartsOfOneWindow pins that a session start which waited for
// another start of the same window, and then reuses its session, still leaves
// its own process on the window.
func TestConcurrentStartsOfOneWindow(t *testing.T) {
	r := newCredRig(t)
	r.srv.with(func() { r.srv.pushRefuse = http.StatusNotFound })
	r.enroll(alice)
	gate := make(chan struct{})
	r.srv.delay = func(int64) <-chan struct{} { return gate }
	codes := make(chan int, 2)
	start := func(process string) { codes <- r.harnessStart("claude-code", "w1", process).Code }
	_, before := r.checkins()
	go start(p1)
	waitFor(t, "the first start's check-in", func() bool { _, n := r.checkins(); return n > before })
	go start(p2)
	time.Sleep(100 * time.Millisecond) // the second start is past its lookup and waits for the key
	close(gate)
	for range 2 {
		if code := <-codes; code != http.StatusOK {
			t.Fatalf("a start answered %d", code)
		}
	}
	if _, after := r.checkins(); after != before+1 {
		t.Fatalf("the two starts sent %d check-ins, want the second to reuse the first one's session", after-before)
	}
	if own := r.s.account(alice.UID).processWindow("claude-code", p2); own == nil || own.s.Harness.Session != "w1" {
		t.Errorf("the process of the second start runs %+v, want w1", own)
	}
}
