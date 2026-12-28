package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/manager"
)

// openapiData is the reader's test data, which these tests hand to the
// command as an operator's files.
const openapiData = "../../internal/openapi/testdata/"

// manyOperations writes an OpenAPI file of n GET operations to path.
func manyOperations(t *testing.T, path string, n int) {
	t.Helper()
	var b strings.Builder
	b.WriteString("openapi: 3.0.3\ninfo: {title: Many, version: 1.0.0}\nservers: [{url: 'https://api.example.com'}]\npaths:\n")
	for i := range n {
		fmt.Fprintf(&b, "  /items%d: {get: {operationId: item%d, description: Reads an item.}}\n", i, i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// sparseFile writes a file of size zero bytes to path without holding
// them on disk.
func sparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// parsedManifest answers the App manifest raw holds, as manager.Parse
// reads it, and fails the test when Parse refuses it.
func parsedManifest(t *testing.T, raw []byte) *manager.Manifest {
	t.Helper()
	m, err := manager.Parse(raw)
	if err != nil {
		t.Fatalf("manager.Parse refused the manifest: %v\n%s", err, raw)
	}
	return &m
}

// toolNames answers the names of a REST API server's tools.
func toolNames(m *manager.Manifest) string {
	var names []string
	for _, tl := range m.Straza.Runtime.Rest.Tools {
		names = append(names, tl.Name)
	}
	return strings.Join(names, ",")
}

// selectList is what --list writes for select.yaml with no selection.
const selectList = `METHOD  PATH            TOOL           ACCESS       TAGS
GET     /invoices       listInvoices   read         billing
POST    /invoices       addInvoice     write        billing,write
DELETE  /invoices/{id}  deleteInvoice  destructive  billing
GET     /invoices/{id}  getInvoice     read         billing
GET     /invoicesx      listInvoicesX  read         other
GET     /users          listUsers      read         users
HEAD    /invoices/{id}  It sends HEAD, which a REST API server does not run.
PUT     /users          It takes an XML body.
6 operations can be tools, and 2 are left out.
`

// TestAppsImportOpenAPI drives strazactl apps import with an OpenAPI file:
// the refusals of the flags, the size and the count, the list of a file and
// of a selection by each flag, the manifest on stdout and in a file at mode
// 0600, the refusals of a missing base address and name, and the registry
// server.json the command read before.
func TestAppsImportOpenAPI(t *testing.T) {
	dir := t.TempDir()
	sel := openapiData + "select.yaml"
	two := openapiData + "servers-two.yaml"
	many := filepath.Join(dir, "many.yaml")
	manyOperations(t, many, 1200)
	over := filepath.Join(dir, "over.yaml")
	sparseFile(t, over, 65<<20)
	atLimit := filepath.Join(dir, "at-limit.yaml")
	sparseFile(t, atLimit, 64<<20)
	written := filepath.Join(dir, "server.yaml")
	notWritten := filepath.Join(dir, "listed.yaml")
	registry := filepath.Join(dir, "registry.yaml")
	stopped := filepath.Join(dir, "stopped.yaml")
	// escapes holds terminal sequences in a path, in two tags and in a
	// server address, in YAML's \e and \a.
	escapes := filepath.Join(dir, "escapes.yaml")
	if err := os.WriteFile(escapes, []byte(`openapi: 3.0.3
info: {title: Escapes, version: 1.0.0}
servers: [{url: "https://a.example.com\e[2J"}, {url: 'https://b.example.com'}]
paths:
  "/a\e[31m":
    get: {operationId: red, description: Reads red., tags: ["t\e[0m"]}
  /b:
    get: {operationId: blue, description: Reads blue., tags: ["t\e]0;title\a"]}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	// noEscape fails the test when s holds a character that drives a
	// terminal, and when it does not show the escape as its code point.
	noEscape := func(t *testing.T, s string) {
		t.Helper()
		if strings.ContainsAny(s, "\x1b\a") || !strings.Contains(s, "U+001B") {
			t.Errorf("the output drives the terminal or hides the escape: %q", s)
		}
	}

	rows := []struct {
		name string
		args []string
		// err is the error word for word, or "" when the command succeeds.
		err string
		// out is stdout word for word, or "" when check reads it.
		out string
		// stderr is stderr word for word, or "" when the row does not read it.
		stderr string
		check  func(t *testing.T, stdout string)
	}{
		{name: "neither a server.json nor an OpenAPI file", args: nil,
			err: "pass a registry server.json, or an OpenAPI file with --openapi"},
		{name: "a server.json and an OpenAPI file", args: []string{"server.json", "--openapi", sel},
			err: "pass a registry server.json, or an OpenAPI file with --openapi, and not both"},
		{name: "--runtime with an OpenAPI file", args: []string{"--openapi", sel, "--runtime", "oci"},
			err: "--runtime is for a registry record. An OpenAPI file always gives a REST API server"},
		{name: "--list without an OpenAPI file", args: []string{"server.json", "--list"},
			err: "--list is for an OpenAPI file. Pass the file with --openapi"},
		{name: "--tag without an OpenAPI file", args: []string{"server.json", "--tag", "billing"},
			err: "--tag is for an OpenAPI file. Pass the file with --openapi"},
		{name: "--path without an OpenAPI file", args: []string{"server.json", "--path", "/users"},
			err: "--path is for an OpenAPI file. Pass the file with --openapi"},
		{name: "--method without an OpenAPI file", args: []string{"server.json", "--method", "GET"},
			err: "--method is for an OpenAPI file. Pass the file with --openapi"},
		{name: "--base-url without an OpenAPI file", args: []string{"server.json", "--base-url", "https://api.example.com"},
			err: "--base-url is for an OpenAPI file. Pass the file with --openapi"},
		{name: "a file over 64 MiB", args: []string{"--openapi", over},
			err: over + " is 65 MiB, and strazactl reads an OpenAPI file of at most 64 MiB"},
		{name: "a file of 64 MiB is read", args: []string{"--openapi", atLimit, "--list"},
			err: "the file is not valid YAML: yaml: control characters are not allowed"},
		{name: "a file that does not exist", args: []string{"--openapi", filepath.Join(dir, "none.yaml")},
			err: "open " + filepath.Join(dir, "none.yaml") + ": no such file or directory"},
		{name: "a file the reader refuses", args: []string{"--openapi", openapiData + "refused/not-openapi.yaml"},
			err: "this is not an OpenAPI file: it has neither an openapi nor a swagger field at its top. Straza reads OpenAPI 3 and Swagger 2 in JSON or YAML"},
		{name: "a selection no tool matches", args: []string{"--openapi", sel, "--tag", "nope"},
			err: "no operation of the file matches. Run the command with --list to see what the file holds"},
		{name: "a file of more than 200 tools", args: []string{"--openapi", many},
			err: "the file holds 1,200 operations that can be tools, and a REST API server may hold at most 200. Pick some with --tag, --path or --method. Run the command with --list to see them all"},
		{name: "a selection of more than 200 tools", args: []string{"--openapi", many, "--method", "GET"},
			err: "the selection holds 1,200 operations that can be tools, and a REST API server may hold at most 200. Narrow it with --tag, --path or --method"},
		{name: "--list of more than 200 tools", args: []string{"--openapi", many, "--list"},
			check: func(t *testing.T, stdout string) {
				if !strings.HasSuffix(stdout, "\n1200 operations can be tools, and 0 are left out.\n") || strings.Count(stdout, "\n") != 1202 {
					t.Errorf("stdout ends %q, want 1,200 rows under the header and the count line", stdout[max(len(stdout)-120, 0):])
				}
			}},
		{name: "--list of a small file", args: []string{"--openapi", sel, "--list"}, out: selectList},
		{name: "--list of a selection by --tag, repeated", args: []string{"--openapi", sel, "--list", "--tag", "users", "--tag", "other"},
			out: "METHOD  PATH        TOOL           ACCESS  TAGS\n" +
				"GET     /invoicesx  listInvoicesX  read    other\n" +
				"GET     /users      listUsers      read    users\n" +
				"PUT     /users      It takes an XML body.\n" +
				"2 operations can be tools, and 1 are left out.\n"},
		{name: "--list of a selection by --path", args: []string{"--openapi", sel, "--list", "--path", "/invoices/{id}"},
			out: "METHOD  PATH            TOOL           ACCESS       TAGS\n" +
				"DELETE  /invoices/{id}  deleteInvoice  destructive  billing\n" +
				"GET     /invoices/{id}  getInvoice     read         billing\n" +
				"HEAD    /invoices/{id}  It sends HEAD, which a REST API server does not run.\n" +
				"2 operations can be tools, and 1 are left out.\n"},
		{name: "--list of a selection by --method", args: []string{"--openapi", sel, "--list", "--method", "delete"},
			out: "METHOD  PATH            TOOL           ACCESS       TAGS\n" +
				"DELETE  /invoices/{id}  deleteInvoice  destructive  billing\n" +
				"1 operations can be tools, and 0 are left out.\n"},
		{name: "--list of a file the reader stopped in", args: []string{"--openapi", openapiData + "ref-bomb.yaml", "--list"},
			check: func(t *testing.T, stdout string) {
				if !strings.HasSuffix(stdout, " are left out.\nThe reader stopped before the end of the file, so later operations are not listed. Select fewer with --tag, --path or --method on a smaller file.\n") {
					t.Errorf("stdout does not end with the stop: %q", stdout)
				}
			}},
		{name: "a manifest of a file the reader stopped in", args: []string{"--openapi", openapiData + "ref-bomb.yaml", "-o", stopped},
			out:    "wrote " + stopped + ` (server "ref-bomb", 1 tools, 1 operations left out). Review it, then hand it in with strazactl drafts create -f ` + stopped + ".\n",
			stderr: "The reader stopped before the end of the file, so this server may lack operations.\n",
			check: func(t *testing.T, _ string) {
				raw, err := os.ReadFile(stopped)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(string(raw), "# The reader stopped before the end of the file, so this server may lack operations.\n# Ref Bomb, version 1.0.0\n") {
					t.Errorf("the manifest begins %.200q", raw)
				}
				parsedManifest(t, raw)
			}},
		{name: "--list writes no file", args: []string{"--openapi", sel, "--list", "-o", notWritten}, out: selectList,
			check: func(t *testing.T, _ string) {
				if _, err := os.Stat(notWritten); !os.IsNotExist(err) {
					t.Errorf("--list with -o left %s: %v", notWritten, err)
				}
			}},
		{name: "the manifest on stdout", args: []string{"--openapi", sel},
			check: func(t *testing.T, stdout string) {
				m := parsedManifest(t, []byte(stdout))
				if !strings.HasPrefix(stdout, "# Select, version 1.0.0\n") || m.Metadata.Name != "select" ||
					toolNames(m) != "listInvoices,addInvoice,deleteInvoice,getInvoice,listInvoicesX,listUsers" {
					t.Errorf("manifest %s with tools %s:\n%s", m.Metadata.Name, toolNames(m), stdout)
				}
			}},
		{name: "a selection reaches the manifest", args: []string{"--openapi", sel, "--tag", "users"},
			check: func(t *testing.T, stdout string) {
				if m := parsedManifest(t, []byte(stdout)); toolNames(m) != "listUsers" || !strings.Contains(stdout, "# PUT /users: It takes an XML body.\n") {
					t.Errorf("manifest with tools %s:\n%s", toolNames(m), stdout)
				}
			}},
		{name: "the manifest in a file at mode 0600", args: []string{"--openapi", sel, "-o", written},
			out: "wrote " + written + ` (server "select", 6 tools, 2 operations left out). Review it, then hand it in with strazactl drafts create -f ` + written + ".\n",
			check: func(t *testing.T, _ string) {
				fi, err := os.Stat(written)
				if err != nil {
					t.Fatal(err)
				}
				if fi.Mode().Perm() != 0o600 {
					t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
				}
				raw, err := os.ReadFile(written)
				if err != nil {
					t.Fatal(err)
				}
				if m := parsedManifest(t, raw); m.Straza.Runtime.Kind != manager.RuntimeRest || len(m.Straza.Runtime.Rest.Tools) != 6 {
					t.Errorf("written manifest runs %s with %d tools", m.Straza.Runtime.Kind, len(m.Straza.Runtime.Rest.Tools))
				}
			}},
		{name: "a file of two servers without --base-url", args: []string{"--openapi", two},
			err: "the file names 2 servers, so Straza cannot choose the base address. Pass one with --base-url. The file names: https://api.example.com, https://sandbox.example.com"},
		{name: "a file of two servers with --base-url", args: []string{"--openapi", two, "--base-url", "https://sandbox.example.com"},
			check: func(t *testing.T, stdout string) {
				if m := parsedManifest(t, []byte(stdout)); m.Straza.Runtime.Rest.BaseURL != "https://sandbox.example.com" {
					t.Errorf("baseUrl = %s", m.Straza.Runtime.Rest.BaseURL)
				}
			}},
		{name: "a file of no server", args: []string{"--openapi", openapiData + "no-server.yaml"},
			err: "the file names no server, so Straza has no base address. Pass one with --base-url."},
		{name: "a base address Manifest refuses", args: []string{"--openapi", sel, "--base-url", "http://api.example.com"},
			err: "the base address http://api.example.com is not an https address, and a REST API server needs one"},
		{name: "a name the manifest's rule refuses", args: []string{"--openapi", sel, "--name", "Billing"},
			err: "the server name is not valid. A name is 1 to 64 lower-case letters, digits and hyphens, and it starts and ends with a letter or a digit"},
		{name: "--list of escapes in a path and in tags", args: []string{"--openapi", escapes, "--list"},
			check: func(t *testing.T, stdout string) {
				noEscape(t, stdout)
				if !strings.Contains(stdout, "U+001B]0;titleU+0007") {
					t.Errorf("the tag's sequence is not shown by its code points: %q", stdout)
				}
			}},
		{name: "an escape in a server address", args: []string{"--openapi", escapes},
			err: "the file names 2 servers, so Straza cannot choose the base address. Pass one with --base-url. The file names: https://a.example.comU+001B[2J, https://b.example.com"},
		{name: "a title that gives no name", args: []string{"--openapi", openapiData + "no-title.yaml"},
			err: "the file's title gives no server name. Pass one with --name."},
		{name: "a title that gives no name, with --name", args: []string{"--openapi", openapiData + "no-title.yaml", "--name", "status"},
			check: func(t *testing.T, stdout string) {
				if m := parsedManifest(t, []byte(stdout)); m.Metadata.Name != "status" {
					t.Errorf("metadata.name = %s, want status", m.Metadata.Name)
				}
			}},
		{name: "a registry server.json as before", args: []string{"../../spec/conformance/registry/github-mcp-server.server.json", "-o", registry},
			check: func(t *testing.T, _ string) {
				raw, err := os.ReadFile(registry)
				if err != nil {
					t.Fatal(err)
				}
				if m := parsedManifest(t, raw); m.Straza.Runtime.Kind == manager.RuntimeRest {
					t.Errorf("a registry record gave a %s runtime", m.Straza.Runtime.Kind)
				}
			}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, err := runCLI(t, noCreds(t), append([]string{"apps", "import"}, row.args...)...)
			if row.stderr != "" && stderr != row.stderr {
				t.Errorf("stderr = %q, want %q", stderr, row.stderr)
			}
			switch {
			case row.err != "" && (err == nil || err.Error() != row.err):
				t.Fatalf("error = %v, want %q", err, row.err)
			case row.err == "" && err != nil:
				t.Fatalf("error = %v, want none", err)
			case row.err != "" && stdout != "":
				t.Errorf("a refusal wrote %q to stdout", stdout)
			}
			if row.out != "" && stdout != row.out {
				t.Errorf("stdout =\n%s\nwant\n%s", stdout, row.out)
			}
			if row.check != nil {
				row.check(t, stdout)
			}
		})
	}
}
