package manager

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// resetMCP is a remote MCP server over TLS that speaks HTTP/2 only and runs
// no tool. It answers initialize and every notification, and it reads the
// POST of a tools/call whole, as a server that ran the call would, then
// resets the request's stream with code and answers nothing. It answers its
// URL, roots that trust it, and the count of the tools/call POSTs it read
// whole.
func resetMCP(t *testing.T, code http2.ErrCode) (string, *x509.CertPool, *atomic.Int32) {
	t.Helper()
	certSrv := httptest.NewUnstartedServer(nil)
	certSrv.StartTLS()
	t.Cleanup(certSrv.Close)
	roots := certSrv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	calls := &atomic.Int32{}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certSrv.TLS.Certificates, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go resetMCPConn(c.(*tls.Conn), code, calls)
		}
	}()
	return "https://" + ln.Addr().String() + "/mcp", roots, calls
}

// resetMCPConn serves one connection of resetMCP, which resets with code.
func resetMCPConn(c *tls.Conn, code http2.ErrCode, calls *atomic.Int32) {
	defer func() { _ = c.Close() }()
	if c.Handshake() != nil || c.ConnectionState().NegotiatedProtocol != "h2" {
		return
	}
	pre := make([]byte, len(http2.ClientPreface))
	if _, err := io.ReadFull(c, pre); err != nil {
		return
	}
	fr := http2.NewFramer(c, c)
	_ = fr.WriteSettings()
	var hb bytes.Buffer
	enc := hpack.NewEncoder(&hb)
	answer := func(id uint32, status string, body []byte) {
		hb.Reset()
		_ = enc.WriteField(hpack.HeaderField{Name: ":status", Value: status})
		if body != nil {
			_ = enc.WriteField(hpack.HeaderField{Name: "content-type", Value: "application/json"})
		}
		_ = fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: hb.Bytes(), EndHeaders: true, EndStream: body == nil})
		if body != nil {
			_ = fr.WriteData(id, true, body)
		}
	}
	bodies := map[uint32][]byte{}
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			return
		}
		ended := false
		var id uint32
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				_ = fr.WriteSettingsAck()
			}
		case *http2.HeadersFrame:
			ended, id = f.StreamEnded(), f.StreamID
		case *http2.DataFrame:
			ended, id = f.StreamEnded(), f.StreamID
			bodies[id] = append(bodies[id], f.Data()...)
		}
		if !ended {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"params"`
		}
		_ = json.Unmarshal(bodies[id], &msg)
		delete(bodies, id)
		switch {
		case msg.Method == "tools/call":
			calls.Add(1)
			_ = fr.WriteRSTStream(id, code)
		case msg.ID == nil:
			answer(id, "202", nil)
		case msg.Method == "initialize":
			answer(id, "200", fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}},"serverInfo":{"name":"reset","version":"1.0.0"}}}`,
				msg.ID, msg.Params.ProtocolVersion))
		default:
			answer(id, "200", fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"result":{}}`, msg.ID))
		}
	}
}

// remoteTrust makes the transport of rt trust roots and keeps every other
// TLS setting the runtime built, so the protocols the client offers in the
// handshake are the ones a running strazad offers.
func remoteTrust(rt *RemoteRuntime, roots *x509.CertPool) {
	if rt.transport.TLSClientConfig == nil {
		rt.transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	rt.transport.TLSClientConfig.RootCAs = roots
}

// TestGuardReplay pins the body of a call's POST: GetBody answers the whole
// body again while no byte of it was read, from the request or from a body
// GetBody gave, and errBodySent once one was. A request with no body, or
// with a body net/http cannot give again, is left as it was.
func TestGuardReplay(t *testing.T) {
	t.Parallel()
	const data = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"charge"}}`
	one := make([]byte, 1)
	for _, tc := range []struct {
		name string
		// read is what net/http did with the request before it asks again.
		read func(t *testing.T, req *http.Request)
		sent bool
	}{
		{"nothing read", func(*testing.T, *http.Request) {}, false},
		{"the body closed unread", func(_ *testing.T, req *http.Request) { _ = req.Body.Close() }, false},
		{"a body GetBody gave, unread", func(t *testing.T, req *http.Request) {
			if _, err := req.GetBody(); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"one byte of the body", func(_ *testing.T, req *http.Request) { _, _ = req.Body.Read(one) }, true},
		{"the whole body", func(_ *testing.T, req *http.Request) { _, _ = io.ReadAll(req.Body) }, true},
		{"one byte of a body GetBody gave", func(t *testing.T, req *http.Request) {
			b, err := req.GetBody()
			if err != nil {
				t.Fatal(err)
			}
			_, _ = b.Read(one)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, "http://far.example/mcp", strings.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			guardReplay(req)
			tc.read(t, req)
			b, err := req.GetBody()
			if tc.sent {
				if !errors.Is(err, errBodySent) || err.Error() != "the request body was already sent" {
					t.Errorf("GetBody after a read = %v, want errBodySent", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetBody before a read = %v, want the body", err)
			}
			if got, err := io.ReadAll(b); err != nil || string(got) != data {
				t.Errorf("GetBody gave %q, %v, want the whole body", got, err)
			}
		})
	}
	t.Run("no body", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, "http://far.example/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		guardReplay(req)
		if req.Body != nil || req.GetBody != nil {
			t.Errorf("a request with no body got %v and a GetBody", req.Body)
		}
	})
	t.Run("a body net/http cannot give again", func(t *testing.T) {
		body := io.NopCloser(iotest.OneByteReader(strings.NewReader(data)))
		req, err := http.NewRequest(http.MethodPost, "http://far.example/mcp", body)
		if err != nil {
			t.Fatal(err)
		}
		guardReplay(req)
		if req.Body != body || req.GetBody != nil {
			t.Errorf("a body with no GetBody was changed: %v", req.Body)
		}
	})
}

// TestRemoteRuntimeSendsOnceOverHTTP2 pins that a tool call reaches a
// remote MCP server over HTTP/2 once: the server reads the POST of the
// call whole and resets its stream with no answer, and the call answers
// that it may have run. net/http's HTTP/2 transport sends a request again
// after such a reset when the request can give its body again.
func TestRemoteRuntimeSendsOnceOverHTTP2(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code http2.ErrCode
	}{
		{"a call reset with PROTOCOL_ERROR", http2.ErrCodeProtocol},
		{"a call reset with REFUSED_STREAM", http2.ErrCodeRefusedStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			url, roots, calls := resetMCP(t, tc.code)
			rt := NewRemoteRuntime("pay", RemoteSpec{URL: url}, nil, nil)
			rt.AllowLoopback = true
			remoteTrust(rt, roots)
			t.Cleanup(rt.Stop)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, err := rt.Call(ctx, CallInput{Tool: "charge", Args: json.RawMessage(`{"amount":100}`), Session: "ses-1"})
			if n := calls.Load(); n != 1 {
				t.Errorf("the server got the call %d times, want 1", n)
			}
			if !errors.Is(err, ErrMayHaveRun) {
				t.Errorf("Call err = %v, want ErrMayHaveRun", err)
			}
		})
	}
}
