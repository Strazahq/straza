package manager

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The documents of testdata/merge-key-*: a rest server whose tool's body
// names the members <<, the text YAML takes as a merge key when it stands
// plain, = and kind, requires <<, and lists both texts as enum values, and
// whose tool sends a query parameter under the wire name << and fixes a
// value under a secret's name, which every route masks, and a remote
// server whose server block names the keys << and = with text values.
// Each is written as the console writes it, block YAML with each key that
// needs them in double quotes, and as JSON.
var mergeKeyDocs = []string{"merge-key-tool", "merge-key-server"}

// mergeKeyDoc answers the testdata document name in the form ext.
func mergeKeyDoc(t *testing.T, name, ext string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name + "." + ext)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// namesOf answers what a manifest names, as JSON: its server block, and
// each rest tool's body and the wire name of each of its parameters.
func namesOf(t *testing.T, m Manifest) string {
	t.Helper()
	type tool struct {
		Body   map[string]any    `json:"body"`
		Params map[string]string `json:"params"`
	}
	var tools []tool
	if r := m.Straza.Runtime.Rest; r != nil {
		for _, rt := range r.Tools {
			wire := map[string]string{}
			for k, p := range rt.Params {
				wire[k] = p.Name
			}
			tools = append(tools, tool{Body: rt.Body, Params: wire})
		}
	}
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"server": m.Server, "tools": tools}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// TestMergeKeyNames pins that a body member, a parameter's wire name, an
// enum value and a server block key written << or = in quotes stay
// ordinary names at every step of the manager, for a document written as
// the console writes it and as JSON: what each step answers holds exactly
// the members encoding/json reads from the JSON form.
func TestMergeKeyNames(t *testing.T) {
	t.Parallel()
	parsed := func(t *testing.T, src string) Manifest {
		t.Helper()
		m, err := Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	steps := []struct {
		name string
		read func(t *testing.T, src string) Manifest
	}{
		{"the manifest parser", parsed},
		{"the stored JSON", func(t *testing.T, src string) Manifest {
			stored, err := parsed(t, src).JSON()
			if err != nil {
				t.Fatal(err)
			}
			again, err := FromJSON(stored)
			if err != nil {
				t.Fatal(err)
			}
			return again
		}},
		{"the app.yaml form", func(t *testing.T, src string) Manifest {
			m := parsed(t, src)
			doc, err := m.YAML()
			if err != nil {
				t.Fatal(err)
			}
			// Only the quotes around << set the form apart from yaml.v3's own.
			type bare Manifest
			plain, err := yaml.Marshal(bare(m))
			if err != nil {
				t.Fatal(err)
			}
			if unquoted := strings.ReplaceAll(string(doc), `"<<"`, "<<"); unquoted != string(plain) {
				t.Errorf("the app.yaml form\n%s\ndiffers from yaml.v3's beyond the quotes around <<:\n%s", doc, plain)
			}
			return parsed(t, string(doc))
		}},
	}
	for _, name := range mergeKeyDocs {
		in, err := FromJSON(mergeKeyDoc(t, name, "json"))
		if err != nil {
			t.Fatal(err)
		}
		want := namesOf(t, in)
		for _, ext := range []string{"yaml", "json"} {
			src := mergeKeyDoc(t, name, ext)
			for _, s := range steps {
				t.Run(name+"."+ext+" through "+s.name, func(t *testing.T) {
					t.Parallel()
					if got := namesOf(t, s.read(t, src)); got != want {
						t.Errorf("names\n%s\nwant\n%s", got, want)
					}
				})
			}
		}
	}
}

// TestMergeKeyNameRules pins what the manifest parser answers for the name
// << where the manifest's rules refuse it, a key of params, and that a bare
// << an author writes in a body is a YAML merge key: its members join the
// mapping, and the key itself is gone.
func TestMergeKeyNameRules(t *testing.T) {
	t.Parallel()
	doc := mergeKeyDoc(t, "merge-key-tool", "yaml")
	paramKey := strings.Replace(doc, "            merge:\n", "            \"<<\":\n", 1)
	const refusal = `the parameter "<<" of the tool makeItem has a key that is not a valid argument name. Write up to 64 letters, digits, underscores or hyphens that start with a letter or underscore, and set name to the name on the wire when it differs`
	if _, err := Parse([]byte(paramKey)); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("a params key << answers %v, want %q", err, refusal)
	}
	bare := strings.Replace(doc, "              \"<<\":\n                type: string\n                description: body merge key\n",
		"              <<: {extra: {type: string}}\n", 1)
	bare = strings.Replace(bare, "              - \"<<\"\n", "              - extra\n", 1)
	m, err := Parse([]byte(bare))
	if err != nil {
		t.Fatalf("a bare merge key in a body: %v", err)
	}
	props, _ := m.Straza.Runtime.Rest.Tools[0].Body["properties"].(map[string]any)
	if _, ok := props["extra"]; !ok || len(props) != 3 {
		t.Errorf("a bare merge key in a body gives the properties %v, want extra, = and kind", props)
	}
}
