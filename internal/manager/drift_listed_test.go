package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// listedTools is the tools/list answer of a server, as its text on the wire:
// a tool with hints that are false, one with all four, one with a title alone,
// one with none, and input schemas with numbers in every spelling, one of
// which a float64 cannot hold.
const listedTools = `{"tools":[` +
	`{"name":"a_false","description":"hints that are false","inputSchema":{"type":"object"},` +
	`"annotations":{"readOnlyHint":false,"idempotentHint":false,"destructiveHint":false,"openWorldHint":false}},` +
	`{"name":"b_true","inputSchema":{"type":"object"},"annotations":{"title":"T","readOnlyHint":true,"idempotentHint":true,"destructiveHint":true,"openWorldHint":true}},` +
	`{"name":"c_title","inputSchema":{"type":"object"},"annotations":{"title":"T"}},` +
	`{"name":"d_none","description":"numbers","inputSchema":{"type":"object","properties":{"n":{"type":"number","minimum":1.0,"maximum":1e3,"multipleOf":0.10},` +
	`"id":{"type":"integer","maximum":9007199254740993,"default":-0}}},"_meta":{"ai.straza/object":{"weight":1.0},"other":1e3}}]}`

// listedToolsHash is inventoryHash of listedTools. strazad compares a server's
// hash only with one it took since its own start, so another value drifts no
// server at an upgrade. It means that the client decodes a tool list in
// another form than before.
const listedToolsHash = "aafaf7af1027c7a95cd9cd2ea065a703517d3027d1e66500a085e56cdd397e57"

// TestInventoryHashOfListedTools pins the drift hash of a tool list as the MCP
// client decodes it from the wire, over HTTP JSON and an event stream. An SDK
// that keeps a hint or a number of a schema in another form changes it.
func TestInventoryHashOfListedTools(t *testing.T) {
	t.Parallel()
	for _, stream := range []bool{false, true} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal(body, &m)
			result := listedTools
			switch {
			case len(m.ID) == 0:
				w.WriteHeader(http.StatusAccepted)
				return
			case m.Method == "initialize":
				result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"up","version":"1"}}`
			}
			answer := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: %s\n\n", answer)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
		}))
		t.Cleanup(up.Close)
		r := NewRemoteRuntime("up", RemoteSpec{URL: up.URL}, nil, nil)
		r.AllowLoopback = true
		t.Cleanup(r.Stop)
		tools, err := r.Tools(context.Background(), nil)
		if err != nil || len(tools) != 4 {
			t.Fatalf("tools = %d, %v", len(tools), err)
		}
		slices.SortFunc(tools, func(a, b *mcp.Tool) int { return strings.Compare(a.Name, b.Name) })
		if got := inventoryHash(tools, nil, false); got != listedToolsHash {
			t.Errorf("stream %v: the drift hash is %s, want %s", stream, got, listedToolsHash)
		}
	}
}
