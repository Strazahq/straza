package manager

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

// The document of a tool that sends a file to an address that the API handed
// out (SPEC.md section 9.8).

const (
	// reserveTool hands out the address of an upload.
	reserveTool = "{name: reserve, access: write, description: Reserves an upload., request: {method: POST, path: /uploads}, body: {type: object}}"
	// goodAddress is the request.address of a tool that breaks no rule.
	goodAddress = "{hosts: ['*.blobstore.example.net'], from: {reserve: 'data.uploadOperations[].url'}}"
	noPlace     = ", which is no place in a JSON answer. Write at most 10 names from the outside in, with dots between them and [] after a list, such as data.items[].url"
	noSource    = ", which is not a tool of this server with a request.path. Name the tool whose answer holds the address"
)

// addressTool answers the tool send with the request.address address, whose
// request also holds more, such as a path, and which ends in rest.
func addressTool(method, enc, address, more, rest string) string {
	return "{name: send, access: write, description: Sends a file., request: {method: " + method + ", encoding: " + enc + ", address: " + address + more + "}" + rest + "}"
}

// sendTool answers the tool send with address and a raw file.
func sendTool(address string) string {
	return addressTool("PUT", "raw", address, "", ", body: "+fileString)
}

// hostsAddress answers a request.address with hosts, a YAML list.
func hostsAddress(hosts string) string {
	return "{hosts: " + hosts + ", from: {reserve: url}}"
}

// TestRestAddressRules pins each rule of request.address with the sentence
// that refuses a document which breaks it, that what stands at the edge of a
// rule passes, and that the compiler refuses the same document without words.
func TestRestAddressRules(t *testing.T) {
	t.Parallel()
	place := func(p string) string {
		return "{hosts: [a.example.com], from: {reserve: " + fmt.Sprintf("%q", p) + "}}"
	}
	badPlace := func(shown string) []string {
		return []string{"the tool send looks for the address in the answer of reserve at " + shown + noPlace}
	}
	badHost := func(shown string) []string {
		return []string{"the tool send lists the host " + shown + ", which is not a host name. Write it in lower case without scheme, port or path, such as uploads.example.com, or with *. in front for every host below a name"}
	}
	form := "{type: object, properties: {file: " + fileString + ", key: {type: string}}}"
	sources := func(n int) (string, []string) {
		var from, ts []string
		for i := range n {
			name := fmt.Sprintf("r%02d", i)
			from = append(from, name+": url")
			ts = append(ts, strings.Replace(reserveTool, "name: reserve", "name: "+name, 1))
		}
		return "{hosts: [a.example.com], from: {" + strings.Join(from, ", ") + "}}", ts
	}
	from16, tools16 := sources(16)
	from17, tools17 := sources(17)
	eight := "a.a.example, a.b.example, a.c.example, a.d.example, a.e.example, a.f.example, a.g.example, a.h.example"
	big := strings.Replace(reserveTool, "body:", "maxResponseBytes: 1048577, body:", 1)
	// JSON Schema cannot compare one part of a document with another.
	parserOnly := []string{"the API's own host", "the API's own host below a wildcard", "a source that does not exist", "itself as the source",
		"a source with an address of its own", "a source with a larger answer"}
	for _, tc := range []struct {
		name  string
		tools []string
		want  []string // the problems, none for a document that is taken
	}{
		{"a wildcard and a place in a list", []string{sendTool(goodAddress), reserveTool}, nil},
		{"POST with a form", []string{reserveTool, addressTool("POST", "multipart", goodAddress, "", ", body: "+form)}, nil},
		{"header parameters", []string{reserveTool, addressTool("PUT", "raw", goodAddress, "",
			", params: {blobType: {in: header, name: x-ms-blob-type, type: string, fixed: BlockBlob}, md5: {in: header, name: Content-MD5, type: string}}, body: "+fileString)}, nil},
		{"eight hosts", []string{sendTool(hostsAddress("[" + eight + "]")), reserveTool}, nil},
		{"16 sources", append(slices.Clone(tools16), sendTool(from16)), nil},
		{"a source with the largest answer", []string{sendTool(goodAddress), strings.Replace(big, "1048577", "1048576", 1)}, nil},
		{"an answer that is a list", []string{sendTool(place("[]")), reserveTool}, nil},
		{"an answer that is a list of objects", []string{sendTool(place("[].a[][].b c")), reserveTool}, nil},
		{"ten steps", []string{sendTool(place("a.b.c.d.e.f.g.h.i.j")), reserveTool}, nil},
		{"a place of 256 bytes", []string{sendTool(place(strings.Repeat("a", 256))), reserveTool}, nil},
		{"a parameter named address of a tool with a path", []string{reserveTool,
			"{name: find, access: read, description: d, request: {method: GET, path: /find}, params: {address: {in: query, type: string}}}"}, nil},

		{"a path beside the address", []string{addressTool("PUT", "raw", goodAddress, ", path: /x", ", body: "+fileString), reserveTool}, []string{
			"the tool send has both request.path and request.address. Keep path for a request to the API, or address for one to an address that the API hands out"}},
		{"neither", []string{"{name: send, access: write, description: d, request: {method: PUT, encoding: raw}, body: " + fileString + "}"}, []string{
			"the tool send has no request.path. Write the path below runtime.rest.baseUrl, starting with /, such as /repos/{owner}/{repo}"}},
		{"no hosts", []string{sendTool("{from: {reserve: url}}"), reserveTool}, []string{
			"the tool send has a request.address without hosts. List the hosts at which the API hands out addresses, such as uploads.example.com or *.blobstore.apple.com"}},
		{"an empty list of hosts", []string{sendTool(hostsAddress("[]")), reserveTool}, []string{
			"the tool send has a request.address without hosts. List the hosts at which the API hands out addresses, such as uploads.example.com or *.blobstore.apple.com"}},
		{"nine hosts", []string{sendTool(hostsAddress("[" + eight + ", a.i.example]")), reserveTool}, []string{
			"the tool send lists 9 hosts, and the limit is 8. Keep the ones the API hands out"}},
		{"a host in upper case", []string{sendTool(hostsAddress("[Up.example.com]")), reserveTool}, badHost(`"Up.example.com"`)},
		{"a host with a scheme", []string{sendTool(hostsAddress("['https://up.example.com']")), reserveTool}, badHost(`"https://up.example.com"`)},
		{"a host of one label", []string{sendTool(hostsAddress("[localhost]")), reserveTool}, badHost(`"localhost"`)},
		{"a wildcard over one label", []string{sendTool(hostsAddress("['*.net']")), reserveTool}, badHost(`"*.net"`)},
		{"an address in digits", []string{sendTool(hostsAddress("[127.0.0.1]")), reserveTool}, badHost(`"127.0.0.1"`)},
		{"an empty host", []string{sendTool(hostsAddress("['']")), reserveTool}, badHost(`""`)},
		{"a long host", []string{sendTool(hostsAddress("[" + strings.Repeat("a", 70) + "]")), reserveTool}, badHost(`"` + strings.Repeat("a", 61) + `"...`)},
		{"a host twice", []string{sendTool(hostsAddress("[a.example.com, '*.example.net', a.example.com]")), reserveTool}, []string{
			"the tool send lists the host a.example.com twice. Keep one"}},
		{"the API's own host", []string{sendTool(hostsAddress("[a.example.com, api.example.com]")), reserveTool}, []string{
			"the tool send sends files to api.example.com, where the API itself answers. Straza sends no credential to an address, so give this tool a path instead"}},
		{"the API's own host below a wildcard", []string{sendTool(hostsAddress("['*.example.com']")), reserveTool}, []string{
			"the tool send sends files to *.example.com, where the API itself answers. Straza sends no credential to an address, so give this tool a path instead"}},
		{"PATCH", []string{addressTool("PATCH", "raw", goodAddress, "", ", body: "+fileString), reserveTool}, []string{
			"the tool send sends a file to an address with PATCH. Use PUT or POST"}},
		{"DELETE", []string{addressTool("DELETE", "raw", goodAddress, "", ", body: "+fileString), reserveTool}, []string{
			"the tool send sends a file to an address with DELETE. Use PUT or POST", onlyReadsOf("send")}},
		{"no file", []string{addressTool("POST", "json", goodAddress, "", ", body: {type: object}"), reserveTool}, []string{
			"the tool send sends to an address and marks no file. An address is for files only, so mark one with x-straza-file"}},
		{"no body", []string{"{name: send, access: write, description: d, request: {method: PUT, address: " + goodAddress + "}}", reserveTool}, []string{
			"the tool send sends to an address and marks no file. An address is for files only, so mark one with x-straza-file"}},
		{"json", []string{addressTool("POST", "json", goodAddress, "", ", body: "+form), reserveTool}, []string{
			"the tool send sends a file to an address with the encoding json. Use raw or multipart"}},
		{"no encoding", []string{"{name: send, access: write, description: d, request: {method: PUT, address: " + goodAddress + "}, body: " + form + "}", reserveTool}, []string{
			"the tool send sends a file to an address with the encoding json. Use raw or multipart"}},
		{"related", []string{addressTool("POST", "related", goodAddress, "", ", body: {type: object, properties: {a: {type: object}, b: "+fileString+"}}"), reserveTool}, []string{
			"the tool send sends a file to an address with the encoding related. Use raw or multipart"}},
		{"access read", []string{strings.Replace(sendTool(goodAddress), "access: write", "access: read", 1), reserveTool}, []string{
			"the tool send is marked read and sends PUT, which changes data. Mark it write or destructive, or send GET or POST for a call that only reads", onlyReadsOf("send")}},
		{"a query parameter", []string{addressTool("PUT", "raw", goodAddress, "", ", params: {part: {in: query, type: integer}}, body: "+fileString), reserveTool}, []string{
			"the tool send has the parameter part in the query, and Straza sends an address as the API gave it. Keep only header parameters"}},
		{"a path parameter", []string{addressTool("PUT", "raw", goodAddress, "", ", params: {id: {in: path, type: string, required: true}}, body: "+fileString), reserveTool}, []string{
			"the tool send has the parameter id in the path, and Straza sends an address as the API gave it. Keep only header parameters"}},
		{"a parameter named address", []string{addressTool("PUT", "raw", goodAddress, "", ", params: {address: {in: header, name: x-address, type: string}}, body: "+fileString), reserveTool}, []string{
			"the tool send has a parameter named address, which it takes already. Rename the parameter"}},

		{"no from", []string{sendTool("{hosts: [a.example.com]}"), reserveTool}, []string{
			"the tool send has a request.address without from. Name the tools whose answers hold the address and where it stands there, such as upload_reserve: data.uploadUrl"}},
		{"an empty from", []string{sendTool("{hosts: [a.example.com], from: {}}"), reserveTool}, []string{
			"the tool send has a request.address without from. Name the tools whose answers hold the address and where it stands there, such as upload_reserve: data.uploadUrl"}},
		{"17 sources", append(slices.Clone(tools17), sendTool(from17)), []string{
			"the tool send takes addresses from 17 tools, and the limit is 16. Keep the ones it needs"}},
		{"a source that does not exist", []string{sendTool("{hosts: [a.example.com], from: {gone: url}}"), reserveTool}, []string{
			"the tool send takes its address from gone" + noSource}},
		{"itself as the source", []string{sendTool("{hosts: [a.example.com], from: {send: url}}")}, []string{"the tool send takes its address from send" + noSource}},
		{"a source with an address of its own", []string{sendTool("{hosts: [a.example.com], from: {other: url}}"), reserveTool,
			strings.Replace(sendTool(goodAddress), "name: send", "name: other", 1)}, []string{"the tool send takes its address from other" + noSource}},
		{"a source whose name is a sentence", []string{sendTool("{hosts: [a.example.com], from: {'gone. Tick it': url}}"), reserveTool}, []string{
			`the tool send takes its address from "gone. Tick it"` + noSource}},
		{"a source with a larger answer", []string{sendTool(goodAddress), big}, []string{
			"the tool reserve hands out addresses for send and has maxResponseBytes 1048577. Keep it at 1048576 or below, because Straza reads the whole answer for the address"}},
		{"an empty place", []string{sendTool(place("")), reserveTool}, badPlace(`""`)},
		{"an empty step", []string{sendTool(place("a..b")), reserveTool}, badPlace(`"a..b"`)},
		{"a dot at the end", []string{sendTool(place("a.")), reserveTool}, badPlace(`"a."`)},
		{"a list without a name inside", []string{sendTool(place("a.[].b")), reserveTool}, badPlace(`"a.[].b"`)},
		{"two lists in front", []string{sendTool(place("[][].b")), reserveTool}, badPlace(`"[][].b"`)},
		{"an index", []string{sendTool(place("a[0].b")), reserveTool}, badPlace(`"a[0].b"`)},
		{"text behind the brackets", []string{sendTool(place("a[]b")), reserveTool}, badPlace(`"a[]b"`)},
		{"an open bracket", []string{sendTool(place("a[")), reserveTool}, badPlace(`"a["`)},
		{"a closing bracket", []string{sendTool(place("a]")), reserveTool}, badPlace(`"a]"`)},
		{"eleven steps", []string{sendTool(place("a.b.c.d.e.f.g.h.i.j.k")), reserveTool}, badPlace(`"a.b.c.d.e.f.g.h.i.j.k"`)},
		{"a place of 257 bytes", []string{sendTool(place(strings.Repeat("a", 257))), reserveTool}, badPlace(`"` + strings.Repeat("a", 61) + `"...`)},
		{"a line break in a name", []string{sendTool(place("a\nb")), reserveTool}, badPlace(`"a\nb"`)},
		{"a character nobody sees", []string{sendTool(place("a\u200bb")), reserveTool}, badPlace(`"a\u200bb"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := restTools(tc.tools...)
			if want := len(tc.want) == 0 || slices.Contains(parserOnly, tc.name); schemaTakes(t, doc) != want {
				t.Errorf("the schema takes the document = %v, want %v", !want, want)
			}
			m, err := Parse([]byte(doc))
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("the document is refused: %v", err)
				}
				if _, err := compileRest("api", m.Straza.Runtime.Rest); err != nil {
					t.Errorf("the document parses and does not compile: %v", err)
				}
				return
			}
			if want := `manifest: invalid App "api": ` + strings.Join(tc.want, "; "); err == nil || err.Error() != want {
				t.Errorf("Parse answered\n%v\nwant\n%s", err, want)
			}
			if _, err := compileRest("api", storedRest(t, tc.tools...)); err == nil {
				t.Error("the compiler takes the document as it is stored")
			}
		})
	}
}

// onlyReadsOf is onlyReads for another tool.
func onlyReadsOf(tool string) string { return strings.Replace(onlyReads, "items_set", tool, 1) }

// storedRest answers the rest block of the tools ts as a store would hold it
// that no parser checked.
func storedRest(t *testing.T, ts ...string) *RestSpec {
	t.Helper()
	var spec struct {
		Straza struct {
			Runtime struct {
				Rest *restSpec `yaml:"rest"`
			} `yaml:"runtime"`
		} `yaml:"straza"`
	}
	if err := yaml.Unmarshal([]byte(restTools(ts...)), &spec); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec.Straza.Runtime.Rest)
	if err != nil {
		t.Fatal(err)
	}
	var out RestSpec
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

// TestRestAddressOnAnOlderStrazad pins that a strazad which does not know
// request.address, and so finds neither a path nor an address, starts no such
// server.
func TestRestAddressOnAnOlderStrazad(t *testing.T) {
	t.Parallel()
	spec := storedRest(t, sendTool(goodAddress), reserveTool)
	if _, err := compileRest("api", spec); err != nil {
		t.Fatalf("the document does not compile here: %v", err)
	}
	spec.Tools[0].Request.Address = nil
	const want = "the document of api cannot be run, because the tool send cannot be compiled. Publish the server's document again"
	if _, err := compileRest("api", spec); err == nil || err.Error() != want {
		t.Errorf("without the member compileRest answers %v, want %q", err, want)
	}
}

// TestRestAddressAnnounced pins what the agent reads of a tool with an
// address: the required argument address, which names the tools and the places
// it comes from, and nothing else that a tool with a path does not have.
func TestRestAddressAnnounced(t *testing.T) {
	t.Parallel()
	plans := restCompiled(t, restTools(reserveTool, strings.Replace(reserveTool, "name: reserve", "name: attach", 1),
		addressTool("PUT", "raw", "{hosts: [a.example.com], from: {reserve: 'data.ops[].url', attach: url}}", "",
			", params: {kind: {in: header, name: x-kind, type: string}}, body: {type: string, description: The file., "+pngMark+"}")))
	i := slices.IndexFunc(plans.tools, func(tool *mcp.Tool) bool { return tool.Name == "send" })
	schema := maps.Clone(plans.tools[i].InputSchema.(map[string]any))
	const want = `{"additionalProperties":false,"properties":{"address":{"description":"The upload address from the answer of attach (url) or reserve (data.ops[].url). Copy it whole, with the part after #. ` +
		`Straza sends the file there without the server's credential.","type":"string"},` +
		`"body":{"description":"The file. Give the path of a file in the folder you work in. Straza sends the file itself. Allowed: image/png, at most 1 MB.","type":"string","x-straza-file":{"maxBytes":1048576,"types":["image/png"]}},` +
		`"kind":{"type":"string"}},"required":["address","body"],"type":"object"}`
	if got := asJSON(t, schema); got != want {
		t.Errorf("the schema is\n%s\nwant\n%s", got, want)
	}
}
