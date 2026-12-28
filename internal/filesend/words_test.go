package filesend

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// TestTypeWords pins how a sentence names the types a mark allows.
func TestTypeWords(t *testing.T) {
	for _, tc := range []struct {
		types []string
		want  string
	}{
		{[]string{"image/png"}, "image/png"},
		{[]string{"image/png", "image/jpeg"}, "image/png or image/jpeg"},
		{[]string{"image/*", "application/pdf", "text/csv"}, "every image type, application/pdf or text/csv"},
		{[]string{"*/*"}, "every type"},
		{[]string{"image/png", "*/*"}, "every type"},
		{nil, ""},
	} {
		if got := TypeWords(tc.types); got != tc.want {
			t.Errorf("TypeWords(%q) = %q, want %q", tc.types, got, tc.want)
		}
	}
}

// TestMarked pins that Marked finds a mark where Walk looks for one and
// nowhere else.
func TestMarked(t *testing.T) {
	mark := map[string]any{"type": "string", "x-straza-file": map[string]any{}}
	for _, tc := range []struct {
		name   string
		schema map[string]any
		want   bool
	}{
		{"no schema", nil, false},
		{"a mark at the top", mark, true},
		{"a mark below properties and items", map[string]any{"properties": map[string]any{"a": map[string]any{"items": mark}}}, true},
		{"a mark below additionalProperties", map[string]any{"additionalProperties": mark}, false},
		{"the keyword inside a default", map[string]any{"properties": map[string]any{"a": map[string]any{"default": mark}}}, false},
	} {
		if got := Marked(tc.schema); got != tc.want {
			t.Errorf("%s: Marked = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestFileOf pins that a decoded value reads as a file object only when it
// is one by the rules of the spec, whatever type its numbers were decoded to.
func TestFileOf(t *testing.T) {
	const good = `{"id":"f1","name":"app.aab","mimeType":"application/zip","size":26100000,"digest":{"algorithm":"sha-256","value":"OMV1R93Cn_41bv2dal55D0BBXQAmEhoz7TcnFHTnQz0"}}`
	for _, numbers := range []bool{false, true} {
		dec := json.NewDecoder(strings.NewReader(good))
		if numbers {
			dec.UseNumber()
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		f, err := FileOf(v)
		want := File{ID: "f1", Name: "app.aab", MimeType: "application/zip", Size: 26100000,
			Digest: Digest{Algorithm: "sha-256", Value: "OMV1R93Cn_41bv2dal55D0BBXQAmEhoz7TcnFHTnQz0"}}
		if err != nil || !reflect.DeepEqual(f, want) {
			t.Errorf("with numbers %v FileOf = %+v, %v", numbers, f, err)
		}
	}
	for _, v := range []any{nil, "app.aab", 5.0, []any{}, map[string]any{}, map[string]any{"id": "f1", "data": "aGk="}} {
		if f, err := FileOf(v); err == nil || !reflect.DeepEqual(f, File{}) {
			t.Errorf("FileOf(%v) = %+v, %v, want an error", v, f, err)
		}
	}
}

// TestSizeWords pins the words for the size of a file, for the limit of a
// tool, and for the two beside each other in a refusal, over the cases that
// the console's twin is held to as well.
func TestSizeWords(t *testing.T) {
	raw, err := os.ReadFile("../../pkg/api/testdata/file-size-words.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Words, Apart []struct {
			Bytes, Of   int64
			Size, Limit string
		}
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases.Words) == 0 || len(cases.Apart) == 0 {
		t.Fatalf("the cases cannot be read: %v", err)
	}
	for _, tc := range cases.Words {
		if size, limit := SizeWords(tc.Bytes), LimitWords(tc.Bytes); size != tc.Size || limit != tc.Limit {
			t.Errorf("%d bytes read %q as a size and %q as a limit, want %q and %q", tc.Bytes, size, limit, tc.Size, tc.Limit)
		}
	}
	for _, tc := range cases.Apart {
		if size, limit := SizesApart(tc.Bytes, tc.Of); size != tc.Size || limit != tc.Limit {
			t.Errorf("a file of %d bytes beside the limit %d reads %q and %q, want %q and %q", tc.Bytes, tc.Of, size, limit, tc.Size, tc.Limit)
		}
	}
}
