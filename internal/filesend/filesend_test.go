package filesend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// emptyDigest is the SHA-256 of no bytes as a file object writes it.
const emptyDigest = "47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU"

// fileObject answers a file object as JSON with the members of edit in
// place of, or beside, those of a valid one. A nil value removes a member.
func fileObject(t *testing.T, edit map[string]any) []byte {
	t.Helper()
	obj := map[string]any{"id": "f1", "name": "app.aab", "mimeType": "application/zip", "size": 26100000,
		"digest": map[string]any{"algorithm": "sha-256", "value": emptyDigest}}
	for k, v := range edit {
		if v == nil {
			delete(obj, k)
			continue
		}
		obj[k] = v
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestFileJSON pins the members of a file object: a File writes exactly
// those of the spec, and a reader takes nothing else for one.
func TestFileJSON(t *testing.T) {
	digest := func(alg, value string) map[string]any { return map[string]any{"algorithm": alg, "value": value} }
	rows := []struct {
		name string
		edit map[string]any
		ok   bool
	}{
		{"every member", nil, true},
		{"the last id", map[string]any{"id": "f10"}, true},
		{"an empty file", map[string]any{"size": 0}, true},
		{"the largest file", map[string]any{"size": maxFileBytes}, true},
		{"a name of 255 bytes", map[string]any{"name": strings.Repeat("n", 255)}, true},
		{"a name with an apostrophe, a space and an accent", map[string]any{"name": "it's an é.txt"}, true},
		{"a type with every mark a type may hold", map[string]any{"mimeType": "application/vnd.a-b_c+d.1!#$&^"}, true},

		{"no id", map[string]any{"id": nil}, false},
		{"no name", map[string]any{"name": nil}, false},
		{"no type", map[string]any{"mimeType": nil}, false},
		{"no size", map[string]any{"size": nil}, false},
		{"no digest", map[string]any{"digest": nil}, false},
		{"a member too many", map[string]any{"data": "UEsDBA"}, false},
		{"a member in another case", map[string]any{"id": nil, "ID": "f1"}, false},
		{"the id f0", map[string]any{"id": "f0"}, false},
		{"the id f11", map[string]any{"id": "f11"}, false},
		{"the id f01", map[string]any{"id": "f01"}, false},
		{"an id with a line break", map[string]any{"id": "f1\n"}, false},
		{"an empty name", map[string]any{"name": ""}, false},
		{"a name of 256 bytes", map[string]any{"name": strings.Repeat("n", 256)}, false},
		{"a name of 128 letters of two bytes", map[string]any{"name": strings.Repeat("é", 128)}, false},
		{"a name with a double quote", map[string]any{"name": `a".txt`}, false},
		{"a name with a slash", map[string]any{"name": "a/b.txt"}, false},
		{"a name with a backslash", map[string]any{"name": `a\b.txt`}, false},
		{"a name with a line break", map[string]any{"name": "a\r\nb.txt"}, false},
		{"a name with a control character past ASCII", map[string]any{"name": "a\u0085b"}, false},
		{"the name of the folder", map[string]any{"name": "."}, false},
		{"the name of the folder above", map[string]any{"name": ".."}, false},
		{"a type in upper case", map[string]any{"mimeType": "Application/Zip"}, false},
		{"a type with a parameter", map[string]any{"mimeType": "text/plain; charset=utf-8"}, false},
		{"a type with a line break", map[string]any{"mimeType": "text/plain\r\nX: y"}, false},
		{"a wildcard as the type", map[string]any{"mimeType": "image/*"}, false},
		{"a negative size", map[string]any{"size": -1}, false},
		{"a size over the largest", map[string]any{"size": maxFileBytes + 1}, false},
		{"a size as text", map[string]any{"size": "1"}, false},
		{"a size with a fraction", map[string]any{"size": 1.5}, false},
		{"another algorithm", map[string]any{"digest": digest("sha-512", emptyDigest)}, false},
		{"the algorithm in upper case", map[string]any{"digest": digest("SHA-256", emptyDigest)}, false},
		{"a digest with padding", map[string]any{"digest": digest("sha-256", emptyDigest+"=")}, false},
		{"a digest of 31 bytes", map[string]any{"digest": digest("sha-256", strings.Repeat("A", 42))}, false},
		{"a digest of 31 bytes and a line break", map[string]any{"digest": digest("sha-256", strings.Repeat("A", 42)+"\n")}, false},
		{"a digest of 33 bytes", map[string]any{"digest": digest("sha-256", strings.Repeat("A", 44))}, false},
		{"a digest whose last letter carries bits that count for nothing",
			map[string]any{"digest": digest("sha-256", strings.Repeat("A", 42)+"B")}, false},
		{"a digest with a member too many",
			map[string]any{"digest": map[string]any{"algorithm": "sha-256", "value": emptyDigest, "x": 1}}, false},
		{"a digest without a value", map[string]any{"digest": map[string]any{"algorithm": "sha-256"}}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			raw := fileObject(t, row.edit)
			var f File
			if err := json.Unmarshal(raw, &f); (err == nil) != row.ok {
				t.Fatalf("Unmarshal(%s) = %v, want ok %v", raw, err, row.ok)
			}
			if !row.ok {
				return
			}
			again, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			_, _ = json.Unmarshal(again, &got), json.Unmarshal(raw, &want)
			if g, w := mustJSON(t, got), mustJSON(t, want); g != w {
				t.Errorf("the File writes\n%s\nwant\n%s", g, w)
			}
		})
	}
	for _, raw := range []string{`null`, `[]`, `"f1"`, `{}`, `{"id":null,"name":null,"mimeType":null,"size":null,"digest":null}`,
		strings.Replace(string(fileObject(t, nil)), "26100000", "null", 1)} {
		if err := json.Unmarshal([]byte(raw), new(File)); err == nil {
			t.Errorf("%s reads as a file object", raw)
		}
	}
}

// mustJSON answers v as JSON.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestFileMemberOrder pins the bytes of a file object, the ones the spec
// shows.
func TestFileMemberOrder(t *testing.T) {
	f := File{ID: "f1", Name: "a&b.txt", MimeType: "text/plain", Size: 0, Digest: Digest{Algorithm: "sha-256", Value: emptyDigest}}
	args, err := Walk(object(t, `{"properties":{"f":{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":1}}}}`),
		json.RawMessage(`{"f":"a&b.txt"}`), func(string, Mark, any) (any, error) { return f, nil })
	want := `{"f":{"id":"f1","name":"a&b.txt","mimeType":"text/plain","size":0,"digest":{"algorithm":"sha-256","value":"` + emptyDigest + `"}}}`
	if err != nil || string(args) != want {
		t.Errorf("the call holds\n%s, %v\nwant\n%s", args, err, want)
	}
}

// TestFileString pins the text an approver reads for a file.
func TestFileString(t *testing.T) {
	digest := Digest{Algorithm: "sha-256", Value: emptyDigest} // e3b0c44298fc1c14...
	rows := []struct {
		size int64
		want string
	}{
		{26100000, "26.1 MB"}, {0, "0 bytes"}, {1, "1 byte"}, {2, "2 bytes"}, {999, "999 bytes"},
		{1000, "1 KB"}, {64 << 10, "65.5 KB"}, {999_949, "999.9 KB"}, {999_950, "1 MB"},
		{999_949_999, "999.9 MB"}, {999_950_000, "1 GB"}, {5 << 30, "5.4 GB"},
	}
	for _, row := range rows {
		f := File{ID: "f1", Name: "app.aab", MimeType: "application/zip", Size: row.size, Digest: digest}
		if got, want := f.String(), "app.aab, "+row.want+", application/zip, SHA-256 e3b0c44298fc"; got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
	if got := (File{Name: "a", Digest: Digest{Value: "!"}}).String(); !strings.HasPrefix(got, "a, 0 bytes") {
		t.Errorf("a File that was never checked reads %q", got)
	}
}

// object decodes a JSON object.
func object(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return m
}

// specFiles answers the examples of one folder of the spec by name.
func specFiles(t testing.TB, folder string) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "spec", "file-send", "examples", folder, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no examples in %s: %v", folder, err)
	}
	docs := map[string][]byte{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		docs[strings.TrimSuffix(filepath.Base(p), ".json")] = raw
	}
	return docs
}
