package openapi

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/manager"
)

// allocated answers the bytes f allocates. The callers run serially, so no
// other test allocates meanwhile.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// readOK answers the Document of raw and fails the test when Read refuses
// it.
func readOK(t *testing.T, raw string) *Document {
	t.Helper()
	d, err := Read([]byte(raw), RouteLimits, "n")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestServersBounded pins that server addresses cannot grow the Document:
// a Swagger 2 host times many schemes, and an OpenAPI 3 address that an
// alias repeats, each stay under eight times the file in JSON. An alias
// that unfolds to more bytes than the file may hold values is refused.
func TestServersBounded(t *testing.T) {
	t.Parallel()
	swagger := func(host, schemes int) string {
		return `{"swagger":"2.0","info":{"title":"S","version":"1"},"host":"` + strings.Repeat("h", host) +
			`","schemes":[` + strings.TrimSuffix(strings.Repeat(`"a",`, schemes), ",") + `],"paths":{}}`
	}
	alias := func(size, times int) string {
		return "openapi: 3.0.3\ninfo: {title: S, version: '1'}\npaths: {}\nx-s: &s {url: \"https://" + strings.Repeat("h", size) + "\"}\nservers: [" +
			strings.TrimSuffix(strings.Repeat("*s,", times), ",") + "]\n"
	}
	rows := []struct {
		name, raw, err string
	}{
		{"a host of 5,000 bytes and 5,000 schemes", swagger(5_000, 5_000), ""},
		{"a host of 4,000 bytes and 2,000 schemes", swagger(4_000, 2_000), ""},
		{"an address of 2,000 bytes, 50 times", alias(2_000, 50), ""},
		{"an address of 20,000 bytes, 1,000 times", alias(20_000, 1_000), ""},
	}
	for _, row := range rows {
		d, err := Read([]byte(row.raw), RouteLimits, "n")
		switch {
		case fmt.Sprint(err) != row.err && (err != nil || row.err != ""):
			t.Errorf("%s: %v, want %q", row.name, err, row.err)
		case err == nil && len(jsonOf(t, d)) > 8*len(row.raw):
			t.Errorf("%s: a file of %d bytes answers %d bytes, %d servers", row.name, len(row.raw), len(jsonOf(t, d)), len(d.Servers))
		}
	}
}

// TestServerAddresses pins the addresses Read keeps: the distinct schemes
// of a Swagger 2 file among http, https, ws and wss, none for a host that
// holds a path, user, query or fragment or a basePath without a leading
// slash, at most 16, and none longer than 2,048 bytes.
func TestServerAddresses(t *testing.T) {
	t.Parallel()
	swagger := func(host, base, schemes string) string {
		return `{"swagger":"2.0","info":{"title":"S","version":"1"},"host":"` + host + `","basePath":"` + base + `"` + schemes + `,"paths":{}}`
	}
	servers := func(urls ...string) string {
		var list []string
		for _, u := range urls {
			list = append(list, `{"url":"`+u+`"}`)
		}
		return `{"openapi":"3.0.3","info":{"title":"S","version":"1"},"servers":[` + strings.Join(list, ",") + `],"paths":{}}`
	}
	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf("https://s%d.example.com", i)
	}
	long := "https://example.com/" + strings.Repeat("p", 2048-len("https://example.com/"))
	rows := []struct {
		name, raw string
		servers   []string
		base      string
	}{
		{"distinct schemes of four", swagger("api.example.com", "/v1", `,"schemes":["https","http","https","ftp","wss","ws"]`),
			[]string{"https://api.example.com/v1", "http://api.example.com/v1", "wss://api.example.com/v1", "ws://api.example.com/v1"}, ""},
		{"no schemes is https", swagger("api.example.com", "/v1", ""), []string{"https://api.example.com/v1"}, "https://api.example.com/v1"},
		{"no scheme of the four", swagger("api.example.com", "/v1", `,"schemes":["ftp"]`), nil, ""},
		{"a host with a path", swagger("api.example.com/x", "/v1", ""), nil, ""},
		{"a host with a user", swagger("me@api.example.com", "/v1", ""), nil, ""},
		{"a host with a query", swagger("api.example.com?x", "/v1", ""), nil, ""},
		{"a host with a fragment", swagger("api.example.com#x", "/v1", ""), nil, ""},
		{"a basePath without a slash", swagger("api.example.com", "v1", ""), nil, ""},
		{"an empty basePath", swagger("api.example.com", "", ""), []string{"https://api.example.com"}, "https://api.example.com"},
		{"17 addresses", servers(many...), many[:16], ""},
		{"an address of 2,048 bytes", servers(long), []string{long}, long},
		{"an address of 2,049 bytes beside one", servers(long+"p", "https://api.example.com"), []string{"https://api.example.com"}, ""},
		{"a first address of 2,128 bytes beside one", servers("https://primary.example.com/"+strings.Repeat("p", 2100), "https://other.example.net"), []string{"https://other.example.net"}, ""},
	}
	for _, row := range rows {
		d := readOK(t, row.raw)
		if !reflect.DeepEqual(d.Servers, row.servers) || d.BaseURL != row.base {
			t.Errorf("%s: servers %.200q and base %.80q, want %.200q and %.80q", row.name, d.Servers, d.BaseURL, row.servers, row.base)
		}
	}
	for name, row := range map[string]struct {
		raw  string
		want string
	}{
		"17 addresses":                      {servers(many...), "the file names a server address Straza does not take, so Straza cannot choose the base address"},
		"an address dropped for its length": {servers(long+"p", "https://api.example.com"), "the file names a server address Straza does not take, so Straza cannot choose the base address"},
	} {
		if _, err := readOK(t, row.raw).Manifest(nil, nil, ""); err == nil || err.Error() != row.want {
			t.Errorf("Manifest of %s = %v, want %q", name, err, row.want)
		}
	}
}

// TestAllOfMergeLinear pins that an allOf of many members merges in time
// and memory that grow with the file, not with its square.
func TestAllOfMergeLinear(t *testing.T) {
	const n = 5_000
	members := make([]string, n)
	for i := range members {
		members[i] = fmt.Sprintf(`{"properties":{"p%d":{}}}`, i)
	}
	raw := `{"openapi":"3.0.3","info":{"title":"Q","version":"1"},"servers":[{"url":"https://a.example"}],"paths":{"/a":{"post":{"summary":"x",` +
		`"requestBody":{"content":{"application/json":{"schema":{"allOf":[` + strings.Join(members, ",") + `]}}}}}}}}`
	alloc := allocated(func() { readOK(t, raw) })
	if alloc > uint64(200*len(raw)) {
		t.Errorf("a file of %d bytes allocated %d MB (%dx its size)", len(raw), alloc>>20, alloc/uint64(len(raw)))
	}
}

// TestYAMLValuesCountedBeforeTheTree pins that a YAML file with more values
// than the limit is refused from its bytes, before yaml builds a node tree.
func TestYAMLValuesCountedBeforeTheTree(t *testing.T) {
	raw := []byte("{" + strings.Repeat("a,", (1<<20)/2-2) + "a}")
	var err error
	alloc := allocated(func() { _, err = Read(raw, RouteLimits, "y") })
	if err == nil || err.Error() != errValues(RouteLimits).Error() {
		t.Errorf("Read = %v, want the refusal of too many values", err)
	}
	if alloc > uint64(len(raw)) {
		t.Errorf("a refused YAML file of %d bytes allocated %d bytes", len(raw), alloc)
	}
}

// TestSharedSchemaConvertedOnce pins that a schema many operations name is
// converted once, also when each of them ends as left out.
func TestSharedSchemaConvertedOnce(t *testing.T) {
	const paths, props = 400, 2_000
	var p, s strings.Builder
	for i := range paths {
		fmt.Fprintf(&p, `"/p%d":{"$ref":"#/x-item"},`, i)
	}
	for i := range props {
		fmt.Fprintf(&s, `"q%d":{},`, i)
	}
	op := `{"summary":"x","requestBody":{"$ref":"#/x-rb"}}`
	raw := `{"openapi":"3.0.3","info":{"title":"R","version":"1"},"servers":[{"url":"https://a.example"}],` +
		`"x-item":{"get":` + op + `,"put":` + op + `,"post":` + op + `,"delete":` + op + `,"patch":` + op + `},` +
		`"x-rb":{"content":{"application/json":{"schema":{"additionalProperties":{"properties":{` + strings.TrimSuffix(s.String(), ",") + `}},"not":{}}}}},` +
		`"paths":{` + strings.TrimSuffix(p.String(), ",") + `}}`
	alloc := allocated(func() { readOK(t, raw) })
	if alloc > uint64(200*len(raw)) {
		t.Errorf("a file of %d bytes allocated %d MB (%dx its size)", len(raw), alloc>>20, alloc/uint64(len(raw)))
	}
}

// TestAnswerBoundedInJSON pins that the budget counts a text at the length
// JSON writes it, so texts of <, which JSON writes as six bytes, that many
// operations name keep the Document under eight times the file.
func TestAnswerBoundedInJSON(t *testing.T) {
	t.Parallel()
	var enumOps, descOps []string
	for i := range 200 {
		enumOps = append(enumOps, fmt.Sprintf(`"/p%d":{"get":{"summary":"x","parameters":[{"name":"q","in":"query","schema":{"$ref":"#/components/schemas/S"}}]}}`, i))
	}
	for i := range 1000 {
		descOps = append(descOps, fmt.Sprintf(`"/p%d":{"post":{"description":"d","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}`, i))
	}
	enum := make([]string, 40)
	for i := range enum {
		enum[i] = `"` + strings.Repeat("<", 250) + fmt.Sprint(i) + `"`
	}
	for name, raw := range map[string]string{
		"an enum of <": `{"openapi":"3.0.3","info":{"title":"E","version":"1"},"servers":[{"url":"https://a.example"}],` +
			`"components":{"schemas":{"S":{"type":"string","enum":[` + strings.Join(enum, ",") + `]}}},"paths":{` + strings.Join(enumOps, ",") + `}}`,
		"a description of <": `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"components":{"schemas":{"A":{"type":"object","description":"` + strings.Repeat("<", 1000) +
			`","properties":{"a":{"type":"string"}}}}},"paths":{` + strings.Join(descOps, ",") + `}}`,
	} {
		if d := readOK(t, raw); len(jsonOf(t, d)) > 8*len(raw) {
			t.Errorf("%s: a file of %d bytes answers %d bytes in JSON", name, len(raw), len(jsonOf(t, d)))
		}
	}
}

// TestYAMLKeys pins that a mapping key must be a scalar or an alias of
// one, refused before anything is built from the tree, so a key can neither
// recurse without end, unfold to 2^35 values nor nest past the depth limit.
// An alias counts the values and the bytes of its target each time.
func TestYAMLKeys(t *testing.T) {
	t.Parallel()
	const keySentence = "the file has a key that is a list or a mapping, which an OpenAPI file does not need and Straza does not read"
	var bomb strings.Builder
	bomb.WriteString("openapi: 3.0.0\ninfo: {title: t, version: '1'}\n? &a0 [x,x]\n: 0\n")
	for i := 1; i <= 34; i++ {
		fmt.Fprintf(&bomb, "? &a%d [*a%d,*a%d]\n: 0\n", i, i-1, i-1)
	}
	bomb.WriteString("paths:\n  /a:\n    post:\n      description: d\n      requestBody:\n        content:\n          application/json:\n            schema:\n              type: object\n              properties:\n                p: {type: string, default: *a34}\n")
	deep := strings.Repeat("[", 5000) + strings.Repeat("]", 5000)
	repeated := "openapi: 3.0.0\ninfo: {title: t, version: '1'}\nx-s: &s " + strings.Repeat("s", 300) + "\nx-list: [" + strings.TrimSuffix(strings.Repeat("*s,", 1_000), ",") + "]\npaths: {}\n"
	rows := []struct {
		name, raw, err string
	}{
		{"a key that is an alias of itself", "openapi: 3.0.0\n? &a [*a]\n: 0\nx: *a\n", keySentence},
		{"a key nested 5,000 deep", "openapi: 3.0.0\n? &a " + deep + "\n: 0\nx: *a\n", keySentence},
		{"35 chained key anchors", bomb.String(), keySentence},
		{"a flow list as a key", "openapi: 3.0.0\n[a, b]: 0\n", keySentence},
		{"a mapping as a key", "openapi: 3.0.0\n? {a: b}\n: 0\n", keySentence},
		{"an alias of a list as a key", "openapi: 3.0.0\nx: &l [a]\n*l : 0\n", keySentence},
		{"an alias of a scalar as a key", "openapi: 3.0.0\ninfo: {title: &k t, version: '1'}\npaths: {}\nx: {*k : 0}\n", ""},
		{"an anchor of 300 bytes 1,000 times", repeated, ""},
		{"an anchor of 30 bytes 1,000 times", strings.ReplaceAll(repeated, strings.Repeat("s", 300), strings.Repeat("s", 30)), ""},
	}
	for _, row := range rows {
		done := make(chan error, 1)
		go func() { _, err := Read([]byte(row.raw), RouteLimits, "n"); done <- err }()
		select {
		case err := <-done:
			if got := fmt.Sprint(err); row.err == "" && err != nil || row.err != "" && got != row.err {
				t.Errorf("%s: %v, want %q", row.name, err, row.err)
			}
		case <-time.After(20 * time.Second):
			t.Errorf("%s: Read did not finish in 20 s", row.name)
		}
	}
}

// TestDeepObjectChargedBeforeBuilt pins that the members of a deepObject
// parameter are charged to the budget before their names are built.
func TestDeepObjectChargedBeforeBuilt(t *testing.T) {
	var props []string
	for i := range 4000 {
		props = append(props, fmt.Sprintf(`"m%d":{"type":"string"}`, i))
	}
	raw := `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"https://a.example"}],"paths":{"/a":{"get":{"description":"d","parameters":[{"in":"query","name":"` +
		strings.Repeat("n", 40000) + `","style":"deepObject","schema":{"type":"object","properties":{` + strings.Join(props, ",") + `}}}]}}}}`
	var d *Document
	alloc := allocated(func() { d = readOK(t, raw) })
	if alloc > 1000*uint64(len(raw)) || !d.Incomplete {
		t.Errorf("a file of %d bytes allocated %d bytes, incomplete %v", len(raw), alloc, d.Incomplete)
	}
}

// TestParamEnumChargedBeforeBuilt pins that the enum each parameter copies
// is charged to the budget before it is copied.
func TestParamEnumChargedBeforeBuilt(t *testing.T) {
	var comps, refs []string
	for i := range 2000 {
		comps = append(comps, fmt.Sprintf(`"p%d":{"in":"query","name":"p%d","schema":{"$ref":"#/components/schemas/E"}}`, i, i))
		refs = append(refs, fmt.Sprintf(`{"$ref":"#/components/parameters/p%d"}`, i))
	}
	enum := strings.TrimSuffix(strings.Repeat(`"a",`, 20000), ",")
	raw := `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"components":{"schemas":{"E":{"type":"string","enum":[` + enum + `]}},"parameters":{` +
		strings.Join(comps, ",") + `}},"paths":{"/a":{"get":{"description":"d","parameters":[` + strings.Join(refs, ",") + `]}}}}`
	alloc := allocated(func() { readOK(t, raw) })
	if alloc > 1000*uint64(len(raw)) {
		t.Errorf("a file of %d bytes allocated %d bytes, %d for each byte", len(raw), alloc, alloc/uint64(len(raw)))
	}
}

// TestRequiredUnionLinear pins that two required lists merge in linear
// time, for operation after operation.
func TestRequiredUnionLinear(t *testing.T) {
	file := func(n, ops int) string {
		list := func(p string) string {
			var s []string
			for i := range n {
				s = append(s, fmt.Sprintf(`"%s%d"`, p, i))
			}
			return strings.Join(s, ",")
		}
		var paths []string
		for i := range ops {
			paths = append(paths, fmt.Sprintf(`"/p%d":{"post":{"description":"d","requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"p":{"allOf":[{"$ref":"#/components/schemas/A"},{"$ref":"#/components/schemas/B"}]},"q":{"not":{}}}}}}}}}`, i))
		}
		return `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"components":{"schemas":{"A":{"type":"object","required":[` + list("a") +
			`]},"B":{"type":"object","required":[` + list("b") + `]}}},"paths":{` + strings.Join(paths, ",") + `}}`
	}
	for _, c := range []struct{ n, ops int }{{1000, 50}, {2000, 100}, {4000, 200}} {
		raw := file(c.n, c.ops)
		start := time.Now()
		readOK(t, raw)
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("a file of %d bytes took Read %v", len(raw), took)
		}
	}
}

// TestWorkLimit pins the work counter: operations whose allOf compares
// anew two large schemas that differ only in their last property stop
// Read once the values compared pass 16 times the file, as the bytes
// budget stops it.
func TestWorkLimit(t *testing.T) {
	t.Parallel()
	big := func(last string) string {
		var p []string
		for i := range 1999 {
			p = append(p, fmt.Sprintf(`"q%d":{"type":"string"}`, i))
		}
		return `{"type":"object","properties":{"p":{"type":"object","properties":{` + strings.Join(p, ",") + `,"q999":{"type":"` + last + `"}}}}}`
	}
	var ops []string
	for i := range 1000 {
		ops = append(ops, fmt.Sprintf(`"/p%d":{"post":{"description":"d","requestBody":{"content":{"application/json":{"schema":{"allOf":[{"$ref":"#/x-a"},{"$ref":"#/x-b"}]}}}}}}`, i))
	}
	d := readOK(t, `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"https://a.example"}],"x-a":`+big("string")+`,"x-b":`+big("integer")+
		`,"paths":{`+strings.Join(ops, ",")+`}}`)
	last := d.LeftOut[len(d.LeftOut)-1]
	if !d.Incomplete || last.Reason != reasonBudget || len(d.LeftOut) >= 1000 || d.LeftOut[0].Reason != reasonCombine {
		t.Errorf("%d left out, incomplete %v, the first %.100q, the last %+v", len(d.LeftOut), d.Incomplete, d.LeftOut[0].Reason, last)
	}
}

// TestCredentialParameterByWord pins when a token parameter counts as the
// credential by its description: the word authentication or authorization,
// or auth as a whole word, without regard to case.
func TestCredentialParameterByWord(t *testing.T) {
	t.Parallel()
	rows := []struct {
		description string
		dropped     bool
	}{
		{"The page token of the author list.", false},
		{"The token that authorizes nothing.", false},
		{"The Authentication token.", true},
		{"Sent for authorization.", true},
		{"An AUTH token.", true},
		{"The auth-token of the session.", true},
	}
	for _, row := range rows {
		raw := `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"https://a.example"}],"paths":{"/a":{"get":{"description":"Lists posts.",` +
			`"parameters":[{"in":"query","name":"token","required":true,"description":"` + row.description + `","schema":{"type":"string"}}]}}}}`
		d := readOK(t, raw)
		if _, kept := d.Tools[0].Rest.Params["token"]; kept == row.dropped {
			t.Errorf("%q: the parameter kept %v, notes %v", row.description, kept, d.Tools[0].Notes)
		}
	}
}

// TestTooManyParameters pins that an operation of more than 64 parameters
// is left out with the manifest's own sentence, before any is converted.
func TestTooManyParameters(t *testing.T) {
	t.Parallel()
	var params []string
	tool := manager.RestTool{Name: "many", Access: "read", Description: "Reads many.", Request: manager.RestRequest{Method: "GET", Path: "/a"}, Params: map[string]manager.RestParam{}}
	for i := range 65 {
		params = append(params, fmt.Sprintf(`{"in":"query","name":"q%d","schema":{"type":"string"}}`, i))
		tool.Params[fmt.Sprintf("q%d", i)] = manager.RestParam{In: "query", Type: "string"}
	}
	raw := `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"https://a.example"}],"paths":{"/a":{"get":{"operationId":"many","description":"Reads many.","parameters":[` +
		strings.Join(params, ",") + `]}}}}`
	d := readOK(t, raw)
	want := fmt.Sprintf(reasonRefused, manager.CheckRestTool("n", tool))
	if len(d.Tools) != 0 || len(d.LeftOut) != 1 || d.LeftOut[0].Reason != want {
		t.Errorf("%d tools, left out %+v, want %q", len(d.Tools), d.LeftOut, want)
	}
}

// TestTooManyMembers pins that the members of a deepObject parameter count
// as parameters of the tool: 64 give a tool, and more leave the operation
// out with the manifest's own sentence before a key is derived for any.
// The names differ only in characters a key cannot hold, so every member
// derives one key, and 20,000 of them would take a minute to tell apart.
func TestTooManyMembers(t *testing.T) {
	t.Parallel()
	file := func(n int) string {
		var props []string
		for i := range n {
			props = append(props, fmt.Sprintf(`"%s":{"type":"string"}`, strings.Repeat("!", i/2)+strings.Repeat("@", i%2+1)))
		}
		// The padding gives the file the size its tool is measured against.
		return `{"openapi":"3.0.0","info":{"title":"t","version":"1","x-pad":"` + strings.Repeat("p", 16<<10) + `"},"servers":[{"url":"https://a.example"}],"paths":{"/a":{"get":{"operationId":"many","description":"Reads many.","parameters":[{"in":"query","name":"q","style":"deepObject","schema":{"type":"object","properties":{` +
			strings.Join(props, ",") + `}}}]}}}}`
	}
	if d := readOK(t, file(64)); len(d.Tools) != 1 || len(d.Tools[0].Rest.Params) != 64 {
		t.Fatalf("64 members: %d tools, left out %+v", len(d.Tools), d.LeftOut)
	}
	tool := manager.RestTool{Name: "many", Access: "read", Description: "Reads many.", Request: manager.RestRequest{Method: "GET", Path: "/a"}, Params: map[string]manager.RestParam{}}
	for i := range 65 {
		tool.Params[fmt.Sprintf("q%d", i)] = manager.RestParam{In: "query", Type: "string"}
	}
	want := fmt.Sprintf(reasonRefused, manager.CheckRestTool("n", tool))
	if d := readOK(t, file(65)); len(d.Tools) != 0 || len(d.LeftOut) != 1 || d.LeftOut[0].Reason != want {
		t.Errorf("65 members: %d tools, left out %+v, want %q", len(d.Tools), d.LeftOut, want)
	}
	start := time.Now()
	d := readOK(t, file(1400))
	if took := time.Since(start); took > 5*time.Second || len(d.Tools) != 0 {
		t.Errorf("1,400 members took %v and gave %d tools", took, len(d.Tools))
	}
}

// TestByteOrderMark pins that a JSON file with a UTF-8 byte order mark in
// front is JSON to IsJSON and to Read: its values are counted exactly, so
// a file with more separators than a YAML file may hold is read.
func TestByteOrderMark(t *testing.T) {
	t.Parallel()
	pad := strings.TrimSuffix(strings.Repeat("0,", 150_000), ",")
	raw := "\xEF\xBB\xBF" + `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"x-pad":[` + pad + `],"paths":{"/a":{"get":{"description":"d"}}}}`
	if !IsJSON([]byte(raw)) || !IsJSON([]byte("\xEF\xBB\xBF \n{")) || IsJSON([]byte("\xEF\xBB\xBFopenapi: 3.0.0")) {
		t.Fatal("IsJSON does not look past the byte order mark")
	}
	d, err := Read([]byte(raw), RouteLimits, "n")
	if err != nil || len(d.Tools) != 1 {
		t.Fatalf("Read = %v, %v", d, err)
	}
	if _, err := Read([]byte("\xEF\xBB\xBFopenapi: 3.0.0\ninfo: {title: t, version: \"1\"}\npaths: {}\n"), RouteLimits, "n"); err != nil {
		t.Errorf("a YAML file with the mark: %v", err)
	}
}

// TestYAMLMarksBeforeTheTree pins that the question mark and a lone
// carriage return count among the bytes that start or separate a value, so
// explicit empty keys on carriage returns are refused before yaml builds a
// node for them.
func TestYAMLMarksBeforeTheTree(t *testing.T) {
	for _, unit := range []string{"?\r", "? a\r", "?\u0085", "?\u2028", "?\u2029"} {
		raw := bytes.Repeat([]byte(unit), (1<<20)/len(unit))
		var err error
		alloc := allocated(func() { _, err = Read(raw, RouteLimits, "y") })
		if err == nil || err.Error() != errMarks(RouteLimits).Error() || alloc > uint64(len(raw)) {
			t.Errorf("%q: Read = %v and allocated %d bytes for %d, want the refusal of too many marks before the tree", unit, err, alloc, len(raw))
		}
	}
}

// routeCharge answers what the import route of strazad charges its memory
// budget for a JSON file of n bytes, openapiJSONFixed and
// openapiJSONPerByte there.
func routeCharge(n int) uint64 { return 2332<<10 + 74*uint64(n) }

// TestYAMLKeysCountAsValues pins that a flow mapping of keys without
// values, two nodes for each comma, is refused from its bytes before yaml
// builds its tree, and that keys count as values in the tree: a mapping
// whose marks fit while its keys and values pass the limit is refused too.
func TestYAMLKeysCountAsValues(t *testing.T) {
	raw := []byte("#\n{" + strings.Repeat("a,", RouteLimits.Values-3) + "a}")
	var err error
	if alloc := allocated(func() { _, err = Read(raw, RouteLimits, "y") }); err == nil || err.Error() != errMarks(RouteLimits).Error() || alloc > uint64(len(raw)) {
		t.Errorf("Read = %v and allocated %d bytes for %d, want the refusal of too many marks before the tree", err, alloc, len(raw))
	}
	// Under one key, c commas are c+2 marks and 2c+5 nodes, one past the
	// limit when the marks are at half of it.
	keys := LocalLimits
	keys.Values = 1_000
	under := []byte("x: {" + strings.Repeat("a,", keys.Values/2-2) + "a}")
	if marks := yamlMarks(under); marks != keys.Values/2 {
		t.Fatalf("the file holds %d marks, want %d", marks, keys.Values/2)
	}
	if _, err := Read(under, keys, "y"); err == nil || err.Error() != errValues(keys).Error() {
		t.Errorf("Read of keys that pass the limit in the tree = %v, want the refusal of too many values", err)
	}
}

// TestAliasedBlockReadsWhole pins that a block that 400 operations share
// by alias costs one decoded value, so the file reads to its end.
func TestAliasedBlockReadsWhole(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("openapi: 3.0.3\ninfo: {title: Shared, version: '1'}\nservers: [{url: 'https://api.example.com'}]\nx-errors: &errors\n  '400': {description: " +
		strings.Repeat("Bad request. ", 23) + "}\n  '500': {description: " + strings.Repeat("Server error. ", 22) + "}\npaths:\n")
	for i := range 400 {
		fmt.Fprintf(&b, "  /things%d:\n    get:\n      description: Reads thing %d.\n      responses: *errors\n", i, i)
	}
	if d := readOK(t, b.String()); len(d.Tools) != 400 || d.Incomplete {
		t.Errorf("%d tools, incomplete %v, want 400 and the whole file", len(d.Tools), d.Incomplete)
	}
}

// TestTypeList pins that a type list of more than eight entries is no
// type, answered before the list is walked, and that four parameters of
// every operation that share such a list by alias stay in proportion to
// the file.
func TestTypeList(t *testing.T) {
	list := func(n int) []any {
		l := make([]any, n)
		for i := range l {
			l[i] = "string"
		}
		l[0] = "null"
		return l
	}
	for _, row := range []struct {
		entries    int
		scalar     string
		namesCount int
	}{{2, "string", 2}, {8, "", 8}, {9, "", 0}, {20_000, "", 0}} {
		if got, names := scalarType(list(row.entries)), typeNames(list(row.entries)); got != row.scalar || len(names) != row.namesCount {
			t.Errorf("a type list of %d: scalarType %q and %d names, want %q and %d", row.entries, got, len(names), row.scalar, row.namesCount)
		}
	}
	var b strings.Builder
	b.WriteString("openapi: 3.0.3\ninfo: {title: T, version: '1'}\nservers: [{url: 'https://a.example'}]\n")
	b.WriteString("x-l: &L [" + strings.TrimSuffix(strings.Repeat("a,", 20_000), ",") + "]\nx-s: &S {type: *L}\n")
	b.WriteString("x-p: &P [{in: query, name: q1, schema: *S}, {in: query, name: q2, schema: *S}, {in: query, name: q3, schema: *S}, {in: query, name: q4, schema: *S}]\n")
	b.WriteString("x-op: &O {summary: x, parameters: *P, requestBody: {content: {application/json: {schema: {not: {}}}}}}\n")
	b.WriteString("x-i: &I {get: *O, put: *O, post: *O, delete: *O, patch: *O}\npaths:\n")
	for i := range 2_000 {
		fmt.Fprintf(&b, "  /p%d: *I\n", i)
	}
	raw := b.String()
	start := time.Now()
	if alloc := allocated(func() { readOK(t, raw) }); alloc > uint64(200*len(raw)) || time.Since(start) > 5*time.Second {
		t.Errorf("a file of %d bytes allocated %d MB in %v", len(raw), alloc>>20, time.Since(start))
	}
}

// TestDeepObjectRequired pins that the members of a deepObject parameter
// are looked up in its required list through a set, so 24,000 members
// beside 96,000 required names take time in proportion to them.
func TestDeepObjectRequired(t *testing.T) {
	var props, req []string
	for i := range 24_000 {
		props = append(props, fmt.Sprintf(`"m%d":{}`, i))
		req = append(req, fmt.Sprintf(`"r%d"`, i), fmt.Sprintf(`"s%d"`, i), fmt.Sprintf(`"t%d"`, i), fmt.Sprintf(`"u%d"`, i))
	}
	raw := `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"paths":{"/a":{"get":{"description":"d","parameters":[{"in":"query","name":"q","required":true,"style":"deepObject","schema":{"type":"object","required":[` +
		strings.Join(req, ",") + `],"properties":{` + strings.Join(props, ",") + `}}}]}}}}`
	start := time.Now()
	readOK(t, raw)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("a file of %d bytes took %v", len(raw), took)
	}
}

// TestEnumWorkCounted pins that the members of a deepObject parameter and
// the entries of their enums count as work each time an operation measures
// or copies them, also when the operation is left out afterwards, so the
// reader stops in time that grows with the file.
func TestEnumWorkCounted(t *testing.T) {
	file := func(ops, members, enum int) string {
		var props, paths []string
		for i := range members {
			props = append(props, fmt.Sprintf(`"m%d":{"$ref":"#/components/schemas/E"}`, i))
		}
		for i := range ops {
			paths = append(paths, fmt.Sprintf(`"/p%d":{"post":{"description":"d","parameters":[{"$ref":"#/components/parameters/P"}],"requestBody":{"content":{"application/json":{"schema":{"not":{}}}}}}}`, i))
		}
		e := strings.TrimSuffix(strings.Repeat(`"a",`, enum), ",")
		return `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"components":{"schemas":{"E":{"type":"string","enum":[` + e +
			`]}},"parameters":{"P":{"in":"query","name":"q","style":"deepObject","schema":{"type":"object","properties":{` + strings.Join(props, ",") +
			`}}}}},"paths":{` + strings.Join(paths, ",") + `}}`
	}
	for _, c := range []struct{ ops, members, enum int }{{750, 100, 900}, {1500, 100, 1900}, {3000, 100, 3800}} {
		raw := file(c.ops, c.members, c.enum)
		start := time.Now()
		d := readOK(t, raw)
		if took := time.Since(start); took > 5*time.Second || !d.Incomplete {
			t.Errorf("a file of %d bytes took Read %v, incomplete %v", len(raw), took, d.Incomplete)
		}
	}
}

// TestMergedCopiesCharged pins that the merged copies the memo keeps are
// charged to the budget when they are stored: operations that each merge a
// schema of 60,000 properties and are left out afterwards stop the reader
// before what it holds passes the route's charge for the file, 2,332 KiB
// and 74 bytes for each byte of JSON.
func TestMergedCopiesCharged(t *testing.T) {
	var props, paths []string
	for i := range 60000 {
		props = append(props, fmt.Sprintf(`"a%d":1`, i))
	}
	for i := range 1950 {
		paths = append(paths, fmt.Sprintf(`"/p%d":{"post":{"description":"d","requestBody":{"content":{"application/json":{"schema":{"properties":{"p":{"allOf":[{"$ref":"#/components/schemas/B"},{"properties":{"z":1}}]},"q":{"not":{}}}}}}}}}`, i))
	}
	raw := []byte(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"components":{"schemas":{"B":{"properties":{` + strings.Join(props, ",") + `}}}},"paths":{` + strings.Join(paths, ",") + `}}`)
	v, err := parse(raw, RouteLimits)
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r := newReader(v.(map[string]any), false, len(raw), "n")
	d := &Document{}
	r.operations(d)
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(r)
	live := after.HeapAlloc - min(before.HeapAlloc, after.HeapAlloc)
	if !d.Incomplete || live > routeCharge(len(raw)) {
		t.Errorf("a file of %d bytes leaves %d MiB live in the reader, incomplete %v, want under the route's charge of %d MiB", len(raw), live>>20, d.Incomplete, routeCharge(len(raw))>>20)
	}
}

// TestSharedPathItemOnce pins that what a path item gives its operations,
// its servers and its parameters, is worked out once for the item, and
// that the servers of a shared operation cost no more than a few compares,
// so many paths that name one item stay in proportion to the file.
func TestSharedPathItemOnce(t *testing.T) {
	file := func(paths int, item, op string) string {
		var p strings.Builder
		for i := range paths {
			fmt.Fprintf(&p, `"/p%d":{"$ref":"#/x-item"},`, i)
		}
		return `{"openapi":"3.0.3","info":{"title":"R","version":"1"},"servers":[{"url":"https://a.example"}],"x-p":{"in":"query","name":"q","schema":{"type":"string"}},` +
			`"x-item":{` + item + `"get":` + op + `,"put":` + op + `,"post":` + op + `,"delete":` + op + `,"patch":` + op + `},` +
			`"paths":{` + strings.TrimSuffix(p.String(), ",") + `}}`
	}
	servers := `"servers":[` + strings.TrimSuffix(strings.Repeat(`{"url":"a"},`, 2_000), ",") + `]`
	params := `"parameters":[{"in":"cookie","name":"c"},` + strings.TrimSuffix(strings.Repeat(`{"$ref":"#/x-p"},`, 2_000), ",") + `]`
	for name, raw := range map[string]string{
		"servers of the item, 200 paths":    file(200, servers+",", `{"summary":"x"}`),
		"servers of the item, 400 paths":    file(400, servers+",", `{"summary":"x"}`),
		"parameters of the item, 400 paths": file(400, params+",", `{"summary":"x"}`),
		"servers of a shared operation":     file(400, "", `{"summary":"x",`+servers+`}`),
	} {
		alloc := allocated(func() { readOK(t, raw) })
		if alloc > uint64(200*len(raw)) {
			t.Errorf("%s: a file of %d bytes allocated %d MB (%dx its size)", name, len(raw), alloc>>20, alloc/uint64(len(raw)))
		}
	}
}

// TestStrazaOwnSpec pins that Straza's own API description, a real YAML
// file, reads to its end under both sets of limits.
func TestStrazaOwnSpec(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lim := range []Limits{RouteLimits, LocalLimits} {
		d, err := Read(raw, lim, "straza")
		if err != nil || d.Incomplete || len(d.Tools) == 0 {
			t.Errorf("Read with %+v = %v, incomplete %v", lim, err, d != nil && d.Incomplete)
		}
	}
}
