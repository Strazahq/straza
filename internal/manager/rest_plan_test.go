package manager

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// restExample parses the spec example file and compiles its tools.
func restExample(t *testing.T, file string) (*restPlans, *RestSpec) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(specExamples, file))
	if err != nil {
		t.Fatal(err)
	}
	m, err := Parse(raw)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	plans, err := compileRest(m.Metadata.Name, m.Straza.Runtime.Rest)
	if err != nil {
		t.Fatalf("%s does not compile: %v", file, err)
	}
	return plans, m.Straza.Runtime.Rest
}

// restCompiled parses the manifest doc and compiles its tools.
func restCompiled(t *testing.T, doc string) *restPlans {
	t.Helper()
	m, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("the test document does not parse: %v", err)
	}
	plans, err := compileRest(m.Metadata.Name, m.Straza.Runtime.Rest)
	if err != nil {
		t.Fatalf("the test document does not compile: %v", err)
	}
	return plans
}

// asJSON answers v as JSON with sorted keys.
func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestCompileRestAnnounces pins what each tool announces: the name and
// description, the input schema built from the parameters without fixed and
// from the body, the required list, the hints of the access, the order of the
// tools and the answer limit.
func TestCompileRestAnnounces(t *testing.T) {
	doc := restTools(
		`{name: items_set, access: write, description: Sets an item., request: {method: POST, path: '/items/{id}'}, maxResponseBytes: 2048, `+
			`params: {id: {in: path, type: integer, required: true, description: The item.}, tags: {in: query, type: string, list: comma, enum: [a, b], description: Tags.}, `+
			`mode: {in: query, type: string, fixed: fast}, trace: {in: header, name: X-Trace, type: boolean}, level: {in: query, type: number, enum: [1, 2.5], required: true}}, `+
			`body: {type: object, properties: {name: {type: string}}, required: [name]}}`,
		`{name: items_drop, access: destructive, description: Drops an item., request: {method: DELETE, path: /items}, body: {type: object, properties: {name: {type: string}}}}`,
		`{name: items_all, access: read, description: Lists the items., request: {method: GET, path: /items}}`,
	)
	plans := restCompiled(t, doc)
	names := make([]string, 0, len(plans.tools))
	for _, tool := range plans.tools {
		names = append(names, tool.Name)
	}
	if want := []string{"items_all", "items_drop", "items_set"}; !slices.Equal(names, want) {
		t.Fatalf("the tools are announced as %v, want %v", names, want)
	}
	cases := []struct {
		tool, schema string
		read         bool
		destructive  *bool
		limit        int64
	}{
		{"items_all", `{"additionalProperties":false,"properties":{},"type":"object"}`, true, nil, restDefaultAnswerBytes},
		{"items_drop", `{"additionalProperties":false,"properties":{"body":{"properties":{"name":{"type":"string"}},"type":"object"}},"type":"object"}`,
			false, new(true), restDefaultAnswerBytes},
		{"items_set", `{"additionalProperties":false,"properties":{"body":{"properties":{"name":{"type":"string"}},"required":["name"],"type":"object"},` +
			`"id":{"description":"The item.","type":"integer"},"level":{"enum":[1,2.5],"type":"number"},` +
			`"tags":{"description":"Tags.","items":{"enum":["a","b"],"type":"string"},"type":"array"},"trace":{"type":"boolean"}},` +
			`"required":["body","id","level"],"type":"object"}`, false, new(false), 2048},
	}
	for i, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			tool, plan := plans.tools[i], plans.byName[c.tool]
			if plan == nil || tool.Name != c.tool {
				t.Fatalf("the tool %s is not compiled", c.tool)
			}
			if tool.Description != plan.tool.Description || tool.Description == "" {
				t.Errorf("the description is %q, want the document's %q", tool.Description, plan.tool.Description)
			}
			if got := asJSON(t, tool.InputSchema); got != c.schema {
				t.Errorf("the input schema is\n%s\nwant\n%s", got, c.schema)
			}
			if listed, ok := objectInput(tool); !ok || listed != tool {
				t.Errorf("the inventory does not list the input schema as it is")
			}
			a := tool.Annotations
			if a == nil || a.ReadOnlyHint != c.read || !reflect.DeepEqual(a.DestructiveHint, c.destructive) {
				t.Errorf("the annotations are %+v, want read-only %v and destructive %v", a, c.read, c.destructive)
			}
			if plan.limit != c.limit {
				t.Errorf("the limit is %d, want %d", plan.limit, c.limit)
			}
		})
	}
}

// TestRestHintsAgreeWithDocument pins on a real example that the read-only
// and destructive lists the server derives from a running rest server's
// tools (readOnlyTools and destructiveTools in internal/server) equal the
// lists it derives from the document (restFacts): a read tool is
// read-only, and a write or destructive tool is marked as not destructive
// or as destructive. Both derivations are written out here, because this
// package cannot import the server's.
func TestRestHintsAgreeWithDocument(t *testing.T) {
	for _, file := range []string{"valid-rest-github.yaml", "valid-rest-notion.yaml"} {
		plans, spec := restExample(t, file)
		var viewRead, docRead []string
		viewDestructive, docDestructive := map[string]bool{}, map[string]bool{}
		for _, tool := range plans.tools {
			if a := tool.Annotations; a != nil && a.ReadOnlyHint {
				viewRead = append(viewRead, tool.Name)
			}
			if a := tool.Annotations; a != nil && a.DestructiveHint != nil {
				viewDestructive[tool.Name] = *a.DestructiveHint
			}
		}
		for _, tool := range spec.Tools {
			switch tool.Access {
			case "read":
				docRead = append(docRead, tool.Name)
			case "write", "destructive":
				docDestructive[tool.Name] = tool.Access == "destructive"
			}
		}
		sort.Strings(viewRead)
		sort.Strings(docRead)
		if !slices.Equal(viewRead, docRead) || len(docRead) == 0 {
			t.Errorf("%s: the running tools are read-only %v, the document says %v", file, viewRead, docRead)
		}
		if !reflect.DeepEqual(viewDestructive, docDestructive) || len(docDestructive) == 0 {
			t.Errorf("%s: the running tools are destructive %v, the document says %v", file, viewDestructive, docDestructive)
		}
		if len(plans.tools) != len(spec.Tools) || len(plans.byName) != len(spec.Tools) {
			t.Errorf("%s: %d tools announced and %d compiled, the document has %d", file, len(plans.tools), len(plans.byName), len(spec.Tools))
		}
	}
}

// TestCompileRestRefuses pins that compileRest trusts no stored document:
// a tool it cannot compile fails the whole compile with a sentence that
// names the tool and its fault and says to publish the document again.
func TestCompileRestRefuses(t *testing.T) {
	const placeFault, otherFault = "has a place in its path with no parameter", "cannot be compiled"
	good := func() RestTool {
		return RestTool{Name: "items_get", Access: "read", Description: "Gets an item.",
			Request: RestRequest{Method: "GET", Path: "/items/{id}"},
			Params:  map[string]RestParam{"id": {In: "path", Type: "string", Required: true}}}
	}
	param := func(k string, p RestParam) func(*RestTool) {
		return func(t *RestTool) { t.Params[k] = p }
	}
	body := func(method, enc string, b map[string]any) func(*RestTool) {
		return func(t *RestTool) { t.Request.Method, t.Request.Encoding, t.Body = method, enc, b }
	}
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	deep := map[string]any{"type": "string"}
	for range 10 {
		deep = map[string]any{"type": "array", "items": deep}
	}
	cases := []struct {
		name   string
		change func(*RestTool)
		label  string
		fault  string
	}{
		{"a place with no parameter", func(t *RestTool) { t.Request.Path = "/items/{other}" }, "items_get", placeFault},
		{"a place a query parameter would fill", func(t *RestTool) {
			t.Request.Path = "/items/{q}"
			t.Params["q"] = RestParam{In: "query", Type: "string"}
		}, "items_get", placeFault},
		{"a place that does not close", func(t *RestTool) { t.Request.Path = "/items/{id" }, "items_get", otherFault},
		{"a path without a slash first", func(t *RestTool) { t.Request.Path = "items/{id}" }, "items_get", otherFault},
		{"a path with a space", func(t *RestTool) { t.Request.Path = "/my items/{id}" }, "items_get", otherFault},
		{"a path with a question mark", func(t *RestTool) { t.Request.Path = "/items?x/{id}" }, "items_get", otherFault},
		{"a path with ..", func(t *RestTool) { t.Request.Path = "/items/%2E%2e/{id}" }, "items_get", otherFault},
		{"a path with an empty segment", func(t *RestTool) { t.Request.Path = "/items//{id}" }, "items_get", otherFault},
		{"a path parameter with no place", param("other", RestParam{In: "path", Type: "string", Required: true}), "items_get", otherFault},
		{"a path parameter neither required nor fixed", param("id", RestParam{In: "path", Type: "string"}), "items_get", otherFault},
		{"slashes beside text", func(t *RestTool) {
			t.Request.Path = "/items/v{id}"
			t.Params["id"] = RestParam{In: "path", Type: "string", Slashes: true, Required: true}
		}, "items_get", otherFault},
		{"slashes on a number", param("id", RestParam{In: "path", Type: "integer", Slashes: true, Required: true}), "items_get", otherFault},
		{"an unknown method", func(t *RestTool) { t.Request.Method = "HEAD" }, "items_get", otherFault},
		{"an unknown access", func(t *RestTool) { t.Access = "admin" }, "items_get", otherFault},
		{"no name", func(t *RestTool) { t.Name = "" }, "number 1", otherFault},
		{"an unknown place", param("q", RestParam{In: "cookie", Type: "string"}), "items_get", otherFault},
		{"an unknown type", param("q", RestParam{In: "query", Type: "object"}), "items_get", otherFault},
		{"an unknown list", param("q", RestParam{In: "query", Type: "string", List: "pipe"}), "items_get", otherFault},
		{"a list in a header", param("q", RestParam{In: "header", Type: "string", List: "repeat"}), "items_get", otherFault},
		{"the key body", param("body", RestParam{In: "query", Type: "string"}), "items_get", otherFault},
		{"a query name a query cannot carry", param("q", RestParam{In: "query", Name: "a b", Type: "string"}), "items_get", otherFault},
		{"a header name that is no header name", param("q", RestParam{In: "header", Name: "X:Y", Type: "string"}), "items_get", otherFault},
		{"a query name _method", param("q", RestParam{In: "query", Name: "_method", Type: "string"}), "items_get", otherFault},
		{"a query key _method", param("_method", RestParam{In: "query", Type: "string"}), "items_get", otherFault},
		{"a header parameter that frames the request", param("q", RestParam{In: "header", Name: "content-type", Type: "string"}), "items_get", otherFault},
		{"a header parameter that carries a credential", param("authorization", RestParam{In: "header", Type: "string"}), "items_get", otherFault},
		{"a header parameter that overrides the method", param("q", RestParam{In: "header", Name: "X-HTTP-Method-Override", Type: "string"}), "items_get", otherFault},
		{"a fixed value of another type", param("q", RestParam{In: "query", Type: "integer", Fixed: "x"}), "items_get", otherFault},
		{"a fixed list that is no list", param("q", RestParam{In: "query", Type: "string", List: "repeat", Fixed: "x"}), "items_get", otherFault},
		{"an empty fixed path value", param("id", RestParam{In: "path", Type: "string", Fixed: ""}), "items_get", otherFault},
		{"a fixed path value of ..", param("id", RestParam{In: "path", Type: "string", Slashes: true, Fixed: "a/../b"}), "items_get", otherFault},
		{"a fixed header with a line break", param("q", RestParam{In: "header", Type: "string", Fixed: "a\r\nb"}), "items_get", otherFault},
		{"an empty enum", param("q", RestParam{In: "query", Type: "string", Enum: []any{}}), "items_get", otherFault},
		{"an enum of another type", param("q", RestParam{In: "query", Type: "boolean", Enum: []any{"yes"}}), "items_get", otherFault},
		{"a body on GET", body("GET", "json", obj(nil)), "items_get", otherFault},
		{"an unknown encoding", body("POST", "xml", obj(nil)), "items_get", otherFault},
		{"a body of type string", body("POST", "json", map[string]any{"type": "string"}), "items_get", otherFault},
		{"a form body of type array", body("POST", "form", map[string]any{"type": "array"}), "items_get", otherFault},
		{"a keyword the checker does not know", body("POST", "json", obj(map[string]any{"a": map[string]any{"type": "string", "pattern": "^a"}})), "items_get", otherFault},
		{"a keyword of another type", body("POST", "json", obj(map[string]any{"a": map[string]any{"maximum": "ten"}})), "items_get", otherFault},
		{"a type no schema has", body("POST", "json", obj(map[string]any{"a": map[string]any{"type": "date"}})), "items_get", otherFault},
		{"a body deeper than 10", body("POST", "json", obj(map[string]any{"a": deep})), "items_get", otherFault},
		{"a limit below 1,024", func(t *RestTool) { t.MaxResponseBytes = 10 }, "items_get", otherFault},
		{"read access on PUT", func(t *RestTool) { t.Request.Method = "PUT" }, "items_get", otherFault},
		{"read access on DELETE", func(t *RestTool) { t.Request.Method = "DELETE" }, "items_get", otherFault},
		{"a response header that is no token", func(t *RestTool) { t.ResponseHeaders = []string{"Link", "X Total"} }, "items_get", otherFault},
		{"an empty response header", func(t *RestTool) { t.ResponseHeaders = []string{""} }, "items_get", otherFault},
		{"a response header of 65 characters", func(t *RestTool) { t.ResponseHeaders = []string{strings.Repeat("x", 65)} }, "items_get", otherFault},
		{"the response header Set-Cookie", func(t *RestTool) { t.ResponseHeaders = []string{"Set-Cookie"} }, "items_get", otherFault},
		{"the response header SET-COOKIE2", func(t *RestTool) { t.ResponseHeaders = []string{"SET-COOKIE2"} }, "items_get", otherFault},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tool := good()
			c.change(&tool)
			_, err := compileRest("api", &RestSpec{BaseURL: "https://api.example.com", Tools: []RestTool{tool}})
			want := fmt.Sprintf("the document of api cannot be run, because the tool %s %s. Publish the server's document again", c.label, c.fault)
			if err == nil || err.Error() != want {
				t.Errorf("compileRest answers %v, want %s", err, want)
			}
		})
	}
	t.Run("a tool twice", func(t *testing.T) {
		_, err := compileRest("api", &RestSpec{BaseURL: "https://api.example.com", Tools: []RestTool{good(), good()}})
		want := "the document of api cannot be run, because the tool items_get " + otherFault + ". Publish the server's document again"
		if err == nil || err.Error() != want {
			t.Errorf("compileRest answers %v, want %s", err, want)
		}
	})
	for _, name := range []string{"Authorization", "host", "X-Http-Method"} {
		t.Run("a fixed header "+name, func(t *testing.T) {
			spec := &RestSpec{BaseURL: "https://api.example.com", Headers: []RestHeader{{Name: "Accept", Value: "a"}, {Name: name, Value: "x"}}, Tools: []RestTool{good()}}
			_, err := compileRest("api", spec)
			want := "the document of api cannot be run, because the fixed header " + name + " cannot be sent. Publish the server's document again"
			if err == nil || err.Error() != want {
				t.Errorf("compileRest answers %v, want %s", err, want)
			}
		})
	}
	for _, base := range []string{"", "https://API.example.com", "https://api.example.com/", "https://api.example.com:443", "http://api.example.com",
		"https://user@api.example.com", "https://api.example.com?x=1", "ftp://api.example.com", "https://api.exa%6dple.com"} {
		t.Run("the base "+base, func(t *testing.T) {
			_, err := compileRest("api", &RestSpec{BaseURL: base, Tools: []RestTool{good()}})
			want := "the document of api cannot be run, because its base address cannot be used. Publish the server's document again"
			if err == nil || err.Error() != want {
				t.Errorf("compileRest answers %v, want %s", err, want)
			}
		})
	}
	t.Run("the good tool", func(t *testing.T) {
		tool := good()
		tool.ResponseHeaders = []string{"Link", strings.Repeat("x", 64)}
		for _, base := range []string{"https://api.example.com", "https://graph.microsoft.com/v1.0", "http://127.0.0.1:8080"} {
			if _, err := compileRest("api", &RestSpec{BaseURL: base, Tools: []RestTool{tool}}); err != nil {
				t.Errorf("compileRest refuses the good tool at %s: %v", base, err)
			}
		}
	})
}
