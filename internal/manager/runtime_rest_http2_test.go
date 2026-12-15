package manager

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// resetAPI is an API over TLS that offers HTTP/2 and HTTP/1.1 and runs no
// request: it reads each request whole, as an API that ran it would, and
// then ends it with no answer. Over HTTP/2 it resets the request's stream
// with code, and over HTTP/1.1 it closes the connection. It answers its
// base URL, a TLS config that trusts it, and the count of the requests it
// read whole.
func resetAPI(t *testing.T, code http2.ErrCode) (string, *tls.Config, *atomic.Int32) {
	t.Helper()
	certSrv := httptest.NewUnstartedServer(nil)
	certSrv.StartTLS()
	t.Cleanup(certSrv.Close)
	roots := certSrv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	hits := &atomic.Int32{}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certSrv.TLS.Certificates, NextProtos: []string{"h2", "http/1.1"}})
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
			go resetConn(c.(*tls.Conn), code, hits)
		}
	}()
	return "https://" + ln.Addr().String(), &tls.Config{RootCAs: roots}, hits
}

// resetConn serves one connection of resetAPI, which resets with code.
func resetConn(c *tls.Conn, code http2.ErrCode, hits *atomic.Int32) {
	defer func() { _ = c.Close() }()
	if c.Handshake() != nil {
		return
	}
	if c.ConnectionState().NegotiatedProtocol != "h2" {
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		if _, err := io.Copy(io.Discard, req.Body); err == nil {
			hits.Add(1)
		}
		return
	}
	pre := make([]byte, len(http2.ClientPreface))
	if _, err := io.ReadFull(c, pre); err != nil {
		return
	}
	fr := http2.NewFramer(c, c)
	_ = fr.WriteSettings()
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
		}
		if ended {
			hits.Add(1)
			_ = fr.WriteRSTStream(id, code)
		}
	}
}

// TestRestRuntimeSendsOnceOverHTTP2 pins that a write reaches an API that
// offers HTTP/2 once: the API reads a write tool's POST and a destructive
// tool's DELETE whole and ends it with no answer, and the call answers
// that it may have run. net/http's HTTP/2 transport sends such a request
// again after the API resets its stream with PROTOCOL_ERROR or with
// REFUSED_STREAM, so a rest runtime speaks HTTP/1.1 only.
func TestRestRuntimeSendsOnceOverHTTP2(t *testing.T) {
	t.Parallel()
	post := restTool("pay", "write", "POST", "/charges")
	post.Body = map[string]any{"type": "object"}
	purge := restTool("pay", "destructive", "DELETE", "/charges")
	rows := []struct {
		name string
		tool RestTool
		args string
		code http2.ErrCode
	}{
		{"a POST reset with PROTOCOL_ERROR", post, `{"body":{"amount":100}}`, http2.ErrCodeProtocol},
		{"a DELETE reset with PROTOCOL_ERROR", purge, "", http2.ErrCodeProtocol},
		{"a POST reset with REFUSED_STREAM", post, `{"body":{"amount":100}}`, http2.ErrCodeRefusedStream},
		{"a DELETE reset with REFUSED_STREAM", purge, "", http2.ErrCodeRefusedStream},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base, trust, hits := resetAPI(t, tc.code)
			rt := NewRestRuntime("api", RestSpec{BaseURL: base, Tools: []RestTool{tc.tool}}, restKey, nil)
			rt.AllowLoopback = true
			// The test adds its roots to the TLS settings the runtime
			// built and replaces none of them, so the protocols the client
			// offers in the handshake are the ones a running strazad offers.
			restTrust(rt, trust.RootCAs)
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rt.Stop)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, err := rt.Call(ctx, CallInput{Tool: "pay", Args: json.RawMessage(tc.args), Secret: restSecret, Session: "ses-1"})
			if n := hits.Load(); n != 1 {
				t.Errorf("the API got the request %d times, want 1", n)
			}
			if !errors.Is(err, ErrMayHaveRun) {
				t.Errorf("Call err = %v, want ErrMayHaveRun", err)
			}
		})
	}
}

// TestRestRuntimeSpeaksHTTP1 pins that both transports of a rest runtime
// reach an API that offers HTTP/2 over HTTP/1.1: a read tool's GET over
// the transport with keep-alives, and a write tool's GET over the one
// without.
func TestRestRuntimeSpeaksHTTP1(t *testing.T) {
	t.Parallel()
	for _, tool := range []RestTool{restTool("items_get", "read", "GET", "/items"), restTool("items_touch", "write", "GET", "/items")} {
		t.Run(tool.Access, func(t *testing.T) {
			t.Parallel()
			var proto atomic.Value
			api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proto.Store(r.Proto)
				_, _ = io.WriteString(w, "ok")
			}))
			api.EnableHTTP2 = true
			api.StartTLS()
			t.Cleanup(api.Close)
			roots := api.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			rt := NewRestRuntime("api", RestSpec{BaseURL: api.URL, Tools: []RestTool{tool}}, nil, nil)
			rt.AllowLoopback = true
			restTrust(rt, roots)
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rt.Stop)
			res, err := rt.Call(context.Background(), CallInput{Tool: tool.Name, Session: "ses-1"})
			if err != nil || len(restTexts(res)) != 1 || restTexts(res)[0] != "ok" {
				t.Fatalf("Call = %v, %v, want ok", restTexts(res), err)
			}
			if got := proto.Load(); got != "HTTP/1.1" {
				t.Errorf("the API got the request over %v, want HTTP/1.1", got)
			}
		})
	}
}

// restTrust makes both transports of rt trust roots, and keeps every other
// TLS setting the runtime built. A transport cloned from
// http.DefaultTransport offers h2 in the handshake unless the runtime says
// otherwise, and an API that picks h2 then closes a client that speaks
// HTTP/1.1, so a test that replaced the settings would not see that.
func restTrust(rt *RestRuntime, roots *x509.CertPool) {
	for _, tr := range []*http.Transport{rt.transport, rt.once} {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.RootCAs = roots
	}
}
