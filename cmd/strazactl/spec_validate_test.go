package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSpecValidateRole pins strazactl spec validate role: it reads a Role
// document as a draft reads it, offline, within a draft's limits, and prints
// the refusal sentences a draft answer holds for that document, each with
// its fix. A document the head rules refuse never reaches the parser. A file
// of another kind, or of more than one document, gets the command's own
// sentence. A kind the command does not know names every kind it does.
func TestSpecValidateRole(t *testing.T) {
	const fixtures = "../../spec/objects/fixtures/"
	// at stands for the path of the file and the colon in front of a refusal.
	const at = "<file>: "
	const hidden = at + "Document 1 writes its kind or name with a YAML tag, alias or merge key, so the name Straza reads can differ from the text a reviewer reads. " +
		"Write kind and metadata.name as plain text, and send the draft again."
	const role = "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n    name: dev\nspec:\n    kind: business\n"
	// sized is a valid Role of size bytes, a comment making up the rest.
	sized := func(size int) string { return role + "#" + strings.Repeat("x", size-len(role)-2) + "\n" }
	// values is a Role whose aliases repeat ten values into 111,111.
	values := role + "x0: &x0 [v, v, v, v, v, v, v, v, v, v]\n"
	for i := 1; i <= 4; i++ {
		values += fmt.Sprintf("x%d: &x%d [%s]\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*x%d, ", i-1), 10), ", "))
	}
	keys := role + "many:\n"
	for i := range 1001 {
		keys += fmt.Sprintf("    k%d: v\n", i)
	}
	const other = ", and this command was asked to check a Role."
	const twoDocuments = at + "This file holds 2 documents, and this command checks one Role document for each -f file. Put each document in a file of its own."
	tests := []struct {
		name string
		kind string
		// file is a path in the repo, or doc is the text of a file the test writes.
		file, doc string
		// wantErr is the whole error, at standing for the file's path, and
		// empty for OK.
		wantErr string
	}{
		{name: "a valid Role", kind: "role", file: fixtures + "role-dev.yaml"},
		{name: "a valid owned Role", kind: "role", file: fixtures + "role-owned.yaml"},
		{name: "a tag on the kind", kind: "role", doc: "apiVersion: straza.dev/v1beta1\nkind: !!str Role\nmetadata:\n    name: dev\nspec:\n    kind: application\n",
			wantErr: hidden},
		{name: "an alias on the name", kind: "role", doc: "apiVersion: straza.dev/v1beta1\nkind: Role\nspec:\n    kind: application\n    description: &seat dev\nmetadata:\n    name: *seat\n",
			wantErr: hidden},
		{name: "a merge key in the metadata", kind: "role", doc: "apiVersion: straza.dev/v1beta1\nkind: Role\nbase: &base\n    name: dev\nmetadata:\n    <<: *base\nspec:\n    kind: application\n",
			wantErr: hidden},
		{name: "an unknown field", kind: "role", doc: "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n    name: dev\nspec:\n    kind: application\n    colour: blue\n",
			wantErr: at + "Role dev does not read as a Role document: line 7: field colour not found in spec. Compare it with strazactl roles export dev and send the draft again."},
		{name: "two bindings", kind: "role", file: fixtures + "invalid-bundle-two-bindings.yaml",
			wantErr: at + "Role dev-tools lists 2 bindings, and an application role reaches one MCP server. Make a role for each server and compose them from a business role."},
		{name: "no spec.kind", kind: "role", file: fixtures + "invalid-bundle-missing-kind.yaml",
			wantErr: at + "Role dev names no spec.kind, and a draft never picks a kind for you. Set spec.kind to business, application, approver or straza."},
		{name: "no spec.kind and two bindings prints each", kind: "role",
			doc: "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n    name: dev\nspec:\n    bindings:\n        - app: demo-tools\n          tools: [echo]\n        - app: midpoint\n          tools: [get_user]\n",
			wantErr: at + "Role dev names no spec.kind, and a draft never picks a kind for you. Set spec.kind to business, application, approver or straza.\n" +
				"Role dev lists 2 bindings, and an application role reaches one MCP server. Make a role for each server and compose them from a business role."},
		{name: "no name", kind: "role", doc: "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata: {}\nspec:\n    kind: application\n",
			wantErr: at + "Document 1 has no name. Name the object in metadata.name and send the draft again."},
		{name: "a PolicySet", kind: "role", file: "../../spec/policyset/examples/valid-minimal.yaml",
			wantErr: at + "This file holds a document of kind PolicySet" + other + " Check it with `strazactl spec validate policyset -f <file>`."},
		{name: "an App", kind: "role", file: "../../spec/app-manifest/examples/valid-github-oci.yaml",
			wantErr: at + "This file holds a document of kind App" + other + " Check it with `strazactl spec validate app -f <file>`."},
		{name: "a Removal, which the command cannot check", kind: "role", file: fixtures + "bundle-removal.yaml",
			wantErr: at + "This file holds a document of kind Removal" + other},
		{name: "a kind no draft holds", kind: "role", doc: "apiVersion: straza.dev/v1beta1\nkind: Widget\nmetadata:\n    name: dev\n",
			wantErr: at + "This file holds a document of kind Widget" + other},
		{name: "two Role documents", kind: "role", doc: role + "---\n" + strings.Replace(role, "dev", "ops", 1),
			wantErr: twoDocuments},
		{name: "a Role beside a PolicySet", kind: "role",
			doc:     role + "---\napiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata:\n    name: deny-everything\nspec:\n    rules: []\n",
			wantErr: twoDocuments},
		{name: "a file at the 1 MiB limit", kind: "role", doc: sized(1 << 20)},
		{name: "a file one byte over the 1 MiB limit", kind: "role", doc: sized(1<<20 + 1),
			wantErr: at + "The draft holds 1,048,577 bytes of documents and note, and a draft holds at most 1 MiB. Split it into smaller drafts."},
		{name: "more than 100,000 values through aliases", kind: "role", doc: values,
			wantErr: at + "The draft holds more than 100,000 values, counting the ones its aliases repeat. Split it into smaller drafts."},
		{name: "more than 2 MiB of text through aliases", kind: "role", doc: role + "big: &big " + strings.Repeat("y", 600_000) + "\ncopies: [*big, *big, *big]\n",
			wantErr: at + "The draft holds more than 2 MiB of text, counting what its aliases repeat. Split it into smaller drafts."},
		{name: "nesting deeper than 128 levels", kind: "role", doc: role + "deep: " + strings.Repeat("[", 130) + strings.Repeat("]", 130) + "\n",
			wantErr: at + "The draft nests deeper than 128 levels at line 7. Flatten that part of the document."},
		{name: "a mapping of more than 1,000 keys", kind: "role", doc: keys,
			wantErr: at + "The mapping at line 8 holds more than 1,000 keys. Split it into smaller mappings."},
		{name: "a key written twice", kind: "role", doc: "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n    name: dev\n    name: ops\nspec:\n    kind: business\n",
			wantErr: at + `Line 5 repeats the key "name" that line 4 already set. Keep one of the two.`},
		{name: "a file in UTF-16", kind: "role", doc: "\xFF\xFE" + role,
			wantErr: at + "The draft is written in UTF-16, and a draft must be UTF-8. Save it as UTF-8 and send it again."},
		{name: "a %TAG directive", kind: "role", doc: "%TAG !e! tag:example.com,2000:\n---\n" + role,
			wantErr: at + "The draft holds a %TAG directive, which a draft may not use. Write each tag out in full, or leave the directive out."},
		{name: "an empty file", kind: "role", doc: "",
			wantErr: at + "The draft holds no document. Add at least one App, Role, PolicySet or Removal document."},
		{name: "an unknown kind", kind: "rol", file: fixtures + "role-dev.yaml",
			wantErr: `unknown spec kind "rol": expected policyset|app|event|role`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.file
			if path == "" {
				path = filepath.Join(t.TempDir(), "role.yaml")
				if err := os.WriteFile(path, []byte(tc.doc), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// The command prints its OK line to the process's stdout, which
			// runCLI does not hold, so a row reads the error alone.
			_, _, err := runCLI(t, noCreds(t), "spec", "validate", tc.kind, "-f", path)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("err = %v, want OK", err)
			case tc.wantErr == "":
			case err == nil:
				t.Fatalf("err = nil, want %q", tc.wantErr)
			default:
				if want := strings.Replace(tc.wantErr, at, path+": ", 1); err.Error() != want {
					t.Errorf("err =\n%s\nwant\n%s", err, want)
				}
			}
		})
	}
}

// TestLocalManifestChecksRefuseASecondDocument pins that strazactl spec
// validate app and the local check of apps install refuse a manifest file
// of more than one document in the words the install route answers, and
// a manifest the parser refuses with the first problem and the count of
// the others, as the route answers it. apps install then sends nothing.
// One document passes both, also with a --- that nothing follows.
func TestLocalManifestChecksRefuseASecondDocument(t *testing.T) {
	const doc = "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata:\n  name: scout-tools\nserver:\n  name: scout-tools\n  version: \"0\"\n" +
		"straza:\n  runtime:\n    kind: remote\n    remote:\n      url: http://demo-tools:3001/mcp\n"
	tests := []struct {
		name, text, wantErr string
	}{
		{"one document", doc, ""},
		{"one document and a --- that nothing follows", doc + "---\n", ""},
		{"two documents", doc + "---\n" + strings.ReplaceAll(doc, "scout-tools", "scout-more"),
			"The manifest of the server scout-tools holds 2 documents, and a change takes one. Send each document as a change of its own."},
		{"three documents", doc + "---\n" + strings.ReplaceAll(doc, "scout-tools", "scout-more") + "---\n" + strings.ReplaceAll(doc, "scout-tools", "scout-most"),
			"The manifest of the server scout-tools holds 3 documents, and a change takes one. Send each document as a change of its own."},
		{"one unknown key", strings.Replace(doc, "  name: scout-tools\n", "  name: scout-tools\n  colour: blue\n", 1),
			"manifest: parse: yaml: unmarshal errors: line 5: field colour not found in type manager.Metadata."},
		{"three unknown keys", strings.Replace(doc, "  name: scout-tools\n", "  name: scout-tools\n  colour: blue\n  size: big\n  shape: round\n", 1),
			"manifest: parse: yaml: unmarshal errors: line 5: field colour not found in type manager.Metadata (and 2 more)."},
	}
	for _, tc := range tests {
		for _, command := range [][]string{{"spec", "validate", "app"}, {"apps", "install"}} {
			t.Run(strings.Join(command, " ")+" with "+tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "scout-tools.yaml")
				if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
					t.Fatal(err)
				}
				_, s, err := runApps(t, append(command, "-f", path)...)
				switch {
				case tc.wantErr == "" && err != nil:
					t.Fatalf("err = %v, want OK", err)
				case tc.wantErr == "":
				case err == nil || err.Error() != path+": "+tc.wantErr:
					t.Errorf("err = %v, want %s: %s", err, path, tc.wantErr)
				}
				if writes := s.writes(); tc.wantErr != "" && len(writes) != 0 {
					t.Errorf("a refused file sent %+v", writes)
				}
			})
		}
	}
}
