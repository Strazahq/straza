package filesend

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestParseMark pins the mark a document may write, as YAML and as the
// stored JSON decode it.
func TestParseMark(t *testing.T) {
	const noMax = "marks a file without maxBytes. Write one up to 5368709120."
	badType := func(s string) string {
		return "allows the file type " + s + ". Write one like image/* or */*, and application/octet-stream only in sendAs."
	}
	rows := []struct {
		name, mark string
		want       Mark
		err        string
	}{
		{"types and a limit", `{types: [image/png], maxBytes: 1}`, Mark{Types: []string{"image/png"}, MaxBytes: 1}, ""},
		{"every member", `{types: [image/*, application/pdf], maxBytes: 5368709120, as: dataUrl, sendAs: application/octet-stream}`,
			Mark{Types: []string{"image/*", "application/pdf"}, MaxBytes: 5 << 30, As: "dataUrl", SendAs: "application/octet-stream"}, ""},
		{"every type", `{types: ['*/*'], maxBytes: 10485760, as: base64}`, Mark{Types: []string{"*/*"}, MaxBytes: 10 << 20, As: "base64"}, ""},
		{"base64url", `{types: ['*/*'], maxBytes: 1, as: base64url}`, Mark{Types: []string{"*/*"}, MaxBytes: 1, As: "base64url"}, ""},
		{"a limit with a zero fraction", `{types: ['*/*'], maxBytes: 5.0}`, Mark{Types: []string{"*/*"}, MaxBytes: 5}, ""},
		{"sendAs in upper case", `{types: ['*/*'], maxBytes: 1, sendAs: image/PNG}`, Mark{Types: []string{"*/*"}, MaxBytes: 1, SendAs: "image/PNG"}, ""},

		{"no limit", `{types: ['*/*']}`, Mark{}, noMax},
		{"a limit of null", `{types: ['*/*'], maxBytes: null}`, Mark{}, noMax},
		{"a limit of 0", `{types: ['*/*'], maxBytes: 0}`, Mark{}, "marks a file with a maxBytes that is no whole number from 1 to 5368709120. Write one in that range."},
		{"a limit over 5 GiB", `{types: ['*/*'], maxBytes: 5368709121}`, Mark{}, "marks a file with a maxBytes that is no whole number from 1 to 5368709120. Write one in that range."},
		{"a negative limit", `{types: ['*/*'], maxBytes: -1}`, Mark{}, "marks a file with a maxBytes that is no whole number from 1 to 5368709120. Write one in that range."},
		{"a limit with a fraction", `{types: ['*/*'], maxBytes: 1.5}`, Mark{}, "marks a file with a maxBytes that is no whole number from 1 to 5368709120. Write one in that range."},
		{"a limit as text", `{types: ['*/*'], maxBytes: "10"}`, Mark{}, "marks a file with a maxBytes that is no whole number from 1 to 5368709120. Write one in that range."},
		{"no types", `{maxBytes: 1}`, Mark{}, "marks a file without types. Write a list such as [image/*]."},
		{"an empty list of types", `{types: [], maxBytes: 1}`, Mark{}, "marks a file without types. Write a list such as [image/*]."},
		{"32 types", `{types: [` + strings.Repeat("a/b, ", 32) + `], maxBytes: 1}`, Mark{Types: slices.Repeat([]string{"a/b"}, 32), MaxBytes: 1}, ""},
		{"33 types", `{types: [` + strings.Repeat("a/b, ", 33) + `], maxBytes: 1}`, Mark{}, "marks a file with more than 32 types. Write at most 32, or a wildcard such as image/*."},
		{"types as one text", `{types: image/png, maxBytes: 1}`, Mark{}, "marks a file without types. Write a list such as [image/*]."},
		{"a type that is no text", `{types: [1], maxBytes: 1}`, Mark{}, badType("1")},
		{"application/octet-stream", `{types: [image/png, application/octet-stream], maxBytes: 1}`, Mark{}, badType("application/octet-stream")},
		{"a type in upper case", `{types: [Application/Octet-Stream], maxBytes: 1}`, Mark{}, badType("Application/Octet-Stream")},
		{"a wildcard in front", `{types: ['*/png'], maxBytes: 1}`, Mark{}, badType("*/png")},
		{"a star alone", `{types: ['*'], maxBytes: 1}`, Mark{}, badType("*")},
		{"a type with a parameter", `{types: ['text/plain; charset=utf-8'], maxBytes: 1}`, Mark{}, badType(`"text/plain; charset=utf-8"`)},
		{"a file ending", `{types: [.png], maxBytes: 1}`, Mark{}, badType(".png")},
		{"a type with a line break", `{types: ["a/b\nc"], maxBytes: 1}`, Mark{}, badType(`"a/b\nc"`)},
		{"a type of 200 letters", `{types: [a/` + strings.Repeat("b", 198) + `], maxBytes: 1}`, Mark{}, badType(`"a/` + strings.Repeat("b", 62) + `"...`)},
		{"another spelling", `{types: ['*/*'], maxBytes: 1, as: hex}`, Mark{}, "marks a file as another text than base64, base64url or dataUrl. Write one of these."},
		{"sendAs with a wildcard", `{types: ['*/*'], maxBytes: 1, sendAs: image/*}`, Mark{}, "marks a file with a sendAs that is no media type. Write one such as application/octet-stream."},
		{"sendAs with a line break", `{types: ['*/*'], maxBytes: 1, sendAs: "a/b\r\nX: y"}`, Mark{}, "marks a file with a sendAs that is no media type. Write one such as application/octet-stream."},
		{"a member the mark does not know", `{types: ['*/*'], maxBytes: 1, accept: x}`, Mark{}, "marks a file with a member other than types, maxBytes, as and sendAs. Remove it."},
		{"a member in another case", `{types: ['*/*'], maxbytes: 1}`, Mark{}, "marks a file with a member other than types, maxBytes, as and sendAs. Remove it."},
		{"no mapping", `true`, Mark{}, "marks a file without types. Write a list such as [image/*]."},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var fromYAML, fromJSON any
			if err := yaml.Unmarshal([]byte(row.mark), &fromYAML); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(mustJSON(t, fromYAML)), &fromJSON); err != nil {
				t.Fatal(err)
			}
			for from, v := range map[string]any{"YAML": fromYAML, "JSON": fromJSON} {
				got, err := ParseMark(v)
				if fmt.Sprint(err) != row.err && (err != nil || row.err != "") {
					t.Errorf("from %s: error\n%v\nwant\n%s", from, err, row.err)
				}
				if !reflect.DeepEqual(got, row.want) {
					t.Errorf("from %s: %+v, want %+v", from, got, row.want)
				}
			}
		})
	}
}

// TestParseMarkInt64 pins a limit that YAML decodes as an int64, as it does
// for a number over 2 GiB where an int has 32 bits.
func TestParseMarkInt64(t *testing.T) {
	m, err := ParseMark(map[string]any{"types": []any{"*/*"}, "maxBytes": int64(maxFileBytes)})
	if err != nil || m.MaxBytes != maxFileBytes {
		t.Errorf("ParseMark = %+v, %v", m, err)
	}
}

// marked is a schema that marks the string d of each entry of body.b, the
// string body.a and the whole of the argument raw.
const marked = `{"type":"object","properties":{
	"owner":{"type":"string"},
	"raw":{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":3}},
	"body":{"type":"object","properties":{
		"n":{"type":"number"},
		"list":{"type":"array","items":{"type":"string"}},
		"a":{"type":"string","description":"d","x-straza-file":{"types":["image/*"],"maxBytes":1}},
		"b":{"type":"array","items":{"type":"object","properties":{
			"d":{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":2,"as":"dataUrl"}}}}}}}}}`

// TestWalk pins the order of the visits, the names of the fields, and that
// nothing but a marked value changes.
func TestWalk(t *testing.T) {
	files := func(n int) string {
		return `{"body":{"b":[` + strings.TrimSuffix(strings.Repeat(`{"d":"x"},`, n), ",") + `]}}`
	}
	rows := []struct {
		name, schema, args string
		visits             string // the fields and values, in order
		want               string // the arguments, "" for the ones handed in
		err                string // a part of the error, "" for none
	}{
		{"sorted keys, then the index", marked, `{"raw":"r","owner":"o","body":{"b":[{"d":"x"},{},{"d":"y"}],"a":"z"}}`,
			"body.a=z body.b[0].d=x body.b[2].d=y raw=r",
			`{"body":{"a":"f1","b":[{"d":"f2"},{},{"d":"f3"}]},"owner":"o","raw":"f4"}`, ""},
		{"a number keeps its digits and a text its letters", marked, `{"body":{"a":"z","n":9007199254740993.10,"list":["<&>\u2028"]}}`,
			"body.a=z", `{"body":{"a":"f1","list":["<&>\u2028"],"n":9007199254740993.10}}`, ""},
		{"the last of two equal keys counts", marked, `{"raw":"r","raw":"s"}`, "raw=s", `{"raw":"f1"}`, ""},
		{"a value of any kind is handed on", marked, `{"raw":{"id":"f1"}}`, "raw=map[id:f1]", `{"raw":"f1"}`, ""},
		{"null is handed on", marked, `{"raw":null}`, "raw=<nil>", `{"raw":"f1"}`, ""},
		{"ten files", marked, files(10), strings.TrimSuffix(fields("body.b[%d].d=x ", 10), " "), "*", ""},

		{"no file given", marked, `{ "owner": "o", "body": {"b": []} }`, "", "", ""},
		{"no arguments", marked, ``, "", "", ""},
		{"a schema without a mark", `{"properties":{"a":{"type":"string"}}}`, `{ "a" : 1.0, "a": 2 }`, "", "", ""},
		{"arguments that are no JSON, without a mark", `{}`, `{`, "", "", ""},
		{"a schema of nothing", `{}`, `{"a":1}`, "", "", ""},
		{"a mark under additionalProperties is no file", `{"properties":{"a":{"additionalProperties":{"x-straza-file":{}}}}}`, `{"a":{"b":"x"}}`, "", "", ""},
		{"a mark inside a default is no file", `{"properties":{"a":{"default":{"x-straza-file":{}},"enum":[{"x-straza-file":{}}]}}}`, `{"a":"x"}`, "", "", ""},
		{"a property named like the mark is no file", `{"properties":{"x-straza-file":{"type":"string"}}}`, `{"x-straza-file":"x"}`, "", "", ""},
		{"a property the schema does not name", marked, `{"other":{"a":"x"},"raw":"r"}`, "raw=r", `{"other":{"a":"x"},"raw":"f1"}`, ""},
		{"null where a schema of two types holds files", `{"properties":{"a":{"type":["object","null"],"properties":{"f":{"x-straza-file":{"types":["*/*"],"maxBytes":1}}}}}}`,
			`{"a":null}`, "", "", ""},
		{"another kind where no file is", marked, `{"body":{"list":{"a":1},"a":"z"}}`, "body.a=z", `{"body":{"a":"f1","list":{"a":1}}}`, ""},

		{"eleven files", marked, files(11), strings.TrimSuffix(fields("body.b[%d].d=x ", 10), " "), "", "body.b[10].d"},
		{"a list where an object holds files", marked, `{"body":["x"]}`, "", "", "body"},
		{"a text where an object holds files", marked, `{"body":"x"}`, "", "", "body"},
		{"an object where a list holds files", marked, `{"body":{"b":{"d":"x"}}}`, "", "", "body.b"},
		{"a text where an entry is an object", marked, `{"body":{"b":["x"]}}`, "", "", "body.b[0]"},
		{"null where an object holds files", marked, `{"body":null}`, "", "", "body"},
		{"a list as the arguments", marked, `[]`, "", "", "the arguments are not one JSON object"},
		{"null as the arguments", marked, `null`, "", "", "the arguments are not one JSON object"},
		{"arguments that are no JSON", marked, `{"raw":`, "", "", "the arguments are not one JSON object"},
		{"two objects as the arguments", marked, `{} {}`, "", "", "the arguments are not one JSON object"},
		{"arguments nested too deep", marked, `{"x":` + strings.Repeat("[", 128) + strings.Repeat("]", 128) + `}`, "", "", "128 levels"},
		{"too many values", marked, `{"x":[` + strings.Repeat("[],", 60_000) + `0]}`, "", "", "100000 values"},
		{"a mark that cannot be read", `{"properties":{"a":{"properties":{"f":{"x-straza-file":{"types":["*/*"]}}}}}}`, `{"a":{"f":"x"}}`, "", "",
			"a.f marks a file without maxBytes"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			schema := object(t, row.schema)
			var visits []string
			got, err := Walk(schema, json.RawMessage(row.args), func(field string, m Mark, v any) (any, error) {
				visits = append(visits, fmt.Sprintf("%s=%v", field, v))
				if m.MaxBytes == 0 {
					t.Errorf("%s: the visit has no mark", field)
				}
				return fmt.Sprintf("f%d", len(visits)), nil
			})
			if s := strings.Join(visits, " "); s != row.visits {
				t.Errorf("visits\n%s\nwant\n%s", s, row.visits)
			}
			if !reflect.DeepEqual(schema, object(t, row.schema)) {
				t.Error("the walk changed the schema")
			}
			if row.err != "" {
				if err == nil || !strings.Contains(err.Error(), row.err) || got != nil {
					t.Errorf("Walk = %s, %v, want an error that holds %q", got, err, row.err)
				}
				return
			}
			want := row.want
			if want == "" {
				want = row.args
			}
			if err != nil || want != "*" && string(got) != want {
				t.Errorf("Walk =\n%s, %v\nwant\n%s", got, err, want)
			}
		})
	}
	t.Run("an error of the visit comes back as it is", func(t *testing.T) {
		no := errors.New("no")
		got, err := Walk(object(t, marked), json.RawMessage(`{"raw":"r"}`), func(string, Mark, any) (any, error) { return nil, no })
		if got != nil || err != no {
			t.Errorf("Walk = %s, %v", got, err)
		}
	})
	t.Run("a value that is no JSON", func(t *testing.T) {
		got, err := Walk(object(t, marked), json.RawMessage(`{"raw":"r"}`), func(string, Mark, any) (any, error) { return func() {}, nil })
		if got != nil || err == nil {
			t.Errorf("Walk = %s, %v", got, err)
		}
	})
}

// fields answers format n times, with 0 to n-1.
func fields(format string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, format, i)
	}
	return b.String()
}

// TestStrip pins that the schema for the harness holds no mark and is the
// document's own in everything else.
func TestStrip(t *testing.T) {
	const kept = `{"properties":{"x-straza-file":{"type":"string"},"a":{"default":{"x-straza-file":1},"additionalProperties":{"type":"string"}}}}`
	rows := []struct{ name, schema, want string }{
		{"every mark", marked, strings.NewReplacer(
			`,"x-straza-file":{"types":["*/*"],"maxBytes":3}`, ``,
			`,"x-straza-file":{"types":["image/*"],"maxBytes":1}`, ``,
			`,"x-straza-file":{"types":["*/*"],"maxBytes":2,"as":"dataUrl"}`, ``).Replace(marked)},
		{"a mark on the schema itself", `{"type":"string","x-straza-file":{}}`, `{"type":"string"}`},
		{"a schema without a mark", kept, kept},
		{"properties that are no mapping", `{"properties":1,"items":[{"x-straza-file":1}]}`, `{"properties":1,"items":[{"x-straza-file":1}]}`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			schema := object(t, row.schema)
			got := Strip(schema)
			if !reflect.DeepEqual(got, object(t, row.want)) {
				t.Errorf("Strip =\n%s\nwant\n%s", mustJSON(t, got), row.want)
			}
			if !reflect.DeepEqual(schema, object(t, row.schema)) {
				t.Error("Strip changed the schema it was given")
			}
			if placeOf(got) != nil {
				t.Error("a walk of the stripped schema still finds a file")
			}
		})
	}
	if Strip(nil) != nil {
		t.Error("Strip(nil) is not nil")
	}
}
