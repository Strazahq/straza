package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// TestDecideOfflineGraceExactEdge checks that the offline gate ends at the
// token's expiry plus the offline grace to the instant: half a second past
// that edge denies fail-closed, and half a second inside it decides by the
// held policy. The rows of TestDecideOfflineGate sit a whole second from
// the edge, so they cannot tell a gate that ends up to a second late.
func TestDecideOfflineGraceExactEdge(t *testing.T) {
	const half = 500 * time.Millisecond
	for _, row := range []struct {
		name    string
		maxAge  int64
		expires time.Duration
		deny    bool
	}{
		{"enterprise, half a second past expiry", 0, -half, true},
		{"enterprise, half a second before expiry", 0, half, false},
		{"standalone, half a second past the grace", 900, -900*time.Second - half, true},
		{"standalone, half a second inside the grace", 900, -900*time.Second + half, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := gateDouble(t, row.maxAge, row.expires, Renewal{})
			a, _ := testAPI(f, false)
			stopClock(a, f, row.expires)
			ans := decideVia(t, a, shellReq("git status"))
			d := ans.Decision
			if row.deny != (d.Effect == policy.EffectDeny) {
				t.Fatalf("decision = %+v, want deny %v", ans, row.deny)
			}
			if row.deny && (!ans.Journal.FailClosed || !strings.Contains(d.Reason, "grace")) {
				t.Errorf("answer = %+v, want the offline gate's fail-closed deny", ans)
			}
		})
	}
}

// stopClock stops a's clock at the instant from which f's token expires in
// expires, so the time the test itself takes moves no row over an edge.
func stopClock(a *api, f *apiDouble, expires time.Duration) {
	at := f.session.ExpiresAt.Add(-expires)
	a.now = func() time.Time { return at }
}

// TestDecideRefusedPolicyBeforeGateway checks that the refused-policy
// deadline, like the offline gate, stands in front of the gateway
// deferral: a window whose newer policy could not be fetched past its
// deadline denies a gateway call too, and the same window before the
// deadline defers it.
func TestDecideRefusedPolicyBeforeGateway(t *testing.T) {
	const why = "The server refused it: the snapshot is not served to this session."
	req := localapi.DecideRequest{
		Harness:        localapi.Harness{Name: "codex", Version: "0.146.0", Session: "w1"},
		Event:          policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolMCPCall, App: "demo_tools", ToolName: "echo"},
		GatewayProxied: true,
	}
	for _, row := range []struct {
		name   string
		denyIn time.Duration
		deny   bool
	}{
		{"before the deadline the gateway decides", time.Minute, false},
		{"past the deadline the service denies", -time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := gateDouble(t, 0, time.Hour, Renewal{})
			f.session.PolicyRefused, f.session.PolicyDeadline = why, time.Now().Add(row.denyIn)
			f.listed = true
			a, _ := testAPI(f, false)
			ans := decideVia(t, a, req)
			if !row.deny {
				if ans.Decision.Effect != policy.EffectAllow || ans.Journal.Escalation != "gateway" {
					t.Fatalf("answer = %+v, want the gateway deferral", ans)
				}
				return
			}
			if ans.Decision.Effect != policy.EffectDeny || !strings.Contains(ans.Decision.Reason, why) || !ans.Journal.FailClosed ||
				ans.Journal.Escalation == "gateway" {
				t.Fatalf("answer = %+v, want the refused-policy deny ahead of the deferral", ans)
			}
		})
	}
}

// TestTextBytesUnknownLength checks that a decide whose body has no
// declared length counts as textBodyMax against its uid's byte bound:
// beside one such call in flight, a second one is refused and denied,
// while a small call with a declared length still fits.
func TestTextBytesUnknownLength(t *testing.T) {
	f := gateDouble(t, 900, time.Hour, Renewal{})
	f.engine = apiEngine(t, fetchGateDoc, 900)
	release, entered := make(chan struct{}), make(chan struct{}, 1)
	f.decide = func(ctx context.Context, ev policy.Event) (DecideOutcome, error) {
		if ev.Paths[0] == "https://hold.example" {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return DecideOutcome{Answer: agentguard.DecideResponse{Effect: policy.EffectAllow, RuleID: "central-ok"}, Status: 200}, nil
	}
	a := newAPI(f, Options{Log: slog.New(slog.DiscardHandler)})
	fetch := func(url string) localapi.DecideRequest {
		return localapi.DecideRequest{Harness: localapi.Harness{Name: "claude-code", Session: "w1"},
			Event: policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolNetFetch, Paths: []string{url}}}
	}
	// unsized sends req with no declared length, as a chunked body comes.
	unsized := func(req localapi.DecideRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(req)
		r := httptest.NewRequest(http.MethodPost, localapi.BaseURL+localapi.RouteDecide, io.MultiReader(bytes.NewReader(raw)))
		if r.ContentLength != -1 {
			t.Fatalf("the request declares %d bytes, want none", r.ContentLength)
		}
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, asCaller(r, "1000"))
		return w
	}
	held := make(chan int, 1)
	go func() { held <- unsized(fetch("https://hold.example")).Code }()
	select {
	case <-entered:
	case code := <-held:
		t.Fatalf("the held decide answered %d before it reached the online gate", code)
	case <-time.After(30 * time.Second):
		t.Fatal("the held decide did not reach the online gate")
	}
	w := unsized(fetch("https://x.example"))
	if w.Code != http.StatusTooManyRequests || refusalOf(t, w) != tooManyDecides {
		t.Errorf("a second decide of unknown length = %d %q, want the byte bound's refusal", w.Code, w.Body.String())
	}
	if w := serveAs(a, "1000", http.MethodPost, localapi.RouteDecide, fetch("https://x.example")); w.Code != http.StatusOK {
		t.Errorf("a small decide of declared length = %d %q, want it served", w.Code, w.Body.String())
	}
	close(release)
	if code := <-held; code != http.StatusOK {
		t.Fatalf("the held decide answered %d", code)
	}
}

// TestDecideGovernsPermissionRequests checks that a permission request is
// decided by the policy like a tool call and recorded once, so a rule that
// names it denies it. A finished tool call keeps the observational allow
// and leaves no record, even under a deny rule that names its event: only
// tool.pre and permission.request may block (spec/hook-profile), and the
// hook writes the service's answer to the decision journal, which would
// otherwise show a deny of a call that already ran.
func TestDecideGovernsPermissionRequests(t *testing.T) {
	doc := `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: permission-requests}
spec:
  match: {roles: [dev]}
  rules:
    - id: no-rm
      events: [tool.pre, permission.request, tool.post]
      tools: [shell.exec]
      command: {denyPatterns: ["rm -rf *"]}
      effect: deny
      reason: "Straza: rule-level deny"
`
	for _, row := range []struct {
		name    string
		kind    string
		command string
		effect  string
		ruleID  string
		records int
	}{
		{"a permission request a rule denies", policy.EventPermissionRequest, "rm -rf /", policy.EffectDeny, "no-rm", 1},
		{"a permission request the policy allows", policy.EventPermissionRequest, "git status", policy.EffectAllow, "", 1},
		{"a tool call a rule denies", policy.EventToolPre, "rm -rf /", policy.EffectDeny, "no-rm", 1},
		{"a finished tool call", policy.EventToolPost, "rm -rf /", policy.EffectAllow, "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := gateDouble(t, 900, time.Hour, Renewal{})
			f.engine = apiEngine(t, doc, 900)
			a, _ := testAPI(f, false)
			req := shellReq(row.command)
			req.Event.Kind = row.kind
			ans := decideVia(t, a, req)
			if d := ans.Decision; d.Effect != row.effect || d.RuleID != row.ruleID {
				t.Fatalf("decision = %+v, want %s by %q", d, row.effect, row.ruleID)
			}
			recs := f.recorded()
			if len(recs) != row.records {
				t.Fatalf("%d records, want %d", len(recs), row.records)
			}
			if row.records == 1 && (recs[0].data["event"] != row.kind || recs[0].data["effect"] != row.effect) {
				t.Errorf("record = %v, want the %s of the %s", recs[0].data, row.effect, row.kind)
			}
		})
	}
}

// TestEscalateNeverLiftsADeny checks that no escalation lane runs for a
// deny, whatever flag it carries: the deny comes back as it came, strazad
// is never asked and the classifier never runs. spec/policyset §2 items 6
// to 8 make a locally computed deny final. The engine drops the flags on a
// deny, so this holds the lanes to that rule on their own.
func TestEscalateNeverLiftsADeny(t *testing.T) {
	ev := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolNetFetch, Paths: []string{"https://x.io"}}
	for _, d := range []policy.Decision{
		{Effect: policy.EffectDeny, RuleID: "denied-server", ServerCheck: true},
		{Effect: policy.EffectDeny, RuleID: "denied-classify", Classify: true},
		{Effect: policy.EffectDeny, RuleID: "denied-approve", Approve: &policy.ApproveSpec{}},
	} {
		t.Run(d.RuleID, func(t *testing.T) {
			f := &apiDouble{decide: verdictOf(agentguard.DecideResponse{Effect: policy.EffectAllow, RuleID: "central-ok"})}
			a, _ := testAPI(f, false)
			cls := &apiClassifier{verdict: policy.ClassifyVerdict{Allowed: true}}
			a.classifier = cls
			out, recorded, j := escalateWith(a, ev, d)
			if out.Effect != policy.EffectDeny || out.RuleID != d.RuleID || recorded || j.Escalation != "" {
				t.Errorf("escalate = %+v recorded %v journal %+v, want the deny as it came", out, recorded, j)
			}
			if len(f.decideCalls) != 0 || cls.calls.Load() != 0 {
				t.Errorf("%d decide calls and %d classifier calls for a deny, want none", len(f.decideCalls), cls.calls.Load())
			}
		})
	}
}
