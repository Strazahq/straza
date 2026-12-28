package approval

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
)

// SummaryLineMark stands for a run of white space that holds a line break in
// the summary of a shell call: U+21B5 with one space on each side.
const SummaryLineMark = " ↵ "

// auditSummary answers summary as an audit record holds it: masked by
// redact.Redact, which the audit chain keeps, as wide as on the command
// itself. Each SummaryLineMark is read as the line break it stands for while
// the mask runs, so a value on the line after the word bearer stays masked.
// A bearer value of any length that the note of a cut shell summary directly
// follows is masked too, because the cut can leave fewer characters of it
// than redact.BearerToken needs.
func auditSummary(summary string) string {
	masked := redact.Redact(strings.ReplaceAll(summary, SummaryLineMark, "\n"))
	masked = cutBearer.ReplaceAllString(masked, redact.Mark+"${1}")
	return strings.ReplaceAll(masked, "\n", SummaryLineMark)
}

// SummaryTool answers the MCP server and the tool that summary names, as the
// decision record of the same call names them: the server and its tool of an
// MCP call, the harness's own name of a tool Straza does not classify, and
// for any other call the tool word with no server.
func SummaryTool(summary string) (app, tool string) {
	if name, ok := strings.CutPrefix(summary, policy.ToolOther+": "); ok {
		return "", name
	}
	sv := parseSummary(summary)
	if sv.ToolName != "" {
		return sv.App, sv.ToolName
	}
	return sv.App, sv.Tool
}

// cutBearer is redact.BearerToken with a value of any length, followed by
// the note that ends a cut shell summary, such as "… (+104 characters)" or
// "… (+40 characters, 2 more lines)", which it captures.
var cutBearer = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]+(… \(\+\d+ characters(?:, \d+ more lines?)?\))$`)

// displayMax is the most bytes of a summary or a justification that an
// approval stores, shows and records. The console and the phone show the
// whole text and a push names only the request, so 4 KiB is more than a
// person reads at a decision, and it bounds the request record, which
// escapes each <, > and & into six bytes.
const displayMax = 4 << 10

// clampDisplay answers s whole up to displayMax bytes, and past that cut on
// a rune boundary and followed by "... (<n> bytes)", where n is the full
// length of s.
func clampDisplay(s string) string {
	if len(s) <= displayMax {
		return s
	}
	n := displayMax
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return fmt.Sprintf("%s... (%d bytes)", s[:n], len(s))
}
