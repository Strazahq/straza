package manager

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// restAPI is an API on loopback whose handler a test sets, and which counts
// the requests that reach it.
type restAPI struct {
	*httptest.Server
	hits atomic.Int32
}

// newRestAPI answers a started restAPI that serves h.
func newRestAPI(t *testing.T, h http.HandlerFunc) *restAPI {
	t.Helper()
	a := &restAPI{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.hits.Add(1)
		h(w, r)
	}))
	t.Cleanup(a.Close)
	return a
}

// restTool answers a tool of the access that sends method to path.
func restTool(name, access, method, path string) RestTool {
	return RestTool{Name: name, Access: access, Description: "Does " + name + ".", Request: RestRequest{Method: method, Path: path}}
}

// startedRest answers a started rest runtime named api at base with the
// tools ts, which may dial loopback as the standalone profile allows.
func startedRest(t *testing.T, base string, inject *InjectSpec, ts ...RestTool) *RestRuntime {
	t.Helper()
	rt := NewRestRuntime("api", RestSpec{BaseURL: base, Tools: ts}, inject, nil)
	rt.AllowLoopback = true
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(rt.Stop)
	return rt
}

// restKey injects the credential as Authorization: Bearer, and restSecret
// is the stored secret a test calls with.
var (
	restKey    = &InjectSpec{As: InjectHeader, Name: "Authorization", Template: "Bearer {{secret}}"}
	restSecret = &Secret{ID: "cred-1", Value: "the stored key"}
)

// answerWith answers code with body and the header pairs kv.
func answerWith(code int, body string, kv ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(kv); i += 2 {
			w.Header().Add(kv[i], kv[i+1])
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

// hangUp reads the request whole and closes the connection with no answer.
func hangUp(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// restTexts answers the text of each content block of res.
func restTexts(res *mcp.CallToolResult) []string {
	if res == nil {
		return nil
	}
	out := []string{}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			out = append(out, tc.Text)
		}
	}
	return out
}

// The answer sentences a test compares with.
const (
	restMayRun   = " The call may have taken effect, and Straza does not send it again. Check whether it took effect before you try it once more."
	restWentOK   = " The call went through, so do not send it again to get the answer."
	restRefusedA = "Straza did not send the call, because the arguments are not one JSON object. Correct the arguments and call the tool again."
)

// restRedirect is the redirect sentence for code on the server api.
func restRedirect(code int) string {
	return fmt.Sprintf("The API answered HTTP %d %s, a redirect, and Straza follows no redirect on a REST API server, so that the credential reaches only the address a person reviewed. "+
		"Tell the user, so that an administrator puts the address the API answers at into the document of api.", code, http.StatusText(code))
}

// TestRestRuntimeAnswers pins what Call returns for each kind of answer:
// the result's text blocks, whether it is an error, the status under
// ai.straza/http-status, or the error in place of a result, and that each
// request reached the API once.
func TestRestRuntimeAnswers(t *testing.T) {
	t.Parallel()
	read := restTool("items_get", "read", "GET", "/items")
	write := restTool("items_add", "write", "POST", "/items")
	purge := restTool("items_purge", "destructive", "DELETE", "/items")
	headers := read
	headers.ResponseHeaders = []string{"X-Rate-Remaining", "Link"}
	moved := read
	moved.ResponseHeaders = []string{"Location", "Link"}
	notText := "\xff\xfe\xfd"
	rows := []struct {
		name    string
		tool    RestTool
		inject  bool
		args    string
		handler http.HandlerFunc
		texts   []string // the text blocks of the result
		isError bool
		status  int   // what AnswerStatus reads
		err     error // the error in place of a result, compared by value or by text
		failed  bool  // an error the transport words, which is not ErrMayHaveRun
		hits    int32
	}{
		{name: "200 with text", tool: read, handler: answerWith(200, "hello"), texts: []string{"hello"}, status: 200, hits: 1},
		{name: "201 of a write tool", tool: write, handler: answerWith(201, `{"id":1}`), texts: []string{`{"id":1}`}, status: 201, hits: 1},
		{name: "200 with an empty body", tool: read, handler: answerWith(200, ""), texts: []string{"The API answered HTTP 200 OK with an empty body."}, status: 200, hits: 1},
		{name: "204", tool: write, handler: answerWith(204, ""), texts: []string{"The API answered HTTP 204 No Content with an empty body."}, status: 204, hits: 1},
		{name: "401 to a request with the credential", tool: read, inject: true, handler: answerWith(401, "bad key"), status: 401,
			err: &RefusedError{Server: "api", Status: 401}, hits: 1},
		{name: "401 to a request with no credential", tool: read, handler: answerWith(401, "no key"),
			texts: []string{"The API answered HTTP 401 Unauthorized.", "no key"}, isError: true, status: 401, hits: 1},
		{name: "403 to a request with the credential", tool: read, inject: true, handler: answerWith(403, "not yours"),
			texts: []string{"The API answered HTTP 403 Forbidden.", "not yours"}, isError: true, status: 403, hits: 1},
		{name: "429 with a wait", tool: read, handler: answerWith(429, "slow down", "Retry-After", "120"), status: 429,
			err: &RefusedError{Server: "api", Status: 429, RetryAfter: 120 * time.Second}, hits: 1},
		{name: "429 without a wait", tool: write, handler: answerWith(429, ""), status: 429,
			err: &RefusedError{Server: "api", Status: 429}, hits: 1},
		{name: "302 to a read tool", tool: read, handler: answerWith(302, "moved", "Location", "https://elsewhere.example/items"),
			texts: []string{restRedirect(302)}, isError: true, status: 302, hits: 1},
		{name: "302 to a write tool", tool: write, handler: answerWith(302, "moved", "Location", "https://elsewhere.example/items"),
			texts: []string{restRedirect(302) + restMayRun}, isError: true, status: 302, hits: 1},
		{name: "304 is no redirect", tool: read, handler: answerWith(304, ""),
			texts: []string{"The API answered HTTP 304 Not Modified."}, isError: true, status: 304, hits: 1},
		{name: "404", tool: read, handler: answerWith(404, "not found"),
			texts: []string{"The API answered HTTP 404 Not Found.", "not found"}, isError: true, status: 404, hits: 1},
		{name: "404 with an empty body", tool: read, handler: answerWith(404, ""),
			texts: []string{"The API answered HTTP 404 Not Found."}, isError: true, status: 404, hits: 1},
		{name: "500 to a read tool", tool: read, handler: answerWith(500, "boom"),
			texts: []string{"The API answered HTTP 500 Internal Server Error.", "boom"}, isError: true, status: 500, hits: 1},
		{name: "500 to a write tool", tool: write, handler: answerWith(500, "boom"),
			texts: []string{"The API answered HTTP 500 Internal Server Error." + restMayRun, "boom"}, isError: true, status: 500, hits: 1},
		{name: "503 to a destructive tool", tool: purge, handler: answerWith(503, ""),
			texts: []string{"The API answered HTTP 503 Service Unavailable." + restMayRun}, isError: true, status: 503, hits: 1},
		{name: "200 that is not text to a read tool", tool: read, handler: answerWith(200, notText),
			texts:   []string{"The API answered HTTP 200 OK with 3 bytes that are not text, and a tool of a REST API server returns text only, so Straza dropped the answer."},
			isError: true, status: 200, hits: 1},
		{name: "200 that is not text to a write tool", tool: write, handler: answerWith(200, notText),
			texts:   []string{"The API answered HTTP 200 OK with 3 bytes that are not text, and a tool of a REST API server returns text only, so Straza dropped the answer." + restWentOK},
			isError: true, status: 200, hits: 1},
		{name: "500 that is not text to a write tool", tool: write, handler: answerWith(500, notText),
			texts: []string{"The API answered HTTP 500 Internal Server Error." + restMayRun}, isError: true, status: 500, hits: 1},
		{name: "response headers on a 200", tool: headers, handler: answerWith(200, "hello", "Link", "<a>", "Link", "<b>", "X-Rate-Remaining", "5"),
			texts: []string{"hello", "Response headers:\nX-Rate-Remaining: 5\nLink: <a>\nLink: <b>"}, status: 200, hits: 1},
		{name: "response headers on a 404", tool: headers, handler: answerWith(404, "gone", "X-Rate-Remaining", "4"),
			texts: []string{"The API answered HTTP 404 Not Found.", "gone", "Response headers:\nX-Rate-Remaining: 4"}, isError: true, status: 404, hits: 1},
		{name: "response headers on a 302 leave out Location", tool: moved, handler: answerWith(302, "", "Location", "https://elsewhere.example/items", "Link", "<a>"),
			texts: []string{restRedirect(302), "Response headers:\nLink: <a>"}, isError: true, status: 302, hits: 1},
		{name: "response headers the answer lacks", tool: headers, handler: answerWith(200, "hello"), texts: []string{"hello"}, status: 200, hits: 1},
		{name: "no answer to a write tool", tool: write, handler: hangUp,
			err: mayHaveRunErr("the API of api took the call, but no answer Straza could read came back", nil), hits: 1},
		{name: "no answer to a read tool", tool: read, handler: hangUp, failed: true, hits: 1},
		{name: "arguments that are not an object", tool: read, args: `[1]`, handler: answerWith(200, "hello"),
			texts: []string{restRefusedA}, isError: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			api := newRestAPI(t, row.handler)
			var inject *InjectSpec
			if row.inject {
				inject = restKey
			}
			rt := startedRest(t, api.URL, inject, row.tool)
			res, err := rt.Call(context.Background(), CallInput{Tool: row.tool.Name, Args: json.RawMessage(row.args), Secret: restSecret, Session: "ses-1"})
			switch {
			case row.failed:
				if err == nil || errors.Is(err, ErrMayHaveRun) || res != nil {
					t.Errorf("Call = %v, %v, want the transport's error and not ErrMayHaveRun", res, err)
				}
			case row.err != nil:
				var refused *RefusedError
				if errors.As(row.err, &refused) {
					if got := (*RefusedError)(nil); !errors.As(err, &got) || !reflect.DeepEqual(got, refused) {
						t.Errorf("Call err = %#v, want %#v", err, refused)
					}
				} else if err == nil || err.Error() != row.err.Error() || errors.Is(err, ErrMayHaveRun) != errors.Is(row.err, ErrMayHaveRun) {
					t.Errorf("Call err = %v\nwant %v", err, row.err)
				}
				if res != nil {
					t.Errorf("Call answered a result beside its error: %v", restTexts(res))
				}
			default:
				if err != nil {
					t.Fatalf("Call err = %v", err)
				}
				if got := restTexts(res); !reflect.DeepEqual(got, row.texts) {
					t.Errorf("texts = %q\nwant %q", got, row.texts)
				}
				if res.IsError != row.isError {
					t.Errorf("IsError = %v, want %v", res.IsError, row.isError)
				}
				var want mcp.Meta
				if row.status != 0 {
					want = mcp.Meta{"ai.straza/http-status": row.status}
				}
				if len(res.Meta) != 0 || want != nil {
					if !reflect.DeepEqual(res.Meta, want) {
						t.Errorf("_meta = %v, want %v", res.Meta, want)
					}
				}
			}
			if got := AnswerStatus(res, err); got != row.status {
				t.Errorf("AnswerStatus = %d, want %d", got, row.status)
			}
			if got := api.hits.Load(); got != row.hits {
				t.Errorf("the API got %d requests, want %d", got, row.hits)
			}
		})
	}
}

// TestRestRuntimeFollowsNoRedirect pins that no redirect is followed, for
// each redirect status and for a tool that reads and one that writes: the
// address the API points at gets no request, the agent reads the redirect
// sentence, and no text names that address.
func TestRestRuntimeFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	read := restTool("items_get", "read", "GET", "/items")
	write := restTool("items_add", "write", "POST", "/items")
	for _, code := range []int{301, 302, 303, 307, 308} {
		for _, tool := range []RestTool{read, write} {
			t.Run(fmt.Sprintf("%d %s", code, tool.Access), func(t *testing.T) {
				t.Parallel()
				elsewhere := newRestAPI(t, answerWith(200, "you should not be here"))
				api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, elsewhere.URL+"/items", code)
				})
				rt := startedRest(t, api.URL, restKey, tool)
				res, err := rt.Call(context.Background(), CallInput{Tool: tool.Name, Secret: restSecret, Session: "ses-1"})
				if err != nil {
					t.Fatalf("Call err = %v", err)
				}
				want := restRedirect(code)
				if tool.Access != "read" {
					want += restMayRun
				}
				if got := restTexts(res); !reflect.DeepEqual(got, []string{want}) || !res.IsError {
					t.Errorf("result = %q, IsError %v, want %q as an error", got, res.IsError, want)
				}
				if got := AnswerStatus(res, err); got != code {
					t.Errorf("AnswerStatus = %d, want %d", got, code)
				}
				if n := elsewhere.hits.Load(); n != 0 {
					t.Errorf("the address of the redirect got %d requests, want 0", n)
				}
				if n := api.hits.Load(); n != 1 {
					t.Errorf("the API got %d requests, want 1", n)
				}
				if strings.Contains(strings.Join(restTexts(res), "\n"), elsewhere.URL) {
					t.Errorf("the result names the address of the redirect: %q", restTexts(res))
				}
			})
		}
	}
}

// TestRestRuntimeSendsOnce pins that a request is sent once when the API
// reads it and closes the connection the client reused for it. net/http
// sends a request again by itself on a reused connection when it is a GET
// or carries Idempotency-Key or X-Idempotency-Key, so such a request of a
// tool that does not only read goes over the transport without
// keep-alives, where no connection is reused. A POST without the header is
// reused and not sent again. A tool that reads shows why: on a reused
// connection net/http sends its GET, or its POST with the header, again.
func TestRestRuntimeSendsOnce(t *testing.T) {
	t.Parallel()
	post := func(access string) RestTool {
		p := restTool("items_add", access, "POST", "/items")
		p.Body = map[string]any{"type": "object"}
		return p
	}
	keyed := post("write")
	keyed.Params = map[string]RestParam{"key": {In: "header", Name: "X-Idempotency-Key", Type: "string"}}
	fixedKey := []RestHeader{{Name: "Idempotency-Key", Value: "fixed-key"}}
	const body = `{"body":{"name":"one"}}`
	rows := []struct {
		name     string
		tool     RestTool
		fixed    []RestHeader
		args     string
		header   string // the idempotency header the request carries, "" for none
		reused   bool
		arrivals int32
		mayRun   bool
	}{
		{"a GET marked destructive", restTool("items_purge", "destructive", "GET", "/items"), nil, "", "", false, 2, true},
		{"a GET marked write", restTool("items_touch", "write", "GET", "/items"), nil, "", "", false, 2, true},
		{"a POST", post("write"), nil, body, "", true, 2, true},
		{"a POST with Idempotency-Key as a fixed header", post("write"), fixedKey, body, "Idempotency-Key", false, 2, true},
		{"a POST with X-Idempotency-Key as a parameter", keyed, nil, `{"key":"agent-key","body":{"name":"one"}}`, "X-Idempotency-Key", false, 2, true},
		{"a GET marked read, which net/http sends again", restTool("items_get", "read", "GET", "/items"), nil, "", "", true, 3, false},
		{"a POST marked read with Idempotency-Key, which net/http sends again", post("read"), fixedKey, body, "Idempotency-Key", true, 3, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var arrivals, conns atomic.Int32
			var carried atomic.Bool
			api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if arrivals.Add(1) == 2 {
					carried.Store(row.header != "" && r.Header.Get(row.header) != "")
					hangUp(w, r)
					return
				}
				_, _ = io.WriteString(w, "answered")
			}))
			api.Config.ConnState = func(_ net.Conn, s http.ConnState) {
				if s == http.StateNew {
					conns.Add(1)
				}
			}
			api.Start()
			t.Cleanup(api.Close)
			rt := NewRestRuntime("api", RestSpec{BaseURL: api.URL, Headers: row.fixed, Tools: []RestTool{row.tool}}, nil, nil)
			rt.AllowLoopback = true
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rt.Stop)
			args := json.RawMessage(row.args)
			if _, err := rt.Call(context.Background(), CallInput{Tool: row.tool.Name, Args: args, Session: "ses-1"}); err != nil {
				t.Fatalf("the first call: %v", err)
			}
			var reused atomic.Bool
			ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
				GotConn: func(info httptrace.GotConnInfo) {
					if info.Reused {
						reused.Store(true)
					}
				},
			})
			res, err := rt.Call(ctx, CallInput{Tool: row.tool.Name, Args: args, Session: "ses-1"})
			if got := errors.Is(err, ErrMayHaveRun); got != row.mayRun {
				t.Errorf("the second call = %v, %v, want ErrMayHaveRun %v", restTexts(res), err, row.mayRun)
			}
			if got := reused.Load(); got != row.reused {
				t.Errorf("the second call reused a connection: %v, want %v", got, row.reused)
			}
			if got := arrivals.Load(); got != row.arrivals {
				t.Errorf("the API got %d requests, want %d", got, row.arrivals)
			}
			if !row.reused && conns.Load() != 2 {
				t.Errorf("the API saw %d connections, want 2, one for each call", conns.Load())
			}
			if row.header != "" && !carried.Load() {
				t.Errorf("the second request did not carry %s", row.header)
			}
		})
	}
}

// gzipped answers body packed with gzip.
func gzipped(t *testing.T, body []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestRestRuntimeAnswerLimit pins the limit of a tool's answer: an answer
// at the limit passes, one byte over is an AnswerTooLargeError with the
// limit, a gzip answer counts its unpacked bytes, and the passed-back
// headers count toward the same limit.
func TestRestRuntimeAnswerLimit(t *testing.T) {
	t.Parallel()
	small := restTool("items_get", "read", "GET", "/items")
	small.MaxResponseBytes = 1024
	wide := small
	wide.MaxResponseBytes = 4096
	whole := restTool("items_get", "read", "GET", "/items")
	padded := small
	padded.ResponseHeaders = []string{"X-Pad"}
	pad := strings.Repeat("p", 40)
	block := "Response headers:\nX-Pad: " + pad
	packed := gzipped(t, bytes.Repeat([]byte("a"), 1<<20))
	if len(packed) >= 4096 {
		t.Fatalf("the packed answer is %d bytes on the wire, want it under the limit", len(packed))
	}
	rows := []struct {
		name    string
		tool    RestTool
		handler http.HandlerFunc
		limit   int64 // the limit of the error, 0 for an answer that passes
		bytes   int   // the bytes of the result's text when it passes
	}{
		{"an answer at the limit", small, answerWith(200, strings.Repeat("a", 1024)), 0, 1024},
		{"an answer one byte over the limit", small, answerWith(200, strings.Repeat("a", 1025)), 1024, 0},
		{"an answer one byte over the default limit", whole, answerWith(200, strings.Repeat("a", 1<<20+1)), 1 << 20, 0},
		{"an answer at the default limit", whole, answerWith(200, strings.Repeat("a", 1<<20)), 0, 1 << 20},
		{"a gzip answer small on the wire and over the limit unpacked", wide, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(packed)
		}, 4096, 0},
		{"headers and body at the limit", padded, answerWith(200, strings.Repeat("a", 1024-len(block)), "X-Pad", pad), 0, 1024},
		{"headers that carry the answer over the limit", padded, answerWith(200, strings.Repeat("a", 1024-len(block)+1), "X-Pad", pad), 1024, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			api := newRestAPI(t, row.handler)
			rt := startedRest(t, api.URL, nil, row.tool)
			res, err := rt.Call(context.Background(), CallInput{Tool: row.tool.Name, Session: "ses-1"})
			if row.limit > 0 {
				if got := (*AnswerTooLargeError)(nil); !errors.As(err, &got) || got.Limit != row.limit || res != nil {
					t.Errorf("Call = %v, %v, want an AnswerTooLargeError with the limit %d", restTexts(res), err, row.limit)
				}
				return
			}
			if err != nil {
				t.Fatalf("Call err = %v", err)
			}
			if got := len(strings.Join(restTexts(res), "")); got != row.bytes {
				t.Errorf("the result holds %d bytes of text, want %d", got, row.bytes)
			}
		})
	}
}

// TestAnswerTooLargeLimitText pins the text of an answer over a tool's
// limit, with the size in whole MiB or KiB where it divides evenly and in
// bytes otherwise, and the text of an answer over the cap of an MCP
// server, which has no limit set.
func TestAnswerTooLargeLimitText(t *testing.T) {
	t.Parallel()
	rows := []struct {
		limit int64
		size  string
	}{
		{1 << 20, "1 MiB"}, {16 << 20, "16 MiB"}, {1024, "1 KiB"}, {4096, "4 KiB"}, {1536, "1536 bytes"}, {1025, "1025 bytes"}, {3 << 20, "3 MiB"}, {1<<20 + 1024, "1025 KiB"},
	}
	for _, row := range rows {
		want := "the API sent an answer larger than " + row.size + ", the limit of the tool, which Straza does not accept"
		if got := (&AnswerTooLargeError{Limit: row.limit}).Error(); got != want {
			t.Errorf("Limit %d: %q, want %q", row.limit, got, want)
		}
	}
	if got := (&AnswerTooLargeError{}).Error(); !strings.HasPrefix(got, "the server sent an answer larger than 16 MiB") {
		t.Errorf("with no limit: %q, want the text of the cap", got)
	}
}

// TestRestRuntimeRefusesAnUnsafeCredential pins the check of the rendered
// credential: a byte below 0x20 other than a tab, or 0x7F, refuses the call
// before anything is sent, with a sentence that does not hold the secret
// and an error that matches ErrUnsafeCredential, and a tab passes.
func TestRestRuntimeRefusesAnUnsafeCredential(t *testing.T) {
	t.Parallel()
	const refusal = "the credential of api holds a line break or another character that an HTTP header cannot carry, so the call was not sent"
	rows := []struct {
		name, value string
		refused     bool
	}{
		{"a line break", "the stored\nkey", true},
		{"a carriage return", "the stored\rkey", true},
		{"a NUL", "the stored\x00key", true},
		{"DEL", "the stored\x7fkey", true},
		{"an escape", "the stored\x1bkey", true},
		{"a tab", "the stored\tkey", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var seen atomic.Value
			api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
				seen.Store(r.Header.Get("Authorization"))
				_, _ = io.WriteString(w, "ok")
			})
			rt := startedRest(t, api.URL, restKey, restTool("items_get", "read", "GET", "/items"))
			res, err := rt.Call(context.Background(), CallInput{Tool: "items_get", Secret: &Secret{ID: "cred-1", Value: row.value}, Session: "ses-1"})
			if !row.refused {
				if err != nil || seen.Load() != "Bearer "+row.value {
					t.Errorf("Call = %v, %v, the API saw %q, want the credential sent", restTexts(res), err, seen.Load())
				}
				return
			}
			if err == nil || err.Error() != refusal || res != nil || !errors.Is(err, ErrUnsafeCredential) {
				t.Errorf("Call = %v, %v\nwant %q matching ErrUnsafeCredential", restTexts(res), err, refusal)
			}
			if err != nil && strings.Contains(err.Error(), "stored") {
				t.Errorf("the refusal holds the secret: %v", err)
			}
			if n := api.hits.Load(); n != 0 {
				t.Errorf("the API got %d requests, want 0", n)
			}
		})
	}
}

// TestRetryAfter pins how the wait of a 429 is read: whole seconds from 1
// to 86,400, or an HTTP date in the future as the seconds from now within
// the same bounds, and 0 for anything else.
func TestRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	date := func(d time.Duration) string { return now.Add(d).Format(http.TimeFormat) }
	rows := []struct {
		value string
		want  time.Duration
	}{
		{"", 0}, {"1", time.Second}, {"120", 120 * time.Second}, {"86400", 86400 * time.Second},
		{"86401", 0}, {"0", 0}, {"-5", 0}, {"+5", 0}, {"1.5", 0}, {" 5", 0}, {"abc", 0}, {"99999999999999999999999", 0},
		{date(90 * time.Second), 90 * time.Second},
		{date(86400 * time.Second), 86400 * time.Second},
		{date(86401 * time.Second), 0},
		{date(-time.Minute), 0},
		{date(0), 0},
		{now.Add(time.Minute).Format(time.RFC850), time.Minute},
		{now.Add(time.Minute).Format(time.ANSIC), time.Minute},
	}
	for _, row := range rows {
		if got := retryAfter(row.value, now); got != row.want {
			t.Errorf("retryAfter(%q) = %v, want %v", row.value, got, row.want)
		}
	}
}

// TestRestRuntimeLifecycle pins the methods of RestRuntime other than
// Call: Ready only after Start, the announced tools, no instructions and no
// resources, an error for a resource read, a ping that sends nothing, and
// two transports with a bound on the answer's headers, the second without
// keep-alives.
func TestRestRuntimeLifecycle(t *testing.T) {
	t.Parallel()
	api := newRestAPI(t, answerWith(200, "ok"))
	rt := NewRestRuntime("api", RestSpec{BaseURL: api.URL, Tools: []RestTool{
		restTool("items_get", "read", "GET", "/items"), restTool("items_add", "write", "POST", "/items"),
	}}, nil, nil)
	ctx := context.Background()
	if rt.Ready() {
		t.Error("Ready before Start")
	}
	if _, err := rt.Call(ctx, CallInput{Tool: "items_get", Session: "ses-1"}); !errors.Is(err, ErrNotReady) {
		t.Errorf("a call before Start = %v, want ErrNotReady", err)
	}
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Stop)
	if !rt.Ready() {
		t.Error("not Ready after Start")
	}
	tools, err := rt.Tools(ctx, nil)
	if err != nil || len(tools) != 2 || tools[0].Name != "items_add" || tools[1].Name != "items_get" {
		t.Errorf("Tools = %v, %v, want items_add and items_get", tools, err)
	}
	if text, err := rt.Instructions(ctx, nil); text != "" || err != nil {
		t.Errorf("Instructions = %q, %v, want none", text, err)
	}
	if rs, err := rt.Resources(ctx, nil); len(rs) != 0 || err != nil {
		t.Errorf("Resources = %v, %v, want none", rs, err)
	}
	if _, err := rt.ReadResource(ctx, nil, "ui://api/view"); err == nil {
		t.Error("ReadResource answered no error")
	}
	if err := rt.Ping(ctx, nil); err != nil {
		t.Errorf("Ping = %v", err)
	}
	if n := api.hits.Load(); n != 0 {
		t.Errorf("the API got %d requests from Start, Tools and Ping, want 0", n)
	}
	for _, tr := range []*http.Transport{rt.transport, rt.once} {
		if tr.MaxResponseHeaderBytes != 64<<10 {
			t.Errorf("MaxResponseHeaderBytes = %d, want 64 KiB", tr.MaxResponseHeaderBytes)
		}
	}
	if rt.transport.DisableKeepAlives || !rt.once.DisableKeepAlives {
		t.Errorf("keep-alives off: %v and %v, want false and true", rt.transport.DisableKeepAlives, rt.once.DisableKeepAlives)
	}
}
