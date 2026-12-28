package agentguard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestMCPProxyNamesTheCallOfADial pins localapi.HeaderCall, by which the
// service records a call that it never gets: the bridge names the call on the
// initialize of the gateway session it opens for that call, once for each call
// the service refuses, and on nothing else. So the service never takes one call
// for two, and never a list for a call.
func TestMCPProxyNamesTheCallOfADial(t *testing.T) {
	g := newFakeGateway(t)
	svc := proxyService(t, g)
	var mu sync.Mutex
	var seen []string // the method of each request, and the call it names
	refusing := false
	inner := svc.mcp
	svc.mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		line := strings.TrimSpace(r.Method + " " + msg.Method)
		if call, ok := r.Header[localapi.HeaderCall]; ok {
			name, err := url.QueryUnescape(call[0])
			if err != nil {
				t.Errorf("the header %q: %v", call[0], err)
			}
			line += " for " + name
		}
		mu.Lock()
		seen = append(seen, line)
		refused := refusing
		mu.Unlock()
		if !refused {
			inner.ServeHTTP(w, r)
			return
		}
		w.Header().Set(localapi.HeaderNotSent, "1")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(localapi.Refusal{Error: "session revoked (kill-switch push from the server)."})
	})
	refuse := func(on bool) {
		mu.Lock()
		defer mu.Unlock()
		refusing = on
	}
	// taken returns the POSTs since the last one, and every request that names
	// a call.
	taken := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := slices.DeleteFunc(seen, func(s string) bool { return !strings.HasPrefix(s, "POST ") && !strings.Contains(s, " for ") })
		seen = nil
		return out
	}
	ctx, p, harness := buildProxy(t, g, svc.store(t))
	p.stopResyncs() // no list beside the calls
	call := func(name string) error {
		_, err := harness.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{"text": "pay"}})
		return err
	}
	expect := func(step string, want ...string) {
		t.Helper()
		if got := taken(); !slices.Equal(got, want) {
			t.Errorf("%s: the service got %q, want %q", step, got, want)
		}
	}
	taken()

	if err := call("everything__echo"); err != nil {
		t.Fatal(err)
	}
	expect("a call on an open gateway session", "POST tools/call")
	refuse(true)
	if call("everything__echo") == nil {
		t.Error("a refused call got a result")
	}
	expect("a refused call on an open gateway session", "POST tools/call")

	_ = p.session().Close()
	taken()
	long := "everything__" + strings.Repeat("x", 10_000)
	for _, name := range []string{"everything__echo", "everything__echo", "everything__a\r\nb", "everything__é", long} {
		if call(name) == nil {
			t.Errorf("the refused call of %.40q got a result", name)
		}
		expect(fmt.Sprintf("the call of %.40q after the gateway session ended", name), "POST initialize for "+name[:min(len(name), dialedToolMax)])
	}
	p.resync(ctx)
	expect("a list after the gateway session ended", "POST initialize")

	refuse(false)
	if err := call("everything__echo"); err != nil {
		t.Fatal(err)
	}
	expect("the first call after the refusals", "POST initialize for everything__echo", "POST notifications/initialized", "POST tools/call")
	p.resync(ctx)
	expect("a list on the new gateway session", "POST tools/list")
}
