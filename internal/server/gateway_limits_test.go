package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// slowUpstream serves an MCP server whose only tool blocks until the request
// context is cancelled (or a generous ceiling elapses).
func slowUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "hang", Description: "block until cancelled"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(30 * time.Second):
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil, nil
			}
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	up := httptest.NewServer(handler)
	t.Cleanup(up.Close)
	return up
}

// deploySlowApp installs a remote app over the slow upstream, binds its tools
// to dev, activates an allow policy, and waits for running.
func deploySlowApp(t *testing.T, app *App, name, url string, timeoutSeconds int) {
	t.Helper()
	ctx := context.Background()
	limits := ""
	if timeoutSeconds > 0 {
		limits = fmt.Sprintf("\n  limits: {timeoutSeconds: %d}", timeoutSeconds)
	}
	mf, err := managerParse(t, fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: %s}
server: {name: straza.test/%s, version: "1.0.0"}
straza:
  runtime:
    kind: remote
    remote: {url: %q}%s
`, name, name, url, limits))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := app.store.Roles().GetByName(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.ToolBindings().Create(ctx, store.ToolBinding{
		RoleID: dev.ID, AppID: row.ID, ToolMatcher: `["*"]`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.refreshBindings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.Policies().Create(ctx, store.PolicySet{
		Name: name + "-allow", Status: "active", YAMLSource: fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: %s-allow}
spec:
  match: {roles: [dev]}
  rules:
    - id: %s-allow-all
      tools: [mcp.call]
      apps: [%s]
      toolNames: {allow: ["*"]}
      effect: allow
`, name, name, name),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.snapshots.Recompile(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if v, ok := app.manager.View(name); ok && v.Status == "running" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s not running", name)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// callHang invokes the hanging tool, whose app's time is 1 s, and asserts
// the gateway cut it off well before `within` elapsed with the answer of a
// call that may have run.
func callHang(t *testing.T, base, tok, appName string, within time.Duration) {
	t.Helper()
	start := time.Now()
	code, body, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": appName + "__hang"})
	elapsed := time.Since(start)
	if code != http.StatusOK {
		t.Fatalf("tools/call = %d %s", code, raw)
	}
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("hanging call did not fail: %s", raw)
	}
	want := "Straza: the MCP server " + appName + " did not answer the call within 1s, so the call may have taken effect, and Straza does not send it again. " +
		"Check whether it took effect before you try it once more."
	if msg, _ := errObj["message"].(string); msg != want {
		t.Fatalf("error = %q, want %q, since a call that ran out of time may have run", msg, want)
	}
	if elapsed > within {
		t.Errorf("timeout fired after %s, want < %s (wrong ceiling applied)", elapsed, within)
	}
}

// TestUpstreamTimeoutPerApp: straza.limits.timeoutSeconds (spec/app-manifest
// §4, revision 2) caps a single tools/call for that app; the 1 s manifest
// ceiling must fire long before the 30 s server-wide default would.
func TestUpstreamTimeoutPerApp(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	deploySlowApp(t, app, "slowapp", slowUpstream(t).URL, 1)
	tok := sessionToken(t, base, "kim")
	callHang(t, base, tok, "slowapp", 10*time.Second)
}

// TestUpstreamTimeoutOfAReadTool pins the answer to a call of a tool marked
// as one that only reads and that ran out of time: a rest server's tool
// whose document says access: read may be called once more, and a remote
// server's tool that sets readOnlyHint itself gets the answer of a call
// that may have run.
func TestUpstreamTimeoutOfAReadTool(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name   string
		deploy func(t *testing.T, app *App)
		want   string
	}{
		{"a rest server's read tool", func(t *testing.T, app *App) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/peek" {
					<-r.Context().Done()
				}
			}))
			t.Cleanup(api.Close)
			mf, err := managerParse(t, fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: readapp}
server: {name: straza.test/readapp, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: %q
      tools:
        - {name: peek, access: read, description: Read slowly., request: {method: GET, path: /peek}}
  limits: {timeoutSeconds: 1}
`, api.URL))
			if err != nil {
				t.Fatal(err)
			}
			row, err := app.manager.Install(context.Background(), mf, store.AppSourceAPI)
			if err != nil {
				t.Fatal(err)
			}
			catReach(t, app, "dev", row, `["*"]`)
			catActivate(t, app, "readapp-allow", "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: {name: readapp-allow}\n"+
				"spec:\n  match: {roles: [dev]}\n  rules:\n    - id: readapp-allow-all\n      tools: [mcp.call]\n      apps: [readapp]\n      effect: allow\n")
			catWaitRunning(t, app, "readapp")
		}, "Straza: the MCP server readapp did not answer within 1s. The tool peek only reads, so you can call it once more."},
		{"a remote server's tool marked read only", func(t *testing.T, app *App) {
			ended := make(chan struct{})
			srv := mcp.NewServer(&mcp.Implementation{Name: "slow-read", Version: "1.0.0"}, nil)
			mcp.AddTool(srv, &mcp.Tool{Name: "peek", Description: "read until cancelled", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
				func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
					select {
					case <-ctx.Done():
					case <-ended: // the cancel notice is sent once and can be lost
					}
					return nil, nil, ctx.Err()
				})
			up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
			t.Cleanup(up.Close)
			t.Cleanup(func() { close(ended) })
			deploySlowApp(t, app, "readapp", up.URL, 1)
		}, "Straza: the MCP server readapp did not answer the call within 1s, so the call may have taken effect, and Straza does not send it again. " +
			"Check whether it took effect before you try it once more."},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t)
			seedGatewayUser(t, app, "kim", "dev")
			row.deploy(t, app)
			_, body, raw := mcpCall(t, base, sessionToken(t, base, "kim"), "tools/call", map[string]any{"name": "readapp__peek"})
			errObj, _ := body["error"].(map[string]any)
			if msg, _ := errObj["message"].(string); msg != row.want {
				t.Fatalf("answer = %s, want the error %q", raw, row.want)
			}
		})
	}
}

// TestUpstreamTimeoutGlobalFallback: with no per-app limit, the server-wide
// apps.upstreamTimeout bounds the call.
func TestUpstreamTimeoutGlobalFallback(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) { c.Apps.UpstreamTimeout = time.Second })
	seedGatewayUser(t, app, "kim", "dev")
	deploySlowApp(t, app, "globalapp", slowUpstream(t).URL, 0)
	tok := sessionToken(t, base, "kim")
	callHang(t, base, tok, "globalapp", 10*time.Second)
}
