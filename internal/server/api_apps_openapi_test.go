package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/openapi"
)

// The answers of the OpenAPI import route pinned word for word: its 413,
// its two 429s of the memory budget, and its refusal of a server name.
const (
	wantOpenAPITooLargeMsg = "this route reads an OpenAPI file of at most 1 MiB, and this one is larger. Pick the part you need on your machine: strazactl apps import --openapi FILE --tag TAG -o server.yaml writes the server with only those tools. Then hand it in with strazactl drafts create -f server.yaml"
	wantOpenAPIBusyMsg     = "Straza: this file was not read, because this Straza server is handling as many large requests as its memory allows right now. Nothing was stored. Try again in a few seconds."
	wantOpenAPIOverMsg     = "Straza: this file was not read, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was stored. Convert it on your machine with strazactl apps import --openapi, or ask an admin to raise the server's memory limit."
	wantOpenAPINameMsg     = "the server name is not valid. A name is 1 to 64 lower-case letters, digits and hyphens, and it starts and ends with a letter or a digit"
)

// selectAnswer is the route's answer for the reader's select.yaml.
const selectAnswer = `{
	"name": "select", "title": "Select", "version": "1.0.0", "base_url": "https://api.example.com",
	"servers": ["https://api.example.com"], "credential": {"kind": "none"},
	"credential_note": "The file declares no security scheme, so the credential is none.",
	"tools": [
		{"tool": {"name": "listInvoices", "access": "read", "description": "Lists invoices.", "request": {"method": "GET", "path": "/invoices"}}, "tags": ["billing"], "notes": []},
		{"tool": {"name": "addInvoice", "access": "write", "description": "Adds an invoice.", "request": {"method": "POST", "path": "/invoices"}}, "tags": ["billing", "write"], "notes": []},
		{"tool": {"name": "deleteInvoice", "access": "destructive", "description": "Deletes an invoice.", "request": {"method": "DELETE", "path": "/invoices/{id}"},
			"params": {"id": {"in": "path", "type": "string", "required": true}}}, "tags": ["billing"], "notes": []},
		{"tool": {"name": "getInvoice", "access": "read", "description": "Reads an invoice.", "request": {"method": "GET", "path": "/invoices/{id}"},
			"params": {"id": {"in": "path", "type": "string", "required": true}}}, "tags": ["billing"], "notes": []},
		{"tool": {"name": "listInvoicesX", "access": "read", "description": "Lists other invoices.", "request": {"method": "GET", "path": "/invoicesx"}}, "tags": ["other"], "notes": []},
		{"tool": {"name": "listUsers", "access": "read", "description": "Lists users.", "request": {"method": "GET", "path": "/users"}}, "tags": ["users"], "notes": []}
	],
	"left_out": [
		{"method": "HEAD", "path": "/invoices/{id}", "reason": "It sends HEAD, which a REST API server does not run.", "tags": ["billing"]},
		{"method": "PUT", "path": "/users", "reason": "It takes an XML body.", "tags": ["users"]}
	],
	"incomplete": false
}`

// bearerAnswer is the route's answer for the reader's cred-bearer.yaml,
// whose one tool has no tags and a note, and whose credential is static.
const bearerAnswer = `{
	"name": "cred-bearer", "title": "Cred Bearer", "version": "1.0.0", "base_url": "https://api.example.com",
	"servers": ["https://api.example.com"],
	"credential": {"kind": "static", "inject": {"as": "header", "name": "Authorization", "template": "Bearer {{secret}}"}},
	"credential_note": "",
	"tools": [{"tool": {"name": "getMe", "access": "read", "description": "Reads the caller.", "request": {"method": "GET", "path": "/me"}},
		"tags": [], "notes": ["credential-parameter-dropped"]}],
	"left_out": [], "incomplete": false
}`

// namesFile is an OpenAPI file with a file that the reader has to guess and
// a header that only the description names, and namesAnswer what the route
// answers for it: names says which argument and which header.
const (
	namesFile = `{"openapi": "3.0.3", "info": {"title": "Names", "version": "1"}, "servers": [{"url": "https://api.example.com"}], "paths": {"/a": {"post": {
		"operationId": "putA", "description": "Send the header X-Example-Token.", "requestBody": {"content": {"application/json": {"schema": {
			"type": "object", "properties": {"content": {"type": "string", "format": "byte"}}}}}}}}}}`
	namesAnswer = `{
	"name": "names", "title": "Names", "version": "1", "base_url": "https://api.example.com", "servers": ["https://api.example.com"], "credential": {"kind": "none"},
	"credential_note": "The file declares no security scheme, so the credential is none.",
	"tools": [{"tool": {"name": "putA", "access": "write", "description": "Send the header X-Example-Token.", "request": {"method": "POST", "path": "/a", "encoding": "json"},
		"body": {"type": "object", "properties": {"content": {"type": "string", "x-straza-file": {"as": "base64", "types": ["*/*"], "maxBytes": 100000000}}}}},
		"tags": [], "notes": ["file-size-set", "file-guessed", "header-not-sent"], "names": {"file-guessed": ["content"], "header-not-sent": ["X-Example-Token"]}}],
	"left_out": [], "incomplete": false
}`
)

// emptyAnswer is the route's answer for a file of no server and no path:
// every list is there and empty.
const emptyAnswer = `{
	"name": "empty", "title": "Empty", "version": "1", "base_url": "", "servers": [], "credential": {"kind": "none"},
	"credential_note": "The file declares no security scheme, so the credential is none.", "tools": [], "left_out": [], "incomplete": false
}`

// escapedEnumFile answers an OpenAPI file whose 200 operations name one
// enum of texts of <, which JSON writes as six bytes each.
func escapedEnumFile() []byte {
	var ops []string
	for i := range 200 {
		ops = append(ops, fmt.Sprintf(`"/p%d":{"get":{"summary":"x","parameters":[{"name":"q","in":"query","schema":{"$ref":"#/components/schemas/S"}}]}}`, i))
	}
	enum := make([]string, 40)
	for i := range enum {
		enum[i] = `"` + strings.Repeat("<", 250) + fmt.Sprint(i) + `"`
	}
	return []byte(`{"openapi":"3.0.3","info":{"title":"E","version":"1"},"servers":[{"url":"https://a.example"}],` +
		`"components":{"schemas":{"S":{"type":"string","enum":[` + strings.Join(enum, ",") + `]}}},"paths":{` + strings.Join(ops, ",") + `}}`)
}

// TestAppsImportOpenAPIBodyLimits pins the 413s of the route: a request
// that declares more than 1 MiB is refused before a byte of it is read,
// and a body over a lower server.maxBodyBytes names that setting.
func TestAppsImportOpenAPIBodyLimits(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) { c.Server.MaxBodyBytes = 512 << 10 })
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	route := base + "/v1/admin/apps/import/openapi"
	const wantCapped = "this server reads a request body of at most 512 KiB (server.maxBodyBytes), and this file is larger. Convert it on your machine with strazactl apps import --openapi"

	// The body never arrives, so only a refusal before the read answers.
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	req, err := http.NewRequest(http.MethodPost, route, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 1<<20 + 1
	req.Header.Set("Authorization", "Bearer "+root)
	type answer struct {
		code int
		raw  []byte
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- answer{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		got <- answer{code: resp.StatusCode, raw: raw}
	}()
	select {
	case a := <-got:
		if a.err != nil || a.code != http.StatusRequestEntityTooLarge || apiErrorOf(a.raw) != wantCapped {
			t.Errorf("a declared length over 1 MiB = %d %s %v, want 413 and %q", a.code, a.raw, a.err, wantCapped)
		}
	case <-time.After(10 * time.Second):
		t.Error("a declared length over 1 MiB got no answer before its body")
	}

	body := []byte(paddedTo(string(openapiTestFile(t, "select.yaml"))+"#", "\n", 600<<10))
	code, raw, _ := adminBytes(t, http.MethodPost, route, root, "application/yaml", body)
	if code != http.StatusRequestEntityTooLarge || apiErrorOf(raw) != wantCapped {
		t.Errorf("a body over server.maxBodyBytes = %d %s, want 413 and %q", code, raw, wantCapped)
	}
}

// TestOpenAPIImportCost pins the charge of the import route by the file's
// format: a fixed part, charged for every request, also an empty one, and
// a number for each byte, JSON when the first byte after white space is {.
func TestOpenAPIImportCost(t *testing.T) {
	t.Parallel()
	const jsonFixed, jsonPerByte, yamlFixed, yamlPerByte = 2332 << 10, 74, 40 << 20, 37
	rows := []struct {
		name string
		raw  []byte
		want int64
	}{
		{"an empty body", nil, yamlFixed},
		{"JSON of two bytes", []byte("{}"), jsonFixed + 2*jsonPerByte},
		{"JSON after white space", []byte(" \n{}"), jsonFixed + 4*jsonPerByte},
		{"YAML of 400 KiB", bytes.Repeat([]byte("a"), 400<<10), yamlFixed + (400<<10)*yamlPerByte},
		{"JSON of 400 KiB", append([]byte("{"), bytes.Repeat([]byte(" "), 400<<10-1)...), jsonFixed + (400<<10)*jsonPerByte},
		{"YAML of 1 MiB", bytes.Repeat([]byte("a"), 1<<20), yamlFixed + (1<<20)*yamlPerByte},
		{"JSON of 1 MiB", append([]byte("{"), bytes.Repeat([]byte(" "), 1<<20-1)...), jsonFixed + (1<<20)*jsonPerByte},
	}
	for _, row := range rows {
		if got := openapiCost(row.raw); got != row.want {
			t.Errorf("%s: charge %d, want %d", row.name, got, row.want)
		}
	}
}

// TestOpenAPIImportPeakUnderCharge reads a file of 1 MiB whose operations
// name one schema of texts that JSON writes six times longer, writes the
// answer as the route does, and holds the peak of the heap, sampled each
// millisecond, under the route's charge for the file. It runs alone, so
// no other test adds to the heap.
func TestOpenAPIImportPeakUnderCharge(t *testing.T) {
	var paths []string
	size := 0
	for i := 0; size < (1<<20)-3000; i++ {
		p := fmt.Sprintf(`"/p%d":{"post":{"description":"d","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}`, i)
		paths = append(paths, p)
		size += len(p) + 1
	}
	raw := []byte(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"components":{"schemas":{"A":{"type":"object","description":"` + strings.Repeat("<", 1000) +
		`","properties":{"a":{"type":"string"}}}}},"paths":{` + strings.Join(paths, ",") + `}}`)
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			default:
			}
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	d, err := openapi.Read(raw, openapi.RouteLimits, "n")
	if err == nil {
		err = json.NewEncoder(io.Discard).Encode(importAnswer(d))
	}
	close(stop)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if grew, charge := peak.Load()-min(base.HeapAlloc, peak.Load()), uint64(openapiCost(raw)); grew > charge {
		t.Errorf("a file of %d bytes peaked %d MiB above the start, above the charge of %d MiB", len(raw), grew>>20, charge>>20)
	}
}

// openapiTestFile answers a file of the OpenAPI reader's test data.
func openapiTestFile(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "openapi", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestAppsImportOpenAPIRoute pins POST /v1/admin/apps/import/openapi
// against a memory budget of 64 MiB and the default body cap of 1 MiB. A
// caller without apps:write is refused as on the registry import. A file
// that reads answers its JSON, whatever its content type, under the name
// it is given, and writes no admin record. A body of 1 MiB is read and one
// byte more answers 413. A body that is small on the wire and large in
// memory, and a file that is not OpenAPI, answer 422 with the reader's
// text. A full budget answers in the form of the drafts routes and counts
// under the door import. A server name the manifest's rule refuses answers
// 422 before any charge, also with the budget full. Each request leaves the
// budget at zero.
func TestAppsImportOpenAPIRoute(t *testing.T) {
	t.Parallel()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.mem = newMemBudget(128<<20, a.log, a.metrics) }},
		func(c *config.Config) { c.Server.MaxBodyBytes = 1 << 20 })
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	session, _ := checkinToken(t, app, base)
	_, reader := mintConnectToken(t, base, session, "apps-reader", "apps:read")
	code, raw, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps/import", reader, "application/json", []byte(`{}`))
	registryRefusal := apiErrorOf(raw)
	if code != http.StatusForbidden || registryRefusal == "" {
		t.Fatalf("the registry import answered the reader %d %s, want a 403 to compare with", code, raw)
	}
	selectFile := openapiTestFile(t, "select.yaml")
	// commented is select.yaml with a comment line after it, size bytes in
	// all, which adds no value to the file.
	commented := func(size int) []byte { return []byte(paddedTo(string(selectFile)+"#", "\n", size)) }
	const idle = -1
	rows := []struct {
		name, bearer, query, ct string
		body                    []byte
		// room is what other leases leave of the budget, and idle charges
		// nothing beside the request.
		room   int64
		status int
		// msg is the error word for word, and answer the JSON of a 200, or
		// "" when only its size and incomplete are held.
		msg, answer string
		incomplete  bool
	}{
		{name: "a caller without the scope", bearer: reader, ct: "application/yaml", body: selectFile, room: idle,
			status: http.StatusForbidden, msg: registryRefusal},
		{name: "a file that reads", bearer: root, ct: "application/yaml", body: selectFile, room: idle,
			status: http.StatusOK, answer: selectAnswer},
		{name: "a file with a credential and a note, with no content type", bearer: root, body: openapiTestFile(t, "cred-bearer.yaml"), room: idle,
			status: http.StatusOK, answer: bearerAnswer},
		{name: "a file whose notes name an argument and a header", bearer: root, body: []byte(namesFile), room: idle, status: http.StatusOK, answer: namesAnswer},
		{name: "a file of nothing, in JSON", bearer: root, ct: "application/json", room: idle,
			body:   []byte(`{"openapi": "3.0.3", "info": {"title": "Empty", "version": "1"}, "paths": {}}`),
			status: http.StatusOK, answer: emptyAnswer},
		{name: "the name parameter", bearer: root, query: "?name=billing", ct: "text/plain", body: selectFile, room: idle,
			status: http.StatusOK, answer: strings.Replace(selectAnswer, `"name": "select"`, `"name": "billing"`, 1)},
		{name: "a file that is not OpenAPI", bearer: root, ct: "application/yaml", body: openapiTestFile(t, "refused/not-openapi.yaml"), room: idle,
			status: http.StatusUnprocessableEntity,
			msg:    "this is not an OpenAPI file: it has neither an openapi nor a swagger field at its top. Straza reads OpenAPI 3 and Swagger 2 in JSON or YAML"},
		{name: "a body of 1 MiB, above the whole budget, alone", bearer: root, ct: "application/yaml", body: commented(1 << 20), room: idle,
			status: http.StatusOK, answer: selectAnswer},
		{name: "a body one byte over 1 MiB", bearer: root, ct: "application/yaml", body: commented(1<<20 + 1), room: idle,
			status: http.StatusRequestEntityTooLarge, msg: wantOpenAPITooLargeMsg},
		{name: "a body small on the wire and large in memory", bearer: root, ct: "application/json", room: idle,
			body:   []byte(`{"openapi": "3.0.3", "x": ` + emptyListsPad(100_000) + `}`),
			status: http.StatusUnprocessableEntity, msg: "the file holds more than 200000 values, the most Straza reads from an OpenAPI file here"},
		{name: "a file with the budget full", bearer: root, ct: "application/yaml", body: selectFile, room: 0,
			status: http.StatusTooManyRequests, msg: wantOpenAPIBusyMsg},
		{name: "a body above the whole budget beside another lease", bearer: root, ct: "application/yaml", body: commented(1 << 20), room: (64 << 20) - 1,
			status: http.StatusTooManyRequests, msg: wantOpenAPIOverMsg},
		{name: "a name of 20,000 bytes with the budget full", bearer: root, query: "?name=" + strings.Repeat("a", 20_000), ct: "application/yaml", body: selectFile, room: 0,
			status: http.StatusUnprocessableEntity, msg: wantOpenAPINameMsg},
		{name: "a name with an upper-case letter", bearer: root, query: "?name=Billing", ct: "application/yaml", body: selectFile, room: idle,
			status: http.StatusUnprocessableEntity, msg: wantOpenAPINameMsg},
		{name: "a name of 65 characters", bearer: root, query: "?name=" + strings.Repeat("a", 65), ct: "application/yaml", body: selectFile, room: idle,
			status: http.StatusUnprocessableEntity, msg: wantOpenAPINameMsg},
		{name: "a name of 64 characters", bearer: root, query: "?name=" + strings.Repeat("a", 64), ct: "application/yaml", body: selectFile, room: idle,
			status: http.StatusOK},
		{name: "an empty name, which is the derived one", bearer: root, query: "?name=", ct: "application/yaml", body: selectFile, room: idle,
			status: http.StatusOK, answer: selectAnswer},
		{name: "a file the reader stops in", bearer: root, ct: "application/yaml", body: openapiTestFile(t, "ref-bomb.yaml"), room: idle,
			status: http.StatusOK, incomplete: true},
		{name: "a Swagger 2 host of 5,000 bytes with 5,000 schemes", bearer: root, query: "?name=s", ct: "application/json", room: idle,
			body: []byte(`{"swagger":"2.0","info":{"title":"S","version":"1"},"host":"` + strings.Repeat("h", 5_000) +
				`","schemes":[` + strings.TrimSuffix(strings.Repeat(`"a",`, 5_000), ",") + `],"paths":{}}`),
			status: http.StatusOK},
		{name: "an enum of < that 200 operations name", bearer: root, ct: "application/json", body: escapedEnumFile(), room: idle,
			status: http.StatusOK, incomplete: true},
	}
	refusals := 0.0
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var filler *memLease
			if row.room != idle {
				filler = fillBudget(t, app, row.room)
			}
			records := len(outboxDataFor(t, app, "straza.audit.admin"))
			code, raw, header := adminBytes(t, http.MethodPost, base+"/v1/admin/apps/import/openapi"+row.query, row.bearer, row.ct, row.body)
			filler.release()
			waitInFlightZero(t, app)
			if code != row.status {
				t.Fatalf("answer = %d %.300s, want %d", code, raw, row.status)
			}
			if row.msg != "" && apiErrorOf(raw) != row.msg {
				t.Errorf("error = %q, want %q", apiErrorOf(raw), row.msg)
			}
			if code == http.StatusTooManyRequests {
				refusals++
				if retry := header.Get("Retry-After"); retry != "2" {
					t.Errorf("Retry-After = %q, want 2", retry)
				}
			}
			// The metric has no series before the first refusal.
			if refusals > 0 {
				if got := refusedTotal(t, app, "import"); got != refusals {
					t.Errorf("straza_memory_refused_total{door=\"import\"} = %v, want %v", got, refusals)
				}
			}
			if code != http.StatusOK {
				return
			}
			if after := len(outboxDataFor(t, app, "straza.audit.admin")); after != records {
				t.Errorf("admin records went from %d to %d, want no record of an import", records, after)
			}
			var got, want map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("answer is not a JSON object: %v", err)
			}
			if len(raw) > 8*len(row.body) || got["incomplete"] != row.incomplete {
				t.Errorf("a body of %d bytes answered %d bytes, incomplete %v, want at most eight times and %v", len(row.body), len(raw), got["incomplete"], row.incomplete)
			}
			if row.answer == "" {
				return
			}
			if err := json.Unmarshal([]byte(row.answer), &want); err != nil {
				t.Fatal(err)
			}
			for field, w := range want {
				if g, ok := got[field]; !ok || !reflect.DeepEqual(g, w) {
					t.Errorf("%s = %#v, want %#v", field, g, w)
				}
			}
			for field := range got {
				if _, ok := want[field]; !ok {
					t.Errorf("the answer holds the field %s, which it should not", field)
				}
			}
		})
	}
	if got := draftsRefused(t, app); got != 0 {
		t.Errorf("straza_memory_refused_total{door=\"drafts\"} = %v, want 0: the import counts under its own door", got)
	}
}
