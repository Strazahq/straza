package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// secretScript is an MCP server in sh whose tool ping writes the secret its
// process was started with to $OUT. Once its input ends it lives for
// $LINGER seconds more, as a server that takes its time to stop.
const secretScript = `
while IFS= read -r l; do
  id=$(printf '%s' "$l" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$l" in
  *'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"proc","version":"1"}}}\n' "$id";;
  *'"method":"tools/list"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"ping","inputSchema":{"type":"object"}}]}}\n' "$id";;
  *'"method":"tools/call"'*) printf '%s' "$TOKEN" > "$OUT"; printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"ok"}]}}\n' "$id";;
  *'"method":"ping"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id";;
  esac
done
sleep "$LINGER"
`

const firstSecret, secondSecret = "the first words", "the second words"

// secretProc is a strazad with the command server proc, which runs on
// firstSecret, and an administrator's bearer.
type secretProc struct {
	*App
	base, bearer, out string
	fs                *loadFaultStore
	logs              *syncBuffer
	row               store.App
}

// newSecretProc boots strazad and installs proc, whose process lives for
// linger seconds once it is told to stop.
func newSecretProc(t *testing.T, linger int) *secretProc {
	t.Helper()
	log, buf := captureLogger()
	app, base, fs := testAppLoadFault(t, log)
	seedGatewayUser(t, app, "kim", AdminRole)
	dir := t.TempDir()
	p := &secretProc{App: app, base: base, bearer: loginDeviceFlow(t, base, "kim", "hunter2!"), out: filepath.Join(dir, "out"), fs: fs, logs: buf}
	script := filepath.Join(dir, "proc.sh")
	if err := os.WriteFile(script, []byte(secretScript), 0o600); err != nil {
		t.Fatal(err)
	}
	mf, err := managerParse(t, fmt.Sprintf(`
apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: proc}
server: {name: straza.test/proc, version: "1.0.0"}
straza:
  runtime:
    kind: command
    command: {exec: /bin/sh, args: [%q], env: [{name: OUT, value: %q}, {name: LINGER, value: "%d"}]}
  credential: {kind: static, inject: {as: env, name: TOKEN}}
`, script, p.out, linger))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if p.row, err = app.manager.Install(ctx, mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	if _, err := app.broker.Set(ctx, p.row.ID, "", store.CredStatic, firstSecret); err != nil {
		t.Fatal(err)
	}
	app.manager.SecretUpdated(ctx, p.row.ID)
	catWaitRunning(t, app, "proc")
	if got := p.holds(); got != firstSecret {
		t.Fatalf("the process answers with %q, want its first secret", got)
	}
	return p
}

// holds makes one call and answers the secret the process ran it with, or
// why the call was refused.
func (p *secretProc) holds() string {
	ctx := context.Background()
	_ = os.Remove(p.out)
	res, err := p.manager.Credential(ctx, "proc", manager.Caller{UserID: "u-kim", User: "kim"})
	if err != nil {
		return "refused: " + err.Error()
	}
	if _, err := p.manager.Call(ctx, "ses-1", "", "proc", "ping", json.RawMessage(`{}`), res.Secret, nil); err != nil {
		return "failed: " + err.Error()
	}
	raw, err := os.ReadFile(p.out)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

// waitHolds waits for a process that runs on want.
func (p *secretProc) waitHolds(t *testing.T, want string) {
	t.Helper()
	got := ""
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got = p.holds(); got == want {
			return
		}
	}
	t.Fatalf("the process answers with %q, want %q\n%s", got, want, p.logs.String())
}

// send changes the server's own secret through its route: to value, or away
// when value is empty.
func (p *secretProc) send(t *testing.T, value string) (int, string) {
	t.Helper()
	method, body := "DELETE", []byte(nil)
	if value != "" {
		method, body = "POST", mustJSONBytes(t, map[string]string{"value": value})
	}
	code, answer, _ := adminBytes(t, method, p.base+"/v1/admin/apps/proc/secrets", p.bearer, "application/json", body)
	return code, string(answer)
}

func mustJSONBytes(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// secretWrites answers how many audit records and how many events for the
// other replicas since holds of a change of a secret.
func secretWrites(since func(string, func(map[string]any) bool) []map[string]any) (records, events int) {
	records = len(since("straza.audit.admin", func(d map[string]any) bool {
		return d["action"] == "apps.secret.set" || d["action"] == "apps.secret.remove"
	}))
	events = len(since("straza.apps.updated", func(d map[string]any) bool { return d["change"] == "secret" && d["app"] == "proc" }))
	return records, events
}

// TestSecretRoutesTellTheOtherReplicasFirst: the routes that set and remove
// a secret write their one record and send their one event before they wait
// for the old process to end, and the answer comes once it did. The new
// process runs on the new secret, and a server without one runs no call.
func TestSecretRoutesTellTheOtherReplicasFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value string
		code        int
	}{
		{"a secret set again", secondSecret, http.StatusCreated},
		{"a secret removed", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newSecretProc(t, 3)
			since := outboxSince(t, p.App)
			answered := make(chan int, 1)
			go func() {
				code, _ := p.send(t, tc.value)
				answered <- code
			}()
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if records, events := secretWrites(since); records == 1 && events == 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the route wrote no record and no event")
				}
			}
			select {
			case code := <-answered:
				t.Errorf("the route answered %d before its record and its event were seen, want them while the old process ends", code)
			default:
				if code := <-answered; code != tc.code {
					t.Errorf("the route answered %d, want %d", code, tc.code)
				}
			}
			if tc.value != "" {
				p.waitHolds(t, tc.value)
			} else if v, _ := p.manager.View("proc"); v.Status != manager.StatusPending || !strings.HasPrefix(p.holds(), "refused: ") {
				t.Errorf("the server is %s and answers %q, want pending and a refusal", v.Status, p.holds())
			}
			if records, events := secretWrites(since); records != 1 || events != 1 {
				t.Errorf("the change left %d records and %d events, want one of each", records, events)
			}
		})
	}
}

// TestSecretEventBeforeTheBound: a change whose old process outlives the
// bound of an admin write still leaves its record and its event, and the
// new process still starts.
func TestSecretEventBeforeTheBound(t *testing.T) {
	p := newSecretProc(t, 4)
	bound := adminWriteBound
	adminWriteBound = 2 * time.Second
	t.Cleanup(func() { adminWriteBound = bound })
	since := outboxSince(t, p.App)
	if code, answer := p.send(t, secondSecret); code != http.StatusServiceUnavailable || !strings.Contains(answer, "this change did not finish within") {
		t.Errorf("the route answered %d %s, want the bound's 503", code, answer)
	}
	if records, events := secretWrites(since); records != 1 || events != 1 {
		t.Errorf("the change left %d records and %d events, want one of each", records, events)
	}
	p.waitHolds(t, secondSecret)
}

// TestSecretChangeKeepsTheServerInTheCatalogs: a caller that lists its tools
// while the server starts again on a new secret has the server back once it
// runs. A catalog built in between lacks the server, and nothing else would
// build it again. A server left without a secret is gone from the catalogs,
// and the next secret brings it back.
func TestSecretChangeKeepsTheServerInTheCatalogs(t *testing.T) {
	t.Parallel()
	p := newSecretProc(t, 0)
	p.gateway.SetBindings([]gwBinding{{ID: "b-proc", App: "proc", Role: "readers", Matchers: []string{"*"}}})
	listed := func() bool {
		_, ok := p.catalogFor([]string{"readers"}).targets["proc__ping"]
		return ok
	}
	busy, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-busy:
				return
			default:
				listed()
			}
		}
	}()
	defer func() { close(busy); <-stopped }()
	settles := func(when string, want bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); listed() != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				v, _ := p.manager.View("proc")
				t.Fatalf("%s the server is %s, and in the catalog of a caller: %v, want %v", when, v.Status, !want, want)
			}
		}
	}
	settles("before the change", true)
	for i, value := range []string{secondSecret, firstSecret, "", secondSecret} {
		if code, answer := p.send(t, value); code/100 != 2 {
			t.Fatalf("change %d answered %d %s", i, code, answer)
		}
		if value == "" {
			settles("after the removal", false)
			continue
		}
		p.waitHolds(t, value)
		catWaitRunning(t, p.App, "proc")
		settles(fmt.Sprintf("after change %d", i), true)
	}
}

// TestSecretStoredButNotLoadedEndsTheProcess: when a change of a secret
// landed and could not be loaded, the process that may run on the old value
// ends before the route answers, and the server waits for its secret. The
// retry of the load starts it on the secret that is stored, and leaves it
// waiting when that was removed.
func TestSecretStoredButNotLoadedEndsTheProcess(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{"a secret set again": secondSecret, "a secret removed": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newSecretProc(t, 0)
			p.fs.failing.Store(true)
			if code, answer := p.send(t, value); code != http.StatusServiceUnavailable || !strings.Contains(answer, notLoadedSentence) {
				t.Errorf("the route answered %d %s, want the 503 of a secret that is not loaded", code, answer)
			}
			v, _ := p.manager.View("proc")
			if held := p.holds(); v.Status != manager.StatusPending || v.Detail != "waiting for a credential (strazactl apps secret set)" || !strings.HasPrefix(held, "refused: ") {
				t.Errorf("the server is %s %q and answers %q, want pending and a refusal", v.Status, v.Detail, held)
			}
			p.fs.failing.Store(false)
			if value != "" {
				p.waitHolds(t, value)
				return
			}
			waitApplied(t, p.App)
			if held := p.holds(); !strings.HasPrefix(held, "refused: ") {
				t.Errorf("the server answers with %q after its secret was removed", held)
			}
		})
	}
}

// TestCheckInKeepsTheRetryArmed: a check-in that applies another replica's
// publish, which starts no server, leaves the armed retry that starts one
// whose secret was stored and not loaded. With no retry armed it arms none.
func TestCheckInKeepsTheRetryArmed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newSecretProc(t, 0)
	catchUp := func() bool {
		t.Helper()
		gen, err := p.store.Drafts().Generation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		p.appliedGen.Store(gen - 1)
		if applied, err := p.catchUp(ctx); err != nil || !applied {
			t.Fatalf("the catch-up answered %v and %v, want an apply", applied, err)
		}
		p.configMu.Lock()
		defer p.configMu.Unlock()
		return p.applyRetry != nil
	}
	if catchUp() {
		t.Error("a catch-up with nothing due armed a retry")
	}
	p.fs.failing.Store(true)
	if code, answer := p.send(t, secondSecret); code != http.StatusServiceUnavailable {
		t.Fatalf("the route answered %d %s, want the 503 of a secret that is not loaded", code, answer)
	}
	p.fs.failing.Store(false)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		p.configMu.Lock()
		armed := p.applyRetry != nil
		p.configMu.Unlock()
		if armed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the secret that is not loaded armed no retry")
		}
	}
	if !catchUp() {
		t.Error("the catch-up ended the retry that starts the waiting server")
	}
	p.waitHolds(t, secondSecret)
}

// waitApplied waits until the armed retry of an apply ran and settled.
func waitApplied(t *testing.T, app *App) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		app.configMu.Lock()
		armed := app.applyRetry != nil
		app.configMu.Unlock()
		if !armed {
			return
		}
	}
	t.Fatal("the retry of the apply did not settle")
}

// TestApplyWithoutARefreshKeepsRunningServers: an apply that could not
// refresh the credential cache stops no server whose secret the cache may
// lack, such as one whose role's secret was stored and not loaded, and says
// so in its one Error line.
func TestApplyWithoutARefreshKeepsRunningServers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newSecretProc(t, 0)
	role, err := p.store.Roles().Create(ctx, store.Role{Name: "proc-readers", Kind: store.RoleKindApplication})
	if err != nil {
		t.Fatal(err)
	}
	p.fs.failing.Store(true)
	if _, err := p.broker.Set(ctx, p.row.ID, role.ID, store.CredStatic, secondSecret); err == nil {
		t.Fatal("the role's secret was loaded, want it stored and not loaded")
	}
	if err := p.converge(ctx); err != nil {
		t.Fatal(err)
	}
	const line = "It goes on with the credentials it holds and restarts no server for a changed secret, and tries again in 5s."
	if log := p.logs.String(); strings.Count(log, "The config apply could not refresh the credential cache on this replica: ") != 1 || !strings.Contains(log, line) {
		t.Errorf("the log does not hold the line of a failed refresh once:\n%s", log)
	}
	if got := p.holds(); got != firstSecret {
		t.Errorf("after an apply without a refresh the server answers with %q, want its own secret", got)
	}
	p.fs.failing.Store(false)
	waitApplied(t, p.App)
	if got := p.holds(); got != firstSecret {
		t.Errorf("after the retry the server answers with %q, want its own secret, which never changed", got)
	}
}

// TestSecretWhoseServerCannotBeRead: a changed secret whose server could
// not be read again is tried again without another change, after a route and
// after an apply. Until then the server runs on its old secret and the log
// says so.
func TestSecretWhoseServerCannotBeRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	lanes := map[string]func(t *testing.T, p *secretProc, unreadable func()){
		"a route": func(t *testing.T, p *secretProc, unreadable func()) {
			unreadable()
			if code, answer := p.send(t, secondSecret); code != http.StatusCreated {
				t.Errorf("the route answered %d %s, want 201, because the secret is stored", code, answer)
			}
		},
		"an apply": func(t *testing.T, p *secretProc, unreadable func()) {
			p.configMu.Lock()
			st, err := p.applyLocked(ctx, nil)
			p.configMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.broker.Set(ctx, p.row.ID, "", store.CredStatic, secondSecret); err != nil {
				t.Fatal(err)
			}
			unreadable()
			p.startLive(ctx, st, nil)
		},
	}
	for name, change := range lanes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newSecretProc(t, 0)
			pauses := func(raw string) {
				if err := p.store.Settings().Set(ctx, "manager.paused", raw); err != nil {
					t.Fatal(err)
				}
			}
			change(t, p, func() { pauses("not a list") })
			if got := p.holds(); got != firstSecret {
				t.Errorf("the server answers with %q before its row could be read, want the old secret", got)
			}
			if log := p.logs.String(); !strings.Contains(log, "so it still runs on the old secret. Straza tries again on its own") {
				t.Errorf("the log does not say that the server still runs on the old secret:\n%s", log)
			}
			pauses("[]")
			p.waitHolds(t, secondSecret)
		})
	}
}

// TestApplyHoldsNoLockForAnOldProcess: while an apply waits for the process
// of a replaced secret to end, a check-in or a publish still gets the
// config lock.
func TestApplyHoldsNoLockForAnOldProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newSecretProc(t, 4)
	if _, err := p.broker.Set(ctx, p.row.ID, "", store.CredStatic, secondSecret); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() { applied <- p.converge(ctx) }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if v, ok := p.manager.View("proc"); !ok || v.Status != manager.StatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the apply did not start the server again")
		}
	}
	begin := time.Now()
	p.configMu.Lock()
	waited := time.Since(begin)
	p.configMu.Unlock()
	if waited > 3*time.Second {
		t.Errorf("the config lock was free after %v, want it free while the old process ends", waited)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	p.waitHolds(t, secondSecret)
}
