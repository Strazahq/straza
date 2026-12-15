package drafts

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/policy"
)

// fixture reads a spec/objects fixture.
func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "spec", "objects", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestRoleDocMarshalWritesTheExportForm pins the one serializer against the
// export fixtures: lists given in any order come out sorted, in the bytes
// the export route serves.
func TestRoleDocMarshalWritesTheExportForm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		doc     RoleDoc
		fixture string
	}{
		{"a global role with an implication, a binding and a pack", RoleDoc{
			APIVersion: RoleAPIVersion, Kind: "Role", Metadata: RoleDocMeta{Name: "dev"},
			Spec: RoleDocSpec{Kind: RoleKindApplication, Description: "Developer seat: governed demo-tools access",
				Implies: []string{"reader"}, Bindings: []RoleBinding{{App: "demo-tools", Tools: []string{"echo", "add"}}},
				Packs: []string{"golang-style"}},
		}, "role-dev.yaml"},
		{"a role its server owns", RoleDoc{
			APIVersion: RoleAPIVersion, Kind: "Role", Metadata: RoleDocMeta{Name: "demo-tools-readers"},
			Spec: RoleDocSpec{Kind: RoleKindApplication, Description: "Read-only tools of demo-tools for analysts",
				Server: "demo-tools", Bindings: []RoleBinding{{App: "demo-tools", Tools: []string{"echo", "add"}}}},
		}, "role-owned.yaml"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.doc.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if want := fixture(t, tc.fixture); string(got) != want {
				t.Errorf("Marshal drifted from %s:\n--- got ---\n%s\n--- want ---\n%s", tc.fixture, got, want)
			}
			if tc.doc.Spec.Bindings[0].Tools[0] != "echo" {
				t.Errorf("Marshal sorted the caller's list in place: %v", tc.doc.Spec.Bindings[0].Tools)
			}
		})
	}
}

// TestParseRoleReadsEveryExportBack pins that each export fixture reads back
// strictly and writes out the same bytes.
func TestParseRoleReadsEveryExportBack(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"role-dev.yaml", "role-dev-export.yaml", "role-owned.yaml", "role-every.yaml", "role-objects.yaml"} {
		t.Run(name, func(t *testing.T) {
			doc, err := ParseRole(fixture(t, name))
			if err != nil {
				t.Fatalf("ParseRole: %v", err)
			}
			if got := roleText(doc); got != fixture(t, name) {
				t.Errorf("round trip drifted:\n--- got ---\n%s\n--- want ---\n%s", got, fixture(t, name))
			}
		})
	}
}

func TestParseRoleRefuses(t *testing.T) {
	t.Parallel()
	const head = "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n    name: dev\n"
	cases := []struct {
		name, doc, want string
	}{
		{"an empty text", "", "the text holds no document"},
		{"two documents", head + "spec:\n    kind: business\n---\n" + head, "the text holds more than one document"},
		{"a field no Role document has", head + "spec:\n    kind: business\n    color: blue\n", "line 7: field color not found in spec"},
		{"a field metadata does not have", head + "    owner: x\nspec:\n    kind: business\n", "line 5: field owner not found in metadata"},
		{"a field the document does not have", head + "spec:\n    kind: business\nowner: x\n", "line 7: field owner not found in the document"},
		{"a list where a binding belongs", head + "spec:\n    kind: application\n    bindings:\n        - [github]\n", "line 8: a list stands where a binding belongs"},
		{"a value where the list of bindings belongs", head + "spec:\n    kind: application\n    bindings: x\n", "line 7: `x` stands where the list of bindings belongs"},
		{"a list where text belongs", head + "spec:\n    kind: [business]\n", "line 6: a list stands where text belongs"},
		{"a block of fields where text belongs", head + "spec:\n    kind: business\n    description: {a: 1}\n", "line 7: a block of fields stands where text belongs"},
		{"a value where a list belongs", head + "spec:\n    kind: business\n    implies: dev\n", "line 7: `dev` stands where a list belongs"},
		{"a whole number where a list belongs", head + "spec:\n    kind: business\n    packs: 5\n", "line 7: `5` stands where a list belongs"},
		{"a block of fields where a list belongs", head + "spec:\n    kind: application\n    bindings:\n        - app: github\n          tools: {a: 1}\n",
			"line 9: a block of fields stands where a list belongs"},
		{"a list with a local tag where text belongs", head + "spec:\n    kind: business\n    description: !foo [x]\n", "line 7: a tagged value stands where text belongs"},
		{"each type error in plain words", head + "spec:\n    kind: business\n    description: [x]\n    implies: dev\n",
			"line 7: a list stands where text belongs; line 8: `dev` stands where a list belongs"},
		{"another apiVersion", strings.Replace(head, "v1beta1", "v1", 1) + "spec:\n    kind: business\n", `apiVersion must be straza.dev/v1beta1, and it is "straza.dev/v1"`},
		{"another kind", strings.Replace(head, "kind: Role", "kind: Group", 1), `kind must be Role, and it is "Group"`},
		{"no name", "apiVersion: straza.dev/v1beta1\nkind: Role\nspec:\n    kind: business\n", "metadata.name is empty"},
		{"a kind the admin API does not know", head + "spec:\n    kind: console\n", `spec.kind must be business, application, approver or straza, and it is "console"`},
		{"a binding with no server", head + "spec:\n    kind: application\n    bindings:\n        - tools: [echo]\n", "spec.bindings[0].app is empty"},
		{"an implication listed twice", head + "spec:\n    kind: business\n    implies: [dev, github-readers, ops, ops]\n", "spec.implies lists ops twice"},
		{"a tool listed twice", head + "spec:\n    kind: application\n    bindings:\n        - app: github\n          tools: [a, b, a]\n", "spec.bindings[0].tools lists a twice"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRole(tc.doc)
			if err == nil || err.Error() != tc.want {
				t.Errorf("ParseRole error = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestPlainTypeErrors pins the words of each YAML tag and each shape of Go
// type in a type error yaml.v3 writes, also those no document of a draft
// reaches today: a value the parser quotes stands for itself, a tag names a
// value the parser does not quote, and a line whose tag has no words keeps
// the parser's words.
func TestPlainTypeErrors(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, line, want string }{
		{"a list where text belongs", "line 3: cannot unmarshal !!seq into string", "line 3: a list stands where text belongs"},
		{"a block of fields where a whole number belongs", "line 3: cannot unmarshal !!map into int64", "line 3: a block of fields stands where a whole number belongs"},
		{"a value where an unsigned number belongs", "line 3: cannot unmarshal !!str `x` into uint8", "line 3: `x` stands where a whole number belongs"},
		{"a whole number where true or false belongs", "line 3: cannot unmarshal !!int `5` into bool", "line 3: `5` stands where true or false belongs"},
		{"a number where a whole number belongs", "line 3: cannot unmarshal !!float `1.5` into int32", "line 3: `1.5` stands where a whole number belongs"},
		{"true where a number belongs", "line 3: cannot unmarshal !!bool `true` into float64", "line 3: `true` stands where a number belongs"},
		{"a value with a tag that has no words", "line 3: cannot unmarshal !!set `x` into int", "line 3: `x` stands where a whole number belongs"},
		{"empty text", "line 3: cannot unmarshal !!str `` into int", "line 3: text stands where a whole number belongs"},
		{"an empty whole number", "line 3: cannot unmarshal !!int `` into string", "line 3: a whole number stands where text belongs"},
		{"an empty number", "line 3: cannot unmarshal !!float `` into string", "line 3: a number stands where text belongs"},
		{"an empty true or false", "line 3: cannot unmarshal !!bool `` into string", "line 3: true or false stands where text belongs"},
		{"an empty value where a list belongs", "line 3: cannot unmarshal !!null `` into []int", "line 3: an empty value stands where a list belongs"},
		{"a date with no value", "line 3: cannot unmarshal !!timestamp `` into string", "line 3: a date stands where text belongs"},
		{"binary data with no value", "line 3: cannot unmarshal !!binary `` into int", "line 3: binary data stands where a whole number belongs"},
		{"a local tag with no value", "line 3: cannot unmarshal !foo `` into string", "line 3: a tagged value stands where text belongs"},
		{"a value where a map belongs", "line 3: cannot unmarshal !!str `x` into map[string]string", "line 3: `x` stands where a block of fields belongs"},
		{"a value where an unnamed struct belongs", "line 3: cannot unmarshal !!str `x` into struct { Name string \"yaml:\\\"name\\\"\" }",
			"line 3: `x` stands where a block of fields belongs"},
		{"a document type in the document's words", "line 3: cannot unmarshal !!seq into drafts.RoleDocMeta", "line 3: a list stands where metadata belongs"},
		{"every line of a decoder's refusal", "yaml: unmarshal errors:\n  line 3: cannot unmarshal !!seq into string\n  line 4: cannot unmarshal !!str `x` into []string",
			"yaml: unmarshal errors:\n  line 3: a list stands where text belongs\n  line 4: `x` stands where a list belongs"},
		{"a tag with no words and no value keeps the parser's line", "line 3: cannot unmarshal !!set `` into int",
			"line 3: cannot unmarshal !!set `` into int"},
		{"a field that does not exist is left to the type words", "line 3: field x not found in type drafts.RoleDocMeta",
			"line 3: field x not found in type drafts.RoleDocMeta"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := plainTypeErrors(tc.line, docTypeWords); got != tc.want {
				t.Errorf("plainTypeErrors(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}

// TestDocumentTypesHaveWords pins that each Go type a strict decode of a
// PolicySet, a Role or a Removal can name has words with no Go in them, so
// a type error or a field that does not exist never names a Go type. A type
// that reads itself, as covers does, answers in its own words and is left
// out.
func TestDocumentTypesHaveWords(t *testing.T) {
	t.Parallel()
	unmarshaler := reflect.TypeFor[yaml.Unmarshaler]()
	for _, doc := range []struct {
		root  reflect.Type
		named *strings.Replacer
	}{
		{reflect.TypeFor[policy.Document](), policyTypeWords},
		{reflect.TypeFor[RoleDoc](), docTypeWords},
		{reflect.TypeFor[removalDoc](), docTypeWords},
	} {
		seen := map[reflect.Type]bool{}
		var walk func(reflect.Type)
		walk = func(ty reflect.Type) {
			for ty.Kind() == reflect.Pointer {
				ty = ty.Elem()
			}
			if seen[ty] || reflect.PointerTo(ty).Implements(unmarshaler) {
				return
			}
			seen[ty] = true
			words, ok := typeWord(ty.String(), doc.named)
			if !ok || strings.ContainsAny(words, ".[]") {
				t.Errorf("%s: the type %s reads as %q, want words with no Go type", doc.root, ty, words)
			}
			switch ty.Kind() {
			case reflect.Struct:
				if got := doc.named.Replace("type " + ty.String()); strings.ContainsAny(got, ".[]") {
					t.Errorf("%s: a field not found in type %s reads as %q, want the document's words", doc.root, ty, got)
				}
				for i := range ty.NumField() {
					walk(ty.Field(i).Type)
				}
			case reflect.Slice, reflect.Map:
				walk(ty.Elem())
			}
		}
		walk(doc.root)
	}
}

// TestParseRoleReadsATrailingSeparatorAsOneDocument pins that a text ending
// in a --- line holds one document, as the bundle reader counts it.
func TestParseRoleReadsATrailingSeparatorAsOneDocument(t *testing.T) {
	t.Parallel()
	if _, err := ParseRole("apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n  name: dev\nspec:\n  kind: application\n---\n"); err != nil {
		t.Errorf("ParseRole = %v, want the one document read", err)
	}
}

// TestParseRoleLeavesAMissingKindToItsCaller pins that a document with no
// spec.kind reads, so intake can refuse it with its own code.
func TestParseRoleLeavesAMissingKindToItsCaller(t *testing.T) {
	t.Parallel()
	doc, err := ParseRole("apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n    name: dev\nspec:\n    description: x\n")
	if err != nil || doc.Spec.Kind != "" || doc.Metadata.Name != "dev" {
		t.Errorf("ParseRole = %+v, %v, want a document named dev with no kind", doc, err)
	}
}

func TestRoleDocOf(t *testing.T) {
	t.Parallel()
	w := World{
		Roles: map[string]Role{
			"echoapp-readers": {Name: "echoapp-readers", Kind: RoleKindApplication, Plane: PlaneAccess, Owner: "echoapp", Owned: true, Description: "Readers"},
			"engineering":     {Name: "engineering", Kind: RoleKindBusiness, Plane: PlaneAccess},
			"auditors":        {Name: "auditors", Kind: RoleKindBusiness, Plane: PlaneControl},
			"orphan":          {Name: "orphan", Kind: RoleKindApplication, Plane: PlaneAccess},
		},
		Implies: map[string][]string{"engineering": {"echoapp-readers", "auditors"}},
		Access: map[string]Access{
			"echoapp-readers": {ID: "b1", Server: "echoapp", Tools: []string{"search", "echo"}},
			"orphan":          {ID: "b2", Server: ""},
		},
	}
	cases := []struct {
		role string
		ok   bool
		want RoleDocSpec
	}{
		{"echoapp-readers", true, RoleDocSpec{Kind: RoleKindApplication, Description: "Readers", Server: "echoapp",
			Bindings: []RoleBinding{{App: "echoapp", Tools: []string{"echo", "search"}}}}},
		{"engineering", true, RoleDocSpec{Kind: RoleKindBusiness, Implies: []string{"auditors", "echoapp-readers"}}},
		{"auditors", true, RoleDocSpec{Kind: RoleKindStraza}},
		{"orphan", true, RoleDocSpec{Kind: RoleKindApplication}},
		{"nosuch", false, RoleDocSpec{}},
	}
	for _, tc := range cases {
		t.Run(tc.role, func(t *testing.T) {
			doc, ok := RoleDocOf(w, tc.role)
			if ok != tc.ok || !reflect.DeepEqual(doc.Spec, tc.want) {
				t.Errorf("RoleDocOf(%s) = %+v, %v, want %+v, %v", tc.role, doc.Spec, ok, tc.want, tc.ok)
			}
			if ok && (doc.APIVersion != RoleAPIVersion || doc.Kind != "Role" || doc.Metadata.Name != tc.role) {
				t.Errorf("RoleDocOf(%s) head = %+v", tc.role, doc)
			}
		})
	}
	if got := w.Implies["engineering"]; got[0] != "echoapp-readers" {
		t.Errorf("RoleDocOf sorted the World's own list: %v", got)
	}
}

// TestRoleDocOfReadsARepeatedTool pins that the document of a live role
// whose stored row lists a tool twice, which the access row route stored as
// sent before drafts, lists each tool once, sorted, so the document of every
// live role parses and a direct route can change that role.
func TestRoleDocOfReadsARepeatedTool(t *testing.T) {
	t.Parallel()
	w := World{Roles: map[string]Role{"legacy": {Name: "legacy", Kind: RoleKindApplication, Plane: PlaneAccess}},
		Access: map[string]Access{"legacy": {Server: "github", Tools: []string{"search", "b", "search"}}}}
	doc, ok := RoleDocOf(w, "legacy")
	if !ok || len(doc.Spec.Bindings) != 1 || !reflect.DeepEqual(doc.Spec.Bindings[0].Tools, []string{"b", "search"}) {
		t.Fatalf("RoleDocOf = %+v, want one binding with the tools b and search", doc.Spec.Bindings)
	}
	text, err := doc.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRole(string(text)); err != nil {
		t.Errorf("the live role's document does not parse: %v\n%s", err, text)
	}
}
