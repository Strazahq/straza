package approval

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestSlackCardShowsEveryFile pins the card of a call that sends files: every
// file of the stored preview stands whole in a code block, over as many
// blocks as the preview takes, each within the limit of a section, and
// together they are the whole preview. Any other preview keeps its one block.
func TestSlackCardShowsEveryFile(t *testing.T) {
	h := newHarness(t)
	sc := attachSlack(t, h, "http://unused", "kim@x.io", false)
	var lines, files []string
	for i := range 10 {
		text := fmt.Sprintf("<%02d&%s>.png, 1.0 KB, application/vnd.openxmlformats-officedocument.wordprocessingml.document, SHA-256 0123456789ab", i, strings.Repeat("&", 55))
		files = append(files, text)
		lines = append(lines, `      "data": "`+text+`"`)
	}
	for name, preview := range map[string]string{
		"ten files":                 "{\n  \"body\": [\n" + strings.Join(lines, ",\n") + "\n  ]\n}",
		"a file behind escapes":     "{\n  \"a\": \"" + strings.Repeat("&", 1500) + "\",\n" + lines[0] + "\n}",
		"a file behind one line":    "{\n  \"a\": \"" + strings.Repeat("é", 1500) + strings.Repeat("&", 800) + "\",\n" + lines[0] + "\n}",
		"a file in a small preview": "{\n" + lines[0] + "\n}",
	} {
		t.Run(name, func(t *testing.T) {
			rec := Record{ID: "a1", Username: "nova", Summary: "mcp.call files:up", ExpiresAt: time.Now().Add(time.Minute),
				ArgvHash:    "v2:call:sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				ArgsPreview: preview, ArgsBytes: len(preview)}
			var shown []string
			for _, b := range sc.requestBlocks(rec) {
				section, _ := b["text"].(map[string]any)
				text, _ := section["text"].(string)
				if _, code, ok := strings.Cut(text, "```"); ok {
					shown = append(shown, strings.TrimSuffix(code, "```"))
					if n := len([]rune(text)); n >= 3000 {
						t.Errorf("a section holds %d characters", n)
					}
				}
			}
			if len(shown) == 0 || (name == "a file in a small preview") != (len(shown) == 1) {
				t.Errorf("the card has %d code blocks", len(shown))
			}
			for _, f := range files {
				if !strings.Contains(preview, f) {
					continue
				}
				whole := false
				for _, block := range shown {
					whole = whole || strings.Contains(block, slackEscape(f))
				}
				if !whole {
					t.Errorf("no block shows the file %q whole", f)
				}
			}
			same := strings.NewReplacer("\n", "").Replace
			if got := same(strings.Join(shown, "")); got != same(slackEscape(preview)) {
				t.Errorf("the blocks together are\n%.300q\nwant\n%.300q", got, same(slackEscape(preview)))
			}
		})
	}
}
