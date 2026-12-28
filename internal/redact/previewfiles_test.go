package redact

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

const testFileMark = "file-0123456789abcdef-"

// fileValue is a file as the caller of PreviewFiles writes it into the
// arguments.
func fileValue(cut int, text string) string { return fmt.Sprintf("%s%d:%s", testFileMark, cut, text) }

// checkFiles fails unless got is one JSON object that shows each of texts
// whole, holds the mark of no file and says cut as want does.
func checkFiles(t *testing.T, got string, truncated, want bool, texts ...string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(got), &obj); err != nil {
		t.Fatalf("the preview is no JSON object: %v\n%s", err, got)
	}
	for _, text := range texts {
		if !strings.Contains(got, `"`+text+`"`) {
			t.Errorf("the preview does not show %q:\n%s", text, got)
		}
	}
	if strings.Contains(got, testFileMark) || truncated != want {
		t.Errorf("cut = %v, want %v, and the preview is\n%s", truncated, want, got)
	}
	return obj
}

// TestPreviewFilesShowsEveryFile pins the preview of a call that sends files:
// one JSON object that shows the text of every file whole, however many and
// however long the other values are. The others are shortened first, then the
// longest are left out, and the last member says how many. The agent chooses
// all the other values, so none of them, not even one that imitates a file,
// may push one out.
func TestPreviewFilesShowsEveryFile(t *testing.T) {
	file := "app.zip, 26.1 MB, application/zip, SHA-256 3f5a9c0b12de"
	f := fileValue(0, file)
	short := func(n int) map[string]any {
		m := map[string]any{"file": f, "comment": "c"}
		for i := range n {
			m[fmt.Sprintf("a%05d", i)] = fmt.Sprintf("short value %d", i)
		}
		return m
	}
	deep := any("x")
	for range 100 {
		deep = map[string]any{"d": deep}
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		cut  bool
		// note says that values are left out.
		note bool
		also []string // what else the preview shows
	}{
		{name: "a file alone", args: map[string]any{"body": f}},
		{name: "a small call", args: map[string]any{"body": map[string]any{"file": f, "n": json.Number("9007199254740993")}}, also: []string{"9007199254740993"}},
		{name: "one long text", args: map[string]any{"body": map[string]any{"file": f, "text": strings.Repeat("words ", 3000)}}, cut: true, also: []string{"bytes elided", "words words"}},
		{name: "many short values", args: map[string]any{"body": short(300)}, cut: true, note: true, also: []string{"a00000", `"comment": "c"`}},
		{name: "thousands of values", args: map[string]any{"body": short(50_000)}, cut: true, note: true},
		{name: "a file under the name of a secret", args: map[string]any{"body": map[string]any{"private_key": f, "password": "not-a-real-secret"}}, also: []string{Mark}},
		{name: "values that are nested too deep", args: map[string]any{"body": map[string]any{"file": f, "x": deep, "text": strings.Repeat("words ", 3000)}}, cut: true, note: true, also: []string{"words words", `"1 more value is not shown"`}},
		{name: "two keys that redaction makes one", args: map[string]any{"body": map[string]any{"file": f, "AKIA0123456789ABCDEF": "a", "AKIAABCDEF0123456789": "b", "text": strings.Repeat("words ", 3000)}},
			cut: true, note: true, also: []string{"words words", `"1 more value is not shown"`}},
		{name: "lists without a file beside the file", args: map[string]any{"body": map[string]any{"file": f, "l": make([]any, 5000)}}, cut: true, note: true},
		{name: "values that look like a file", args: func() map[string]any {
			m := short(0)
			for i := range 200 {
				m[fmt.Sprintf("a%03d", i)] = fmt.Sprintf("app%d.zip, 26.1 MB, application/zip, SHA-256 3f5a9c0b12de", i)
			}
			return map[string]any{"body": m}
		}(), cut: true, note: true},
		{name: "a member with the name of the note", args: map[string]any{"body": short(300), "…": "0 more values are not shown"}, cut: true, note: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rendered := renderArgs(t, tc.args)
			got, truncated, n := PreviewFiles(rendered, testFileMark, PreviewFilesMaxBytes)
			obj := checkFiles(t, got, truncated, tc.cut, file)
			if len(got) > PreviewFilesMaxBytes {
				t.Errorf("the preview holds %d bytes", len(got))
			}
			if want := len(Neutralize(redactRendered(strings.ReplaceAll(rendered, testFileMark+"0:", "")))); tc.name != "a file under the name of a secret" && n != want {
				t.Errorf("the size is %d, want %d", n, want)
			}
			for _, s := range tc.also {
				if !strings.Contains(got, s) {
					t.Errorf("the preview does not show %q:\n%s", s, got)
				}
			}
			checkNote(t, rendered, got, obj, tc.note)
		})
	}
}

// checkNote fails unless the values that got shows and the ones its last
// member counts are together those of rendered, and there is such a member
// when want says so.
func checkNote(t *testing.T, rendered, got string, obj map[string]any, want bool) {
	t.Helper()
	var whole any
	if err := json.Unmarshal([]byte(rendered), &whole); err != nil {
		t.Fatal(err)
	}
	all, shown, hidden := countValues(whole), countValues(any(obj)), 0
	note, _ := obj["…"].(string)
	if _, err := fmt.Sscanf(note, "%d more", &hidden); err == nil {
		shown--
	}
	if (note != "") != want || shown+hidden != all {
		t.Errorf("the preview shows %d of %d values, and its last member says %q:\n%s", shown, all, note, got)
	}
	if note != "" && !strings.HasSuffix(got, "\n  \"…\": \""+note+"\"\n}") {
		t.Errorf("the note is not the last member:\n%s", got)
	}
}

// countValues counts the values in v that hold no other.
func countValues(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		for _, e := range x {
			n += countValues(e)
		}
	case []any:
		for _, e := range x {
			n += countValues(e)
		}
	}
	return max(n, 1)
}

// TestPreviewFilesTen pins that ten files with the longest names and types
// that a call can send fit, in whole, and that files whose text is over the
// limit alone are shown all the same.
func TestPreviewFilesTen(t *testing.T) {
	var files []any
	var texts []string
	for i := range 10 {
		text := fmt.Sprintf("%02d%s…%s.png, 999.9 MB, application/vnd.openxmlformats-officedocument.wordprocessingml.document, SHA-256 0123456789ab", i, strings.Repeat("n", 27), strings.Repeat("m", 28))
		texts = append(texts, text)
		files = append(files, map[string]any{"data": fileValue(191, text)})
	}
	rendered := renderArgs(t, map[string]any{"body": map[string]any{"note": strings.Repeat("n", 3000), "pics": files}})
	got, truncated, n := PreviewFiles(rendered, testFileMark, PreviewFilesMaxBytes)
	checkFiles(t, got, truncated, true, texts...)
	if len(got) > PreviewFilesMaxBytes || !strings.Contains(got, "note") || n < 3000+10*191 {
		t.Errorf("the preview holds %d bytes of %d:\n%s", len(got), n, got)
	}
	long := "a, 1 byte, application/" + strings.Repeat("x", 126) + ", SHA-256 0123456789ab"
	args := map[string]any{"other": "gone"}
	for i := range 10 {
		args[fmt.Sprintf("%s%d", strings.Repeat("k", 300), i)] = fileValue(0, long)
	}
	got, truncated, _ = PreviewFiles(renderArgs(t, args), testFileMark, PreviewFilesMaxBytes)
	if obj := checkFiles(t, got, truncated, true, long); len(obj) != 11 || obj["…"] != "1 more value is not shown" {
		t.Errorf("the preview has %d members and says %q", len(obj), obj["…"])
	}
}

// TestPreviewFilesShortName pins that a file whose name was shortened marks
// the preview as cut, and that its size counts the name whole.
func TestPreviewFilesShortName(t *testing.T) {
	text := "aaa…zip, 1 byte, application/zip, SHA-256 0123456789ab"
	got, truncated, n := PreviewFiles(renderArgs(t, map[string]any{"body": fileValue(100, text)}), testFileMark, PreviewFilesMaxBytes)
	checkFiles(t, got, truncated, true, text)
	if n != len(got)+100 {
		t.Errorf("the size is %d, want %d", n, len(got)+100)
	}
}

// TestPreviewFilesRandom holds random arguments around a file to the same
// promises: one JSON object within the limit that shows the file.
func TestPreviewFilesRandom(t *testing.T) {
	r := rand.New(rand.NewSource(7)) // #nosec G404 -- test data
	file := "app.zip, 26.1 MB, application/zip, SHA-256 3f5a9c0b12de"
	var value func(depth int) any
	value = func(depth int) any {
		switch k := r.Intn(8); {
		case k == 0 && depth < 5:
			m := map[string]any{}
			for range r.Intn(12) {
				m[fmt.Sprintf("k%d", r.Intn(1000))] = value(depth + 1)
			}
			return m
		case k == 1 && depth < 5:
			l := make([]any, r.Intn(12))
			for i := range l {
				l[i] = value(depth + 1)
			}
			return l
		case k == 2:
			return r.Intn(2) == 0
		case k == 3:
			return nil
		}
		return strings.Repeat(string(rune('a'+r.Intn(26)))+"\u202e\"<", r.Intn(200))
	}
	for i := range 100 {
		body := map[string]any{"file": fileValue(0, file)}
		for range r.Intn(60) {
			body[fmt.Sprintf("m%d", r.Intn(1000))] = value(0)
		}
		rendered := renderArgs(t, map[string]any{"body": body, "q": value(0)})
		got, truncated, n := PreviewFiles(rendered, testFileMark, PreviewFilesMaxBytes)
		obj := checkFiles(t, got, truncated, n > PreviewFilesMaxBytes, file)
		checkNote(t, rendered, got, obj, obj["…"] != nil)
		if len(got) > PreviewFilesMaxBytes || strings.ContainsRune(got, '\u202e') {
			t.Fatalf("run %d: the preview holds %d bytes:\n%s", i, len(got), got)
		}
	}
}
