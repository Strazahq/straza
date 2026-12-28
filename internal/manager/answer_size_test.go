package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestPrintedLen pins printedLen against json.Marshal, which escapes HTML:
// every escape a string can take, invalid UTF-8 and runes of each width.
func TestPrintedLen(t *testing.T) {
	t.Parallel()
	rows := []struct{ name, s string }{
		{"the empty string", ""},
		{"ASCII", "hello, world 0123456789 ~!@#$%^*()_+{}|:?/.,;'[]=-`"},
		{"quotes", `say "this" and "that"`},
		{"backslashes", `C:\path\to\file\`},
		{"newline, carriage return and tab", "a\nb\rc\td"},
		{"backspace and form feed", "a\bb\fc"},
		{"the byte 0x01", "a\x01b"},
		{"every control byte", "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f"},
		{"the characters < > &", "<a href=x>&amp;</a>"},
		{"the invalid byte 0xff", "a\xffb\xff"},
		{"a cut multi-byte rune", "abc\xe2\x80"},
		{"U+2028 and U+2029", "a\u2028b\u2029c"},
		{"multi-byte runes", "žluťoučký kůň 日本語 🙂"},
		{"the replacement rune itself", "\ufffd"},
		{"only <", strings.Repeat("<", 1000)},
	}
	for _, row := range rows {
		want, err := json.Marshal(row.s)
		if err != nil {
			t.Fatal(err)
		}
		if got := printedLen(row.s); got != int64(len(want)) {
			t.Errorf("%s: printedLen = %d, want %d, the length of %s", row.name, got, len(want), want)
		}
	}
}

// otherContent is a content type answerSize does not know: it carries one
// of the SDK's types and marshals as that one does.
type otherContent struct{ mcp.Content }

// TestAnswerSize pins the bounds of answerSize against json.Marshal for
// each content type of the SDK, for _meta and structured content of nested
// lists and maps and of many empty lists, for a rest server's result, and
// for a content type it does not know. The printed length is never under
// the length json.Marshal prints and at most one tenth plus 256 bytes over
// it, and the answer's bytes are the bytes of its strings and binary data.
func TestAnswerSize(t *testing.T) {
	t.Parallel()
	size := int64(1234)
	ann := &mcp.Annotations{Audience: []mcp.Role{"user", "assistant"}, LastModified: "2026-01-12T15:00:58Z", Priority: 0.75}
	meta := mcp.Meta{"ai.straza/x": "<tag>", "n": 42, "f": 1e-9, "big": 1e21, "list": []any{1.5, "a", nil, true, false}, "obj": map[string]any{}}
	zeroPriority := &mcp.Annotations{}
	zeroPriority.SetPriority(0)
	empties := make([]any, 10000)
	for i := range empties {
		empties[i] = []any{}
	}
	nested := map[string]any{"a": []any{[]any{[]any{}}, map[string]any{"b": map[string]any{"c": []any{}}}, -3.0, 0.1, "x\u2028y"}, "z": nil}
	rows := []struct {
		name string
		res  *mcp.CallToolResult
		data int64 // the answer's bytes, or -1 when the row does not pin them
	}{
		{"no content", &mcp.CallToolResult{}, 0},
		{"empty content", &mcp.CallToolResult{Content: []mcp.Content{}}, 0},
		{"one empty text", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{}}}, 0},
		{"one text", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello"}}}, 5},
		{"text that escapes", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "<\x01\"\\\n\u2028\xff"}}}, 9},
		{"text with _meta and annotations", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "t", Meta: meta, Annotations: ann}}}, -1},
		{"text with empty annotations", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "t", Annotations: &mcp.Annotations{}}}}, 1},
		{"text with a priority of 0", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "t", Annotations: zeroPriority}}}, 1},
		{"an image", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: []byte("\x00\x01\x02\x03\x04"), MIMEType: "image/png"}}}, 14},
		{"an image with no data", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{}}}, 0},
		{"an audio", &mcp.CallToolResult{Content: []mcp.Content{&mcp.AudioContent{Data: []byte("abcdefg"), MIMEType: "audio/wav", Meta: meta}}}, -1},
		{"a full resource link", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ResourceLink{URI: "file:///a<b>", Name: "n", Title: "t", Description: "d&e", MIMEType: "text/plain", Size: &size,
			Meta: meta, Annotations: ann, Icons: []mcp.Icon{{Source: "data:x", MIMEType: "image/png", Sizes: []string{"48x48", "any"}, Theme: mcp.IconThemeDark}, {Source: "s"}}}}}, -1},
		{"an empty resource link", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ResourceLink{}}}, 0},
		{"an embedded text resource", &mcp.CallToolResult{Content: []mcp.Content{&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "u", MIMEType: "text/plain", Text: "body", Meta: meta}, Annotations: ann}}}, -1},
		{"an embedded blob resource", &mcp.CallToolResult{Content: []mcp.Content{&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "u", Blob: []byte("0123456789")}}}}, 11},
		{"an embedded resource with no text", &mcp.CallToolResult{Content: []mcp.Content{&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "u"}}}}, 1},
		{"an embedded resource with an empty blob", &mcp.CallToolResult{Content: []mcp.Content{&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "u", Blob: []byte{}}}}}, 1},
		{"an embedded resource with a text beside its blob", decodedResult(t, `{"content":[{"type":"resource","resource":{"uri":"u","blob":"","text":"held"}}]}`), 5},
		{"an embedded resource with none", &mcp.CallToolResult{Content: []mcp.Content{&mcp.EmbeddedResource{}}}, 0},
		{"a tool use", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ToolUseContent{ID: "1", Name: "n", Input: nested, Meta: meta}}}, -1}, //nolint:staticcheck // SA1019: a server on mcphold.Revision may send it
		{"a tool use with no input", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ToolUseContent{}}}, 0},                                 //nolint:staticcheck // SA1019: a server on mcphold.Revision may send it
		{"a tool result", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ToolResultContent{ToolUseID: "1", IsError: true, StructuredContent: nested, Meta: meta, //nolint:staticcheck // SA1019: a server on mcphold.Revision may send it
			Content: []mcp.Content{&mcp.TextContent{}, &mcp.TextContent{Text: "<x>", Meta: meta, Annotations: ann}, &mcp.ImageContent{}, &mcp.AudioContent{Data: []byte("d"), MIMEType: "m"},
				&mcp.ResourceLink{URI: "u", Size: &size}, &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "u", Blob: []byte("b")}}}}}}, -1},
		{"a tool result with no content", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ToolResultContent{}}}, 0},                              //nolint:staticcheck // SA1019: a server on mcphold.Revision may send it
		{"many empty texts in a tool result", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ToolResultContent{Content: emptyTexts(5000)}}}, 0}, //nolint:staticcheck // SA1019: a server on mcphold.Revision may send it
		{"a content type it does not know", &mcp.CallToolResult{Content: []mcp.Content{otherContent{&mcp.TextContent{Text: "<hidden>"}}}}, -1},
		{"a nil content item", &mcp.CallToolResult{Content: []mcp.Content{nil, &mcp.TextContent{Text: "a"}}}, 1},
		{"_meta, structured content and an error", &mcp.CallToolResult{Meta: meta, StructuredContent: nested, IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "a"}}}, -1},
		{"structured content of many empty lists", &mcp.CallToolResult{StructuredContent: map[string]any{"l": empties}}, 1},
		{"structured content of an empty map", &mcp.CallToolResult{StructuredContent: map[string]any{}}, 0},
		{"structured content of a nil map", &mcp.CallToolResult{StructuredContent: map[string]any(nil)}, 0},
		{"structured content of a Go struct", &mcp.CallToolResult{StructuredContent: struct {
			A string `json:"a"`
			B []int  `json:"b"`
		}{"<", []int{1, 2}}}, -1},
		{"numbers of each Go type", &mcp.CallToolResult{StructuredContent: map[string]any{"i": -7, "i8": int8(-8), "i16": int16(16), "i32": int32(-32), "i64": int64(-1 << 63),
			"u": uint(7), "u8": uint8(8), "u16": uint16(16), "u32": uint32(32), "u64": uint64(1<<64 - 1), "f32": float32(3.4e38), "f32s": float32(1e-7), "n": json.Number("12.5e3"), "e": json.Number("")}}, -1},
		{"many small numbers", &mcp.CallToolResult{StructuredContent: map[string]any{"l": zeros(10000)}}, 1},
		{"numbers as the SDK decodes them", decodedResult(t, `{"content":[],"structuredContent":{"a":9007199254740993,"b":[1.0,1e3,-0.5]}}`), 2},
		{"structured content of null", decodedResult(t, `{"content":[],"structuredContent":null}`), -1},
		{"an answer that asks for input", decodedResult(t, `{"resultType":"input_required","requestState":"st<","inputRequests":{"a":{"method":"elicitation/create","params":{"message":"sure?"}}}}`), -1},
		{"an answer that asks for nothing yet", decodedResult(t, `{"resultType":"input_required"}`), 14},
		{"a result type of the server's own", decodedResult(t, `{"resultType":"`+strings.Repeat("x", 3000)+`","content":[{"type":"text","text":"ok"}]}`), 3002},
		{"a rest server's result", restResult(200, false, "Response headers:\nLink: <https://x>; rel=next", `{"items":[{"id":1,"name":"<a>"}]}`), -1},
		{"a rest server's error result", restResult(503, true, "", "The API answered HTTP 503 Service Unavailable.", "down"), -1},
	}
	for _, row := range rows {
		wire, err := json.Marshal(row.res)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		data, printed, _ := answerSize(row.res)
		m := int64(len(wire))
		if printed < m || printed > m+m/10+256 {
			t.Errorf("%s: printed length %d, want from %d to %d, json.Marshal prints\n%s", row.name, printed, m, m+m/10+256, wire)
		}
		if row.data >= 0 && data != row.data {
			t.Errorf("%s: the answer's bytes = %d, want %d", row.name, data, row.data)
		}
		if data > printed {
			t.Errorf("%s: the answer's bytes %d are over its printed length %d", row.name, data, printed)
		}
	}
}

// decodedResult is the result of a call as the SDK decodes sent.
func decodedResult(t *testing.T, sent string) *mcp.CallToolResult {
	t.Helper()
	res := new(mcp.CallToolResult)
	if err := json.Unmarshal([]byte(sent), res); err != nil {
		t.Fatal(err)
	}
	return res
}

// emptyTexts answers n empty text items.
func emptyTexts(n int) []mcp.Content {
	out := make([]mcp.Content, n)
	for i := range out {
		out[i] = &mcp.TextContent{}
	}
	return out
}

// zeros answers a list of n zeros, as JSON decodes them.
func zeros(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = 0.0
	}
	return out
}

// TestAnswerSizeAllocates pins that answerSize allocates nothing in
// proportion to the answer: a 1 MiB text, a 1 MiB text of only <, and
// structured content of many empty lists and many numbers each cost a
// small constant number of allocations.
func TestAnswerSizeAllocates(t *testing.T) {
	empties := make([]any, 100000)
	for i := range empties {
		empties[i] = []any{}
	}
	rows := []struct {
		name string
		res  *mcp.CallToolResult
	}{
		{"1 MiB of text", restResult(200, false, "", strings.Repeat("a", 1<<20))},
		{"1 MiB of <", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("<", 1<<20)}}}},
		{"many empty lists", &mcp.CallToolResult{StructuredContent: map[string]any{"l": empties}}},
		{"many numbers", &mcp.CallToolResult{StructuredContent: map[string]any{"l": zeros(100000), "f": 1.25e-30}}},
		{"an image of 1 MiB", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: make([]byte, 1<<20), MIMEType: "image/png"}}}},
	}
	for _, row := range rows {
		if n := testing.AllocsPerRun(5, func() { answerSize(row.res) }); n > 2 {
			t.Errorf("%s: answerSize allocates %v times, want at most 2", row.name, n)
		}
	}
}
