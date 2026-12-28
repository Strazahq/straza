package manager

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/filesend"
)

// TestRestServerLeavesAFile pins an API that closes the connection before it
// has the whole request and answers nothing, in each way that a connection
// can end, plain and over TLS. The call answers one error type for all of
// them at once, with the network's own words as its cause. An API that sent
// bytes which are no answer, and a file that broke, keep their own errors.
func TestRestServerLeavesAFile(t *testing.T) {
	content := text(8 << 20)
	take := func(c net.Conn) {
		_, _ = http.ReadRequest(bufio.NewReader(c))
	}
	for _, tc := range []struct {
		name   string
		tls    *tls.Config
		serve  func(c net.Conn)
		broken bool // the file breaks and the API stays
		other  bool // the call keeps another error
	}{
		{name: "it closes the connection", serve: func(c net.Conn) { take(c); _ = c.Close() }},
		{name: "it closes the connection at once", serve: func(c net.Conn) { _ = c.Close() }},
		{name: "it resets the connection", serve: func(c net.Conn) { take(c); _ = c.(*net.TCPConn).SetLinger(0); _ = c.Close() }},
		{name: "it ends its side alone", serve: func(c net.Conn) {
			take(c)
			_ = c.(*net.TCPConn).CloseWrite()
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
		}},
		{name: "it closes a TLS connection", tls: &tls.Config{}, serve: func(c net.Conn) { take(c); _ = c.Close() }},
		{name: "it ends TLS with an alert", tls: &tls.Config{ClientAuth: tls.RequireAnyClientCert}, serve: func(c net.Conn) { take(c); _ = c.Close() }},
		{name: "it answers no HTTP", serve: func(c net.Conn) {
			take(c)
			_, _ = io.WriteString(c, "no HTTP\r\n\r\n")
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
		}, other: true},
		{name: "the file breaks", serve: func(c net.Conn) { _, _ = io.Copy(io.Discard, c); _ = c.Close() }, broken: true, other: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := connAPI(t, tc.tls, tc.serve)
			fault := errors.New("the file differs")
			var file io.Reader = strings.NewReader(content)
			if tc.broken {
				file = io.MultiReader(strings.NewReader(content[:1<<20]), &brokenReader{fault})
			}
			start := time.Now()
			_, err := sendUp(t, rt, content, file)
			if took := time.Since(start); took > restRefusalWait/2 {
				t.Errorf("the call took %s", took)
			}
			left := (*ServerLeftError)(nil)
			if got := errors.As(err, &left); got == tc.other || errors.Is(err, ErrMayHaveRun) || tc.broken && !errors.Is(err, fault) {
				t.Fatalf("the call answered %v, and it reads as a server that left = %v", err, got)
			}
			if left != nil && (left.Server != "api" || errors.Unwrap(left) == nil || !strings.Contains(err.Error(), errors.Unwrap(left).Error())) {
				t.Errorf("the error is %v for %q", err, left.Server)
			}
			t.Logf("the network said: %v", errors.Unwrap(err))
		})
	}
}

// connAPI answers a runtime with the tool up over an API that is serve alone,
// called with each connection, over TLS when conf is set.
func connAPI(t *testing.T, conf *tls.Config, serve func(net.Conn)) *RestRuntime {
	t.Helper()
	// The handshake is the test server's own, so its certificate fits.
	certs := httptest.NewUnstartedServer(nil)
	certs.StartTLS()
	t.Cleanup(certs.Close)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	base := "http://" + ln.Addr().String()
	if conf != nil {
		conf.Certificates = certs.TLS.Certificates
		ln, base = tls.NewListener(ln, conf), "https://"+ln.Addr().String()
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	tool := RestTool{Name: "up", Access: "write", Description: "Uploads.", Request: RestRequest{Method: "POST", Path: "/up", Encoding: "raw"},
		Body: map[string]any{"type": "string", "x-straza-file": map[string]any{"types": []any{"*/*"}, "maxBytes": 5e9}}}
	rt := startedRest(t, base, nil, tool)
	roots := x509.NewCertPool()
	roots.AddCert(certs.Certificate())
	rt.once.TLSClientConfig.RootCAs = roots
	return rt
}

// sendUp calls the tool up of connAPI with a file that is described as content
// and read from file.
func sendUp(t *testing.T, rt *RestRuntime, content string, file io.Reader) (*mcp.CallToolResult, error) {
	t.Helper()
	files := []filesend.File{sentFile(1, "a.bin", "text/plain", content)}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	return rt.Call(ctx, CallInput{Tool: "up", Args: fileArgs(t, `{"body":%f1}`, files), Files: &FileSend{
		Files: files, Open: func(int) (io.Reader, error) { return file, nil }, Ended: func(int) error { return nil }, Sent: func() {}, Stop: func() {},
	}})
}

// answerAndLeave reads the start of a request that is larger, answers a 403
// and ends the connection at once, with a reset or with a close.
func answerAndLeave(c net.Conn, reset bool) {
	_, _ = io.ReadFull(c, make([]byte, 64<<10))
	_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Type: text/plain\r\nContent-Length: 19\r\n\r\nthe address ran out")
	if over, ok := c.(*tls.Conn); ok {
		c = over.NetConn()
	}
	if reset {
		_ = c.(*net.TCPConn).SetLinger(0)
	}
	_ = c.Close()
}

// TestRestServerAnswersAndLeaves pins an API that answers before it has the
// whole file and ends the connection at once, as a storage does whose address
// ran out. A write of the file fails then, often before anybody has read the
// answer, and the agent gets the answer and not the network's words.
func TestRestServerAnswersAndLeaves(t *testing.T) {
	content := text(4 << 20)
	const want = "The API answered HTTP 403 Forbidden.|the address ran out"
	for _, tc := range []struct {
		name  string
		tls   *tls.Config
		reset bool
	}{
		{name: "it closes the connection"},
		{name: "it resets the connection", reset: true},
		{name: "it closes a TLS connection", tls: &tls.Config{}},
		{name: "it resets a TLS connection", tls: &tls.Config{}, reset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := connAPI(t, tc.tls, func(c net.Conn) { answerAndLeave(c, tc.reset) })
			lost := map[string]int{}
			for range 40 {
				res, err := sendUp(t, rt, content, strings.NewReader(content))
				if got := strings.Join(restTexts(res), "|"); err != nil || got != want {
					lost[fmt.Sprintf("%s, %v", got, err)]++
				}
			}
			if len(lost) > 0 {
				t.Errorf("the answer was lost in some of 40 calls: %v", lost)
			}
		})
	}
}
