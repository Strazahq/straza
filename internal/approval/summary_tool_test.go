package approval

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// TestSummaryTool pins the server and the tool read back from the summary
// of a request, by the names the decision record of the same call carries.
func TestSummaryTool(t *testing.T) {
	for _, tc := range []struct{ summary, app, tool string }{
		{"mcp.call ghapp:pr_merge", "ghapp", "pr_merge"},
		{"mcp.call ghapp:a:b", "ghapp", "a:b"},
		{"mcp.call ghapp:", "ghapp", "mcp.call"},
		{"mcp.call lonely", "", "lonely"},
		{"shell.exec: curl https://example.com/x: y", "", "shell.exec"},
		{"shell.exec: ", "", "shell.exec"},
		{"file.write: /etc/hosts, /tmp/a", "", "file.write"},
		{"task.spawn", "", "task.spawn"},
		{"other: LSP", "", "LSP"},
		{"other: a: b", "", "a: b"},
		{"other", "", "other"},
		{"", "", ""},
	} {
		if app, tool := SummaryTool(tc.summary); app != tc.app || tool != tc.tool {
			t.Errorf("SummaryTool(%q) = %q, %q; want %q, %q", tc.summary, app, tool, tc.app, tc.tool)
		}
	}
}

// TestApprovedResolutionNamesTheTool pins that the resolution record of an
// approved request carries the summary of the request, for a blocking
// request and for a ticket, since the hourly count reads the tool there and
// not from the request record.
func TestApprovedResolutionNamesTheTool(t *testing.T) {
	for _, class := range []string{"hold", "ticket"} {
		t.Run(class, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			requester := h.seedUser(t, "nova")
			approver := h.seedUser(t, "kim", "sec-approvers", "change-approvers")
			spec := holdSpec()
			if class == "ticket" {
				spec = ticketSpec()
			}
			in := req("s-1", requester.ID, "nova", spec)
			in.Summary = "mcp.call ghapp:pr_merge"
			rec, err := h.svc.Request(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			if (rec.Class == policy.ClassTicket) != (class == "ticket") {
				t.Fatalf("the request is a %s, want a %s", rec.Class, class)
			}
			if _, err := h.svc.Decide(ctx, rec.ID, "approved", approver.ID, "console", "looks right", ""); err != nil {
				t.Fatal(err)
			}
			evs, err := h.st.Outbox().ListUnpublished(ctx, 100)
			if err != nil {
				t.Fatal(err)
			}
			found := 0
			for _, e := range evs {
				var ce struct {
					Data struct{ Phase, State, Summary, DecidedBy, DecidedReason string }
				}
				if e.Subject != auditSubject || json.Unmarshal([]byte(e.CE), &ce) != nil || ce.Data.Phase != "resolution" {
					continue
				}
				found++
				app, tool := SummaryTool(ce.Data.Summary)
				if d := ce.Data; app != "ghapp" || tool != "pr_merge" || d.State != "approved" || d.DecidedBy != approver.ID || d.DecidedReason != "looks right" {
					t.Errorf("the resolution carries %+v, want the tool, the approver and the reason", d)
				}
			}
			if found != 1 {
				t.Errorf("%d resolution records, want 1", found)
			}
		})
	}
}
