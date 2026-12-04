package server

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
)

// The request-lane args preview. The concrete call arguments exist
// server-side for exactly one moment (the request path), so the preview
// is computed here, redacted + display-safed + bounded by
// internal/redact, and carried on the approval record. A single global
// admin knob (approval.preview.enabled) gates the whole thing: off means
// nothing is computed or stored, and every surface degrades to today's behavior
// via the omit-empty wire fields.

// argsPreview bundles the three preview fields a request-lane call computes.
type argsPreview struct {
	preview   string
	truncated bool
	bytes     int
}

// previewEnabled reports the global approval.preview knob.
func (a *App) previewEnabled() bool { return a.cfg.Approval.Preview.Enabled }

// mcpArgsPreview builds the preview for a PROXIED mcp.call from its actual
// (post-stripJustification) arguments. Absent/empty/null arguments render "{}":
// the call genuinely has no arguments, and an empty preview must always mean
// "no preview available", never "no arguments". Arguments over the cap are
// cut by redact.PreviewJSON inside their long text values, so the preview
// stays valid JSON and the whole short arguments come first. Arguments that
// are no JSON object, or that do not fit that way, are cut in the middle. Gated by the preview knob.
func (a *App) mcpArgsPreview(callArgs json.RawMessage) argsPreview {
	if !a.previewEnabled() {
		return argsPreview{}
	}
	p, tr, n := redact.PreviewJSON(renderMCPArgs(callArgs), redact.PreviewMaxBytes)
	return argsPreview{p, tr, n}
}

// commandArgsPreview builds the preview for a shell / described-command call
// from the verbatim command text. An empty command yields no preview (nothing
// concrete to show, e.g. a described mcp action whose args were never given).
// Gated by the preview knob.
func (a *App) commandArgsPreview(cmd string) argsPreview {
	if !a.previewEnabled() || cmd == "" {
		return argsPreview{}
	}
	p, tr, n := redact.Preview(cmd, redact.PreviewMaxBytes)
	return argsPreview{p, tr, n}
}

// renderMCPArgs pretty-prints tools/call arguments as 2-space-indented JSON for
// the preview; absent/empty/null arguments render "{}". Go's JSON encoder
// already \u-escapes C0 inside strings; redact.Neutralize (in the preview)
// catches the bidi/zero-width it passes through raw. HTML escaping is OFF:
// the preview is a stored plain-text artifact read on non-HTML surfaces
// (mobile, Slack, CLI), and the encoder default turns printable < > & into
// literal backslash-u003c text on approver phones.
// HTML safety belongs to the console's render layer, not the stored bytes.
// Arguments whose indent would pass maxIndentBytes are written on one line.
func renderMCPArgs(args json.RawMessage) string {
	if len(bytes.TrimSpace(args)) == 0 {
		return "{}"
	}
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return string(args) // not JSON; show raw, redact/neutralize still scrub it
	}
	if v == nil {
		return "{}"
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if left := maxIndentBytes; indentWithin(v, 0, &left) {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return string(args)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// maxIndentBytes bounds the indent renderMCPArgs writes. Every line is
// indented by two bytes for each level around it, so nested arguments grow
// with their depth times their width, so 20 KB of nested brackets would
// take 200 MB, and 400 KB of lists sixty deep would take 26 MB.
const maxIndentBytes = 1 << 20

// indentWithin reports whether the indent of v at depth stays within left,
// which it counts down. It stops at the first object or array past it.
func indentWithin(v any, depth int, left *int) bool {
	var lines int
	switch x := v.(type) {
	case map[string]any:
		lines = len(x)
	case []any:
		lines = len(x)
	}
	if lines == 0 {
		return true
	}
	// Each entry stands on its own line one level in, and the closing
	// bracket on a line at this level.
	*left -= 2*(depth+1)*lines + 2*depth
	if *left < 0 {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for _, e := range x {
			if !indentWithin(e, depth+1, left) {
				return false
			}
		}
	case []any:
		for _, e := range x {
			if !indentWithin(e, depth+1, left) {
				return false
			}
		}
	}
	return true
}

// shellSummaryMax bounds the one-line shell.exec approval summary.
const shellSummaryMax = 160

var shellSummaryWS = regexp.MustCompile(`\s+`)

// clampShellSummary makes a shell command safe and compact for the one-line
// approval summary. Redact secrets, collapse whitespace to single
// spaces, neutralize any remaining display-hostile code points, and cap at 160
// runes with a trailing ellipsis when cut.
func clampShellSummary(cmd string) string {
	s := redact.Redact(cmd)
	s = strings.TrimSpace(shellSummaryWS.ReplaceAllString(s, " "))
	s = redact.Neutralize(s)
	if runes := []rune(s); len(runes) > shellSummaryMax {
		s = string(runes[:shellSummaryMax-1]) + "…"
	}
	return s
}

// localToolPreview builds the preview of a held call of the five kinds whose
// key binds its paths and input. It starts with what the call acts on, so
// the self-service page's one-line call reads it: a line per bound path or
// address, the subagent type of a task, the folder of a file call that names
// no path, or else the harness tool name. When bound says the key binds the
// input, an empty line and the input as indented JSON follow. It is
// redacted, neutralized and cut in the middle by redact.Preview, and marked
// cut whenever the client sent the input shortened under its hash, since the
// key then binds more than the text shows. Gated by the preview knob.
func (a *App) localToolPreview(ev policy.Event, in *ToolInput, bound bool) argsPreview {
	if !a.previewEnabled() {
		return argsPreview{}
	}
	head := approval.BoundPaths(ev)
	switch {
	case len(head) > 0:
	case ev.Tool == policy.ToolTaskSpawn && ev.Command != "":
		head = []string{ev.Command}
	case ev.Tool != policy.ToolTaskSpawn && ev.Tool != policy.ToolNetFetch && ev.Workspace != "":
		head = []string{ev.Workspace}
	case ev.NativeTool != "":
		head = []string{ev.NativeTool}
	}
	text := strings.Join(head, "\n")
	if bound && in != nil {
		if text != "" {
			text += "\n\n"
		}
		text += renderMCPArgs(json.RawMessage(in.Text))
	}
	if text == "" {
		return argsPreview{}
	}
	p, tr, n := redact.Preview(text, redact.PreviewMaxBytes)
	return argsPreview{p, tr || bound && in != nil && in.Hash != "", n}
}
