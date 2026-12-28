package openapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/manager"
)

// readFile reads a testdata file with the route's limits.
func readFile(t *testing.T, name string) *Document {
	t.Helper()
	d, err := Read(testFile(t, name), RouteLimits, "")
	if err != nil {
		t.Fatalf("Read %s: %v", name, err)
	}
	return d
}

// tool answers the tool of d on method and path.
func tool(t *testing.T, d *Document, method, path string) Tool {
	t.Helper()
	for _, tl := range d.Tools {
		if tl.Rest.Request.Method == method && tl.Rest.Request.Path == path {
			return tl
		}
	}
	t.Fatalf("no tool %s %s among %d tools, left out: %+v", method, path, len(d.Tools), d.LeftOut)
	return Tool{}
}

// jsonOf answers v as JSON with sorted keys.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sha6 answers the first six hex digits of the SHA-256 of s, written out
// here so the test does not lean on the code it checks.
func sha6(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:6]
}

func sentences(n int) string {
	return strings.TrimSuffix(strings.Repeat("This sentence has exactly fifty characters in it. ", n), " ")
}

// out is a LeftOut without its tags, which the rows that need them check
// on their own.
type out struct{ method, path, reason string }

func outs(l []LeftOut) []out {
	var o []out
	for _, e := range l {
		o = append(o, out{e.Method, e.Path, e.Reason})
	}
	return o
}

// TestConvert pins each quirk of a testdata file: the tool it becomes, or
// the reason it stays out, with the notes for the reviewer.
func TestConvert(t *testing.T) {
	t.Parallel()
	type left = []out
	rows := []struct {
		file  string
		left  []out // the operations left out, all of them
		check func(t *testing.T, d *Document)
	}{
		{"nullable.yaml", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "POST", "/items")
			if tl.Rest.Name != "createItem" || tl.Rest.Access != "write" || tl.Rest.Request.Encoding != "json" {
				t.Errorf("tool = %+v", tl.Rest)
			}
			want := `{"properties":{"count":{"type":"integer"},"kind":{"enum":["a","b",null],"type":["string","null"]},"name":{"type":["string","null"]}},"type":"object"}`
			if got := jsonOf(t, tl.Rest.Body); got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		}},
		{"allof-one.yaml", nil, func(t *testing.T, d *Document) {
			want := `{"description":"The pet to add.","properties":{"name":{"type":"string"}},"required":["name"],"type":"object"}`
			if got := jsonOf(t, tool(t, d, "POST", "/pets").Rest.Body); got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		}},
		{"allof-objects.yaml", left{{"POST", "/conflict", "Its body combines schemas in a way one tool cannot describe."}}, func(t *testing.T, d *Document) {
			want := `{"properties":{"id":{"type":"string"},"name":{"type":"string"}},"required":["id","name"],"type":"object"}`
			if got := jsonOf(t, tool(t, d, "POST", "/users").Rest.Body); got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		}},
		{"anyof-null.yaml", left{{"POST", "/b", "Its body combines schemas in a way one tool cannot describe."}}, func(t *testing.T, d *Document) {
			want := `{"properties":{"thing":{"properties":{"id":{"type":"string"}},"type":["object","null"]},"when":{"format":"date-time","type":["string","null"]}},"type":"object"}`
			if got := jsonOf(t, tool(t, d, "POST", "/a").Rest.Body); got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		}},
		{"deepobject.yaml", nil, func(t *testing.T, d *Document) {
			want := map[string]manager.RestParam{
				"expand":     {In: "query", Name: "expand[]", Type: "string", List: "repeat", Description: "Fields to expand."},
				"created_gt": {In: "query", Name: "created[gt]", Type: "integer", Required: true, Description: "After this time."},
				"created_lt": {In: "query", Name: "created[lt]", Type: "integer"},
				"ids":        {In: "query", Type: "string", List: "comma"},
			}
			if got := tool(t, d, "GET", "/v1/customers").Rest.Params; !reflect.DeepEqual(got, want) {
				t.Errorf("params = %+v, want %+v", got, want)
			}
			if d.BaseURL != "https://api.example.com/" {
				t.Errorf("BaseURL = %q", d.BaseURL)
			}
		}},
		{"content-type-header.yaml", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "POST", "/notes")
			want := map[string]manager.RestParam{"X-Trace": {In: "header", Type: "string"}}
			if !reflect.DeepEqual(tl.Rest.Params, want) || len(tl.Notes) != 0 {
				t.Errorf("params = %+v, notes %v", tl.Rest.Params, tl.Notes)
			}
		}},
		{"get-empty-body.yaml", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "GET", "/v1/balance")
			if tl.Rest.Body != nil || tl.Rest.Request.Encoding != "" || tl.Rest.Access != "read" {
				t.Errorf("tool = %+v", tl.Rest)
			}
		}},
		{"param-on.yaml", nil, func(t *testing.T, d *Document) {
			want := map[string]manager.RestParam{"on": {In: "query", Type: "string", Description: "The day."}}
			if got := tool(t, d, "GET", "/events").Rest.Params; !reflect.DeepEqual(got, want) {
				t.Errorf("params = %+v", got)
			}
		}},
		{"quoted-path.yaml", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "GET", "/workbook/worksheets/getByName(name='{name}')")
			want := map[string]manager.RestParam{"name": {In: "path", Type: "string", Required: true, Description: "Usage: name='{name}'"}}
			if tl.Rest.Name != "worksheets.getByName" || tl.Rest.Description != "Invoke function getByName" || !reflect.DeepEqual(tl.Rest.Params, want) {
				t.Errorf("tool = %+v", tl.Rest)
			}
		}},
		{"plus-path.yaml", nil, func(t *testing.T, d *Document) {
			want := map[string]manager.RestParam{"name": {In: "path", Type: "string", Slashes: true, Required: true}}
			if got := tool(t, d, "GET", "/v3/{name}").Rest.Params; !reflect.DeepEqual(got, want) {
				t.Errorf("params = %+v", got)
			}
			if d.Version != "v3" || d.Name != "plus-path" {
				t.Errorf("version %q, name %q", d.Version, d.Name)
			}
		}},
		{"html-description.json", nil, func(t *testing.T, d *Document) {
			if got := tool(t, d, "GET", "/v1/customers/{customer}").Rest.Description; got != `<p>Retrieves a <a href="/docs/customers">Customer</a> object.</p>` {
				t.Errorf("description = %q", got)
			}
		}},
		{"second-host.yaml", left{{"POST", "/assets", "It names its own server address, and one server has one base address."}}, nil},
		{"self-ref.yaml", left{{"POST", "/loops", "Its body refers to itself."}, {"POST", "/nodes", "Its body refers to itself."}}, nil},
		{"param-schema.yaml", left{
			{"GET", "/either", "One of its parameters has a schema that one tool cannot describe."},
			{"GET", "/elsewhere", "It refers to another file, and Straza reads only this one."},
			{"GET", "/loop", "One of its parameters has a schema that one tool cannot describe."},
		}, func(t *testing.T, d *Document) {
			want := map[string]manager.RestParam{"q": {In: "query", Type: "string"}}
			if got := tool(t, d, "GET", "/ok").Rest.Params; !reflect.DeepEqual(got, want) {
				t.Errorf("params = %+v", got)
			}
		}},
		{"deep-body.yaml", left{{"POST", "/eleven", "Straza refuses it as a tool: the tool postEleven has a body nested deeper than 10 levels at body" +
			strings.Repeat(".properties.a", 10) + ". Leave out the deepest fields, or describe them as type: object without properties"}}, func(t *testing.T, d *Document) {
			tool(t, d, "POST", "/ten")
		}},
		{"yaml-merge.yaml", nil, func(t *testing.T, d *Document) {
			want := `{"properties":{"code":{"description":"Shared.","maxLength":5,"type":"string"},"count":{"exclusiveMinimum":1,"maximum":9,"type":"integer"}},"type":"object"}`
			if got := jsonOf(t, tool(t, d, "POST", "/codes").Rest.Body); got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		}},
		{"external-ref.yaml", left{{"POST", "/things", "It refers to another file, and Straza reads only this one."}}, nil},
		{"missing-ref.yaml", left{{"POST", "/things", `It refers to "#/components/schemas/Nope", which the file does not hold.`}}, nil},
		{"cookie.yaml", left{{"GET", "/session", "It takes a cookie parameter."}}, nil},
		{"multipart.yaml", nil, func(t *testing.T, d *Document) {
			post, put := tool(t, d, "POST", "/files").Rest, tool(t, d, "PUT", "/files").Rest
			if post.Request.Encoding != "multipart" || put.Request.Encoding != "raw" || post.Access != "write" || put.Access != "write" {
				t.Errorf("tools %+v and %+v", post, put)
			}
		}},
		{"xml.yaml", left{{"POST", "/orders", "It takes an XML body."}}, nil},
		{"head.yaml", left{{"HEAD", "/items", "It sends HEAD, which a REST API server does not run."}}, func(t *testing.T, d *Document) {
			if !reflect.DeepEqual(d.LeftOut[0].Tags, []string{"items"}) {
				t.Errorf("tags of the left-out operation = %v", d.LeftOut[0].Tags)
			}
		}},
		{"body-types.yaml", nil, func(t *testing.T, d *Document) {
			for op, want := range map[string]string{"POST /both": "json", "POST /image": "raw", "POST /plain": "raw", "PUT /raw": "raw"} {
				method, path, _ := strings.Cut(op, " ")
				if tl := tool(t, d, method, path); tl.Rest.Request.Encoding != want {
					t.Errorf("%s: encoding = %q", op, tl.Rest.Request.Encoding)
				}
			}
		}},
		{"read-only.yaml", nil, func(t *testing.T, d *Document) {
			want := `{"properties":{"address":{"properties":{"zip":{"type":"string"}},"required":["zip"],"type":"object"},"name":{"type":"string"}},"required":["name"],"type":"object"}`
			if got := jsonOf(t, tool(t, d, "POST", "/users").Rest.Body); got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
			want = `{"properties":{"title":{"type":"string"}},"required":["title"],"type":"object"}`
			if got := jsonOf(t, tool(t, d, "POST", "/teams").Rest.Body); got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		}},
		{"carriage-return.json", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "POST", "/notes")
			if tl.Rest.Description != "Line one.\nLine two.\nLine three." || tl.Rest.Params["tag"].Description != "A tag.\nOne word." || tl.Notes != nil {
				t.Errorf("description %q, parameter %q, notes %v", tl.Rest.Description, tl.Rest.Params["tag"].Description, tl.Notes)
			}
			if got := jsonOf(t, tl.Rest.Body); got != `{"properties":{"text":{"description":"The text.\nPlain.","type":"string"}},"type":"object"}` {
				t.Errorf("body = %s", got)
			}
		}},
		{"path-items.yaml", left{
			{"", "/elsewhere", "It refers to another file, and Straza reads only this one."},
			{"GET", "/empty", "Its entry in the file is not an operation."},
			{"", "/five", "Its entry in the file is not an operation."},
			{"POST", "/ok", "Its entry in the file is not an operation."},
		}, func(t *testing.T, d *Document) { tool(t, d, "GET", "/ok") }},
		{"no-description.yaml", left{{"GET", "/bare", "It has no description and no summary."}}, func(t *testing.T, d *Document) {
			tl := tool(t, d, "GET", "/summary")
			if tl.Rest.Name != "get_summary" || tl.Rest.Description != "Reads the summary." {
				t.Errorf("tool = %+v", tl.Rest)
			}
		}},
		{"duplicate-operationid.yaml", nil, func(t *testing.T, d *Document) {
			names := []string{tool(t, d, "GET", "/a").Rest.Name, tool(t, d, "GET", "/b").Rest.Name, tool(t, d, "GET", "/c").Rest.Name}
			want := []string{"listThings", "listThings_" + sha6("listThings"), "listThings_" + sha6("listThings GET /c")}
			if !reflect.DeepEqual(names, want) {
				t.Errorf("names = %v, want %v", names, want)
			}
		}},
		{"long-name.yaml", nil, func(t *testing.T, d *Document) {
			full := "drives.items.workbook.worksheets.ListWorksheetsOfTheWorkbookInTheDriveItem"
			tl := tool(t, d, "GET", "/drives/{drive-id}/items/{driveItem-id}/workbook/worksheets")
			// The server long leaves 62-4 = 58 characters for a tool name.
			if want := full[:51] + "_" + sha6(full); tl.Rest.Name != want || !reflect.DeepEqual(tl.Notes, []string{"name-shortened"}) {
				t.Errorf("name %q notes %v, want %q", tl.Rest.Name, tl.Notes, want)
			}
			if got := tool(t, d, "GET", "/me/events/{event-id}/instances").Rest.Name; got != "get_me_events_event-id_instances" {
				t.Errorf("derived name = %q", got)
			}
		}},
		{"deprecated.yaml", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "GET", "/old")
			if !reflect.DeepEqual(tl.Notes, []string{"deprecated"}) || !reflect.DeepEqual(tl.Tags, []string{"legacy"}) {
				t.Errorf("notes %v tags %v", tl.Notes, tl.Tags)
			}
		}},
		{"pattern.yaml", nil, func(t *testing.T, d *Document) {
			get, post := tool(t, d, "GET", "/codes"), tool(t, d, "POST", "/codes")
			if !reflect.DeepEqual(get.Notes, []string{"pattern-dropped", "deprecated"}) || !reflect.DeepEqual(post.Notes, []string{"pattern-dropped"}) {
				t.Errorf("notes %v and %v", get.Notes, post.Notes)
			}
			if got := jsonOf(t, post.Rest.Body); got != `{"properties":{"code":{"type":"string"}},"type":"object"}` {
				t.Errorf("body = %s", got)
			}
		}},
		{"long-description.yaml", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "GET", "/reports")
			if tl.Rest.Description != sentences(20) || tl.Rest.Params["q"].Description != sentences(10) {
				t.Errorf("description of %d and %d characters", len(tl.Rest.Description), len(tl.Rest.Params["q"].Description))
			}
			if !reflect.DeepEqual(tl.Notes, []string{"description-cut"}) {
				t.Errorf("notes = %v", tl.Notes)
			}
		}},
		{"fragment.yaml", nil, func(t *testing.T, d *Document) { tool(t, d, "GET", "/search") }},
		{"validator-refusal.yaml", left{{"GET", "/search", "Straza refuses it as a tool: the tool search has a body on GET, and only POST, PUT, PATCH and DELETE carry one. Remove the body, or move its fields to query parameters"}}, nil},
		{"servers-two.yaml", nil, func(t *testing.T, d *Document) {
			if !reflect.DeepEqual(d.Servers, []string{"https://api.example.com", "https://sandbox.example.com"}) || d.BaseURL != "" {
				t.Errorf("servers %v, base %q", d.Servers, d.BaseURL)
			}
		}},
		{"server-variables.yaml", nil, func(t *testing.T, d *Document) {
			if !reflect.DeepEqual(d.Servers, []string{"https://{region}.api.example.com"}) || d.BaseURL != "" {
				t.Errorf("servers %v, base %q", d.Servers, d.BaseURL)
			}
		}},
		{"swagger2-body.json", nil, func(t *testing.T, d *Document) {
			if !reflect.DeepEqual(d.Servers, []string{"https://petstore.example.com/v2"}) || d.BaseURL != "https://petstore.example.com/v2" {
				t.Errorf("servers %v, base %q", d.Servers, d.BaseURL)
			}
			post := tool(t, d, "POST", "/pet")
			// The id is readOnly, so it leaves the request body.
			want := `{"properties":{"name":{"type":"string"},"nickname":{"type":["string","null"]}},"required":["name"],"type":"object"}`
			if got := jsonOf(t, post.Rest.Body); got != want || post.Rest.Description != "Adds a new pet to the store." || post.Rest.Request.Encoding != "json" {
				t.Errorf("tool %+v, body %s", post.Rest, got)
			}
			wantParams := map[string]manager.RestParam{
				"status": {In: "query", Type: "string", List: "repeat", Required: true, Enum: []any{"available", "sold"}},
				"tags":   {In: "query", Type: "string", List: "comma"},
			}
			if got := tool(t, d, "GET", "/pet/findByStatus").Rest.Params; !reflect.DeepEqual(got, wantParams) {
				t.Errorf("params = %+v", got)
			}
			wantID := map[string]manager.RestParam{"petId": {In: "path", Type: "integer", Required: true}}
			if got := tool(t, d, "GET", "/pet/{petId}").Rest.Params; !reflect.DeepEqual(got, wantID) {
				t.Errorf("params = %+v", got)
			}
		}},
		{"swagger2-formdata.yaml", nil, func(t *testing.T, d *Document) {
			tl := tool(t, d, "POST", "/chat.postMessage")
			want := `{"properties":{"channel":{"description":"The channel to post to.","type":"string"},"ids":{"items":{"type":"string"},"type":"array"},"text":{"type":"string"}},"required":["channel"],"type":"object"}`
			if got := jsonOf(t, tl.Rest.Body); got != want || tl.Rest.Request.Encoding != "form" {
				t.Errorf("encoding %q, body %s", tl.Rest.Request.Encoding, got)
			}
			if !reflect.DeepEqual(tl.Notes, []string{"credential-parameter-dropped"}) {
				t.Errorf("notes = %v", tl.Notes)
			}
			if d.BaseURL != "https://slack.example.com/api" {
				t.Errorf("base = %q", d.BaseURL)
			}
		}},
		{"swagger2-schemes.yaml", nil, func(t *testing.T, d *Document) {
			if !reflect.DeepEqual(d.Servers, []string{"http://api.example.com/v1", "https://api.example.com/v1"}) || d.BaseURL != "" {
				t.Errorf("servers %v, base %q", d.Servers, d.BaseURL)
			}
		}},
	}
	for _, row := range rows {
		t.Run(row.file, func(t *testing.T) {
			t.Parallel()
			d := readFile(t, row.file)
			if !reflect.DeepEqual(outs(d.LeftOut), row.left) {
				t.Errorf("left out %+v, want %+v", d.LeftOut, row.left)
			}
			if row.check != nil {
				row.check(t, d)
			}
		})
	}
}

// TestCredential pins the credential each set of security schemes writes,
// and the note that says why when it is none.
func TestCredential(t *testing.T) {
	t.Parallel()
	static := func(name, tmpl string) *manager.CredentialSpec {
		return &manager.CredentialSpec{Kind: "static", Inject: &manager.InjectSpec{As: "header", Name: name, Template: tmpl}}
	}
	none := &manager.CredentialSpec{Kind: "none"}
	signIn := func(name string) string {
		return "The file declares the scheme " + name + " (oauth2) with an authorization code flow. Straza runs that as each caller's own sign-in, " +
			"the credential kind oauth, with a provider from strazad's configuration. This reader does not write that block, so the credential is none. " +
			"Set the kind oauth and credential.oauth.provider in the server document."
	}
	notRun := func(name, flows string) string {
		return "The file declares the scheme " + name + " (oauth2) with the " + flows + " flow only, which Straza does not run, so the credential is none. " +
			"Straza runs the authorization code flow as each caller's own sign-in and the client credentials flow as the server's own token."
	}
	rows := []struct {
		file  string
		cred  *manager.CredentialSpec
		note  string
		notes []string // the notes of the file's first tool
	}{
		{"cred-bearer.yaml", static("Authorization", "Bearer {{secret}}"), "", []string{"credential-parameter-dropped"}},
		{"cred-basic.yaml", static("Authorization", "Basic {{secret}}"), "", nil},
		{"swagger2-body.json", static("Authorization", "Basic {{secret}}"), "", nil},
		{"cred-apikey-header.yaml", static("X-Api-Key", "{{secret}}"), "", []string{"credential-parameter-dropped"}},
		{"swagger2-schemes.yaml", static("X-Key", "{{secret}}"), "", nil},
		{"cred-apikey-query.yaml", none, "The file declares the scheme ApiKeyAuth (apiKey in query), which this version of Straza does not run on a REST API server, so the credential is none.", []string{"credential-parameter-dropped"}},
		{"cred-oauth2.yaml", none, signIn("azureaadv2"), nil},
		{"swagger2-formdata.yaml", none, signIn("slackAuth"), []string{"credential-parameter-dropped"}},
		{"cred-oauth2-implicit.yaml", none, notRun("browserAuth", "implicit"), nil},
		{"cred-oauth2-client.yaml", none, "The file declares the scheme appOnly (oauth2) with a client credentials flow. Straza runs that as the server's own token, " +
			"and this reader does not write it yet, so the credential is none. Set the credential kind service_token in the server document.", nil},
		{"cred-oauth2-flows.yaml", none, "The file declares the scheme azureaadv2 (oauth2) with a client credentials flow. Straza runs that as the server's own token, " +
			"and this reader does not write it yet, so the credential is none. Set the credential kind service_token in the server document.", nil},
		{"swagger2-application.yaml", none, "The file declares the scheme appAuth (oauth2) with a client credentials flow. Straza runs that as the server's own token, " +
			"and this reader does not write it yet, so the credential is none. Set the credential kind service_token in the server document.", nil},
		{"cred-none.yaml", none, "The file declares no security scheme, so the credential is none.", nil},
		{"cred-two.yaml", none, "The file declares 2 security schemes, and Straza writes a credential only for a file that declares one, so the credential is none.", nil},
	}
	for _, row := range rows {
		t.Run(row.file, func(t *testing.T) {
			t.Parallel()
			d := readFile(t, row.file)
			if !reflect.DeepEqual(d.Credential, row.cred) || d.CredentialNote != row.note {
				t.Errorf("credential %+v note %q, want %+v note %q", d.Credential, d.CredentialNote, row.cred, row.note)
			}
			if len(d.Tools) == 0 || !reflect.DeepEqual(d.Tools[0].Notes, row.notes) {
				t.Errorf("tools %+v, want the first with notes %v", d.Tools, row.notes)
			}
		})
	}
	// The oauth2 flows that no file above declares.
	oas3 := func(flows string) string {
		return "openapi: 3.0.3\ninfo: {title: Flows, version: 1.0.0}\nservers: [{url: 'https://api.example.com'}]\n" +
			"components: {securitySchemes: {s: {type: oauth2, flows: " + flows + "}}}\n" +
			"paths: {/me: {get: {operationId: me, description: Reads me.}}}\n"
	}
	swagger2 := func(flow string) string {
		return "swagger: '2.0'\ninfo: {title: Flows, version: '1.0'}\nhost: api.example.com\nschemes: [https]\n" +
			"securityDefinitions: {s: {type: oauth2, flow: " + flow + ", tokenUrl: 'https://login.example.com/token', scopes: {}}}\n" +
			"paths: {/me: {get: {operationId: me, description: Reads me.}}}\n"
	}
	const (
		code     = "authorizationCode: {authorizationUrl: 'https://login.example.com/authorize', tokenUrl: 'https://login.example.com/token', scopes: {}}"
		implicit = "implicit: {authorizationUrl: 'https://login.example.com/authorize', scopes: {}}"
		password = "password: {tokenUrl: 'https://login.example.com/token', scopes: {}}"
	)
	flows := []struct {
		name, raw, note string
	}{
		{"a password flow only", oas3("{" + password + "}"), notRun("s", "password")},
		{"an implicit and a password flow, in either order", oas3("{" + password + ", " + implicit + "}"), notRun("s", "implicit and password")},
		{"an authorization code flow beside an implicit one", oas3("{" + implicit + ", " + code + "}"), signIn("s")},
		{"no flow at all keeps the general sentence", oas3("{}"),
			"The file declares the scheme s (oauth2), which this version of Straza does not run on a REST API server, so the credential is none."},
		{"a Swagger 2 implicit flow", swagger2("implicit"), notRun("s", "implicit")},
		{"a Swagger 2 password flow", swagger2("password"), notRun("s", "password")},
	}
	for _, row := range flows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := readOK(t, row.raw)
			if !reflect.DeepEqual(d.Credential, none) || d.CredentialNote != row.note {
				t.Errorf("credential %+v note %q, want %+v note %q", d.Credential, d.CredentialNote, none, row.note)
			}
		})
	}
	// The dropped parameters leave the others.
	d := readFile(t, "cred-apikey-header.yaml")
	if got := d.Tools[0].Rest.Params; !reflect.DeepEqual(got, map[string]manager.RestParam{"limit": {In: "query", Type: "integer"}}) {
		t.Errorf("params = %+v", got)
	}
}
