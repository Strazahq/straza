package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/filesend"
)

// uploadDoor is the fake strazad's side of the requests with files: it checks
// the session and the proof as strazad does before it reads the body, and then
// lets take answer.
type uploadDoor struct {
	take func(w http.ResponseWriter, r *http.Request, ses fakeSession)
	mu   sync.Mutex
	seen []*http.Request // every request with files, refused or not
	ran  []string        // the session of each one that passed the checks
	// expired is how many more get the 401 of a lost session state.
	expired int
}

// withUploads puts d in front of r's fake strazad. It must run before the
// service sends anything.
func (r *credRig) withUploads(d *uploadDoor) *uploadDoor {
	serve := r.srv.srv.Config.Handler
	r.srv.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasPrefix(req.Header.Get("Content-Type"), "multipart/related") {
			serve.ServeHTTP(w, req)
			return
		}
		w.Header().Set("DPoP-Nonce", r.srv.nonce(r.clock.Now()))
		d.mu.Lock()
		d.seen = append(d.seen, req)
		d.mu.Unlock()
		ses, ok := r.srv.bound(w, req)
		if !ok {
			return
		}
		d.mu.Lock()
		expired := d.expired > 0
		if expired {
			d.expired--
		} else {
			d.ran = append(d.ran, ses.id)
		}
		d.mu.Unlock()
		switch {
		case expired:
			r.srv.fail(w, http.StatusUnauthorized, "Straza: session state expired. Check in again")
		case d.take != nil:
			d.take(w, req, ses)
		default:
			_, _ = io.Copy(io.Discard, req.Body)
			r.srv.ok(w, map[string]string{"ran": "yes"})
		}
	})
	return d
}

// countedBody counts what is read of an upload.
type countedBody struct {
	r    io.Reader
	read atomic.Int64
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.read.Add(int64(n))
	return n, err
}

// local serves the routes of r's service for alice over real connections.
func (r *credRig) local() *httptest.Server {
	routes := newAPI(r.s, Options{}).routes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { routes.ServeHTTP(w, asCaller(req, alice.UID)) }))
	r.t.Cleanup(srv.Close)
	return srv
}

// upload sends one request with files of alice's bridge to the service's MCP
// route, with a body of length bytes, for the session named.
func (r *credRig) upload(process, session string, body io.Reader, length int64) (*httptest.ResponseRecorder, error) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, r.local().URL+localapi.RouteMCP, body)
	if err != nil {
		r.t.Fatal(err)
	}
	req.ContentLength = length
	for k, v := range map[string]string{localapi.HeaderHarness: "claude-code", localapi.HeaderHarnessVersion: "mcp", localapi.HeaderHarnessProcess: process,
		"Content-Type": `multipart/related; boundary=b; type="application/json"`, "Expect": "100-continue", filesend.HeaderFiles: "1", filesend.HeaderSession: session} {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := localapi.UploadTransport(&http.Transport{}).RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	w := httptest.NewRecorder()
	w.Code = resp.StatusCode
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	if _, err := io.Copy(w.Body, resp.Body); err != nil {
		return nil, err
	}
	return w, nil
}

// small is upload with a few bytes for a body.
func (r *credRig) small(process, session string) *httptest.ResponseRecorder {
	r.t.Helper()
	w, err := r.upload(process, session, strings.NewReader("files"), 5)
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

// idOf returns the server session of alice's window.
func (r *credRig) idOf(t *testing.T, window string) string {
	t.Helper()
	for _, ss := range r.s.Status(alice).Sessions {
		if ss.Harness.Session == window {
			return ss.SessionID
		}
	}
	t.Fatalf("the service holds no window %q", window)
	return ""
}

// TestUploadSession pins the session a request with files goes under: the one
// strazad named, whatever the lookup of another request would give by now. A
// revoked one refuses, also when another window lives. An id that the service
// does not hold, or holds for another harness, gets today's lookup.
func TestUploadSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		steps   []string
		process string
		session string // the window whose session strazad named
		after   []string
		want    string // the window whose session strazad sees
		refused string // the refusal of a revoked session
	}{
		{name: "the window of the process", steps: []string{"start w1 by " + p1, "tick", "start w2 by " + p2}, process: p1, session: "w1", want: "w1"},
		{name: "a clear between the two requests", steps: []string{"start w1 by " + p1}, process: p1, session: "w1", after: []string{"tick", "start w2 by " + p1}, want: "w1"},
		{name: "a caller without a process, and another window that expires last by now", steps: []string{"start w1"}, session: "w1",
			after: []string{"tick", "start w2"}, want: "w1"},
		{name: "a revoke between the two requests", steps: []string{"start w1 by " + p1}, process: p1, session: "w1", after: []string{"revoke w1"}, refused: revokedBridgeSentence("kill-switch push from the server")},
		{name: "a revoke beside a live window", steps: []string{"start w1", "tick", "start w2"}, session: "w1", after: []string{"revoke w1"}, refused: namelessRefusal},
		{name: "a window that lapsed and is renewed by its own process", steps: []string{"start w1 by " + p1}, process: p1, session: "w1", after: []string{"lapse"}, want: "w1"},
		{name: "a window that lapsed, for a caller that may not renew it", steps: []string{"start w1"}, session: "w1", after: []string{"lapse", "tick", "start w2"}, want: "w2"},
		{name: "a restart between the two requests", steps: []string{"start w1 by " + p1, "tick", "start w2 by " + p2}, process: p1, session: "w1", after: []string{"restart"}, want: "w1"},
		{name: "a session nobody holds", steps: []string{"start w1 by " + p1, "tick", "start w2 by " + p2}, process: p1, session: "gone", want: "w1"},
		{name: "a session of another harness", steps: []string{"start codex:t1 by " + p2, "tick", "start w1 by " + p1}, process: p1, session: "t1", want: "w1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			d := r.withUploads(&uploadDoor{})
			r.enroll(alice)
			for _, step := range tc.steps {
				r.play(t, step)
			}
			id := "0199-gone"
			if tc.session != "gone" {
				id = r.idOf(t, tc.session)
			}
			for _, step := range tc.after {
				r.play(t, step)
			}
			w := r.small(tc.process, id)
			if tc.refused != "" {
				if w.Code != http.StatusForbidden || refusalOf(t, w) != tc.refused || w.Header().Get(localapi.HeaderNotSent) == "" || len(d.seen) != 0 {
					t.Errorf("the upload answered %d %s, and strazad got %d", w.Code, w.Body.String(), len(d.seen))
				}
				return
			}
			if w.Code == http.StatusUnauthorized { // the bridge sends it once more
				w = r.small(tc.process, id)
			}
			if w.Code != http.StatusOK || len(d.ran) != 1 || d.ran[0] != r.idOf(t, tc.want) {
				t.Errorf("the upload answered %d %s under %q, want the session of %s, %s", w.Code, w.Body.String(), d.ran, tc.want, r.idOf(t, tc.want))
			}
			for _, req := range d.seen {
				if req.Header.Get(filesend.HeaderSession) != "" || req.Header.Get(localapi.HeaderHarnessProcess) != "" || req.Header.Get(filesend.HeaderFiles) != "1" {
					t.Errorf("strazad got the headers %v", req.Header)
				}
			}
		})
	}
}

// TestUploadRefusedToken pins a 401 to a request with files: the service has
// read nothing of the body, sends nothing again, and has renewed what the 401
// named before it hands it on, so the repeat of the bridge goes through. The
// mark says when the session got a new token.
func TestUploadRefusedToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		process string
		lose    func(t *testing.T, r *credRig, d *uploadDoor)
		marked  bool
	}{
		{"a stale nonce", p1, func(t *testing.T, r *credRig, _ *uploadDoor) {
			// The nonce goes stale while the token still has time.
			r.play(t, "renew w1")
			r.clock.Advance(150 * time.Second)
		}, false},
		{"a lost session state", p1, func(_ *testing.T, _ *credRig, d *uploadDoor) { d.expired = 1 }, true},
		{"a token strazad no longer takes", p1, func(_ *testing.T, r *credRig, _ *uploadDoor) { r.srv.expireSessions() }, true},
		{"a renewal that fails", p1, func(_ *testing.T, r *credRig, d *uploadDoor) {
			d.expired = 1
			r.srv.with(func() { r.srv.lanes.refreshFail = http.StatusBadGateway })
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			d := r.withUploads(&uploadDoor{})
			r.enroll(alice)
			r.play(t, "start w1 by "+p1)
			r.play(t, "tick")
			id := r.idOf(t, "w1")
			tc.lose(t, r, d)
			body := &countedBody{r: strings.NewReader("files")}
			w, err := r.upload(tc.process, id, body, 5)
			if err != nil {
				t.Fatal(err)
			}
			if marked := w.Header().Get(localapi.HeaderRenewed) == localapi.RenewedSince; w.Code != http.StatusUnauthorized || marked != tc.marked {
				t.Fatalf("the upload answered %d %s, marked %v, want 401 and %v", w.Code, w.Body.String(), marked, tc.marked)
			}
			if n := body.read.Load(); n != 0 || len(d.seen) != 1 {
				t.Errorf("the service read %d bytes of the refused upload and sent it %d times", n, len(d.seen))
			}
			if w := r.small(tc.process, id); w.Code != http.StatusOK || len(d.ran) != 1 {
				t.Errorf("the repeat answered %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// TestUploadTransport pins the way of a request with files to strazad:
// HTTP/1.1 on a connection of its own also where every other request shares
// one over HTTP/2, the exact length, and no byte before strazad reads.
func TestUploadTransport(t *testing.T) {
	r := newCredRig(t)
	body := &countedBody{r: strings.NewReader("files")}
	var early int64
	d := &uploadDoor{take: func(w http.ResponseWriter, req *http.Request, _ fakeSession) {
		time.Sleep(50 * time.Millisecond)
		early = body.read.Load()
		raw, _ := io.ReadAll(req.Body)
		r.srv.ok(w, map[string]string{"got": string(raw)})
	}}
	r.overTLS(t, true, serverTransport(time.Minute, time.Minute))
	r.withUploads(d)
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	w, err := r.upload(p1, r.idOf(t, "w1"), body, 5)
	if err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"files"`) {
		t.Fatalf("the upload answered %d %s", w.Code, w.Body.String())
	}
	req := d.seen[len(d.seen)-1]
	if req.ProtoMajor != 1 || req.Close || req.Header.Get("Expect") != "100-continue" {
		t.Errorf("strazad got it over %s, to close %v, with Expect %q", req.Proto, req.Close, req.Header.Get("Expect"))
	}
	if early != 0 {
		t.Errorf("the service read %d bytes of the body before strazad asked for them", early)
	}
}

// TestUploadStreams pins an upload of 300 MB over real connections: the
// service holds none of it, keeps its length, and passes on what strazad
// answers before the end while it stops sending.
func TestUploadStreams(t *testing.T) {
	const size = 300 << 20
	for _, tc := range []struct {
		name  string
		take  func(r *credRig) func(http.ResponseWriter, *http.Request, fakeSession)
		want  string
		whole bool
	}{
		{"to the end", func(r *credRig) func(http.ResponseWriter, *http.Request, fakeSession) {
			return func(w http.ResponseWriter, req *http.Request, _ fakeSession) {
				n, err := io.Copy(io.Discard, req.Body)
				r.srv.ok(w, map[string]any{"bytes": n, "length": req.ContentLength, "ok": err == nil})
			}
		}, `{"bytes":314572800,"length":314572800,"ok":true}`, true},
		{"refused before the body", func(r *credRig) func(http.ResponseWriter, *http.Request, fakeSession) {
			return func(w http.ResponseWriter, _ *http.Request, _ fakeSession) {
				r.srv.fail(w, http.StatusTooManyRequests, "busy")
			}
		}, `{"error":"busy"}`, false},
		{"refused after the call", func(r *credRig) func(http.ResponseWriter, *http.Request, fakeSession) {
			return func(w http.ResponseWriter, req *http.Request, _ fakeSession) {
				_, _ = io.CopyN(io.Discard, req.Body, 64<<10)
				r.srv.ok(w, map[string]string{"error": "denied by policy"})
			}
		}, `{"error":"denied by policy"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.withUploads(&uploadDoor{take: tc.take(r)})
			r.enroll(alice)
			r.play(t, "start w1 by "+p1)
			body := &countedBody{r: io.LimitReader(zeros{}, size)}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			w, err := r.upload(p1, r.idOf(t, "w1"), body, size)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatal(err)
			}
			raw := w.Body.Bytes()
			var got any
			_ = json.Unmarshal(raw, &got)
			if a, _ := json.Marshal(got); string(a) != tc.want {
				t.Errorf("the bridge reads %s, want %s", raw, tc.want)
			}
			if n := body.read.Load(); (n == size) != tc.whole || !tc.whole && n > 64<<20 {
				t.Errorf("the bridge sent %d of %d bytes", n, size)
			}
			if used := after.TotalAlloc - before.TotalAlloc; used > 32<<20 {
				t.Errorf("an upload of %d bytes cost %d bytes of memory", size, used)
			} else {
				t.Logf("an upload of %d bytes cost %d bytes of memory", size, used)
			}
		})
	}
}

// slowLink passes connections on to addr as a distant network does: 100 MB a
// second go up, and what comes down arrives a while after it was sent. When
// addr resets a connection it is reset here too, and what was still on its way
// down is lost.
func slowLink(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			near, err := ln.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", addr)
			if err != nil {
				_ = near.Close()
				continue
			}
			go func() {
				buf := make([]byte, 64<<10)
				for {
					n, err := near.Read(buf)
					if err != nil {
						_ = far.Close()
						return
					}
					if _, err := far.Write(buf[:n]); err != nil {
						_ = near.(*net.TCPConn).SetLinger(0)
						_ = near.Close()
						return
					}
					time.Sleep(time.Duration(n) * time.Second / 100_000_000)
				}
			}()
			go func() {
				defer func() { _ = near.Close() }()
				buf := make([]byte, 64<<10)
				for {
					time.Sleep(50 * time.Millisecond)
					n, err := far.Read(buf)
					if _, werr := near.Write(buf[:n]); err != nil || werr != nil {
						return
					}
				}
			}()
		}
	}()
	return ln
}

// TestUploadRefusalsBehindAProxy pins that a refusal of strazad is read whole
// wherever in a body of 50 MB it falls, over a slow network and with a reverse
// proxy written in Go in front of strazad. Such a proxy cuts an early answer
// off when the client says Connection: close, so the request must not say it,
// and its connection must still serve no other one.
func TestUploadRefusalsBehindAProxy(t *testing.T) {
	const size = 50_000_000
	r := newCredRig(t)
	var after int64
	d := r.withUploads(&uploadDoor{take: func(w http.ResponseWriter, req *http.Request, _ fakeSession) {
		_, _ = io.CopyN(io.Discard, req.Body, after)
		// strazad gives the length of its answer and then reads for a while
		// what is still on its way.
		answer := fmt.Sprintf(`{"error":"refused after %d bytes"}`, after)
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, answer)
		conn := http.NewResponseController(w)
		_ = conn.Flush()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = io.Copy(io.Discard, req.Body)
	}})
	to, err := url.Parse(r.srv.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	conns, uploads := map[string]int{}, 0
	proxy := httputil.NewSingleHostReverseProxy(to)
	proxy.Transport = &http.Transport{ExpectContinueTimeout: 10 * time.Second}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get(filesend.HeaderFiles) != "" {
			mu.Lock()
			uploads++
			conns[req.RemoteAddr]++
			if req.Close || req.Header.Get("Connection") != "" {
				t.Errorf("the service says Connection: %q, to close %v", req.Header.Get("Connection"), req.Close)
			}
			mu.Unlock()
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(func() {
		r.stop() // its push stream would hold the proxy open
		front.CloseClientConnections()
		front.Close()
	})
	r.srv.srv = &httptest.Server{URL: "http://" + slowLink(t, front.Listener.Addr().String()).Addr().String()}
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	id := r.idOf(t, "w1")
	for _, n := range []int64{0, 1, 64 << 10, size / 2, size - 64<<10, size} {
		after = n
		for round := range 2 {
			w, err := r.upload(p1, id, io.LimitReader(zeros{}, size), size)
			if err != nil {
				t.Errorf("after %d bytes, round %d: the bridge reads %v", n, round, err)
				continue
			}
			if want := fmt.Sprintf("refused after %d bytes", n); w.Code != http.StatusTooManyRequests || refusalOf(t, w) != want {
				t.Errorf("after %d bytes, round %d: the bridge reads %d %s", n, round, w.Code, w.Body.String())
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(d.ran) != 12 || uploads != 12 || len(conns) != 12 {
		t.Errorf("strazad got %d uploads, and the proxy %d on %d connections", len(d.ran), uploads, len(conns))
	}
}

// zeros is a reader of zero bytes without an end.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// TestUploadCutByTheBridge pins that a request with files that breaks off on
// the way to the service reaches strazad broken too, and never as a whole.
func TestUploadCutByTheBridge(t *testing.T) {
	r := newCredRig(t)
	ended := make(chan error, 1)
	r.withUploads(&uploadDoor{take: func(_ http.ResponseWriter, req *http.Request, _ fakeSession) {
		_, err := io.Copy(io.Discard, req.Body)
		ended <- err
	}})
	r.enroll(alice)
	r.play(t, "start w1 by "+p1)
	body := io.MultiReader(strings.NewReader(strings.Repeat("x", 100000)), failingReader{errors.New("the file changed")})
	if w, err := r.upload(p1, r.idOf(t, "w1"), body, 200000); err == nil {
		t.Errorf("the broken request was answered with %d", w.Code)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Error("strazad took the broken upload for a whole one")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("strazad still waits for the rest of the broken upload")
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }
