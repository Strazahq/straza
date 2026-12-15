package manager

import (
	"math"
	"strings"
	"testing"
)

// TestCheckRestTool pins that CheckRestTool finds in one tool the first
// problem Parse finds in a document that holds only that tool, under the
// same server name, and nothing when Parse takes the document.
func TestCheckRestTool(t *testing.T) {
	t.Parallel()
	get := RestTool{Name: "items_get", Access: "read", Description: "Gets an item.",
		Request: RestRequest{Method: "GET", Path: "/items/{id}"},
		Params:  map[string]RestParam{"id": {In: "path", Type: "string", Required: true}}}
	with := func(edit func(t *RestTool)) RestTool {
		c := get
		edit(&c)
		return c
	}
	rows := []struct {
		name   string
		server string
		tool   RestTool
		want   string
	}{
		{"a tool every rule takes", "api", get, ""},
		{"a body on GET", "api", with(func(t *RestTool) { t.Body = map[string]any{"type": "object"} }),
			"the tool items_get has a body on GET, and only POST, PUT, PATCH and DELETE carry one. Remove the body, or move its fields to query parameters"},
		{"a served name over 64 characters", strings.Repeat("a", 55), get,
			"the tool items_get is served as " + strings.Repeat("a", 55) + "__items_get, which is 66 characters long, and clients cut a name over 64 characters. Shorten the tool name or metadata.name, so the two hold at most 62 characters together"},
		{"two problems answer the first", "api", with(func(t *RestTool) { t.Description = ""; t.Access = "maybe" }),
			"the tool items_get has no description, and an agent and a reviewer read it to know what the tool does. Write one, such as the API's own summary of the operation"},
		{"a place without a parameter", "api", with(func(t *RestTool) { t.Params = nil }),
			"the tool items_get has the place {id} in request.path, and no path parameter of that key fills it. Add the parameter under params with in: path, or remove the place"},
		{"a value that cannot be stored", "api", with(func(t *RestTool) {
			t.Request.Method, t.Access = "POST", "write"
			t.Body = map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number", "default": math.Inf(1)}}}
		}), "the number +Inf cannot be stored. Write a finite number, then install again"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := CheckRestTool(row.server, row.tool); got != row.want {
				t.Fatalf("CheckRestTool = %q, want %q", got, row.want)
			}
			doc, err := Manifest{APIVersion: APIVersion, Kind: "App", Metadata: Metadata{Name: row.server},
				Server: map[string]any{"name": "example/api", "version": "1.0.0"},
				Straza: Extensions{Runtime: RuntimeSpec{Kind: RuntimeRest, Rest: &RestSpec{BaseURL: "https://api.example.com", Tools: []RestTool{row.tool}}}}}.YAML()
			if err != nil {
				t.Fatal(err)
			}
			_, err = Parse(doc)
			switch {
			case row.want == "" && err != nil:
				t.Errorf("Parse refused what CheckRestTool took: %v", err)
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Errorf("Parse = %v, which lacks %q", err, row.want)
			}
		})
	}
}
