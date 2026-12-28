package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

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
// "no preview available", never "no arguments". Arguments over the cap lose
// their indent, which redact.Indented puts back in an answer, and are then
// cut by redact.PreviewJSON inside their long text values, so the preview
// stays valid JSON and the whole short arguments come first. Arguments that
// are no JSON object, or that do not fit that way, are cut in the middle. The
// arguments of a call that sends files (fileMark) have more room and always
// show each file whole. Gated by the preview knob.
func (a *App) mcpArgsPreview(callArgs json.RawMessage) argsPreview {
	if !a.previewEnabled() {
		return argsPreview{}
	}
	if bytes.Contains(callArgs, []byte(fileMark)) {
		p, tr, n := redact.PreviewFiles(renderMCPArgs(callArgs), fileMark, redact.PreviewFilesMaxBytes)
		return argsPreview{p, tr, n}
	}
	p, tr, n := redact.PreviewJSON(renderMCPArgs(callArgs), redact.PreviewMaxBytes)
	return argsPreview{p, tr, n}
}

// commandArgsPreview builds the preview for a shell / described-command call
// from the verbatim command text, with the password of an address in it
// masked where redact.URLPasswords masks it. An empty command yields no preview (nothing
// concrete to show, e.g. a described mcp action whose args were never given).
// Gated by the preview knob.
func (a *App) commandArgsPreview(cmd string) argsPreview {
	if !a.previewEnabled() || cmd == "" {
		return argsPreview{}
	}
	p, tr, n := redact.Preview(redact.URLPasswords(cmd), redact.PreviewMaxBytes)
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
// A number keeps the text it is sent as, so an integer past 2^53 keeps every
// digit, and arguments with data after their first value show as sent.
func renderMCPArgs(args json.RawMessage) string {
	if len(bytes.TrimSpace(args)) == 0 {
		return "{}"
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(args) // not JSON; show raw, redact/neutralize still scrub it
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return string(args) // data after the first value is not JSON either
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

// shellSummaryMax bounds the one-line shell.exec approval summary, in
// characters, its cut note included.
const shellSummaryMax = 160

// clampShellSummary makes a shell command safe and compact for the one-line
// approval summary. It masks the password of an address as the preview does
// and secrets as redact.Shown does, drops the white space at both ends,
// writes a run of white space that holds a line break as
// approval.SummaryLineMark and any other run as one space, and neutralizes
// the rest. A summary over 160 characters is cut and ends with cutNote, which
// counts the characters and the line breaks it leaves out, so the whole stays
// within 160 characters.
func clampShellSummary(cmd string) string {
	s := strings.TrimSpace(redact.Shown(redact.URLPasswords(cmd)))
	chars, breaks := walkShellSummary(s, 0, nil)
	keep := chars
	if chars > shellSummaryMax {
		// The note is reserved at its widest, with every character and line
		// break counted, since the counts of the cut are only smaller.
		keep = shellSummaryMax - utf8.RuneCountInString(cutNote(chars, breaks))
	}
	var b strings.Builder
	shown, shownBreaks := walkShellSummary(s, keep, &b)
	if shown < chars {
		b.WriteString(cutNote(chars-shown, breaks-shownBreaks))
	}
	return b.String()
}

// walkShellSummary walks s as the shell summary writes it, run by run: a run
// of white space is approval.SummaryLineMark when it holds a line break and
// one space otherwise, and a run of other characters is neutralized. With b
// nil it counts every run. Otherwise it writes the runs that fit in limit
// characters to b, with the first run of other characters that does not fit
// cut to the characters left, and stops there. A run of white space is never
// cut. It answers the characters and the line breaks it counted or wrote. A
// line break is a line feed, a carriage return and a line feed, or a
// carriage return alone.
func walkShellSummary(s string, limit int, b *strings.Builder) (chars, breaks int) {
	for i := 0; i < len(s); {
		j, lines, space := i, 0, shellSpace(s[i])
		for j < len(s) && shellSpace(s[j]) == space {
			if s[j] == '\n' || s[j] == '\r' && (j+1 == len(s) || s[j+1] != '\n') {
				lines++
			}
			j++
		}
		run := " "
		switch {
		case !space:
			run = redact.Neutralize(s[i:j])
		case lines > 0:
			run = approval.SummaryLineMark
		}
		n := utf8.RuneCountInString(run)
		if b != nil && chars+n > limit {
			if !space {
				for at := range run {
					if chars == limit {
						b.WriteString(run[:at])
						break
					}
					chars++
				}
			}
			return chars, breaks
		}
		if b != nil {
			b.WriteString(run)
		}
		chars, breaks, i = chars+n, breaks+lines, j
	}
	return chars, breaks
}

// shellSpace reports whether c is white space in the shell summary.
func shellSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// cutNote ends a cut shell summary: the characters it leaves out, and the
// line breaks when it leaves out any.
func cutNote(chars, breaks int) string {
	switch breaks {
	case 0:
		return fmt.Sprintf("… (+%d characters)", chars)
	case 1:
		return fmt.Sprintf("… (+%d characters, 1 more line)", chars)
	}
	return fmt.Sprintf("… (+%d characters, %d more lines)", chars, breaks)
}

// localToolPreview builds the preview of a held call of the five kinds, or of
// a shell call whose key binds its input. It starts with what the call acts
// on, so the self-service page's one-line call reads it: a line per path, as
// approval.ShownPaths writes it, or address, the subagent type of a task, the
// folder of a file call that names no path, or else the harness tool name.
// When bound says the key binds the input, an empty line and the input as
// indented JSON follow. The text is redacted, neutralized and cut in the
// middle by redact.PreviewCall, and marked cut whenever the client sent the
// input shortened under its hash, since the key then binds more than the
// text shows. Gated by the preview knob.
func (a *App) localToolPreview(ev policy.Event, in *ToolInput, bound bool) argsPreview {
	if !a.previewEnabled() {
		return argsPreview{}
	}
	head := approval.ShownPaths(ev)
	switch {
	case len(head) > 0:
	case ev.Tool == policy.ToolTaskSpawn && ev.Command != "":
		head = []string{ev.Command}
	case ev.Tool != policy.ToolTaskSpawn && ev.Tool != policy.ToolNetFetch && ev.Tool != policy.ToolShellExec && ev.Workspace != "":
		head = []string{ev.Workspace}
	case ev.NativeTool != "":
		head = []string{ev.NativeTool}
	}
	input := ""
	if bound && in != nil {
		input = renderMCPArgs(json.RawMessage(in.Text))
	}
	if len(head) == 0 && input == "" {
		return argsPreview{}
	}
	p, tr, n := redact.PreviewCall(head, input, redact.PreviewMaxBytes)
	return argsPreview{p, tr || bound && in != nil && in.Hash != "", n}
}
