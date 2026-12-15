package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/redact"
)

// mergeKeyDoc answers the manager's testdata document name in the form
// ext: a rest server whose tool's body names the members <<, = and kind,
// and a server block that names the keys << and =, each written in quotes
// as the console writes it, or as JSON (internal/manager, TestMergeKeyNames).
func mergeKeyDoc(t *testing.T, name, ext string) string {
	t.Helper()
	raw, err := os.ReadFile("../manager/testdata/" + name + "." + ext)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// mergeKeyNames answers what a document names, as JSON: its server block,
// and each rest tool's body and the wire name of each of its parameters.
// It reads JSON as the store's manifest is read and any other text as the
// manifest parser reads it.
func mergeKeyNames(t *testing.T, doc string) string {
	t.Helper()
	if doc == "" {
		t.Fatal("the step answers nothing")
	}
	var m manager.Manifest
	var err error
	if json.Valid([]byte(doc)) {
		m, err = manager.FromJSON(doc)
	} else {
		m, err = manager.Parse([]byte(doc))
	}
	if err != nil {
		t.Fatalf("%v\n%s", err, doc)
	}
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

// leaves answers each scalar under v by its path, keys joined by dots and
// list items by index, as scalarsOf names a place.
func leaves(path string, v any, out map[string]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			leaves(path+"."+k, c, out)
		}
	case []any:
		for i, c := range x {
			leaves(fmt.Sprintf("%s[%d]", path, i), c, out)
		}
	default:
		out[path] = fmt.Sprint(x)
	}
}

// TestMergeKeyNamesAnswered pins that a body member, a parameter's wire
// name, an enum value and a server block key written << or = in quotes
// stay ordinary names in every text strazad answers or writes of a stored
// manifest and of a draft's document, written as the console writes it and
// as JSON: each reads back to exactly the members encoding/json reads from
// the JSON form. The masked manifest sent back keeps its masks, which come
// back as the stored values, and the mask code reads each body member at
// its own place and counts no change in it.
func TestMergeKeyNamesAnswered(t *testing.T) {
	t.Parallel()
	steps := []struct {
		name string
		text func(t *testing.T, src, stored string) string
	}{
		{"the list answer", func(_ *testing.T, _, stored string) string {
			raw, _ := manifestFields(stored)
			return string(raw)
		}},
		{"the masked manifest", func(_ *testing.T, _, stored string) string { return maskedManifest(stored) }},
		{"the draft's doc text", func(_ *testing.T, src, _ string) string { return answerDoc(string(drafts.KindApp), src) }},
		{"a rebased item's doc", func(t *testing.T, _, stored string) string {
			doc, err := itemDocOf(drafts.KindApp, stored)
			if err != nil {
				t.Fatal(err)
			}
			return doc
		}},
		{"the masked manifest sent back", func(t *testing.T, _, stored string) string {
			masked := maskedManifest(stored)
			if strings.Contains(stored, "hunter22") && (strings.Contains(masked, "hunter22") || !strings.Contains(masked, redact.Mark)) {
				t.Fatalf("the masked manifest does not mask the fixed value:\n%s", masked)
			}
			restored, at, why := keptMasks(masked, stored)
			if restored == "" {
				t.Fatalf("no mask comes back, the first at %s: %s", at, why.because())
			}
			if again := manifestJSON(t, restored); again != stored {
				t.Errorf("the masked manifest sent back stores\n%s\nwant\n%s", again, stored)
			}
			return restored
		}},
	}
	for _, name := range []string{"merge-key-tool", "merge-key-server"} {
		in, err := manager.FromJSON(mergeKeyDoc(t, name, "json"))
		if err != nil {
			t.Fatal(err)
		}
		want := mergeKeyNames(t, mergeKeyDoc(t, name, "json"))
		for _, ext := range []string{"yaml", "json"} {
			src := mergeKeyDoc(t, name, ext)
			stored := manifestJSON(t, src)
			for _, s := range steps {
				t.Run(name+"."+ext+" in "+s.name, func(t *testing.T) {
					t.Parallel()
					if got := mergeKeyNames(t, s.text(t, src, stored)); got != want {
						t.Errorf("names\n%s\nwant\n%s", got, want)
					}
				})
			}
			t.Run(name+"."+ext+" in the live places", func(t *testing.T) {
				t.Parallel()
				want := map[string]string{}
				if r := in.Straza.Runtime.Rest; r != nil {
					leaves("", r.Tools[0].Body, want)
				}
				got := map[string]string{}
				for place, lp := range livePlaces(stored) {
					if _, at, ok := strings.Cut(place, "].body"); ok {
						got[at] = lp.plain
					}
				}
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("the live places of the body\n%v\nwant\n%v", got, want)
				}
			})
			t.Run(name+"."+ext+" in the hidden writes of the masked manifest sent back", func(t *testing.T) {
				t.Parallel()
				if got := hiddenWrites(maskedManifest(stored), stored); len(got) != 0 {
					t.Errorf("hidden writes %v, want none", got)
				}
			})
		}
	}
}
