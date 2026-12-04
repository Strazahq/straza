package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// bigUpstream serves an MCP server whose tool big answers a text of the
// size its call asks for, as one JSON body or as an event stream.
func bigUpstream(t *testing.T, opts *mcp.StreamableHTTPOptions) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "big", Version: "1.0.0"}, nil)
	type bigArgs struct {
		Size int `json:"size"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "big", Description: "answer size bytes"},
		func(_ context.Context, _ *mcp.CallToolRequest, a bigArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", a.Size)}}}, nil, nil
		})
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, opts))
	t.Cleanup(up.Close)
	return up
}

// TestGatewayAnswerTooLarge pins what an agent reads when a server answers
// its call with a message over 16 MiB, as a JSON body and as an event
// stream: the JSON-RPC error is the cap's sentence with the server's name,
// once, and the agent's next call on the same session gets its answer. The
// manager's tests pin strazad's warning.
func TestGatewayAnswerTooLarge(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, app string
		opts      *mcp.StreamableHTTPOptions
	}{
		{"a JSON answer", "bigjson", &mcp.StreamableHTTPOptions{JSONResponse: true}},
		{"an event stream", "bigsse", nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			app, base := testApp(t)
			seedGatewayUser(t, app, "kim", "dev")
			deploySlowApp(t, app, row.app, bigUpstream(t, row.opts).URL, 0)
			tok := sessionToken(t, base, "kim")
			want := "Straza: an answer from " + row.app + " was larger than 16 MiB, so it was dropped and that connection was closed. Your call may have run. " +
				"If it asked for a lot, ask for less, for example a smaller range or one page at a time. Check whether it took effect before you send it again."
			code, body, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": row.app + "__big", "arguments": map[string]any{"size": 16 << 20}})
			errObj, _ := body["error"].(map[string]any)
			if code != http.StatusOK || errObj == nil {
				t.Fatalf("the oversized call = %d %.300s, want a JSON-RPC error", code, raw)
			}
			if msg, _ := errObj["message"].(string); msg != want {
				t.Errorf("the agent reads %q, want %q", msg, want)
			}
			code, body, raw = mcpCall(t, base, tok, "tools/call", map[string]any{"name": row.app + "__big", "arguments": map[string]any{"size": 5}})
			result, _ := body["result"].(map[string]any)
			if code != http.StatusOK || result == nil || !strings.Contains(string(raw), `"xxxxx"`) {
				t.Fatalf("the next call = %d %.300s, want its answer", code, raw)
			}
		})
	}
}
