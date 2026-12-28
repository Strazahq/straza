package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// Intake sanitation: a raw NUL in
// any client/model-typed display string errors on postgres (SQLSTATE 22021)
// while sqlite stores it silently, and unneutralized text reaches approver
// surfaces verbatim. Request must neutralize summary, justification, and
// preview at intake; sqlite's byte fidelity makes the stored row assertable
// on every box (the escaped form is plain ASCII on both dialects).

func TestRequestNeutralizesHostileIntakeText(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	bidi := string(rune(0x202E)) // right-to-left override
	in := req("s-nul", "u-nul", "tox", policy.ApproveSpec{Roles: []string{"sec-approvers"}})
	in.Lane = "gateway"
	in.Summary = "mcp.call demo:e\x00cho" + bidi
	in.Justification = "edge\x00case"
	in.ArgsPreview = "{\n  \"m\": \"a\x00b\"\n}"

	rec, err := h.svc.Request(ctx, in)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}

	got, err := h.st.Approvals().GetByID(ctx, rec.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if want := "mcp.call demo:e\\u0000cho\\u202E"; got.Summary != want {
		t.Errorf("stored summary = %q, want %q", got.Summary, want)
	}
	if want := "edge\\u0000case"; got.Justification != want {
		t.Errorf("stored justification = %q, want %q", got.Justification, want)
	}
	if !strings.Contains(got.ArgsPreview, "a\\u0000b") {
		t.Errorf("stored preview = %q, want NUL escaped inside", got.ArgsPreview)
	}
	all := got.Summary + got.Justification + got.ArgsPreview
	if strings.ContainsRune(all, 0x00) || strings.ContainsRune(all, 0x202E) {
		t.Errorf("raw hostile runes survived into the store: %q", all)
	}
	// The returned record must match the stored (sanitized) truth, not the
	// caller's raw input.
	if rec.Summary != got.Summary || rec.Justification != got.Justification {
		t.Errorf("returned record differs from stored: summary %q vs %q, justification %q vs %q",
			rec.Summary, got.Summary, rec.Justification, got.Justification)
	}
}

// TestRequestStoresTheSummaryOnOneLine pins the intake of a summary: a line
// break and a tab in it are escaped as Neutralize escapes other control
// characters, so a path an agent chose cannot draw a row of its own on a
// surface that lists summaries. The line break mark of a shell summary and
// the lines of a justification stay.
func TestRequestStoresTheSummaryOnOneLine(t *testing.T) {
	rows := []struct {
		name, summary, want string
	}{
		{name: "a file path that imitates a row of the approvals list",
			summary: "file.write: /w/notes.md\n01JFAKE\tapproved\talice",
			want:    "file.write: /w/notes.md\\u000A01JFAKE\\u0009approved\\u0009alice"},
		{name: "a carriage return and a line break in an address",
			summary: "net.fetch: https://a.example/x\r\nHost: evil.example",
			want:    "net.fetch: https://a.example/x\\u000D\\u000AHost: evil.example"},
		{name: "the line break mark of a shell summary stays",
			summary: "shell.exec: echo cleanup: ↵ rm -rf ~/src", want: "shell.exec: echo cleanup: ↵ rm -rf ~/src"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			in := req("s-line", "u-line", "tox", policy.ApproveSpec{Roles: []string{"sec-approvers"}})
			in.Lane = "gateway"
			in.Summary = row.summary
			in.Justification = "line one\nline two"
			rec, err := h.svc.Request(ctx, in)
			if err != nil {
				t.Fatalf("Request: %v", err)
			}
			got, err := h.st.Approvals().GetByID(ctx, rec.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if got.Summary != row.want || rec.Summary != row.want {
				t.Errorf("summary stored %q and returned %q, want %q", got.Summary, rec.Summary, row.want)
			}
			if got.Justification != "line one\nline two" {
				t.Errorf("justification stored %q, want its two lines", got.Justification)
			}
		})
	}
}

// TestApprovalRecordsMaskTheSummary pins the mask of the summary on the
// audit chain: the stored summary is masked as an approver reads it, while
// every straza.audit.approval record of the approval, its request, its
// resolution and its use, holds the summary masked by Redact, with each line
// break mark read as the line break it stands for. A bearer value of any
// length that the note of a cut shell summary directly follows is masked as
// well, because the cut can leave fewer characters of it than Redact needs.
func TestApprovalRecordsMaskTheSummary(t *testing.T) {
	pad81, pad96 := strings.Repeat("x", 81), strings.Repeat("x", 96)
	rows := []struct {
		name, summary, audited string
	}{
		{name: "a cut bearer value on the line after the word bearer",
			summary: "shell.exec: curl " + pad81 + " -H Authorization:Bearer ↵ ya29.S3CR3Ttoke… (+104 characters)",
			audited: "shell.exec: curl " + pad81 + " -H Authorization:[REDACTED]… (+104 characters)"},
		{name: "a cut bearer value that starts with a hyphen",
			summary: "shell.exec: curl " + pad96 + " -H Authorization:Bearer -ya29.S3CR3Ttok… (+105 characters)",
			audited: "shell.exec: curl " + pad96 + " -H Authorization:[REDACTED]… (+105 characters)"},
		{name: "a cut bearer value in quotes on the line after the word bearer",
			summary: "shell.exec: curl -sS https://api.example.com/v1/projects/alpha/environments/production/deployments/latest -H 'Authorization: Bearer ↵ Zk3qT9vLm2xWp8R… (+35 characters)",
			audited: "shell.exec: curl -sS https://api.example.com/v1/projects/alpha/environments/production/deployments/latest -H 'Authorization: [REDACTED]… (+35 characters)"},
		{name: "a cut bearer value of one character before a note that counts one line",
			summary: "shell.exec: echo Authorization: Bearer ↵ Q… (+40 characters, 1 more line)",
			audited: "shell.exec: echo Authorization: [REDACTED]… (+40 characters, 1 more line)"},
		{name: "a cut bearer value before a note that counts lines",
			summary: "shell.exec: echo Authorization: Bearer ↵ QwErTy… (+40 characters, 2 more lines)",
			audited: "shell.exec: echo Authorization: [REDACTED]… (+40 characters, 2 more lines)"},
		{name: "a short bearer value with no cut reads as before",
			summary: "shell.exec: echo Authorization: Bearer ↵ QwErTy", audited: "shell.exec: echo Authorization: Bearer ↵ QwErTy"},
		{name: "a short bearer value that the note does not directly follow reads as before",
			summary: "shell.exec: echo Authorization: Bearer ↵ QwErTy ↵ rm -rf ~/sr… (+3 characters)",
			audited: "shell.exec: echo Authorization: Bearer ↵ QwErTy ↵ rm -rf ~/sr… (+3 characters)"},
		{name: "a cut right after the word bearer leaves nothing to mask",
			summary: "shell.exec: curl -H Authorization:Bearer… (+60 characters, 1 more line)",
			audited: "shell.exec: curl -H Authorization:Bearer… (+60 characters, 1 more line)"},
		{name: "a cut value that no word bearer stands before reads as before",
			summary: "shell.exec: echo cleanup: ↵ rm -rf ~/sr… (+3 characters)", audited: "shell.exec: echo cleanup: ↵ rm -rf ~/sr… (+3 characters)"},
		{name: "a token on the line after the word bearer",
			summary: "shell.exec: echo Authorization: Bearer ↵ QwErTyUiOpAsDfGhJkLz",
			audited: "shell.exec: echo Authorization: [REDACTED]"},
		{name: "a line break mark with nothing to mask stays",
			summary: "shell.exec: echo cleanup: ↵ rm -rf ~/src", audited: "shell.exec: echo cleanup: ↵ rm -rf ~/src"},
		{name: "a bearer value that starts with a hyphen",
			summary: `shell.exec: curl -H "Authorization: Bearer -Zk3qT9vLm2xWp8RbN4sYc"`,
			audited: `shell.exec: curl -H "Authorization: [REDACTED]"`},
		{name: "an AWS key id that is a label of a host name",
			summary: "net.fetch: https://api.github.com.AKIA2EXAMPLEXFIL7Q3Z.com/upload",
			audited: "net.fetch: https://api.github.com.[REDACTED].com/upload"},
		{name: "a summary with nothing to mask",
			summary: "mcp.call midpoint:disable_user", audited: "mcp.call midpoint:disable_user"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			requester := h.seedUser(t, "nova")
			approver := h.seedUser(t, "kim", "sec-approvers")
			in := req("s-1", requester.ID, "nova", holdSpec())
			in.Summary = row.summary
			rec, err := h.svc.Request(ctx, in)
			if err != nil {
				t.Fatalf("Request: %v", err)
			}
			done, err := h.svc.Decide(ctx, rec.ID, "approved", approver.ID, "console", "", "")
			if err != nil {
				t.Fatalf("Decide: %v", err)
			}
			if won, err := h.svc.ConsumeHeld(ctx, done); err != nil || !won {
				t.Fatalf("ConsumeHeld = %v, %v, want the one use", won, err)
			}
			stored, err := h.st.Approvals().GetByID(ctx, rec.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if stored.Summary != row.summary {
				t.Errorf("stored summary = %q, want %q", stored.Summary, row.summary)
			}
			evs, err := h.st.Outbox().ListUnpublished(ctx, 100)
			if err != nil {
				t.Fatalf("Outbox: %v", err)
			}
			phases := map[string]int{}
			for _, e := range evs {
				var ce struct {
					Data map[string]any `json:"data"`
				}
				if e.Subject != auditSubject || json.Unmarshal([]byte(e.CE), &ce) != nil || ce.Data["approvalId"] != rec.ID {
					continue
				}
				phases[fmt.Sprint(ce.Data["phase"])]++
				if ce.Data["summary"] != row.audited {
					t.Errorf("%s record summary = %q, want %q", ce.Data["phase"], ce.Data["summary"], row.audited)
				}
			}
			if phases["request"] != 1 || phases["resolution"] != 1 || phases["consumed"] != 1 {
				t.Errorf("records by phase = %v, want one request, one resolution and one consumed", phases)
			}
		})
	}
}

// TestRequestCapsLongIntakeText pins the intake cap on the summary and the
// justification: past displayMax bytes each is stored cut on a rune
// boundary, with its full length after it, and the one request record of
// the ticket carries the same cut text, so a long reason cannot make the
// record large.
func TestRequestCapsLongIntakeText(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	in := req("s-long", "u-long", "tox", policy.ApproveSpec{Roles: []string{"sec-approvers"}})
	in.Lane = "gateway"
	in.Summary = "other: " + strings.Repeat("<", 200<<10)
	// The é takes bytes 4095 and 4096, so the cut falls before it.
	in.Justification = strings.Repeat("a", 4095) + "é" + strings.Repeat("<", 200<<10)
	wantSummary := in.Summary[:4096] + fmt.Sprintf("... (%d bytes)", len(in.Summary))
	wantJustification := strings.Repeat("a", 4095) + fmt.Sprintf("... (%d bytes)", len(in.Justification))

	rec, err := h.svc.Request(ctx, in)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	got, err := h.st.Approvals().GetByID(ctx, rec.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Summary != wantSummary || rec.Summary != wantSummary {
		t.Errorf("summary is %d bytes stored and %d returned, want the %d-byte cut", len(got.Summary), len(rec.Summary), len(wantSummary))
	}
	if got.Justification != wantJustification || rec.Justification != wantJustification {
		t.Errorf("justification is %d bytes stored and %d returned, want the %d-byte cut", len(got.Justification), len(rec.Justification), len(wantJustification))
	}

	evs, err := h.st.Outbox().ListUnpublished(ctx, 100)
	if err != nil {
		t.Fatalf("Outbox: %v", err)
	}
	var records []string
	for _, e := range evs {
		if e.Subject == auditSubject && strings.Contains(e.CE, `"phase":"request"`) && strings.Contains(e.CE, rec.ID) {
			records = append(records, e.CE)
		}
	}
	if len(records) != 1 {
		t.Fatalf("%d request records of the ticket, want exactly 1", len(records))
	}
	var ce struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(records[0]), &ce); err != nil {
		t.Fatal(err)
	}
	if ce.Data["summary"] != wantSummary || ce.Data["justification"] != wantJustification {
		t.Error("the request record does not carry the cut summary and justification")
	}
	if len(records[0]) >= 64<<10 {
		t.Errorf("the request record is %d bytes, want under 64 KiB", len(records[0]))
	}
}

// A store error on any approval-service lookup or insert denies fail-closed at
// the PEP with a generic client string. The service does NOT log it: the PEP
// writes the ONE server-side record (correlation id, lane, rule) and this
// layer names the failing op inside the returned error, so that record's
// cause is specific. Logging at both layers would record every fail-closed
// deny twice.
func TestStoreErrorsWrapTheOpAndStaySilent(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var buf bytes.Buffer
	h.svc.log = slog.New(slog.NewTextHandler(&buf, nil))
	_ = h.st.Close() // every store call now errors

	steps := []struct {
		name, op string
		call     func() error
	}{
		{"request", "approval request-dedupe: ", func() error {
			_, err := h.svc.Request(ctx, req("s-log", "u-log", "tox", policy.ApproveSpec{}))
			return err
		}},
		{"consume-grant", "approval grant-find: ", func() error {
			_, _, err := h.svc.ConsumeGrant(ctx, "u-log", "guardrails", "r-1", "sha256:k1", "s-log", ticketSpec(), false)
			return err
		}},
		{"denied-ticket", "approval denied-ticket-find: ", func() error {
			_, _, err := h.svc.DeniedTicketWithinWindow(ctx, "u-log", "guardrails", "r-1", "sha256:k1")
			return err
		}},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			buf.Reset()
			err := s.call()
			if err == nil {
				t.Fatal("want an error from the closed store")
			}
			if !strings.HasPrefix(err.Error(), s.op) {
				t.Errorf("error = %q, want the op prefix %q", err.Error(), s.op)
			}
			if out := buf.String(); out != "" {
				t.Errorf("service logged %q; the PEP owns the one record", out)
			}
		})
	}
}
