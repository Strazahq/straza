package server

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestHitText pins the line around a match: what it shows, where it is cut,
// and that the match is found whatever its case, also where lowering a
// letter changes its length.
func TestHitText(t *testing.T) {
	t.Parallel()
	words := func(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }
	tests := []struct {
		name, content, q, want string
	}{
		{"a short text is whole", "The build fails.", "build", "The build fails."},
		{"white space is one space", "  The\n\n\tbuild \r\n fails.\n", "build", "The build fails."},
		{"a match in another case", "The BUILD fails.", "build", "The BUILD fails."},
		{"a text without the match starts at its start", words(100), "absent", strings.Repeat("word ", 46) + "word…"},
		{"no searched text starts at the start", words(100), "", strings.Repeat("word ", 46) + "word…"},
		{"an empty text", "", "x", ""},
		{"white space alone", " \n ", " ", ""},
		{"a match at the start", "needle " + words(100), "needle", "needle " + strings.Repeat("word ", 45) + "wo…"},
		{"a match at the end", words(100) + " needle", "needle", "…" + "rd " + strings.Repeat("word ", 45) + "needle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := hitText(tt.content, tt.q); got != tt.want {
				t.Errorf("hitText = %q (%d bytes)\nwant      %q (%d bytes)", got, len(got), tt.want, len(tt.want))
			}
		})
	}
}

// TestHitTextBounds pins, over contents that are hard to cut, that a hit's
// text is valid UTF-8 on one line of at most 240 bytes that holds the match,
// with an ellipsis on each side that was cut.
func TestHitTextBounds(t *testing.T) {
	t.Parallel()
	long := strings.Repeat
	tests := []struct {
		name, content, q, holds string
		left, right             bool
	}{
		{"between two long sides", long("a ", 500) + "Needle" + long(" b", 500), "needle", "Needle", true, true},
		{"runes of two bytes on both sides", long("é", 500) + "needle" + long("é", 501), "needle", "needle", true, true},
		{"runes of four bytes on both sides", "x" + long("🙂", 300) + "needle" + long("🙂", 300), "needle", "needle", true, true},
		{"letters before the match that get shorter in lower case", long("İ", 400) + "needle", "needle", "needle", true, false},
		{"letters before the match that lose two bytes in lower case", long("K", 400) + "Needle and more", "needle", "Needle and more", true, false},
		{"letters before the match that get longer in lower case", long("Ⱥ", 400) + "needle", "NEEDLE", "needle", true, false},
		{"a match of letters that change their length", long("a ", 200) + "ẞKİ" + long(" b", 200), "ßki", "ẞKİ", true, true},
		{"a match across white space", long("a ", 300) + "two  \n words" + long(" b", 300), "two  \n words", "two words", true, true},
		{"a match longer than the line", long("a ", 100) + long("m", 256) + long(" b", 100), long("m", 256), long("m", 200), true, true},
		{"a match of one long text", long("m", 256), long("M", 256), long("m", 200), false, true},
		{"white space before the match", long("word ", 100) + long(" \n\t", 2000) + "needle", "needle", "word needle", true, false},
		{"bytes that are no UTF-8", long("\xff", 300) + "needle" + long("\xfe", 300), "needle", "needle", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := hitText(tt.content, tt.q)
			if len(got) > 240 || !utf8.ValidString(got) || strings.ContainsAny(got, "\r\n\t") {
				t.Errorf("hitText = %q, %d bytes, want one line of valid UTF-8 of at most 240", got, len(got))
			}
			if !strings.Contains(got, tt.holds) {
				t.Errorf("hitText = %q, want it to hold %q", got, tt.holds)
			}
			if strings.HasPrefix(got, "…") != tt.left || strings.HasSuffix(got, "…") != tt.right {
				t.Errorf("hitText = %q, want an ellipsis on the left %v and on the right %v", got, tt.left, tt.right)
			}
		})
	}
}
