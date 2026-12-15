package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/redact"
)

// roundTripFiles are the real API files the OpenAPI reader's tests read:
// Straza's own API description.
var roundTripFiles = []string{filepath.Join("..", "..", "pkg", "api", "openapi.yaml")}

// TestRestImportRoundTrip pins that a tool the console publishes from the
// import route's answer reads back through the apps list with the same
// params and body: each real API file is imported, a server of up to 200
// of the answered tools is published, and the params and body of each
// stored tool equal the answer's as values, without regard to the order of
// keys, where a stored text that holds a mask equals whatever the answer
// holds at that place. The console's Change tools sheet tells a stored
// tool that a newer file changed by this comparison.
func TestRestImportRoundTrip(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	for i, file := range roundTripFiles {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			name := fmt.Sprintf("rt%d", i)
			code, body, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps/import/openapi?name="+name, root, "application/yaml", raw)
			if code != http.StatusOK {
				t.Fatalf("import = %d %.300s", code, body)
			}
			var answer struct {
				Tools []struct {
					Tool map[string]any `json:"tool"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			var sent []map[string]any
			for _, op := range answer.Tools {
				if len(sent) == 200 {
					break
				}
				sent = append(sent, op.Tool)
			}
			if len(sent) == 0 {
				t.Fatal("the import answered no tool")
			}
			doc, err := json.Marshal(map[string]any{
				"apiVersion": "straza.dev/v1beta1", "kind": "App",
				"metadata": map[string]any{"name": name},
				"server":   map[string]any{"name": "straza.test/" + name, "version": "1.0.0"},
				"straza": map[string]any{"runtime": map[string]any{"kind": "rest",
					"rest": map[string]any{"baseUrl": "https://api.example.com", "tools": sent}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if code, out, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps", root, "application/yaml", doc); code != http.StatusCreated {
				t.Fatalf("publish = %d %.600s", code, out)
			}
			p, _ := listed(t, base, root, name)
			var stored struct {
				Straza struct {
					Runtime struct {
						Rest struct {
							Tools []map[string]any `json:"tools"`
						} `json:"rest"`
					} `json:"runtime"`
				} `json:"straza"`
			}
			if err := json.Unmarshal(p.Manifest, &stored); err != nil {
				t.Fatal(err)
			}
			got := stored.Straza.Runtime.Rest.Tools
			if len(got) != len(sent) {
				t.Fatalf("the list answers %d tools, want the %d published", len(got), len(sent))
			}
			for j, tool := range got {
				want := sent[j]
				if tool["name"] != want["name"] {
					t.Errorf("tool %d is %v, want %v", j, tool["name"], want["name"])
					continue
				}
				for _, member := range []string{"params", "body"} {
					for _, d := range roundTripDiffs(member, tool[member], want[member]) {
						t.Errorf("%s: %s", want["name"], d)
					}
				}
			}
		})
	}
}

// roundTripDiffs answers each place where stored, the value the list
// answers at path, differs from sent, the value the import answered. Maps
// compare by key and lists by position. A stored text equals any value
// when it holds a mask (holdsMask).
func roundTripDiffs(path string, stored, sent any) []string {
	if s, ok := stored.(string); ok && holdsMask(s) {
		return nil
	}
	switch st := stored.(type) {
	case map[string]any:
		se, ok := sent.(map[string]any)
		if !ok {
			break
		}
		keys := map[string]bool{}
		for k := range st {
			keys[k] = true
		}
		for k := range se {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		var out []string
		for _, k := range sorted {
			out = append(out, roundTripDiffs(path+"."+k, st[k], se[k])...)
		}
		return out
	case []any:
		se, ok := sent.([]any)
		if !ok || len(se) != len(st) {
			break
		}
		var out []string
		for i := range st {
			out = append(out, roundTripDiffs(fmt.Sprintf("%s[%d]", path, i), st[i], se[i])...)
		}
		return out
	}
	if reflect.DeepEqual(stored, sent) {
		return nil
	}
	return []string{fmt.Sprintf("%s reads back as %s, the import answered %s", path, roundTripJSON(stored), roundTripJSON(sent))}
}

// holdsMask says whether a text the list answers holds a mask: the secret
// mark, or an address whose query or fragment is hidden.
func holdsMask(s string) bool {
	return strings.Contains(s, redact.Mark) || strings.Contains(s, "?…") || strings.Contains(s, "#…")
}

// roundTripJSON answers v as JSON cut to 200 bytes for a failure's line,
// or "nothing" for no value.
func roundTripJSON(v any) string {
	if v == nil {
		return "nothing"
	}
	raw, _ := json.Marshal(v)
	return fmt.Sprintf("%.200s", raw)
}
