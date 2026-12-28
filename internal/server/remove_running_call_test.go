package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestRemoveOfARemoteServerWithARunningCallHoldsNobodyUp pins that an
// administrator's removal of a remote server does not wait for a call that
// runs on it, and neither does the check-in after it, which waits for the
// lock the removal holds. The call itself still gets its answer.
func TestRemoveOfARemoteServerWithARunningCallHoldsNobodyUp(t *testing.T) {
	t.Parallel()
	const callTakes, soon = 5 * time.Second, 2 * time.Second
	started := make(chan struct{}, 1)
	srv := mcp.NewServer(&mcp.Implementation{Name: "late", Version: "1.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "late", Description: "answers late"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			started <- struct{}{}
			select {
			case <-time.After(callTakes):
			case <-ctx.Done():
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "late answer"}}}, nil, nil
		})
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(up.Close)

	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	grantAdmin(t, app, seedGatewayUser(t, app, "root2", "dev").ID)
	deploySlowApp(t, app, "late", up.URL, 0)
	tok, admin := sessionToken(t, base, "kim"), loginDeviceFlow(t, base, "root2", "hunter2!")

	answered := make(chan string, 1)
	go func() {
		text, _, _ := callTool(t, base, tok, "late__late", map[string]any{})
		answered <- text
	}()
	<-started
	begin := time.Now()
	if code := adminReq(t, http.MethodDelete, base+"/v1/admin/apps/late", admin, nil, nil); code != http.StatusOK {
		t.Fatalf("the removal = %d, want 200", code)
	}
	if took := time.Since(begin); took > soon {
		t.Errorf("the removal took %v while a call ran, want under %v", took, soon)
	}
	begin = time.Now()
	if got, err := checkInAnswer(base, tok); err != nil || got.code != http.StatusOK {
		t.Errorf("the check-in after the removal = %+v, %v, want 200", got, err)
	}
	if took := time.Since(begin); took > soon {
		t.Errorf("the check-in after the removal took %v while a call ran, want under %v", took, soon)
	}
	select {
	case text := <-answered:
		t.Fatalf("the call ended with the removal: %q", text)
	default:
	}
	if text := <-answered; text != "late answer" {
		t.Errorf("the running call = %q, want its answer", text)
	}
}
