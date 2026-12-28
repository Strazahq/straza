package server

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/openapi"
)

// TestRestFileFacts pins the files a document's tools take, as the draft
// check reads them: each marked string at its place, in the order of the
// names, with its types and its limit, and none for a tool without a mark.
func TestRestFileFacts(t *testing.T) {
	t.Parallel()
	doc := restDoc("album", "https://api.example.com", petList+
		"        - name: add\n          access: write\n          description: Adds pictures.\n          request: {method: POST, path: /albums}\n"+
		"          body:\n            type: object\n            properties:\n"+
		"              x-straza-file: {type: string}\n"+
		"              pictures:\n                type: array\n                items:\n                  type: object\n                  properties:\n"+
		"                    data: {type: string, x-straza-file: {types: [image/png, image/jpeg], maxBytes: 5000000, as: dataUrl}}\n"+
		"              cover: {type: string, x-straza-file: {types: ['*/*'], maxBytes: 100}}\n"+
		"        - name: put\n          access: write\n          description: Puts a file.\n          request: {method: PUT, path: /raw, encoding: raw}\n"+
		"          body: {type: string, x-straza-file: {types: [application/pdf], maxBytes: 7, sendAs: application/octet-stream}}\n", petStatic)
	got := map[string][]drafts.RestFile{}
	for _, tool := range appFactsOf(t, doc).Tools {
		got[tool.Name] = tool.Files
	}
	want := map[string][]drafts.RestFile{
		"list_pets": nil,
		"add":       {{Field: "body.cover", Types: []string{"*/*"}, MaxBytes: 100}, {Field: "body.pictures[].data", Types: []string{"image/png", "image/jpeg"}, MaxBytes: 5000000}},
		"put":       {{Field: "body", Types: []string{"application/pdf"}, MaxBytes: 7}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("files = %+v, want %+v", got, want)
	}
}

// TestRestAddressFacts pins what the draft check reads of a tool that sends to
// an address: the request words with the hosts, the hosts and the tools that
// hand the address out with its place, each sorted. The key covers the hosts and
// leaves the sources out, and the order in the document changes nothing.
func TestRestAddressFacts(t *testing.T) {
	t.Parallel()
	send := func(hosts, from string) drafts.RestTool {
		t.Helper()
		doc := restDoc("album", "https://api.example.com", petList+
			"        - {name: reserve, access: write, description: Reserves., request: {method: POST, path: /uploads}, body: {type: object}}\n"+
			"        - {name: attach, access: write, description: Reserves., request: {method: POST, path: /files}, body: {type: object}}\n"+
			"        - {name: send, access: write, description: Sends., request: {method: PUT, encoding: raw, address: {hosts: ["+hosts+"], from: {"+from+"}}},"+
			" body: {type: string, x-straza-file: {types: [image/png], maxBytes: 7}}}\n", petStatic)
		tools := appFactsOf(t, doc).Tools
		return tools[len(tools)-1]
	}
	got := send("'*.blob.example', a.example", "reserve: data.url, attach: url")
	want := drafts.RestTool{Name: "send", Access: "write", Request: "PUT an address at *.blob.example or a.example", Key: got.Key,
		Files: []drafts.RestFile{{Field: "body", Types: []string{"image/png"}, MaxBytes: 7}}, Hosts: []string{"*.blob.example", "a.example"}, From: []drafts.RestSource{{Tool: "attach", Place: "url"}, {Tool: "reserve", Place: "data.url"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the tool = %+v\nwant %+v", got, want)
	}
	if again := send("a.example, '*.blob.example'", "attach: url, reserve: data.url"); !reflect.DeepEqual(got, again) {
		t.Errorf("in another order the tool = %+v", again)
	}
	for _, tc := range []struct {
		name, hosts, from string
		sameKey           bool
	}{
		{"another host", "'*.blob.example', b.example", "reserve: data.url, attach: url", false},
		{"a host less", "a.example", "reserve: data.url, attach: url", false},
		{"a source less", "'*.blob.example', a.example", "reserve: data.url", true},
		{"another place", "'*.blob.example', a.example", "reserve: data.uri, attach: url", true},
	} {
		if other := send(tc.hosts, tc.from); (other.Key == got.Key) != tc.sameKey || reflect.DeepEqual(other, got) {
			t.Errorf("%s: %+v", tc.name, other)
		}
	}
}

// TestImportedFilesAreNamed pins that the draft of a server the OpenAPI
// import wrote names the risk of its tools that send files, so nobody
// publishes a mark the import made without reading it.
func TestImportedFilesAreNamed(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "openapi", "testdata", "multipart.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := openapi.Read(raw, openapi.RouteLimits, "petstore")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := d.Manifest(d.Tools, d.LeftOut, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range restRisks(t, restDoc("petstore", "https://api.example.com", petList, ""), string(doc)) {
		if strings.HasPrefix(f.Code, "server.sends-files") {
			got = append(got, f.Sentence, f.Note)
			for _, row := range f.Files {
				got = append(got, row.Tool+" "+strings.Join(row.Types, ", "))
			}
		}
	}
	want := []string{"2 tools send files from the agent's machine to api.example.com.", "Straza does not check what a file is where a tool takes every type.",
		"uploadFile */*", "putFile */*"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("risks = %q, want %q", got, want)
	}
}
