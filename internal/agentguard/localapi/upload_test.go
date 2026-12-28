package localapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// slowBody hands out one piece and then blocks until it is freed, as the body
// of a request whose sender stopped does.
type slowBody struct {
	first  bool
	free   chan struct{}
	closed chan struct{}
}

func (b *slowBody) Read(p []byte) (int, error) {
	if !b.first {
		b.first = true
		return copy(p, "first"), nil
	}
	<-b.free
	return 0, io.ErrUnexpectedEOF
}

func (b *slowBody) Close() error { close(b.closed); return nil }

// TestUploadStopsAtAnswer pins that a request whose sender stopped does not
// hold up the answer or the close of it, and that its body is closed once and
// only after the read under way.
func TestUploadStopsAtAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, 5)
		_, _ = io.WriteString(w, "refused")
	}))
	defer srv.Close()
	body := &slowBody{free: make(chan struct{}), closed: make(chan struct{})}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 1 << 30
	req.Header.Set("Expect", "100-continue")
	done := make(chan string, 1)
	go func() {
		resp, err := UploadTransport(&http.Transport{}).RoundTrip(req)
		if err != nil {
			done <- err.Error()
			return
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		done <- string(raw)
	}()
	select {
	case got := <-done:
		if got != "refused" {
			t.Errorf("the caller reads %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the answer waits for a body whose sender stopped")
	}
	select {
	case <-body.closed:
		t.Error("the body was closed under a read")
	default:
	}
	close(body.free)
	select {
	case <-body.closed:
	case <-time.After(5 * time.Second):
		t.Error("the body was never closed")
	}
}

// TestUploadSendsNoBodyAfterAFinalAnswer pins that an answer in place of the
// 100 Continue keeps the whole body here, also from a server that says
// nothing of closing the connection. It asks many times, because a body that
// follows such an answer races with the end of the request.
func TestUploadSendsNoBodyAfterAFinalAnswer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	const rounds = 40
	rest := make(chan int, rounds)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 4096)
			n, _ := conn.Read(buf)
			_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 7\r\n\r\nrefused")
			after, _ := io.Copy(io.Discard, conn)
			_ = conn.Close()
			_, early, _ := strings.Cut(string(buf[:n]), "\r\n\r\n")
			rest <- len(early) + int(after)
		}
	}()
	for range rounds {
		body := &countedBody{}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+ln.Addr().String(), body)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = 64 << 10
		req.Header.Set("Expect", "100-continue")
		resp, err := UploadTransport(&http.Transport{}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(raw) != "refused" {
			t.Fatalf("the caller reads %q", raw)
		}
		if n, read := <-rest, body.read.Load(); n != 0 || read != 0 {
			t.Fatalf("the server got %d bytes after its answer, and %d were read of the body", n, read)
		}
	}
}

// countedBody is a body without an end that counts what is read of it.
type countedBody struct{ read atomic.Int64 }

func (b *countedBody) Read(p []byte) (int, error) {
	b.read.Add(int64(len(p)))
	return len(p), nil
}

func (*countedBody) Close() error { return nil }

// TestUploadConnections pins that each upload has a connection of its own,
// which is closed after the answer although no header says so, and that an
// interim answer other than 100 Continue does not stop the body.
func TestUploadConnections(t *testing.T) {
	var opened, closed atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Close || r.Header.Get("Connection") != "" {
			t.Errorf("the request says Connection: %q", r.Header.Get("Connection"))
		}
		w.WriteHeader(http.StatusEarlyHints)
		raw, _ := io.ReadAll(r.Body)
		_, _ = w.Write(raw)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			opened.Add(1)
		case http.StateClosed:
			closed.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	uploads := UploadTransport(&http.Transport{})
	const text = "the files"
	for range 2 {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, io.NopCloser(strings.NewReader(text)))
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = int64(len(text))
		req.Header.Set("Expect", "100-continue")
		resp, err := uploads.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(raw) != text {
			t.Errorf("the server read %q", raw)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); closed.Load() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			break
		}
	}
	if opened.Load() != 2 || closed.Load() != 2 {
		t.Errorf("two uploads opened %d connections and closed %d, want one each", opened.Load(), closed.Load())
	}
}

type baseFunc func(*http.Request) (*http.Response, error)

func (f baseFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestUploadPausesAtTheFirstByte pins that the body waits from the first byte
// of an answer on, before anybody knows which answer it is: an interim one
// lets it go on, and the final one ends it.
func TestUploadPausesAtTheFirstByte(t *testing.T) {
	for _, interim := range []bool{true, false} {
		read := make(chan error, 1)
		base := baseFunc(func(req *http.Request) (*http.Response, error) {
			trace := httptrace.ContextClientTrace(req.Context())
			trace.GotFirstResponseByte()
			go func() {
				_, err := req.Body.Read(make([]byte, 8))
				read <- err
			}()
			select {
			case <-read:
				t.Error("the body went on under an answer that had begun")
			case <-time.After(50 * time.Millisecond):
			}
			if interim {
				if err := trace.Got1xxResponse(http.StatusEarlyHints, nil); err != nil {
					t.Error(err)
				}
				if err := <-read; err != nil {
					t.Errorf("after an interim answer the body reads %v", err)
				}
			}
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("refused"))}, nil
		})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://service", &countedBody{})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := stopAtAnswer{base}.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if !interim {
			if err := <-read; !errors.Is(err, errAnswered) {
				t.Errorf("after the final answer the body reads %v", err)
			}
		}
	}
}

// brokenConn fails every write, and its reads once it is closed.
type brokenConn struct{ net.Conn }

func (brokenConn) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (brokenConn) Close() error              { return nil }

// TestUploadReadsTheAnswerFirst pins that a failed write waits for the side
// that reads the answer, which closes the connection when it is done.
func TestUploadReadsTheAnswerFirst(t *testing.T) {
	c := &answerFirst{Conn: brokenConn{}, closed: make(chan struct{})}
	failed := make(chan error, 1)
	go func() {
		_, err := c.Write([]byte("x"))
		failed <- err
	}()
	select {
	case err := <-failed:
		t.Fatalf("the write failed with %v before the connection was closed", err)
	case <-time.After(50 * time.Millisecond):
	}
	_ = c.Close()
	_ = c.Close()
	select {
	case err := <-failed:
		if err == nil || !strings.Contains(err.Error(), "broken pipe") {
			t.Errorf("the write = %v, want its own failure", err)
		}
	case <-time.After(answerWait / 2):
		t.Error("the write still waits after the connection was closed")
	}
}

// TestClientNamesItsProcess pins that a client for a harness process names it
// on its own calls, and that the client it was made from does not.
func TestClientNamesItsProcess(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get(HeaderHarnessProcess))
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	plain := &Client{http: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}}}
	for _, c := range []*Client{plain.For("101@1"), plain} {
		if _, err := c.Decide(context.Background(), DecideRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || got[0] != "101@1" || got[1] != "" {
		t.Errorf("the service was told the processes %q", got)
	}
}

// endless is the body of an upload that never runs dry.
type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }
func (endless) Close() error               { return nil }

// TestUploadEndsWhenAnAnswerBreaksOff pins that a hop which sends no 100
// Continue, takes a part of the body and goes away inside its answer does not
// hold the request, and that the caller's own time ends it as well.
func TestUploadEndsWhenAnAnswerBreaksOff(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		stays  bool // the hop keeps the connection open and says no more
		within time.Duration
		limit  time.Duration
	}{
		"cut in the status line":           {answer: "HTTP/1.1 502 Bad", within: answerWait + 3*time.Second},
		"cut in the header":                {answer: "HTTP/1.1 502 Bad Gateway\r\nContent-Le", within: answerWait + 3*time.Second},
		"no HTTP":                          {answer: "garbage\r\n\r\n", within: answerWait + 3*time.Second},
		"no answer":                        {within: answerWait + 3*time.Second},
		"a header that stops":              {answer: "HTTP/1.1 502 Bad", stays: true, limit: time.Second, within: 3 * time.Second},
		"the caller gives up at a cut one": {answer: "HTTP/1.1 502 Bad", limit: time.Second, within: 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			over := make(chan struct{})
			defer close(over)
			go func() {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_, _ = io.CopyN(io.Discard, c, 1<<20)
				_, _ = io.WriteString(c, tc.answer)
				if tc.stays {
					<-over
				}
				time.Sleep(50 * time.Millisecond)
				_ = c.Close()
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.limit > 0 {
				time.AfterFunc(tc.limit, cancel)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+ln.Addr().String(), endless{})
			if err != nil {
				t.Fatal(err)
			}
			req.ContentLength = 1 << 40
			done := make(chan error, 1)
			go func() {
				resp, err := UploadTransport(&http.Transport{}).RoundTrip(req)
				if err == nil {
					_ = resp.Body.Close()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("an answer that broke off was taken for an answer")
				}
			case <-time.After(tc.within):
				t.Errorf("the request had not ended after %v", tc.within)
			}
		})
	}
}

// TestUploadAnswerMayTakeLong pins that the bound on the header does not cut
// an answer whose text the caller reads for longer.
func TestUploadAnswerMayTakeLong(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, 1<<20)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "first ")
		_ = http.NewResponseController(w).Flush()
		time.Sleep(answerWait + time.Second)
		_, _ = io.WriteString(w, "last")
	}))
	defer srv.Close()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, endless{})
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 1 << 40
	resp, err := UploadTransport(&http.Transport{}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if raw, err := io.ReadAll(resp.Body); err != nil || string(raw) != "first last" {
		t.Errorf("the answer reads %q, %v", raw, err)
	}
}
