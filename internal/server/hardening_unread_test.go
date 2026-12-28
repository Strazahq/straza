package server

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// countedListener counts the bytes that the server reads from its
// connections.
type countedListener struct {
	net.Listener
	read atomic.Int64
}

func (l *countedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &countedConn{Conn: c, l: l}, nil
}

type countedConn struct {
	net.Conn
	l *countedListener
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.l.read.Add(int64(n))
	return n, err
}

// TestAnsweredRequestLeavesNoBodyUnread pins that the server reads the rest
// of a body that a handler answered without reading, so that the kernel does
// not hold it, that the answer reaches the client, and that the reading ends
// when the client stops in the middle.
func TestAnsweredRequestLeavesNoBodyUnread(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	refuse := func(w http.ResponseWriter, _ *http.Request) { apiError(w, http.StatusUnauthorized, "no") }
	for _, tc := range []struct {
		name     string
		handler  http.HandlerFunc
		header   string // extra header lines
		declared int    // Content-Length
		sent     int    // bytes of the body the client sends
		min, max int64  // what the server read of the request
	}{
		{name: "a refused upload", handler: refuse, declared: 4 * mib, sent: 4 * mib, min: 4 * mib, max: 5 * mib},
		{name: "a small body", handler: refuse, declared: 1000, sent: 1000, min: 1000, max: 8 << 10},
		{name: "a body refused at the cap of its route", declared: 4 * mib, sent: 4 * mib, min: 4 * mib, max: 5 * mib,
			handler: bodyCap(mib, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.ReadAll(r.Body); err != nil {
					apiError(w, http.StatusUnauthorized, "no")
				}
			})).ServeHTTP},
		{name: "a body the handler read", declared: 4 * mib, sent: 4 * mib, min: 4 * mib, max: 5 * mib,
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				refuse(w, r)
			}},
		{name: "a large body", handler: refuse, declared: 40 * mib, sent: 40 * mib, min: 40 * mib, max: 41 * mib},
		{name: "a client that stops in the middle", handler: refuse, declared: 4 * mib, sent: mib, min: mib, max: 2 * mib},
		{name: "a client that waits for 100 Continue", handler: refuse, header: "Expect: 100-continue\r\n", declared: 4 * mib, max: 8 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, _ := testApp(t)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			counted := &countedListener{Listener: ln}
			srv := app.newHTTPServer(tc.handler)
			go func() { _ = srv.Serve(counted) }()
			t.Cleanup(func() { _ = srv.Close() })

			c, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(20 * time.Second))
			fmt.Fprintf(c, "POST /v1/decide HTTP/1.1\r\nHost: x\r\n%sContent-Length: %d\r\n\r\n", tc.header, tc.declared)
			go func() { _, _ = c.Write(bytes.Repeat([]byte("a"), tc.sent)) }()
			start := time.Now()
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("status = %d, want 401", resp.StatusCode)
			}
			if raw, err := io.ReadAll(resp.Body); err != nil || !bytes.Contains(raw, []byte("no")) {
				t.Errorf("answer = %q, %v, want the whole refusal", raw, err)
			}
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("the answer took %s", took)
			}
			deadline := time.Now().Add(5 * time.Second)
			for counted.read.Load() < tc.min && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := counted.read.Load(); got < tc.min || got > tc.max {
				t.Errorf("the server read %d bytes, want %d to %d", got, tc.min, tc.max)
			}
		})
	}
}
