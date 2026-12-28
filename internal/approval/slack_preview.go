package approval

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// slackFieldMax and slackSectionMax are the most characters Slack takes in one
// field and in one section of a card. It refuses a card over either, so nobody
// would hear of the request. slackCut ends a text cut to fit.
const (
	slackFieldMax   = 2000
	slackSectionMax = 3000
	slackCut        = "… Read the rest in the console."
)

// slackText answers label and s, escaped as slackEscape does, in at most limit
// characters. A longer text is cut and ends in slackCut, never inside an
// escaped character.
func slackText(label, s string, limit int) string {
	text := []rune(label + slackEscape(s))
	if len(text) <= limit {
		return string(text)
	}
	kept := string(text[:limit-utf8.RuneCountInString(slackCut)])
	// Every & of an escaped text starts an escape, which a semicolon ends.
	if at := strings.LastIndexByte(kept, '&'); at >= 0 && !strings.Contains(kept[at:], ";") {
		kept = kept[:at]
	}
	return kept + slackCut
}

// slackPreviewMax hard-clamps the preview text embedded in a Slack code block so
// it stays under Block Kit's 3000-char section limit even after the 2 KiB store
// cap plus fencing and escaping. A call that sends files takes several blocks.
const slackPreviewMax = 2800

// slackFenceRun matches a run of three or more backticks, which closes a fence.
var slackFenceRun = regexp.MustCompile("`{3,}")

// slackClampPreview prepares a stored args preview for a Slack code block: escape
// the mrkdwn specials, put a space between the backticks of every run of three
// or more and between the fence and a backtick at either end, so no backtick
// closes the fence or meets it, then clamp to slackPreviewMax runes. It
// reports whether the clamp cut. The preview is already redacted and
// display-safe (neutralized) at storage time.
func slackClampPreview(s string) (string, bool) {
	s = slackFenceRun.ReplaceAllStringFunc(slackEscape(s), func(run string) string { return strings.Join(strings.Split(run, ""), " ") })
	if strings.HasPrefix(s, "`") {
		s = " " + s
	}
	if strings.HasSuffix(s, "`") {
		s += " "
	}
	if r := []rune(s); len(r) > slackPreviewMax {
		return string(r[:slackPreviewMax-1]) + "…", true
	}
	return s, false
}

// slackFile matches a preview that shows a file which the call sends. Other
// text can match it too, and is then shown in full as well.
var slackFile = regexp.MustCompile(`, SHA-256 [0-9a-f]{12}"`)

// slackPreviews answers the texts of the code blocks that show a stored args
// preview: the one of slackClampPreview, or for a call that sends files as
// many as the whole preview takes, split at line breaks, because the clamp
// could cut a file off that the person must see.
func slackPreviews(s string) (blocks []string, clamped bool) {
	if !slackFile.MatchString(s) {
		block, clamped := slackClampPreview(s)
		return []string{block}, clamped
	}
	for s != "" {
		// n is the first length that does not fit.
		n := sort.Search(len(s), func(n int) bool { _, over := slackClampPreview(s[:n+1]); return over })
		if at := strings.LastIndexByte(s[:n], '\n'); n < len(s) && at > 0 {
			n = at + 1
		}
		for n < len(s) && !utf8.RuneStart(s[n]) {
			n--
		}
		block, _ := slackClampPreview(strings.TrimSuffix(s[:n], "\n"))
		blocks, s = append(blocks, block), s[n:]
	}
	return blocks, false
}
