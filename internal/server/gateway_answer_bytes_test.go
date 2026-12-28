package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/strazahq/straza/internal/manager"
)

// rawUpstream is an MCP server that answers fixed JSON, written by hand and
// not by the SDK, so an answer holds exactly the members a row names. It
// speaks the version it is asked for unless speaks is set, answers a
// tools/call with result, as an event stream while stream is set, and counts
// the requests of each kind in calls and discovers. offered is the version
// its last initialize asked for.
type rawUpstream struct {
	*httptest.Server
	tools, resources, view string
	speaks                 string
	stream                 atomic.Bool
	result                 atomic.Value
	offered                atomic.Value
	calls, discovers       atomic.Int32
}

func newRawUpstream(t *testing.T, tools string) *rawUpstream {
	t.Helper()
	u := &rawUpstream{tools: tools}
	u.result.Store(`{"content":[]}`)
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"params"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &msg)
		result, stream := `{}`, false
		switch msg.Method {
		case "server/discover":
			u.discovers.Add(1)
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"no such method"}}`, msg.ID)
			return
		case "initialize":
			u.offered.Store(msg.Params.ProtocolVersion)
			speaks := u.speaks
			if speaks == "" {
				speaks = msg.Params.ProtocolVersion
			}
			w.Header().Set("Mcp-Session-Id", "raw-1")
			result = fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{"tools":{},"resources":{}},"serverInfo":{"name":"raw","version":"1"}}`, speaks)
		case "tools/list":
			result = `{"tools":` + u.tools + `}`
		case "resources/list":
			result = `{"resources":` + u.resources + `}`
		case "resources/read":
			result = u.view
		case "tools/call":
			u.calls.Add(1)
			result, stream = u.result.Load().(string), u.stream.Load()
		}
		if len(msg.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		answer := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, msg.ID, result)
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(u.Close)
	return u
}

// gatewayBytes is the whole JSON-RPC answer of the gateway to request 1 that
// carries result.
func gatewayBytes(result string) string {
	return `{"id":1,"jsonrpc":"2.0","result":` + result + "}\n"
}

// TestGatewayAnswerBytes pins the whole answer of the gateway to a call, byte
// for byte, against what the MCP server sent, over a JSON answer and an event
// stream. A member the protocol revision Straza speaks does not know, such as
// resultType, never reaches the agent, a structuredContent of null counts as
// none, and a number of structuredContent keeps the digits the server wrote,
// while one of _meta is a float64. An embedded resource always says its text,
// and annotations a priority of 0 the server sent.
func TestGatewayAnswerBytes(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	up := newRawUpstream(t, `[{"name":"act","inputSchema":{"type":"object"}}]`)
	seedGatewayUser(t, app, "kim", "dev")
	installViewsApp(t, app, &gatewayUpstream{Server: up.Server}, "rawapp", false, 1000)
	catActivate(t, app, "raw-policy", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: raw-policy}
spec:
  match: {roles: [dev]}
  rules:
    - {id: allow-raw, tools: [mcp.call], apps: [rawapp], effect: allow}
`)
	tok, _ := gatewaySession(t, base, "kim")
	rows := []struct{ name, sent, want string }{
		{"a text", `{"content":[{"type":"text","text":"done <b> & \u2028"}]}`, `{"content":[{"type":"text","text":"done \u003cb\u003e \u0026 \u2028"}]}`},
		{"a tool error with _meta", `{"_meta":{"a/b":1.5,"big":9007199254740993},"content":[{"type":"text","text":"no"}],"isError":true}`, `{"_meta":{"a/b":1.5,"big":9007199254740992},"content":[{"type":"text","text":"no"}],"isError":true}`},
		{"isError false", `{"content":[{"type":"text","text":"x"}],"isError":false}`, `{"content":[{"type":"text","text":"x"}]}`},
		{"an empty object", `{}`, `{"content":[]}`},
		{"content of null", `{"content":null}`, `{"content":[]}`},
		{"structured content", `{"content":[],"structuredContent":{"z":1,"a":[1,-2,0.5],"s":"x","n":null,"b":true}}`, `{"content":[],"structuredContent":{"a":[1,-2,0.5],"b":true,"n":null,"s":"x","z":1}}`},
		{"structured content of null", `{"content":[{"type":"text","text":"x"}],"structuredContent":null}`, `{"content":[{"type":"text","text":"x"}]}`},
		{"structured content that is a list", `{"content":[],"structuredContent":[1,2]}`, `{"content":[],"structuredContent":[1,2]}`},
		{"a whole number past 2^53", `{"content":[],"structuredContent":{"id":9007199254740993}}`, `{"content":[],"structuredContent":{"id":9007199254740993}}`},
		{"numbers written another way", `{"content":[],"structuredContent":[1.0,1e3,123.0,1e21,-0,0.10]}`, `{"content":[],"structuredContent":[1.0,1e3,123.0,1e21,-0,0.10]}`},
		{"a finished result of the new revision", `{"resultType":"complete","_meta":{"io.modelcontextprotocol/serverInfo":{"name":"raw","version":"1"}},"content":[{"type":"text","text":"x"}]}`, `{"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"raw","version":"1"}},"content":[{"type":"text","text":"x"}]}`},
		{"a finished result with a state", `{"resultType":"complete","requestState":"s-1","content":[{"type":"text","text":"x"}]}`, `{"content":[{"type":"text","text":"x"}]}`},
		{"a member nobody knows", `{"content":[{"type":"text","text":"x"}],"ttlMs":5,"cacheScope":"public","other":{}}`, `{"content":[{"type":"text","text":"x"}]}`},
		{"annotations", `{"content":[{"type":"text","text":"x","annotations":{"audience":["user"],"priority":0.5,"lastModified":"2026-01-01"}}]}`, `{"content":[{"type":"text","text":"x","annotations":{"audience":["user"],"lastModified":"2026-01-01","priority":0.5}}]}`},
		{"annotations with a priority of 0", `{"content":[{"type":"text","text":"x","annotations":{"priority":0}}]}`, `{"content":[{"type":"text","text":"x","annotations":{"priority":0}}]}`},
		{"annotations without a priority", `{"content":[{"type":"text","text":"x","annotations":{"audience":["user"]}}]}`, `{"content":[{"type":"text","text":"x","annotations":{"audience":["user"]}}]}`},
		{"an image", `{"content":[{"type":"image","data":"AAEC","mimeType":"image/png"}]}`, `{"content":[{"type":"image","mimeType":"image/png","data":"AAEC"}]}`},
		{"a resource link", `{"content":[{"type":"resource_link","uri":"file:///a","name":"a","size":3,"icons":[{"src":"x"}]}]}`, `{"content":[{"type":"resource_link","uri":"file:///a","name":"a","size":3,"icons":[{"src":"x"}]}]}`},
		{"an embedded text", `{"content":[{"type":"resource","resource":{"uri":"file:///a","mimeType":"text/plain","text":"body","_meta":{"k":1}}}]}`, `{"content":[{"type":"resource","resource":{"uri":"file:///a","mimeType":"text/plain","text":"body","_meta":{"k":1}}}]}`},
		{"an embedded empty text", `{"content":[{"type":"resource","resource":{"uri":"file:///a","text":""}}]}`, `{"content":[{"type":"resource","resource":{"uri":"file:///a","text":""}}]}`},
		{"an embedded resource without text", `{"content":[{"type":"resource","resource":{"uri":"file:///a"}}]}`, `{"content":[{"type":"resource","resource":{"uri":"file:///a","text":""}}]}`},
		{"an embedded blob", `{"content":[{"type":"resource","resource":{"uri":"file:///a","blob":"AAEC"}}]}`, `{"content":[{"type":"resource","resource":{"uri":"file:///a","blob":"AAEC"}}]}`},
		{"an embedded empty blob", `{"content":[{"type":"resource","resource":{"uri":"file:///a","blob":""}}]}`, `{"content":[{"type":"resource","resource":{"uri":"file:///a","blob":""}}]}`},
	}
	for _, row := range rows {
		for _, stream := range []bool{false, true} {
			up.stream.Store(stream)
			up.result.Store(row.sent)
			_, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "rawapp__act"})
			if want := gatewayBytes(row.want); string(raw) != want {
				t.Errorf("%s, stream %v:\n got %s\nwant %s", row.name, stream, raw, want)
			}
		}
	}
}

// TestGatewayListBytes pins the whole answers of the gateway to tools/list,
// resources/list and resources/read, byte for byte, for tools whose
// annotations leave a hint out, set it to false and set it to true.
func TestGatewayListBytes(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	up := newRawUpstream(t, `[
		{"name":"bare","inputSchema":{"type":"object"}},
		{"name":"empty","inputSchema":{"type":"object"},"annotations":{}},
		{"name":"off","inputSchema":{"type":"object"},"annotations":{"title":"Off","readOnlyHint":false,"destructiveHint":false,"idempotentHint":false,"openWorldHint":false}},
		{"name":"on","description":"d","title":"On","inputSchema":{"type":"object","properties":{"n":{"type":"integer","maximum":100}}},
			"outputSchema":{"type":"object"},"annotations":{"readOnlyHint":true,"destructiveHint":true,"idempotentHint":true,"openWorldHint":true},
			"_meta":{"ui":{"resourceUri":"ui://raw/panel"}}}]`)
	up.resources = `[{"uri":"ui://raw/panel","name":"panel","mimeType":"` + manager.ViewMIMEType + `"}]`
	up.view = `{"contents":[{"uri":"ui://raw/panel","mimeType":"` + manager.ViewMIMEType + `","text":"<p>x</p>","_meta":{"ui":{"prefersBorder":true}}}]}`
	seedGatewayUser(t, app, "kim", "dev")
	installViewsApp(t, app, &gatewayUpstream{Server: up.Server}, "rawapp", true, 0)
	waitViews(t, app, "rawapp", 1)
	tok, _ := gatewaySession(t, base, "kim")
	rows := []struct {
		method string
		params any
		want   string
	}{
		{"tools/list", nil, `{"_meta":{"ai.straza/files":true},"tools":[{"name":"bare","inputSchema":{"type":"object"}},{"name":"empty","inputSchema":{"type":"object"},"annotations":{}},{"name":"off","inputSchema":{"type":"object"},"annotations":{"destructiveHint":false,"openWorldHint":false,"title":"Off"}},{"name":"on","title":"On","description":"d","inputSchema":{"properties":{"n":{"maximum":100,"type":"integer"}},"type":"object"},"outputSchema":{"type":"object"},"annotations":{"destructiveHint":true,"idempotentHint":true,"openWorldHint":true,"readOnlyHint":true},"_meta":{"ui":{"resourceUri":"ui://raw/panel"}}}]}`},
		{"resources/list", nil, `{"resources":[{"_meta":{"ui":{"prefersBorder":true}},"mimeType":"text/html;profile=mcp-app","name":"panel","uri":"ui://raw/panel"}]}`},
		{"resources/read", map[string]any{"uri": "ui://raw/panel"}, `{"contents":[{"uri":"ui://raw/panel","mimeType":"text/html;profile=mcp-app","text":"\u003cp\u003ex\u003c/p\u003e","_meta":{"ui":{"prefersBorder":true}}}]}`},
		{"resources/templates/list", nil, `{"resourceTemplates":[]}`},
	}
	for _, row := range rows {
		_, _, raw := mcpServerCall(t, base, "rawapp", tok, row.method, row.params)
		if want := gatewayBytes(row.want); string(raw) != want {
			t.Errorf("%s:\n got %s\nwant %s", row.method, raw, want)
		}
	}
}

// TestGatewayInputRequired pins an allowed call that the MCP server answers
// with a request for more input, on both endpoints: the server ran it once,
// the agent reads one sentence and no word of the request, and the call
// leaves its allow record and exactly one outcome record, a failure of the
// server that names the session and the user. Straza offers the server
// 2025-11-25 and never asks it for a newer revision.
func TestGatewayInputRequired(t *testing.T) {
	t.Parallel()
	const want = `{"error":{"code":-32000,"message":"Straza: the MCP server rawapp asked for more input instead of finishing the call. ` +
		`Straza does not pass such a request on, so the call is not finished. The same call gets the same answer, so tell the user."},"id":1,"jsonrpc":"2.0"}` + "\n"
	app, base := testApp(t)
	up := newRawUpstream(t, `[{"name":"act","inputSchema":{"type":"object"}}]`)
	kim := seedGatewayUser(t, app, "kim", "dev")
	installViewsApp(t, app, &gatewayUpstream{Server: up.Server}, "rawapp", false, 1000)
	catActivate(t, app, "raw-policy", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: raw-policy}
spec:
  match: {roles: [dev]}
  rules:
    - {id: allow-raw, tools: [mcp.call], apps: [rawapp], effect: allow}
`)
	tok, sid := gatewaySession(t, base, "kim")
	calls := int32(0)
	for _, answer := range []string{
		`{"resultType":"input_required","inputRequests":{"a":{"method":"elicitation/create","params":{"message":"words of the server","requestedSchema":{"type":"object"}}}}}`,
		`{"resultType":"input_required","requestState":"words of the server"}`,
		`{"resultType":"input_required"}`,
	} {
		up.result.Store(answer)
		for _, stream := range []bool{false, true} {
			up.stream.Store(stream)
			_, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "rawapp__act"})
			_, _, own := mcpServerCall(t, base, "rawapp", tok, "tools/call", map[string]any{"name": "act"})
			if string(raw) != want || string(own) != want {
				t.Errorf("%s: the agent read\n%s and on the server's endpoint\n%s, want\n%s", answer, raw, own, want)
			}
			calls += 2
		}
	}
	if got := up.calls.Load(); got != calls {
		t.Errorf("the server got %d calls, want %d, one for each allowed call", got, calls)
	}
	if up.discovers.Load() != 0 || up.offered.Load() != "2025-11-25" {
		t.Errorf("Straza offered %v and sent %d server/discover, want 2025-11-25 and none", up.offered.Load(), up.discovers.Load())
	}
	of := func(outcome bool) func(map[string]any) bool {
		return func(d map[string]any) bool {
			return d["app"] == "rawapp" && d["toolName"] == "act" && (d["outcome"] != nil) == outcome
		}
	}
	for _, rec := range awaitMCPRecords(t, app, int(calls), of(false)) {
		if rec["effect"] != "allow" || rec["ruleId"] != "allow-raw" || rec["user"] != kim.ID || rec["session"] != sid {
			t.Errorf("the allow record = %v", rec)
		}
	}
	for _, rec := range awaitMCPRecords(t, app, int(calls), of(true)) {
		if rec["outcome"] != "error" || rec["errorClass"] != "upstream_failed" || rec["user"] != kim.ID || rec["session"] != sid || rec["httpStatus"] != nil {
			t.Errorf("the outcome record = %v", rec)
		}
	}
}
