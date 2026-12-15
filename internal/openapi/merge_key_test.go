package openapi

import (
	"encoding/json"
	"testing"

	"github.com/strazahq/straza/internal/manager"
)

// TestMergeKeyNames pins that a body property and a query parameter named
// <<, the text YAML takes as a merge key when it stands plain, and a body
// property named =, in a YAML file in quotes and in a JSON file, are
// ordinary names in the manifest Manifest writes: the manifest parser
// reads back exactly the tool Read made, whose body names <<.
func TestMergeKeyNames(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"YAML": `openapi: 3.0.3
info: {title: Hostile Fire, version: '1'}
servers: [{url: 'https://api.example.com'}]
paths:
  /items:
    post:
      operationId: makeItem
      description: Make an item.
      parameters:
        - {name: "<<", in: query, schema: {type: string}}
      requestBody:
        content:
          application/json:
            schema:
              type: object
              required: ["<<"]
              properties:
                "<<": {type: string, description: body merge key}
                "=": {type: string, description: body equals key}
                kind: {type: string, enum: ["<<", "="]}
`,
		"JSON": `{"openapi": "3.0.3", "info": {"title": "Hostile Fire", "version": "1"}, "servers": [{"url": "https://api.example.com"}],
"paths": {"/items": {"post": {"operationId": "makeItem", "description": "Make an item.",
"parameters": [{"name": "<<", "in": "query", "schema": {"type": "string"}}],
"requestBody": {"content": {"application/json": {"schema": {"type": "object", "required": ["<<"], "properties": {
"<<": {"type": "string", "description": "body merge key"}, "=": {"type": "string", "description": "body equals key"},
"kind": {"type": "string", "enum": ["<<", "="]}}}}}}}}}}`,
	}
	for name, file := range files {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, err := Read([]byte(file), RouteLimits, "hostile-fire")
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Tools) != 1 {
				t.Fatalf("tools = %+v", d.Tools)
			}
			read := d.Tools[0].Rest
			if props, _ := read.Body["properties"].(map[string]any); props["<<"] == nil {
				t.Fatalf("Read made the body %v, want a property <<", read.Body)
			}
			out, err := manifestOf(d)
			if err != nil {
				t.Fatalf("%v", err)
			}
			m, err := manager.Parse(out)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got, _ := json.Marshal(m.Straza.Runtime.Rest.Tools[0])
			want, _ := json.Marshal(read)
			if string(got) != string(want) {
				t.Errorf("the manifest reads back as the tool\n%s\nwant\n%s\n%s", got, want, out)
			}
		})
	}
}
