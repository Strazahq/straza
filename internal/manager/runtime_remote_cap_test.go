package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// fillTo answers a finished result whose JSON-RPC answer to the request id
// is size bytes long, prefix included.
func fillTo(size int, prefix, id string) string {
	const head, tail = `{"content":[{"type":"text","text":"`, `"}]}`
	frame := len(prefix) + len(`{"jsonrpc":"2.0","id":,"result":}`) + len(id)
	return head + strings.Repeat("x", size-frame-len(head)-len(tail)) + tail
}

// TestAnswerAtTheCapPasses pins that an answer of exactly maxAnswerBytes
// reaches the caller as a JSON body, as one event of a stream and as one line
// of a process, so no limit of the SDK trips before Straza's own, and that
// one byte more is an AnswerTooLargeError on each.
func TestAnswerAtTheCapPasses(t *testing.T) {
	t.Parallel()
	for _, over := range []int{0, 1} {
		check := func(lane string, err error) {
			if tooLarge := errors.As(err, new(*AnswerTooLargeError)); tooLarge != (over == 1) || (err != nil) != (over == 1) {
				t.Errorf("%s, %d bytes over the cap: %v", lane, over, err)
			}
		}
		for _, stream := range []bool{false, true} {
			up := newOnceUpstream(t, true, stream)
			prefix := ""
			if stream {
				prefix = "data: \n" // the newline that ends the line is part of the event
			}
			up.result = fillTo(maxAnswerBytes+over, prefix, "2")
			r := besideRuntime("once", RemoteSpec{URL: up.URL}, nil)
			t.Cleanup(r.Stop)
			_, err := r.Call(context.Background(), CallInput{Tool: "act"})
			check(fmt.Sprintf("over HTTP, stream %v", stream), err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "answer"), []byte(fillTo(maxAnswerBytes+over, "", "2")), 0o600); err != nil {
			t.Fatal(err)
		}
		r := startCommandRuntime(t, helperSpec(t, EnvVar{Name: "STRAZA_RAW_HELPER", Value: dir}))
		_, err := r.Call(context.Background(), CallInput{Tool: "act"})
		check("over stdio", err)
	}
}

// TestLostAnswerEndsItsOwnCallAlone pins what a call loses when another call
// of the same session gets an answer Straza cannot take: nothing. A small
// call waits on the session while a big one beside it passes the cap, is
// refused by its charge or breaks off, as a JSON body and as an event
// stream. The small call still gets its text, and the big one its own error.
func TestLostAnswerEndsItsOwnCallAlone(t *testing.T) {
	t.Parallel()
	refuse := func(ctx context.Context) context.Context {
		return WithAnswerCharge(ctx, (&chargeLog{refuse: refuseOver(256 << 10)}).charge)
	}
	plain := func(ctx context.Context) context.Context { return ctx }
	for _, tc := range []struct {
		name string
		size int
		cut  bool // the server drops the connection within the big answer
		with func(context.Context) context.Context
		is   func(error) bool
	}{
		{"past the cap", maxAnswerBytes, false, plain, func(err error) bool { return errors.As(err, new(*AnswerTooLargeError)) }},
		{"refused by its charge", 1 << 20, false, refuse, func(err error) bool { return errors.Is(err, ErrAnswerNoMemory) }},
		{"broken off", 1 << 20, true, plain, func(err error) bool { return errors.Is(err, ErrMayHaveRun) }},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stream %v", tc.name, stream), func(t *testing.T) {
				t.Parallel()
				held, gate := make(chan struct{}, 1), make(chan struct{})
				release := sync.OnceFunc(func() { close(gate) })
				srv := mcp.NewServer(&mcp.Implementation{Name: "pair", Version: "1.0.0"}, nil)
				text := func(s string) *mcp.CallToolResult {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
				}
				mcp.AddTool(srv, &mcp.Tool{Name: "small"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
					held <- struct{}{}
					select {
					case <-gate:
					case <-ctx.Done():
					}
					return text("small answer"), nil, nil
				})
				mcp.AddTool(srv, &mcp.Tool{Name: "big"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
					return text(strings.Repeat("x", tc.size)), nil, nil
				})
				handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: !stream})
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(body))
					if tc.cut && bytes.Contains(body, []byte(`"big"`)) {
						// net/http drops the connection of an answer shorter
						// than it says.
						w.Header().Set("Content-Type", map[bool]string{true: "text/event-stream", false: "application/json"}[stream])
						w.Header().Set("Content-Length", strconv.Itoa(tc.size))
						_, _ = io.WriteString(w, strings.Repeat("x", tc.size/2))
						return
					}
					handler.ServeHTTP(w, r)
				}))
				t.Cleanup(up.Close)
				t.Cleanup(release)
				r := besideRuntime("pair", RemoteSpec{URL: up.URL}, nil)
				t.Cleanup(r.Stop)

				type answer struct {
					res *mcp.CallToolResult
					err error
				}
				small := make(chan answer, 1)
				go func() {
					res, err := r.Call(context.Background(), CallInput{Tool: "small", Session: "ses-1"})
					small <- answer{res, err}
				}()
				<-held
				if _, err := r.Call(tc.with(context.Background()), CallInput{Tool: "big", Session: "ses-1"}); !tc.is(err) {
					t.Errorf("the big call = %.200v, want its own error", err)
				}
				select {
				case a := <-small:
					t.Fatalf("the small call ended with the big one: %v, %v", a.res, a.err)
				case <-time.After(500 * time.Millisecond): // time for a session that ends to end its calls
				}
				release()
				if a := <-small; a.err != nil || textOf(a.res) != "small answer" {
					t.Errorf("the small call beside it = %v, %v, want its answer", a.res, a.err)
				}
			})
		}
	}
}

// TestJSONAnswerReadsAsWritten pins that the way Straza hands the JSON answer
// of a tool call to the SDK changes nothing in it: an answer over several
// lines reads as one of one line, and a raw line break or tab inside a text,
// which JSON does not allow, is refused as before.
func TestJSONAnswerReadsAsWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, want string // want "" for an answer Straza cannot read
	}{
		{"one line", `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"a\nb: c"}]}}`, "a\nb: c"},
		{"several lines", "\n{\r\n  \"jsonrpc\": \"2.0\",\n\n\r\n  \"id\": %s,\r  \"result\": {\n\"content\": [{\"type\": \"text\", \"text\": \"data: a  \"}]\n}\n}\n\n", "data: a  "},
		{"a text that looks like the end of an event", `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"\n\ndata: {}\n\n"}]}}`, "\n\ndata: {}\n\n"},
		{"a raw line break in a text", "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"a\nb\"}]}}", ""},
		{"a raw carriage return in a text", "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"a\rb\"}]}}", ""},
		{"an empty body", "%.0s", ""},
		{"no JSON", "data: %s\n\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			up := newMethodUpstream(t)
			up.answerNext("tools/call", func(w http.ResponseWriter, id string) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				_, _ = fmt.Fprintf(w, tc.body, id)
			})
			r := besideRuntime("up", RemoteSpec{URL: up.URL}, nil)
			t.Cleanup(r.Stop)
			res, err := r.Call(context.Background(), CallInput{Tool: "echo"})
			switch {
			case tc.want == "" && !errors.Is(err, ErrMayHaveRun):
				t.Errorf("the call = %v, %v, want ErrMayHaveRun", res, err)
			case tc.want != "" && (err != nil || textOf(res) != tc.want):
				t.Errorf("the call = %v, %v, want %q", res, err, tc.want)
			}
		})
	}
}
