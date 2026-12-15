package drafts

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// RoleAPIVersion is the apiVersion of every canonical object document.
const RoleAPIVersion = "straza.dev/v1beta1"

// RoleDoc is the canonical Role document of spec/objects: name-keyed and
// id-free, with every list sorted, so the export of a role and the Role
// item of a draft are the same bytes. One serializer, Marshal, serves the
// export route, strazactl, the console's Download button and every draft.
type RoleDoc struct {
	APIVersion string      `yaml:"apiVersion"`
	Kind       string      `yaml:"kind"`
	Metadata   RoleDocMeta `yaml:"metadata"`
	Spec       RoleDocSpec `yaml:"spec"`
}

// RoleDocMeta names the role.
type RoleDocMeta struct {
	Name string `yaml:"name"`
}

// RoleDocSpec is the role itself. Kind is the wire kind, straza for a role on
// the control plane. Server names the server that owns an owned role.
// Bindings holds the role's one access row. Packs is read and ignored,
// because knowledge packs were removed from Straza. The strict parser keeps
// the field, so stored drafts, reverts and older exports still read.
type RoleDocSpec struct {
	Kind        string        `yaml:"kind"`
	Description string        `yaml:"description,omitempty"`
	Server      string        `yaml:"server,omitempty"`
	Implies     []string      `yaml:"implies,omitempty"`
	Bindings    []RoleBinding `yaml:"bindings,omitempty"`
	Packs       []string      `yaml:"packs,omitempty"`
}

// RoleBinding is an access row: the server by name, the tool matchers,
// where ["*"] is every tool and an empty list grants nothing, and the
// objects of the server's pinned type it covers, nil when it says none.
type RoleBinding struct {
	App    string   `yaml:"app"`
	Tools  []string `yaml:"tools"`
	Covers *Scope   `yaml:"covers,omitempty"`
}

// docTypeWords names the Go types of the documents this package decodes
// strictly in the words of their YAML paths, so a decoder's refusal reads in
// the document's own terms.
var docTypeWords = typeWords(
	"[]drafts.RoleBinding", "the list of bindings",
	"drafts.RoleDocSpec", "spec",
	"drafts.RoleDocMeta", "metadata",
	"drafts.RoleBinding", "a binding",
	"drafts.RoleDoc", "the document",
	"drafts.removalSpec", "spec",
	"drafts.removalDoc", "the document",
)

// typeWords answers the replacer of pairs of a Go type's name and its
// words. It puts the words in place of the name, and in place of "type "
// and the name, as yaml.v3 writes "field x not found in type T". The
// replacer compares in the order of pairs, so a name that starts another
// name comes after it, and a list type comes before the type it lists.
func typeWords(pairs ...string) *strings.Replacer {
	withType := make([]string, 0, 2*len(pairs))
	for i := 0; i+1 < len(pairs); i += 2 {
		withType = append(withType, "type "+pairs[i], pairs[i+1])
	}
	return strings.NewReplacer(append(withType, pairs...)...)
}

// yamlTagWords names the YAML tags yaml.v3 writes in a type error. A local
// tag, such as !foo, is a tagged value.
var yamlTagWords = map[string]string{
	"!!seq":       "a list",
	"!!map":       "a block of fields",
	"!!str":       "text",
	"!!int":       "a whole number",
	"!!float":     "a number",
	"!!bool":      "true or false",
	"!!null":      "an empty value",
	"!!timestamp": "a date",
	"!!binary":    "binary data",
}

// valueTypeWords names the Go types of a single value.
var valueTypeWords = map[string]string{
	"string":  "text",
	"int":     "a whole number",
	"int8":    "a whole number",
	"int16":   "a whole number",
	"int32":   "a whole number",
	"int64":   "a whole number",
	"uint":    "a whole number",
	"uint8":   "a whole number",
	"uint16":  "a whole number",
	"uint32":  "a whole number",
	"uint64":  "a whole number",
	"float64": "a number",
	"bool":    "true or false",
}

// plainTypeErrors puts each type error yaml.v3 writes in s, "line N: cannot
// unmarshal" a tag, the value it quotes, "into" and a Go type, in the words
// a person reads. A value the parser quotes stands for itself, as in "line
// N: `true` stands where a whole number belongs". A list, a block of fields
// or an empty value has no value to quote, so its tag names it, as in "line
// N: a list stands where text belongs". named names the document's own
// types. A line whose type, or whose tag with no value, has no words keeps
// the parser's.
func plainTypeErrors(s string, named *strings.Replacer) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		head, rest, found := strings.Cut(line, "cannot unmarshal ")
		cut := strings.LastIndex(rest, " into ")
		if !found || cut < 0 {
			continue
		}
		tag, what, _ := strings.Cut(rest[:cut], " ")
		known := what != "" && what != "``"
		if !known {
			what, known = yamlTagWords[tag]
		}
		if !known && strings.HasPrefix(tag, "!") && !strings.HasPrefix(tag, "!!") {
			what, known = "a tagged value", true
		}
		where, typed := typeWord(rest[cut+len(" into "):], named)
		if !known || !typed {
			continue
		}
		lines[i] = head + what + " stands where " + where + " belongs"
	}
	return strings.Join(lines, "\n")
}

// typeWord answers the words of the Go type t: those named gives a type of
// the document, those of a single value, or those of its shape.
func typeWord(t string, named *strings.Replacer) (string, bool) {
	if w, ok := valueTypeWords[t]; ok {
		return w, true
	}
	if w := named.Replace(t); w != t {
		return w, true
	}
	switch {
	case strings.HasPrefix(t, "[]"):
		return "a list", true
	case strings.HasPrefix(t, "map["), strings.HasPrefix(t, "struct {"):
		return "a block of fields", true
	}
	return "", false
}

// decodeWords is a strict decoder's refusal on one line, in the document's
// own terms.
func decodeWords(err error) string {
	s := strings.TrimPrefix(plainTypeErrors(err.Error(), docTypeWords), "yaml: unmarshal errors:\n  ")
	return docTypeWords.Replace(strings.ReplaceAll(s, "\n  ", "; "))
}

// Marshal answers d in canonical form: its lists sorted, and the YAML
// encoder's defaults, four-space indent included. It sorts a copy and
// leaves d as it is.
func (d RoleDoc) Marshal() ([]byte, error) {
	d.Spec.Implies = sortedCopy(d.Spec.Implies)
	d.Spec.Packs = sortedCopy(d.Spec.Packs)
	bindings := make([]RoleBinding, len(d.Spec.Bindings))
	for i, b := range d.Spec.Bindings {
		bindings[i] = RoleBinding{App: b.App, Tools: sortedCopy(b.Tools), Covers: b.Covers}
	}
	sort.SliceStable(bindings, func(i, j int) bool { return bindings[i].App < bindings[j].App })
	if len(bindings) > 0 {
		d.Spec.Bindings = bindings
	}
	return yaml.Marshal(d)
}

// ParseRole reads one Role document strictly: every field must be one the
// document defines, the apiVersion and kind must be the canonical ones, the
// role must be named, a spec.kind it gives must be one the admin API knows,
// each binding must name its server, and no implication or tool of a
// binding may be listed twice, since each is one row in the store. A
// missing spec.kind and a second binding are left for the caller, which
// refuses each with its own code.
func ParseRole(doc string) (RoleDoc, error) {
	dec := yaml.NewDecoder(strings.NewReader(doc))
	dec.KnownFields(true)
	var d RoleDoc
	if err := dec.Decode(&d); errors.Is(err, io.EOF) {
		return RoleDoc{}, errors.New("the text holds no document")
	} else if err != nil {
		return RoleDoc{}, errors.New(decodeWords(err))
	}
	for {
		var more yaml.Node
		err := dec.Decode(&more)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || !emptyDocument(&more) {
			return RoleDoc{}, errors.New("the text holds more than one document")
		}
	}
	switch {
	case d.APIVersion != RoleAPIVersion:
		return RoleDoc{}, fmt.Errorf("apiVersion must be %s, and it is %q", RoleAPIVersion, d.APIVersion)
	case d.Kind != string(KindRole):
		return RoleDoc{}, fmt.Errorf("kind must be Role, and it is %q", d.Kind)
	case d.Metadata.Name == "":
		return RoleDoc{}, errors.New("metadata.name is empty")
	case d.Spec.Kind != "" && !roleKindValid(d.Spec.Kind):
		return RoleDoc{}, fmt.Errorf("spec.kind must be business, application, approver or straza, and it is %q", d.Spec.Kind)
	}
	if name := repeated(d.Spec.Implies); name != "" {
		return RoleDoc{}, fmt.Errorf("spec.implies lists %s twice", visible(name))
	}
	if err := nullCovers(doc, d); err != nil {
		return RoleDoc{}, err
	}
	for i, b := range d.Spec.Bindings {
		if b.App == "" {
			return RoleDoc{}, fmt.Errorf("spec.bindings[%d].app is empty", i)
		}
		if tool := repeated(b.Tools); tool != "" {
			return RoleDoc{}, fmt.Errorf("spec.bindings[%d].tools lists %s twice", i, visible(tool))
		}
	}
	return d, nil
}

// ReadRoleDocument reads text, the text of one file, as a draft that holds
// only that text reads it, and answers the refusals when text is not one
// Role document. A draft's limits come first, its size and the limits of
// its YAML, with the draft's refusals. A file of more than one document,
// or whose one document is of another kind, gets a sentence of its own,
// since the command that asks checks one Role in each file. The rest is
// read as a draft reads a Role, the head rules, which refuse a tag, an
// alias or a merge key on the kind or the name, then ParseRole, then the
// shape check, with the draft's refusals. It runs none of the checks
// against live state, so a draft may still refuse a role it accepts.
func ReadRoleDocument(text string) []Finding {
	if _, fs := DraftSize([]string{text}, nil, ""); len(fs) > 0 {
		return fs
	}
	r, fs := ReadYAML(text)
	if len(fs) > 0 {
		return fs
	}
	if n, err := yamlDocuments(r, text); err == nil && n > 1 {
		return []Finding{refusal(codeRoleParse, "",
			fmt.Sprintf("This file holds %d documents, and this command checks one Role document for each -f file.", n),
			"Put each document in a file of its own.")}
	}
	if head, err := headOf(r, text); (err == nil || errors.Is(err, errNoName)) && head.Kind != string(KindRole) {
		check := ""
		if word, ok := map[Kind]string{KindPolicySet: "policyset", KindApp: "app"}[Kind(head.Kind)]; ok {
			check = fmt.Sprintf("Check it with `strazactl spec validate %s -f <file>`.", word)
		}
		return []Finding{refusal(codeRoleParse, "",
			fmt.Sprintf("This file holds a document of kind %s, and this command was asked to check a Role.", visible(head.Kind)), check)}
	}
	items, fs := r.ParseBundle([]string{text})
	if len(fs) == 0 && len(items) == 0 {
		return []Finding{emptyDraft()}
	}
	return fs
}

// repeated answers the first entry of list that an earlier entry repeats,
// or "".
func repeated(list []string) string {
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		if seen[s] {
			return s
		}
		seen[s] = true
	}
	return ""
}

// RoleDocOf is the canonical document of the role name as w holds it, and
// false when w holds no such role. Its binding is the role's access row,
// each tool once, with the covers line and its stored values, and a row
// whose server is gone is left out, as the export leaves it out.
func RoleDocOf(w World, name string) (RoleDoc, bool) {
	ro, ok := w.Roles[name]
	if !ok {
		return RoleDoc{}, false
	}
	d := RoleDoc{
		APIVersion: RoleAPIVersion,
		Kind:       string(KindRole),
		Metadata:   RoleDocMeta{Name: name},
		Spec: RoleDocSpec{Kind: wireKind(ro), Description: ro.Description, Server: ro.Owner,
			Implies: sortedCopy(w.Implies[name])},
	}
	// A row stored before the document parser refused a repeated tool keeps
	// each tool once here, so the document of every live role parses.
	if acc, ok := w.Access[name]; ok && acc.Server != "" {
		d.Spec.Bindings = []RoleBinding{{App: acc.Server, Tools: slices.Compact(sortedCopy(acc.Tools)), Covers: acc.Covers.clone()}}
	}
	return d, true
}

// roleText is the canonical text of d. The encoder cannot fail on a
// document of strings and string lists, so a failure leaves the text empty,
// which no parser reads as a role.
func roleText(d RoleDoc) string {
	out, err := d.Marshal()
	if err != nil {
		return ""
	}
	return string(out)
}

// sortedCopy answers a sorted copy of list, nil for an empty one.
func sortedCopy(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	out := slices.Clone(list)
	sort.Strings(out)
	return out
}
