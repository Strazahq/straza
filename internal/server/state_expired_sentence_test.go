package server

import (
	"testing"

	"github.com/strazahq/straza/internal/agentguard"
)

// TestStateExpiredSentenceMatchesTheClient holds the gateway's 401 sentence
// equal to the copy the client bridge compares an answer against. The
// bridge resends a call only on that exact sentence, so a reworded server
// sentence would quietly end the resend.
func TestStateExpiredSentenceMatchesTheClient(t *testing.T) {
	if sessionStateExpiredMsg != agentguard.SessionStateExpired {
		t.Fatalf("the gateway says %q and the client bridge compares against %q; change both together", sessionStateExpiredMsg, agentguard.SessionStateExpired)
	}
}
