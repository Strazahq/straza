package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// TestGatewayNoDBOnRequestPath proves the no-DB-reads-on-a-request-path rule
// the gateway.go header names. After warm-up (identity seeded, app installed
// and probed into the catalog, snapshot compiled, session checked in) it fires
// the real request paths and asserts that no forbidden repo of the 18 is touched:
// gateway tools/list (cold catalog build, then the cached serve), tools/call on
// both the allow path and the deny path, POST /v1/decide allow and deny, the
// DECISION lane of an approve-gated tools/call, whoami and the drafting tools.
//
// Two phases are documented exceptions: the approve phase's escalation lane
// reads and writes `approvals`, and the drafting phase's tools read and write
// their own rows of `drafts` by id. Subject, roles, catalog, credentials,
// snapshot and denylist must still come from memory on both, so each phase
// pins that its one repo may move and the other 17 must not. Warm-up traffic
// is NOT asserted (check-in mints a session row, and control-plane seeding
// is DB by definition); the window opens once those caches are warm.
func TestGatewayNoDBOnRequestPath(t *testing.T) {
	t.Parallel()
	app, base, cs := testAppCounting(t)
	up := startNoDBUpstream(t)
	ctx := context.Background()

	// ---- warm-up: control plane (DB access expected, not asserted) ----
	seedGatewayUser(t, app, "kim", "dev")
	seedGatewayUser(t, app, "lee", "intern")

	manifest := fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: echoapp}
server: {name: straza.test/echo, version: "1.0.0"}
straza:
  runtime:
    kind: remote
    remote: {url: %q}
  credential:
    kind: static
    inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}
`, up.URL)
	mf, err := managerParse(t, manifest)
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	devRole, err := app.store.Roles().GetByName(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.broker.Set(ctx, row.ID, devRole.ID, store.CredStatic, "sk-live-nodb-NEVER-LEAK"); err != nil {
		t.Fatal(err)
	}
	app.manager.SecretUpdated(ctx, row.ID)
	if _, err := app.store.ToolBindings().Create(ctx, store.ToolBinding{
		RoleID: devRole.ID, AppID: row.ID, ToolMatcher: `["*"]`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.refreshBindings(ctx); err != nil {
		t.Fatal(err)
	}

	// echo is a plain allow, env is denied with a reason, and gated is the
	// approve-gated tool whose decision lane the last phase measures. The
	// 1-second timeout keeps the blocking Await short: nobody approves, so the
	// gate resolves to the fail-closed timeout deny.
	if _, err := app.store.Policies().Create(ctx, store.PolicySet{
		Name: "mcp-nodb", Status: "active", YAMLSource: `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: mcp-nodb}
spec:
  match: {roles: [dev]}
  rules:
    - id: deny-env
      tools: [mcp.call]
      apps: [echoapp]
      toolNames: {deny: ["env"]}
      effect: deny
      reason: "env reads are blocked for role dev"
    - id: approve-gated
      tools: [mcp.call]
      apps: [echoapp]
      toolNames: {allow: ["gated"]}
      effect: allow
      mode: approve
      approve: {roles: [sec-approvers], timeoutSeconds: 1}
    - id: allow-echo
      tools: [mcp.call]
      apps: [echoapp]
      toolNames: {allow: ["echo"]}
      effect: allow
    - id: deny-rm
      tools: [shell.exec]
      command: {denyPatterns: ["rm -rf *"]}
      effect: deny
      reason: "Destructive delete blocked"
`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.snapshots.Recompile(ctx); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		if v, ok := app.manager.View("echoapp"); ok && v.Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			v, _ := app.manager.View("echoapp")
			t.Fatalf("echoapp not running: %+v", v)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Check-in mints the session and fills the subject cache, the warm-up
	// step every asserted path below depends on.
	kimTok := sessionToken(t, base, "kim")
	leeTok := sessionToken(t, base, "lee")

	// ---- phase 1: gateway tools/list ----
	before := cs.snapshot()
	_, kimList, _ := mcpCall(t, base, kimTok, "tools/list", nil)
	if names := toolNamesOf(t, kimList); len(names) == 0 {
		t.Fatalf("kim catalog is empty: %v", kimList)
	}
	_, kimAgain, _ := mcpCall(t, base, kimTok, "tools/list", nil) // cached serve
	if len(toolNamesOf(t, kimAgain)) == 0 {
		t.Fatal("cached tools/list came back empty")
	}
	_, leeList, _ := mcpCall(t, base, leeTok, "tools/list", nil)
	if names := toolNamesOf(t, leeList); !slices.Equal(names, []string{"straza__whoami"}) {
		t.Errorf("lee catalog lists %v, want whoami alone", names)
	}
	assertNoRepoAccess(t, cs, "gateway tools/list", before)

	// ---- phase 2: gateway tools/call, allow ----
	before = cs.snapshot()
	_, allowRes, allowRaw := mcpCall(t, base, kimTok, "tools/call", map[string]any{
		"name": "echoapp__echo", "arguments": map[string]string{"text": "hi"},
	})
	if !strings.Contains(string(allowRaw), "echo: hi") {
		t.Fatalf("allowed call did not round-trip: %v", allowRes)
	}
	assertNoRepoAccess(t, cs, "gateway tools/call (allow)", before)

	// ---- phase 3: gateway tools/call, deny ----
	before = cs.snapshot()
	_, denyRes, denyRaw := mcpCall(t, base, kimTok, "tools/call", map[string]any{"name": "echoapp__env"})
	if !strings.Contains(string(denyRaw), "env reads are blocked for role dev") {
		t.Fatalf("deny did not carry the rule reason: %v", denyRes)
	}
	// An unbound role's call is an unknown tool: the catalog-visibility deny.
	_, leeCall, _ := mcpCall(t, base, leeTok, "tools/call", map[string]any{"name": "echoapp__echo"})
	if errObj, _ := leeCall["error"].(map[string]any); errObj == nil {
		t.Errorf("lee call should have failed: %v", leeCall)
	}
	assertNoRepoAccess(t, cs, "gateway tools/call (deny)", before)

	// ---- phase 4: POST /v1/decide, allow and deny ----
	before = cs.snapshot()
	if code, dec := decide(t, base, kimTok, map[string]any{
		"kind": "tool.pre", "tool": "shell.exec", "command": "rm -rf /tmp/x",
	}); code != http.StatusOK || dec["effect"] != "deny" {
		t.Fatalf("decide deny = %d %v", code, dec)
	}
	if _, dec := decide(t, base, kimTok, map[string]any{
		"kind": "tool.pre", "tool": "shell.exec", "command": "ls -la",
	}); dec["effect"] != "allow" {
		t.Fatalf("decide allow = %v", dec)
	}
	assertNoRepoAccess(t, cs, "POST /v1/decide", before)

	// ---- phase 5: the DECISION lane of an approve-gated tools/call ----
	//
	// Nobody approves, so the gate blocks for the rule's 1s timeout and then
	// fails closed. What the phase proves: reaching a human costs exactly ONE
	// repo (approvals), and every other input to the decision (subject, roles,
	// catalog visibility, snapshot, credential, denylist) still comes from
	// memory on the slow lane too.
	//
	// The approvals traffic itself: Service.Request first READS the
	// pending-dedupe row (FindPendingByKey) so a retry attaches to the request
	// already in front of a human, then WRITES the record (Insert). Both are
	// the sanctioned escalation lane, which internal/store documents as "not
	// the fast PDP path", and neither is reachable from a decision without an
	// approve marker (TestDecideApproveZeroCost pins that zero cost).
	before = cs.snapshot()
	_, gatedRes, gatedRaw := mcpCall(t, base, kimTok, "tools/call", map[string]any{
		"name":      "echoapp__gated",
		"arguments": map[string]any{"text": "x", justificationField: "shipping the fix"},
	})
	if !strings.Contains(string(gatedRaw), "approval request expired") {
		t.Fatalf("approve gate did not fail closed on timeout: %v", gatedRes)
	}
	assertNoRepoAccess(t, cs, "approve-gated tools/call (decision lane)", before, "approvals")

	// A call that joins an open request and one that uses an approval hold
	// the stored record against the rule. The rule names the same roles as
	// when the request opened, so the record answers both, and no role is
	// read. The use reads one user, the account of the person who approved,
	// because an approval ends with it.
	claims, err := app.tokens.Verify(kimTok)
	if err != nil {
		t.Fatal(err)
	}
	ada := seedGatewayUser(t, app, "ada", "intern")
	for _, state := range []string{"pending", "approved"} {
		args := `{"text":"` + state + `"}`
		now := time.Now().UTC()
		until := now.Add(time.Minute)
		row := store.Approval{
			SessionID: claims.Session, UserID: claims.Subject, Username: "kim", RuleID: "approve-gated", SetName: "mcp-nodb",
			ArgvHash: v2Key(t, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolMCPCall, App: "echoapp", ToolName: "gated", Args: json.RawMessage(args)}),
			Lane:     "gateway", State: state, ApproverRoles: []string{"sec-approvers"}, CreatedAt: now, ExpiresAt: until,
		}
		want := "approval pending (ref "
		if state == "approved" {
			row.DecidedBy, row.DecidedByName, row.DecidedAt, row.GrantExpiresAt = ada.ID, "ada", &now, &until
			want = "gated: approved"
		}
		if row, err = app.store.Approvals().Insert(ctx, row); err != nil {
			t.Fatal(err)
		}
		if state == "pending" {
			want += row.ID
		}
		before = cs.snapshot()
		if _, res, raw := mcpCall(t, base, kimTok, "tools/call", map[string]any{"name": "echoapp__gated", "arguments": json.RawMessage(args)}); !strings.Contains(string(raw), want) {
			t.Fatalf("a call on the %s request answered %v, want %q", state, res, want)
		}
		mayMove := []string{"approvals"}
		if state == "approved" {
			mayMove = append(mayMove, "users")
			if n := cs.snapshot()["users"] - before["users"]; n != 1 {
				t.Errorf("the use of an approval read %d users, want the approver's account alone", n)
			}
		}
		assertNoRepoAccess(t, cs, "approve-gated tools/call on the "+state+" request", before, mayMove...)
	}

	// ---- phase 6: whoami ----
	//
	// whoami reads the subject cache, the catalog and overlay, the snapshot
	// and the object lists, so no repo may move. It runs before the drafting
	// phase, whose submit wakes the drafts checker.
	before = cs.snapshot()
	for _, tok := range []string{kimTok, leeTok} {
		if text, isErr, _ := callTool(t, base, tok, "straza__whoami", map[string]any{}); isErr {
			t.Fatalf("whoami = %q", text)
		}
	}
	assertNoRepoAccess(t, cs, "whoami", before)

	// ---- phase 7: the drafting tools of the built-in app ----
	//
	// A submit counts the caller's open drafts and writes its own rows, and a
	// status reads one row by id. The role check, the rates,
	// the proposer and the catalog come from memory, so `drafts` may move and
	// the other 17 must not. A submit wakes the drafts checker, whose read of
	// live state is off the request path but would land in this window, so
	// the phase holds a.configMu, which every checker tick takes first.
	seedAgent(t, app, "joe", "kim", DraftConfigRole)
	joeTok := agentSessionToken(t, app, base, "joe")
	func() {
		app.configMu.Lock()
		defer app.configMu.Unlock()
		before = cs.snapshot()
		text, isErr, sc := submit(t, base, joeTok, map[string]any{"documents": []string{draftApp("weather", "https://weather.example/mcp", "The weather.")}})
		id, _ := sc["draft"].(string)
		if isErr || id == "" {
			t.Fatalf("submit = %q", text)
		}
		if text, isErr, _ := status(t, base, joeTok, id); isErr {
			t.Fatalf("status = %q", text)
		}
		assertNoRepoAccess(t, cs, "drafting tools", before, "drafts")
	}()
}

// startNoDBUpstream is TestGatewayNoDBOnRequestPath's own MCP upstream: echo
// (plain allow), env (policy deny), gated (approve-gated). It is separate from
// startGatewayUpstream so the third tool cannot perturb TestGatewayPEP's
// exact-catalog pins.
func startNoDBUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "nodb-upstream", Version: "1.0.0"}, nil)
	type textArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "echo"},
		func(_ context.Context, _ *mcp.CallToolRequest, a textArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + a.Text}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "env", Description: "sensitive"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "top secret env"}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "gated", Description: "needs a human"},
		func(_ context.Context, _ *mcp.CallToolRequest, a textArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "gated: " + a.Text}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return s
}

// TestGatewayNoDBObjectGate extends the no-DB rule to the object gate: on a
// server that pins an object type, a call a partial role covers, a call
// through a role on every object, a refusal of an uncovered object and a
// refusal of unreadable arguments read the pinned declaration, the
// compiled covers lines and the in-memory object list only. Each object is
// listed, so no call asks the loop for a listing inside the window.
func TestGatewayNoDBObjectGate(t *testing.T) {
	t.Parallel()
	r := newGHRig(t)
	ep := ghEndpoints[0]
	before := r.cs.snapshot()
	if text, isErr := r.call(t, ep, "pam", "pr_create", `{"repo":"Strazahq/pay-api"}`, ""); isErr {
		t.Fatalf("covered call = %q", text)
	}
	if text, isErr := r.call(t, ep, "eve", "pr_create", `{"repo":"Strazahq/site"}`, ""); isErr {
		t.Fatalf("every call = %q", text)
	}
	if text, isErr := r.call(t, ep, "pam", "pr_create", `{"repo":"Strazahq/site"}`, ""); !isErr || !strings.Contains(text, "covers that repo") {
		t.Fatalf("uncovered call = %q", text)
	}
	if text, isErr := r.call(t, ghEndpoints[1], "pam", "pr_create", `{"repo":"a","repo":"b"}`, ""); !isErr || !strings.Contains(text, "a key appears twice") {
		t.Fatalf("unreadable call = %q", text)
	}
	assertNoRepoAccess(t, r.cs, "object gate", before)

	// whoami names the objects the gate admits, from the same input.
	before = r.cs.snapshot()
	for user, want := range map[string]string{
		"pam": "map[count:2 every:false names:[Strazahq/pay-api Strazahq/pay-web] type:repo]",
		"eve": "map[count:0 every:true type:repo]",
	} {
		_, isErr, sc := callTool(t, r.base, r.tokens[user], "straza__whoami", map[string]any{})
		if isErr || sc == nil {
			t.Fatalf("%s: whoami failed", user)
		}
		got := ""
		for _, raw := range sc["tools"].([]any) {
			if tl := raw.(map[string]any); tl["tool"] == "pr_create" {
				got = fmt.Sprint(tl["objects"])
			}
		}
		if got != want {
			t.Errorf("%s: pr_create objects %s, want %s", user, got, want)
		}
	}
	assertNoRepoAccess(t, r.cs, "whoami on a server that pins a type", before)
}
