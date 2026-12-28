package openapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/manager"
)

// testFiles answers the names of the testdata files Read takes.
func testFiles(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, glob := range []string{"*.yaml", "*.json"} {
		found, err := filepath.Glob(filepath.Join("testdata", glob))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range found {
			names = append(names, filepath.Base(f))
		}
	}
	if len(names) < 30 {
		t.Fatalf("found %d testdata files", len(names))
	}
	return names
}

// readNamed reads a testdata file, under the name named when its title
// gives none.
func readNamed(t *testing.T, file string) *Document {
	t.Helper()
	d := readFile(t, file)
	if d.Name != "" {
		return d
	}
	d, err := Read(testFile(t, file), RouteLimits, "named")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// manifestOf answers the manifest of every tool and every left-out
// operation of d, at the base address of the file or at
// https://api.example.com when the file gives none.
func manifestOf(d *Document) ([]byte, error) {
	base := ""
	if d.BaseURL == "" {
		base = "https://api.example.com"
	}
	return d.Manifest(d.Tools, d.LeftOut, base)
}

// TestManifestEveryFile pins that the manifest of every testdata file is
// one that manager.Parse takes, so no output can be a document that publish
// refuses.
func TestManifestEveryFile(t *testing.T) {
	t.Parallel()
	for _, name := range testFiles(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := readNamed(t, name)
			out, err := manifestOf(d)
			if err != nil {
				t.Fatalf("Manifest: %v", err)
			}
			m, err := manager.Parse(out)
			if err != nil {
				t.Fatalf("Parse: %v\n%s", err, out)
			}
			if len(m.Straza.Runtime.Rest.Tools) != len(d.Tools) {
				t.Errorf("Parse read %d tools of %d", len(m.Straza.Runtime.Rest.Tools), len(d.Tools))
			}
		})
	}
}

// TestReadTwice pins that the same file gives the same bytes on every run.
func TestReadTwice(t *testing.T) {
	t.Parallel()
	for _, name := range testFiles(t) {
		first, err := manifestOf(readNamed(t, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		second, err := manifestOf(readNamed(t, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(first, second) {
			t.Errorf("%s: two reads differ:\n%s\n----\n%s", name, first, second)
		}
	}
}

// TestManifestText pins the parts of the manifest a reviewer reads: the
// head comment with the title, the version, the credential note and the
// operations left out, the words beside a tool for its notes, the server
// block and the credential.
func TestManifestText(t *testing.T) {
	t.Parallel()
	rows := []struct {
		file string
		want []string
	}{
		{"second-host.yaml", []string{
			"# Second Host, version 1.0.0\n# The file declares no security scheme, so the credential is none.\n# POST /assets: It names its own server address, and one server has one base address.\n",
			"metadata:\n  name: second-host\n",
			"server:\n  name: openapi/second-host\n  version: 1.0.0\n",
			"baseUrl: https://api.example.com\n",
			"credential:\n    kind: none\n",
		}},
		{"deprecated.yaml", []string{"- name: getOld # Review: The file marks it deprecated.\n"}},
		{"pattern.yaml", []string{
			"- name: addCode # Review: A pattern of the file was dropped.\n",
			"- name: listCodes # Review: A pattern of the file was dropped. The file marks it deprecated.\n",
		}},
		{"long-name.yaml", []string{" # Review: The name was shortened.\n"}},
		{"long-description.yaml", []string{"- name: listReports # Review: The description was cut.\n"}},
		{"cred-bearer.yaml", []string{
			"- name: getMe # Review: A parameter that carries the credential was dropped.\n",
			"inject:\n      as: header\n      name: Authorization\n      template: Bearer {{secret}}\n",
		}},
		{"cred-basic.yaml", []string{"# Cred Basic, version 1.0.0\napiVersion:"}},
		{"param-on.yaml", []string{"params:\n            on:\n"}},
		{"file-raw.yaml", []string{
			"- name: putMedia # Review: The OpenAPI file gives no size limit, so Straza set 100 MB.\n",
			"- name: putCapped # Review: The size limit was read from a description.\n",
			"            encoding: raw\n          body:\n            description: New media content.\n            type: string\n            x-straza-file:\n" +
				"              maxBytes: 100000000\n              sendAs: application/octet-stream\n              types: ['*/*']\n",
		}},
		{"file-json.yaml", []string{
			"- name: putContents # Review: The OpenAPI file gives no size limit, so Straza set 100 MB. The API file does not say that content takes a file. Straza guessed it. Remove x-straza-file if your agents write this text themselves.\n",
			"- name: postBlob # Review: A field may take a file, but this tool sends it as text.\n",
		}},
		{"file-choice.yaml", []string{"- name: postLess # Review: The API also takes a file with this call, but this tool sends none.\n"}},
		{"file-form.yaml", []string{"- name: addLoop # Review: A list or an object of the form became one value.\n"}},
	}
	for _, row := range rows {
		t.Run(row.file, func(t *testing.T) {
			t.Parallel()
			out, err := manifestOf(readFile(t, row.file))
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range row.want {
				if !strings.Contains(string(out), w) {
					t.Errorf("manifest lacks %q:\n%s", w, out)
				}
			}
		})
	}
}

// TestManifestHead pins that the head comment lists at most 50 operations
// left out and counts the rest.
func TestManifestHead(t *testing.T) {
	t.Parallel()
	rows := []struct {
		heads int
		lines int
		more  string
	}{
		{50, 50, ""},
		{51, 50, "# and 1 more that the file holds and this server leaves out\n"},
		{60, 50, "# and 10 more that the file holds and this server leaves out\n"},
	}
	for _, row := range rows {
		var b strings.Builder
		b.WriteString("openapi: 3.0.3\ninfo: {title: Heads, version: '1'}\nservers: [{url: 'https://api.example.com'}]\npaths:\n  /a:\n    get: {description: Reads a.}\n")
		for i := range row.heads {
			fmt.Fprintf(&b, "  /h%03d:\n    head: {description: Heads h%03d.}\n", i, i)
		}
		d, err := Read([]byte(b.String()), RouteLimits, "")
		if err != nil {
			t.Fatal(err)
		}
		out, err := d.Manifest(d.Tools, d.LeftOut, "")
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Count(string(out), "\n# HEAD /h")
		more := strings.Contains(string(out), "more that the file holds")
		if lines != row.lines || row.more == "" && more || row.more != "" && !strings.Contains(string(out), row.more) {
			t.Errorf("%d left out: %d lines, the count line %v, want %d and %q", row.heads, lines, more, row.lines, row.more)
		}
	}
}

// TestParamOnStays pins that the parameter on stays the text on once the
// manifest is read again.
func TestParamOnStays(t *testing.T) {
	t.Parallel()
	out, err := manifestOf(readFile(t, "param-on.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := manager.Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Straza.Runtime.Rest.Tools[0].Params["on"]; !ok {
		t.Errorf("params = %+v", m.Straza.Runtime.Rest.Tools[0].Params)
	}
}

// many answers an OpenAPI file with n GET operations.
func many(n int) []byte {
	var b strings.Builder
	b.WriteString("openapi: 3.0.3\ninfo: {title: Many, version: '1'}\nservers: [{url: 'https://api.example.com'}]\npaths:\n")
	for i := range n {
		fmt.Fprintf(&b, "  /r%03d:\n    get: {operationId: r%03d, description: Reads r%03d.}\n", i, i, i)
	}
	return []byte(b.String())
}

// TestManifestRefusals pins every refusal of Manifest.
func TestManifestRefusals(t *testing.T) {
	t.Parallel()
	read := func(raw []byte, name string) *Document {
		d, err := Read(raw, RouteLimits, name)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	two, ok := readFile(t, "servers-two.yaml"), readFile(t, "cred-none.yaml")
	at, over := read(many(200), ""), read(many(201), "")
	rows := []struct {
		name          string
		d             *Document
		tools         []Tool
		base          string
		want, wantPre string
	}{
		{"200 tools", at, at.Tools, "", "", ""},
		{"201 tools", over, over.Tools, "", "201 operations are selected, and a REST API server may hold at most 200. Select fewer by tag, path or method", ""},
		{"several servers", two, two.Tools, "", "the file names 2 servers, so Straza cannot choose the base address", ""},
		{"one http server", readFile(t, "server-http.yaml"), ok.Tools, "", "the file's server address http://api.example.com is not a plain https address, so Straza cannot use it as the base address", ""},
		{"one server with variables", readFile(t, "server-variables.yaml"), ok.Tools, "", "the file's server address https://{region}.api.example.com is not a plain https address, so Straza cannot use it as the base address", ""},
		{"no server", readFile(t, "no-server.yaml"), ok.Tools, "", "the file names no server, so Straza has no base address", ""},
		{"an http base address", ok, ok.Tools, "http://api.example.com", "the base address http://api.example.com is not an https address, and a REST API server needs one", ""},
		{"an address without a scheme", ok, ok.Tools, "api.example.com", "the base address api.example.com is not an https address, and a REST API server needs one", ""},
		{"a title that gives no name", readFile(t, "no-title.yaml"), ok.Tools, "", "the file's title gives no server name", ""},
		{"no tools", ok, nil, "", "", `manifest: invalid App "cred-none": runtime.rest.tools is empty`},
		{"the chosen base address", two, two.Tools, "https://sandbox.example.com", "", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out, err := row.d.Manifest(row.tools, nil, row.base)
			switch {
			case row.want == "" && row.wantPre == "":
				if err != nil {
					t.Fatalf("Manifest refused: %v", err)
				}
				if _, err := manager.Parse(out); err != nil {
					t.Fatalf("Parse: %v", err)
				}
			case err == nil:
				t.Fatalf("Manifest took it, want %q%q", row.want, row.wantPre)
			case row.want != "" && err.Error() != row.want, row.wantPre != "" && !strings.HasPrefix(err.Error(), row.wantPre):
				t.Fatalf("Manifest = %v, want %q%q", err, row.want, row.wantPre)
			}
		})
	}
	_, err := two.Manifest(two.Tools, nil, "")
	var nb *NoBaseURLError
	if !errors.As(err, &nb) || !reflect.DeepEqual(nb.Servers, two.Servers) {
		t.Errorf("error %v carries no servers %v", err, two.Servers)
	}
	_, err = readFile(t, "no-title.yaml").Manifest(ok.Tools, nil, "")
	var nn *NoNameError
	if !errors.As(err, &nn) {
		t.Errorf("error %v is no NoNameError", err)
	}
}

// TestSelect pins how a selection narrows the tools and the operations
// left out.
func TestSelect(t *testing.T) {
	t.Parallel()
	d := readFile(t, "select.yaml")
	all := []string{"listInvoices", "addInvoice", "deleteInvoice", "getInvoice", "listInvoicesX", "listUsers"}
	head, put := "HEAD /invoices/{id}", "PUT /users"
	rows := []struct {
		name  string
		sel   Selection
		tools []string
		left  []string
	}{
		{"empty", Selection{}, all, []string{head, put}},
		{"a tag", Selection{Tags: []string{"billing"}}, all[:4], []string{head}},
		{"two tags", Selection{Tags: []string{"billing", "users"}}, []string{"listInvoices", "addInvoice", "deleteInvoice", "getInvoice", "listUsers"}, []string{head, put}},
		{"a tag matches by equal text", Selection{Tags: []string{"Billing"}}, nil, nil},
		{"a path and below it", Selection{Paths: []string{"/invoices"}}, all[:4], []string{head}},
		{"a path with a slash at its end", Selection{Paths: []string{"/invoices/"}}, all[:4], []string{head}},
		{"a place in the path", Selection{Paths: []string{"/invoices/{id}"}}, []string{"deleteInvoice", "getInvoice"}, []string{head}},
		{"the root path", Selection{Paths: []string{"/"}}, all, []string{head, put}},
		{"a path no tool has", Selection{Paths: []string{"/nope"}}, nil, nil},
		{"a method without regard to case", Selection{Methods: []string{"get"}}, []string{"listInvoices", "getInvoice", "listInvoicesX", "listUsers"}, nil},
		{"a method only a left-out operation has", Selection{Methods: []string{"head"}}, nil, []string{head}},
		{"fields narrow each other", Selection{Tags: []string{"billing"}, Methods: []string{"DELETE", "POST"}}, []string{"addInvoice", "deleteInvoice"}, nil},
		{"fields narrow to nothing", Selection{Tags: []string{"users"}, Paths: []string{"/invoices"}}, nil, nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tools, left := d.Select(row.sel)
			var gotTools, gotLeft []string
			for _, tl := range tools {
				gotTools = append(gotTools, tl.Rest.Name)
			}
			for _, l := range left {
				gotLeft = append(gotLeft, l.Method+" "+l.Path)
			}
			if !reflect.DeepEqual(gotTools, row.tools) || !reflect.DeepEqual(gotLeft, row.left) {
				t.Errorf("Select = %v and %v, want %v and %v", gotTools, gotLeft, row.tools, row.left)
			}
		})
	}
}

// TestBudget pins the budget at its edge, where the tools and the
// left-out operations count alike. Bytes that reach the budget exactly
// take every operation. One byte less makes the last left-out operation
// the stop, without its tags. Less by that operation's bytes and one more
// makes the last tool the stop, and the operation after it is in neither
// list.
func TestBudget(t *testing.T) {
	t.Parallel()
	raw := testFile(t, "select.yaml")
	v, err := parse(raw, RouteLimits)
	if err != nil {
		t.Fatal(err)
	}
	// run converts the file within the budget, or within its own when
	// budget is 0, and answers the Document and the bytes the tools took.
	run := func(budget int64) (*Document, int64) {
		r := newReader(v.(map[string]any), false, len(raw), "select")
		if budget > 0 {
			r.budget = budget
		}
		d := &Document{}
		r.servers()
		r.operations(d)
		return d, r.used
	}
	_, need := run(0)
	head := out{"HEAD", "/invoices/{id}", "It sends HEAD, which a REST API server does not run."}
	// put is the bytes of the last left-out operation, PUT /users with its
	// reason and its one tag.
	put := int64(48 + len("PUT") + len("/users") + len(reasonXML) + len("users") + 4)
	rows := []struct {
		name  string
		less  int64 // the bytes the budget lacks
		tools int
		left  []out
	}{
		{"at the budget", 0, 6, []out{head, {"PUT", "/users", reasonXML}}},
		{"one byte over", 1, 6, []out{head, {"PUT", "/users", reasonBudget}}},
		{"one byte over without the last left-out operation", put + 1, 5, []out{head, {"GET", "/users", reasonBudget}}},
	}
	for _, row := range rows {
		d, _ := run(need - row.less)
		if len(d.Tools) != row.tools || !reflect.DeepEqual(outs(d.LeftOut), row.left) {
			t.Errorf("%s of %d bytes: %d tools, left out %+v", row.name, need, len(d.Tools), d.LeftOut)
		}
		last := d.LeftOut[len(d.LeftOut)-1]
		if stopped := last.Reason == reasonBudget; stopped && last.Tags != nil || d.Incomplete != stopped {
			t.Errorf("%s: the last left out %+v, incomplete %v", row.name, last, d.Incomplete)
		}
	}
}

// TestLeftOutBudget pins that nothing Read answers grows faster than the
// file: tags an alias repeats on every left-out operation, and a long path
// that many methods repeat, stop at the budget, and the whole Document in
// JSON stays under nine times the file.
func TestLeftOutBudget(t *testing.T) {
	t.Parallel()
	var tags strings.Builder
	tags.WriteString("openapi: 3.0.3\ninfo: {title: Tags, version: '1'}\nx-tags: &t [" + strings.Repeat("t", 10_000) + "]\npaths:\n")
	for i := range 200 {
		fmt.Fprintf(&tags, "  /p%d:\n    head:\n      operationId: h%d\n      description: Reads the head.\n      tags: *t\n", i, i)
	}
	// A plain YAML key holds at most 1,024 characters.
	ops := make([]string, 300)
	for i := range ops {
		ops[i] = fmt.Sprintf("m%d: 0", i)
	}
	methods := "openapi: 3.2.0\ninfo: {title: Methods, version: '1'}\npaths:\n  /" + strings.Repeat("p", 1_000) +
		":\n    additionalOperations: {" + strings.Join(ops, ", ") + "}\n"
	for _, raw := range []string{tags.String(), methods} {
		d, err := Read([]byte(raw), RouteLimits, "")
		if err != nil {
			t.Fatal(err)
		}
		all, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if last := d.LeftOut[len(d.LeftOut)-1]; len(all) >= 9*len(raw) || last.Reason != reasonBudget {
			t.Errorf("%.40s: a file of %d bytes answers %d bytes, %d left out, the last %.60s", raw, len(raw), len(all), len(d.LeftOut), last.Reason)
		}
	}
}

// TestReferenceBomb pins that a small file whose references unfold far
// beyond eight times its size stops at the first tool that would pass that,
// and holds no later operation, quickly.
func TestReferenceBomb(t *testing.T) {
	t.Parallel()
	d := readFile(t, "ref-bomb.yaml")
	const stop = "The file unfolds to more than Straza reads from a file of its size, so Straza stopped here."
	if want := []out{{"POST", "/a", stop}}; !reflect.DeepEqual(outs(d.LeftOut), want) {
		t.Errorf("left out %+v, want %+v", d.LeftOut, want)
	}
	if len(d.Tools) != 1 || d.Tools[0].Rest.Name != "first" || !d.Incomplete {
		t.Errorf("tools = %+v, incomplete %v", d.Tools, d.Incomplete)
	}
}
