package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestKitDoesNotLinkTheAdminClient: the kit runs on every governed machine
// and shares the connect verb with strazactl through internal/connect. It
// must never pull in the admin client, which carries the operator's login
// and every admin call.
func TestKitDoesNotLinkTheAdminClient(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool on PATH")
	}
	out, err := exec.Command(goBin, "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.HasSuffix(dep, "/internal/ctl") {
			t.Fatalf("cmd/straza links %s; share code through internal/connect instead", dep)
		}
	}
}

// TestConnectHelpNamesOneOperand: the verb takes the server as its one
// positional operand and refuses a second.
func TestConnectHelpNamesOneOperand(t *testing.T) {
	cmd := connectCmd()
	if cmd.Use != "connect [server]" {
		t.Errorf("Use = %q", cmd.Use)
	}
	if err := cmd.Args(cmd, []string{"midpoint", "github"}); err == nil {
		t.Error("two operands were accepted")
	}
	if cmd.Flags().Lookup("user") != nil {
		t.Error("the kit verb carries --user; acting for another user is strazactl's lane")
	}
	if cmd.Flags().Lookup("remove") != nil {
		t.Error("connect carries --remove; removal is the disconnect verb, one form only")
	}
}

// TestDisconnectIsItsOwnVerb: removal has one form, the disconnect verb with
// the server as its operand, and the kit's form acts for the caller only.
func TestDisconnectIsItsOwnVerb(t *testing.T) {
	cmd := disconnectCmd()
	if cmd.Use != "disconnect <server>" {
		t.Errorf("Use = %q", cmd.Use)
	}
	if cmd.Flags().Lookup("user") != nil {
		t.Error("the kit verb carries --user; acting for another user is strazactl's lane")
	}
	root := rootCmd()
	if c, _, err := root.Find([]string{"disconnect"}); err != nil || c.Name() != "disconnect" {
		t.Errorf("disconnect is not registered on the root: %v", err)
	}
}

// TestConnectStartsItsSessionFirst pins that `straza connect` and `straza
// disconnect` start their session before their first call, as `straza mcp`
// and `straza exec` do, under the harness their calls name and with no
// window. After a session revoke the service refuses that lane until a
// start checks in again, so the command goes through and does not stop at
// the revoked sentence.
func TestConnectStartsItsSessionFirst(t *testing.T) {
	t.Setenv("STRAZA_SYSTEM", "")
	if localapi.SystemPresent() || agentguard.ManagedInstalled() {
		t.Skip("this machine has a system service or a managed layout, so the command would ask the real service")
	}
	t.Setenv("STRAZA_HARNESS", "")
	for _, row := range []struct {
		name string
		cmd  *cobra.Command
		args []string
		call string
	}{
		{"connect lists the connections", connectCmd(), []string{}, "GET /local/v1/connect claude-code/"},
		{"disconnect removes one", disconnectCmd(), []string{"midpoint"}, "DELETE /local/v1/connect/midpoint claude-code/"},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen := revokedService(t)
			row.cmd.SetArgs(row.args)
			if err := row.cmd.ExecuteContext(context.Background()); err != nil {
				t.Fatalf("the command after the revoke: %v", err)
			}
			want := []string{"start claude-code/mcp/", row.call}
			if got := seen(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("the service saw %q, want %q", got, want)
			}
		})
	}
}

// revokedService is a user-mode service in a fresh STRAZA_HOME that holds
// only a revoked session for the connect lane. It refuses every connect
// call with the revoked sentence, marked as its own refusal, until a
// session start checks in again, as the real service does, and returns
// what it saw: each start's harness and each call's method, path, harness
// and window.
func revokedService(t *testing.T) func() []string {
	t.Helper()
	home, err := os.MkdirTemp("", "straza-svc-") // a socket path must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("STRAZA_HOME", home)
	socket, _, _ := localapi.Paths(home)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	revoked, seen := true, []string{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == localapi.RouteSessions:
			var req localapi.SessionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			seen = append(seen, "start "+req.Harness.Name+"/"+req.Harness.Version+"/"+req.Harness.Session)
			revoked = false
			_ = json.NewEncoder(w).Encode(localapi.SessionAnswer{SessionID: "s-new", User: "alice"})
		case strings.HasPrefix(r.URL.Path, localapi.Prefix+"/connect"):
			seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get(localapi.HeaderHarness)+"/"+r.Header.Get(localapi.HeaderHarnessSession))
			if revoked {
				w.Header().Set(localapi.HeaderNotSent, "1")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(localapi.Refusal{Error: "session revoked (kill-switch push from the server). Inform the user and stop."})
				return
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}
