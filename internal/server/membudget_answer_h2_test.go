package server

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// startH2Server serves app's handler over TLS with HTTP/2 on a server that
// app's builder makes, as strazad serves it when it terminates TLS itself,
// with the builder's write byte timeout shortened to writeByte. It fails
// unless the builder and the main server carry the timeout of 30 seconds.
func startH2Server(t *testing.T, app *App, writeByte time.Duration) *httptest.Server {
	t.Helper()
	srv := app.newHTTPServer(app.http.Handler)
	for name, s := range map[string]*http.Server{"the builder's server": srv, "the main server": app.http} {
		if s.HTTP2 == nil || s.HTTP2.WriteByteTimeout != 30*time.Second {
			t.Fatalf("%s has the HTTP/2 config %+v, want a write byte timeout of 30 s", name, s.HTTP2)
		}
	}
	srv.HTTP2.WriteByteTimeout = writeByte
	h2 := httptest.NewUnstartedServer(srv.Handler)
	h2.Config = srv
	h2.EnableHTTP2 = true
	h2.StartTLS()
	t.Cleanup(h2.Close)
	return h2
}

// TestGatewayStalledH2AgentReleasesAnswer pins an agent on HTTP/2 that
// opens the largest flow-control window, sends a call whose answer is 12
// MiB and then reads nothing from its socket. The stream's deadline alone
// cannot end the write, because the connection cannot write the reset
// either, so the server's write byte timeout, shortened here to a second,
// closes the connection, the handler returns and nothing stays charged.
func TestGatewayStalledH2AgentReleasesAnswer(t *testing.T) {
	shortenAnswerWrite(t, time.Second, time.Millisecond)
	const size = 12 << 20
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, strings.Repeat("x", size))
	}))
	t.Cleanup(api.Close)
	app, base := testAppPreRun(t, []func(*App){budgetSize(160 << 20)})
	seedGatewayUser(t, app, "kim", "dev")
	installOneTool(t, app, "stallapi", api.URL, "/big")
	tok, _ := gatewaySession(t, base, "kim")
	one := answerCost(size, size, 0, false)
	host := strings.TrimPrefix(startH2Server(t, app, time.Second).URL, "https://")

	raw, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	if tc, ok := raw.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4 << 10)
	}
	conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}}) // #nosec G402 -- a test client of a test server
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if p := conn.ConnectionState().NegotiatedProtocol; p != "h2" {
		t.Fatalf("negotiated %q, want h2", p)
	}
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	fr := http2.NewFramer(conn, conn)
	_ = fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1<<31 - 1})
	_ = fr.WriteWindowUpdate(0, 1<<31-1-65535)
	// Read the server's settings and acknowledge them, then read nothing more.
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if sf, ok := f.(*http2.SettingsFrame); ok && !sf.IsAck() {
			_ = fr.WriteSettingsAck()
			break
		}
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"stallapi__big","arguments":{}}}`
	var hb bytes.Buffer
	enc := hpack.NewEncoder(&hb)
	for _, kv := range [][2]string{{":method", "POST"}, {":scheme", "https"}, {":authority", host}, {":path", "/mcp"},
		{"authorization", "Bearer " + tok}, {"content-type", "application/json"}, {"accept", "application/json, text/event-stream"},
		{"content-length", fmt.Sprint(len(body))}} {
		_ = enc.WriteField(hpack.HeaderField{Name: kv[0], Value: kv[1]})
	}
	if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: hb.Bytes(), EndHeaders: true}); err != nil {
		t.Fatal(err)
	}
	if err := fr.WriteData(1, true, []byte(body)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for app.mem.inFlight.Load() < one-requestFloor {
		if time.Now().After(deadline) {
			t.Fatalf("the stalled call's answer was never charged: %d in flight", app.mem.inFlight.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitInFlightZero(t, app)
}

// TestGatewayIdleH2EventStreamStaysOpen pins that the write byte timeout,
// shortened here to half a second, does not close a healthy event stream
// on HTTP/2 that has nothing to send: after four times that long without a
// byte, a notification still reaches the agent on the same stream.
func TestGatewayIdleH2EventStreamStaysOpen(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	tok, _ := gatewaySession(t, base, "kim")
	h2 := startH2Server(t, app, 500*time.Millisecond)
	req, _ := http.NewRequest(http.MethodGet, h2.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := h2.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
		t.Fatalf("the event stream answered %d over %s, want 200 over HTTP/2", resp.StatusCode, resp.Proto)
	}
	time.Sleep(2 * time.Second)
	app.gateway.streams.broadcast(listChangedNotification)
	lines := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			if strings.HasPrefix(scanner.Text(), "data: ") {
				lines <- scanner.Text()
				return
			}
		}
		lines <- "the stream ended: " + fmt.Sprint(scanner.Err())
	}()
	select {
	case line := <-lines:
		if line != "data: "+listChangedNotification {
			t.Errorf("the idle stream read %q, want the notification", line)
		}
	case <-time.After(10 * time.Second):
		t.Error("the idle stream read no notification")
	}
}
