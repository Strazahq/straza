package service

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
)

// A 429 left after the retries is denied on the local rule and recorded
// exactly once in the client's spool with strazad's sentence.
func TestDecideBusyDenyRecordedOnce(t *testing.T) {
	doc := `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: gated}
spec:
  rules:
    - id: gated-shell
      tools: [shell.exec]
      effect: allow
      mode: serverCheck
`
	f := gateDouble(t, 900, time.Hour, Renewal{})
	f.engine = apiEngine(t, doc, 900)
	f.decide = refusedBy(http.StatusTooManyRequests, decideBusy)
	a, _ := testAPI(f, false)
	ans := decideVia(t, a, shellReq("make "+strings.Repeat("x", 8)))
	if ans.Decision.Effect != policy.EffectDeny || !ans.Journal.Spooled {
		t.Fatalf("answer = %+v", ans)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.records {
		if r.ceType == "straza.audit.tool" {
			n++
			if r.data["effect"] != policy.EffectDeny || r.data["reason"] != decideBusy || r.data["ruleId"] != "gated-shell" {
				t.Errorf("record = %v", r.data)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d tool records, want 1", n)
	}
}
