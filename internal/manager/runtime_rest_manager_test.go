package manager

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// restManifest answers the parsed manifest of the rest server api at base
// with the tools ts, flow mappings, and the credential block cred, or none
// when cred is empty.
func restManifest(t *testing.T, base, cred string, ts ...string) Manifest {
	t.Helper()
	extra := ""
	if cred != "" {
		extra = "  credential: " + cred + "\n"
	}
	mf, err := Parse([]byte(restDoc("api", "{baseUrl: '"+base+"', tools: ["+strings.Join(ts, ", ")+"]}", extra)))
	if err != nil {
		t.Fatalf("the rest manifest is invalid: %v", err)
	}
	return mf
}

// restBearer is the static credential of a rest server, injected as
// Authorization: Bearer.
const restBearer = `{kind: static, inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}}`

// TestRestCallWithholdsCredentialEcho pins the echo check on a rest server
// through Manager.Call: the credential in the answer's body, in a
// passed-back header and in the body of an error status each withhold the
// reply, and a clean answer passes with its status.
func TestRestCallWithholdsCredentialEcho(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/body":
			_, _ = io.WriteString(w, "you sent "+auth)
		case "/header":
			w.Header().Set("X-Echo", auth)
			_, _ = io.WriteString(w, "ok")
		case "/error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "refused "+auth)
		default:
			_, _ = io.WriteString(w, "fine")
		}
	})
	mf := restManifest(t, api.URL, restBearer,
		"{name: body_echo, access: read, description: Echoes., request: {method: GET, path: /body}}",
		"{name: header_echo, access: read, description: Echoes., request: {method: GET, path: /header}, responseHeaders: [X-Echo]}",
		"{name: error_echo, access: read, description: Echoes., request: {method: GET, path: /error}}",
		"{name: clean, access: read, description: Answers., request: {method: GET, path: /clean}}")
	mgr := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	if _, err := mgr.Install(ctx, mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "api", StatusRunning)
	for _, tool := range []string{"body_echo", "header_echo", "error_echo"} {
		res, err := mgr.Call(ctx, "ses-1", "", "api", tool, nil, restSecret, nil)
		if res != nil || !errors.Is(err, ErrCredentialEcho) {
			t.Errorf("%s = %v, %v, want no result and ErrCredentialEcho", tool, restTexts(res), err)
		}
	}
	res, err := mgr.Call(ctx, "ses-1", "", "api", "clean", nil, restSecret, nil)
	if err != nil || strings.Join(restTexts(res), "") != "fine" || AnswerStatus(res, err) != http.StatusOK {
		t.Errorf("a clean answer = %v, %v, want fine with the status 200", restTexts(res), err)
	}
}

// TestRestServerWithoutItsSecretRuns pins that a rest server whose static
// credential has no secret starts and runs, and that Manager.Call refuses
// each call with the sentence it has for a missing credential, before a
// request leaves.
func TestRestServerWithoutItsSecretRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := newRestAPI(t, answerWith(200, "fine"))
	mgr := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	if _, err := mgr.Install(ctx, restManifest(t, api.URL, restBearer, restOKTool), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "api", StatusRunning)
	const want = "app api requires a credential and none is stored for the server. " +
		"An administrator sets one with strazactl apps secret set api, which asks for the value at a hidden prompt"
	if res, err := mgr.Call(ctx, "ses-1", "", "api", "items_get", []byte(`{"id":"1"}`), nil, nil); err == nil || err.Error() != want || res != nil {
		t.Errorf("a call with no secret = %v, %v\nwant %q", restTexts(res), err, want)
	}
	if n := api.hits.Load(); n != 0 {
		t.Errorf("the API got %d requests, want 0", n)
	}
}

// TestRestPublishChangesAPath pins a publish that changes only a tool's
// path, as the server's apply reaches the manager: the server starts again
// on the new document, the next call goes to the new path, and no drift is
// flagged, because the tool the server announces did not change.
func TestRestPublishChangesAPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "at "+r.URL.Path)
	})
	st := testStore(t)
	sink := &eventSink{}
	mgr := New(Options{Store: st, Emit: sink.emit, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	tool := func(path string) string {
		return "{name: items_get, access: read, description: Gets items., request: {method: GET, path: " + path + "}}"
	}
	row, err := mgr.Install(ctx, restManifest(t, api.URL, "", tool("/v1/items")), store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "api", StatusRunning)
	call := func(step, want string) {
		t.Helper()
		res, err := mgr.Call(ctx, "ses-1", "", "api", "items_get", nil, nil, nil)
		if err != nil || strings.Join(restTexts(res), "") != want {
			t.Errorf("%s: the call = %v, %v, want %q", step, restTexts(res), err, want)
		}
	}
	call("before the publish", "at /v1/items")
	before := instanceOf(mgr, "api")

	if row.Manifest, err = restManifest(t, api.URL, "", tool("/v2/items")).JSON(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Apps().Update(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := converge(ctx, mgr); err != nil {
		t.Fatal(err)
	}
	if instanceOf(mgr, "api") == before {
		t.Fatal("the publish did not start the server again")
	}
	call("after the publish", "at /v2/items")
	mgr.HealthCheck(ctx)
	if v, ok := mgr.View("api"); !ok || v.Status != StatusRunning || v.Detail != "" {
		t.Errorf("the server is %v %q, %q, want running with no reason", ok, v.Status, v.Detail)
	}
	if n := sink.count("straza.apps.drift"); n != 0 {
		t.Errorf("straza.apps.drift emitted %d times, want 0", n)
	}
}

// TestRestAnswerOverTheLimitLogsOnce pins the Warn line of an answer over a
// tool's limit: one line with the server, the tool, the session and the
// limit.
func TestRestAnswerOverTheLimitLogsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := newRestAPI(t, answerWith(200, strings.Repeat("a", 2048)))
	logs := &lockedBuffer{}
	mgr := New(Options{Store: testStore(t), HealthInterval: time.Hour, AllowLoopbackUpstreams: true, Log: slog.New(slog.NewTextHandler(logs, nil))})
	t.Cleanup(mgr.stopAll)
	mf := restManifest(t, api.URL, "", "{name: items_get, access: read, description: Gets items., request: {method: GET, path: /items}, maxResponseBytes: 1024}")
	if _, err := mgr.Install(ctx, mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "api", StatusRunning)
	_, err := mgr.Call(ctx, "ses-big", "", "api", "items_get", nil, nil, nil)
	if tooLarge := (*AnswerTooLargeError)(nil); !errors.As(err, &tooLarge) || tooLarge.Limit != 1024 {
		t.Fatalf("Call err = %v, want an AnswerTooLargeError with the limit 1024", err)
	}
	var lines []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "the API sent an answer larger than 1 KiB") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the log holds %d lines of the answer over the limit, want 1:\n%s", len(lines), logs.String())
	}
	for _, part := range []string{"level=WARN", "app=api", "tool=items_get", "session=ses-big", "limit=1024"} {
		if !strings.Contains(lines[0], part) {
			t.Errorf("the line lacks %s: %s", part, lines[0])
		}
	}
}

// statusRuntime is a Runtime whose every call answers result.
type statusRuntime struct {
	listingRuntime
	result *mcp.CallToolResult
}

func (r *statusRuntime) Call(context.Context, CallInput) (*mcp.CallToolResult, error) {
	return r.result, nil
}

// TestCallDropsTheStatusKeyOfOtherRuntimes pins that only a rest server
// speaks under ai.straza/http-status: Manager.Call drops the key from the
// result of a remote MCP server, keeps every other key, and leaves the
// runtime's own result as it was.
func TestCallDropsTheStatusKeyOfOtherRuntimes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := mcp.NewServer(&mcp.Implementation{Name: "status-upstream", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "status", Description: "status"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Meta: mcp.Meta{"ai.straza/http-status": 200, "kept": "yes"}, Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(up.Close)
	mgr := New(Options{Store: testStore(t), HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	if _, err := mgr.Install(ctx, remoteManifest(t, "far", up.URL), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "far", StatusRunning)
	res, err := mgr.Call(ctx, "ses-1", "", "far", "status", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := res.Meta["ai.straza/http-status"]; has || res.Meta["kept"] != "yes" || AnswerStatus(res, err) != 0 {
		t.Errorf("_meta of a remote server's result = %v, want kept and no status", res.Meta)
	}

	shared := &mcp.CallToolResult{Meta: mcp.Meta{"ai.straza/http-status": 200}, Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}
	mgr.register(&instance{app: store.App{ID: "app-9", Name: "fake"}, manifest: callerManifest(CredentialNone, "", RuntimeCommand),
		runtime: &statusRuntime{result: shared}, ring: NewRing(16)})
	res, err = mgr.Call(ctx, "ses-1", "", "fake", "status", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := res.Meta["ai.straza/http-status"]; has || textOf(res) != "ok" {
		t.Errorf("the result of a command server = %v, %q, want the text and no status", res.Meta, textOf(res))
	}
	if shared.Meta["ai.straza/http-status"] != 200 {
		t.Errorf("the runtime's own result lost its key: %v", shared.Meta)
	}
}

// TestUnrunnableRowsStayDegraded pins the stored rows no runtime is built
// for: a server of each runtime kind whose stored document holds no block
// of its kind, and a server of a runtime kind this version does not know. A
// start, a publish on another replica and an enable each register the
// server degraded with its reason, and a secret update and a health pass on
// them do not panic. Each of those starts writes one Warn line for a server
// whose document holds no block of its kind, with the server and its
// reason, and none for the other rows. Stored rest servers with the
// credential kinds token, oauth and service_token run after each of them.
func TestUnrunnableRowsStayDegraded(t *testing.T) {
	// The oci row reaches its runtime only where docker is on the path, and
	// a start with an oci row kills the containers docker runs under the
	// straza label, so this test binary stands in for docker. That swap is
	// why the test does not run in parallel.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	old := DefaultDockerBin
	DefaultDockerBin = exe
	t.Cleanup(func() { DefaultDockerBin = old })
	t.Setenv("DOCKER_FAKE_LOG", filepath.Join(t.TempDir(), "docker.log"))
	ctx := context.Background()
	st := testStore(t)
	storedRest := func(name, cred string) string {
		t.Helper()
		mf, err := Parse([]byte(restDoc(name, "{baseUrl: https://api.example.com, tools: ["+restOKTool+"]}", "  credential: "+cred+"\n")))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := mf.JSON()
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	runs := []string{"pasted", "signin", "served"}
	var runningApps []store.App
	for i, cred := range []string{
		"{kind: token, inject: {as: header, name: Authorization}}",
		"{kind: oauth, oauth: {provider: slack}, inject: {as: header, name: Authorization}}",
		"{kind: service_token, serviceToken: " + restToken + "}",
	} {
		app, err := st.Apps().Create(ctx, store.App{Name: runs[i], Version: "1.0.0", RuntimeKind: RuntimeRest, Status: StatusRunning, Manifest: storedRest(runs[i], cred)})
		if err != nil {
			t.Fatal(err)
		}
		runningApps = append(runningApps, app)
	}
	// The store's column takes the four kinds it knows, so the row of the
	// unknown kind names one there, and its manifest names the other.
	rows := []struct {
		name, kind, manifest, detail string
		warns                        int // the Warn lines of one start
	}{
		{"bare", RuntimeRest, `{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"bare"},"server":{"name":"example/bare","version":"1.0.0"},"straza":{"runtime":{"kind":"rest"}}}`,
			"the document of bare cannot be run, because it holds no rest block. Publish the server's document again", 1},
		{"far", RuntimeRemote, `{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"far"},"server":{"name":"example/far","version":"1.0.0"},"straza":{"runtime":{"kind":"remote"}}}`,
			"the document of far cannot be run, because it holds no remote block. Publish the server's document again", 1},
		{"tool", RuntimeCommand, `{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"tool"},"server":{"name":"example/tool","version":"1.0.0"},"straza":{"runtime":{"kind":"command"}}}`,
			"the document of tool cannot be run, because it holds no command block. Publish the server's document again", 1},
		{"boxed", RuntimeOCI, `{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"boxed"},"server":{"name":"example/boxed","version":"1.0.0"},"straza":{"runtime":{"kind":"oci"}}}`,
			"the document of boxed cannot be run, because it holds no oci block. Publish the server's document again", 1},
		{"future", RuntimeRest, `{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"future"},"server":{"name":"example/future","version":"1.0.0"},"straza":{"runtime":{"kind":"soap"}}}`,
			"future has the runtime kind soap, which this version of Straza does not know. Upgrade Straza to the version that stored the server, or remove the server with strazactl apps remove future", 0},
	}
	var stored []store.App
	for _, row := range rows {
		app, err := st.Apps().Create(ctx, store.App{Name: row.name, Version: "1.0.0", RuntimeKind: row.kind, Status: StatusRunning, Manifest: row.manifest})
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, app)
	}
	stored = append(stored, runningApps...)
	replica := func() (*Manager, *lockedBuffer) {
		logs := &lockedBuffer{}
		m := New(Options{Store: st, Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, Log: slog.New(slog.NewTextHandler(logs, nil))})
		t.Cleanup(m.stopAll)
		return m, logs
	}
	check := func(m *Manager, step string) {
		t.Helper()
		for _, row := range rows {
			if v, ok := m.View(row.name); !ok || v.Status != StatusDegraded || v.Detail != row.detail {
				t.Errorf("%s: %s is %v %q, %q, want degraded with %q", step, row.name, ok, v.Status, v.Detail, row.detail)
			}
			if got, err := st.Apps().GetByName(ctx, row.name); err != nil || got.Status != StatusDegraded {
				t.Errorf("%s: the row of %s holds %q, %v, want degraded", step, row.name, got.Status, err)
			}
		}
		for _, name := range runs {
			if v, ok := m.View(name); !ok || v.Status != StatusRunning {
				t.Errorf("%s: %s is %v %q, %q, want running", step, name, ok, v.Status, v.Detail)
			}
		}
	}
	logged := func(logs *lockedBuffer, step string) {
		t.Helper()
		lines := strings.Split(logs.String(), "\n")
		for _, row := range rows {
			n := 0
			for _, line := range lines {
				if fields := strings.Fields(line); slices.Contains(fields, "level=WARN") && slices.Contains(fields, "app="+row.name) {
					n++
					if !strings.Contains(line, strconv.Quote(row.detail)) {
						t.Errorf("%s: the Warn line of %s is %q, want its reason %q", step, row.name, line, row.detail)
					}
				}
			}
			if n != row.warns {
				t.Errorf("%s: %d Warn lines for %s, want %d:\n%s", step, n, row.name, row.warns, logs.String())
			}
		}
	}

	booted, bootLogs := replica()
	if err := booted.Load(ctx); err != nil {
		t.Fatal(err)
	}
	check(booted, "start")
	logged(bootLogs, "start")

	converged, convergeLogs := replica()
	announce := map[string]bool{}
	for _, name := range runs {
		announce[name] = true
	}
	for _, row := range rows {
		announce[row.name] = true
	}
	if errs := converged.StartMissing(ctx, stored, announce); len(errs) != 0 {
		t.Errorf("a publish on another replica answered %v, want no error", errs)
	}
	check(converged, "a publish on another replica")
	logged(convergeLogs, "a publish on another replica")

	enabled, enableLogs := replica()
	for _, row := range rows {
		if v, err := enabled.Enable(ctx, row.name); err != nil || v.Status != StatusDegraded || v.Detail != row.detail {
			t.Errorf("enable %s = %q, %q, %v, want degraded with its reason", row.name, v.Status, v.Detail, err)
		}
	}
	for _, name := range runs {
		if _, err := enabled.Enable(ctx, name); err != nil {
			t.Errorf("enable %s: %v", name, err)
		}
	}
	check(enabled, "enable")
	logged(enableLogs, "enable")

	for _, app := range stored {
		booted.SecretUpdated(ctx, app.ID)
	}
	booted.HealthCheck(ctx)
	check(booted, "a secret update and a health pass")
}
