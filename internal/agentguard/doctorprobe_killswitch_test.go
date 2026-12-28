package agentguard

import (
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestKillswitchCheckSaysWhenARevocationArrives pins what the killswitch
// line tells the operator about a session whose push stream is not
// connected: with strazad out of reach no revocation arrives, and otherwise
// the next audit upload or the session's next renewal brings it.
func TestKillswitchCheckSaysWhenARevocationArrives(t *testing.T) {
	now := time.Now()
	sessions := []localapi.SessionStatus{{Harness: localapi.Harness{Name: "claude-code", Session: "w1"}, SessionID: "w1",
		ExpiresAt: now.Add(time.Minute), Push: localapi.PushConnecting}}
	for _, row := range []struct {
		name      string
		reachable bool
		want      string
	}{
		{"strazad out of reach", false, "fix the server check first: with strazad unreachable there is no push stream to hold, " +
			"and no revocation reaches this machine until strazad can be reached again"},
		{"strazad reachable", true, "the service reconnects on its own. If a stream stays down, something between this machine and strazad " +
			"refuses or drops it (a proxy that buffers or times out SSE is the usual cause). Until it is back, a lock of the user or the device " +
			"reaches this machine with the next audit upload, and a revoke of one session at that session's next renewal"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := killswitchCheck(sessions, now, row.reachable)
			if c == nil || c.Status != checkWarn || c.Hint != row.want {
				t.Fatalf("killswitch row %+v, want the hint %q", c, row.want)
			}
		})
	}
}
