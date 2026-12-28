package redact

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// PreviewFilesMaxBytes is PreviewMaxBytes for a call that sends files, of
// which ten must fit beside each other.
const PreviewFilesMaxBytes = 4096

// notShownKey names the last member of a preview that leaves values out.
const notShownKey = "…"

// PreviewFiles is PreviewJSON for the arguments of a call that sends files. A
// string that begins with mark is a file: mark, how many bytes its name was
// shortened by, a colon, and the text a person reads of the file, which the
// caller redacted and neutralized. The caller draws mark at random, so that
// no other argument can pass for a file.
//
// The preview is always one JSON object and shows the text of every file
// whole, because a person must not approve a file they were not shown. When
// the arguments are over max, the other strings are cut as PreviewJSON cuts
// them. When that is not enough, values that are no file are left out, the
// longest after that cut first and of equal ones the later first, and the
// last member says how many. Files whose texts alone are over max are shown
// all the same: a call holds ten at most, each text is bounded, and a
// reviewed document names their places. truncated and bytes are as with
// PreviewJSON, and a shortened name counts as a cut.
func PreviewFiles(rendered, mark string, max int) (preview string, truncated bool, bytes int) {
	red := Neutralize(redactKeeping(rendered, mark))
	whole, left := withoutMarks(red, mark)
	bytes = len(whole) + left
	if len(whole) <= max {
		return whole, left > 0, bytes
	}
	t, err := readTree(red, mark, max)
	if err != nil {
		// Arguments that hold a file are one JSON object, so nothing comes here.
		return capMiddle(whole, max)
	}
	// try answers the text with the shown shortest values, each string cut to
	// keep bytes, and whether it fits.
	try := func(shown, keep, max int) (string, bool, bool) {
		note := t.note(len(t.leaves) - shown)
		obj, _ := t.root.pruned(shown).(map[string]any)
		text, cut, err := renderCut(obj, keep, max-len(note))
		if err != nil {
			return "", false, false
		}
		if note != "" {
			text = strings.TrimSuffix(text, "\n}") + note
		}
		text = Neutralize(text)
		return text, cut || note != "", len(text) <= max
	}
	shown := len(t.leaves)
	if _, _, ok := try(shown, 0, max); !ok {
		shown = largest(0, shown, func(n int) bool { _, _, ok := try(n, 0, max); return ok })
	}
	keep := largest(0, max+1, func(n int) bool { _, _, ok := try(shown, n, max); return ok })
	text, cut, ok := try(shown, keep, max)
	if !ok {
		text, cut, _ = try(0, 0, math.MaxInt)
	}
	return text, cut || left > 0, bytes
}

// largest answers the largest number from lo up to and without hi that ok
// takes, which takes every smaller one too, and lo when it takes none.
func largest(lo, hi int, ok func(int) bool) int {
	for hi-lo > 1 {
		if mid := lo + (hi-lo)/2; ok(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// withoutMarks answers the JSON text s with each file as its text alone, and
// the bytes that the names of the files were shortened by.
func withoutMarks(s, mark string) (string, int) {
	var b strings.Builder
	left := 0
	for {
		at := strings.Index(s, `"`+mark)
		if at < 0 {
			b.WriteString(s)
			return b.String(), left
		}
		b.WriteString(s[:at+1])
		n, rest := fileText(s[at+1+len(mark):])
		left, s = left+n, rest
	}
}

// fileText splits what follows the mark of a file into the bytes its name was
// shortened by and its text.
func fileText(s string) (int, string) {
	count, text, _ := strings.Cut(s, ":")
	n, _ := strconv.Atoi(count)
	return n, text
}

// tree is a call's arguments with the files in them. leaves are the values
// that are no file, the shortest first, and lost counts the ones that the
// tree does not hold at all.
type tree struct {
	mark   string
	root   *node
	leaves []*node
	lost   int
}

// node is one value of a tree. file says that it is a file or holds one. rank
// is its place among the leaves, or the lowest one below an object or a list.
type node struct {
	key  string
	open json.Delim // { or [ for an object or a list that holds a value
	kids []*node
	leaf any
	size int // of a leaf in the preview once it is cut, near enough to compare
	file bool
	rank int
}

// wholeText is a string that a cut leaves alone.
type wholeText string

// readTree reads red, one JSON object, and ranks its values. It keeps the
// most shortest ones, because each takes more than a byte of the preview, so
// that a try costs what the preview holds and not what the call does.
func readTree(red, mark string, most int) (*tree, error) {
	t := &tree{mark: mark}
	dec := json.NewDecoder(strings.NewReader(red))
	dec.UseNumber()
	var err error
	if t.root, err = t.read(dec, 0); err != nil {
		return nil, err
	}
	if t.root == nil || t.root.open != '{' {
		return nil, errNotObject
	}
	slices.SortStableFunc(t.leaves, func(a, b *node) int { return a.size - b.size })
	for i, l := range t.leaves {
		l.rank = i
	}
	t.root.lowest()
	if left := len(t.leaves) - most; left > 0 {
		t.root.trim(most)
		t.leaves, t.lost = t.leaves[:most], t.lost+left
	}
	return t, nil
}

// read reads the next value of dec, with depth objects and lists around it,
// and answers nil for one of which nothing can be shown.
func (t *tree) read(dec *json.Decoder, depth int) (*node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, container := tok.(json.Delim)
	if !container {
		return t.value(tok), nil
	}
	n, dropped, seen := &node{open: d}, false, map[string]bool{}
	for dec.More() {
		var key string
		if d == '{' {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ = tok.(string)
			key = imitatedMark.ReplaceAllString(key, defusedMark)
		}
		from := len(t.leaves)
		kid, err := t.read(dec, depth+1)
		switch {
		case err != nil:
			return nil, err
		case kid == nil:
			dropped = true
			continue
		case kid.file:
			n.file = true
		case depth >= maxNesting && kid.open != 0, d == '{' && (seen[key] || depth == 0 && key == notShownKey):
			// The preview shows no deeper value and one of two keys that
			// redaction made equal, and the name of the note is the server's.
			t.lost += len(t.leaves) - from
			t.leaves, dropped = t.leaves[:from], true
			continue
		}
		seen[key], kid.key, kid.size = true, key, kid.size+len(key)
		n.kids = append(n.kids, kid)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	switch {
	case len(n.kids) > 0:
		return n, nil
	case dropped:
		return nil, nil
	case d == '{':
		return t.value(map[string]any{}), nil
	}
	return t.value([]any{}), nil
}

// value answers the node of v, a value with none in it.
func (t *tree) value(v any) *node {
	n := &node{leaf: v, size: 2}
	switch x := v.(type) {
	case string:
		if text, file := strings.CutPrefix(x, t.mark); file {
			_, text = fileText(text)
			return &node{leaf: wholeText(text), file: true}
		}
		x = imitatedMark.ReplaceAllString(x, defusedMark)
		n.leaf, n.size = x, len((&cutWriter{}).cut(x))
	case json.Number:
		n.size = len(x)
	}
	t.leaves = append(t.leaves, n)
	return n
}

// lowest ranks the objects and lists below n and answers the rank of n.
func (n *node) lowest() int {
	if n.open != 0 {
		n.rank = math.MaxInt
		for _, k := range n.kids {
			n.rank = min(n.rank, k.lowest())
		}
	}
	return n.rank
}

// trim takes the values from the rank most on out of n.
func (n *node) trim(most int) {
	n.kids = slices.DeleteFunc(n.kids, func(k *node) bool { return !k.file && k.rank >= most })
	for _, k := range n.kids {
		k.trim(most)
	}
}

// pruned answers n with its files and the shown shortest values.
func (n *node) pruned(shown int) any {
	switch n.open {
	case '{':
		obj := make(map[string]any)
		for _, k := range n.kids {
			if k.file || k.rank < shown {
				obj[k.key] = k.pruned(shown)
			}
		}
		return obj
	case '[':
		list := []any{}
		for _, k := range n.kids {
			if k.file || k.rank < shown {
				list = append(list, k.pruned(shown))
			}
		}
		return list
	}
	return n.leaf
}

// note is the end of a preview that leaves out left values of the tree beside
// the lost ones, with the member that says how many, and "" for none.
func (t *tree) note(left int) string {
	switch left += t.lost; left {
	case 0:
		return ""
	case 1:
		return ",\n  \"" + notShownKey + "\": \"1 more value is not shown\"\n}"
	}
	return fmt.Sprintf(",\n  \"%s\": \"%d more values are not shown\"\n}", notShownKey, left)
}

// Middle shortens s in the middle to at most max bytes, on character
// boundaries, and answers how many bytes it left out.
func Middle(s string, max int) (string, int) {
	if len(s) <= max {
		return s, 0
	}
	room := max - len("…")
	head, tail := safeHead(s, room/2), safeTail(s, room-room/2)
	return head + "…" + tail, len(s) - len(head) - len(tail)
}
