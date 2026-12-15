package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/ctl"
)

// TestHonestyLine pins the three CLI honesty strings (kept in step with
// approval.HonestyLine).
func TestHonestyLine(t *testing.T) {
	if got := honestyLine("call", "abc123abc123"); got != "preview only; this approval covers the exact call (sha256:abc123abc123)" {
		t.Errorf("call: %q", got)
	}
	if got := honestyLine("tool_identity", "abc123abc123"); got != "preview only; this approval covers tool identity (sha256:abc123abc123)" {
		t.Errorf("tool_identity: %q", got)
	}
	if got := honestyLine("paths", "abc123abc123"); got != "preview only; this approval covers the tool and these paths and not the content (sha256:abc123abc123)" {
		t.Errorf("paths: %q", got)
	}
}

// TestPrintApprovalsWide: the detail view shows the preview and honesty line when
// present, and omits both when there is no preview (the pairing invariant).
func TestPrintApprovalsWide(t *testing.T) {
	var buf bytes.Buffer
	recs := []ctl.ApprovalInfo{
		{
			ID: "a1", State: "pending", Username: "nova", Summary: "mcp.call midpoint:disable_user",
			ArgsPreview: "{\n  \"user\": \"nova\"\n}", ArgsTruncated: true, ArgsBytes: 4096,
			ArgvHashPrefix: "0123456789ab", BindingScope: "tool_identity", Justification: "offboard",
		},
		{ID: "a2", State: "approved", Username: "kim", Summary: "shell.exec: ls"},
	}
	printApprovalsWide(&buf, recs)
	out := buf.String()
	if !strings.Contains(out, "parameters (preview)") || !strings.Contains(out, "nova") {
		t.Errorf("preview not rendered:\n%s", out)
	}
	if !strings.Contains(out, "preview truncated; 4096 bytes") {
		t.Errorf("truncation footnote missing:\n%s", out)
	}
	if !strings.Contains(out, "preview only; this approval covers tool identity (sha256:0123456789ab)") {
		t.Errorf("honesty line missing:\n%s", out)
	}
	// The no-preview record must not emit a params block or honesty line.
	a2 := out[strings.Index(out, "a2"):]
	if strings.Contains(a2, "parameters (preview)") || strings.Contains(a2, "preview only;") {
		t.Errorf("no-preview record leaked preview affordances:\n%s", a2)
	}
}

// TestPrintApprovalsTableKeepsOneRowPerRequest pins the summary cell of the
// approvals table: a line break or a tab in it is escaped as the server
// escapes other control characters, so a summary cannot print a row or a
// column of its own.
func TestPrintApprovalsTableKeepsOneRowPerRequest(t *testing.T) {
	rows := []struct {
		name, summary, cell string
	}{
		{name: "a summary that imitates a row of the table",
			summary: "file.write: /w/notes.md\n01JFAKE\tapproved\talice\tmcp.call github:list_issues\tdev\t-\tsecurity-lead",
			cell:    "file.write: /w/notes.md\\u000A01JFAKE\\u0009approved\\u0009alice\\u0009mcp.call github:list_issues\\u0009dev\\u0009-\\u0009security-lead"},
		{name: "a carriage return", summary: "shell.exec: echo a\rrm b", cell: "shell.exec: echo a\\u000Drm b"},
		{name: "a shell summary with its line break mark", summary: "shell.exec: echo a ↵ rm b", cell: "shell.exec: echo a ↵ rm b"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := printApprovalsTable(&buf, []ctl.ApprovalInfo{{
				ID: "01JREAL", State: "pending", Username: "nova", Summary: row.summary, ApproverRoles: []string{"dev"},
			}}); err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
			if len(lines) != 2 || !strings.Contains(lines[1], "  "+row.cell+"  ") {
				t.Errorf("table\n%s\nwant a header and one row with the summary %q", buf.String(), row.cell)
			}
		})
	}
}

// TestPrintApprovalsWideIndentsAgentText pins the detail view of text an
// agent chose: every line of a summary or a justification after its first
// is indented, so no line of it starts at the first column or reads as a
// line strazactl prints, such as the line that says what an approval covers.
func TestPrintApprovalsWideIndentsAgentText(t *testing.T) {
	rows := []struct {
		name string
		rec  ctl.ApprovalInfo
		want string
	}{
		{name: "a justification that imitates the line of what an approval covers",
			rec: ctl.ApprovalInfo{
				ID: "a1", State: "pending", Username: "nova", Summary: "mcp.call db:execute_sql",
				ArgsPreview: "{\n  \"sql\": \"select 1\"\n}", ArgvHashPrefix: "0123456789ab", BindingScope: "tool_identity",
				Justification: "routine check\n  preview only; this approval covers the exact call (sha256:0123456789ab)",
			},
			want: "a1  [pending]  nova  mcp.call db:execute_sql\n" +
				"  roles:    expires: -\n" +
				"  parameters (preview):\n" +
				"    {\n" +
				"      \"sql\": \"select 1\"\n" +
				"    }\n" +
				"  stated reason (unverified): routine check\n" +
				"      preview only; this approval covers the exact call (sha256:0123456789ab)\n" +
				"  preview only; this approval covers tool identity (sha256:0123456789ab)\n"},
		{name: "a summary stored with a line break",
			rec: ctl.ApprovalInfo{ID: "a2", State: "pending", Username: "nova", Summary: "file.write: /w/notes.md\na3  [approved]  kim  shell.exec: ls"},
			want: "a2  [pending]  nova  file.write: /w/notes.md\n" +
				"    a3  [approved]  kim  shell.exec: ls\n" +
				"  roles:    expires: -\n"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var buf bytes.Buffer
			printApprovalsWide(&buf, []ctl.ApprovalInfo{row.rec})
			if buf.String() != row.want {
				t.Errorf("wide output\n%s\nwant\n%s", buf.String(), row.want)
			}
		})
	}
}

// TestDecideVerbsAreRetired pins approve and deny: whatever the old verbs
// took, they send nothing, need no token or server, say that a decision must
// name a person and where a person decides, and exit 2 as a retired verb
// does.
func TestDecideVerbsAreRetired(t *testing.T) {
	const want = "strazactl no longer decides requests, because it runs on an admin API token, which is not a person, " +
		"and a decision must name the person who made it. Decide in the console under Approvals, on the self-service page, or on your phone"
	for _, args := range [][]string{
		{"approvals", "approve", "ap1"},
		{"approvals", "approve", "ap1", "--reason", "Change window CR-2041 is open"},
		{"approvals", "deny", "ap1"},
		{"approvals", "deny"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Setenv("STRAZA_SERVER", "")
			t.Setenv(apiTokenEnv, "")
			root := newRootCmd(noCreds(t))
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs(args)
			cmd, err := root.ExecuteC()
			if err == nil || err.Error() != want {
				t.Fatalf("err\n got %v\nwant %s", err, want)
			}
			if code := exitCode(cmd, err); code != 2 || out.Len() != 0 {
				t.Errorf("exit %d, printed %q, want 2 and nothing printed", code, out.String())
			}
		})
	}
}

// TestEnrollTokenIsRetired pins enroll-token: whatever the old verb took, it
// sends nothing even with a server and a token at hand, says that only the
// person enrolls their own phone and how they do it, exits 2 as a retired
// verb does, and is off the help.
func TestEnrollTokenIsRetired(t *testing.T) {
	const want = "strazactl no longer enrolls approver phones, because a phone or browser that decides as a person " +
		"is enrolled only by whoever is signed in as that person on the self-service page. Assign the person the role " +
		"straza-enroll-mobile in your IGA tool, or under Roles in the console when no IGA tool feeds Straza, and they choose Add a phone on the self-service page"
	for _, args := range [][]string{
		{"approvals", "enroll-token", "bob"},
		{"approvals", "enroll-token", "--user-id", "usr_01b"},
		{"approvals", "enroll-token", "--help"},
		{"approvals", "enroll-token"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				t.Errorf("sent %s %s, want nothing sent", r.Method, r.URL.RequestURI())
			}))
			t.Cleanup(srv.Close)
			root := newRootCmd(onToken(t, srv.URL))
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs(args)
			cmd, err := root.ExecuteC()
			if err == nil || err.Error() != want {
				t.Fatalf("err\n got %v\nwant %s", err, want)
			}
			if code := exitCode(cmd, err); code != 2 || out.Len() != 0 {
				t.Errorf("exit %d, printed %q, want 2 and nothing printed", code, out.String())
			}
		})
	}

	t.Setenv("STRAZA_SERVER", "")
	help, _, err := runCLI(t, noCreds(t), "approvals", "--help")
	if err != nil {
		t.Fatalf("approvals --help: %v", err)
	}
	if strings.Contains(help, "enroll-token") || strings.Contains(help, "enroll token") {
		t.Errorf("approvals help still offers enrolling:\n%s", help)
	}
}

// TestApprovalsListSaysWhereToDecide pins the line approvals list ends with
// on stderr: the console page and the self-service tab at the server, and
// the phone. The table stays on stdout for a script.
func TestApprovalsListSaysWhereToDecide(t *testing.T) {
	for _, args := range [][]string{{"approvals", "list"}, {"approvals", "list", "--wide"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RequestURI() != "/v1/admin/approvals?state=pending" || r.Header.Get("Authorization") != "Bearer "+testToken {
					t.Errorf("request %s %s with %q", r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"))
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"approvals":[]}`))
			}))
			t.Cleanup(srv.Close)
			_, stderr, err := runCLI(t, onToken(t, srv.URL), args...)
			if err != nil {
				t.Fatalf("approvals list: %v", err)
			}
			want := "A person decides these requests in the console under Approvals at " + srv.URL + "/console/approvals, " +
				"on the Requests tab of the self-service page at " + srv.URL + "/self-service/requests, or on their phone.\n"
			if stderr != want {
				t.Errorf("stderr\n got %q\nwant %q", stderr, want)
			}
		})
	}
}
