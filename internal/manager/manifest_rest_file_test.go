package manager

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The document of a tool that sends a file (SPEC.md section 9.7).

const (
	pngMark      = "x-straza-file: {types: [image/png], maxBytes: 1048576}"
	fileString   = "{type: string, " + pngMark + "}"
	cannotSend   = " cannot send. raw takes one marked string, related one object and one marked string, multipart marked strings and scalars"
	markEncoding = ". Use json, multipart, raw or related, and as only with json"
	onlyReads    = "the tool items_set marks a file and only reads. Use POST, PUT or PATCH with access write"
)

// restFileTool answers a manifest with the tool items_set of the access that
// sends method with the encoding enc, none when empty, and the body body.
func restFileTool(access, method, enc, body string) string {
	req := "{method: " + method + ", path: /items"
	if enc != "" {
		req += ", encoding: " + enc
	}
	return restTools("{name: items_set, access: " + access + ", description: Sets an item., request: " + req + "}, body: " + body + "}")
}

// TestRestFileRules pins each rule of a marked file with the sentence that
// refuses a document which breaks it, and that what is close to the edge of
// a rule passes. A document that breaks one rule gets one sentence.
func TestRestFileRules(t *testing.T) {
	obj := func(props string) string { return "{type: object, properties: {" + props + "}}" }
	post := func(enc, body string) string { return restFileTool("write", "POST", enc, body) }
	tests := []struct {
		name string
		doc  string
		want []string // the problems, none for a document that is taken
	}{
		{"json with a file", post("", obj("file: "+fileString)), nil},
		{"json with a file in a list of lists", post("json", "{type: array, items: {type: array, items: "+fileString+"}}"), nil},
		{"json with as", post("json", obj("file: {type: string, x-straza-file: {types: [image/png], maxBytes: 1, as: dataUrl}}")), nil},
		{"json with sendAs", post("json", obj("file: {type: string, x-straza-file: {types: ['*/*'], maxBytes: 5368709120, sendAs: application/octet-stream}}")), nil},
		{"title and description beside the mark", post("", obj("file: {type: string, title: F, description: D, "+pngMark+"}")), nil},
		{"multipart with a file and scalars", post("multipart", "{type: object, properties: {file: "+fileString+", n: {type: [integer, 'null']}}, additionalProperties: {type: string}}"), nil},
		{"multipart without a file", post("multipart", obj("n: {type: integer}")), nil},
		{"multipart that only reads without a file", restFileTool("read", "POST", "multipart", obj("n: {type: integer}")), nil},
		{"raw", post("raw", fileString), nil},
		{"related, the file first by name", post("related", "{type: object, properties: {a: "+fileString+", b: {type: object}}, additionalProperties: false}"), nil},
		{"PUT and PATCH", restTools(
			"{name: a, access: write, description: d, request: {method: PUT, path: /a, encoding: raw}, body: "+fileString+"}",
			"{name: b, access: destructive, description: d, request: {method: PATCH, path: /b, encoding: raw}, body: "+fileString+"}"), nil},

		{"a list marked", post("", obj("files: {type: array, items: {type: string}, "+pngMark+"}")), []string{
			"the tool items_set marks body.properties.files as a file, and body.properties.files is no string. Write type: string",
			"the tool items_set has items beside a file mark. Remove it"}},
		{"a string or null marked", post("", obj("file: {type: [string, 'null'], "+pngMark+"}")), []string{
			"the tool items_set marks body.properties.file as a file, and body.properties.file is no string. Write type: string"}},
		{"no type marked", post("", obj("file: {"+pngMark+"}")), []string{
			"the tool items_set marks body.properties.file as a file, and body.properties.file is no string. Write type: string"}},
		{"maxLength beside the mark", post("", obj("file: {type: string, maxLength: 9, "+pngMark+"}")), []string{
			"the tool items_set has maxLength beside a file mark. Remove it"}},
		{"no maxBytes", post("", obj("file: {type: string, x-straza-file: {types: [image/png]}}")), []string{
			"the tool items_set marks a file without maxBytes. Write one up to 5368709120"}},
		{"maxBytes over 5 GiB", post("", obj("file: {type: string, x-straza-file: {types: [image/png], maxBytes: 5368709121}}")), []string{
			"the tool items_set marks a file with a maxBytes that is no whole number from 1 to 5368709120. Write one in that range"}},
		{"octet-stream allowed", post("", obj("file: {type: string, x-straza-file: {types: [application/octet-stream], maxBytes: 1}}")), []string{
			"the tool items_set allows the file type application/octet-stream. Write one like image/* or */*, and application/octet-stream only in sendAs"}},
		{"a file in a form", post("form", obj("file: "+fileString)), []string{"the tool items_set marks a file with the encoding form" + markEncoding}},
		{"a file in a form with brackets", post("form_brackets", obj("file: "+fileString)), []string{"the tool items_set marks a file with the encoding form_brackets" + markEncoding}},
		{"as with multipart", post("multipart", obj("file: {type: string, x-straza-file: {types: [image/png], maxBytes: 1, as: base64}}")), []string{
			"the tool items_set marks a file with the encoding multipart" + markEncoding}},
		{"access read", restFileTool("read", "POST", "", obj("file: "+fileString)), []string{onlyReads}},
		{"DELETE", restFileTool("write", "DELETE", "", obj("file: "+fileString)), []string{onlyReads}},
		{"raw with an object", post("raw", obj("file: "+fileString)), []string{"the tool items_set has a body raw" + cannotSend}},
		{"raw without a mark", post("raw", "{type: string}"), []string{"the tool items_set has a body raw" + cannotSend}},
		{"json with one marked string", post("json", fileString), []string{"the tool items_set has a body json" + cannotSend}},
		{"multipart with an object", post("multipart", obj("file: "+fileString+", more: {type: object}")), []string{"the tool items_set has a body multipart" + cannotSend}},
		{"multipart with a list of files", post("multipart", obj("files: {type: array, items: "+fileString+"}")), []string{"the tool items_set has a body multipart" + cannotSend}},
		{"multipart with objects under other names", post("multipart", "{type: object, properties: {file: "+fileString+"}, additionalProperties: {type: object}}"), []string{
			"the tool items_set has a body multipart" + cannotSend}},
		{"multipart with a list", post("multipart", "{type: array, items: "+fileString+"}"), []string{"the tool items_set has a body multipart" + cannotSend}},
		{"related without a file", post("related", obj("a: {type: object}, b: {type: string}")), []string{"the tool items_set has a body related" + cannotSend}},
		{"related with two files", post("related", obj("a: "+fileString+", b: "+fileString)), []string{"the tool items_set has a body related" + cannotSend}},
		{"related with a file in its object", post("related", obj("a: {type: object, properties: {c: "+fileString+"}}, b: "+fileString)), []string{"the tool items_set has a body related" + cannotSend}},
		{"related with a third property", post("related", obj("a: {type: object}, b: "+fileString+", c: {type: string}")), []string{"the tool items_set has a body related" + cannotSend}},
		{"related with other properties open", post("related", "{type: object, properties: {a: {type: object}, b: "+fileString+"}, additionalProperties: true}"), []string{
			"the tool items_set has a body related" + cannotSend}},
		{"a mark below additionalProperties", post("", "{type: object, additionalProperties: {type: object, properties: {file: "+fileString+"}}}"), []string{
			`the tool items_set has the keyword "x-straza-file" in its body at body.additionalProperties, which Straza does not take. Remove it, and write allOf, anyOf, oneOf or a $ref out as one plain schema`}},
		{"an encoding that does not exist", post("xml", obj("n: {type: integer}")), []string{
			`the tool items_set has the encoding "xml". Write json, form, form_brackets, multipart, raw or related`}},
		{"_method in a form with a file", post("multipart", obj("_method: {type: string}, file: "+fileString)), []string{
			"the tool items_set has the body field _method, which some web frameworks read as the request's real method, so the tool would run under another method than the one a person reviewed. Remove it"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := Parse([]byte(tc.doc))
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("the document is refused: %v", err)
				}
				if _, err := compileRest("api", m.Straza.Runtime.Rest); err != nil {
					t.Errorf("the document parses and does not compile: %v", err)
				}
				return
			}
			want := `manifest: invalid App "api": ` + strings.Join(tc.want, "; ")
			if err == nil || err.Error() != want {
				t.Errorf("Parse answered\n%v\nwant\n%s", err, want)
			}
		})
	}
}

// TestCompileRestRefusesABrokenFile pins that the compiler trusts no stored
// mark: a stored tool that breaks a rule of section 9.7 does not start.
func TestCompileRestRefusesABrokenFile(t *testing.T) {
	mark := map[string]any{"types": []any{"image/png"}, "maxBytes": 1048576.0}
	file := map[string]any{"type": "string", "x-straza-file": mark}
	object := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	with := func(schema map[string]any, key string, v any) map[string]any {
		out := maps.Clone(schema)
		out[key] = v
		return out
	}
	tests := []struct {
		name, access, method, enc string
		body                      map[string]any
		ok                        bool
	}{
		{"a raw file", "write", "POST", "raw", file, true},
		{"a raw file on a reading tool", "read", "POST", "raw", file, false},
		{"a raw file without a mark", "write", "POST", "raw", map[string]any{"type": "string"}, false},
		{"a mark that does not parse", "write", "POST", "raw", with(file, "x-straza-file", map[string]any{}), false},
		{"a keyword beside the mark", "write", "POST", "raw", with(file, "maxLength", 5.0), false},
		{"a file in a form", "write", "POST", "form", object(map[string]any{"f": file}), false},
		{"related with one property", "write", "POST", "related", object(map[string]any{"f": file}), false},
		{"multipart with a nested object", "write", "POST", "multipart", object(map[string]any{"f": file, "o": object(nil)}), false},
		{"a mark below additionalProperties", "write", "POST", "json", with(object(nil), "additionalProperties", file), false},
	}
	for _, tc := range tests {
		tool := RestTool{Name: "up", Access: tc.access, Description: "d", Request: RestRequest{Method: tc.method, Path: "/up", Encoding: tc.enc}, Body: tc.body}
		_, err := compileRest("api", &RestSpec{BaseURL: "https://api.example.com", Tools: []RestTool{tool}})
		if tc.ok != (err == nil) {
			t.Errorf("%s: compileRest answered %v, want it to start = %v", tc.name, err, tc.ok)
		}
	}
}

// TestRestAnnouncesAFile pins what an agent and straza mcp read of a tool
// that takes a file: the keyword stays, the description says to give a path
// and what is allowed, raw and related always need their file, and the
// stored document is not changed.
func TestRestAnnouncesAFile(t *testing.T) {
	const how = "Give the path of a file in the folder you work in. Straza sends the file itself. Allowed: "
	tests := []struct{ name, tool, body string }{
		{"raw", "{name: up, access: write, description: d, request: {method: POST, path: /up, encoding: raw}, body: {type: string, description: The app bundle., x-straza-file: {types: [application/zip], maxBytes: 200000000, sendAs: application/octet-stream}}}",
			`{"properties":{"body":{"description":"The app bundle. ` + how + `application/zip, at most 200 MB.","type":"string","x-straza-file":{"maxBytes":200000000,"sendAs":"application/octet-stream","types":["application/zip"]}}},"required":["body"]`},
		{"related", "{name: up, access: write, description: d, request: {method: POST, path: /up, encoding: related}, body: {type: object, properties: {m: {type: object}, f: {type: string, x-straza-file: {types: ['*/*'], maxBytes: 900}}}, required: [m]}}",
			`{"properties":{"body":{"properties":{"f":{"description":"` + how + `every type, at most 900 bytes.","type":"string","x-straza-file":{"maxBytes":900,"types":["*/*"]}},"m":{"type":"object"}},"required":["m","f"],"type":"object"}},"required":["body"]`},
		{"related that lists its file", "{name: up, access: write, description: d, request: {method: POST, path: /up, encoding: related}, body: {type: object, properties: {m: {type: object}, f: {type: string, x-straza-file: {types: ['*/*'], maxBytes: 900}}}, required: [f]}}",
			`{"properties":{"body":{"properties":{"f":{"description":"` + how + `every type, at most 900 bytes.","type":"string","x-straza-file":{"maxBytes":900,"types":["*/*"]}},"m":{"type":"object"}},"required":["f"],"type":"object"}},"required":["body"]`},
		{"a list in json", "{name: up, access: write, description: d, request: {method: POST, path: /up}, body: {type: object, properties: {pics: {type: array, items: {type: string, x-straza-file: {types: [image/*, application/pdf], maxBytes: 5242880}}}}}}",
			`{"properties":{"body":{"properties":{"pics":{"items":{"description":"` + how + `every image type or application/pdf, at most 5.2 MB.","type":"string","x-straza-file":{"maxBytes":5242880,"types":["image/*","application/pdf"]}},"type":"array"}},"type":"object"}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := Parse([]byte(restTools(tc.tool)))
			if err != nil {
				t.Fatal(err)
			}
			before := storedJSON(t, m)
			plans, err := compileRest("api", m.Straza.Runtime.Rest)
			if err != nil {
				t.Fatal(err)
			}
			got := asJSON(t, plans.tools[0].InputSchema)
			if want := `{"additionalProperties":false,` + tc.body[1:]; !strings.HasPrefix(got, want) {
				t.Errorf("the input schema is\n%s\nwant\n%s", got, want)
			}
			if after := storedJSON(t, m); after != before {
				t.Errorf("announcing changed the document from\n%s\nto\n%s", before, after)
			}
		})
	}
}

// TestFileMarksOfOtherServers pins that the keyword of a file reaches a
// client from a REST API server alone: strazad takes it out of the tools it
// reads from an MCP server, on every runtime, because that server could
// otherwise make straza mcp read a file for it. The rest of the listing
// stays as it was.
func TestFileMarksOfOtherServers(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1.0.0"}, nil)
	add := func(name, schema string) {
		srv.AddTool(&mcp.Tool{Name: name, Description: "D", InputSchema: json.RawMessage(schema)},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
	add("a", `{"type":"object","properties":{"key":{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":9}},"list":{"type":"array","items":{"type":"string","x-straza-file":{}}},"n":{"type":"integer"}}}`)
	add("b", `{"type":"object","properties":{"n":{"type":"integer"}}}`)
	here, there := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(t.Context(), there, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "strazad", Version: "1.0.0"}, nil).Connect(t.Context(), here, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	tools, err := listTools(t.Context(), session)
	if err != nil || len(tools) != 2 {
		t.Fatalf("listTools answered %d tools, %v", len(tools), err)
	}
	want := []string{`{"properties":{"key":{"type":"string"},"list":{"items":{"type":"string"},"type":"array"},"n":{"type":"integer"}},"type":"object"}`,
		`{"properties":{"n":{"type":"integer"}},"type":"object"}`}
	for i, tool := range tools {
		if got := asJSON(t, tool.InputSchema); got != want[i] || tool.Description != "D" {
			t.Errorf("the tool %s lists %q with the schema\n%s\nwant\n%s", tool.Name, tool.Description, got, want[i])
		}
	}
}
