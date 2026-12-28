package server

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// hitText answers the text around the first match of q in content, whatever
// its case, on one line of at most hitTextBytes bytes: every run of white
// space is one space, and an ellipsis stands on a side that was cut. An
// empty q, and one that content does not hold, answer the start of content.
func hitText(content, q string) string {
	at, end := findFolded(content, q)
	line := oneSpace(content)
	// The match's place in line, which may name the space before it when
	// both the match and the text before it touch white space.
	from, to := len(oneSpace(content[:at])), len(oneSpace(content[:end]))
	if len(line) <= hitTextBytes {
		return strings.TrimSpace(line)
	}
	const cut = "…"
	room := hitTextBytes - 2*len(cut)
	if spare := room - (to - from); spare > 0 {
		from = max(0, from-spare/2)
		to = min(len(line), from+room)
		from = max(0, to-room)
	} else {
		to = from + room
	}
	for from > 0 && from < to && !utf8.RuneStart(line[from]) {
		from++
	}
	for to < len(line) && to > from && !utf8.RuneStart(line[to]) {
		to--
	}
	out := strings.TrimSpace(line[from:to])
	if from > 0 {
		out = cut + out
	}
	if to < len(line) {
		out += cut
	}
	return out
}

// findFolded answers where the first match of q begins and ends in content,
// both 0 when there is none. Text and match are compared in lower case.
// Lowering a letter can change its length, so the place found in the lowered
// text is carried back to content rune by rune.
func findFolded(content, q string) (at, end int) {
	low := strings.Map(unicode.ToLower, content)
	needle := strings.Map(unicode.ToLower, q)
	i := strings.Index(low, needle)
	if needle == "" || i < 0 {
		return 0, 0
	}
	n := 0
	at = -1
	for pos, r := range content {
		if n >= i && at < 0 {
			at = pos
		}
		if n >= i+len(needle) {
			return at, pos
		}
		n += utf8.RuneLen(unicode.ToLower(r))
	}
	return at, len(content)
}

// oneSpace answers s with every run of white space as one space.
func oneSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !space {
				b.WriteByte(' ')
			}
			space = true
			continue
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}
