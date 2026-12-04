package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// capUpstream is an in-process streamable-HTTP MCP server whose tool big
// answers a text of the size its call asks for. It counts the requests that
// show whether the SDK sent a call again or resumed its stream: tools/call
// POSTs, notifications/cancelled POSTs, initialize POSTs, GETs that carry a
// Last-Event-ID and DELETEs.
type capUpstream struct {
	*httptest.Server
	calls, cancels, inits, resumes, deletes atomic.Int32
}

func newCapUpstream(t *testing.T, opts *mcp.StreamableHTTPOptions) *capUpstream {
	t.Helper()
	u := &capUpstream{}
	srv := mcp.NewServer(&mcp.Implementation{Name: "big", Version: "1.0.0"}, nil)
	type bigArgs struct {
		Size int `json:"size"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "big", Description: "answer size bytes"},
		func(_ context.Context, _ *mcp.CallToolRequest, a bigArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", a.Size)}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, opts)
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if r.Header.Get("Last-Event-ID") != "" {
				u.resumes.Add(1)
			}
		case http.MethodDelete:
			u.deletes.Add(1)
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			switch {
			case bytes.Contains(body, []byte(`"tools/call"`)):
				u.calls.Add(1)
			case bytes.Contains(body, []byte(`"notifications/cancelled"`)):
				u.cancels.Add(1)
			case bytes.Contains(body, []byte(`"initialize"`)):
				u.inits.Add(1)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

// TestRemoteCallAnswerTooLarge pins a tool call whose answer is one byte
// over the cap, as a JSON body and as an event stream: the call fails with
// AnswerTooLargeError, the SDK neither sends it again nor resumes the stream
// with a Last-Event-ID, at most one notice cancels it, the session is
// closed, and the next call of the same caller runs on a new session.
func TestRemoteCallAnswerTooLarge(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		opts *mcp.StreamableHTTPOptions
	}{
		{"a JSON answer", &mcp.StreamableHTTPOptions{JSONResponse: true}},
		{"an event stream", nil},
		{"an event stream the server can resume", &mcp.StreamableHTTPOptions{EventStore: mcp.NewMemoryEventStore(nil)}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			up := newCapUpstream(t, row.opts)
			r := besideRuntime("big", RemoteSpec{URL: up.URL, Auth: AuthInject}, nil)
			t.Cleanup(r.Stop)
			ctx := context.Background()
			// The text is the cap, and the JSON-RPC envelope around it puts
			// the message just over.
			_, err := r.Call(ctx, CallInput{Tool: "big", Session: "ses-1", Args: json.RawMessage(`{"size":16777216}`)})
			if !errors.As(err, new(*AnswerTooLargeError)) {
				t.Fatalf("the oversized call = %v, want an AnswerTooLargeError", err)
			}
			if got := err.Error(); got != (&AnswerTooLargeError{}).Error() {
				t.Errorf("the error reads %q, want the cap's own sentence", got)
			}
			res, err := r.Call(ctx, CallInput{Tool: "big", Session: "ses-1", Args: json.RawMessage(`{"size":5}`)})
			if err != nil || textOf(res) != "xxxxx" {
				t.Fatalf("the next call = %v, %v, want xxxxx", res, err)
			}
			waitFor(t, 10*time.Second, "the DELETE of the closed session", func() bool { return up.deletes.Load() == 1 })
			// The SDK waits a second or more before it resumes a stream, so
			// a resume would show by now.
			time.Sleep(2500 * time.Millisecond)
			if got := up.calls.Load(); got != 2 {
				t.Errorf("the server got %d tools/call POSTs, want 2: the oversized call went out again", got)
			}
			if got := up.resumes.Load(); got != 0 {
				t.Errorf("the SDK resumed the stream %d times with a Last-Event-ID, want none", got)
			}
			if got := up.cancels.Load(); got > 1 {
				t.Errorf("the server got %d cancel notices, want at most 1", got)
			}
			if got := up.inits.Load(); got != 2 {
				t.Errorf("the server got %d initialize POSTs, want 2: the next call did not run on a new session", got)
			}
		})
	}
}
