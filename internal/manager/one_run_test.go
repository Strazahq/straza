package manager

import (
	"bufio"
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
	"strings"
	"sync"
	"testing"

	"github.com/strazahq/straza/internal/mcphold"
	"github.com/strazahq/straza/internal/store"
)

// The answers to a tools/call that are no result in the revision Straza
// speaks, because they ask for more input, and a plain result.
const (
	asksRequests = `{"resultType":"input_required","inputRequests":{"a":{"method":"elicitation/create","params":{"message":"sure?","requestedSchema":{"type":"object"}}}}}`
	asksState    = `{"resultType":"input_required","requestState":"s-1"}`
	asksNothing  = `{"resultType":"input_required"}`
	finishedText = `{"content":[{"type":"text","text":"done"}]}`
)

// rawAnswer answers the JSON-RPC message msg of a client as an MCP server
// with the one tool act does, "" for a notification. A tools/call answers
// result, and server/discover the error of a server that does not know it.
func rawAnswer(msg []byte, result string) (method, answer string) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	_ = json.Unmarshal(msg, &m)
	out := `{}`
	switch m.Method {
	case "server/discover":
		return m.Method, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"no such method"}}`, m.ID)
	case "initialize":
		out = fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{"tools":{}},"serverInfo":{"name":"raw","version":"1"}}`, m.Params.ProtocolVersion)
	case "tools/list":
		out = `{"tools":[{"name":"act","inputSchema":{"type":"object"}}]}`
	case "tools/call":
		out = result
	}
	if len(m.ID) == 0 {
		return m.Method, ""
	}
	return m.Method, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, out)
}

// runRawHelper is an MCP server on stdio that logs each message it reads to
// the file log in dir and runs a tools/call by writing "ran" there. It
// answers the call with the text of the file answer in dir: a result, "cut"
// for half an answer and the end of the process, "big" for an answer over
// maxAnswerBytes, or "lines" for one that is broken into lines under it.
func runRawHelper(dir string) {
	log := func(line string) {
		f, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			panic(err)
		}
		_, _ = fmt.Fprintln(f, line)
		_ = f.Close()
	}
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return
		}
		mode, _ := os.ReadFile(filepath.Join(dir, "answer")) // #nosec G304 -- the test names the directory
		method, answer := rawAnswer(line, string(mode))
		log(strings.TrimSpace(string(line)))
		if method == "tools/call" {
			log("ran")
			switch string(mode) {
			case "cut":
				fmt.Print(`{"jsonrpc":"2.0","id":`)
				os.Exit(3)
			case "big":
				_, answer = rawAnswer(line, `{"content":[{"type":"text","text":"`+strings.Repeat("x", maxAnswerBytes)+`"}]}`)
			case "lines":
				item := `{"type":"text","text":"` + strings.Repeat("x", maxAnswerBytes/4) + `"}`
				_, answer = rawAnswer(line, `{"content":[`+strings.Repeat(item+",\n", 5)+item+`]}`)
			}
		}
		if answer != "" {
			fmt.Println(answer)
		}
	}
}

// onceUpstream is a hand-written streamable HTTP MCP server that counts the
// tools/call requests it got, the runs of its tool and the sessions it
// opened. call, when set, answers a tools/call and says whether it ran, and
// resume answers a GET. failPing answers the next ping. sessions says whether
// it hands out session ids, and speaks which revision it answers, "" for the
// one asked for.
type onceUpstream struct {
	*httptest.Server
	sessions, stream bool
	speaks           string

	mu                   sync.Mutex
	call                 func(w http.ResponseWriter, n int, answer string) (ran bool)
	resume               http.HandlerFunc
	failPing             func(http.ResponseWriter)
	result               string
	posts, runs, opened  int
	discovers, cancelled int
	offered              []string
}

func newOnceUpstream(t *testing.T, sessions, stream bool) *onceUpstream {
	t.Helper()
	u := &onceUpstream{sessions: sessions, stream: stream, result: finishedText}
	u.Server = httptest.NewServer(u)
	t.Cleanup(u.Close)
	return u
}

func (u *onceUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if r.Method != http.MethodPost {
		if r.Method == http.MethodGet && u.resume != nil {
			u.resume(w, r)
		}
		return
	}
	body, _ := io.ReadAll(r.Body)
	method, answer := rawAnswer(body, u.result)
	switch method {
	case "initialize":
		u.opened++
		u.offered = append(u.offered, string(body))
		if u.speaks != "" {
			answer = strings.Replace(answer, "2025-11-25", u.speaks, 1)
		}
		if u.sessions {
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("s-%d", u.opened))
		}
	case "ping":
		if fail := u.failPing; fail != nil {
			u.failPing = nil
			fail(w)
			return
		}
	case "server/discover":
		u.discovers++
	case "notifications/cancelled":
		u.cancelled++
	case "tools/call":
		u.posts++
		if u.call != nil {
			if u.call(w, u.posts, answer) {
				u.runs++
			}
			return
		}
		u.runs++
	}
	switch {
	case answer == "":
		w.WriteHeader(http.StatusAccepted)
	case u.stream:
		writeEvent(w, "", answer)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}
}

// writeEvent writes data as one event of an event stream, with the event id
// when it is set.
func writeEvent(w http.ResponseWriter, id, data string) {
	w.Header().Set("Content-Type", "text/event-stream")
	if id != "" {
		_, _ = fmt.Fprintf(w, "id: %s\nretry: 10\n", id)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
}

// status answers a tools/call with an HTTP status and body, as a server that
// runs the call or does not.
func status(code int, body string, ran bool) func(http.ResponseWriter, int, string) bool {
	return func(w http.ResponseWriter, _ int, _ string) bool {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
		return ran
	}
}

const (
	rpcBody  = `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"words of the server"}}`
	noticeEv = `{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info","data":"working"}}`
)

// callError says which error a call answered, as the gateway tells them
// apart.
func callError(err error) string {
	refused := (*RefusedError)(nil)
	switch {
	case err == nil:
		return ""
	case errors.As(err, new(*mcphold.InputRequiredError)):
		return "asks for input"
	case errors.As(err, new(*AnswerTooLargeError)):
		return "too large"
	case errors.Is(err, ErrMayHaveRun):
		return "may have run"
	case errors.As(err, &refused):
		return fmt.Sprintf("refused with %d", refused.Status)
	}
	return err.Error()
}

// oneRunRow is one way a server answers one approved call: how often the
// tool ran, how often the call was sent, and the error the call answered.
type oneRunRow struct {
	name        string
	result      string // the result of a call that runs
	call        func(w http.ResponseWriter, n int, answer string) bool
	resume      http.HandlerFunc
	runs, posts int
	want        string
}

// TestOneApprovedCallRunsOnce pins that one call of Manager.Call never runs
// twice, whatever the server answers, over JSON answers and event streams,
// with a server that hands out session ids and one that does not. Only a 404
// in place of running the call is sent once more, on a new session, whatever
// its body says. The bodies hold a JSON-RPC error where a server or a proxy
// can write one, which must not read as the server's answer to the call.
func TestOneApprovedCallRunsOnce(t *testing.T) {
	t.Parallel()
	first404 := func(body string) func(http.ResponseWriter, int, string) bool {
		return func(w http.ResponseWriter, n int, answer string) bool {
			if n == 2 { // the warm call was the first
				return status(http.StatusNotFound, body, false)(w, n, answer)
			}
			return status(http.StatusOK, answer, true)(w, n, answer)
		}
	}
	rows := []oneRunRow{
		{name: "a result", result: finishedText, runs: 1, posts: 1},
		{name: "input required, with requests", result: asksRequests, runs: 1, posts: 1, want: "asks for input"},
		{name: "input required, with a state alone", result: asksState, runs: 1, posts: 1, want: "asks for input"},
		{name: "input required, and nothing asked", result: asksNothing, runs: 1, posts: 1, want: "asks for input"},
		{name: "a request the SDK does not know", result: `{"resultType":"input_required","inputRequests":{"a":{"method":"x/y"}}}`, runs: 1, posts: 1, want: "may have run"},
		{name: "a JSON-RPC error", result: `null,"error":{"code":-32000,"message":"no"}`, runs: 1, posts: 1, want: `calling "tools/call": no`},
		{name: "500 after the run", call: status(500, "broke", true), runs: 1, posts: 1, want: "may have run"},
		{name: "500 with a JSON-RPC error after the run", call: status(500, rpcBody, true), runs: 1, posts: 1, want: "may have run"},
		{name: "502 with a JSON-RPC error after the run", call: status(502, rpcBody, true), runs: 1, posts: 1, want: "may have run"},
		{name: "300 with a JSON-RPC error after the run", call: status(300, rpcBody, true), runs: 1, posts: 1, want: "may have run"},
		{name: "307 to nowhere with a JSON-RPC error after the run", call: status(307, rpcBody, true), runs: 1, posts: 1, want: "may have run"},
		{name: "504 after the run", call: status(504, "", true), runs: 1, posts: 1, want: "may have run"},
		{name: "408 after the run", call: status(408, rpcBody, true), runs: 1, posts: 1, want: "may have run"},
		{name: "404 before the run", call: first404("not found"), result: finishedText, runs: 1, posts: 2},
		{name: "404 with a JSON-RPC error before the run", call: first404(rpcBody), result: finishedText, runs: 1, posts: 2},
		{name: "404 on every session", call: status(404, rpcBody, false), runs: 0, posts: 2, want: "the MCP server once did not take the call on a new session either, so the call did not run"},
		{name: "400 with a JSON-RPC error", call: status(400, rpcBody, false), runs: 0, posts: 1, want: "refused with 400"},
		{name: "401 with a JSON-RPC error", call: status(401, rpcBody, false), runs: 0, posts: 1, want: "refused with 401"},
		{name: "403", call: status(403, "", false), runs: 0, posts: 1, want: "refused with 403"},
		{name: "429", call: status(429, rpcBody, false), runs: 0, posts: 1, want: "refused with 429"},
		{name: "half a JSON answer", call: status(200, `{"jsonrpc":"2.0","id":`, true), runs: 1, posts: 1, want: "may have run"},
		{name: "an answer over the cap", result: `{"content":[{"type":"text","text":"` + strings.Repeat("x", maxAnswerBytes) + `"}]}`, runs: 1, posts: 1, want: "too large"},
		{name: "a stream cut before the answer", runs: 1, posts: 1, want: "may have run", call: func(w http.ResponseWriter, _ int, _ string) bool {
			writeEvent(w, "", noticeEv)
			return true
		}},
		{name: "a stream cut in the answer", runs: 1, posts: 1, want: "may have run", call: func(w http.ResponseWriter, _ int, answer string) bool {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+answer[:len(answer)/2])
			return true
		}},
		{name: "a stream cut and resumed", result: finishedText, runs: 1, posts: 1, call: func(w http.ResponseWriter, _ int, _ string) bool {
			writeEvent(w, "1", noticeEv)
			return true
		}},
		{name: "a stream cut and gone at the resume", runs: 1, posts: 1, want: "may have run",
			call: func(w http.ResponseWriter, _ int, _ string) bool {
				writeEvent(w, "1", noticeEv)
				return true
			},
			resume: func(w http.ResponseWriter, _ *http.Request) { status(404, rpcBody, false)(w, 0, "") }},
	}
	for _, sessions := range []bool{true, false} {
		for _, stream := range []bool{false, true} {
			for _, row := range rows {
				t.Run(fmt.Sprintf("%s, sessions %v, stream %v", row.name, sessions, stream), func(t *testing.T) {
					t.Parallel()
					up := newOnceUpstream(t, sessions, stream)
					mgr, _ := testManager(t)
					ctx := context.Background()
					if _, err := mgr.Install(ctx, remoteManifest(t, "once", up.URL), store.AppSourceAPI); err != nil {
						t.Fatal(err)
					}
					waitStatus(t, mgr, "once", StatusRunning)
					call := func() (string, error) {
						res, err := mgr.Call(ctx, "ses-1", "", "once", "act", nil, nil, nil)
						raw, _ := json.Marshal(res)
						return string(raw), err
					}
					if _, err := call(); err != nil {
						t.Fatalf("the warm call = %v", err)
					}
					up.mu.Lock()
					up.call, up.resume = row.call, row.resume
					if up.resume == nil {
						last := `{"jsonrpc":"2.0","id":%d,"result":` + row.result + `}`
						up.resume = func(w http.ResponseWriter, _ *http.Request) { writeEvent(w, "2", fmt.Sprintf(last, 3)) }
					}
					if row.result != "" {
						up.result = row.result
					}
					posts, runs := up.posts, up.runs
					up.mu.Unlock()
					got, err := call()
					if e := callError(err); e != row.want {
						t.Errorf("the call answered the error %q, want %q", e, row.want)
					}
					if err == nil && got != finishedText {
						t.Errorf("the call answered %s", got)
					}
					if err != nil && (got != "null" || strings.Contains(err.Error(), "words of the server")) {
						t.Errorf("the failed call answered %s and %v", got, err)
					}
					up.mu.Lock()
					defer up.mu.Unlock()
					if up.runs-runs != row.runs || up.posts-posts != row.posts {
						t.Errorf("the tool ran %d times on %d requests, want %d on %d", up.runs-runs, up.posts-posts, row.runs, row.posts)
					}
					if up.discovers != 0 {
						t.Errorf("Straza sent %d server/discover, want none", up.discovers)
					}
					for _, init := range up.offered {
						if !strings.Contains(init, `"protocolVersion":"2025-11-25"`) {
							t.Errorf("Straza offered %s, want 2025-11-25", init)
						}
					}
				})
			}
		}
	}
}

// TestOneApprovedCallRunsOnceOverStdio is TestOneApprovedCallRunsOnce for a
// command server, whose process answers on its stdout.
func TestOneApprovedCallRunsOnceOverStdio(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, answer, want string }{
		{"a result", finishedText, ""},
		{"input required, with requests", asksRequests, "asks for input"},
		{"input required, with a state alone", asksState, "asks for input"},
		{"input required, and nothing asked", asksNothing, "asks for input"},
		{"a line cut in the middle", "cut", "may have run"},
		{"a line over the cap", "big", "too large"},
		{"a value over the cap in lines under it", "lines", "may have run"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "answer"), []byte(row.answer), 0o600); err != nil {
				t.Fatal(err)
			}
			mgr, _ := testManager(t)
			ctx := context.Background()
			if _, err := mgr.Install(ctx, helperManifest(t, "once", nil, EnvVar{Name: "STRAZA_RAW_HELPER", Value: dir}), store.AppSourceAPI); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, mgr, "once", StatusRunning)
			res, err := mgr.Call(ctx, "ses-1", "", "once", "act", nil, nil, nil)
			if e := callError(err); e != row.want {
				t.Errorf("the call answered the error %q, want %q", e, row.want)
			}
			if raw, _ := json.Marshal(res); err == nil && string(raw) != finishedText || err != nil && res != nil {
				t.Errorf("the call answered %s and %v", raw, err)
			}
			log, err := os.ReadFile(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			if n := bytes.Count(log, []byte("ran\n")); n != 1 {
				t.Errorf("the tool ran %d times, want once:\n%s", n, log)
			}
			if bytes.Contains(log, []byte("server/discover")) || !bytes.Contains(log, []byte(`"protocolVersion":"2025-11-25"`)) {
				t.Errorf("Straza did not offer 2025-11-25 alone:\n%s", log)
			}
		})
	}
}
