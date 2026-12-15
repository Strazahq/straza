package openapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// padded answers an OpenAPI file in JSON that holds exactly n values, n
// above 8: the root, seven values of the head, and n-8 zeros in a list.
func padded(n int) string {
	return `{"openapi":"3.0.3","info":{"title":"Pad","version":"1"},"paths":{"x-n":0},"x-pad":[` +
		strings.TrimSuffix(strings.Repeat("0,", n-8), ",") + `]}`
}

// nested answers an OpenAPI file in JSON nested depth levels deep: the root
// and depth-1 lists inside each other.
func nested(depth int) string {
	return `{"openapi":"3.0.3","info":{"title":"Deep","version":"1"},"paths":{"x-n":0},"x-deep":` +
		strings.Repeat("[", depth-1) + "0" + strings.Repeat("]", depth-1) + `}`
}

// emptyLists answers an OpenAPI file in JSON whose list holds n empty
// lists, a few bytes each on the wire and a value each in memory.
func emptyLists(n int) string {
	return `{"openapi":"3.0.3","info":{"title":"Lists","version":"1"},"paths":{"x-n":0},"x-pad":[` +
		strings.TrimSuffix(strings.Repeat("[],", n), ",") + `]}`
}

// asYAML answers a JSON text behind a YAML comment, so Read takes it as
// YAML.
func asYAML(s string) string { return "# yaml\n" + s }

// yamlAt answers a YAML file whose bytes that start or separate a value
// number exactly marks, each zero of padded adding one comma.
func yamlAt(marks int) string {
	base := yamlMarks([]byte(asYAML(padded(9))))
	return asYAML(padded(marks - base + 9))
}

// aliasDepth answers an OpenAPI file in YAML whose aliases nest a list
// depth levels deep, each line a few bytes.
func aliasDepth(depth int) string {
	var b strings.Builder
	b.WriteString("openapi: 3.0.3\ninfo: {title: Deep, version: '1'}\npaths: {x-n: 0}\nx-0: &a0 [0]\n")
	for i := 1; i <= depth-2; i++ {
		fmt.Fprintf(&b, "x-%d: &a%d [*a%d]\n", i, i, i-1)
	}
	return b.String()
}

func testFile(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestReadRefusals pins every refusal of Read: a file that is not OpenAPI,
// a file that does not parse, and each limit at it, over it, and small on
// the wire but large in memory, in JSON and in YAML.
func TestReadRefusals(t *testing.T) {
	t.Parallel()
	const notOpenAPI = "this is not an OpenAPI file: it has neither an openapi nor a swagger field at its top. Straza reads OpenAPI 3 and Swagger 2 in JSON or YAML"
	values := fmt.Sprintf("the file holds more than %d values, the most Straza reads from an OpenAPI file here", RouteLimits.Values)
	marks := fmt.Sprintf("this YAML file holds more than %d commas, colons, hyphens, brackets and line breaks, the most Straza reads from a YAML file here. Save it as JSON and try again. Straza counts the values of a JSON file exactly", RouteLimits.Values/2)
	depth := fmt.Sprintf("the file is nested deeper than %d levels, the most Straza reads from an OpenAPI file", RouteLimits.Depth)
	rows := []struct {
		name string
		raw  string
		want string // the error, or "" for none
	}{
		{"a registry record", string(testFile(t, "refused/not-openapi.yaml")), notOpenAPI},
		{"JSON without the fields", `{"info": {"title": "x"}}`, notOpenAPI},
		{"an empty file", "", notOpenAPI},
		{"white space only", "  \n  \n", notOpenAPI},
		{"a tab where YAML takes none", " \n\t", "the file is not valid YAML: yaml: line 2: found character that cannot start any token"},
		{"a YAML scalar", "hello", notOpenAPI},
		{"a JSON list", `[{"openapi": "3.0.0"}]`, notOpenAPI},
		{"broken JSON", `{"openapi": `, "the file is not valid JSON: unexpected end of JSON input"},
		{"JSON with text after it", `{"openapi": "3.0.0"} x`, "the file is not valid JSON: invalid character 'x' after top-level value"},
		{"broken YAML", "openapi: [3.0\ninfo: {", "the file is not valid YAML: yaml: line 1: did not find expected ',' or ']'"},
		{"JSON values at the limit", padded(RouteLimits.Values), ""},
		{"JSON values one over the limit", padded(RouteLimits.Values + 1), values},
		{"JSON of many empty lists", emptyLists(RouteLimits.Values), values},
		{"JSON depth at the limit", nested(RouteLimits.Depth), ""},
		{"JSON depth one over the limit", nested(RouteLimits.Depth + 1), depth},
		{"JSON nested 10,000 deep", nested(10_000), depth},
		{"YAML marks at the limit", yamlAt(RouteLimits.Values / 2), ""},
		{"YAML marks one over the limit", yamlAt(RouteLimits.Values/2 + 1), marks},
		{"YAML values one over the limit", asYAML(padded(RouteLimits.Values + 1)), marks},
		{"YAML of many empty lists", asYAML(emptyLists(RouteLimits.Values)), marks},
		{"YAML aliases that unfold to a billion values, shared and not copied", string(testFile(t, "refused/alias-bomb.yaml")), ""},
		{"YAML of keys without values just under the marks", "#\n{" + strings.Repeat("a,", RouteLimits.Values-3) + "a}", marks},
		{"YAML of explicit keys on carriage returns", strings.Repeat("?\r", (1<<20)/2), marks},
		{"YAML depth at the limit", asYAML(nested(RouteLimits.Depth)), ""},
		{"YAML depth one over the limit", asYAML(nested(RouteLimits.Depth + 1)), depth},
		{"YAML aliases nested at the limit", aliasDepth(RouteLimits.Depth), ""},
		{"YAML aliases nested one over the limit", aliasDepth(RouteLimits.Depth + 1), depth},
		{"a YAML alias inside the node it names", string(testFile(t, "refused/alias-self.yaml")), depth},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := Read([]byte(row.raw), RouteLimits, "")
			switch {
			case row.want == "" && err != nil:
				t.Fatalf("Read refused: %v", err)
			case row.want != "" && (err == nil || err.Error() != row.want):
				t.Fatalf("Read = %v, want %q", err, row.want)
			}
		})
	}
}

// TestLimits pins the two sets of limits: those of a file that reaches
// strazad over a route, and the wider ones of a file the operator reads on
// their own machine.
func TestLimits(t *testing.T) {
	t.Parallel()
	if RouteLimits != (Limits{Values: 200_000, Depth: 64}) {
		t.Errorf("RouteLimits = %+v", RouteLimits)
	}
	if LocalLimits != (Limits{Values: 20_000_000, Depth: 64}) {
		t.Errorf("LocalLimits = %+v", LocalLimits)
	}
	// The local limits take what the route refuses.
	if _, err := Read([]byte(padded(RouteLimits.Values+1)), LocalLimits, ""); err != nil {
		t.Errorf("LocalLimits refused %d values: %v", RouteLimits.Values+1, err)
	}
}

// TestCauseCut pins that the cause of a parse error is cut to 300 bytes,
// at a character boundary.
func TestCauseCut(t *testing.T) {
	t.Parallel()
	rows := []struct {
		in   string
		want int
	}{
		{strings.Repeat("a", 300), 300},
		{strings.Repeat("a", 301), 300},
		{strings.Repeat("a", 299) + "é", 299},
		{"short", 5},
	}
	for _, row := range rows {
		if got := cause(fmt.Errorf("%s", row.in)); len(got) != row.want {
			t.Errorf("cause of %d bytes = %d bytes, want %d", len(row.in), len(got), row.want)
		}
	}
}

// TestReadName pins the server name Read takes: the one passed, or the one
// the title gives, and the tool names shortened beside it. A name passed
// that the manifest's rule refuses is refused before the file is read.
func TestReadName(t *testing.T) {
	t.Parallel()
	full := "drives.items.workbook.worksheets.ListWorksheetsOfTheWorkbookInTheDriveItem"
	const refused = "the server name is not valid. A name is 1 to 64 lower-case letters, digits and hyphens, and it starts and ends with a letter or a digit"
	notOpenAPI := []byte("name: x\n")
	rows := []struct {
		name string
		raw  []byte
		// with is the name passed, wantName the Document's, and tool the
		// first tool's name, or "" when the row does not look at it.
		with, wantName, tool, err string
	}{
		{"the title's name", testFile(t, "long-name.yaml"), "", "long", full[:51] + "_" + sha6(full), ""},
		// A name of 19 characters leaves 62-19 = 43 for a tool name.
		{"a name passed", testFile(t, "long-name.yaml"), "graph-a-longer-name", "graph-a-longer-name", full[:36] + "_" + sha6(full), ""},
		{"a title that gives none", testFile(t, "no-title.yaml"), "", "", "aRatherLongOperationNameForTheStatusOfTheService", ""},
		{"a name passed beside such a title", testFile(t, "no-title.yaml"), "status", "status", "aRatherLongOperationNameForTheStatusOfTheService", ""},
		{"a name of 64 characters", testFile(t, "select.yaml"), strings.Repeat("a", 64), strings.Repeat("a", 64), "", ""},
		{"a name of 65 characters", testFile(t, "select.yaml"), strings.Repeat("a", 65), "", "", refused},
		{"a name of 20,000 bytes", testFile(t, "select.yaml"), strings.Repeat("a", 20_000), "", "", refused},
		{"a name with an upper-case letter", testFile(t, "select.yaml"), "Billing", "", "", refused},
		{"a name that ends in a hyphen", testFile(t, "select.yaml"), "billing-", "", "", refused},
		{"a name refused before the file", notOpenAPI, "Billing", "", "", refused},
	}
	for _, row := range rows {
		d, err := Read(row.raw, RouteLimits, row.with)
		switch {
		case row.err != "" && (err == nil || err.Error() != row.err || d != nil):
			t.Errorf("%s: %v and %v, want the refusal %q", row.name, d, err, row.err)
		case row.err != "":
		case err != nil:
			t.Errorf("%s: %v", row.name, err)
		case d.Name != row.wantName || row.tool != "" && d.Tools[0].Rest.Name != row.tool:
			t.Errorf("%s: name %q, tools %+v, want %q and %q", row.name, d.Name, d.Tools, row.wantName, row.tool)
		}
	}
}

// TestServerName pins how the server name comes from the title.
func TestServerName(t *testing.T) {
	t.Parallel()
	rows := []struct{ title, want string }{
		{"GitHub v3 REST API", "github-v3-rest-api"},
		{"  Microsoft Graph v1.0 ", "microsoft-graph-v1-0"},
		{"Ünïcode Straße", "n-code-stra-e"},
		{"---", ""},
		{"", ""},
		{strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{strings.Repeat("a", 65), ""},
	}
	for _, row := range rows {
		if got := serverName(row.title); got != row.want {
			t.Errorf("serverName(%q) = %q, want %q", row.title, got, row.want)
		}
	}
}
