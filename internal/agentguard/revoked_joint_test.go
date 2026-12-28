package agentguard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestRevokedBridgeCallsAreRecorded runs `straza mcp`, `straza service` and
// strazad with one another: after an administrator revoked the session, each
// call that the service refuses is spooled exactly once, also once the bridge's
// own gateway session is over, and no call that strazad had is spooled.
func TestRevokedBridgeCallsAreRecorded(t *testing.T) {
	r := newJointRig(t)
	r.wait("the tools", func() bool {
		listed, err := r.harness.ListTools(context.Background(), nil)
		return err == nil && len(listed.Tools) > 3
	})
	_, state, _ := localapi.Paths(os.Getenv("STRAZA_HOME"))
	recorded := func() int {
		n := 0
		files, _ := filepath.Glob(filepath.Join(state, "u", "*", "audit-*.jsonl"))
		for _, f := range files {
			raw, _ := os.ReadFile(f) // #nosec G304 -- the test's own spool
			for line := range strings.Lines(string(raw)) {
				if strings.Contains(line, `"ruleId":"revoked"`) && strings.Contains(line, `"app":"straza"`) && strings.Contains(line, `"toolName":"whoami"`) {
					n++
				}
			}
		}
		return n
	}
	if said, ok := r.call("straza__whoami", nil); !ok || recorded() != 0 {
		t.Fatalf("a call before the revoke answered %q and left %d records", said, recorded())
	}
	var sessions []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(r.do("GET", "/v1/admin/sessions", "application/json", "", http.StatusOK), &sessions); err != nil || len(sessions) == 0 {
		t.Fatalf("the sessions: %+v, %v", sessions, err)
	}
	for _, s := range sessions {
		r.do("POST", "/v1/admin/sessions/"+s.ID+"/revoke", "application/json", `{"reason":"test"}`, http.StatusOK)
	}
	refused := 0
	calls := func(n int) {
		for range n {
			said, ok := r.call("straza__whoami", nil)
			if strings.HasPrefix(said, "Straza: session revoked (") {
				refused++
			} else if ok || !strings.Contains(said, "revoked") {
				t.Fatalf("a call after the revoke answered %q, %v", said, ok)
			}
			if got := recorded(); got != refused {
				t.Fatalf("the service refused %d calls and spooled %d, the last one answered %q", refused, got, said)
			}
		}
	}
	r.wait("the revoke at the service", func() bool { calls(1); return refused > 0 })
	calls(3)
	r.front.CloseClientConnections()
	for range 8 {
		time.Sleep(500 * time.Millisecond)
		calls(1)
	}
}
