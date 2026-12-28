package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The sentences a caller with access reads about a server that serves no
// tools. Each takes the server's name, and callEndText ends the answer to a
// call.
const (
	waitsText = "Straza: the MCP server %s has no stored secret yet, so its tools cannot be used. " +
		"Ask an administrator to store it in the console under MCP servers, then try again."
	pausedText = "Straza: an administrator paused the MCP server %s, so its tools cannot be used now. " +
		"Ask an administrator before you try again."
	stoppedText = "Straza: the MCP server %s is not running, so its tools cannot be used now. Try again in a few minutes. " +
		"If it stays like this, ask an administrator to look at it in the console under MCP servers."
	unreadText = "Straza: strazad could not get the tools of the MCP server %s, so they cannot be used now. Try again in a few minutes. " +
		"If it stays like this, ask an administrator to look at it in the console under MCP servers."
	callEndText = " This call did not run."
)

// gitScript is a command MCP server with the tools of startGitUpstream.
const gitScript = `
while IFS= read -r l; do
  id=$(printf '%s' "$l" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$l" in
  *'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"git","version":"1"}}}\n' "$id";;
  *'"method":"tools/list"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"git_fetch","inputSchema":{"type":"object"}},{"name":"git_push","inputSchema":{"type":"object"}},{"name":"repo_list","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true},"_meta":{"ai.straza/lists-objects":{"type":"repo"}}}]}}\n' "$id";;
  *'"name":"repo_list"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[],"structuredContent":{"objects":[{"value":"Strazahq/pay-api","id":"101"}]}}}\n' "$id";;
  *'"method":"tools/call"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"done git_push"}]}}\n' "$id";;
  *'"method":"ping"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id";;
  esac
done
`

// stopServer stops server as a replica does whose store says it is stopped.
func (r *grantRig) stopServer(t *testing.T, server string) {
	t.Helper()
	ctx := context.Background()
	row, err := r.app.store.Apps().GetByName(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.app.store.Apps().SetStatus(ctx, row.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	if err := r.app.manager.StopNamed(ctx, []string{server}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// unservedCase is one state in which a server serves no tools.
type unservedCase struct {
	name, text string
	// install installs the server and leaves it in the state, and ready
	// brings it back.
	install, ready func(t *testing.T, r *grantRig, server, host string)
}

func unservedCases() []unservedCase {
	ctx := context.Background()
	remote := func(t *testing.T, r *grantRig, server, host string) {
		t.Helper()
		r.installGitServer(t, server, host, "{fetch: git_fetch, push: git_push}")
	}
	enable := func(t *testing.T, r *grantRig, server, _ string) {
		t.Helper()
		if _, err := r.app.manager.Enable(ctx, server); err != nil {
			t.Fatal(err)
		}
	}
	install := func(t *testing.T, r *grantRig, doc string) store.App {
		t.Helper()
		mf, err := managerParse(t, doc)
		if err != nil {
			t.Fatal(err)
		}
		row, err := r.app.manager.Install(ctx, mf, store.AppSourceAPI)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	secret := func(t *testing.T, r *grantRig, server, _ string) {
		t.Helper()
		row, err := r.app.store.Apps().GetByName(ctx, server)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.app.broker.Set(ctx, row.ID, "", store.CredStatic, "not-a-real-secret"); err != nil {
			t.Fatal(err)
		}
		r.app.manager.SecretUpdated(ctx, row.ID)
	}
	// command installs a server that strazad runs as the shell script text.
	command := func(t *testing.T, r *grantRig, server, host, text string) {
		t.Helper()
		script := filepath.Join(t.TempDir(), "git.sh")
		if err := os.WriteFile(script, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		doc := secondManifest(server, "", host, "{fetch: git_fetch, push: git_push}")
		doc = strings.Replace(doc, "kind: remote\n    remote: {url: \"\"}", fmt.Sprintf("kind: command\n    command: {exec: /bin/sh, args: [%q]}", script), 1)
		install(t, r, strings.Replace(doc, `{as: header, name: Authorization, template: "Bearer {{secret}}"}`, "{as: env, name: TOKEN}", 1))
	}
	// far installs a remote server that answers status until open is set,
	// with no secret but the listing's.
	far := func(t *testing.T, r *grantRig, server, host string, status int, open *atomic.Bool) {
		t.Helper()
		up := startGitUpstream(t)
		serve := up.Config.Handler
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if !open.Load() {
				w.WriteHeader(status)
				return
			}
			serve.ServeHTTP(w, req)
		}))
		t.Cleanup(front.Close)
		row := install(t, r, secondManifest(server, front.URL, host, "{fetch: git_fetch, push: git_push}"))
		if _, err := r.app.broker.SetListing(ctx, row.ID, "not-a-real-listing-secret"); err != nil {
			t.Fatal(err)
		}
	}
	noTools := func(t *testing.T, r *grantRig, server string) {
		t.Helper()
		if v, _ := r.app.manager.View(server); v.Status != manager.StatusDegraded || len(v.Offered) != 0 {
			t.Fatalf("control: %s is %s (%s) with the tools %v, want degraded and none", server, v.Status, v.Detail, v.Offered)
		}
	}
	// opens opens a server of far and checks it again.
	opens := func(open *atomic.Bool) func(*testing.T, *grantRig, string, string) {
		return func(t *testing.T, r *grantRig, server, _ string) {
			t.Helper()
			open.Store(true)
			r.app.manager.HealthCheckOne(ctx, server)
		}
	}
	var away, refuses atomic.Bool
	var started string
	return []unservedCase{
		{"it waits for its secret", waitsText, func(t *testing.T, r *grantRig, server, host string) {
			t.Helper()
			command(t, r, server, host, gitScript)
		}, secret},
		{"it is reached over the network and has no secret", waitsText, func(t *testing.T, r *grantRig, server, host string) {
			t.Helper()
			var open atomic.Bool
			open.Store(true)
			far(t, r, server, host, http.StatusOK, &open)
			noTools(t, r, server)
		}, secret},
		{"it is away since it was installed", unreadText, func(t *testing.T, r *grantRig, server, host string) {
			t.Helper()
			far(t, r, server, host, http.StatusBadGateway, &away)
			secret(t, r, server, host)
			noTools(t, r, server)
		}, opens(&away)},
		{"it refuses the stored secret since it was installed", unreadText, func(t *testing.T, r *grantRig, server, host string) {
			t.Helper()
			far(t, r, server, host, http.StatusUnauthorized, &refuses)
			secret(t, r, server, host)
			noTools(t, r, server)
		}, opens(&refuses)},
		{"strazad starts it and it ends at once", stoppedText, func(t *testing.T, r *grantRig, server, host string) {
			t.Helper()
			started = filepath.Join(t.TempDir(), "go")
			command(t, r, server, host, fmt.Sprintf("[ -f %q ] || exit 1\n", started)+gitScript)
			secret(t, r, server, host)
			waitFor(t, server+" down", func() bool { v, _ := r.app.manager.View(server); return v.Status == manager.StatusDegraded })
			noTools(t, r, server)
		}, func(t *testing.T, _ *grantRig, _, _ string) {
			t.Helper()
			if err := os.WriteFile(started, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"an administrator paused it", pausedText, func(t *testing.T, r *grantRig, server, host string) {
			t.Helper()
			remote(t, r, server, host)
			if _, err := r.app.manager.Disable(ctx, server); err != nil {
				t.Fatal(err)
			}
		}, enable},
		{"it does not run", stoppedText, func(t *testing.T, r *grantRig, server, host string) {
			t.Helper()
			remote(t, r, server, host)
			r.stopServer(t, server)
		}, enable},
	}
}

// unservedDoor is one way to a server that serves no tools.
type unservedDoor struct {
	name string
	// call says that the answer ends with callEndText, and event is the
	// record it leaves, "" for none.
	call  bool
	event string
	send  func(t *testing.T, h *heldCall, server, host string) heldAnswer
	// stranger is what a caller without access reads, also of a server
	// that does not exist.
	stranger func(server, host string) string
}

func unservedDoors() []unservedDoor {
	noServer := func(server, _ string) string {
		return fmt.Sprintf("Straza: no MCP server named %q is in your catalog. Check the name, or ask an administrator for access to it.", server)
	}
	endpoint := func(method, params string) func(*testing.T, *heldCall, string, string) heldAnswer {
		return func(t *testing.T, h *heldCall, server, _ string) heldAnswer {
			t.Helper()
			status, out := h.r.post(t, h.s, "/mcp/"+server, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`)
			e, _ := out["error"].(map[string]any)
			text, _ := e["message"].(string)
			if e["code"] != float64(-32602) {
				t.Errorf("%s answered %v, want the code -32602", method, out)
			}
			// The mark tells a bridge to wait. Without access to the server the
			// error is the code and the sentence alone.
			var want any
			if text != noServer(server, "") {
				want = map[string]any{"notReady": true}
			}
			if !reflect.DeepEqual(e["data"], want) {
				t.Errorf("%s answered the data %v beside %q, want %v", method, e["data"], text, want)
			}
			return heldAnswer{status: status, text: text}
		}
	}
	git := func(route string) func(*testing.T, *heldCall, string, string) heldAnswer {
		return func(t *testing.T, h *heldCall, _, host string) heldAnswer {
			t.Helper()
			status, out := h.r.post(t, h.s, route, string(mustJSON(map[string]any{"upstream": host + "/Strazahq/pay-api.git", "op": "fetch"})))
			text, _ := out["error"].(string)
			if status != http.StatusNotFound || out["code"] != "not_listed" {
				t.Errorf("%s answered %d %v, want 404 not_listed", route, status, out)
			}
			return heldAnswer{status: http.StatusOK, text: text}
		}
	}
	noGit := func(_, host string) string { return fmt.Sprintf(grantNoServerMsg, host+"/Strazahq/pay-api.git") }
	return []unservedDoor{
		{"initialize on its endpoint", false, "", endpoint("initialize", `{"protocolVersion":"2025-06-18"}`), noServer},
		{"tools/list on its endpoint", false, "", endpoint("tools/list", `{}`), noServer},
		{"resources/read on its endpoint", false, "resources.read", endpoint("resources/read", `{"uri":"ui://x/y"}`), noServer},
		{"tools/call on its endpoint", true, "tool.pre", endpoint("tools/call", `{"name":"git_push","arguments":{}}`), noServer},
		{"tools/call on /mcp", true, "tool.pre", func(t *testing.T, h *heldCall, server, _ string) heldAnswer {
			t.Helper()
			return h.callWith(t, "/mcp", server+"__git_push", pushArgs(h.repo))
		}, func(server, _ string) string { return fmt.Sprintf("unknown tool %q", server+"__git_push") }},
		{"a git grant", false, "", git("/v1/grants"), noGit},
		{"the look for a git server", false, "", git("/v1/grants/resolve"), noGit},
		{"a request for a ticket", true, "", func(t *testing.T, h *heldCall, server, _ string) heldAnswer {
			t.Helper()
			return h.callWith(t, "/mcp", "straza__approval_request", fmt.Sprintf(`{"action":{"tool":"mcp.call","app":%s,"tool_name":"git_push","args":{}}}`, jsonString(server)))
		}, func(server, _ string) string { return fmt.Sprintf(nativeUnknownToolMsg, server, "git_push") }},
	}
}

// TestAServerThatIsNotReadySaysSo pins what a caller reads at every door of
// an MCP server that waits for its secret, is paused, does not run or never
// gave strazad its tools. A caller who has access to it reads which it is,
// and the deny record carries the sentence. On the server's own endpoint the
// error also carries the data notReady. A caller without access reads what a server
// that does not exist answers, byte for byte. Nobody's list on /mcp changes.
// The next call after the server is ready runs.
func TestAServerThatIsNotReadySaysSo(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{})
	const tools = "    - id: approval-tools\n      tools: [mcp.call]\n      apps: [straza]\n      effect: allow\n"
	for i, tc := range unservedCases() {
		t.Run(tc.name, func(t *testing.T) {
			server := fmt.Sprintf("rest%d", i)
			host := "https://" + server + ".example.com"
			tc.install(t, r, server, host)
			stranger := newHeldCall(t, r, "stranger-of-"+server, "ghapp", "https://github.com")
			stranger.publish(t, tools)
			for j, door := range unservedDoors() {
				t.Run(door.name, func(t *testing.T) {
					h := newHeldCall(t, r, fmt.Sprintf("caller-%d-%d", i, j), server, host)
					h.publish(t, "    - id: push\n      tools: [mcp.call]\n      apps: ["+server+"]\n      effect: allow\n"+tools)
					want := fmt.Sprintf(tc.text, server)
					if door.call {
						want += callEndText
					}
					if got := door.send(t, h, server, host); got.ran || got.status != http.StatusOK || got.text != want {
						t.Errorf("a caller with access read %+v\nwant %q", got, want)
					}
					recs := h.pushRecords(t)
					if door.event != "" && (len(recs) != 1 || recs[0]["effect"] != "deny" || recs[0]["reason"] != want || recs[0]["event"] != door.event || recs[0]["app"] != server) {
						t.Errorf("records = %v, want one deny with the sentence", recs)
					}
					for _, name := range []string{server, "nosuchserver"} {
						at := "https://" + name + ".example.com"
						if got, want := door.send(t, stranger, name, at), door.stranger(name, at); got.text != want {
							t.Errorf("a caller without access read %+v of %s\nwant %q", got, name, want)
						}
					}
					if got, want := door.send(t, h, "nosuchserver", "https://nosuchserver.example.com"), door.stranger("nosuchserver", "https://nosuchserver.example.com"); got.text != want {
						t.Errorf("a caller with access read %+v of a server that does not exist\nwant %q", got, want)
					}
				})
			}
			t.Run("tools/list on /mcp, and the call once it is ready", func(t *testing.T) {
				h := newHeldCall(t, r, fmt.Sprintf("caller-%d-list", i), server, host)
				h.publish(t, "    - id: push\n      tools: [mcp.call]\n      apps: ["+server+"]\n      effect: allow\n")
				if status, out := r.post(t, h.s, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); status != http.StatusOK || out["error"] != nil || strings.Contains(fmt.Sprint(out), server+"__") {
					t.Errorf("tools/list answered %d %v, want a list without the server", status, out)
				}
				push := recheckDoors[0]
				if got := push.send(t, h); got.ran {
					t.Fatalf("the call ran: %+v", got)
				}
				tc.ready(t, r, server, host)
				catWaitRunning(t, r.app, server)
				if err := r.app.objects.MarkDue(context.Background(), h.row.ID); err != nil {
					t.Fatal(err)
				}
				waitFor(t, server+"'s object list", func() bool { return r.app.objects.Get(h.row.ID) != nil })
				if got := push.send(t, h); !got.ran {
					t.Errorf("once the server was ready the call answered %+v, want it to run", got)
				}
			})
		})
	}
}

// TestAServerThatGoesDuringTheWait pins a held call whose server is paused or
// stopped while a person decides. The call and its one record say that, and
// not that the caller's access changed. The approval stays unused and runs
// the call once the server is back.
func TestAServerThatGoesDuringTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newGrantRig(t, grantRigOpts{})
	for i, tc := range []struct{ name, text string }{{"paused", pausedText}, {"stopped", stoppedText}} {
		for j, door := range recheckDoors {
			t.Run(tc.name+" on "+door.name, func(t *testing.T) {
				server := fmt.Sprintf("gone%d%d", i, j)
				host := "https://" + server + ".example.com"
				r.installGitServer(t, server, host, "{fetch: git_fetch, push: git_push}")
				t.Parallel() // after the install, which writes the rig's map of servers
				h := newHeldCall(t, r, server+"-user", server, host)
				id, answer := h.sendHeld(t, door)
				if tc.name == "paused" {
					if _, err := r.app.manager.Disable(ctx, server); err != nil {
						t.Fatal(err)
					}
				} else {
					r.stopServer(t, server)
				}
				h.decideAs(t, id, r.approver.ID, false)
				want := fmt.Sprintf(tc.text, server) + " The call did not run, and approval " + id + " was not used."
				if got := <-answer; got.ran || got.text != want {
					t.Fatalf("the held call answered %+v\nwant %q", got, want)
				}
				if recs := h.pushRecords(t); len(recs) != 1 || recs[0]["effect"] != "deny" || recs[0]["reason"] != want {
					t.Errorf("records = %v, want one deny with the sentence", recs)
				}
				if got := door.send(t, h); got.ran || strings.Contains(got.text, "approval") {
					t.Errorf("sent again the call answered %+v, want it refused for the server", got)
				}
				if row := r.approvalRow(t, id); row.State != "approved" || row.ConsumedAt != nil || len(h.requests(t)) != 1 {
					t.Errorf("the approval is %s used at %v among %d requests, want it alone and unused", row.State, row.ConsumedAt, len(h.requests(t)))
				}
				if _, err := r.app.manager.Enable(ctx, server); err != nil {
					t.Fatal(err)
				}
				catWaitRunning(t, r.app, server)
				if got := door.send(t, h); !got.ran || r.approvalRow(t, id).ConsumedAt == nil {
					t.Errorf("with the server back the call answered %+v, want it to run on the approval", got)
				}
			})
		}
	}
}

// TestUnservedNeedsTheAccessRowNow pins that the answer follows the server
// and the access rows as they are and not a catalog that was built before: a
// server that goes from waiting for its secret to paused says paused, and a
// caller whose access row went reads the sentence of a server that does not
// exist.
func TestUnservedNeedsTheAccessRowNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newGrantRig(t, grantRigOpts{})
	waits := unservedCases()[0]
	waits.install(t, r, "slow", "https://slow.example.com")
	h := newHeldCall(t, r, "slowcaller", "slow", "https://slow.example.com")
	h.publish(t, askRule("push", "tools: [mcp.call]\n      apps: [slow]", "approve", h.block("roles: [git-approvers]", policy.ClassHold)))
	push := recheckDoors[1]
	step := func(when, want string) {
		t.Helper()
		if got := push.send(t, h); got.text != want {
			t.Errorf("%s the call answered %+v\nwant %q", when, got, want)
		}
	}
	step("while it waits", fmt.Sprintf(waitsText, "slow")+callEndText)
	if _, err := r.app.manager.Disable(ctx, "slow"); err != nil {
		t.Fatal(err)
	}
	step("once it is paused", fmt.Sprintf(pausedText, "slow")+callEndText)
	// A publish fills the access rows from the state it read, and a refresh
	// from the store's rows. Both name the git upstream of a paused server.
	for name, fill := range map[string]func(context.Context) error{"a publish": r.app.converge, "a refresh": r.app.refreshBindings} {
		if err := fill(ctx); err != nil {
			t.Fatal(err)
		}
		step("after "+name, fmt.Sprintf(pausedText, "slow")+callEndText)
		_, status, text := r.app.resolveGit(policy.Subject{Roles: []string{h.role.Name}}, "https://slow.example.com/Strazahq/pay-api.git")
		if want := fmt.Sprintf(pausedText, "slow"); status != http.StatusNotFound || text != want {
			t.Errorf("after %s the git door answered %d %q\nwant 404 %q", name, status, text, want)
		}
	}
	rows, err := r.app.store.ToolBindings().ListByRole(ctx, h.role.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("access rows = %v, %v", rows, err)
	}
	if err := r.app.store.ToolBindings().Delete(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := r.app.refreshBindings(ctx); err != nil {
		t.Fatal(err)
	}
	step("without the access row", notInCatalogMsg("slow"))
	if n := len(h.requests(t)); n != 0 {
		t.Errorf("the calls opened %d requests, want none", n)
	}
}
