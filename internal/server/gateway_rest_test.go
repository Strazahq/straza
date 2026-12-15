package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// restPetstoreDoc is the App document of the rest server petstore at base,
// with a static credential sent as Authorization: Bearer and one tool for
// each way the API at base answers.
func restPetstoreDoc(base string) string {
	return fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: petstore}
server: {name: straza.test/petstore, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: %q
      tools:
        - {name: list_pets, access: read, description: List the pets., request: {method: GET, path: /pets}}
        - {name: get_gone, access: read, description: Get a pet that is gone., request: {method: GET, path: /pets/gone}}
        - {name: get_denied, access: read, description: Get what the key may not read., request: {method: GET, path: /denied}}
        - {name: get_busy, access: read, description: Get from a busy API., request: {method: GET, path: /busy}}
        - {name: get_big, access: read, description: Get a long list., request: {method: GET, path: /big}, maxResponseBytes: 1024}
        - {name: get_echo, access: read, description: Get what the API was sent., request: {method: GET, path: /echo}}
        - name: find_pets
          access: read
          description: Find pets.
          request: {method: GET, path: /find}
          params:
            limit: {in: query, type: integer, required: true, description: The most pets to answer.}
  credential:
    kind: static
    inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}
`, base)
}

// TestGatewayRestCallRecords pins what a call of a rest server leaves
// through the gateway's handler, against an API on loopback: exactly one
// allow record and one outcome record with the outcome, the errorClass and
// the HTTP status of the answer, and what the agent reads. A 200 is ok, a
// 404 is a tool error that carries the API's text, a 401 to the static
// credential is credential_rejected, a 429 that asks to wait is
// rate_limited and names the wait, and an answer over the tool's limit is
// answer_too_large and names the limit. Refused arguments are a tool error
// without a status, and the API counts no request. A reply that holds the
// credential is withheld and its outcome record carries no status. No
// answer the agent gets holds the key ai.straza/http-status.
func TestGatewayRestCallRecords(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	seedGatewayUser(t, app, "kim", "dev")
	var mu sync.Mutex
	hits := map[string]int{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/pets":
			_, _ = io.WriteString(w, `[{"id":1,"name":"Rex"}]`)
		case "/pets/gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "no pet has that id")
		case "/denied":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "the key is not valid")
		case "/busy":
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/big":
			_, _ = io.WriteString(w, strings.Repeat("x", 2048))
		case "/echo":
			_, _ = io.WriteString(w, "you sent "+r.Header.Get("Authorization"))
		default:
			_, _ = io.WriteString(w, "fine")
		}
	}))
	t.Cleanup(api.Close)
	mf, err := managerParse(t, restPetstoreDoc(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.broker.Set(ctx, row.ID, "", store.CredStatic, "the stored key"); err != nil {
		t.Fatal(err)
	}
	app.manager.SecretUpdated(ctx, row.ID)
	catReach(t, app, "dev", row, `["*"]`)
	catActivate(t, app, "petstore-allow", `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: petstore-allow}
spec:
  match: {roles: [dev]}
  rules:
    - id: petstore-allow-all
      tools: [mcp.call]
      apps: [petstore]
      effect: allow
`)
	catWaitRunning(t, app, "petstore")
	tok, _ := gatewaySession(t, base, "kim")

	const less = "Ask for less, for example a smaller range or one page at a time."
	rows := []struct {
		name, tool string
		args       map[string]any
		outcome    string
		cls        string
		status     int
		// texts are the text blocks of the result the agent reads, and
		// failed is the message of the JSON-RPC error it reads instead.
		texts  []string
		failed string
		// path is the API's path of the tool, and hits the requests it
		// counts for the call.
		path string
		hits int
	}{
		{name: "a 200", tool: "list_pets", outcome: "ok", status: 200, texts: []string{`[{"id":1,"name":"Rex"}]`}, path: "/pets", hits: 1},
		{name: "a 404", tool: "get_gone", outcome: "tool_error", status: 404, texts: []string{"The API answered HTTP 404 Not Found.", "no pet has that id"},
			path: "/pets/gone", hits: 1},
		{name: "a 401 to the static credential", tool: "get_denied", outcome: "error", cls: "credential_rejected", status: 401,
			failed: "Straza: the MCP server petstore refused the credential Straza sent with the call (HTTP 401 Unauthorized), so the call did not run. " +
				"Tell the user, so that an administrator sets a working credential with strazactl apps secret set petstore.", path: "/denied", hits: 1},
		{name: "refused arguments", tool: "find_pets", args: map[string]any{"limit": "ten"}, outcome: "tool_error",
			texts: []string{"Straza did not send the call, because the argument limit must be a whole number. Correct the arguments and call the tool again."},
			path:  "/find", hits: 0},
		{name: "a 429 that asks to wait", tool: "get_busy", outcome: "error", cls: "rate_limited", status: 429,
			failed: "Straza: the API of petstore answered that it got too many requests (HTTP 429) and asks to wait 120 seconds, so the call did not run. " +
				"Wait that long before you call the tool again.", path: "/busy", hits: 1},
		{name: "an answer over the tool's limit", tool: "get_big", outcome: "error", cls: "answer_too_large",
			failed: "Straza: petstore answered with more than 1 KiB, the most the tool get_big may return, so Straza dropped the answer. " +
				"The API got the call, so do not send it again to get the answer. " + less, path: "/big", hits: 1},
		{name: "a reply that holds the credential", tool: "get_echo", outcome: "error", cls: "reply_withheld",
			texts: []string{fmt.Sprintf(credentialEchoMsg, "get_echo", "petstore")}, path: "/echo", hits: 1},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.args
			if args == nil {
				args = map[string]any{}
			}
			code, res, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "petstore__" + tc.tool, "arguments": args})
			if code != http.StatusOK || strings.Contains(string(raw), "ai.straza/http-status") || strings.Contains(string(raw), "the stored key") {
				t.Fatalf("the call answered %d %.600s, want 200 without the status key and without the credential", code, raw)
			}
			if tc.failed != "" {
				rpcErr, _ := res["error"].(map[string]any)
				if rpcErr == nil || rpcErr["message"] != tc.failed {
					t.Errorf("the agent read %.600s, want the JSON-RPC error %q", raw, tc.failed)
				}
			} else {
				result, _ := res["result"].(map[string]any)
				var texts []string
				blocks, _ := result["content"].([]any)
				for _, b := range blocks {
					block, _ := b.(map[string]any)
					text, _ := block["text"].(string)
					texts = append(texts, text)
				}
				isError, _ := result["isError"].(bool)
				if !reflect.DeepEqual(texts, tc.texts) || isError != (tc.outcome != "ok") {
					t.Errorf("the agent read %q with isError %v, want %q with isError %v", texts, isError, tc.texts, tc.outcome != "ok")
				}
			}
			allow := awaitMCPRecords(t, app, 1, isAllow(tc.tool))[0]
			_, allowIDs := auditRecordsOf(t, app, "straza.audit.mcp", isAllow(tc.tool))
			out := awaitMCPRecords(t, app, 1, isOutcome(tc.tool))[0]
			checkOutcomeRecord(t, tc.name, allow, out, allowIDs[0], tc.outcome, tc.cls, tc.status)
			if raw := rawMCPRecord(t, app, isOutcome(tc.tool)); strings.Contains(raw, "the stored key") || strings.Contains(raw, "no pet has that id") {
				t.Errorf("the outcome record carries the credential or the API's text: %s", raw)
			}
			mu.Lock()
			got := hits[tc.path]
			mu.Unlock()
			if got != tc.hits {
				t.Errorf("the API counted %d requests of %s, want %d", got, tc.path, tc.hits)
			}
		})
	}
	// The server's own endpoint serves the result the same way.
	code, _, raw := mcpPost(t, base+"/mcp/petstore", tok, "tools/call", map[string]any{"name": "list_pets", "arguments": map[string]any{}})
	if code != http.StatusOK || !strings.Contains(string(raw), `[{\"id\":1,\"name\":\"Rex\"}]`) || strings.Contains(string(raw), "ai.straza/http-status") {
		t.Errorf("the server's endpoint answered %d %.600s, want the API's body without the status key", code, raw)
	}
}
