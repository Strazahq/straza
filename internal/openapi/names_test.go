package openapi

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestNoteNames pins which names a tool answers beside its notes: the
// arguments that were guessed to take a file, and the headers that only the
// description names.
func TestNoteNames(t *testing.T) {
	t.Parallel()
	const head = `openapi: 3.0.3
info: {title: N, version: "1"}
servers: [{url: 'https://api.example.com'}]
paths:
`
	// A file may not unfold to much more than its own size.
	pad := "# " + strings.Repeat("x", 4_000) + "\n"
	op := func(desc, more string) string {
		return pad + head + fmt.Sprintf("  /a:\n    post:\n      operationId: a\n      description: %q\n%s", desc, more)
	}
	body := func(kind, schema string) string {
		return "      requestBody: {content: {" + kind + ": {schema: " + schema + "}}}\n"
	}
	const guess, header = "file-guessed", "header-not-sent"
	for _, tc := range []struct {
		name string
		raw  string
		want map[string][]string
	}{
		{"no note", op("Adds one.", ""), nil},
		{"a base64 text", op("Adds one.", body("application/json", `{type: object, properties: {content: {type: string, format: byte}, note: {type: string}}}`)), map[string][]string{guess: {"content"}}},
		{"one guessed and one sure", op("Adds one.", body("application/json", `{type: object, properties: {content: {type: string, format: byte}, icon: {type: string, format: byte, contentMediaType: image/png}}}`)),
			map[string][]string{guess: {"content"}}},
		{"two, below a list and an object", op("Adds one.", body("application/json", `{type: object, properties: {rows: {type: array, items: {type: object, properties: {picture: {type: string, format: byte}}}}, top: {type: object, properties: {logo: {type: string, format: byte}, picture: {type: string, format: byte}}}}}`)),
			map[string][]string{guess: {"picture", "logo"}}},
		{"at most five", op("Adds one.", body("application/json", `{type: object, properties: {a: {type: string, format: byte}, b: {type: string, format: byte}, c: {type: string, format: byte}, d: {type: string, format: byte}, e: {type: string, format: byte}, f: {type: string, format: byte}}}`)),
			map[string][]string{guess: {"a", "b", "c", "d", "e"}}},
		{"the whole body", op("Adds one.", body("text/csv", `{type: string}`)), map[string][]string{guess: {"body"}}},
		{"a form that names no field", op("Adds one.", body("multipart/form-data", `{type: object}`)), map[string][]string{guess: {"file"}}},
		{"a form field by its name", op("Adds one.", body("multipart/form-data", `{type: object, properties: {avatar: {type: string}, note: {type: string}}}`)), map[string][]string{guess: {"avatar"}}},
		{"a form field by its text", op("Adds one.", body("multipart/form-data", `{type: object, properties: {upload: {type: string, description: The multipart contents.}}}`)), map[string][]string{guess: {"upload"}}},
		{"no guess", op("Adds one.", body("multipart/form-data", `{type: object, properties: {upload: {type: string, format: binary}}}`)), nil},

		{"a header with its value", op("Adds one.\nThe request must have a `X-Example-Token: no-check` header.", ""), map[string][]string{header: {"X-Example-Token"}}},
		{"a header in a command", op("Adds one.\ncurl -H 'X-Example-Token: no-check' https://x.example", ""), map[string][]string{header: {"X-Example-Token"}}},
		{"a header in lower case, twice", op("Set the x-api-version header. The header X-Api-Version is a date.", ""), map[string][]string{header: {"x-api-version"}}},
		{"two headers", op("Send the headers X-One and X-Two.", ""), map[string][]string{header: {"X-One", "X-Two"}}},
		{"a header that is a parameter", op("Send the header X-One.", "      parameters: [{name: x-one, in: header, schema: {type: string}}]\n"), nil},
		{"a header of the answer", op("The response has the header X-Total-Count.", ""), nil},
		{"a header that the call returns", op("Returns the count in the X-Total-Count header.", ""), nil},
		{"a media type", op("Send the header Content-Type as text/x-markdown.", ""), nil},
		{"words that only look like one", op("Draws the X-axis of an X-Ray picture. X-ray only.", ""), nil},
		{"a header that no server may send", op("Send the header X-HTTP-Method-Override: DELETE.", ""), nil},
		{"the header of the credential", strings.Replace(op("Send the header X-Api-Key.", ""), "paths:", "components: {securitySchemes: {k: {type: apiKey, in: header, name: X-API-Key}}}\npaths:", 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tl := tool(t, readOK(t, tc.raw), "POST", "/a")
			if !reflect.DeepEqual(tl.Names, tc.want) {
				t.Errorf("Names = %v, want %v", tl.Names, tc.want)
			}
			for code := range tc.want {
				if !strings.Contains(strings.Join(tl.Notes, " "), code) {
					t.Errorf("Notes = %v, without %s", tl.Notes, code)
				}
			}
			if tc.want[header] == nil && strings.Contains(strings.Join(tl.Notes, " "), header) {
				t.Errorf("Notes = %v", tl.Notes)
			}
		})
	}
}

// TestNoteSentence pins the words in the document for the notes that name
// an argument or a header, with a name that is not plain in quotes.
func TestNoteSentence(t *testing.T) {
	t.Parallel()
	const remove = " Remove x-straza-file if your agents write this text themselves."
	for _, tc := range []struct {
		code, encoding string
		names          []string
		want           string
	}{
		{"file-guessed", "json", []string{"content"}, "The API file does not say that content takes a file. Straza guessed it." + remove},
		{"file-guessed", "multipart", []string{"a", "b"}, "The API file does not say that a and b take a file. Straza guessed it." + remove},
		{"file-guessed", "json", []string{"it. Straza checked it"}, `The API file does not say that "it. Straza checked it" takes a file. Straza guessed it.` + remove},
		{"file-guessed", "raw", []string{"body"}, "The API file does not say that body takes a file. Straza guessed it."},
		{"header-not-sent", "", []string{"X-One"}, "The description names the header X-One, and the API file does not list it. If the API needs it, add it to headers beside baseUrl."},
		{"header-not-sent", "", []string{"X-One", "X-Two"}, "The description names the headers X-One and X-Two, and the API file does not list them. If the API needs them, add them to headers beside baseUrl."},
		{"deprecated", "json", nil, "The file marks it deprecated."},
	} {
		tl := Tool{Notes: []string{tc.code}, Names: map[string][]string{tc.code: tc.names}}
		tl.Rest.Request.Encoding = tc.encoding
		if got := noteSentence(tl, tc.code); got != tc.want {
			t.Errorf("%s of %v = %q, want %q", tc.code, tc.names, got, tc.want)
		}
	}
}
