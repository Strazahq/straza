package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/policy"
)

func previewApp(enabled bool) *App {
	return &App{cfg: config.Config{Approval: config.Approval{Preview: config.ApprovalPreview{Enabled: enabled}}}}
}

// TestMCPPreviewStripsJustification: the injected _straza_justification never
// appears in the preview (it is stripped before the preview is built, exactly as
// the gateway lane does), while the real arguments survive.
func TestMCPPreviewStripsJustification(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"user":"nova","_straza_justification":"offboard the leaver"}`)
	cleaned, just := stripJustification(raw)
	if just != "offboard the leaver" {
		t.Fatalf("stripJustification lost the reason: %q", just)
	}
	p := previewApp(true).mcpArgsPreview(cleaned)
	if strings.Contains(p.preview, "_straza_justification") || strings.Contains(p.preview, "offboard the leaver") {
		t.Errorf("justification leaked into preview: %q", p.preview)
	}
	if !strings.Contains(p.preview, "nova") {
		t.Errorf("real argument dropped from preview: %q", p.preview)
	}
}

// TestMCPPreviewNoHTMLEscapes: the preview is a stored plain-text artifact
// rendered by non-HTML surfaces (mobile Compose Text, Slack mrkdwn); Go's
// encoder default of \u-escaping < > & belongs to HTML embedding, not here,
// and would leak literal backslash-u text onto approver phones. The
// printable trio must survive verbatim; the
// neutralize pass's own escapes (C0, bidi, zero-width) are separate and stay.
func TestMCPPreviewNoHTMLEscapes(t *testing.T) {
	t.Parallel()
	p := previewApp(true).mcpArgsPreview(json.RawMessage(`{"body":"<p>a & b</p>"}`))
	if !strings.Contains(p.preview, `<p>a & b</p>`) {
		t.Errorf("printable < > & must survive verbatim, got %q", p.preview)
	}
	if strings.Contains(p.preview, `\u003c`) || strings.Contains(p.preview, `\u0026`) {
		t.Errorf("encoder HTML escapes leaked into stored preview: %q", p.preview)
	}
}

// TestMCPPreviewCutKeepsShortArgumentsWhole pins the cut of a long MCP call:
// the stored text stays valid JSON, short arguments stay whole and come
// before the long one, and the record is marked cut.
func TestMCPPreviewCutKeepsShortArgumentsWhole(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("The login times out after 30 seconds. ", 200)
	raw, _ := json.Marshal(map[string]any{"repo": "acme/api", "title": "Fix the login timeout", "body": body})
	p := previewApp(true).mcpArgsPreview(raw)
	if !p.truncated || len(p.preview) > 2048 || p.bytes <= 2048 {
		t.Fatalf("truncated = %v at %d bytes of %d, want a cut within 2048", p.truncated, len(p.preview), p.bytes)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(p.preview), &args); err != nil {
		t.Fatalf("stored preview is not JSON (%v): %q", err, p.preview)
	}
	if args["repo"] != "acme/api" || args["title"] != "Fix the login timeout" || !strings.Contains(args["body"], "bytes elided") {
		t.Errorf("arguments = %q", args)
	}
	repo, title, cut := strings.Index(p.preview, `"repo"`), strings.Index(p.preview, `"title"`), strings.Index(p.preview, `"body"`)
	if repo >= cut || title >= cut {
		t.Errorf("repo at %d and title at %d, want both before body at %d: %q", repo, title, cut, p.preview)
	}
}

// TestPreviewKnobOff: with the knob off, no preview is computed for either lane.
func TestPreviewKnobOff(t *testing.T) {
	t.Parallel()
	off := previewApp(false)
	if p := off.mcpArgsPreview(json.RawMessage(`{"user":"nova"}`)); p.preview != "" || p.bytes != 0 || p.truncated {
		t.Errorf("mcp preview computed with knob off: %+v", p)
	}
	if p := off.commandArgsPreview("rm -rf /tmp/x"); p.preview != "" || p.bytes != 0 {
		t.Errorf("command preview computed with knob off: %+v", p)
	}
}

// TestMCPPreviewEmptyArgsIsBraces: an mcp call with absent/empty/null arguments
// stores "{}" (never empty) so absence always means "no preview available",
// never "no arguments".
func TestMCPPreviewEmptyArgsIsBraces(t *testing.T) {
	t.Parallel()
	on := previewApp(true)
	for _, in := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("{}"), json.RawMessage("null")} {
		if p := on.mcpArgsPreview(in); p.preview != "{}" {
			t.Errorf("mcpArgsPreview(%q) = %q, want {}", string(in), p.preview)
		}
	}
}

// TestCommandPreviewEmpty: a command lane with no command yields no preview
// (nothing concrete to show, e.g. a described mcp action).
func TestCommandPreviewEmpty(t *testing.T) {
	t.Parallel()
	if p := previewApp(true).commandArgsPreview(""); p.preview != "" {
		t.Errorf("empty command must yield no preview, got %q", p.preview)
	}
}

// TestClampShellSummary: the shell summary is redacted, single-lined, display
// safe, and capped at 160 runes with a trailing ellipsis.
func TestClampShellSummary(t *testing.T) {
	t.Parallel()
	// redaction + whitespace collapse
	got := clampShellSummary("deploy   --token wat_0123456789abcdefghijklmnopqrstuvwx\n--env prod")
	if strings.Contains(got, "wat_0123456789") {
		t.Errorf("secret survived summary: %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("summary is not single-line: %q", got)
	}
	// cap at 160 runes
	long := clampShellSummary(strings.Repeat("x", 500))
	if r := []rune(long); len(r) > 160 {
		t.Errorf("summary %d runes, over 160", len(r))
	}
	if !strings.HasSuffix(long, "…") {
		t.Errorf("clamped summary must end with ellipsis: %q", long)
	}
}

// TestApproveSummaryShellClamped: approveSummary runs a shell command through the
// clamp (bounded, redacted) while leaving the mcp summary untouched.
func TestApproveSummaryShellClamped(t *testing.T) {
	t.Parallel()
	shell := approveSummary(policy.Event{Tool: policy.ToolShellExec, Command: "curl -H 'Authorization: Bearer " + strings.Repeat("t", 40) + "'"})
	if !strings.HasPrefix(shell, "shell.exec: ") || strings.Contains(shell, strings.Repeat("t", 40)) {
		t.Errorf("shell summary not clamped/redacted: %q", shell)
	}
	mcp := approveSummary(policy.Event{Tool: policy.ToolMCPCall, App: "midpoint", ToolName: "disable_user"})
	if mcp != "mcp.call midpoint:disable_user" {
		t.Errorf("mcp summary changed: %q", mcp)
	}
	// An unclassified harness tool is named, so the approver sees which one.
	for ev, want := range map[*policy.Event]string{
		{Tool: policy.ToolOther, ToolName: "SubagentHandback"}: "other: SubagentHandback",
		{Tool: policy.ToolOther}:                               "other",
	} {
		if got := approveSummary(*ev); got != want {
			t.Errorf("other summary = %q, want %q", got, want)
		}
	}
}

// TestApprovalPayloadPreviewPairing: the admin payload emits argsPreview and its
// companions together, and the companions are ABSENT when there is no preview.
func TestApprovalPayloadPreviewPairing(t *testing.T) {
	t.Parallel()
	withPrev := toApprovalPayload(approval.Record{
		ID: "a1", State: approval.StatePending, Summary: "mcp.call midpoint:disable_user",
		ArgvHash: "sha256:0123456789abcdef", ArgsPreview: "{\n  \"user\": \"nova\"\n}", ArgsBytes: 17,
	})
	if withPrev.ArgsPreview == "" || withPrev.ArgvHashPrefix != "0123456789ab" || withPrev.BindingScope != approval.BindingToolIdentity {
		t.Errorf("preview companions not paired: %+v", withPrev)
	}
	b, _ := json.Marshal(withPrev)
	for _, k := range []string{"argsPreview", "argvHashPrefix", "bindingScope"} {
		if !strings.Contains(string(b), k) {
			t.Errorf("wire missing %q: %s", k, b)
		}
	}
	// No preview -> companions omitted entirely.
	noPrev := toApprovalPayload(approval.Record{ID: "a2", State: approval.StatePending, ArgvHash: "sha256:0123456789abcdef", Summary: "shell.exec: ls"})
	nb, _ := json.Marshal(noPrev)
	for _, k := range []string{"argsPreview", "argvHashPrefix", "bindingScope", "argsBytes"} {
		if strings.Contains(string(nb), k) {
			t.Errorf("empty-preview row leaked %q: %s", k, nb)
		}
	}
}

// TestApproverRowPreviewPairing: the mobile row uses the pinned snake_case names
// and pairs the companions with a present preview; an empty-preview row omits
// all five.
func TestApproverRowPreviewPairing(t *testing.T) {
	t.Parallel()
	pr := approval.PendingRow{
		ID: "a1", Summary: approval.SummaryView{Tool: "shell.exec"},
		ArgsPreview: "rm -rf /tmp/x", ArgsBytes: 13,
		ArgvHashPrefix: "0123456789ab", BindingScope: approval.BindingCall,
	}
	b, _ := json.Marshal(toApproverRow(pr, true))
	for _, k := range []string{`"args_preview"`, `"argv_hash_prefix"`, `"binding_scope"`, `"args_bytes"`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("wire missing %s: %s", k, b)
		}
	}
	empty, _ := json.Marshal(toApproverRow(approval.PendingRow{ID: "a2"}, true))
	for _, k := range []string{"args_preview", "argv_hash_prefix", "binding_scope", "args_bytes"} {
		if strings.Contains(string(empty), k) {
			t.Errorf("empty-preview approver row leaked %q: %s", k, empty)
		}
	}
}

// TestLocalToolPreviewShowsBoundCall pins the preview of a held call whose
// key binds its paths and input: first what the call acts on, a path per
// line, the address, the subagent type, the folder of a call that names no
// path or else the harness tool name, then an empty line and the input as
// indented JSON when the key binds it. It is redacted and cut by the same
// rule as every preview, so a long content keeps its start and its end and
// the path stays first.
func TestLocalToolPreviewShowsBoundCall(t *testing.T) {
	t.Parallel()
	in := func(v map[string]any) *ToolInput {
		b, _ := json.Marshal(v)
		return &ToolInput{Text: string(b)}
	}
	ev := func(tool, native string, paths ...string) policy.Event {
		return policy.Event{Kind: policy.EventToolPre, Tool: tool, Paths: paths, Workspace: "/w", NativeTool: native}
	}
	task := ev(policy.ToolTaskSpawn, "Task")
	task.Command = "general-purpose"
	big := strings.Repeat("a", 20<<10)
	rows := []struct {
		name    string
		app     *App
		ev      policy.Event
		in      *ToolInput
		bound   bool
		want    string // the whole preview, when set
		first   string
		has     []string
		hasNot  []string
		cut     bool
		summary string
	}{
		{name: "Write shows the path, an empty line and the content", app: previewApp(true),
			ev: ev(policy.ToolFileWrite, "Write", "/w/b.txt"), in: in(map[string]any{"file_path": "/w/b.txt", "content": "bravo"}), bound: true,
			want: "/w/b.txt\n\n{\n  \"content\": \"bravo\",\n  \"file_path\": \"/w/b.txt\"\n}"},
		{name: "Edit shows the old and the new string", app: previewApp(true),
			ev: ev(policy.ToolFileEdit, "Edit", "/w/b.txt"), in: in(map[string]any{"file_path": "/w/b.txt", "old_string": "one", "new_string": "two"}), bound: true,
			first: "/w/b.txt", has: []string{`"old_string": "one"`, `"new_string": "two"`}},
		{name: "WebFetch shows the address first", app: previewApp(true),
			ev: ev(policy.ToolNetFetch, "WebFetch", "https://a.example/x?q=1"), in: in(map[string]any{"url": "https://a.example/x?q=1", "prompt": "p"}), bound: true,
			first: "https://a.example/x?q=1", has: []string{`"prompt": "p"`}},
		{name: "Task shows the subagent type first and the prompt", app: previewApp(true),
			ev: task, in: in(map[string]any{"subagent_type": "general-purpose", "prompt": "alpha", "description": "d"}), bound: true,
			first: "general-purpose", has: []string{`"prompt": "alpha"`}},
		{name: "SendMessage shows its tool name first", app: previewApp(true),
			ev: ev(policy.ToolTaskSpawn, "SendMessage"), in: in(map[string]any{"to": "a1", "message": "hi"}), bound: true,
			first: "SendMessage", has: []string{`"message": "hi"`}},
		{name: "a Grep with no path shows the folder first", app: previewApp(true),
			ev: ev(policy.ToolFileRead, "Grep"), in: in(map[string]any{"pattern": "x"}), bound: true,
			first: "/w", has: []string{`"pattern": "x"`}},
		{name: "a kit write shows the path and no input", app: previewApp(true),
			ev: ev(policy.ToolFileWrite, "write_file", "/x"), want: "/x"},
		{name: "an input the key does not bind is not shown", app: previewApp(true),
			ev: ev(policy.ToolFileWrite, "write_file", "/x"), in: in(map[string]any{"content": "kit"}), want: "/x"},
		{name: "a 20 KiB content keeps its start and its end and the path first", app: previewApp(true),
			ev: ev(policy.ToolFileWrite, "Write", "/w/big.txt"), in: in(map[string]any{"file_path": "/w/big.txt", "content": big}), bound: true,
			first: "/w/big.txt", has: []string{"bytes elided"}, cut: true},
		{name: "a text sent with a hash is marked cut", app: previewApp(true),
			ev: ev(policy.ToolFileWrite, "Write", "/w/b.txt"),
			in: &ToolInput{Text: `{"content":"bravo","file_path":"/w/b.txt"}`, Hash: "sha256:" + strings.Repeat("ab", 32)}, bound: true,
			first: "/w/b.txt", has: []string{`"content": "bravo"`}, cut: true},
		{name: "a secret in the content is masked", app: previewApp(true),
			ev: ev(policy.ToolFileWrite, "Write", "/w/.env"), in: in(map[string]any{"file_path": "/w/.env", "content": "TOKEN=" + previewSampleToken}), bound: true,
			first: "/w/.env", hasNot: []string{previewSampleToken}},
		{name: "a relative path shows resolved", app: previewApp(true),
			ev: ev(policy.ToolFileWrite, "Write", "b.txt"), in: in(map[string]any{"file_path": "b.txt", "content": "bravo"}), bound: true,
			first: "/w/b.txt", summary: "file.write: /w/b.txt"},
		{name: "preview off gives nothing", app: previewApp(false),
			ev: ev(policy.ToolFileWrite, "Write", "/w/b.txt"), in: in(map[string]any{"file_path": "/w/b.txt", "content": "bravo"}), bound: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			p := row.app.localToolPreview(row.ev, row.in, row.bound)
			first, _, _ := strings.Cut(p.preview, "\n")
			switch {
			case !row.app.previewEnabled():
				if p != (argsPreview{}) {
					t.Errorf("preview with the knob off = %+v", p)
				}
			case row.want != "" && p.preview != row.want:
				t.Errorf("preview = %q, want %q", p.preview, row.want)
			case row.first != "" && first != row.first:
				t.Errorf("first line = %q, want %q (preview %q)", first, row.first, p.preview)
			case p.truncated != row.cut || len(p.preview) > 2048:
				t.Errorf("truncated = %v at %d bytes, want %v within 2048", p.truncated, len(p.preview), row.cut)
			}
			for _, s := range row.has {
				if !strings.Contains(p.preview, s) {
					t.Errorf("preview lacks %q: %q", s, p.preview)
				}
			}
			for _, s := range row.hasNot {
				if strings.Contains(p.preview, s) {
					t.Errorf("preview shows %q: %q", s, p.preview)
				}
			}
			if row.cut && !strings.HasSuffix(p.preview, "\"file_path\": \""+row.ev.Paths[0]+"\"\n}") {
				t.Errorf("cut preview lost the end of the input: %d bytes", len(p.preview))
			}
			if row.summary != "" && approveSummary(row.ev) != row.summary {
				t.Errorf("summary = %q, want %q", approveSummary(row.ev), row.summary)
			}
		})
	}
}

// previewSampleToken has the shape of an admin API token and is built here,
// so that no scanner of the shipped tree reads it as a credential.
var previewSampleToken = "wat_" + strings.Repeat("0123456789abcdefg", 2)

// TestRenderMCPArgsBoundsIndent holds the rendered size of deeply nested
// arguments near their own size. Indented, 5,000 levels of brackets would
// take about 50 MB without the bound.
func TestRenderMCPArgsBoundsIndent(t *testing.T) {
	nested := func(depth int) string {
		return `{"a":` + strings.Repeat("[", depth-1) + strings.Repeat("]", depth-1) + `}`
	}
	wide := func(units, depth int) string {
		unit := strings.Repeat("[", depth) + strings.Repeat("]", depth)
		return `{"deep":[` + strings.TrimSuffix(strings.Repeat(unit+",", units), ",") + `],"repo":"acme/api"}`
	}
	flat := func(keys int) string {
		var b strings.Builder
		b.WriteString("{")
		for i := range keys {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`"k` + strconv.Itoa(i) + `":1`)
		}
		b.WriteString("}")
		return b.String()
	}
	rows := []struct {
		name     string
		in       string
		indented bool
	}{
		{"seventy levels", nested(70), true},
		{"three thousand flat keys", flat(3000), true},
		{"five thousand levels", nested(5000), false},
		{"three thousand lists of sixty levels", wide(3000, 60), false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			in := row.in
			got := renderMCPArgs(json.RawMessage(in))
			if !json.Valid([]byte(got)) {
				t.Fatalf("not JSON: %.80q", got)
			}
			if strings.Contains(got, "\n") != row.indented {
				t.Errorf("indented = %v, want %v", strings.Contains(got, "\n"), row.indented)
			}
			if len(got) > len(in)+maxIndentBytes+16 {
				t.Errorf("rendered %d bytes from %d, over the indent bound", len(got), len(in))
			}
			if !row.indented && len(got) > len(in)+16 {
				t.Errorf("rendered %d bytes from %d", len(got), len(in))
			}
		})
	}
	p := previewApp(true).mcpArgsPreview(json.RawMessage(nested(5000)))
	if !p.truncated || len(p.preview) > 2048 {
		t.Errorf("deep arguments: truncated %v, %d bytes", p.truncated, len(p.preview))
	}
}
