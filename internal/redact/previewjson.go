package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// PreviewJSON is Preview for call arguments rendered as one indented JSON
// object. Redaction stays inside each string, and a text within max comes
// back redacted and neutralized. Over max, the object loses its indent, which
// Indented puts back for a reader, and when that is not enough, it is cut
// inside its string values and stays valid JSON: each value over one shared
// budget keeps its head and tail around a " ...[N bytes elided]... " mark,
// the budget is the largest that fits, and the top-level entries that hold no
// cut come first. Without the indent, a key or value that imitates the mark
// gets its bracket escaped, so a mark is the server's. An object that
// decodeObject refuses, or that does not fit with every long value cut to its
// mark, gets Preview's cut in the middle. bytes is the redacted and
// neutralized length before any cut. max <= 0 disables the cap.
func PreviewJSON(rendered string, max int) (preview string, truncated bool, bytes int) {
	red := Neutralize(redactRendered(rendered))
	if max <= 0 || len(red) <= max {
		return red, false, len(red)
	}
	obj, err := decodeObject(red, max)
	if err != nil {
		return capMiddle(red, max)
	}
	// render answers the text for one budget without its indent, and whether
	// it fits max, and twice max with the indent, the most a phone reads. The
	// writer stops there, so a try that does not fit costs that many bytes.
	render := func(keep int) (string, bool, bool) {
		text, cut, err := renderCut(obj, keep, 2*max)
		if err != nil {
			return "", false, false
		}
		text = Neutralize(text)
		if len(text) > 2*max {
			return "", false, false
		}
		text = indentOf.ReplaceAllString(text, "")
		return text, cut, len(text) <= max
	}
	// A budget of max cuts nothing that could fit.
	if text, cut, fits := render(max); fits && !cut {
		return text, false, len(red)
	}
	// Budget 0 cuts every value its mark can shorten. When that does not
	// fit, no budget does, so a call of thousands of short keys costs two
	// tries.
	text, cut, fits := render(0)
	if !fits {
		return capMiddle(red, max)
	}
	lo, hi := 0, max
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if t, c, ok := render(mid); ok {
			lo, text, cut = mid, t, c
		} else {
			hi = mid
		}
	}
	if len(text) > max || !cut {
		return capMiddle(red, max)
	}
	return text, true, len(red)
}

// PreviewCall is Preview for a held call of a local tool: each of acts, what
// the call acts on, on its own line, then an empty line and input, the call's
// input rendered as JSON, unless it is "". The password of an address is
// masked where URLPasswords masks it. Each of acts is masked alone and the
// input as PreviewJSON masks it, so no matcher reads the JSON form of a text
// and no match takes out what stands between two of them.
func PreviewCall(acts []string, input string, max int) (preview string, truncated bool, bytes int) {
	shown := make([]string, len(acts))
	for i, act := range acts {
		shown[i] = Shown(URLPasswords(act))
	}
	text := strings.Join(shown, "\n")
	if input != "" {
		if text != "" {
			text += "\n\n"
		}
		text += redactRendered(input)
	}
	return capMiddle(Neutralize(text), max)
}

// redactRendered is Shown for rendered arguments. Valid JSON gets maskJSON,
// and any other text gets URLPasswords and Shown.
func redactRendered(rendered string) string { return redactKeeping(rendered, "") }

// redactKeeping is redactRendered, but a string that begins with keep, unless
// keep is "", stays under any key.
func redactKeeping(rendered, keep string) string {
	if !json.Valid([]byte(rendered)) {
		return Shown(URLPasswords(rendered))
	}
	return maskJSON(rendered, keep)
}

// maskJSON returns rendered, which must be valid JSON, with every non-empty
// string value at or below a key that previewKey reads as a secret's name
// written as Mark, every number at or below a key whose numbers it masks
// written as the string Mark, every other string value as URLPasswords and
// Shown write its text, and every key as Shown writes it. Other numbers,
// booleans, nulls, empty strings and the layout stay, so a hidden value keeps
// its key in view. The scan keeps one entry for each object or array around
// it, which json.Valid holds to its nesting limit. A string that begins with
// keep, unless keep is "", gets Shown alone.
func maskJSON(rendered, keep string) string {
	// hides says what a value hides: its text, and its numbers too.
	type hides struct{ text, number bool }
	type level struct {
		object bool
		hides
	}
	var (
		out    strings.Builder
		levels []level
		copied int   // rendered[:copied] is written to out
		key    bool  // the next string is a key
		named  hides // what the value after the last key read hides
	)
	under := func() hides {
		h := named
		if n := len(levels); n > 0 {
			h.text, h.number = h.text || levels[n-1].text, h.number || levels[n-1].number
		}
		return h
	}
	replace := func(start, end int, with string) {
		out.WriteString(rendered[copied:start])
		out.WriteString(with)
		copied = end
	}
	// The matchers read the text of a string and not its JSON form, where the
	// n of an escaped line break stands directly before the word after it.
	// Each match stays in its string, so none takes out what stands between.
	show := func(start, end int, text, shown string) {
		if shown != text {
			replace(start, end, jsonString(shown))
		}
	}
	for i := 0; i < len(rendered); i++ {
		switch c := rendered[i]; {
		case c == '{' || c == '[':
			levels = append(levels, level{object: c == '{', hides: under()})
			key, named = c == '{', hides{}
		case c == '}' || c == ']':
			if len(levels) > 0 {
				levels = levels[:len(levels)-1]
			}
			key, named = false, hides{}
		case c == ',':
			key, named = len(levels) > 0 && levels[len(levels)-1].object, hides{}
		case c == ':':
			key = false
		case c == '"':
			end := stringEnd(rendered, i)
			text := jsonText(rendered[i:end])
			switch {
			case key:
				named.text, named.number = previewKey(text)
				show(i, end, text, Shown(text))
			case keep != "" && strings.HasPrefix(rendered[i+1:end], keep):
				show(i, end, text, Shown(text))
			case under().text:
				if end-i > len(`""`) {
					replace(i, end, `"`+Mark+`"`)
				}
			default:
				show(i, end, text, Shown(URLPasswords(text)))
			}
			i = end - 1
		case c == '-' || c >= '0' && c <= '9':
			// A number, since the scan steps over every string whole.
			end := i + 1
			for end < len(rendered) && strings.IndexByte("+-.eE0123456789", rendered[end]) >= 0 {
				end++
			}
			if under().number {
				replace(i, end, `"`+Mark+`"`)
			}
			i = end - 1
		}
	}
	if copied == 0 {
		return rendered
	}
	out.WriteString(rendered[copied:])
	return out.String()
}

// stringEnd answers the offset just past the closing quote of the JSON
// string that starts at offset i of s.
func stringEnd(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(s)
}

// jsonText answers the text of raw, one JSON string with its quotes. A
// string with no escape is its bytes between the quotes.
func jsonText(raw string) string {
	if strings.IndexByte(raw, '\\') < 0 {
		return raw[1 : len(raw)-1]
	}
	var s string
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return raw[1 : len(raw)-1]
	}
	return s
}

// jsonString writes s as one JSON string, with HTML escaping off as the
// arguments are rendered.
func jsonString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a Go string always encodes
	return strings.TrimSuffix(buf.String(), "\n")
}

// imitatedMark matches the bracketed count of a cut mark, with any white
// space or separator between its words. defusedMark is what such a match in
// an argument becomes, so that the only marks in a preview cut inside its
// values are the server's. A preview cut in the middle is not rewritten.
var (
	imitatedMark = regexp.MustCompile(`\[(\d+[\s\p{Z}]+bytes[\s\p{Z}]+elided)\]`)
	defusedMark  = `\` + "u005B${1}]"
)

// errNotObject, errKeysCollide and errTooDeep send a text to Preview's cut.
// Two keys of one object that redaction or defusing made equal would leave
// only one of them in the decoded object. maxNesting bounds the depth,
// because a token walk has no bound of its own and the indented encode
// grows with the square of the depth.
var (
	errNotObject   = errors.New("not exactly one non-empty JSON object")
	errKeysCollide = errors.New("two keys of one object collide")
	errTooDeep     = errors.New("JSON nested deeper than the preview cuts")
	errOverMax     = errors.New("the cut text is over the cap")
	errTooMany     = errors.New("more values than the cap has bytes")
)

const maxNesting = 64

// decodeObject decodes red as exactly one non-empty JSON object, with
// numbers kept as written and every key and string value defused. It stops
// with errTooMany after limit values: each value takes a byte of the
// preview, so more of them cannot fit however they are cut, and a body of
// millions of empty lists costs twenty times its size as decoded values.
func decodeObject(red string, limit int) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(red))
	dec.UseNumber()
	v, err := decodeValue(dec, 0, &limit)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(map[string]any)
	if !ok || len(obj) == 0 {
		return nil, errNotObject
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errNotObject
	}
	return obj, nil
}

// decodeValue reads one JSON value from dec token by token, so that a key
// an object names twice is seen and not silently merged. depth counts the
// objects and arrays around the value.
func decodeValue(dec *json.Decoder, depth int, left *int) (any, error) {
	if *left--; *left < 0 {
		return nil, errTooMany
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); ok && (d == '{' || d == '[') && depth >= maxNesting {
		return nil, errTooDeep
	}
	switch tok {
	case json.Delim('{'):
		obj := map[string]any{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, ok := kt.(string)
			if !ok {
				return nil, errNotObject
			}
			k = imitatedMark.ReplaceAllString(k, defusedMark)
			if _, dup := obj[k]; dup {
				return nil, errKeysCollide
			}
			if obj[k], err = decodeValue(dec, depth+1, left); err != nil {
				return nil, err
			}
		}
		_, err := dec.Token()
		return obj, err
	case json.Delim('['):
		arr := []any{}
		for dec.More() {
			v, err := decodeValue(dec, depth+1, left)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err := dec.Token()
		return arr, err
	}
	if s, ok := tok.(string); ok {
		return imitatedMark.ReplaceAllString(s, defusedMark), nil
	}
	return tok, nil
}

// indentOf is the indent of the lines of a rendered object. A line starts with
// a name, a value or a bracket, so spaces at its start are never an argument.
var indentOf = regexp.MustCompile(`(?m)^ +`)

// Indented puts the indent back into a preview that PreviewJSON stored
// without it, so it reads as every other one does. The console and the phone
// app draw their table only from the layout of Go's encoder with a two-space
// indent. Any other text comes back as it is.
func Indented(preview string) string {
	if !strings.HasPrefix(preview, "{\n\"") {
		return preview
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(preview), "", "  "); err != nil {
		return preview
	}
	return buf.String()
}

// renderCut writes obj in the layout of Go's encoder with HTML escaping off
// and a two-space indent, with every string value that keep bytes can
// shorten cut, and the top-level entries that hold a cut after the others. Both
// groups keep sorted keys. cut reports whether any value was cut. The writer
// stops with errOverMax once the text is longer than max, because the indent
// of a wide nested object is many times its size.
func renderCut(obj map[string]any, keep, max int) (text string, cut bool, err error) {
	w := &cutWriter{keep: keep, max: max}
	w.enc = json.NewEncoder(&w.buf)
	w.enc.SetEscapeHTML(false)
	var whole, held []string
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		start, before := w.buf.Len(), w.cuts
		w.indent(1)
		w.leaf(k)
		w.buf.WriteString(": ")
		w.value(obj[k], 1)
		if w.over() {
			return "", false, errOverMax
		}
		entry := string(w.buf.Bytes()[start:])
		if w.cuts > before {
			held = append(held, entry)
		} else {
			whole = append(whole, entry)
		}
	}
	if w.err != nil {
		return "", false, w.err
	}
	return "{" + strings.Join(append(whole, held...), ",") + "\n}", len(held) > 0, nil
}

// cutWriter is the state of one renderCut: the text so far, the encoder
// that writes its strings, numbers, booleans and nulls, the budget, the
// count of values cut and the first encode error.
type cutWriter struct {
	buf  bytes.Buffer
	enc  *json.Encoder
	keep int
	max  int
	cuts int
	err  error
}

// over reports that the text is past max, so the try cannot fit.
func (w *cutWriter) over() bool { return w.buf.Len() > w.max }

// leaf writes v as Go's encoder writes it.
func (w *cutWriter) leaf(v any) {
	if err := w.enc.Encode(v); err != nil {
		if w.err == nil {
			w.err = err
		}
		return
	}
	w.buf.Truncate(w.buf.Len() - 1) // Encode ends each value with a newline
}

func (w *cutWriter) indent(depth int) {
	w.buf.WriteByte('\n')
	for range depth {
		w.buf.WriteString("  ")
	}
}

func (w *cutWriter) value(v any, depth int) {
	if w.over() {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			w.buf.WriteString("{}")
			return
		}
		w.buf.WriteByte('{')
		for i, k := range slices.Sorted(maps.Keys(x)) {
			if w.over() {
				return
			}
			if i > 0 {
				w.buf.WriteByte(',')
			}
			w.indent(depth + 1)
			w.leaf(k)
			w.buf.WriteString(": ")
			w.value(x[k], depth+1)
		}
		w.indent(depth)
		w.buf.WriteByte('}')
	case []any:
		if len(x) == 0 {
			w.buf.WriteString("[]")
			return
		}
		w.buf.WriteByte('[')
		for i, e := range x {
			if w.over() {
				return
			}
			if i > 0 {
				w.buf.WriteByte(',')
			}
			w.indent(depth + 1)
			w.value(e, depth+1)
		}
		w.indent(depth)
		w.buf.WriteByte(']')
	case string:
		w.leaf(w.cut(x))
	case wholeText:
		w.leaf(string(x))
	default:
		w.leaf(x)
	}
}

// cut keeps a head of three quarters of the budget and a tail of the rest
// of the budget, both on rune boundaries, around a mark that counts the
// bytes left out. s stays whole when it fits the budget or when the cut is
// not shorter.
func (w *cutWriter) cut(s string) string {
	if len(s) <= w.keep {
		return s
	}
	head := safeHead(s, w.keep*3/4)
	tail := safeTail(s, w.keep-w.keep*3/4)
	out := head + fmt.Sprintf(" ...[%d bytes elided]... ", len(s)-len(head)-len(tail)) + tail
	if len(out) >= len(s) {
		return s
	}
	w.cuts++
	return out
}
