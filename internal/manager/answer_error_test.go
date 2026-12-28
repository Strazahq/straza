package manager

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// junkStatus answers the base URL of a server that answers every request
// with a status line that holds n bytes of 0x01, which net/http quotes in
// its error.
func junkStatus(t *testing.T, n int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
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
			go func() {
				defer func() { _ = c.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				_ = req.Body.Close()
				_, _ = fmt.Fprintf(c, "HTTP/1.1 %s\r\n\r\n", strings.Repeat("\x01", n))
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// rpcErrorServer answers the URL of a remote MCP server whose tool
// big_error answers a JSON-RPC error, as the command helper's does.
func rpcErrorServer(t *testing.T) string {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "rpc", Version: "1.0.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "big_error", InputSchema: map[string]any{"type": "object"}}, bigError)
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	t.Cleanup(up.Close)
	return up.URL
}

// TestCallErrorAnswerCharge pins the charge of the text of the error a call
// ended with, which Manager.Call books before the echo scan as it books a
// result, whatever kind of error it is: the message of a JSON-RPC error of
// a remote and of a command server, the status line net/http quotes from a
// remote server's malformed answer, the Content-Type the SDK quotes from a
// connect handshake, which shortErr cuts, the cause of a call that may have run, and a short
// error of Straza's own, each with its bytes, its printed length and the
// scan. A refusal answers ErrAnswerNoMemory, also for a call that was not
// sent, and a small error reaches the charge with its small size.
func TestCallErrorAnswerCharge(t *testing.T) {
	t.Parallel()
	mgr := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	ctx := context.Background()
	if _, err := mgr.Install(ctx, helperManifest(t, "cmd", nil, EnvVar{Name: "STRAZA_HELPER_BIG", Value: "1"}), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hang" {
			hangUp(w, r)
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
	})
	rest := restManifest(t, api.URL, restBearer,
		"{name: slow, access: read, description: Answers 429., request: {method: GET, path: /slow}}",
		"{name: hang, access: write, description: Hangs up., request: {method: POST, path: /hang}}")
	if _, err := mgr.Install(ctx, rest, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "cmd", StatusRunning)
	waitStatus(t, mgr, "api", StatusRunning)
	ctype := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The headers of an answer are bounded at 64 KiB.
		w.Header().Set("Content-Type", "application/"+strings.Repeat("x", 60<<10))
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(ctype.Close)
	for name, url := range map[string]string{"rpc": rpcErrorServer(t), "junk": junkStatus(t, 64<<10) + "/mcp", "ctype": ctype.URL} {
		rt := besideRuntime(name, RemoteSpec{URL: url}, nil)
		t.Cleanup(rt.Stop)
		mgr.mu.Lock()
		mgr.byName[name] = &instance{app: store.App{ID: "app-" + name, Name: name}, manifest: callerManifest(CredentialNone, "", RuntimeRemote), runtime: rt}
		mgr.mu.Unlock()
	}
	big := strings.Repeat("x", 2<<20)
	// raw answers the text of the runtime's error, which Manager.Call hands
	// on inside a shownError.
	raw := func(err error) string { return errors.Unwrap(err).Error() }
	rows := []struct {
		name   string
		app    string
		tool   string
		args   string
		secret *Secret
		refuse func(booking) bool
		text   func(err error) string // the text booked
	}{
		{"a remote server's JSON-RPC error of 2 MiB", "rpc", "big_error", `{"size":2097152}`, nil, nil, func(error) string { return big }},
		{"a command server's JSON-RPC error of 2 MiB", "cmd", "big_error", `{"size":2097152}`, nil, nil, func(error) string { return big }},
		{"a command server's JSON-RPC error of only <", "cmd", "big_error", `{"size":65536,"fill":"<"}`, nil, nil, func(error) string { return strings.Repeat("<", 65536) }},
		{"a small JSON-RPC error", "rpc", "big_error", `{"size":4}`, nil, nil, func(error) string { return "xxxx" }},
		{"a refusal of a remote server's error", "rpc", "big_error", `{"size":2097152}`, nil, refuseFull, func(error) string { return big }},
		{"a refusal of a command server's error", "cmd", "big_error", `{"size":2097152}`, nil, refuseFull, func(error) string { return big }},
		{"a status line net/http quotes", "junk", "any", `{}`, nil, nil, func(err error) string { return errors.Unwrap(err).Error() }},
		{"the cause of a call that may have run, with the scan", "api", "hang", `{}`, restSecret, nil, func(err error) string {
			var mhr *mayHaveRun
			if !errors.As(err, &mhr) {
				return ""
			}
			return mhr.cause.Error()
		}},
		{"a Content-Type of 60 KiB the SDK quotes from a connect handshake", "ctype", "any", `{}`, nil, nil, raw},
		{"a refusal of a connect handshake's error, for a call not sent", "ctype", "any", `{}`, nil, refuseFull, func(error) string { return "" }},
		{"an HTTP status of a rest server", "api", "slow", `{}`, restSecret, nil, raw},
		{"a tool the server does not have", "api", "nope", `{}`, restSecret, nil, raw},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			log := &chargeLog{refuse: row.refuse}
			res, err := mgr.Call(log.ctx(), "ses-1", "", row.app, row.tool, json.RawMessage(row.args), row.secret, nil)
			if res != nil || err == nil {
				t.Fatalf("Call = %v, %v, want an error", res, err)
			}
			if row.refuse != nil != errors.Is(err, ErrAnswerNoMemory) {
				t.Fatalf("Call = %v, want ErrAnswerNoMemory exactly when the charge refuses", err)
			}
			var full []booking
			for _, b := range log.all() {
				if b.printed != b.answer {
					full = append(full, b)
				}
			}
			text := row.text(err)
			if text == "" {
				// A refused error hands no text back, so the row checks
				// that its text was booked at its size, which shortErr cut.
				if len(full) != 1 || full[0].answer < connectErrorMax {
					t.Errorf("the full price = %+v, want once the text of the cut error", full)
				}
				return
			}
			want := booking{int64(len(text)), printedLen(text), 0, row.secret != nil}
			if len(full) != 1 || full[0] != want {
				t.Errorf("the full price = %+v, want once %+v", full, want)
			}
		})
	}
}
