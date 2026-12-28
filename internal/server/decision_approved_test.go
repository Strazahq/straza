package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestDecisionFoldApproved pins the approved requests by tool. Each
// resolution that says approved counts once under the tool its summary
// names and at its own time, whatever the fold saw of the request, a hold
// and a ticket alike, and every other ending counts under no tool. The
// approval counters beside them are the same number.
func TestDecisionFoldApproved(t *testing.T) {
	t.Parallel()
	b := foldBuilders{t}
	at := func(minutes int) time.Time { return foldBase.Add(time.Duration(minutes) * time.Minute) }
	ended := func(minutes int, id, state, summary string) decisionCE {
		return foldCE(t, "straza.audit.approval", at(minutes), map[string]any{"phase": "resolution", "approvalId": id, "state": state,
			"session": "s1", "user": "u1", "rule": "r1", "set": "baseline", "summary": summary, "decidedBy": "u-alice"})
	}
	const sum = "mcp.call demo-tools:get-sum"
	long := strings.Repeat("n", 300)
	key := func(hour int, app, tool string) foldKey {
		return foldKey{At: foldBase.Add(time.Duration(hour) * time.Hour), Kind: foldApproved, App: app, Tool: tool, Outcome: "approved"}
	}
	for _, tc := range []struct {
		name string
		recs []foldRec
		want map[foldKey]foldCount
	}{
		{"a blocking request on the gateway", foldRecords(b.request(at(1), "h"), ended(2, "h", "approved", sum), b.gateway(at(3), "allow", "r1")),
			map[foldKey]foldCount{key(0, "demo-tools", "get-sum"): {1, 2}}},
		{"a ticket counts when it is approved and not when it is asked or used", foldRecords(b.request(at(1), "t"), b.gateway(at(1), "deny", "r1"),
			ended(130, "t", "approved", sum), foldCE(t, "straza.audit.approval", at(200), map[string]any{"phase": "consumed", "approvalId": "t", "state": "approved", "summary": sum}),
			b.gateway(at(200), "allow", "r1")), map[foldKey]foldCount{key(2, "demo-tools", "get-sum"): {1, 3}}},
		{"a request older than the records of the fold", foldRecords(ended(5, "old", "approved", sum)),
			map[foldKey]foldCount{key(0, "demo-tools", "get-sum"): {1, 1}}},
		{"two requests for one tool are one counter with the newest record", foldRecords(ended(5, "a", "approved", sum), ended(9, "b", "approved", sum)),
			map[foldKey]foldCount{key(0, "demo-tools", "get-sum"): {2, 2}}},
		{"the harness's own tools by the names a denied call has", foldRecords(
			ended(1, "a", "approved", "shell.exec: git push origin main ↵ make release"), ended(2, "b", "approved", "file.write: /etc/hosts, /etc/passwd"),
			ended(3, "c", "approved", "other: LSP: rename"), ended(4, "d", "approved", "other"), ended(5, "e", "approved", "net.fetch: https://example.com/a"),
			ended(6, "f", "approved", "task.spawn")),
			map[foldKey]foldCount{key(0, "", "shell.exec"): {1, 1}, key(0, "", "file.write"): {1, 2}, key(0, "", "LSP: rename"): {1, 3},
				key(0, "", "other"): {1, 4}, key(0, "", "net.fetch"): {1, 5}, key(0, "", "task.spawn"): {1, 6}}},
		{"a denied, an expired and a waiting request are none", foldRecords(ended(1, "a", "denied", sum), ended(2, "b", "expired", sum), ended(3, "c", "pending", sum)),
			map[foldKey]foldCount{}},
		{"an approval that names no tool", foldRecords(ended(1, "a", "approved", ""), ended(2, "b", "approved", "\x00")), map[foldKey]foldCount{}},
		{"a long name is cut as the table keeps it", foldRecords(ended(1, "a", "approved", "mcp.call "+long+":"+long)),
			map[foldKey]foldCount{key(0, long[:256], long[:256]): {1, 1}}},
		{"a client record shaped as an approval", foldRecords(foldCE(t, "straza.audit.tool", at(1), map[string]any{"phase": "resolution", "approvalId": "a", "state": "approved", "summary": sum})),
			map[foldKey]foldCount{}},
	} {
		fold := newDecisionFold(time.Hour, foldWindow)
		approvals, resolved := int64(0), int64(0)
		for _, r := range tc.recs {
			fold.add(r.seq, r.ce)
			if r.ce.Type == "straza.audit.approval" && r.ce.Data.Phase == "resolution" && r.ce.Data.State == "approved" {
				resolved++
			}
		}
		got := foldSum(fold.take())
		for k, c := range got {
			if k.Kind == foldApproval && k.Outcome == "approved" {
				approvals += c.N
			}
		}
		if approvals != resolved {
			t.Errorf("%s: approvals = %d, want the %d approved resolutions", tc.name, approvals, resolved)
		}
		maps.DeleteFunc(got, func(k foldKey, _ foldCount) bool { return k.Kind != foldApproved })
		if !maps.Equal(got, tc.want) {
			t.Errorf("%s: approved = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// approvalCE is an approval record as strazad writes it.
func approvalCE(at time.Time, phase, id, state, session, rule, summary, by, reason string) string {
	raw, err := json.Marshal(map[string]any{"specversion": "1.0", "type": "straza.audit.approval", "source": "strazad", "time": at.UTC().Format(time.RFC3339Nano),
		"data": map[string]any{"phase": phase, "approvalId": id, "state": state, "session": session, "user": "u1", "rule": rule, "set": "baseline",
			"lane": "gateway", "summary": summary, "decidedBy": by, "decidedReason": reason, "channel": "console"}})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// callCE is the decision record of a gateway call in session under rule.
func callCE(at time.Time, session, rule, server, tool, effect string) string {
	return fmt.Sprintf(`{"specversion":"1.0","type":"straza.audit.mcp","source":"strazad","time":%q,"data":{"session":%q,"event":"tool.pre",`+
		`"tool":"mcp.call","app":%q,"toolName":%q,"effect":%q,"ruleId":%q,"reason":"Straza: %s"}}`,
		at.UTC().Format(time.RFC3339Nano), session, server, tool, effect, rule, effect)
}

// chainApproved chains count approved requests for the tool of server that
// are decided at at: blocking ones, or tickets asked days before.
func chainApproved(t *testing.T, app *App, at time.Time, server, tool string, count int, ticket bool, by, reason string) {
	t.Helper()
	var ces []string
	for i := range count {
		id := fmt.Sprintf("%s-%s-%d-%d-%v", server, tool, at.Unix(), i, ticket)
		session, rule, summary := "s-"+id, "r-"+id, "mcp.call "+server+":"+tool
		if ticket {
			asked := at.Add(-50 * time.Hour)
			ces = append(ces, approvalCE(asked, "request", id, "pending", session, rule, summary, "", ""), callCE(asked, session, rule, server, tool, "deny"),
				approvalCE(at, "resolution", id, "approved", session, rule, summary, by, reason))
			continue
		}
		ces = append(ces, approvalCE(at.Add(-20*time.Second), "request", id, "pending", session, rule, summary, "", ""),
			approvalCE(at, "resolution", id, "approved", session, rule, summary, by, reason), callCE(at.Add(time.Second), session, rule, server, tool, "allow"))
	}
	chainCEs(t, app, ces...)
}

// TestOverviewApprovedAddsUp pins on both stores that the approved rows of
// a period and the number of the other tools are the number of approved
// requests of the period, for blocking requests and tickets, in each of the
// five choices, whether the count keeps up or not. The list holds five
// tools beside the five stopped ones, so no approved row takes the place of
// a denied one, and each row names the newest approval.
func TestOverviewApprovedAddsUp(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Second)
		alice, err := r.app.store.Users().Create(ctx, store.User{Username: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		ago := func(d time.Duration) time.Time { return now.Add(-d) }
		const day = 24 * time.Hour
		// The records come in the order of their times, as the chain holds them.
		chainApproved(t, r.app, ago(40*day), "ghapp", "pr_merge", 3, false, alice.ID, "")
		chainApproved(t, r.app, ago(20*day), "erp", "pay_invoice", 4, true, alice.ID, "")
		chainApproved(t, r.app, ago(19*day), "crm", "export_contacts", 2, false, alice.ID, "")
		chainApproved(t, r.app, ago(18*day), "wiki", "publish_page", 1, false, alice.ID, "")
		chainApproved(t, r.app, ago(17*day), "mail", "send", 1, true, alice.ID, "")
		chainApproved(t, r.app, ago(16*day), "vault", "rotate", 1, false, alice.ID, "")
		chainApproved(t, r.app, ago(3*day), "ghapp", "pr_merge", 6, true, alice.ID, "")
		chainApproved(t, r.app, ago(3*time.Hour), "crm", "export_contacts", 1, false, alice.ID, "")
		for i := range 6 {
			chainCEs(t, r.app, callCE(ago(2*time.Hour), "s-d", "r-deny", fmt.Sprintf("d%d", i), "drop", "deny"))
		}
		chainApproved(t, r.app, ago(5*time.Minute), "ghapp", "pr_merge", 2, true, alice.ID, "the review is done")
		chainApproved(t, r.app, ago(4*time.Minute), "erp", "pay_invoice", 1, false, "u-gone", "")
		head := r.head(t)
		row := func(server, tool string, count int, by, reason string) approvedToolPayload {
			return approvedToolPayload{App: server, Tool: tool, Count: count, By: by, Reason: reason}
		}
		merged := func(n int) approvedToolPayload { return row("ghapp", "pr_merge", n, "alice", "the review is done") }
		paid := func(n int) approvedToolPayload { return row("erp", "pay_invoice", n, "u-gone", "") }
		plain := func(server, tool string, n int) approvedToolPayload { return row(server, tool, n, "alice", "") }
		own := func(from, to time.Duration) overviewPeriod {
			return overviewPeriod{since: ago(from).Truncate(time.Hour), until: ago(to).Truncate(time.Hour).Add(time.Hour)}
		}
		tests := []struct {
			name     string
			period   overviewPeriod
			approved int
			rows     []approvedToolPayload
			other    int
			denied   int
		}{
			{"1 hour", overviewPeriod{window: "hour"}, 3, []approvedToolPayload{merged(2), paid(1)}, 0, 0},
			{"24 hours", overviewPeriod{}, 4, []approvedToolPayload{merged(2), plain("crm", "export_contacts", 1), paid(1)}, 0, 5},
			{"7 days", overviewPeriod{window: "7d"}, 10, []approvedToolPayload{merged(8), plain("crm", "export_contacts", 1), paid(1)}, 0, 5},
			{"30 days", overviewPeriod{window: "30d"}, 19, []approvedToolPayload{merged(8), paid(5), plain("crm", "export_contacts", 3),
				plain("mail", "send", 1), plain("vault", "rotate", 1)}, 1, 5},
			{"one's own, the week around the third last", own(21*day, 15*day), 9, []approvedToolPayload{plain("erp", "pay_invoice", 4),
				plain("crm", "export_contacts", 2), plain("mail", "send", 1), plain("vault", "rotate", 1), plain("wiki", "publish_page", 1)}, 0, 0},
			{"one's own, 45 days up to now", own(45*day, 0), 22, []approvedToolPayload{merged(11), paid(5), plain("crm", "export_contacts", 3),
				plain("mail", "send", 1), plain("vault", "rotate", 1)}, 1, 5},
		}
		check := func(when string) {
			t.Helper()
			for _, tt := range tests {
				out, err := r.app.overviewDecisions(ctx, tt.period)
				if err != nil {
					t.Fatalf("%s, %s: %v", when, tt.name, err)
				}
				sum := out.ApprovedOther
				got := make([]approvedToolPayload, 0, len(out.Approved))
				for _, a := range out.Approved {
					sum += a.Count
					ce := readCE(t, r, a.Seq)
					if a.App+":"+a.Tool != strings.TrimPrefix(ce.Data.Summary, "mcp.call ") || ce.Data.State != "approved" || !ce.Time.Equal(a.At) {
						t.Errorf("%s, %s: the row %+v leads to %+v", when, tt.name, a, ce)
					}
					a.At, a.Seq = time.Time{}, 0
					got = append(got, a)
				}
				if sum != out.Approvals.Approved || sum != tt.approved {
					t.Errorf("%s, %s: the rows add up to %d and the panel says %d, want %d", when, tt.name, sum, out.Approvals.Approved, tt.approved)
				}
				if !reflect.DeepEqual(got, tt.rows) || out.ApprovedOther != tt.other {
					t.Errorf("%s, %s: approved = %+v and %d others\nwant %+v and %d", when, tt.name, got, out.ApprovedOther, tt.rows, tt.other)
				}
				denied := 0
				for _, s := range out.Stopped {
					if s.Outcome == outcomeDenied {
						denied++
					}
				}
				if denied != tt.denied {
					t.Errorf("%s, %s: %d denied rows, want %d", when, tt.name, denied, tt.denied)
				}
			}
		}
		if countUntilHead(t, r, r.app); r.cursor(t).Seq != head {
			t.Fatalf("the count stands at %d, want %d", r.cursor(t).Seq, head)
		}
		check("while the count keeps up")
		// One late record leaves the count behind, so the day is the walk.
		r.write(t, quietCE, time.Now().Add(-time.Minute))
		check("while the count is behind")
	})
}

// TestOverviewApprovedReason pins who reads when a request was approved and
// what the approver wrote: a caller who may read approvals or the audit log.
// config:read alone gets the count and the approver, whom the sentence of a
// denied call names too, and its answer takes nothing from the next caller.
func TestOverviewApprovedReason(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	chainApproved(t, app, at, "ghapp", "pr_merge", 1, true, user.ID, "the review is done")
	for _, tt := range []struct {
		scope string
		reads bool
	}{
		{"config:read,approvals:read", true},
		{"config:read", false},
		{"config:read,audit:read", true},
		{"config:read,identity:read", false},
	} {
		var minted struct {
			Token string `json:"token"`
		}
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/api-tokens", adminTok, map[string]any{"name": tt.scope, "scope": tt.scope}, &minted); code != http.StatusCreated {
			t.Fatalf("mint %q = %d", tt.scope, code)
		}
		var out struct {
			Decisions struct {
				Approved []map[string]any `json:"approved"`
			} `json:"decisions"`
		}
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview?window=hour", minted.Token, nil, &out); code != http.StatusOK || len(out.Decisions.Approved) != 1 {
			t.Fatalf("%s: overview = %d with %+v", tt.scope, code, out.Decisions.Approved)
		}
		row := out.Decisions.Approved[0]
		delete(row, "seq")
		want := map[string]any{"app": "ghapp", "tool": "pr_merge", "count": 1.0, "by": user.Username, "reason": ""}
		if tt.reads {
			want["at"], want["reason"] = at.Format(time.RFC3339), "the review is done"
		}
		if !reflect.DeepEqual(row, want) {
			t.Errorf("%s: the row is %v, want %v", tt.scope, row, want)
		}
	}
}

// readCE reads the record seq of the rig.
func readCE(t *testing.T, r countRig, seq int64) decisionCE {
	t.Helper()
	text, err := r.app.recordText(context.Background(), seq)
	if err != nil || text == "" {
		t.Fatalf("no record %d: %v", seq, err)
	}
	ce, ok := decodeDecision(text)
	if !ok {
		t.Fatalf("the record %d does not decode", seq)
	}
	return ce
}
