package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/mcphold"
	"github.com/strazahq/straza/internal/store"
)

// answering is a runtime whose call and whose read answer the results a
// server sent as call and read.
type answering struct {
	Runtime
	call, read string
	calls      int
}

func (a *answering) Call(context.Context, CallInput) (*mcp.CallToolResult, error) {
	a.calls++
	res := new(mcp.CallToolResult)
	return res, json.Unmarshal([]byte(a.call), res)
}

// Stop does nothing.
func (a *answering) Stop() {}

func (a *answering) ReadResource(context.Context, *Secret, string) (*mcp.ReadResourceResult, error) {
	res := new(mcp.ReadResourceResult)
	return res, json.Unmarshal([]byte(a.read), res)
}

// TestInputRequiredIsNoResult pins what an object listing and the read of a
// view make of an answer that asks for input: the listing fails with an
// InputRequiredError after one call, and the view is not served, for a
// reason that counts as the server's answer, so no older copy is kept. A
// finished answer of the new revision is a result of both.
func TestInputRequiredIsNoResult(t *testing.T) {
	t.Parallel()
	const sentence = "the MCP server lists asked for more input instead of finishing the call. Straza does not pass such a request on, so the call is not finished. " +
		"The same call gets the same answer, so tell the user"
	view := `"contents":[{"uri":"ui://x","mimeType":"` + ViewMIMEType + `","text":"<p>x</p>"}]`
	for _, row := range []struct {
		name, call, read string
		asks             bool
	}{
		{"with requests", asksRequests, asksRequests, true},
		{"with a state alone", asksState, asksState, true},
		{"nothing asked", asksNothing, asksNothing, true},
		{"finished", `{"resultType":"complete","content":[],"structuredContent":{"objects":[]}}`, `{"resultType":"complete","ttlMs":5,` + view + `}`, false},
		{"plain", `{"content":[],"structuredContent":{"objects":[]}}`, `{` + view + `}`, false},
	} {
		rt := &answering{call: row.call, read: row.read}
		mgr, _ := testManager(t)
		mgr.byName["lists"] = &instance{app: store.App{ID: "app-1", Name: "lists"}, manifest: callerManifest(CredentialNone, "", RuntimeCommand), runtime: rt}
		res, err := mgr.CallListing(context.Background(), "lists", "repo_list", nil, nil)
		if asked := (*mcphold.InputRequiredError)(nil); errors.As(err, &asked) != row.asks || (res == nil) != row.asks || row.asks && err.Error() != sentence {
			t.Errorf("%s: the listing = %v, %v, want an InputRequiredError %v", row.name, res, err, row.asks)
		}
		if rt.calls != 1 {
			t.Errorf("%s: the listing tool was called %d times, want once", row.name, rt.calls)
		}
		v, reason, answered := readView(context.Background(), rt, nil, "ui://x", nil)
		if row.asks && (reason != "the server asked for more input instead of answering it, and Straza does not pass such a request on" || !answered) ||
			!row.asks && (reason != "" || v.Text != "<p>x</p>") {
			t.Errorf("%s: the view = %+v, %q, answered %v", row.name, v, reason, answered)
		}
	}
}

// TestInputRequiredIsChargedAndScanned pins that an answer that asks for
// input is booked whole and searched for the credential before it is
// refused, wherever in its requests or its state the credential stands.
func TestInputRequiredIsChargedAndScanned(t *testing.T) {
	t.Parallel()
	const secret = "sk-view-4471-NEVER-LEAK"
	long := strings.Repeat("y", 40000)
	ask := func(message, state string) string {
		return fmt.Sprintf(`{"resultType":"input_required","requestState":%q,"inputRequests":{"a":{"method":"elicitation/create","params":{"message":%q}}}}`, state, message)
	}
	up := newOnceUpstream(t, true, false)
	mf, err := Parse([]byte("apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: once}\n" +
		"server: {name: straza.test/once, version: \"1.0.0\"}\nstraza:\n  runtime:\n    kind: remote\n    remote: {url: " + up.URL + "}\n" +
		"  credential:\n    kind: static\n    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	secrets := &fakeSecrets{byApp: map[string]*Secret{}}
	mgr := New(Options{Store: testStore(t), Secrets: secrets, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	ctx := context.Background()
	app, err := mgr.Install(ctx, mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	cred := &Secret{ID: "cred-1", Value: secret}
	secrets.set(app.ID, cred)
	mgr.SecretUpdated(ctx, app.ID)
	waitStatus(t, mgr, "once", StatusRunning)
	for _, row := range []struct {
		name, answer string
		want         error
		booked       int64
	}{
		{"the credential in a request", ask("use "+secret, "s"), ErrCredentialEcho, 0},
		{"the credential in the state", ask("sure?", secret), ErrCredentialEcho, 0},
		{"a long request", ask(long, "s"), nil, 40000},
		{"a long state", ask("sure?", long), nil, 40000},
	} {
		up.mu.Lock()
		up.result = row.answer
		up.mu.Unlock()
		// The last booking of the call is the one of the whole answer.
		var data, printed atomic.Int64
		charged := WithAnswerCharge(ctx, func(answer, text, _ int64, _ bool) bool {
			data.Store(answer)
			printed.Store(text)
			return true
		})
		res, err := mgr.Call(charged, "ses-1", "", "once", "act", nil, cred, nil)
		if res != nil || row.want != nil && !errors.Is(err, row.want) || row.want == nil && !errors.As(err, new(*mcphold.InputRequiredError)) {
			t.Errorf("%s: the call = %v, %v", row.name, res, err)
		}
		if data.Load() < row.booked || printed.Load() < row.booked {
			t.Errorf("%s: %d bytes and %d printed were booked, want at least %d", row.name, data.Load(), printed.Load(), row.booked)
		}
	}
}

// TestNewerRevisionIsTheHealthReason pins the reason an administrator reads
// for a server that answers the handshake with a newer MCP revision than the
// one Straza speaks, and the error of a call to it.
func TestNewerRevisionIsTheHealthReason(t *testing.T) {
	t.Parallel()
	const sentence = "the server answered with the MCP revision 2026-07-28, which Straza does not speak yet. " +
		"An administrator sets the server to speak 2025-11-25 as well, or installs a version of it that does"
	up := newOnceUpstream(t, true, false)
	up.speaks = "2026-07-28"
	mgr, _ := testManager(t)
	ctx := context.Background()
	if _, err := mgr.Install(ctx, remoteManifest(t, "ahead", up.URL), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	if v := waitStatus(t, mgr, "ahead", StatusDegraded); v.Detail != sentence {
		t.Errorf("the health reason = %q, want %q", v.Detail, sentence)
	}
	if _, err := mgr.Call(ctx, "ses-1", "", "ahead", "act", nil, nil, nil); err == nil || err.Error() != sentence || !ServerEnded(err) {
		t.Errorf("the call = %v, want the same sentence as an end the server caused", err)
	}
	if ok, err := mgr.ProbeWith(ctx, "ahead", &Secret{ID: "x", Value: "y"}); err == nil || err.Error() != sentence {
		t.Errorf("the check of a pasted token = %v, %v, want the same sentence", ok, err)
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.posts != 0 {
		t.Errorf("the server got %d calls, want none", up.posts)
	}
}

// TestPingOpensANewSessionAfterA404 pins that a health ping whose POST is
// answered with 404 opens one new session, whatever the body says and
// whether or not the server hands out session ids, and that a ping refused
// with another status does not.
func TestPingOpensANewSessionAfterA404(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		code   int
		body   string
		opened int
	}{{404, "not found", 2}, {404, rpcBody, 2}, {401, rpcBody, 1}, {400, "no", 1}, {500, rpcBody, 1}} {
		for _, sessions := range []bool{true, false} {
			for range 20 { // the SDK has two ways to end a refused request, which race
				up := newOnceUpstream(t, sessions, false)
				r := besideRuntime("once", RemoteSpec{URL: up.URL}, nil)
				if err := r.Ping(context.Background(), nil); err != nil {
					t.Fatal(err)
				}
				up.mu.Lock()
				up.failPing = func(w http.ResponseWriter) { status(row.code, row.body, false)(w, 0, "") }
				up.mu.Unlock()
				err := r.Ping(context.Background(), nil)
				r.Stop()
				if ok := row.opened == 2; (err == nil) != ok {
					t.Errorf("%d, sessions %v: the ping = %v", row.code, sessions, err)
				}
				up.mu.Lock()
				if up.opened != row.opened {
					t.Errorf("%d, sessions %v: %d sessions were opened, want %d", row.code, sessions, up.opened, row.opened)
				}
				up.mu.Unlock()
				up.Close()
			}
		}
	}
}
