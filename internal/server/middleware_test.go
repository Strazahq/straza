package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/server/metrics"
	"github.com/strazahq/straza/internal/store"
)

// liteApp builds an App with only the fields the correlation primitives read
// (log, metrics): no listener, no store. Unit tests for the edge middleware
// and the fail writers run against it through an httptest recorder.
func liteApp(t *testing.T) (*App, *syncBuffer) {
	t.Helper()
	log, buf := captureLogger()
	return &App{log: log, metrics: metrics.New(func() float64 { return 0 }, func() float64 { return 0 })}, buf
}

// edgeChain wires a handler the way routes() does (requestID outermost, then
// accessLog, then recoverPanics) under a real ServeMux pattern so r.Pattern
// is populated.
func edgeChain(a *App, pattern string, h http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(pattern, h)
	return a.requestID(a.accessLog(a.recoverPanics(mux)))
}

// TestRequestIDMiddleware pins the X-Request-Id contract: a sane supplied id
// (at most 64 printable ASCII bytes) is accepted and echoed so an ingress id
// correlates end to end; anything else is replaced by a minted UUIDv7; the
// handler sees the same id the response carries.
func TestRequestIDMiddleware(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		supplied string
		echoed   bool
	}{
		{"sane supplied id is echoed", "edge-7f3a-9", true},
		{"64 bytes is the bound and is accepted", strings.Repeat("z", 64), true},
		{"absent id is minted", "", false},
		{"65 bytes is too long and is minted", strings.Repeat("a", 65), false},
		{"space is not printable and is minted", "two words", false},
		{"control character is minted", "tab\there", false},
		{"non-ascii is minted", "idé", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := liteApp(t)
			var seen string
			h := edgeChain(a, "GET /t/{x}", func(w http.ResponseWriter, r *http.Request) {
				seen = reqID(r.Context())
				w.WriteHeader(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodGet, "/t/1", nil)
			if tc.supplied != "" {
				req.Header.Set("X-Request-Id", tc.supplied)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			got := rec.Header().Get("X-Request-Id")
			if got == "" {
				t.Fatal("no X-Request-Id on the response")
			}
			if seen != got {
				t.Fatalf("handler saw %q, response carries %q", seen, got)
			}
			if tc.echoed {
				if got != tc.supplied {
					t.Fatalf("sane id %q was replaced by %q", tc.supplied, got)
				}
				return
			}
			if tc.supplied != "" && got == tc.supplied {
				t.Fatalf("unsafe id %q was echoed verbatim", got)
			}
			u, err := uuid.Parse(got)
			if err != nil || u.Version() != 7 || len(got) != 36 {
				t.Fatalf("minted id %q is not a UUIDv7 (err %v)", got, err)
			}
		})
	}
}

// TestRecoverPanicsAnswers500WithCorrelation pins the structured panic answer:
// 500, a generic body that names the correlation id and nothing of the
// panic, exactly one Error record carrying the same id, the route and a
// stack; http.ErrAbortHandler stays a panic (Go's own abort contract).
func TestRecoverPanicsAnswers500WithCorrelation(t *testing.T) {
	t.Parallel()
	t.Run("panic becomes a correlated 500", func(t *testing.T) {
		a, buf := liteApp(t)
		h := edgeChain(a, "GET /t/{x}", func(http.ResponseWriter, *http.Request) {
			panic("kaboom: secret detail")
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/t/9", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		id := rec.Header().Get("X-Request-Id")
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("body is not JSON: %v (%s)", err, rec.Body.String())
		}
		if body["correlation_id"] != id || id == "" {
			t.Fatalf("body correlation_id = %q, header = %q", body["correlation_id"], id)
		}
		if want := "Straza: internal error (ref " + id + ")"; body["error"] != want {
			t.Fatalf("body error = %q, want %q", body["error"], want)
		}
		if strings.Contains(rec.Body.String(), "secret detail") {
			t.Fatalf("panic text leaked into the body: %s", rec.Body.String())
		}
		rec1 := assertOneErrorWithCorrelation(t, buf, http.StatusInternalServerError, id)
		for _, key := range []string{`route="GET /t/{x}"`, "stack=", "method=GET"} {
			if !strings.Contains(rec1, key) {
				t.Fatalf("Error record lacks %s: %s", key, rec1)
			}
		}
		if got := httpErrorCounter(t, a, "GET /t/{x}", "500"); got != 1 {
			t.Fatalf("straza_http_errors_total{route,500} = %v, want 1", got)
		}
	})
	t.Run("ErrAbortHandler is re-panicked, not converted", func(t *testing.T) {
		a, buf := liteApp(t)
		h := edgeChain(a, "GET /t/{x}", func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		})
		rec := httptest.NewRecorder()
		func() {
			defer func() {
				rec := recover()
				if err, ok := rec.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
					t.Fatalf("recovered %v, want http.ErrAbortHandler to propagate", rec)
				}
			}()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/t/9", nil))
		}()
		if rec.Code == http.StatusInternalServerError {
			t.Fatalf("ErrAbortHandler was answered with a 500 body: %s", rec.Body.String())
		}
		if n := len(errorRecords(buf)); n != 0 {
			t.Fatalf("ErrAbortHandler logged %d Error records, want 0", n)
		}
	})
}

// TestFailWritersLogOnceAndCarryCorrelation pins the three 5xx writers:
// a.fail (plain envelope), a.failCode (approver
// coded envelope) and a.rpcFail (JSON-RPC error body, unchanged shape). Each
// writes the id into the body (rpcFail: unchanged body), logs exactly one
// Error record with correlation_id/status/route/method/cause, rpcFail one
// record at the level of its case (rpcFailRows), and counts one
// straza_http_errors_total.
func TestFailWritersLogOnceAndCarryCorrelation(t *testing.T) {
	t.Parallel()
	cause := errors.New("pg: connection refused")
	t.Run("fail", func(t *testing.T) {
		a, buf := liteApp(t)
		h := edgeChain(a, "POST /v1/thing/{id}", func(w http.ResponseWriter, r *http.Request) {
			a.fail(w, r, http.StatusServiceUnavailable, "Straza is temporarily unavailable. Try again in a moment", cause)
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/thing/7", nil))
		id := rec.Header().Get("X-Request-Id")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["error"] != "Straza is temporarily unavailable. Try again in a moment" || body["correlation_id"] != id || id == "" {
			t.Fatalf("body = %v, header id = %q", body, id)
		}
		if _, hasCode := body["code"]; hasCode {
			t.Fatalf("plain envelope grew a code: %v", body)
		}
		rec1 := assertOneErrorWithCorrelation(t, buf, http.StatusServiceUnavailable, id)
		for _, key := range []string{`route="POST /v1/thing/{id}"`, "method=POST", `cause="pg: connection refused"`} {
			if !strings.Contains(rec1, key) {
				t.Fatalf("Error record lacks %s: %s", key, rec1)
			}
		}
		if got := httpErrorCounter(t, a, "POST /v1/thing/{id}", "503"); got != 1 {
			t.Fatalf("counter = %v, want 1", got)
		}
	})
	t.Run("failCode", func(t *testing.T) {
		a, buf := liteApp(t)
		h := edgeChain(a, "GET /v1/approver/pending", func(w http.ResponseWriter, r *http.Request) {
			a.failCode(w, r, http.StatusServiceUnavailable, codeServiceUnavailable, loginOutageBody, cause)
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/approver/pending", nil))
		id := rec.Header().Get("X-Request-Id")
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusServiceUnavailable || body["error"] != loginOutageBody || body["code"] != codeServiceUnavailable || body["correlation_id"] != id {
			t.Fatalf("status %d body %v header id %q", rec.Code, body, id)
		}
		assertOneErrorWithCorrelation(t, buf, http.StatusServiceUnavailable, id)
	})
	t.Run("rpcFail keeps the JSON-RPC body and logs once", func(t *testing.T) {
		rpcFailRows(t, cause)
	})
	t.Run("nil cause logs without a cause key", func(t *testing.T) {
		a, buf := liteApp(t)
		h := edgeChain(a, "GET /x", func(w http.ResponseWriter, r *http.Request) {
			a.fail(w, r, http.StatusInternalServerError, "internal", nil)
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		rec1 := assertOneErrorWithCorrelation(t, buf, http.StatusInternalServerError, rec.Header().Get("X-Request-Id"))
		if strings.Contains(rec1, "cause=") {
			t.Fatalf("nil cause rendered: %s", rec1)
		}
	})
}

// unopenableSecrets is a credential broker that holds an own row for alice
// and can open none.
type unopenableSecrets struct{}

func (unopenableSecrets) AppSecret(string) *manager.Secret                         { return nil }
func (unopenableSecrets) ForRole(string, string, string) (*manager.Secret, string) { return nil, "" }
func (unopenableSecrets) ForUser(_, userID string) manager.UserCredential {
	return manager.UserCredential{Present: userID == "alice"}
}

// serverFaultRefusals answers the two credential refusals that a failure of
// strazad causes, as Manager.Credential gives them: alice's own token row,
// which the server cannot open, and an agent's call on a client credentials
// server of a manager whose lane did not start.
func serverFaultRefusals(t *testing.T) (unopenable, noLane error) {
	t.Helper()
	ctx := context.Background()
	up := startGatewayUpstream(t)
	mgr := manager.New(manager.Options{Store: bootStore(t), Secrets: unopenableSecrets{}, HealthInterval: time.Hour,
		OAuthProviders: []string{"keycloak"}, ClientCredentialsProviders: []string{"keycloak"}, AllowLoopbackUpstreams: true})
	for name, credential := range map[string]string{
		"tokapp": "{kind: token, inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}}",
		"ccapp":  "{kind: oauth, agents: client_credentials, oauth: {provider: keycloak}, inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}}",
	} {
		mf, err := managerParse(t, fmt.Sprintf("apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: %s}\nserver: {name: straza.test/%s, version: \"1.0.0\"}\n"+
			"straza:\n  runtime:\n    kind: remote\n    remote: {url: %q}\n  credential: %s\n", name, name, up.URL, credential))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Install(ctx, mf, store.AppSourceAPI); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = mgr.Remove(context.Background(), name) })
	}
	_, unopenable = mgr.Credential(ctx, "tokapp", manager.Caller{UserID: "alice", User: "alice"})
	_, noLane = mgr.Credential(ctx, "ccapp", manager.Caller{UserID: "joe", User: "joe", Agent: true})
	if !manager.ServerFault(unopenable) || !manager.ServerFault(noLane) {
		t.Fatalf("refusals %v and %v, want two server faults", unopenable, noLane)
	}
	return unopenable, noLane
}

// rpcFailRows pins rpcFail for each way a call on /mcp ends without a
// result: the JSON-RPC body is unchanged and carries no correlation id, one
// record lands with the correlation id, the status, rpc_code and the cause,
// at Warn when the server, the network to it or the agent ended the call and
// at Error when Straza may be at fault, and straza_http_errors_total counts
// the call once. A call that failed takes its sentence and level from
// callFailedMsg and a refused credential its level from
// credentialRefusedLevel, as callTool does, and a full audit queue the level
// its callers pass.
func rpcFailRows(t *testing.T, cause error) {
	t.Helper()
	alive := context.Background()
	expired, cancelExpired := context.WithDeadline(alive, time.Now().Add(-time.Second))
	t.Cleanup(cancelExpired)
	left, cancelLeft := context.WithCancel(alive)
	cancelLeft()
	fix := credentialFix("pg", "", policy.Subject{})
	type failRow struct {
		name  string
		code  int
		msg   string
		err   error
		level slog.Level
		want  string // the level of the one record, as the text handler writes it
	}
	call := func(name string, ctx context.Context, err error, want string) failRow {
		msg, level := callFailedMsg(ctx, "pg", "list_rows", false, 30*time.Second, fix, err, false)
		return failRow{name, -32000, msg, err, level, want}
	}
	refusal := func(status int) error { return &manager.RefusedError{Server: "pg", Status: status} }
	untrusted := &url.Error{Op: "Post", URL: "https://api.example.com", Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}
	refused := func(name string, err error, want string) failRow {
		return failRow{name, -32000, fmt.Sprintf(credentialRefusedMsg, "pg", sentenceOf(err)), err, credentialRefusedLevel(err), want}
	}
	missing := errors.New("MCP server pg needs your own token and none is stored for you. Run straza connect pg, or paste one on your credentials page")
	unopenable, noLane := serverFaultRefusals(t)
	rows := []failRow{
		call("the server answered 429", alive, refusal(http.StatusTooManyRequests), "WARN"),
		call("the server refused the credential", alive, refusal(http.StatusUnauthorized), "WARN"),
		call("the server answered another 4xx", alive, refusal(http.StatusBadRequest), "WARN"),
		call("the call ran out of time", expired, context.DeadlineExceeded, "WARN"),
		call("the agent's request ended", left, context.Canceled, "WARN"),
		call("an answer passed the tool's limit", alive, &manager.AnswerTooLargeError{Limit: 1 << 20}, "WARN"),
		call("an answer passed 16 MiB", alive, &manager.AnswerTooLargeError{}, "WARN"),
		call("an answer was dropped for memory", alive, manager.ErrAnswerNoMemory, "WARN"),
		call("the server ended its session while the call ran", alive,
			fmt.Errorf("the MCP server pg ended its session while the call ran, so %w", manager.ErrMayHaveRun), "WARN"),
		call("the session runs as many calls as it may", alive, &manager.BusyError{Server: "pg"}, "WARN"),
		call("the server's certificate is not trusted", alive, untrusted, "ERROR"),
		call("the connection to the server was refused", alive, sessionStartErr(dialErr(&os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED})), "WARN"),
		call("the server's name does not resolve", alive, sessionStartErr(dialErr(&net.DNSError{Err: "no such host", Name: "api.example.com", IsNotFound: true})), "WARN"),
		call("the server ended the connection as the session started", alive, sessionStartErr(postErr(io.EOF)), "WARN"),
		call("an error of no known kind, whose text names a refused connection", alive, cause, "ERROR"),
		call("a fault of this strazad", alive, unopenable, "ERROR"),
		refused("a key is missing", missing, "WARN"),
		refused("an own token this server cannot open", unopenable, "ERROR"),
		refused("an agent's call while the client credentials lane did not start", noLane, "ERROR"),
		{"the audit queue stayed full", -32603, auditQueueFullMsg, cause, slog.LevelError, "ERROR"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			a, buf := liteApp(t)
			h := edgeChain(a, "POST /mcp", func(w http.ResponseWriter, r *http.Request) {
				a.rpcFail(w, r, json.RawMessage(`7`), row.code, row.msg, row.err, row.level)
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))
			id := rec.Header().Get("X-Request-Id")
			if rec.Code != http.StatusOK || id == "" {
				t.Fatalf("status = %d, id %q, want 200 (JSON-RPC errors ride HTTP 200) and a correlation id", rec.Code, id)
			}
			var body struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Error   rpcError        `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.JSONRPC != "2.0" || string(body.ID) != "7" || body.Error.Code != row.code || body.Error.Message != row.msg {
				t.Fatalf("rpc body changed: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "correlation_id") {
				t.Fatalf("rpc body grew a field: %s", rec.Body.String())
			}
			var records []string
			for _, line := range strings.Split(buf.String(), "\n") {
				if strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") {
					records = append(records, line)
				}
			}
			code := "rpc_code=" + strconv.Itoa(row.code)
			if len(records) != 1 || !strings.Contains(records[0], "level="+row.want) || !strings.Contains(records[0], "correlation_id="+id) ||
				!strings.Contains(records[0], "status=200") || !strings.Contains(records[0], code) || !strings.Contains(records[0], "cause=") {
				t.Fatalf("records = %q, want one %s record with correlation_id=%s, status=200, %s and the cause", records, row.want, id, code)
			}
			if got := httpErrorCounter(t, a, "POST /mcp", "rpc"+strconv.Itoa(row.code)); got != 1 {
				t.Fatalf("counter = %v, want 1", got)
			}
		})
	}
}
