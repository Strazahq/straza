package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// svcTokenAddr is a token address on loopback for the gateway tests of a
// server's own token. It answers after delay and after gate is closed when
// one is set, issues a token per request or refuses with a 400 whose
// description quotes the assertion it got and leak, and keeps every token
// and assertion it saw.
type svcTokenAddr struct {
	*httptest.Server
	mu    sync.Mutex
	asked int
	seen  []string
	gate  chan struct{}
}

func startSvcTokenAddr(t *testing.T, delay time.Duration, refuse bool, leak string) *svcTokenAddr {
	t.Helper()
	a := &svcTokenAddr{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		assertion := r.PostForm.Get("assertion")
		a.mu.Lock()
		a.asked++
		n := a.asked
		if assertion != "" {
			a.seen = append(a.seen, assertion)
		}
		gate := a.gate
		a.mu.Unlock()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(delay):
		}
		if gate != nil {
			select {
			case <-r.Context().Done():
				return
			case <-gate:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if refuse {
			body, _ := json.Marshal(map[string]string{"error": "invalid_client", "error_description": "the assertion " + assertion + " and " + leak})
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(body)
			return
		}
		tok := fmt.Sprintf("svc-token-%d-of-%s", n, strings.TrimPrefix(a.URL, "http://"))
		a.mu.Lock()
		a.seen = append(a.seen, tok)
		a.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, tok)
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *svcTokenAddr) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked
}

func (a *svcTokenAddr) secrets() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.seen...)
}

// svcDoc is the App document of the rest server name at base whose
// credential kind is service_token with grant at tokenURL, and whose call
// time is timeout seconds, or the default for 0.
func svcDoc(name, base, tokenURL, grant string, timeout int) string {
	limits := ""
	if timeout > 0 {
		limits = fmt.Sprintf("\n  limits: {timeoutSeconds: %d}", timeout)
	}
	return fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: %s}
server: {name: straza.test/%s, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: %q
      tools:
        - {name: list_pets, access: read, description: List the pets., request: {method: GET, path: /pets}}
        - {name: get_denied, access: read, description: Get what the token may not read., request: {method: GET, path: /denied}}
        - {name: get_echo, access: read, description: Get what the API was sent., request: {method: GET, path: /echo}}
        - {name: get_slow, access: read, description: Get from a slow API., request: {method: GET, path: /slow}}
        - {name: get_blocked, access: read, description: Get what policy denies., request: {method: GET, path: /blocked}}
        - {name: get_held, access: read, description: Get what needs an approval., request: {method: GET, path: /held}}
  credential:
    kind: service_token
    serviceToken: {grant: %s, tokenUrl: %q, clientId: c1}%s
`, name, name, base, grant, tokenURL, limits)
}

// TestGatewayServiceToken pins the gateway's credential step for a rest
// server that gets its own token, against token addresses and an API on
// loopback. A call that policy denies, that waits for an approval or whose
// session was revoked after the decision fetches nothing. A token address
// that refuses leaves exactly one deny record under the allowing rule with
// the refusal as its reason and no credential fields, and no outcome
// record, on /mcp and on a server endpoint alike. A token got leaves the
// allow record with the stored row and the source shared. A 401 of the API
// is credential_rejected, an echo of the token is withheld, the token step
// and the call share the call's time, and a step that used it all leaves
// one deny record and sends nothing. No record, answer or log line holds
// the secret, a token, an assertion or the token address's description.
func TestGatewayServiceToken(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = log }})
	ctx := context.Background()
	kim := seedGatewayUser(t, app, "kim", "dev")
	approver := seedApprover(t, app, "ada", "sec-approvers")

	var mu sync.Mutex
	hits := map[string]int{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		mu.Lock()
		hits[server]++
		mu.Unlock()
		switch path {
		case "pets":
			_, _ = io.WriteString(w, `[{"id":1,"name":"Rex"}]`)
		case "denied":
			w.WriteHeader(http.StatusUnauthorized)
		case "echo":
			_, _ = io.WriteString(w, "you sent "+r.Header.Get("Authorization"))
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			_, _ = io.WriteString(w, "late")
		default:
			_, _ = io.WriteString(w, "fine")
		}
	}))
	t.Cleanup(api.Close)
	apiHits := func(server string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[server]
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	keyBody := strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(keyPEM), "-----BEGIN PRIVATE KEY-----"), "-----END PRIVATE KEY-----")), "")
	const clientSecret = "the client secret of svc"

	good := startSvcTokenAddr(t, 0, false, "")
	refusing := startSvcTokenAddr(t, 0, true, keyBody)
	slow := startSvcTokenAddr(t, 2*time.Second, false, "")
	slower := startSvcTokenAddr(t, 1500*time.Millisecond, false, "")
	gated := startSvcTokenAddr(t, 0, false, "")
	gate := make(chan struct{})
	gated.mu.Lock()
	gated.gate = gate
	gated.mu.Unlock()
	creds := map[string]store.Credential{}
	install := func(name string, addr *svcTokenAddr, grant, secret string, timeout int) {
		t.Helper()
		mf, err := managerParse(t, svcDoc(name, api.URL+"/"+name, addr.URL+"/token", grant, timeout))
		if err != nil {
			t.Fatal(err)
		}
		row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
		if err != nil {
			t.Fatal(err)
		}
		if creds[name], err = app.broker.Set(ctx, row.ID, "", store.CredServiceToken, secret); err != nil {
			t.Fatal(err)
		}
		app.manager.SecretUpdated(ctx, row.ID)
		catReach(t, app, "dev", row, `["*"]`)
		catWaitRunning(t, app, name)
	}
	install("svc", good, "secret", clientSecret, 0)
	install("svc-refused", refusing, "assertion", keyPEM, 0)
	install("svc-endpoint", refusing, "assertion", keyPEM, 0)
	install("svc-time", slow, "secret", clientSecret, 3)
	install("svc-short", slower, "secret", clientSecret, 1)
	install("svc-pub", gated, "secret", clientSecret, 0)
	if _, err := app.store.Policies().Create(ctx, store.PolicySet{Name: "svc-policy", Status: "active", YAMLSource: `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: svc-policy}
spec:
  match: {roles: [dev]}
  rules:
    - id: svc-deny
      tools: [mcp.call]
      apps: [svc]
      toolNames: {deny: ["get_blocked"]}
      effect: deny
      reason: "get_blocked is denied for role dev"
    - id: svc-hold
      tools: [mcp.call]
      apps: [svc]
      toolNames: {allow: ["get_held"]}
      effect: allow
      mode: approve
      approve: {roles: [sec-approvers], timeoutSeconds: 60}
    - id: svc-allow
      tools: [mcp.call]
      apps: [svc, svc-refused, svc-endpoint, svc-time, svc-short, svc-pub]
      toolNames: {allow: ["list_pets", "get_denied", "get_echo", "get_slow"]}
      effect: allow
`}); err != nil {
		t.Fatal(err)
	}
	catRecompile(t, app)
	tok, sid := gatewaySession(t, base, "kim")

	var answers []string
	call := func(tok, server, tool string) (int, map[string]any, string) {
		t.Helper()
		code, res, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": server + "__" + tool, "arguments": map[string]any{}})
		answers = append(answers, string(raw))
		return code, res, string(raw)
	}
	rpcMessage := func(res map[string]any) string {
		e, _ := res["error"].(map[string]any)
		msg, _ := e["message"].(string)
		return msg
	}
	resultText := func(res map[string]any) string {
		result, _ := res["result"].(map[string]any)
		blocks, _ := result["content"].([]any)
		var texts []string
		for _, b := range blocks {
			block, _ := b.(map[string]any)
			text, _ := block["text"].(string)
			texts = append(texts, text)
		}
		return strings.Join(texts, "\n")
	}
	of := func(server, tool string) func(map[string]any) bool {
		return func(d map[string]any) bool { return d["app"] == server && d["toolName"] == tool }
	}
	svcOnly := func(sel func(map[string]any) bool) func(map[string]any) bool {
		return func(d map[string]any) bool { return d["app"] == "svc" && sel(d) }
	}
	// pending answers the id of the one pending approval, once it is open.
	pending := func() string {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if open, _ := app.approval.List(ctx, "pending"); len(open) == 1 {
				return open[0].ID
			}
		}
		t.Fatal("the held call opened no pending approval")
		return ""
	}
	// refusedRecord fails unless rec is the one deny record of a call that
	// the allowing rule admitted and the credential step refused.
	refusedRecord := func(rec map[string]any, session, server, tool, reason string) {
		t.Helper()
		want := map[string]any{"effect": "deny", "ruleId": "svc-allow", "setName": "svc-policy", "user": kim.ID, "session": session,
			"app": server, "toolName": tool, "reason": reason}
		for k, v := range want {
			if rec[k] != v {
				t.Errorf("record %s = %v, want %v", k, rec[k], v)
			}
		}
		for _, k := range []string{"credentialId", "credentialSource", "credentialOwner", "outcome"} {
			if v, has := rec[k]; has {
				t.Errorf("the refused record carries %s = %v", k, v)
			}
		}
	}

	t.Run("policy denies the tool", func(t *testing.T) {
		_, _, raw := call(tok, "svc", "get_blocked")
		if !strings.Contains(raw, "get_blocked is denied for role dev") {
			t.Fatalf("the agent read %s, want the policy's reason", raw)
		}
		rec := awaitMCPRecords(t, app, 1, of("svc", "get_blocked"))[0]
		if rec["effect"] != "deny" || rec["ruleId"] != "svc-deny" {
			t.Errorf("record = %v, want the deny of svc-deny", rec)
		}
		if n := good.count(); n != 0 {
			t.Errorf("the token address got %d requests, want 0", n)
		}
	})

	t.Run("an approval hold that is pending", func(t *testing.T) {
		answer := make(chan string, 1)
		go func() {
			_, _, raw := call(tok, "svc", "get_held")
			answer <- raw
		}()
		id := pending()
		awaitMCPRecords(t, app, 0, of("svc", "get_held"))
		if n := good.count(); n != 0 {
			t.Errorf("a pending hold made %d token requests, want 0", n)
		}
		if _, err := app.approval.Decide(ctx, id, "denied", approver.ID, "console", "", ""); err != nil {
			t.Fatal(err)
		}
		if raw := <-answer; !strings.Contains(raw, "Straza: approval denied by ada (ref "+id+")") {
			t.Fatalf("the held call answered %s, want the denial", raw)
		}
		rec := awaitMCPRecords(t, app, 1, of("svc", "get_held"))[0]
		if rec["effect"] != "deny" || rec["ruleId"] != "svc-hold" || rec["reason"] != "Straza: approval denied by ada (ref "+id+")" {
			t.Errorf("record = %v, want the hold's deny", rec)
		}
		if n := good.count(); n != 0 {
			t.Errorf("a denied hold made %d token requests, want 0", n)
		}
	})

	t.Run("the session revoked after the decision", func(t *testing.T) {
		tok2, sid2 := gatewaySession(t, base, "kim")
		type answered struct {
			code int
			res  map[string]any
		}
		answer := make(chan answered, 1)
		go func() {
			code, res, _ := call(tok2, "svc", "get_held")
			answer <- answered{code, res}
		}()
		id := pending()
		app.refuseLocally([]string{sid2})
		if _, err := app.approval.Decide(ctx, id, "approved", approver.ID, "console", "", ""); err != nil {
			t.Fatal(err)
		}
		if got := <-answer; got.code != http.StatusForbidden || got.res["error"] != revokedSessionMsg {
			t.Fatalf("the call answered %d %v, want 403 %q", got.code, got.res, revokedSessionMsg)
		}
		rec := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["session"] == sid2 })[0]
		if rec["effect"] != "deny" || rec["ruleId"] != "svc-hold" || rec["reason"] != revokedSessionMsg || rec["toolName"] != "get_held" {
			t.Errorf("record = %v, want refuseBlocked's deny", rec)
		}
		if n := good.count(); n != 0 {
			t.Errorf("a revoked session made %d token requests, want 0", n)
		}
	})

	const refused = "the token address of %[1]s refused the request for a token with HTTP 400 and the code invalid_client. " +
		"Tell the user, so that an administrator reads the cause with strazactl apps logs %[1]s"
	t.Run("the token address refuses, then the key pauses", func(t *testing.T) {
		// The second call follows at once, inside the key's pause of 1 second.
		_, first, raw1 := call(tok, "svc-refused", "list_pets")
		_, second, raw2 := call(tok, "svc-refused", "list_pets")
		reason := fmt.Sprintf(refused, "svc-refused")
		paused := reason + ". Straza asks the token address again in 1 second"
		if got := rpcMessage(first); got != "Straza: the call was not sent to the MCP server svc-refused: "+reason+"." {
			t.Fatalf("the agent read %s\nwant the refusal %q", raw1, reason)
		}
		if got := rpcMessage(second); got != "Straza: the call was not sent to the MCP server svc-refused: "+paused+"." {
			t.Fatalf("the agent read %s\nwant the paused refusal %q", raw2, paused)
		}
		recs := awaitMCPRecords(t, app, 2, func(d map[string]any) bool { return d["app"] == "svc-refused" })
		refusedRecord(recs[0], sid, "svc-refused", "list_pets", reason)
		refusedRecord(recs[1], sid, "svc-refused", "list_pets", paused)
		if n := refusing.count(); n != 1 {
			t.Errorf("the token address got %d requests, want 1", n)
		}
	})

	t.Run("a publish between the token and the call", func(t *testing.T) {
		answer := make(chan map[string]any, 1)
		go func() {
			_, res, _ := call(tok, "svc-pub", "list_pets")
			answer <- res
		}()
		for deadline := time.Now().Add(10 * time.Second); gated.count() == 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the call never asked the token address")
			}
		}
		// The token request waits while the server is published again, so
		// the token comes from the cache of the runtime that stopped.
		mf, err := managerParse(t, svcDoc("svc-pub", api.URL+"/svc-pub", gated.URL+"/token", "secret", 20))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.manager.Install(ctx, mf, store.AppSourceAPI); err != nil {
			t.Fatal(err)
		}
		close(gate)
		res := <-answer
		const want = "Straza: the call to the MCP server svc-pub failed: svc-pub was published again while this call waited for its token, so the call was not sent. " +
			"Try the call once more in a minute. If it fails again, tell the user."
		if got := rpcMessage(res); got != want {
			t.Fatalf("the agent read %v\nwant %q", res, want)
		}
		allow := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["app"] == "svc-pub" && d["effect"] == "allow" })[0]
		if allow["credentialId"] != creds["svc-pub"].ID || allow["credentialSource"] != "shared" {
			t.Errorf("the allow record = %v, want the stored row and the source shared", allow)
		}
		out := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["app"] == "svc-pub" && d["outcome"] != nil })[0]
		if out["outcome"] != "error" || out["errorClass"] != "not_running" {
			t.Errorf("the outcome record = %v, want error with not_running", out)
		}
		if n := apiHits("svc-pub"); n != 0 {
			t.Errorf("the API got %d requests, want 0", n)
		}
	})

	t.Run("the same on a server endpoint", func(t *testing.T) {
		code, res, raw := mcpPost(t, base+"/mcp/svc-endpoint", tok, "tools/call", map[string]any{"name": "list_pets", "arguments": map[string]any{}})
		answers = append(answers, string(raw))
		reason := fmt.Sprintf(refused, "svc-endpoint")
		result, _ := res["result"].(map[string]any)
		if code != http.StatusOK || result["isError"] != true || resultText(res) != "Straza: "+reason {
			t.Fatalf("the endpoint answered %d %s\nwant the tool result %q", code, raw, "Straza: "+reason)
		}
		recs := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["app"] == "svc-endpoint" })
		refusedRecord(recs[0], sid, "svc-endpoint", "list_pets", reason)
	})

	t.Run("a token got", func(t *testing.T) {
		_, res, raw := call(tok, "svc", "list_pets")
		if got := resultText(res); got != `[{"id":1,"name":"Rex"}]` {
			t.Fatalf("the agent read %s, want the pets", raw)
		}
		allow := awaitMCPRecords(t, app, 1, svcOnly(isAllow("list_pets")))[0]
		if allow["app"] != "svc" || allow["credentialId"] != creds["svc"].ID || allow["credentialSource"] != "shared" {
			t.Errorf("the allow record = %v, want the stored row %s and the source shared", allow, creds["svc"].ID)
		}
		_, ids := auditRecordsOf(t, app, "straza.audit.mcp", svcOnly(isAllow("list_pets")))
		out := awaitMCPRecords(t, app, 1, svcOnly(isOutcome("list_pets")))[0]
		checkOutcomeRecord(t, "a token got", allow, out, ids[0], "ok", "", 200)
		if n := good.count(); n != 1 {
			t.Errorf("the token address got %d requests, want 1", n)
		}
	})

	t.Run("the API answers 401", func(t *testing.T) {
		_, res, raw := call(tok, "svc", "get_denied")
		want := "Straza: the MCP server svc refused the credential Straza sent with the call (HTTP 401 Unauthorized), so the call did not run. " +
			"Tell the user, so that an administrator sets a working credential with strazactl apps secret set svc."
		if got := rpcMessage(res); got != want {
			t.Fatalf("the agent read %s\nwant %q", raw, want)
		}
		allow := awaitMCPRecords(t, app, 1, svcOnly(isAllow("get_denied")))[0]
		_, ids := auditRecordsOf(t, app, "straza.audit.mcp", svcOnly(isAllow("get_denied")))
		out := awaitMCPRecords(t, app, 1, svcOnly(isOutcome("get_denied")))[0]
		checkOutcomeRecord(t, "a 401", allow, out, ids[0], "error", "credential_rejected", 401)
	})

	t.Run("the API echoes the token", func(t *testing.T) {
		_, res, raw := call(tok, "svc", "get_echo")
		if got := resultText(res); got != fmt.Sprintf(credentialEchoMsg, "get_echo", "svc") {
			t.Fatalf("the agent read %s, want the withheld reply", raw)
		}
		allow := awaitMCPRecords(t, app, 1, svcOnly(isAllow("get_echo")))[0]
		_, ids := auditRecordsOf(t, app, "straza.audit.mcp", svcOnly(isAllow("get_echo")))
		out := awaitMCPRecords(t, app, 1, svcOnly(isOutcome("get_echo")))[0]
		checkOutcomeRecord(t, "an echo", allow, out, ids[0], "error", "reply_withheld", 0)
	})

	t.Run("time shared", func(t *testing.T) {
		start := time.Now()
		_, res, raw := call(tok, "svc-time", "get_slow")
		took := time.Since(start)
		want := "Straza: the MCP server svc-time did not answer within 3s. The tool get_slow only reads, so you can call it once more."
		if got := rpcMessage(res); got != want || took < 2800*time.Millisecond || took > 3900*time.Millisecond {
			t.Fatalf("the call ended after %v with %s\nwant about 3s with %q", took, raw, want)
		}
		out := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["app"] == "svc-time" && d["outcome"] != nil })[0]
		if out["outcome"] != "timeout" {
			t.Errorf("the outcome record = %v, want timeout", out)
		}
	})

	t.Run("no time left", func(t *testing.T) {
		start := time.Now()
		_, res, raw := call(tok, "svc-short", "list_pets")
		took := time.Since(start)
		reason := "getting the credential of svc-short took the call's whole time of 1s, so there was none left to send it. Try the call once more"
		if got := rpcMessage(res); got != "Straza: the call was not sent to the MCP server svc-short: "+reason+"." || took > 1800*time.Millisecond {
			t.Fatalf("the call ended after %v with %s\nwant the refusal %q", took, raw, reason)
		}
		recs := awaitMCPRecords(t, app, 1, func(d map[string]any) bool { return d["app"] == "svc-short" })
		refusedRecord(recs[0], sid, "svc-short", "list_pets", reason)
		if n := apiHits("svc-short"); n != 0 {
			t.Errorf("the API got %d requests, want 0", n)
		}
	})

	t.Run("no secret anywhere", func(t *testing.T) {
		values := append([]string{clientSecret, keyBody[:64], keyBody[len(keyBody)-64:]}, good.secrets()...)
		for _, a := range []*svcTokenAddr{refusing, slow, slower} {
			values = append(values, a.secrets()...)
		}
		records := fmt.Sprint(outboxDataFor(t, app, "straza.audit.mcp"))
		everything := map[string]string{"the records": records, "the answers": strings.Join(answers, "\n"), "the log": logs.String()}
		for where, text := range everything {
			for _, v := range values {
				if strings.Contains(text, v) {
					t.Errorf("%s hold %.40q", where, v)
				}
			}
		}
	})
}
