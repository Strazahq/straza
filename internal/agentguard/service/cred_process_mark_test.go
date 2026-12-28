package service

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestRenewedMark pins the mark on strazad's 401 that lets the bridge tell the
// agent that the client renewed the session. RenewedRefused stands on a 401 to
// a token minted after the first one, and RenewedSince on the 401 to a request
// too large to be sent again, whose repeat goes out under the new token. A
// renewal that failed and a move to another live session carry none, and a mark
// that strazad's own answer carries is dropped.
func TestRenewedMark(t *testing.T) {
	small := func() io.Reader { return strings.NewReader("{}") }
	large := func() io.Reader { return io.NopCloser(bytes.NewReader(make([]byte, maxReplayBody+1))) }
	for _, tc := range []struct {
		name    string
		steps   []string
		process string
		expired int // how many requests strazad answers with its 401
		setup   func(f *fakeStrazad)
		body    func() io.Reader
		status  int
		mark    string
		next    int    // the status of the same request sent again
		again   string // and its mark
	}{
		{name: "a 401 before and after the renewal", expired: 2, body: small, status: 401, mark: localapi.RenewedRefused, next: 200},
		{name: "a 401 before the renewal alone", expired: 1, body: small, status: 200, next: 200},
		{name: "a renewal that failed", expired: 1, setup: func(f *fakeStrazad) { f.lanes.refreshFail = http.StatusBadGateway },
			body: small, status: 401, next: 200},
		{name: "a request too large to be sent again", setup: func(f *fakeStrazad) { f.sessions = map[string]fakeSession{} },
			body: large, status: 401, mark: localapi.RenewedSince, next: 200},
		{name: "a request too large to be sent again, refused twice", expired: 2,
			body: large, status: 401, mark: localapi.RenewedSince, next: 401, again: localapi.RenewedSince},
		{name: "a request too large to be sent again, with a renewal that failed", expired: 2,
			setup: func(f *fakeStrazad) { f.lanes.refreshFail = http.StatusBadGateway }, body: large, status: 401, next: 401},
		{name: "marks of strazad's own on a refusal", expired: 1, setup: func(f *fakeStrazad) {
			f.gateway.forged, f.lanes.refreshFail = true, http.StatusBadGateway
		}, body: small, status: 401, next: 200},
		{name: "a bridge whose process has no window, and a new session", process: p2, expired: 2, body: small, status: 401, mark: localapi.RenewedRefused, next: 200},
		{name: "a bridge whose process has no window, and another live window", steps: []string{"tick", "start w2 by " + p3},
			process: p2, expired: 2, body: small, status: 401, next: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			for _, step := range append([]string{"start w1 by " + p1}, tc.steps...) {
				r.play(t, step)
			}
			r.play(t, "tick")
			process := tc.process
			if process == "" {
				process = p1
			}
			r.srv.with(func() {
				r.srv.gateway.expired = tc.expired
				if tc.setup != nil {
					tc.setup(r.srv)
				}
			})
			w := r.bridge("claude-code", process, tc.body())
			if mark := w.Header().Get(localapi.HeaderRenewed); w.Code != tc.status || mark != tc.mark {
				t.Errorf("the request answered %d with the mark %q, want %d and %q", w.Code, mark, tc.status, tc.mark)
			}
			if got := w.Header().Get(localapi.HeaderIdle) + w.Header().Get(localapi.HeaderNotSent); got != "" {
				t.Errorf("the answer carries marks of the service %q that strazad made up", got)
			}
			w = r.bridge("claude-code", process, tc.body())
			if mark := w.Header().Get(localapi.HeaderRenewed); w.Code != tc.next || mark != tc.again {
				t.Errorf("the request sent again answered %d with the mark %q, want %d and %q", w.Code, mark, tc.next, tc.again)
			}
		})
	}
}

// TestBoundProcess pins what the service takes as a process from a session
// start and from the bridge's header: a name of at most ProcessMax bytes, with
// a longer one ignored and never refused.
func TestBoundProcess(t *testing.T) {
	most := strings.Repeat("7", localapi.ProcessMax)
	for _, tc := range []struct{ name, in, want string }{
		{"none", "", ""}, {"a process", p1, p1}, {"a name at the bound", most, most}, {"a name over the bound", most + "7", ""},
		{"a name of 32 KiB", strings.Repeat("7", 32<<10), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := proxyDouble(t, func(http.ResponseWriter, *http.Request) {})
			f.engine = apiEngine(t, apiOfflineDoc, 900)
			a, _ := testAPI(f, false)
			w := serveAs(a, "1000", http.MethodPost, localapi.RouteSessions,
				localapi.SessionRequest{Harness: localapi.Harness{Name: "claude-code", Session: "w1"}, Process: tc.in})
			req := proxyReq(http.MethodPost, localapi.RouteMCP, "{}")
			req.Header.Set(localapi.HeaderHarnessProcess, tc.in)
			w2 := httptest.NewRecorder()
			a.routes().ServeHTTP(w2, asCaller(req, "1000"))
			if w.Code != http.StatusOK || w2.Code != http.StatusOK || len(f.sessionCalls) != 2 {
				t.Fatalf("the start answered %d and the bridge %d after %d lookups", w.Code, w2.Code, len(f.sessionCalls))
			}
			for _, c := range f.sessionCalls {
				if c.caller.Process != tc.want || c.caller.Periodic {
					t.Errorf("start %v takes the caller %+v, want the process %q", c.start, c.caller, tc.want)
				}
			}
		})
	}
}

// TestDecideReadsNoProcess pins that the decide, capture and git lanes go by
// the window a request names and by no process, whatever header a caller adds.
func TestDecideReadsNoProcess(t *testing.T) {
	f := &apiDouble{session: liveSession(), engine: apiEngine(t, apiOfflineDoc, 900)}
	f.git.resolve = func(Session, string) (bool, error) { return true, nil }
	a, _ := testAPI(f, false)
	h := `{"harness":{"name":"claude-code"},`
	git := doorReq(http.MethodPost, localapi.RouteGitResolve, "")
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodPost, localapi.BaseURL+localapi.RouteDecide, strings.NewReader(h+`"event":{"kind":"tool.pre","tool":"shell.exec","command":"ls"}}`)),
		httptest.NewRequest(http.MethodPost, localapi.BaseURL+localapi.RouteCapture, strings.NewReader(h+`"kind":"prompt","text":"hi"}`)),
		git,
	} {
		f.sessionCalls = nil
		req.Header.Set(localapi.HeaderHarnessProcess, p1)
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, asCaller(req, "1000"))
		if len(f.sessionCalls) != 1 || f.sessionCalls[0].caller.Process != "" {
			t.Errorf("%s answered %d after %+v, want one lookup with no process", req.URL.Path, w.Code, f.sessionCalls)
		}
	}
}

// TestStartsOfOneWindowSaveOnce pins that a loop of session starts of a live
// window writes no sessions file, whatever windows of other processes and of
// older hooks started since, and that a start which moves its process to
// another window writes one.
func TestStartsOfOneWindowSaveOnce(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	r.play(t, "start w2 by "+p1)
	r.play(t, "start w3 by "+p2)
	r.play(t, "start w4")
	r.play(t, "start w5")
	saves := 0
	old := writeSaved
	writeSaved = func(path string, raw []byte) error { saves++; return old(path, raw) }
	t.Cleanup(func() { writeSaved = old })
	for range 5 {
		r.play(t, "start w2 by "+p1)
		r.play(t, "start w4")
	}
	if saves != 0 {
		t.Errorf("starts of windows that their processes run already wrote %d files, want none", saves)
	}
	r.play(t, "start w1 by "+p1)
	if saves != 1 {
		t.Errorf("a start that moves the process to the other window wrote %d files, want one", saves)
	}
}
