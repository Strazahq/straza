package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/manager"
)

// The errors below are made by live runtimes, since the manager marks
// these ends of a call with a type it does not export.

// remoteCallErr answers the error of a call of list_rows to the remote
// server pg at url, whose connect handshake may take connect.
func remoteCallErr(t *testing.T, url string, connect time.Duration) error {
	t.Helper()
	r := manager.NewRemoteRuntime("pg", manager.RemoteSpec{URL: url}, nil, nil)
	r.AllowLoopback = true
	r.ConnectTimeout = connect
	t.Cleanup(r.Stop)
	_, err := r.Call(context.Background(), manager.CallInput{Tool: "list_rows", Session: "ses-1"})
	if err == nil {
		t.Fatal("the call ran, want an error")
	}
	return err
}

// startStatusErr answers the error of a call to a remote server that
// answers the start of its session with status.
func startStatusErr(t *testing.T, status int) error {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	t.Cleanup(up.Close)
	return remoteCallErr(t, up.URL, 15*time.Second)
}

// handshakeTimeoutErr answers the error of a call to a remote server that
// does not answer the start of its session.
func handshakeTimeoutErr(t *testing.T) error {
	t.Helper()
	hold := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(up.Close)
	t.Cleanup(func() { close(hold) })
	return remoteCallErr(t, up.URL, 200*time.Millisecond)
}

// newSessionRefusedErr answers the error of a call to a remote server that
// starts each session and answers every tool call with HTTP 404, the
// status of a session it does not know, so the call is sent once more on
// a new session and refused there too.
func newSessionRefusedErr(t *testing.T) error {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "pg", Version: "1.0.0"}, nil)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"tools/call"`)) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(up.Close)
	return remoteCallErr(t, up.URL, 15*time.Second)
}

// oddStatusErr answers the error of a call of a read tool of a rest server
// whose API answers with the status 600, which is not an HTTP status.
func oddStatusErr(t *testing.T) error {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(600) }))
	t.Cleanup(api.Close)
	tool := manager.RestTool{Name: "list_rows", Access: "read", Description: "Lists rows.", Request: manager.RestRequest{Method: http.MethodGet, Path: "/rows"}}
	rt := manager.NewRestRuntime("pg", manager.RestSpec{BaseURL: api.URL, Tools: []manager.RestTool{tool}}, nil, nil)
	rt.AllowLoopback = true
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Stop)
	_, err := rt.Call(context.Background(), manager.CallInput{Tool: "list_rows", Session: "ses-1"})
	if err == nil {
		t.Fatal("the call ran, want an error")
	}
	return err
}
