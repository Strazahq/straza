package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/jsonlimit"
	"github.com/strazahq/straza/internal/store"
)

// TestMemoryBudgetUpstreamWait pins that a gateway call does not keep its
// charge of decoding and deciding while its MCP server answers. Under one
// set with Rego, a call of about 4 MB with about 100,000 values is charged
// as the whole budget, and while its tool runs it holds its held cost and
// another caller's call is served.
func TestMemoryBudgetUpstreamWait(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	seedGatewayUser(t, app, "lee", "dev")
	kimTok, _ := gatewaySession(t, base, "kim")
	leeTok, _ := gatewaySession(t, base, "lee")

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "slow", Description: "slow"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct {
			Text string `json:"text"`
		}) (*mcp.CallToolResult, any, error) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil, nil
		})
	up := &gatewayUpstream{Server: httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))}
	t.Cleanup(up.Close)
	installEchoApp(t, app, up, "slowapp", 0)
	if _, err := app.store.Policies().Create(context.Background(), store.PolicySet{
		Name: "budget-rego", Status: "active", YAMLSource: regoSetYAML,
	}); err != nil {
		t.Fatal(err)
	}
	catRecompile(t, app)

	// Padding outside params: the decoder skips it, the charge counts it.
	body := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"slowapp__slow","arguments":{"text":"x"}},` +
		`"pad":` + emptyListsPad(jsonlimit.MaxValues/2-20) + `,"blob":"` + strings.Repeat("a", 3_900_000) + `"}`
	over, values := jsonlimit.ScanCount([]byte(body), jsonlimit.MaxValues, jsonlimit.MaxDepth)
	if over != jsonlimit.None || int64(len(body)) > app.cfg.Server.MCPBodyLimit() {
		t.Fatalf("the body is over a limit: %v, %d bytes", over, len(body))
	}
	cost := gatewayCost(int64(len(body)), int64(values), 1)
	t.Logf("body %d bytes, %d values, cost %d, budget %d", len(body), values, cost, app.mem.size)

	done := make(chan doorAnswer, 1)
	go func() { done <- postDoor(t, base+"/mcp", kimTok, body) }()
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the upstream tool was never called")
	}
	held := app.mem.inFlight.Load()
	small := postDoor(t, base+"/mcp", leeTok, whoamiCall)
	close(release)
	got := <-done
	var res map[string]any
	_ = json.Unmarshal(got.raw, &res)
	if res["result"] == nil {
		t.Fatalf("the slow call was not served: %s", got.raw)
	}
	if held > heldCost(int64(len(body))) {
		t.Errorf("while the upstream tool ran, %d bytes of the budget of %d were charged to one call, want at most its held cost %d", held, app.mem.size, heldCost(int64(len(body))))
	}
	if strings.Contains(string(small.raw), wantGatewayBusyMsg) {
		t.Errorf("another user's whoami was refused while one call waited for its upstream: %s", small.raw)
	}
}
