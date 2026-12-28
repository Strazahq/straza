package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestAdminRefusedTargetIsCut pins that the target of a refusal, which the
// caller chooses in the path, takes at most 256 bytes and the mark in the
// record and in the log line. An id of up to 256 bytes is whole in both.
func TestAdminRefusedTargetIsCut(t *testing.T) {
	t.Parallel()
	logger, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = logger }})
	grantAdmin(t, app, seedIdentity(t, app).ID)
	session, _ := checkinToken(t, app, base)
	_, auditor := mintConnectToken(t, base, session, "auditor", "audit:read")
	cases := []struct{ name, id, want string }{
		{"a short id is whole", "u-1", "u-1"},
		{"256 bytes are whole", strings.Repeat("a", 256), strings.Repeat("a", 256)},
		{"257 bytes are cut", strings.Repeat("a", 257), strings.Repeat("a", 256) + "…"},
		{"5,000 bytes are cut", strings.Repeat("a", 5000), strings.Repeat("a", 256) + "…"},
		{"a cut never splits a character", strings.Repeat("a", 255) + strings.Repeat("€", 100), strings.Repeat("a", 255) + "…"},
		{"a long id of bytes that start no character", strings.Repeat("\x80", 5000), "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			since := outboxSince(t, app)
			logs.Reset()
			code, raw, _ := adminBytes(t, http.MethodDelete, base+"/v1/admin/users/"+url.PathEscape(tc.id), auditor, "", nil)
			if code != http.StatusForbidden {
				t.Fatalf("the delete = %d %s, want 403", code, raw)
			}
			refused := since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == actionAdminRefused })
			if len(refused) != 1 {
				t.Fatalf("the delete wrote %d admin.refused records, want 1", len(refused))
			}
			if got := refused[0]["target"]; got != tc.want {
				t.Errorf("the record's target = %q, want %q", got, tc.want)
			}
			var lines []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, `msg="admin change refused"`) {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 || !strings.Contains(lines[0], " target="+tc.want+" ") {
				t.Errorf("the log lines are %q, want one with target=%s", lines, tc.want)
			}
		})
	}
}

// TestAdminRefusedTargetOfANamedRoute pins the target of a refusal on a
// route whose path holds a name: the name, of a policy set among others, as
// an id is on the routes that hold one. The save of a policy set names its
// set in the body alone, and a caller without the area is refused before
// the body is read, so that record has no target.
func TestAdminRefusedTargetOfANamedRoute(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	grantAdmin(t, app, seedIdentity(t, app).ID)
	session, _ := checkinToken(t, app, base)
	_, auditor := mintConnectToken(t, base, session, "auditor", "audit:read")
	for _, row := range []struct{ method, path, body, route, target string }{
		{http.MethodPost, "/v1/admin/policies/ticket-guard/activate", `{"status":"draft"}`, "/v1/admin/policies/{name}/activate", "ticket-guard"},
		{http.MethodDelete, "/v1/admin/policies/ticket-guard", "", "/v1/admin/policies/{name}", "ticket-guard"},
		{http.MethodPost, "/v1/admin/sinks/siem/replay", `{}`, "/v1/admin/sinks/{name}/replay", "siem"},
		{http.MethodPost, "/v1/admin/approvals/channels/slack/test", "", "/v1/admin/approvals/channels/{name}/test", "slack"},
		{http.MethodPut, "/v1/admin/policies", driftProbeV1, "/v1/admin/policies", ""},
	} {
		since := outboxSince(t, app)
		if code, raw, _ := adminBytes(t, row.method, base+row.path, auditor, "application/json", []byte(row.body)); code != http.StatusForbidden {
			t.Errorf("%s %s = %d %s, want 403", row.method, row.path, code, raw)
		}
		refused := since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == actionAdminRefused })
		if len(refused) != 1 || refused[0]["route"] != row.method+" "+row.route {
			t.Errorf("%s %s wrote %v, want one admin.refused record of its route", row.method, row.path, refused)
			continue
		}
		if got, _ := refused[0]["target"].(string); got != row.target {
			t.Errorf("%s %s names the target %q, want %q", row.method, row.path, got, row.target)
		}
	}
}
