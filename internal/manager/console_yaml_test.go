package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestConsoleYAMLGolden reads the document the console's YAML writer makes
// of a corpus of hostile strings, which web/ui/src/lib/manifest-yaml.test.tsx
// writes and holds byte for byte, with the decoder call Parse makes, and
// requires the object the console meant, which the JSON beside it carries.
// A string the two read differently would reach strazad as another text,
// or as a key the admin never reviewed.
func TestConsoleYAMLGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/console-yaml-golden.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var got any
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("yaml.v3 refuses the console's document: %v", err)
	}
	js, err := os.ReadFile("testdata/console-yaml-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal(js, &want); err != nil {
		t.Fatal(err)
	}
	if path, g, w := firstDiff(got, want, "$"); path != "" {
		t.Fatalf("yaml.v3 reads the console's document otherwise at %s: it reads %#v, and the console wrote %#v", path, g, w)
	}
}

// firstDiff answers the path of the first place where got, as yaml.v3
// decodes it, differs from want, as encoding/json decodes it, with the two
// values there, or "" when they are equal. Keys are visited in order, so
// the first difference is always the same one.
func firstDiff(got, want any, path string) (string, any, any) {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return path, got, want
		}
		keys := make([]string, 0, len(w)+len(g))
		for k := range w {
			keys = append(keys, k)
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			gv, gok := g[k]
			wv, wok := w[k]
			at := fmt.Sprintf("%s[%q]", path, k)
			if gok != wok {
				return at, gv, wv
			}
			if p, a, b := firstDiff(gv, wv, at); p != "" {
				return p, a, b
			}
		}
		return "", nil, nil
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return path, got, want
		}
		for i := range w {
			if p, a, b := firstDiff(g[i], w[i], fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p, a, b
			}
		}
		return "", nil, nil
	default:
		if !reflect.DeepEqual(got, want) {
			return path, got, want
		}
		return "", nil, nil
	}
}
