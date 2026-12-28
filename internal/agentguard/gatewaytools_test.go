package agentguard

import (
	"strings"
	"testing"
)

// TestGatewayToolsAcrossHarnesses pins that a tool the gateway listed is found
// under the name each harness gives it in a hook, after Normalize split that
// name, and that no other name is. A name that Codex shortened ends with "_"
// and 12 hex digits of a SHA-1, and so does one that two tools would share. The
// cap is 64 bytes in Codex 0.146 and 128 in Codex 0.171.
func TestGatewayToolsAcrossHarnesses(t *testing.T) {
	adapters, err := LoadAdapters()
	if err != nil {
		t.Fatal(err)
	}
	const hash = "_0123456789ab"
	long := "report-archive__find_every_report_of_a_customer_between_two_dates"
	longer := "invoice-archive__find_every_invoice_of_a_customer_between_two_dates_and_send_each_of_them_to_the_person_who_asked_for_it"
	if len(longer) <= 115 {
		t.Fatalf("the longer name has %d bytes, want one that Codex 0.171 cuts", len(longer))
	}
	listed := []string{"demo-tools__echo", "demo-tools__a__b", "demo-tools__a.b", "straza__whoami", "echo_alone", "demo-_x", "demo-tools__", "__x",
		long, longer}
	under := func(name string) string { return strings.NewReplacer("-", "_", ".", "_").Replace(name) }
	for _, tc := range []struct {
		name, harness, tool string
		want                bool
	}{
		{"a namespaced tool", "claude-code", "demo-tools__echo", true},
		{"a namespaced tool on gemini", "gemini", "demo-tools__echo", true},
		{"a namespaced tool on codex", "codex", "demo_tools__echo", true},
		{"a tool with a double underscore", "claude-code", "demo-tools__a__b", true},
		{"a tool with a dot on codex", "codex", "demo_tools__a_b", true},
		{"the gateway's own tool", "claude-code", "straza__whoami", true},
		{"the gateway's own tool on codex", "codex", "straza__whoami", true},
		{"the gateway's own tool on gemini", "gemini", "straza__whoami", true},
		{"a tool of a server's own endpoint", "claude-code", "echo_alone", true},
		{"a name that splits only once it is rewritten", "claude-code", "demo-_x", true},
		{"the same on codex", "codex", "demo__x", true},
		{"a name with an empty tool", "codex", "demo_tools__", true},
		{"a name with an empty app", "codex", "__x", true},
		{"a long name that no harness cuts", "claude-code", long, true},
		{"a long name cut at 64 bytes", "codex", under(long)[:38] + hash, true},
		{"a longer name cut at 64 bytes", "codex", under(longer)[:38] + hash, true},
		{"a longer name cut at 128 bytes", "codex", under(longer)[:102] + hash, true},
		{"a name that two tools would share", "codex", "demo_tools__echo" + hash, true},

		{"another tool", "claude-code", "demo-tools__delete", false},
		{"another app", "claude-code", "demo__echo", false},
		{"the start of a tool", "claude-code", "demo-tools__ech", false},
		{"more than a tool", "claude-code", "demo-tools__echoes", false},
		{"no tool", "claude-code", "", false},
		{"a cut name with another start", "codex", "report_archive__drop_every_report_of_a_c"[:38] + hash, false},
		{"a cut name that is too short for a cap", "codex", under(long)[:37] + hash, false},
		{"a cut name as long as its tool", "codex", under(long)[:len(long)-len(hash)] + hash, false},
		{"a cut name that ends with no hash", "codex", under(long)[:38] + "_0123456789xy", false},
		{"a hash alone", "codex", hash[1:], false},
		{"an unknown name with a hash", "codex", "demo_tools__delete" + hash, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := GatewayTools{}
			for _, name := range listed {
				if !tools.Add(name) || tools.Add(name) {
					t.Errorf("%s is not new once", name)
				}
			}
			payload := map[string]any{"hook_event_name": "PreToolUse", "tool_name": "mcp__straza__" + tc.tool, "tool_input": map[string]any{}}
			if tc.harness == "gemini" {
				payload = map[string]any{"hook_event_name": "BeforeTool", "tool_name": "mcp_straza_x",
					"mcp_context": map[string]any{"server_name": "straza", "tool_name": tc.tool}}
			}
			n, err := Normalize(adapters[tc.harness], payload)
			if err != nil || !n.GatewayProxied {
				t.Fatalf("%+v, %v", n, err)
			}
			if got := tools.Has(n.Event.App, n.Event.ToolName); got != tc.want {
				t.Errorf("%s, read as app %q and tool %q, is listed: %v, want %v", tc.tool, n.Event.App, n.Event.ToolName, got, tc.want)
			}
			if (GatewayTools{}).Has(n.Event.App, n.Event.ToolName) {
				t.Error("an empty list has the tool")
			}
		})
	}
}
