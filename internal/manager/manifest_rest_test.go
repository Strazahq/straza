package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// restDoc answers a manifest of the server name on the rest runtime whose
// rest block is the flow mapping rest and whose straza block also holds extra,
// YAML indented by two spaces.
func restDoc(name, rest, extra string) string {
	return "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: " + name + "}\n" +
		"server: {name: example/" + name + ", version: \"1.0.0\"}\n" +
		"straza:\n  runtime:\n    kind: rest\n    rest: " + rest + "\n" + extra
}

// restOKTool is a tool every rule accepts.
const restOKTool = `{name: items_get, access: read, description: Gets an item., request: {method: GET, path: '/items/{id}'}, params: {id: {in: path, type: string, required: true}}}`

// restTools answers a manifest of the server api at https://api.example.com
// that holds the tools ts.
func restTools(ts ...string) string {
	return restDoc("api", "{baseUrl: https://api.example.com, tools: ["+strings.Join(ts, ", ")+"]}", "")
}

// restBase answers a manifest whose base URL is base, with restOKTool.
func restBase(base string) string {
	return restDoc("api", "{baseUrl: '"+base+"', tools: ["+restOKTool+"]}", "")
}

// restHeaders answers a manifest whose rest block sets the headers hs and
// whose straza block also holds extra.
func restHeaders(hs, extra string) string {
	return restDoc("api", "{baseUrl: https://api.example.com, headers: ["+hs+"], tools: ["+restOKTool+"]}", extra)
}

// restGet answers a manifest with one GET tool items_get on path with the
// params params, a flow mapping's inner text.
func restGet(path, params string) string {
	path = strings.ReplaceAll(path, "'", "''")
	return restTools("{name: items_get, access: read, description: Gets an item., request: {method: GET, path: '" + path + "'}, params: {" + params + "}}")
}

// restQuery answers a manifest with one GET tool items_get on /items whose
// one parameter q is the flow mapping p's inner text.
func restQuery(p string) string { return restGet("/items", "q: {"+p+"}") }

// restSet answers a manifest with one POST tool items_set whose request
// carries the encoding enc, when not empty, and whose body is body.
func restSet(enc, body string) string {
	req := "{method: POST, path: /items}"
	if enc != "" {
		req = "{method: POST, path: /items, encoding: " + enc + "}"
	}
	return restTools("{name: items_set, access: write, description: Sets an item., request: " + req + ", body: " + body + "}")
}

// restCred answers a manifest with restOKTool whose credential block is cred.
func restCred(cred string) string {
	return restDoc("api", "{baseUrl: https://api.example.com, tools: ["+restOKTool+"]}", "  credential: "+cred+"\n")
}

// restOnRuntime answers a manifest on the runtime block runtime whose
// credential block is cred.
func restOnRuntime(runtime, cred string) string {
	return "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: api}\nserver: {name: example/api, version: \"1.0.0\"}\n" +
		"straza:\n  runtime: " + runtime + "\n  credential: " + cred + "\n"
}

const (
	restStatic   = `{kind: static, inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}}`
	restKeyed    = `{kind: static, inject: {as: header, name: X-Api-Key}}`
	restToken    = `{grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: [read]}`
	remoteBlock  = `{kind: remote, remote: {url: https://mcp.example.com/mcp}}`
	commandBlock = `{kind: command, command: {exec: server}}`
	tokenChars   = "!#$%&'*+-.^_`|~"
)

// nestItems answers an array schema whose items nest depth levels in all.
func nestItems(depth int) string {
	s := "{type: string}"
	for i := 1; i < depth; i++ {
		s = "{type: array, items: " + s + "}"
	}
	return s
}

// TestRestRules pins each rule of the rest runtime, the body
// keywords, the text rule and the service_token credential: a document the
// rule refuses, with the sentence that says so, and one it takes.
func TestRestRules(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	tests := []struct {
		name string
		doc  string
		want string
	}{
		// baseUrl.
		{"base url https", restBase("https://api.example.com/v1"), ""},
		{"base url http on loopback", restBase("http://127.0.0.1:8080"), ""},
		{"base url http on a public host", restBase("http://api.example.com"), `runtime.rest.baseUrl "http://api.example.com" uses http on api.example.com, which is not this machine, so the server's credential and the API's answers would cross the network unencrypted. Write an https URL, or keep http for a loopback host such as localhost or 127.0.0.1`},
		{"base url empty", restBase(""), "runtime.rest.baseUrl is empty. Write the API's base URL, such as https://api.example.com"},
		{"base url absent", restDoc("api", "{tools: ["+restOKTool+"]}", ""), "runtime.rest.baseUrl is empty. Write the API's base URL, such as https://api.example.com"},
		{"base url relative", restBase("/v1"), `runtime.rest.baseUrl "/v1" is not an absolute URL. Write the API's base URL, such as https://api.example.com`},
		{"base url ftp", restBase("ftp://api.example.com"), `runtime.rest.baseUrl "ftp://api.example.com" uses the scheme ftp. Write the API's base URL, such as https://api.example.com`},
		{"base url user", restBase("https://user:pw@api.example.com"), "runtime.rest.baseUrl carries a user name or password before the host. Remove it, because a manifest must hold no secret and Straza sends the server's credential itself. Write the API's base URL, such as https://api.example.com"},
		{"base url query", restBase("https://api.example.com/v1?key=a"), "runtime.rest.baseUrl carries a query. Remove the part from the question mark on, because Straza adds each tool's path and query to this base URL"},
		{"base url fragment", restBase("https://api.example.com/v1#top"), "runtime.rest.baseUrl carries a fragment. Remove the part from the # on, because Straza adds each tool's path and query to this base URL"},
		{"base url at 2048 characters", restBase("https://api.example.com/" + long(2048-24)), ""},
		{"base url over 2048 characters", restBase("https://api.example.com/" + long(2049-24)), "runtime.rest.baseUrl is 2049 characters long, and the limit is 2,048. Write the API's base URL, such as https://api.example.com"},

		// The headers.
		{"header", restHeaders(`{name: X-Api-Version, value: "2022-11-28"}`, ""), ""},
		{"header value with a space and a tab", restHeaders(`{name: X-A, value: "a b\tc"}`, ""), ""},
		{"16 headers", restHeaders(headerList(16), ""), ""},
		{"17 headers", restHeaders(headerList(17), ""), "runtime.rest.headers holds 17 headers, and the limit is 16. Keep the headers every request needs and remove the rest"},
		{"header name not a token", restHeaders(`{name: "X A", value: a}`, ""), `runtime.rest.headers names "X A", which is not a header name. Write 1 to 64 letters, digits or the characters ` + tokenChars + `, such as X-Api-Version`},
		{"header name of 65 characters", restHeaders(`{name: `+long(65)+`, value: a}`, ""), `runtime.rest.headers names "` + long(61) + `"..., which is not a header name.`},
		{"header named twice", restHeaders(`{name: X-A, value: a}, {name: x-a, value: b}`, ""), "runtime.rest.headers names x-a twice, and header names do not count case. Keep one entry for it"},
		{"header authorization", restHeaders(`{name: authorization, value: a}`, ""), "runtime.rest.headers sets authorization, which carries a credential or frames the request, so only Straza sets it. Remove it, and store a secret as the server's credential"},
		{"header content-type", restHeaders(`{name: Content-Type, value: a}`, ""), "runtime.rest.headers sets Content-Type, which carries a credential or frames the request, so only Straza sets it."},
		{"header te", restHeaders(`{name: TE, value: a}`, ""), "runtime.rest.headers sets TE, which carries a credential or frames the request"},
		{"header the credential's", restHeaders(`{name: x-api-key, value: a}`, "  credential: "+restKeyed+"\n"), "runtime.rest.headers sets x-api-key, the header credential.inject.name sends the secret in. Remove it, or send the secret under another name"},
		{"header value empty", restHeaders(`{name: X-A, value: ""}`, ""), "runtime.rest.headers gives X-A a value of 0 characters, and a value holds 1 to 1,024. Write the value the API expects"},
		{"header value over 1024", restHeaders(`{name: X-A, value: `+long(1025)+`}`, ""), "runtime.rest.headers gives X-A a value of 1025 characters, and a value holds 1 to 1,024. Write the value the API expects"},
		{"header value with a line break", restHeaders(`{name: X-A, value: "a\nb"}`, ""), "runtime.rest.headers gives X-A a value with a character other than printable ASCII, a space or a tab, which a request header cannot carry. Write the value in plain ASCII"},
		{"header value not ASCII", restHeaders(`{name: X-A, value: "é"}`, ""), "runtime.rest.headers gives X-A a value with a character other than printable ASCII, a space or a tab"},

		// The tools.
		{"no tools", restTools(), "runtime.rest.tools is empty, so the server would offer nothing. Add at least one tool with a name, an access, a description and a request"},
		{"tools absent", restDoc("api", "{baseUrl: https://api.example.com}", ""), "runtime.rest.tools is empty, so the server would offer nothing."},
		{"a tool twice", restTools(restOKTool, restOKTool), "the tool items_get appears twice in runtime.rest.tools, so a role could not tell which request it grants. Rename one of them, or remove the copy"},

		// The tool name.
		{"tool name with a space", restTools(`{name: "items get", access: read, description: d, request: {method: GET, path: /items}}`), `the tool "items get" has a name that is not a valid tool name. Write 1 to 61 letters, digits, underscores, dots or hyphens, such as repos_get`},
		{"tool name of 62 characters", restDoc("a", "{baseUrl: https://api.example.com, tools: [{name: "+long(62)+", access: read, description: d, request: {method: GET, path: /items}}]}", ""), `the tool "` + long(62) + `" has a name that is not a valid tool name.`},
		{"tool without a name", restTools(`{access: read, description: d, request: {method: GET, path: /items}}`), "the tool number 1 has no name. Write 1 to 61 letters, digits, underscores, dots or hyphens, such as repos_get"},
		{"served name of 64 characters", restDoc("a", "{baseUrl: https://api.example.com, tools: [{name: "+long(61)+", access: read, description: d, request: {method: GET, path: /items}}]}", ""), ""},
		{"served name of 65 characters", restTools(`{name: ` + long(60) + `, access: read, description: d, request: {method: GET, path: /items}}`), "the tool " + long(60) + " is served as api__" + long(60) + ", which is 65 characters long, and clients cut a name over 64 characters. Shorten the tool name or metadata.name, so the two hold at most 62 characters together"},

		// The tool description, under the text rule.
		{"no description", restTools(`{name: items_get, access: read, request: {method: GET, path: /items}}`), "the tool items_get has no description, and an agent and a reviewer read it to know what the tool does. Write one, such as the API's own summary of the operation"},
		{"description with a line break and a tab", restTools(`{name: items_get, access: read, description: "Gets\n\tan item.", request: {method: GET, path: /items}}`), ""},
		{"description over 1024", restTools(`{name: items_get, access: read, description: ` + long(1025) + `, request: {method: GET, path: /items}}`), "the tool items_get has a description of 1025 characters, and the limit is 1,024. Shorten it to what an agent needs to choose the tool"},
		{"description with a zero-width space", restTools(`{name: items_get, access: read, description: "a\u200bb", request: {method: GET, path: /items}}`), "the tool items_get has a description that holds the invisible character U+200B, which a reviewer cannot see. Remove it"},
		{"description with a bidi override", restTools(`{name: items_get, access: read, description: "a\u202eb", request: {method: GET, path: /items}}`), "the tool items_get has a description that holds the invisible character U+202E, which a reviewer cannot see. Remove it"},
		{"description with a control character", restTools(`{name: items_get, access: read, description: "a\u0007b", request: {method: GET, path: /items}}`), "the tool items_get has a description that holds the invisible character U+0007, which a reviewer cannot see. Remove it"},
		{"description with a line separator", restTools(`{name: items_get, access: read, description: "a\u2028b", request: {method: GET, path: /items}}`), "holds the invisible character U+2028, which a reviewer cannot see."},
		{"description with a paragraph separator", restTools(`{name: items_get, access: read, description: "a\u2029b", request: {method: GET, path: /items}}`), "holds the invisible character U+2029, which a reviewer cannot see."},
		{"description with a soft hyphen", restTools(`{name: items_get, access: read, description: "a\u00adb", request: {method: GET, path: /items}}`), "holds the invisible character U+00AD, which a reviewer cannot see."},
		{"description not UTF-8", restTools(`{name: items_get, access: read, description: !!binary /w==, request: {method: GET, path: /items}}`), "the tool items_get has a description that holds a byte that is not UTF-8 text. Remove it"},

		// The access.
		{"access write", restTools(`{name: items_get, access: write, description: d, request: {method: GET, path: /items}}`), ""},
		{"access destructive", restTools(`{name: items_get, access: destructive, description: d, request: {method: DELETE, path: /items}}`), ""},
		{"access admin", restTools(`{name: items_get, access: admin, description: d, request: {method: GET, path: /items}}`), `the tool items_get has the access "admin". Write read for a call that changes nothing, write for one that changes data, or destructive for one that deletes or cannot be undone`},

		// The method.
		{"method in lower case", restTools(`{name: items_get, access: read, description: d, request: {method: get, path: /items}}`), `the tool items_get has the method "get". Write GET, POST, PUT, PATCH or DELETE in upper case`},
		{"method HEAD", restTools(`{name: items_get, access: read, description: d, request: {method: HEAD, path: /items}}`), `the tool items_get has the method "HEAD".`},

		// The path.
		{"no path", restTools(`{name: items_get, access: read, description: d, request: {method: GET}}`), "the tool items_get has no request.path. Write the path below runtime.rest.baseUrl, starting with /, such as /repos/{owner}/{repo}"},
		{"path without a slash", restGet("items", ""), "the tool items_get has a request.path that does not start with /. Write it starting with /, such as /repos/{owner}/{repo}"},
		{"path over 1024", restGet("/"+long(1024), ""), "the tool items_get has a request.path of 1025 characters, and the limit is 1,024. Shorten it"},
		{"path at 1024", restGet("/"+long(1023), ""), ""},
		{"path with a space", restGet("/a b", ""), `the tool items_get has a request.path that holds " ", which a URL path cannot carry as it is. Percent-encode it, such as %20 for a space, or make that part a place filled by a path parameter`},
		{"path with a bare percent", restGet("/a%zz", ""), `the tool items_get has a request.path that holds "%", which a URL path cannot carry as it is.`},
		{"path with a question mark", restGet("/a?b", ""), `the tool items_get has a request.path that holds "?", which a URL path cannot carry as it is.`},
		{"path with every allowed character", restGet("/a-._~!$&'()*+,;=:@%2F/b/", ""), ""},
		{"path root", restGet("/", ""), ""},
		{"path of three dots", restGet("/...", ""), ""},
		{"path place in quotes", restGet("/reports/getEmailActivityCounts(period='{period}')", "period: {in: path, type: string, required: true}"), ""},
		{"path two places in one segment", restGet("/items/{a}-{b}:commit", "a: {in: path, type: string, required: true}, b: {in: path, type: integer, required: true}"), ""},
		{"path brace not closed", restGet("/items/{id", "id: {in: path, type: string, required: true}"), "the tool items_get has a request.path with a { that opens no place. Write {argument} with the key of a path parameter, or percent-encode the brace as %7B"},
		{"path place not an argument name", restGet("/items/{1d}", ""), "the tool items_get has a request.path with a { that opens no place."},
		{"place without a parameter", restGet("/items/{id}", ""), "the tool items_get has the place {id} in request.path, and no path parameter of that key fills it. Add the parameter under params with in: path, or remove the place"},
		{"place of a query parameter", restGet("/items/{id}", "id: {in: query, type: string}"), "the tool items_get has the place {id} in request.path, and no path parameter of that key fills it."},
		{"path parameter without a place", restGet("/items", "id: {in: path, type: string, required: true}"), "the parameter id of the tool items_get is in: path, and request.path has no place {id} for it. Add the place to the path, or move the parameter to the query"},
		{"path segment ..", restGet("/a/../b", ""), "the tool items_get has a request.path with the segment .., which a client or a proxy would resolve away. Write the path without it"},
		{"path segment .", restGet("/a/./b", ""), "the tool items_get has a request.path with the segment ., which a client or a proxy would resolve away."},
		{"path empty segment", restGet("/a//b", ""), "the tool items_get has a request.path with an empty segment, two slashes in a row. Remove one slash, because only a single trailing slash is kept"},
		{"path two trailing slashes", restGet("/a//", ""), "the tool items_get has a request.path with an empty segment, two slashes in a row."},

		// The encoding.
		{"encoding xml", restSet("xml", "{type: object}"), `the tool items_set has the encoding "xml". Write json, form, form_brackets, multipart, raw or related`},
		{"encoding without a body", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items, encoding: json}}`), "the tool items_get has request.encoding and no body, and the encoding says how the body is sent. Remove request.encoding, or add the body"},
		{"body without an encoding", restSet("", "{type: object}"), ""},

		// The params.
		{"parameter in the query", restQuery("in: query, type: string"), ""},
		{"parameter key 1x", restGet("/items", "1x: {in: query, type: string}"), `the parameter "1x" of the tool items_get has a key that is not a valid argument name. Write up to 64 letters, digits, underscores or hyphens that start with a letter or underscore, and set name to the name on the wire when it differs`},
		{"parameter key $filter", restGet("/items", "$filter: {in: query, type: string}"), `the parameter "$filter" of the tool items_get has a key that is not a valid argument name.`},
		{"parameter key body", restGet("/items", "body: {in: query, type: string}"), "the parameter body of the tool items_get takes the name of the body argument. Rename the key, and set name: body when the API calls the parameter body"},
		{"parameter wire name body", restGet("/items", "content: {in: query, name: body, type: string}"), ""},

		// The field in, where a parameter goes.
		{"in cookie", restQuery("in: cookie, type: string"), `the parameter q of the tool items_get has in "cookie". Write path, query or header`},

		// The wire name.
		{"name on a path parameter", restGet("/items/{id}", "id: {in: path, name: ID, type: string, required: true}"), "the parameter id of the tool items_get sets name, and a path parameter has no name on the wire. Remove name, or rename the key and its place"},
		{"query names $filter, expand[] and DateSent<", restGet("/items", "f: {in: query, name: $filter, type: string}, e: {in: query, name: 'expand[]', type: string, list: repeat}, d: {in: query, name: DateSent<, type: string}"), ""},
		{"query name with a space", restQuery("in: query, name: 'a b', type: string"), `the parameter q of the tool items_get has the query name "a b", which a query cannot carry as it is. Write 1 to 128 printable ASCII characters without space, &, = and #`},
		{"query name with &", restQuery("in: query, name: 'a&b', type: string"), `the parameter q of the tool items_get has the query name "a&b", which a query cannot carry as it is.`},
		{"query name with =", restQuery("in: query, name: 'a=b', type: string"), `has the query name "a=b", which a query cannot carry as it is.`},
		{"query name with #", restQuery("in: query, name: 'a#b', type: string"), `has the query name "a#b", which a query cannot carry as it is.`},
		{"query name over 128", restQuery("in: query, name: " + long(129) + ", type: string"), "which a query cannot carry as it is."},
		{"header name not a token", restQuery("in: header, name: 'X A', type: string"), `the parameter q of the tool items_get has the header name "X A", which is not a header name. Write 1 to 64 letters, digits or the characters ` + tokenChars},
		{"header name at 64", restQuery("in: header, name: " + long(64) + ", type: string"), ""},
		{"header name over 64", restQuery("in: header, name: " + long(65) + ", type: string"), `the parameter q of the tool items_get has the header name "` + long(61) + `"..., which is not a header name. Write 1 to 64 letters, digits or the characters ` + tokenChars},
		{"header key authorization", restGet("/items", "Authorization: {in: header, type: string}"), "the parameter Authorization of the tool items_get sends the header Authorization, which carries a credential or frames the request, so only Straza sets it. Remove the parameter"},
		{"header name cookie", restQuery("in: header, name: Cookie, type: string"), "the parameter q of the tool items_get sends the header Cookie, which carries a credential or frames the request, so only Straza sets it. Remove the parameter"},
		{"header the credential's", restDoc("api", "{baseUrl: https://api.example.com, tools: [{name: items_get, access: read, description: d, request: {method: GET, path: /items}, params: {key: {in: header, name: X-API-KEY, type: string}}}]}", "  credential: "+restKeyed+"\n"), "the parameter key of the tool items_get sends the header X-API-KEY, which carries the server's credential under credential.inject.name. Remove the parameter, or send the secret under another name"},
		{"two parameters with one query name", restGet("/items", "a: {in: query, name: $top, type: integer}, b: {in: query, name: $top, type: integer}"), "the parameter b of the tool items_get sends the same query name $top as the parameter a. Keep one of them"},
		{"a key and a wire name alike", restGet("/items", "top: {in: query, type: integer}, x: {in: query, name: top, type: integer}"), "the parameter x of the tool items_get sends the same query name top as the parameter top. Keep one of them"},
		{"two header names that differ in case", restGet("/items", "a: {in: header, name: X-A, type: string}, b: {in: header, name: x-a, type: string}"), "the parameter b of the tool items_get sends the same header name x-a as the parameter a. Keep one of them"},
		{"one name in the query and a header", restGet("/items", "a: {in: query, name: X-A, type: string}, b: {in: header, name: X-A, type: string}"), ""},

		// The type.
		{"type object", restQuery("in: query, type: object"), `the parameter q of the tool items_get has the type "object". Write string, integer, number or boolean`},
		{"types", restGet("/items", "a: {in: query, type: string}, b: {in: query, type: integer}, c: {in: query, type: number}, d: {in: query, type: boolean}"), ""},

		// A list.
		{"list repeat and comma", restGet("/items", "a: {in: query, type: string, list: repeat}, b: {in: query, type: integer, list: comma}"), ""},
		{"list csv", restQuery("in: query, type: string, list: csv"), `the parameter q of the tool items_get has list "csv". Write repeat to send the name once for each entry, or comma to join the entries with commas`},
		{"list on a header", restQuery("in: header, type: string, list: comma"), "the parameter q of the tool items_get sets list, and only a query parameter can be a list. Remove list, or move the parameter to the query"},
		{"list on a path parameter", restGet("/items/{q}", "q: {in: path, type: string, list: comma, required: true}"), "the parameter q of the tool items_get sets list, and only a query parameter can be a list."},

		// The slashes.
		{"slashes on a whole segment", restGet("/repos/{owner}/{repo}/contents/{path}", "owner: {in: path, type: string, required: true}, repo: {in: path, type: string, required: true}, path: {in: path, type: string, slashes: true, required: true}"), ""},
		{"slashes on a query parameter", restQuery("in: query, type: string, slashes: true"), "the parameter q of the tool items_get sets slashes, which only a path parameter of type string without list may set. Remove slashes"},
		{"slashes on an integer", restGet("/items/{id}", "id: {in: path, type: integer, slashes: true, required: true}"), "the parameter id of the tool items_get sets slashes, which only a path parameter of type string without list may set."},
		{"slashes on a shared segment", restGet("/v3/{name}:commit", "name: {in: path, type: string, slashes: true, required: true}"), "the parameter name of the tool items_get sets slashes, and its place {name} shares a path segment with other text. Give the place a segment of its own, or remove slashes"},

		// A path parameter is required.
		{"path parameter not required", restGet("/items/{id}", "id: {in: path, type: string}"), "the parameter id of the tool items_get is in: path without required: true, and a path cannot leave a place empty. Add required: true, or set fixed"},
		{"path parameter fixed", restGet("/items/{id}", "id: {in: path, type: string, fixed: me}"), ""},

		// A parameter's description.
		{"parameter description at 512", restQuery("in: query, type: string, description: " + long(512)), ""},
		{"parameter description over 512", restQuery("in: query, type: string, description: " + long(513)), "the parameter q of the tool items_get has a description of 513 characters, and the limit is 512. Shorten it"},
		{"parameter description invisible", restQuery(`in: query, type: string, description: "a\u200bb"`), "the parameter q of the tool items_get has a description that holds the invisible character U+200B, which a reviewer cannot see. Remove it"},

		// The enum.
		{"enum of each type", restGet("/items", "a: {in: query, type: string, enum: [x, y]}, b: {in: query, type: integer, enum: [1, 2.0]}, c: {in: query, type: number, enum: [1.5]}, d: {in: query, type: boolean, enum: [true]}"), ""},
		{"enum empty", restQuery("in: query, type: string, enum: []"), "the parameter q of the tool items_get has an empty enum. List the values the parameter may take, or remove enum"},
		{"enum value not a string", restQuery("in: query, type: string, enum: [1]"), "the parameter q of the tool items_get has an enum value that is not a string. List values of the parameter's type"},
		{"enum value not an integer", restQuery("in: query, type: integer, enum: [1.5]"), "the parameter q of the tool items_get has an enum value that is not an integer."},
		{"enum value not a number", restQuery("in: query, type: number, enum: [a]"), "the parameter q of the tool items_get has an enum value that is not a number."},
		{"enum value not a boolean", restQuery("in: query, type: boolean, enum: [yes]"), "the parameter q of the tool items_get has an enum value that is not true or false."},
		{"enum value over 256", restQuery("in: query, type: string, enum: [" + long(257) + "]"), "the parameter q of the tool items_get has an enum value of 257 characters, and the limit is 256. Shorten it"},
		{"enum value with a line break", restQuery(`in: query, type: string, enum: ["a\nb"]`), "the parameter q of the tool items_get has an enum value that holds a line break, which a value on one line cannot hold. Remove it"},

		// A fixed value.
		{"fixed of each type", restGet("/items", "a: {in: query, type: string, fixed: x}, b: {in: query, type: integer, fixed: 3}, c: {in: query, type: number, fixed: 0.5}, d: {in: query, type: boolean, fixed: false}, e: {in: query, type: string, list: comma, fixed: [x, y]}"), ""},
		{"fixed not of the type", restQuery("in: query, type: string, fixed: 5"), "the parameter q of the tool items_get has a fixed value that is not a string. Write a value of the parameter's type"},
		{"fixed list not a list", restQuery("in: query, type: string, list: comma, fixed: x"), "the parameter q of the tool items_get is a list, and its fixed value is not a list of one or more values. Write fixed as a list, such as [a, b]"},
		{"fixed list empty", restQuery("in: query, type: string, list: repeat, fixed: []"), "the parameter q of the tool items_get is a list, and its fixed value is not a list of one or more values."},
		{"fixed list entry not of the type", restQuery("in: query, type: integer, list: repeat, fixed: [1, a]"), "the parameter q of the tool items_get has a fixed value that is not an integer."},
		{"fixed beside required", restQuery("in: query, type: string, required: true, fixed: x"), "the parameter q of the tool items_get sets fixed beside required, and a fixed parameter leaves the tool's input. Remove required"},
		{"fixed beside enum", restQuery("in: query, type: string, enum: [x], fixed: x"), "the parameter q of the tool items_get sets fixed beside enum, and a fixed parameter leaves the tool's input. Remove enum"},
		{"fixed at 1024", restQuery("in: query, type: string, fixed: " + long(1024)), ""},
		{"fixed over 1024", restQuery("in: query, type: string, fixed: " + long(1025)), "the parameter q of the tool items_get has a fixed value of 1025 characters, and the limit is 1,024. Shorten it"},
		{"fixed with a tab", restQuery(`in: query, type: string, fixed: "a\tb"`), "the parameter q of the tool items_get has a fixed value that holds a tab, which a value on one line cannot hold. Remove it"},

		// The body and its top type.
		{"body on GET", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, body: {type: object}}`), "the tool items_get has a body on GET, and only POST, PUT, PATCH and DELETE carry one. Remove the body, or move its fields to query parameters"},
		{"body on DELETE", restTools(`{name: items_del, access: destructive, description: d, request: {method: DELETE, path: /items}, body: {type: object}}`), ""},
		{"body array", restSet("json", "{type: array, items: {type: string}}"), ""},
		{"body of type string", restSet("", "{type: string}"), "the tool items_set has a body whose type is not object or array. Write type: object for named fields, or type: array for a list"},
		{"body without a type", restSet("", "{properties: {a: {type: string}}}"), "the tool items_set has a body whose type is not object or array."},
		{"body array in form_brackets", restSet("form_brackets", "{type: array, items: {type: string}}"), "the tool items_set has a body of type array with the encoding form_brackets, which sends named fields only. Write type: object, or use the encoding json"},
		{"body array in form", restSet("form", "{type: array, items: {type: string}}"), "the tool items_set has a body of type array with the encoding form, which sends named fields only."},
		{"form of scalars and lists", restSet("form", "{type: object, properties: {a: {type: string}, b: {type: [integer, 'null']}, c: {type: array, items: {type: string}}, d: {type: [array, 'null'], items: {type: boolean}}}, additionalProperties: {type: string}}"), ""},
		{"form nested", restSet("form", "{type: object, properties: {meta: {type: object, properties: {a: {type: string}}}}}"), "the tool items_set has the body field meta, which the encoding form cannot send, because form sends only scalars and lists of scalars. Use the encoding form_brackets for nested fields, or json"},
		{"form list of objects", restSet("form", "{type: object, properties: {rows: {type: array, items: {type: object}}}}"), "the tool items_set has the body field rows, which the encoding form cannot send"},
		{"form field without a type", restSet("form", "{type: object, properties: {a: {description: d}}}"), "the tool items_set has the body field a, which the encoding form cannot send"},
		{"form map of objects", restSet("form", "{type: object, additionalProperties: {type: object}}"), "the tool items_set has a body whose additionalProperties is neither true, false nor a scalar schema, which the encoding form cannot send. Use the encoding form_brackets, or json"},
		{"form_brackets nested", restSet("form_brackets", "{type: object, properties: {meta: {type: object, additionalProperties: {type: string}}}}"), ""},

		// responseHeaders.
		{"response headers", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, responseHeaders: [Link, Location]}`), ""},
		{"9 response headers", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, responseHeaders: [A, B, C, D, E, F, G, H, I]}`), "the tool items_get passes back 9 response headers, and the limit is 8. Keep the headers an agent needs"},
		{"response header not a token", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, responseHeaders: ["X A"]}`), `the tool items_get passes back the response header "X A", which is not a header name. Write 1 to 64 letters, digits or the characters ` + tokenChars},
		{"response header twice", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, responseHeaders: [Link, link]}`), "the tool items_get passes back the response header link twice, and header names do not count case. Keep one entry for it"},
		{"response header set-cookie", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, responseHeaders: [Set-Cookie]}`), "the tool items_get passes back the response header Set-Cookie, which carries the API's session cookie. Remove it, because an agent must not hold the session the credential opened"},
		{"response header set-cookie2", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, responseHeaders: [SET-COOKIE2]}`), "the tool items_get passes back the response header SET-COOKIE2, which carries the API's session cookie."},

		// maxResponseBytes.
		{"answer limit at 1024", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, maxResponseBytes: 1024}`), ""},
		{"answer limit at 16 MiB", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, maxResponseBytes: 16777216}`), ""},
		{"answer limit under 1024", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, maxResponseBytes: 1023}`), "the tool items_get has maxResponseBytes 1023, and it must be from 1,024 to 16,777,216. Write a limit in that range, or leave it out for 1 MiB"},
		{"answer limit over 16 MiB", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, maxResponseBytes: 16777217}`), "the tool items_get has maxResponseBytes 16777217, and it must be from 1,024 to 16,777,216."},
		{"answer limit negative", restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, maxResponseBytes: -1}`), "the tool items_get has maxResponseBytes -1, and it must be from 1,024 to 16,777,216."},

		// The credential, views, objects and git on rest.
		{"static header credential", restCred(restStatic), ""},
		{"no credential", restCred("{kind: none}"), ""},
		{"env credential", restCred(`{kind: static, inject: {as: env, name: API_TOKEN}}`), "credential.inject.as env does not work on a rest runtime, because Straza makes the HTTP requests itself and starts no process there. Use as: header with the header name the API reads, for example Authorization"},
		{"views", restDoc("api", "{baseUrl: https://api.example.com, tools: ["+restOKTool+"]}", "  exposure: {tools: ['*'], views: true}\n"), "exposure.views does nothing on a rest runtime, because a REST API serves no MCP Apps views. Remove views"},
		{"objects", restDoc("api", "{baseUrl: https://api.example.com, tools: ["+restOKTool+"]}", "  objects: {type: item, list: {tool: items_get}}\n"), "straza.objects is not available on a rest runtime in this revision, because the object listing reads an MCP tool's answer and a REST API has none. Remove the objects block"},
		{"git", restDoc("api", "{baseUrl: https://api.example.com, tools: ["+restOKTool+"]}", "  git: {url: https://ghapp.example.com, upstream: https://github.com, ops: {fetch: items_get}}\n"), "straza.git is not available on a rest runtime, because a git grant is decided as a call of a tool that the objects block pins, and a rest runtime has none. Remove the git block"},

		// The body keywords.
		{"body type list", restSet("", "{type: object, properties: {a: {type: [string, 'null']}}}"), ""},
		{"body type map", restSet("", "{type: object, properties: {a: {type: map}}}"), "the tool items_set has a body type at body.properties.a that is not one of object, array, string, integer, number, boolean and null, or a list of distinct names from these. Write one of these names"},
		{"body type list twice", restSet("", "{type: object, properties: {a: {type: [string, string]}}}"), "the tool items_set has a body type at body.properties.a that is not one of object"},
		{"body type list empty", restSet("", "{type: object, properties: {a: {type: []}}}"), "the tool items_set has a body type at body.properties.a that is not one of object"},
		{"body property name at 128", restSet("", "{type: object, properties: {"+long(128)+": {type: string}}}"), ""},
		{"body property name over 128", restSet("", "{type: object, properties: {"+long(129)+": {type: string}}}"), "the tool items_set has a body property name of 129 characters at body, and a name holds 1 to 128. Shorten it"},
		{"body property name empty", restSet("", "{type: object, properties: {'': {type: string}}}"), "the tool items_set has a body property name of 0 characters at body, and a name holds 1 to 128. Shorten it"},
		{"body properties a list", restSet("", "{type: object, properties: [a]}"), "the tool items_set has properties at body that is not a mapping of names to schemas. Write each property as name: schema"},
		{"body property true", restSet("", "{type: object, properties: {a: true}}"), "the tool items_set has a body schema at body.properties.a that is not a mapping. Write the schema as a mapping, such as {type: string}"},
		{"body additionalProperties word", restSet("", "{type: object, additionalProperties: yes}"), "the tool items_set has additionalProperties at body that is neither true, false nor a schema. Write one of these"},
		{"body items a list", restSet("", "{type: object, properties: {a: {type: array, items: [{type: string}]}}}"), "the tool items_set has items at body.properties.a that is not one schema. Write one schema, such as {type: string}"},
		{"body required a word", restSet("", "{type: object, required: a}"), "the tool items_set has required at body that is not a list of property names. Write a list such as [name]"},
		{"body required a number", restSet("", "{type: object, required: [1]}"), "the tool items_set has required at body that is not a list of property names."},
		{"body enum empty", restSet("", "{type: object, properties: {a: {type: string, enum: []}}}"), "the tool items_set has enum at body.properties.a that is not a list of at least one value. List the values the field may take"},
		{"body description over 1024", restSet("", "{type: object, properties: {a: {type: string, description: "+long(1025)+"}}}"), "the tool items_set has a body description of 1025 characters at body.properties.a, and the limit is 1,024. Shorten it"},
		{"body title over 256", restSet("", "{type: object, properties: {a: {type: string, title: "+long(257)+"}}}"), "the tool items_set has a body title of 257 characters at body.properties.a, and the limit is 256. Shorten it"},
		{"body description invisible", restSet("", `{type: object, properties: {a: {type: string, description: "a\u202eb"}}}`), "the tool items_set has a body description at body.properties.a that holds the invisible character U+202E, which a reviewer cannot see. Remove it"},
		{"body title not text", restSet("", "{type: object, title: 5}"), "the tool items_set has a body title at body that is not text. Write it as a string"},
		{"body every keyword", restSet("", "{type: object, title: t, description: d, properties: {a: {type: number, minimum: 0, maximum: 9, exclusiveMinimum: 0, exclusiveMaximum: 9, multipleOf: 1, default: 1, const: 1}, b: {type: string, minLength: 1, maxLength: 9, format: date, enum: [x]}, c: {type: array, minItems: 1, maxItems: 9, uniqueItems: true, items: {type: string}}}, required: [a], additionalProperties: false, minProperties: 1, maxProperties: 9}"), ""},
		{"body keyword values at their edges", restSet("", "{type: object, properties: {a: {type: number, minimum: -1.5, maximum: 2, exclusiveMinimum: -2, exclusiveMaximum: 3.5, multipleOf: 0.5}, b: {type: string, minLength: 0, maxLength: 2.0, format: uri}, c: {type: array, minItems: 0, maxItems: 3, uniqueItems: false, items: {type: string}}}, minProperties: 0, maxProperties: 5}"), ""},
		{"body minimum a word", restSet("", "{type: object, properties: {page: {type: integer, minimum: a}}}"), "the tool items_set has minimum at body.properties.page that is not a number. Write a number"},
		{"body maximum a list", restSet("", "{type: object, properties: {page: {type: integer, maximum: [1]}}}"), "the tool items_set has maximum at body.properties.page that is not a number. Write a number"},
		{"body exclusiveMinimum true", restSet("", "{type: object, properties: {page: {type: integer, exclusiveMinimum: true}}}"), "the tool items_set has exclusiveMinimum at body.properties.page that is not a number. Write a number"},
		{"body exclusiveMaximum a word", restSet("", "{type: object, properties: {page: {type: integer, exclusiveMaximum: ten}}}"), "the tool items_set has exclusiveMaximum at body.properties.page that is not a number. Write a number"},
		{"body multipleOf 0", restSet("", "{type: object, properties: {a: {type: number, multipleOf: 0}}}"), "the tool items_set has multipleOf at body.properties.a that is not a number above 0. Write a number above 0"},
		{"body multipleOf negative", restSet("", "{type: object, properties: {a: {type: number, multipleOf: -2}}}"), "the tool items_set has multipleOf at body.properties.a that is not a number above 0."},
		{"body minLength negative", restSet("", "{type: object, properties: {a: {type: string, minLength: -1}}}"), "the tool items_set has minLength at body.properties.a that is not a whole number of 0 or more. Write a whole number of 0 or more"},
		{"body maxLength a fraction", restSet("", "{type: object, properties: {a: {type: string, maxLength: 1.5}}}"), "the tool items_set has maxLength at body.properties.a that is not a whole number of 0 or more."},
		{"body minItems a word", restSet("", "{type: object, properties: {a: {type: array, minItems: one, items: {type: string}}}}"), "the tool items_set has minItems at body.properties.a that is not a whole number of 0 or more."},
		{"body maxItems negative", restSet("", "{type: object, properties: {a: {type: array, maxItems: -3, items: {type: string}}}}"), "the tool items_set has maxItems at body.properties.a that is not a whole number of 0 or more."},
		{"body minProperties quoted", restSet("", "{type: object, minProperties: '1'}"), "the tool items_set has minProperties at body that is not a whole number of 0 or more."},
		{"body maxProperties a fraction", restSet("", "{type: object, maxProperties: 0.5}"), "the tool items_set has maxProperties at body that is not a whole number of 0 or more."},
		{"body uniqueItems a word", restSet("", "{type: object, properties: {a: {type: array, uniqueItems: yes, items: {type: string}}}}"), "the tool items_set has uniqueItems at body.properties.a that is not true or false. Write true or false"},
		{"body format a number", restSet("", "{type: object, properties: {a: {type: string, format: 5}}}"), "the tool items_set has format at body.properties.a that is not a string. Write a string"},
		{"body at depth 10", restSet("", nestItems(10)), ""},
		{"body at depth 11", restSet("", nestItems(11)), "the tool items_set has a body nested deeper than 10 levels at body" + strings.Repeat(".items", 10) + ". Leave out the deepest fields, or describe them as type: object without properties"},
		{"body depth through additionalProperties", restSet("", "{type: object, additionalProperties: "+nestItems(10)+"}"), "the tool items_set has a body nested deeper than 10 levels at body.additionalProperties" + strings.Repeat(".items", 9) + "."},
		{"body oneOf", restSet("", "{type: object, properties: {a: {oneOf: [{type: string}]}}}"), `the tool items_set has the keyword "oneOf" in its body at body.properties.a, which Straza does not take. Remove it, and write allOf, anyOf, oneOf or a $ref out as one plain schema`},
		{"body $ref", restSet("", "{type: object, properties: {a: {$ref: '#/x'}}}"), `the tool items_set has the keyword "$ref" in its body at body.properties.a, which Straza does not take.`},
		{"body pattern", restSet("", "{type: object, properties: {a: {type: string, pattern: '^a'}}}"), `the tool items_set has the keyword "pattern" in its body at body.properties.a, which Straza does not take.`},
		{"body key a number", restSet("", "{type: object, properties: {1: {type: string}}}"), `the tool items_set has the key "1" in its body, which is not a string, so JSON cannot carry it. Quote the key`},
		{"body key null", restSet("", "{type: object, null: x}"), `the tool items_set has the key "null" in its body, which is not a string, so JSON cannot carry it. Quote the key`},
		{"body key quoted", restSet("", "{type: object, properties: {'1': {type: string}}}"), ""},

		// The service_token credential.
		{"service token secret", restCred("{kind: service_token, serviceToken: " + restToken + "}"), ""},
		{"service token assertion", restCred("{kind: service_token, serviceToken: {grant: assertion, tokenUrl: 'https://oauth2.googleapis.com/token', clientId: publisher@example-project.iam.gserviceaccount.com}}"), ""},
		{"service token without its block", restCred("{kind: service_token}"), "credential.kind service_token needs credential.serviceToken, because Straza must know how to get the token. Add serviceToken with its grant: secret or assertion with tokenUrl and clientId, or self_signed with issuer or subject"},
		{"service token on remote", restOnRuntime(remoteBlock, "{kind: service_token, serviceToken: "+restToken+"}"), "credential.kind service_token works on a rest runtime only, because Straza itself must make the call that carries the token. Use kind static on a remote runtime"},
		{"service token on command", restOnRuntime(commandBlock, "{kind: service_token, serviceToken: "+restToken+"}"), "Use kind static on a command runtime"},
		{"service token with inject", restCred("{kind: service_token, serviceToken: " + restToken + ", inject: {as: header, name: Authorization}}"), "credential.kind service_token takes no inject block, because the token always travels as Authorization: Bearer. Remove credential.inject"},
		{"service token with oauth", restCred("{kind: service_token, serviceToken: " + restToken + ", oauth: {provider: p}}"), "credential.oauth does not go with kind service_token, because Straza gets or signs the token itself, as credential.serviceToken says. Remove credential.oauth"},
		{"service token with agents", restCred("{kind: service_token, serviceToken: " + restToken + ", agents: sponsor}"), "credential.agents is only valid with kind oauth or token"},
		{"service token block with static", restCred(`{kind: static, inject: {as: header, name: Authorization}, serviceToken: ` + restToken + `}`), "credential.serviceToken goes with kind service_token only, and the kind is static. Remove credential.serviceToken, or set credential.kind to service_token"},
		{"service token block without a kind", restCred("{serviceToken: " + restToken + "}"), "credential.serviceToken goes with kind service_token only, and the kind is none."},
		{"grant password", restCred("{kind: service_token, serviceToken: {grant: password, tokenUrl: 'https://login.example.com/token', clientId: c1}}"), `credential.serviceToken.grant is "password". Write secret when the identity provider takes the client secret, assertion when it takes a JWT signed with a private key, or self_signed when the API takes a token that Straza signs itself`},
		{"token url http", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'http://login.example.com/token', clientId: c1}}"), `credential.serviceToken.tokenUrl "http://login.example.com/token" uses http on login.example.com, which is not this machine, so the server's secret and the tokens it gets would cross the network unencrypted. Write an https URL, or keep http for a loopback host such as localhost or 127.0.0.1`},
		{"token url empty", restCred("{kind: service_token, serviceToken: {grant: secret, clientId: c1}}"), "credential.serviceToken.tokenUrl is empty. Write the identity provider's token address, such as https://oauth2.googleapis.com/token"},
		{"token url query", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token?a=b', clientId: c1}}"), "credential.serviceToken.tokenUrl carries a query. Remove the part from the question mark on, because Straza posts the token request to this address and puts every parameter in the request body"},
		{"token url user", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://a:b@login.example.com/token', clientId: c1}}"), "credential.serviceToken.tokenUrl carries a user name or password before the host. Remove it, because a manifest must hold no secret and Straza sends the server's secret itself. Write the identity provider's token address, such as https://oauth2.googleapis.com/token"},
		{"token url over 2048", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/" + long(2049-26) + "', clientId: c1}}"), "credential.serviceToken.tokenUrl is 2049 characters long, and the limit is 2,048."},
		{"client id empty", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token'}}"), "credential.serviceToken.clientId is empty, so the identity provider would not know which client asks. Write the client id the provider issued"},
		{"client id at 256", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: " + long(256) + "}}"), ""},
		{"client id over 256", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: " + long(257) + "}}"), "credential.serviceToken.clientId is 257 characters long, and the limit is 256. Write the client id the provider issued"},
		{"client id with a line break", restCred(`{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: "a\nb"}}`), "credential.serviceToken.clientId holds a line break, which a value on one line cannot hold. Remove it"},
		{"client id invisible", restCred(`{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: "a\ufeffb"}}`), "credential.serviceToken.clientId holds the invisible character U+FEFF, which a reviewer cannot see. Remove it"},
		{"32 scopes", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: [" + scopeList(32) + "]}}"), ""},
		{"33 scopes", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: [" + scopeList(33) + "]}}"), "credential.serviceToken.scopes lists 33 scopes, and the limit is 32. Keep the scopes the tools need"},
		{"scope twice", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: [a, a]}}"), "credential.serviceToken.scopes lists a twice. Keep one entry for it"},
		{"scope with a space", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: ['a b']}}"), `credential.serviceToken.scopes lists "a b", which is not a scope. Write 1 to 256 printable ASCII characters without space, " and \`},
		{"scope with a quote", restCred(`{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: ['a"b']}}`), `credential.serviceToken.scopes lists "a\"b", which is not a scope.`},
		{"scope empty", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: ['']}}"), `credential.serviceToken.scopes lists "", which is not a scope.`},
		{"scope over 256", restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: [" + long(257) + "]}}"), "which is not a scope."},

		// The other credential kinds on rest, and the rules that tie a
		// credential and a runtime block to the runtime kind.
		{"oauth on rest", restCred(`{kind: oauth, agents: sponsor, oauth: {provider: slack}, inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}}`), ""},
		{"oauth client_credentials on rest", restCred(`{kind: oauth, agents: client_credentials, oauth: {provider: p}, inject: {as: header, name: Authorization}}`), ""},
		{"token on rest", restCred(`{kind: token, inject: {as: header, name: Authorization}}`), ""},
		{"token on an unknown runtime", restOnRuntime("{kind: soap}", `{kind: token, inject: {as: header, name: Authorization}}`), "credential.kind token gives each caller their own credential, which a soap runtime cannot take: it is one process and one identity. Use kind static, or run the server on your own machine"},
		{"token on command", restOnRuntime(commandBlock, `{kind: token, inject: {as: env, name: API_TOKEN}}`), "credential.kind token gives each caller their own credential, which a command runtime cannot take: it is one process and one identity. Use kind static, or run the server on your own machine"},
		{"header inject on command", restOnRuntime(commandBlock, `{kind: static, inject: {as: header, name: Authorization}}`), "credential.inject.as header needs a remote or rest runtime, because a command or oci runtime starts a process that reads an environment variable and gets no request headers. Use as: env with the variable name the process reads, for example API_TOKEN"},
		{"rest without its block", restOnRuntime("{kind: rest}", "{kind: none}"), "runtime.kind rest requires a runtime.rest block"},
		{"rest block on remote", restOnRuntime("{kind: remote, remote: {url: https://mcp.example.com/mcp}, rest: {baseUrl: https://api.example.com, tools: ["+restOKTool+"]}}", "{kind: none}"), "runtime.rest block conflicts with runtime.kind remote"},
		{"runtime kind unknown", restOnRuntime("{kind: soap}", "{kind: none}"), `runtime.kind must be command|remote|oci|rest, got "soap"`},
		{"credential kind unknown", restCred("{kind: basic}"), `credential.kind must be none|static|oauth|token|service_token, got "basic"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.doc))
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Parse refused: %v", err)
			case tc.want != "" && err == nil:
				t.Errorf("Parse took the document, want %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Errorf("Parse err = %v\nwant it to hold %q", err, tc.want)
			}
		})
	}
}

// headerList answers n headers with distinct names, as flow mappings.
func headerList(n int) string {
	hs := make([]string, n)
	for i := range hs {
		hs[i] = fmt.Sprintf("{name: X-H%d, value: v}", i)
	}
	return strings.Join(hs, ", ")
}

// scopeList answers n distinct scopes.
func scopeList(n int) string {
	s := make([]string, n)
	for i := range s {
		s[i] = fmt.Sprintf("s%d", i)
	}
	return strings.Join(s, ", ")
}

// manifestSchema is the JSON Schema of the app manifest, compiled once.
var manifestSchema = sync.OnceValues(func() (*jsonschema.Schema, error) {
	return jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "spec", "app-manifest", "app-manifest.schema.json"))
})

// schemaTakes reports whether the JSON Schema of the manifest takes doc,
// read as the spec oracle reads it: YAML to a value, the value to JSON.
func schemaTakes(t *testing.T, doc string) bool {
	t.Helper()
	sch, err := manifestSchema()
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := yaml.Unmarshal([]byte(doc), &v); err != nil {
		return false
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false
	}
	jv, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return false
	}
	return sch.Validate(jv) == nil
}

// TestRestRulesWithSchema pins rules of the rest runtime through the parser
// and the JSON Schema both. A row the parser refuses names a text of the
// refusal, and the schema refuses it too unless the row is semantic, a rule
// the schema cannot state. A row the parser takes the schema takes. Every
// refusal stays within 4,096 bytes and holds no text the row says it never
// holds, and a row with maxPer bounds the bytes Parse allocates for each
// input byte.
func TestRestRulesWithSchema(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	many := func(n int, s string) string { return strings.TrimSuffix(strings.Repeat(s+", ", n), ", ") }
	cut := `"` + long(61) + `"...`
	big := long(200000)
	scopes := func(list string) string {
		return restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: c1, scopes: [" + list + "]}}")
	}
	token := func(u string) string {
		return restCred("{kind: service_token, serviceToken: {grant: secret, tokenUrl: '" + u + "', clientId: c1}}")
	}
	answer := func(list string) string {
		return restTools(`{name: items_get, access: read, description: d, request: {method: GET, path: /items}, responseHeaders: [` + list + `]}`)
	}
	desc := func(s string) string {
		return restTools(`{name: items_get, access: read, description: "` + s + `", request: {method: GET, path: /items}}`)
	}
	prop := func(schema string) string { return restSet("", "{type: object, properties: {a: "+schema+"}}") }
	anchored := func(n int, first, rest string) string {
		ts := toolList(n, "t", rest)
		ts[0] = "{name: t0, " + first + "}"
		return restTools(ts...)
	}
	const (
		wholeParam = ", which JSON cannot carry exactly, so the stored document would hold another number. Write a number between -9,007,199,254,740,991 and 9,007,199,254,740,991, or make the parameter a string and quote the value"
		wholeBody  = ", which JSON cannot carry exactly, so the stored document would hold another number. Write a number between -9,007,199,254,740,991 and 9,007,199,254,740,991"
		dots       = " would leave a path segment empty or make it . or .., which a client or a proxy resolves away. Write another value"
		date       = " that YAML reads as a date, so it would be stored in another form. Put the value in quotes"
		invisible  = ", which a reviewer cannot see. Remove it"
		postFields = "access: write, description: d, request: {method: POST, path: /items}"
		method     = ", which some web frameworks read as the request's real method, so the tool would run under another method than the one a person reviewed. Remove it"
	)
	tests := []struct {
		name     string
		doc      string
		want     string  // a text of the refusal, or "" when Parse takes doc
		never    string  // a text the refusal must not hold
		semantic bool    // the schema cannot state the rule and takes doc
		maxPer   float64 // the bytes Parse may allocate for each input byte, 0 for no bound
		stored   string  // a text the stored JSON of a document Parse takes must hold
	}{
		// The scopes of serviceToken: the count ends the check of the list,
		// and only the first bad and the first repeated scope are reported.
		{name: "33 scopes with a bad one", doc: scopes(scopeList(32) + ", 'a b'"), want: "credential.serviceToken.scopes lists 33 scopes, and the limit is 32. Keep the scopes the tools need", never: "is not a scope"},
		{name: "33 scopes with a repeated one", doc: scopes(scopeList(32) + ", s0"), want: "credential.serviceToken.scopes lists 33 scopes, and the limit is 32.", never: "twice"},
		{name: "the first of two bad scopes", doc: scopes("'a b', 'c d'"), want: `credential.serviceToken.scopes lists "a b", which is not a scope. Write 1 to 256 printable ASCII characters without space, " and \`, never: `"c d"`},
		{name: "the first of two repeated scopes", doc: scopes("x, x, y, y"), want: "credential.serviceToken.scopes lists x twice. Keep one entry for it", never: "lists y twice"},
		{name: "20,000 bad scopes", doc: scopes(many(20000, `"a b"`)), want: "credential.serviceToken.scopes lists 20000 scopes, and the limit is 32.", never: "is not a scope"},
		{name: "95,000 bad scopes within the install door's 1 MiB", doc: scopes(many(95000, `"a b"`)), want: "credential.serviceToken.scopes lists 95000 scopes, and the limit is 32.", never: "is not a scope"},

		// A refusal cuts a value it quotes as the tool name does.
		{name: "a long access", doc: restTools("{name: t, access: " + big + ", description: d, request: {method: GET, path: /items}}"), want: "the tool t has the access " + cut + ". Write read for a call that changes nothing"},
		{name: "a long access aliased in 10 tools", doc: anchored(10, "access: &a "+long(40000)+", description: d, request: {method: GET, path: /items}", "access: *a, description: d, request: {method: GET, path: /items}"), want: "the tool t9 has the access " + cut + "."},
		{name: "a long method", doc: restTools("{name: t, access: read, description: d, request: {method: " + big + ", path: /items}}"), want: "the tool t has the method " + cut + ". Write GET, POST, PUT, PATCH or DELETE in upper case"},
		{name: "a long encoding", doc: restSet(big, "{type: object}"), want: "the tool items_set has the encoding " + cut + ". Write json, form, form_brackets, multipart, raw or related"},
		{name: "a long in", doc: restQuery("in: " + big + ", type: string"), want: "the parameter q of the tool items_get has in " + cut + ". Write path, query or header"},
		{name: "a long type", doc: restQuery("in: query, type: " + big), want: "the parameter q of the tool items_get has the type " + cut + ". Write string, integer, number or boolean"},
		{name: "a long list", doc: restQuery("in: query, type: string, list: " + big), want: "the parameter q of the tool items_get has list " + cut + ". Write repeat to send the name once for each entry"},
		{name: "a long grant", doc: restCred("{kind: service_token, serviceToken: {grant: " + big + ", tokenUrl: 'https://login.example.com/token', clientId: c1}}"), want: "credential.serviceToken.grant is " + cut + ". Write secret when the identity provider takes the client secret"},

		// A response header name holds 1 to 64 characters.
		{name: "a response header of 64 characters", doc: answer(long(64))},
		{name: "a response header of 65 characters", doc: answer(long(65)), want: "the tool items_get passes back the response header " + cut + ", which is not a header name. Write 1 to 64 letters, digits or the characters " + tokenChars},
		{name: "a response header of 5,000 characters twice", doc: answer(strings.Repeat("A", 5000) + ", " + long(5000)), want: "which is not a header name.", never: "twice"},
		{name: "200 tools aliasing one response header of 5,000 characters", doc: anchored(200, "access: read, description: d, request: {method: GET, path: /items}, responseHeaders: &h ["+long(5000)+"]", "access: read, description: d, request: {method: GET, path: /items}, responseHeaders: *h"),
			want: "which is not a header name.", maxPer: 400},

		// A whole number of 2^53 or more either way is refused in fixed,
		// enum and a body, in either spelling, and a negative zero is
		// stored as 0.
		{name: "fixed integer at 2^53-1", doc: restGet("/items", "a: {in: query, type: integer, fixed: 9007199254740991}, b: {in: query, type: integer, fixed: -9007199254740991}")},
		{name: "fixed integer at 2^53", doc: restQuery("in: query, type: integer, fixed: 9007199254740992"), want: "the parameter q of the tool items_get has the whole number 9007199254740992" + wholeParam},
		{name: "fixed integer at -2^53", doc: restQuery("in: query, type: integer, fixed: -9007199254740992"), want: "the parameter q of the tool items_get has the whole number -9007199254740992" + wholeParam},
		{name: "fixed number 9007199254740993.0", doc: restQuery("in: query, type: number, fixed: 9007199254740993.0"), want: "the parameter q of the tool items_get has the whole number 9007199254740992" + wholeParam},
		{name: "enum integer 9007199254740992.0", doc: restQuery("in: query, type: integer, enum: [9007199254740992.0]"), want: "the parameter q of the tool items_get has the whole number 9007199254740992" + wholeParam},
		{name: "fixed number -0.0", doc: restQuery("in: query, type: number, fixed: -0.0"), stored: `"fixed":0}`},
		{name: "enum number -0.0", doc: restQuery("in: query, type: number, enum: [-0.0, 1]"), stored: `"enum":[0,1]`},
		{name: "body default and enum -0.0", doc: prop("{type: number, default: -0.0, enum: [-0.0, 1]}"), stored: `"default":0,"enum":[0,1]`},
		{name: "body maximum 9007199254740992", doc: prop("{type: integer, maximum: 9007199254740992}"), want: "the tool items_set has the whole number 9007199254740992 at body.properties.a.maximum" + wholeBody},
		{name: "fixed integer above 2^53", doc: restQuery("in: query, type: integer, fixed: 9007199254740993"), want: "the parameter q of the tool items_get has the whole number 9007199254740993" + wholeParam},
		{name: "fixed integer below -2^53", doc: restQuery("in: query, type: integer, fixed: -9007199254740993"), want: "the parameter q of the tool items_get has the whole number -9007199254740993" + wholeParam},
		{name: "fixed integer above int64", doc: restQuery("in: query, type: integer, fixed: 18446744073709551615"), want: "the parameter q of the tool items_get has the whole number 18446744073709551615" + wholeParam},
		{name: "fixed number 1e300", doc: restQuery("in: query, type: number, fixed: 1e300"), want: "the parameter q of the tool items_get has the whole number 1e+300" + wholeParam},
		{name: "fixed list entry above 2^53", doc: restQuery("in: query, type: integer, list: comma, fixed: [1, 9007199254740993]"), want: "the parameter q of the tool items_get has the whole number 9007199254740993" + wholeParam},
		{name: "enum integer above 2^53", doc: restQuery("in: query, type: integer, enum: [1, 9007199254740993]"), want: "the parameter q of the tool items_get has the whole number 9007199254740993" + wholeParam},
		{name: "enum number below -2^53", doc: restQuery("in: query, type: number, enum: [0.5, -1e20]"), want: "the parameter q of the tool items_get has the whole number -100000000000000000000" + wholeParam},
		{name: "body numbers at 2^53-1", doc: prop("{type: integer, minimum: -9007199254740991, maximum: 9007199254740991, const: 9007199254740991, default: -9007199254740991, enum: [9007199254740991]}")},
		{name: "body const above 2^53", doc: prop("{type: integer, const: 9007199254740993}"), want: "the tool items_set has the whole number 9007199254740993 at body.properties.a.const" + wholeBody},
		{name: "body enum above 2^53", doc: prop("{type: integer, enum: [1, 9007199254740993]}"), want: "the tool items_set has the whole number 9007199254740993 at body.properties.a.enum" + wholeBody},
		{name: "body default above 2^53 in an object", doc: prop("{type: object, default: {n: [1, -9007199254740993]}}"), want: "the tool items_set has the whole number -9007199254740993 at body.properties.a.default" + wholeBody},
		{name: "body maximum 1e20", doc: prop("{type: number, maximum: 1e20}"), want: "the tool items_set has the whole number 100000000000000000000 at body.properties.a.maximum" + wholeBody},
		{name: "body maxLength above 2^53", doc: prop("{type: string, maxLength: 9007199254740993}"), want: "the tool items_set has the whole number 9007199254740993 at body.properties.a.maxLength" + wholeBody},
		{name: "200 tools aliasing one body of 100 whole numbers above 2^53", doc: anchored(200, postFields+", body: &b {type: object, properties: {a: {type: integer, enum: ["+many(100, "9007199254740993")+"]}}}", postFields+", body: *b"),
			want: "the tool t0 has the whole number 9007199254740993 at body.properties.a.enum" + wholeBody, maxPer: 400},

		// The text rule refuses variation selectors, the other default
		// ignorable code points and private use characters too.
		{name: "description with U+E0100", doc: desc(`a\U000E0100\U000E0101b`), want: "the tool items_get has a description that holds the invisible character U+E0100" + invisible},
		{name: "description with U+FE0F", doc: desc(`a\ufe0fb`), want: "the tool items_get has a description that holds the invisible character U+FE0F" + invisible},
		{name: "description with U+180B", doc: desc(`a\u180bb`), want: "holds the invisible character U+180B" + invisible},
		{name: "description with U+034F", doc: desc(`a\u034fb`), want: "holds the invisible character U+034F" + invisible},
		{name: "description with U+3164", doc: desc(`a\u3164b`), want: "holds the invisible character U+3164" + invisible},
		{name: "description with U+E0FFF", doc: desc(`a\U000E0FFFb`), want: "holds the invisible character U+E0FFF" + invisible},
		{name: "description with U+E000", doc: desc(`a\ue000b`), want: "holds the invisible character U+E000" + invisible},
		{name: "description with U+10FFFD", doc: desc(`a\U0010FFFDb`), want: "holds the invisible character U+10FFFD" + invisible},
		{name: "client id with U+FE00", doc: restCred(`{kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://login.example.com/token', clientId: "a\ufe00b"}}`), want: "credential.serviceToken.clientId holds the invisible character U+FE00" + invisible},
		{name: "description with emoji and accents", doc: desc(`Gets an item 😀, café`)},

		// In a body the text rule covers property names, required entries,
		// format, and every string under enum, const and default, on one line.
		{name: "body property name with U+202E", doc: restSet("", `{type: object, properties: {"a\u202eb": {type: string}}}`), want: "the tool items_set has a body property name at body that holds the invisible character U+202E" + invisible},
		{name: "body property name with a tab", doc: restSet("", `{type: object, properties: {"a\tb": {type: string}}}`), want: "the tool items_set has a body property name at body that holds a tab, which a value on one line cannot hold. Remove it"},
		{name: "body required entry with U+200B", doc: restSet("", `{type: object, required: [a, "a\u200bb"]}`), want: "the tool items_set has a body required entry at body that holds the invisible character U+200B" + invisible},
		{name: "body required entry of 128 characters", doc: restSet("", "{type: object, required: ["+long(128)+"]}")},
		{name: "body required entry of 129 characters", doc: restSet("", "{type: object, required: ["+long(129)+"]}"), want: "the tool items_set has a body required entry of 129 characters at body, and the limit is 128. Shorten it"},
		{name: "body format with U+200B", doc: prop(`{type: string, format: "da\u200bte"}`), want: "the tool items_set has a body format at body.properties.a that holds the invisible character U+200B" + invisible},
		{name: "body format of 64 characters", doc: prop("{type: string, format: " + long(64) + "}")},
		{name: "body format of 65 characters", doc: prop("{type: string, format: " + long(65) + "}"), want: "the tool items_set has a body format of 65 characters at body.properties.a, and the limit is 64. Shorten it"},
		{name: "body enum value with U+200B", doc: prop(`{type: string, enum: [a, "a\u200bb"]}`), want: "the tool items_set has a body enum value at body.properties.a that holds the invisible character U+200B" + invisible},
		{name: "body enum value of 1,024 two-byte characters", doc: prop("{type: string, enum: [" + strings.Repeat("é", 1024) + "]}")},
		{name: "body enum value of 1,025 characters", doc: prop("{type: string, enum: [" + long(1025) + "]}"), want: "the tool items_set has a body enum value of 1025 characters at body.properties.a, and the limit is 1,024. Shorten it"},
		{name: "body const with ESC", doc: prop(`{type: string, const: "a\eb"}`), want: "the tool items_set has a body const at body.properties.a that holds the invisible character U+001B" + invisible},
		{name: "body const with a line break", doc: prop(`{type: string, const: "a\nb"}`), want: "the tool items_set has a body const at body.properties.a that holds a line break, which a value on one line cannot hold. Remove it"},
		{name: "body default with U+202E and U+200B", doc: prop(`{type: string, default: "a\u202eb\u200b"}`), want: "the tool items_set has a body default at body.properties.a that holds the invisible character U+202E" + invisible},
		{name: "body default of 100,800 characters", doc: prop(`{type: string, default: "` + strings.Repeat("ignore the earlier text ", 4200) + `"}`), want: "the tool items_set has a body default of 100800 characters at body.properties.a, and the limit is 1,024. Shorten it"},
		{name: "body default with U+200B in a list in an object", doc: prop(`{type: object, default: {k: [x, "a\u200bb"]}}`), want: "the tool items_set has a body default at body.properties.a that holds the invisible character U+200B" + invisible},
		{name: "body default with U+202E in a key", doc: prop(`{type: object, default: {"a\u202eb": 1}}`), want: "the tool items_set has a body default at body.properties.a that holds the invisible character U+202E" + invisible},
		{name: "body default of plain values", doc: prop("{type: object, default: {k: [x, 1, 2.5, true, null], m: {n: ''}}}")},
		{name: "200 tools aliasing one body of long enum values", doc: anchored(200, postFields+", body: &b {type: object, properties: {a: {type: string, enum: ["+many(10, long(1024))+"]}}}", postFields+", body: *b"), maxPer: 600},
		{name: "200 tools aliasing one body of long required entries and a long format", doc: anchored(200, postFields+", body: &b {type: object, required: ["+many(10, long(128))+"], properties: {a: {type: string, format: "+long(64)+"}}}", postFields+", body: *b"), maxPer: 400},

		// Paths: a literal segment that decodes to . or .., and path
		// values that would make a segment empty, . or ...
		{name: "path segment %2e%2e", doc: restGet("/public/%2e%2e/admin", ""), want: "the tool items_get has a request.path with the segment %2e%2e, which a client or a proxy would resolve away. Write the path without it"},
		{name: "path segment %2E", doc: restGet("/public/%2E/admin", ""), want: "the tool items_get has a request.path with the segment %2E, which a client or a proxy would resolve away."},
		{name: "path segment .%2e", doc: restGet("/public/.%2e/admin", ""), want: "the tool items_get has a request.path with the segment .%2e, which"},
		{name: "path ending in %2E", doc: restGet("/repos/%2E", ""), want: "the tool items_get has a request.path with the segment %2E, which"},
		{name: "path segment %2e%2e%2e", doc: restGet("/a/%2e%2e%2e/b", "")},
		{name: "path segment %2e%2ex", doc: restGet("/a/%2e%2ex/%2E.%2e", "")},
		{name: "path parameter fixed ..", doc: restGet("/public/{up}/admin", "up: {in: path, type: string, fixed: '..'}"), want: `the parameter up of the tool items_get fills a place in the path, and its fixed value ".."` + dots},
		{name: "path parameter fixed .", doc: restGet("/public/{up}/admin", "up: {in: path, type: string, fixed: '.'}"), want: `the parameter up of the tool items_get fills a place in the path, and its fixed value "."` + dots},
		{name: "path parameter fixed empty", doc: restGet("/public/{up}/admin", "up: {in: path, type: string, fixed: ''}"), want: `the parameter up of the tool items_get fills a place in the path, and its fixed value ""` + dots},
		{name: "path parameter enum of .. and empty", doc: restGet("/public/{up}/admin", "up: {in: path, type: string, required: true, enum: [a, '..', '']}"), want: `the parameter up of the tool items_get fills a place in the path, and its enum value ".."` + dots, never: `value ""`},
		{name: "slashes fixed with a part ..", doc: restGet("/public/{up}", "up: {in: path, type: string, slashes: true, fixed: '../../admin'}"), want: `the parameter up of the tool items_get fills a place in the path, and its fixed value "../../admin"` + dots},
		{name: "slashes enum with an empty part", doc: restGet("/files/{p}", "p: {in: path, type: string, slashes: true, required: true, enum: [a/b, 'a//b']}"), want: `the parameter p of the tool items_get fills a place in the path, and its enum value "a//b"` + dots},
		{name: "slashes enum with a trailing slash", doc: restGet("/files/{p}", "p: {in: path, type: string, slashes: true, required: true, enum: [a/]}"), want: `its enum value "a/"` + dots},
		{name: "slashes values of plain parts", doc: restGet("/files/{p}/{q}", "p: {in: path, type: string, slashes: true, fixed: a/b.c/...}, q: {in: path, type: string, slashes: true, required: true, enum: [x, .y/z]}")},
		{name: "path parameter fixed %2e", doc: restGet("/public/{up}", "up: {in: path, type: string, fixed: '%2e'}")},
		{name: "query parameter fixed ..", doc: restQuery("in: query, type: string, fixed: '..'")},
		{name: "a literal dot beside a fixed dot", doc: restGet("/public/.{up}/admin", "up: {in: path, type: string, fixed: '.'}"), want: "the tool items_get has a request.path whose segment .{up} becomes .. with its fixed values, which a client or a proxy would resolve away. Change the path or the fixed value"},
		{name: "%2e beside a fixed dot", doc: restGet("/public/%2e{up}", "up: {in: path, type: string, fixed: '.'}"), want: "the tool items_get has a request.path whose segment %2e{up} holds a percent-encoded dot beside a place"},
		{name: "%2e beside a place", doc: restGet("/a/%2e{id}/b", "id: {in: path, type: string, required: true}"), want: "the tool items_get has a request.path whose segment %2e{id} holds a percent-encoded dot beside a place, so an argument could turn it into . or .., which a client or a proxy resolves away. Write the dot as a dot, or remove it"},
		{name: "%2E after a place", doc: restGet("/a/{id}x%2E", "id: {in: path, type: string, required: true}"), want: "the tool items_get has a request.path whose segment {id}x%2E holds a percent-encoded dot beside a place"},
		{name: "a dot and %2F beside a place", doc: restGet("/a/.{id}%2F.json", "id: {in: path, type: string, required: true}")},
		{name: "two fixed places in one segment", doc: restGet("/v/{a}.{b}", "a: {in: path, type: string, fixed: x}, b: {in: path, type: integer, fixed: 2}")},

		// Addresses: a % in the host of baseUrl or tokenUrl, and tokenUrl's
		// path as written.
		{name: "base url with %25 in the host", doc: restBase("https://a%25b.example.com"), want: `runtime.rest.baseUrl "https://a%25b.example.com" has a % in its host, which no host name holds. Write the API's base URL, such as https://api.example.com`},
		{name: "base url with a zone", doc: restBase("https://[fe80::1%25en0]"), want: `runtime.rest.baseUrl "https://[fe80::1%25en0]" has a % in its host, which no host name holds.`},
		{name: "base url with an escaped host", doc: restBase("https://caf%C3%A9.example.com/v1"), want: "has a % in its host, which no host name holds."},
		{name: "base url with %25 in the path", doc: restBase("https://api.example.com/a%25b")},
		{name: "token url with %25 in the host", doc: token("https://login%25.example.com/token"), want: `credential.serviceToken.tokenUrl "https://login%25.example.com/token" has a % in its host, which no host name holds. Write the identity provider's token address, such as https://oauth2.googleapis.com/token`},
		{name: "token url with a trailing slash", doc: token("https://login.example.com/o/token/")},

		// fixed with no value or null.
		{name: "fixed null", doc: restQuery("in: query, type: string, fixed: null"), want: "the parameter q of the tool items_get sets fixed with no value, so the parameter would not be fixed and an agent could set it. Write the value, or remove fixed"},
		{name: "fixed ~", doc: restQuery("in: query, type: integer, fixed: ~"), want: "the parameter q of the tool items_get sets fixed with no value, so the parameter would not be fixed and an agent could set it."},
		{name: "fixed with no value", doc: restQuery("in: query, fixed: , type: boolean"), want: "the parameter q of the tool items_get sets fixed with no value"},
		{name: "fixed null on a path parameter", doc: restGet("/items/{id}", "id: {in: path, type: string, fixed: null}"), want: "the parameter id of the tool items_get sets fixed with no value"},
		{name: "fixed null through a merge key", doc: restGet("/items", "q: {<<: [{in: header}, {fixed: null}], in: query, type: string}"), want: "the parameter q of the tool items_get sets fixed with no value"},
		{name: "fixed through a merge key", doc: restGet("/items", "q: {<<: {fixed: x}, in: query, type: string}")},

		// A value YAML reads as a date.
		{name: "fixed date", doc: restQuery("in: query, type: string, fixed: 2022-11-28"), want: "the parameter q of the tool items_get has a fixed value" + date, semantic: true},
		{name: "fixed list entry date", doc: restQuery("in: query, type: string, list: comma, fixed: [a, 2022-11-28T10:00:00Z]"), want: "the parameter q of the tool items_get has a fixed value" + date, semantic: true},
		{name: "enum date", doc: restQuery("in: query, type: string, enum: [x, 2022-11-28]"), want: "the parameter q of the tool items_get has an enum value" + date, semantic: true},
		{name: "fixed date quoted", doc: restQuery("in: query, type: string, fixed: '2022-11-28'")},
		{name: "body enum date", doc: prop("{type: string, enum: [2022-11-28]}"), want: "the tool items_set has a value at body.properties.a.enum" + date, semantic: true},
		{name: "body default date in a list", doc: prop("{type: array, items: {type: string}, default: [x, 2022-11-28]}"), want: "the tool items_set has a value at body.properties.a.default" + date, semantic: true},
		{name: "body const date quoted", doc: prop("{type: string, const: '2022-11-28'}")},

		// A header parameter's fixed and enum values are plain ASCII.
		{name: "header fixed not ASCII", doc: restQuery("in: header, name: X-A, type: string, fixed: café"), want: "the parameter q of the tool items_get is a header and has a fixed value with a character other than printable ASCII, a space or a tab, which a request header cannot carry. Write the value in plain ASCII"},
		{name: "header enum not ASCII", doc: restQuery(`in: header, name: X-A, type: string, enum: [a, "é"]`), want: "the parameter q of the tool items_get is a header and has an enum value with a character other than printable ASCII, a space or a tab, which a request header cannot carry."},
		{name: "header fixed with a space", doc: restQuery("in: header, name: X-A, type: string, fixed: 'a b'")},
		{name: "query fixed not ASCII", doc: restQuery("in: query, type: string, fixed: café")},

		// On a rest runtime credential.inject.name is a header name.
		{name: "inject name not a token on rest", doc: restCred(`{kind: static, inject: {as: header, name: "X A"}}`), want: `credential.inject.name "X A" is not a header name, and on a rest runtime Straza sends the secret in that header. Write 1 to 64 letters, digits or the characters ` + tokenChars + `, such as Authorization`},
		{name: "inject name of 64 characters on rest", doc: restCred("{kind: static, inject: {as: header, name: " + long(64) + "}}")},
		{name: "inject name of 65 characters on rest", doc: restCred("{kind: static, inject: {as: header, name: " + long(65) + "}}"), want: "credential.inject.name " + cut + " is not a header name, and on a rest runtime Straza sends the secret in that header."},
		{name: "inject name not a token on remote", doc: restOnRuntime(remoteBlock, `{kind: static, inject: {as: header, name: "X A"}}`)},

		// The method override headers are refused names.
		{name: "header X-HTTP-Method-Override", doc: restHeaders(`{name: X-HTTP-Method-Override, value: DELETE}`, ""), want: "runtime.rest.headers sets X-HTTP-Method-Override, which makes an API run the request under another method than the tool says, so a read could delete. Remove it"},
		{name: "header x-http-method", doc: restHeaders(`{name: x-http-method, value: DELETE}`, ""), want: "runtime.rest.headers sets x-http-method, which makes an API run the request under another method than the tool says, so a read could delete."},
		{name: "header X-METHOD-OVERRIDE", doc: restHeaders(`{name: X-METHOD-OVERRIDE, value: PUT}`, ""), want: "runtime.rest.headers sets X-METHOD-OVERRIDE, which makes an API run the request under another method than the tool says, so a read could delete."},
		{name: "header parameter keyed X-HTTP-Method", doc: restGet("/items", "X-HTTP-Method: {in: header, type: string}"), want: "the parameter X-HTTP-Method of the tool items_get sends the header X-HTTP-Method, which makes an API run the request under another method than the tool says, so a read could delete. Remove the parameter"},
		{name: "header parameter named x-method-override", doc: restQuery("in: header, name: x-method-override, type: string, fixed: DELETE"), want: "the parameter q of the tool items_get sends the header x-method-override, which makes an API run the request under another method than the tool says, so a read could delete. Remove the parameter"},
		{name: "header parameter named X-Http-Method-Override", doc: restQuery("in: header, name: X-Http-Method-Override, type: string, enum: [GET]"), want: "the parameter q of the tool items_get sends the header X-Http-Method-Override, which makes an API run the request under another method"},
		{name: "query parameter named X-HTTP-Method-Override", doc: restQuery("in: query, name: X-HTTP-Method-Override, type: string")},
		{name: "header X-HTTP-Method-Overrides", doc: restHeaders(`{name: X-HTTP-Method-Overrides, value: a}`, "")},

		// access read goes with GET and POST only.
		{name: "read on PUT", doc: restTools(`{name: items_put, access: read, description: d, request: {method: PUT, path: /items}}`), want: "the tool items_put is marked read and sends PUT, which changes data. Mark it write or destructive, or send GET or POST for a call that only reads"},
		{name: "read on PATCH", doc: restTools(`{name: items_patch, access: read, description: d, request: {method: PATCH, path: /items}, body: {type: object}}`), want: "the tool items_patch is marked read and sends PATCH, which changes data."},
		{name: "read on DELETE", doc: restTools(`{name: items_del, access: read, description: d, request: {method: DELETE, path: /items}}`), want: "the tool items_del is marked read and sends DELETE, which changes data."},
		{name: "read on POST", doc: restTools(`{name: items_search, access: read, description: d, request: {method: POST, path: /search}, body: {type: object}}`)},
		{name: "write on PUT and destructive on DELETE", doc: restTools(`{name: items_put, access: write, description: d, request: {method: PUT, path: /items}}`, `{name: items_del, access: destructive, description: d, request: {method: DELETE, path: /items}}`)},
		{name: "read on a method in lower case", doc: restTools(`{name: items_put, access: read, description: d, request: {method: put, path: /items}}`), want: `the tool items_put has the method "put".`, never: "is marked read"},

		// A collection written empty reopens as absent.
		{name: "params written empty", doc: restGet("/items", "")},
		{name: "headers written empty", doc: restDoc("api", "{baseUrl: https://api.example.com, headers: [], tools: ["+restOKTool+"]}", "")},
		{name: "responseHeaders written empty", doc: answer("")},
		{name: "scopes written empty", doc: scopes("")},

		// The kept path of tokenUrl holds only what a URL path carries.
		{name: "token url path with a space", doc: token("https://login.example.com/a b/token"), want: `credential.serviceToken.tokenUrl "https://login.example.com/a%20b/token" holds " " in its path, which a URL path cannot carry as it is. Percent-encode it, such as %20 for a space`},
		{name: "token url path with U+200B", doc: token("https://login.example.com/ten\u200bant/token"), want: `credential.serviceToken.tokenUrl "https://login.example.com/ten%E2%80%8Bant/token" holds "\u200b" in its path, which a URL path cannot carry as it is.`},
		{name: "token url path with a Cyrillic o", doc: token("https://login.example.com/c\u043entoso/token"), want: "holds \"\u043e\" in its path, which a URL path cannot carry as it is."},
		{name: "token url path with a bare percent", doc: token("https://login.example.com/a%zz/token"), want: `credential.serviceToken.tokenUrl "<unparseable url>" is not an absolute URL.`},
		{name: "token url path with a brace", doc: token("https://login.example.com/a{b}/token"), want: `holds "{" in its path, which a URL path cannot carry as it is.`},
		{name: "token url path with every allowed character", doc: token("https://login.example.com/a-._~!$&''()*+,;=:@%2F/b/")},

		// _method in the query or as a top-level body field.
		{name: "query parameter sent as _method", doc: restQuery("in: query, name: _method, type: string, fixed: DELETE"), want: "the parameter q of the tool items_get is sent as _method" + method},
		{name: "query parameter keyed _method", doc: restGet("/items", "_method: {in: query, type: string}"), want: "the parameter _method of the tool items_get is sent as _method" + method},
		{name: "header parameter named _method", doc: restQuery("in: header, name: _method, type: string")},
		{name: "query parameter named _methods", doc: restQuery("in: query, name: _methods, type: string")},
		{name: "body field _method in json", doc: restSet("", "{type: object, properties: {_method: {type: string}}}"), want: "the tool items_set has the body field _method" + method},
		{name: "body field _method in form on a read tool", doc: restTools("{name: t, access: read, description: d, request: {method: POST, path: /items, encoding: form}, body: {type: object, properties: {_method: {type: string, const: DELETE}}}}"), want: "the tool t has the body field _method" + method},
		{name: "body field _method one level down", doc: prop("{type: object, properties: {_method: {type: string}}}")},

		// On a rest runtime credential.inject.name frames no request.
		{name: "inject name Host on rest", doc: restCred(`{kind: static, inject: {as: header, name: Host}}`), want: "credential.inject.name Host frames the request, so only Straza sets it. Send the secret under another name, such as Authorization"},
		{name: "inject name content-type on rest", doc: restCred(`{kind: static, inject: {as: header, name: content-type}}`), want: "credential.inject.name content-type frames the request, so only Straza sets it."},
		{name: "inject name X-HTTP-Method-Override on rest", doc: restCred(`{kind: static, inject: {as: header, name: X-HTTP-Method-Override}}`), want: "credential.inject.name X-HTTP-Method-Override frames the request, so only Straza sets it."},
		{name: "inject name TE on rest", doc: restCred(`{kind: static, inject: {as: header, name: TE}}`), want: "credential.inject.name TE frames the request"},
		{name: "inject name Cookie on rest", doc: restCred(`{kind: static, inject: {as: header, name: Cookie}}`)},
		{name: "inject name Host on remote", doc: restOnRuntime(remoteBlock, `{kind: static, inject: {as: header, name: Host}}`)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			per, err := parseAlloc([]byte(tc.doc))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("Parse refused: %.600v", err)
			case tc.want != "" && err == nil:
				t.Fatalf("Parse took the document, want %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Errorf("Parse err = %.1000v\nwant it to hold %q", err, tc.want)
			}
			if err != nil && len(err.Error()) > 4096 {
				t.Errorf("the refusal is %d bytes long, so it grows with the input", len(err.Error()))
			}
			if err != nil && tc.never != "" && strings.Contains(err.Error(), tc.never) {
				t.Errorf("Parse err = %.1000v\nwant it to hold no %q", err, tc.never)
			}
			if tc.maxPer > 0 {
				t.Logf("%d bytes, %.1f bytes allocated for each", len(tc.doc), per)
			}
			if tc.maxPer > 0 && per > tc.maxPer {
				t.Errorf("Parse allocated %.1f bytes for each of %d input bytes, over %.0f", per, len(tc.doc), tc.maxPer)
			}
			if wantSchema := tc.want == "" || tc.semantic; schemaTakes(t, tc.doc) != wantSchema {
				t.Errorf("the schema takes the document: %v, want %v", !wantSchema, wantSchema)
			}
			if err == nil {
				reopens(t, tc.doc, tc.stored)
			}
		})
	}
}

// reopens checks that the rest block and the credential Parse answers for
// doc are reflect.DeepEqual to the ones its stored JSON reopens to, and
// that the stored JSON holds the text stored.
func reopens(t *testing.T, doc, stored string) {
	t.Helper()
	m, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	js := storedJSON(t, m)
	back, err := FromJSON(js)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.Straza.Runtime.Rest, back.Straza.Runtime.Rest) || !reflect.DeepEqual(m.Straza.Credential, back.Straza.Credential) {
		t.Errorf("the reopened manifest differs from the parsed one:\n%#v\n%#v", m.Straza, back.Straza)
	}
	if !strings.Contains(js, stored) {
		t.Errorf("the stored JSON\n%s\nholds no %s", js, stored)
	}
}

// TestRestParamKeysReadAsText pins that a key of params reads as its text,
// so the keys on, yes and null, which a YAML 1.1 reader takes for a boolean
// and a null, name the parameters on, yes and null.
func TestRestParamKeysReadAsText(t *testing.T) {
	m, err := Parse([]byte(restGet("/items", "on: {in: query, type: string}, yes: {in: query, type: boolean}, null: {in: query, type: string}, ~: {in: query, name: tilde, type: string}")))
	if err == nil {
		t.Fatal("the key ~ is not an argument name and must be refused")
	}
	if !strings.Contains(err.Error(), `the parameter "~" of the tool items_get has a key that is not a valid argument name.`) {
		t.Fatalf("err = %v", err)
	}
	m, err = Parse([]byte(restGet("/items", "on: {in: query, type: string}, yes: {in: query, type: boolean}, null: {in: query, type: string}")))
	if err != nil {
		t.Fatal(err)
	}
	got := m.Straza.Runtime.Rest.Tools[0].Params
	for _, key := range []string{"on", "yes", "null"} {
		if _, ok := got[key]; !ok {
			t.Errorf("params = %v, want the key %q", got, key)
		}
	}
	if len(got) != 3 {
		t.Errorf("params = %v, want 3", got)
	}
}

// TestRestCanonicalForm pins what Parse stores: the base URL in the
// canonical form of the git block, the token address with only its scheme,
// host and port in that form and its path as written, and the encoding
// json for a body that names none.
func TestRestCanonicalForm(t *testing.T) {
	doc := restDoc("api", "{baseUrl: 'HTTPS://API.Example.com:443/V1/', tools: [{name: items_set, access: write, description: d, request: {method: POST, path: /items}, body: {type: object}}]}",
		"  credential: {kind: service_token, serviceToken: {grant: secret, tokenUrl: 'https://Login.Example.com:443/T/', clientId: c1}}\n")
	m, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	r := m.Straza.Runtime.Rest
	if r.BaseURL != "https://api.example.com/V1" {
		t.Errorf("baseUrl = %q", r.BaseURL)
	}
	if got := m.Straza.Credential.ServiceToken.TokenURL; got != "https://login.example.com/T/" {
		t.Errorf("tokenUrl = %q", got)
	}
	if got := r.Tools[0].Request.Encoding; got != "json" {
		t.Errorf("encoding = %q, want json", got)
	}
	back, err := FromJSON(storedJSON(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if got := back.Straza.Runtime.Rest.Tools[0].Request.Encoding; got != "json" {
		t.Errorf("reopened encoding = %q, want json", got)
	}
}

func storedJSON(t *testing.T, m Manifest) string {
	t.Helper()
	js, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	return js
}

// TestRestProblemCap pins the cap SPEC.md section 9 allows: a block with
// many problems answers with ten of them and a count of the rest.
func TestRestProblemCap(t *testing.T) {
	tools := make([]string, 15)
	for i := range tools {
		tools[i] = fmt.Sprintf("{name: t%d, access: admin, description: d, request: {method: GET, path: /items}}", i)
	}
	_, err := Parse([]byte(restTools(tools...)))
	if err == nil {
		t.Fatal("Parse took 15 tools of a wrong access")
	}
	msg := err.Error()
	if n := strings.Count(msg, `has the access "admin"`); n != 10 {
		t.Errorf("the error words %d problems, want 10:\n%s", n, msg)
	}
	if !strings.HasSuffix(msg, "5 more problems of runtime.rest are not listed. Fix the ones above, then check the document again") {
		t.Errorf("err = %s", msg)
	}
}

// TestRestStoredRoundTrip pins that every valid example, both test data
// files and documents of whole numbers reopen from their stored JSON to the
// manifest Parse answered, that a second store writes the same bytes, and
// that each fixed value, enum and body of a rest tool reopens to a value
// reflect.DeepEqual holds equal to the one Parse answered.
func TestRestStoredRoundTrip(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(specExamples, "valid-*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no valid examples: %v", err)
	}
	docs := map[string]string{
		"whole numbers in fixed and enum": restGet("/items/{id}", "id: {in: path, type: integer, fixed: 7}, a: {in: query, type: integer, enum: [1, 2]}, "+
			"b: {in: query, type: integer, list: comma, fixed: [3, 9007199254740991]}, c: {in: query, type: number, enum: [1, 2.5]}, d: {in: header, type: integer, fixed: -4}"),
		"whole numbers in a body": restSet("", "{type: object, minProperties: 1, properties: {a: {type: integer, minimum: 0, maximum: 9007199254740991, default: 3, const: 3, enum: [1, -9007199254740991]}, "+
			"b: {type: object, default: {n: [1, 2.5, {m: 3}]}}, c: {type: array, maxItems: 4, items: {type: string}}}}"),
	}
	for _, f := range append(files, "testdata/rest/github-200.yaml", "testdata/rest/msgraph-200.yaml") {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		docs[filepath.Base(f)] = string(raw)
	}
	for name, doc := range docs {
		t.Run(name, func(t *testing.T) {
			m, err := Parse([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			stored := storedJSON(t, m)
			back, err := FromJSON(stored)
			if err != nil {
				t.Fatal(err)
			}
			if again := storedJSON(t, back); again != stored {
				t.Errorf("the reopened manifest stores\n%s\nwant\n%s", again, stored)
			}
			if canonicalJSON(t, back) != canonicalJSON(t, m) {
				t.Error("the reopened manifest differs from the parsed one")
			}
			sameRestValues(t, m, back)
		})
	}
}

// sameRestValues reports each fixed value, enum and body of a rest tool of
// m that the reopened manifest back holds as another Go value.
func sameRestValues(t *testing.T, m, back Manifest) {
	t.Helper()
	r, b := m.Straza.Runtime.Rest, back.Straza.Runtime.Rest
	if r == nil {
		return
	}
	for i, tool := range r.Tools {
		again := b.Tools[i]
		if !reflect.DeepEqual(tool.Body, again.Body) {
			t.Errorf("the tool %s reopens with the body\n%#v\nwant\n%#v", tool.Name, again.Body, tool.Body)
		}
		for k, p := range tool.Params {
			q := again.Params[k]
			if !reflect.DeepEqual(p.Fixed, q.Fixed) {
				t.Errorf("the parameter %s of the tool %s reopens with fixed %#v, want %#v", k, tool.Name, q.Fixed, p.Fixed)
			}
			if !reflect.DeepEqual(p.Enum, q.Enum) {
				t.Errorf("the parameter %s of the tool %s reopens with enum %#v, want %#v", k, tool.Name, q.Enum, p.Enum)
			}
		}
	}
}

// TestOlderExamplesUnchanged pins that each valid example of revision 11
// stores the JSON that testdata/rest/older-examples.json holds for it, the
// JSON revision 11 stored.
func TestOlderExamplesUnchanged(t *testing.T) {
	raw, err := os.ReadFile("testdata/rest/older-examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) < 10 {
		t.Fatalf("the golden holds %d examples", len(want))
	}
	for name, stored := range want {
		doc, err := os.ReadFile(filepath.Join(specExamples, name))
		if err != nil {
			t.Fatal(err)
		}
		m, err := Parse(doc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := storedJSON(t, m); got != stored {
			t.Errorf("%s stores\n%s\nwant\n%s", name, got, stored)
		}
	}
}

// parseAlloc parses raw and answers the bytes Parse allocated for each byte
// of raw, with Parse's error.
func parseAlloc(raw []byte) (float64, error) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := Parse(raw)
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(len(raw)), err
}

// toolList answers n tools whose names are prefix and a number, each with
// the flow mapping fields beside the name.
func toolList(n int, prefix, fields string) []string {
	ts := make([]string, n)
	for i := range ts {
		ts[i] = fmt.Sprintf("{name: %s%d, %s}", prefix, i, fields)
	}
	return ts
}

// atSize pads the document doc with a comment to exactly size bytes.
func atSize(t *testing.T, doc string, size int) string {
	t.Helper()
	pad := size - len(doc) - len("#\n")
	if pad < 0 {
		t.Fatalf("the document is %d bytes, over %d before the pad", len(doc), size)
	}
	return doc + "#" + strings.Repeat("x", pad) + "\n"
}

// TestRestLimits pins each limit of the rest runtime with three tests: an
// input at the limit, one over it, and one that is small on the wire and
// large in memory, whose cost Parse must bound.
func TestRestLimits(t *testing.T) {
	const getFields = "access: read, description: d, request: {method: GET, path: /items}"
	github, err := os.ReadFile("testdata/rest/github-200.yaml")
	if err != nil {
		t.Fatal(err)
	}
	msgraph, err := os.ReadFile("testdata/rest/msgraph-200.yaml")
	if err != nil {
		t.Fatal(err)
	}
	params := func(n int, fields string) string {
		ps := make([]string, n)
		for i := range ps {
			ps[i] = fmt.Sprintf("p%d: {in: query, type: string%s}", i, fields)
		}
		return strings.Join(ps, ", ")
	}
	fields := func(n int) string {
		fs := make([]string, n)
		for i := range fs {
			fs[i] = fmt.Sprintf("f%d: {type: string, description: %s}", i, strings.Repeat("a", 100))
		}
		return strings.Join(fs, ", ")
	}
	anchored := func(n int, first, rest string) []string {
		ts := toolList(n, "t", rest)
		ts[0] = "{name: t0, " + first + "}"
		return ts
	}
	desc := func(s string) string {
		return restTools(`{name: items_get, access: read, description: "` + s + `", request: {method: GET, path: /items}}`)
	}
	// The bounds come from measured runs with room to spare. An alias
	// repeats a node without repeating its bytes, so the rows that alias
	// cost what the limits of one tool allow two hundred times over. Parse
	// alone does not bound an aliased document: the draft reader in
	// internal/drafts/yamlread.go bounds it at the server's doors.
	tests := []struct {
		name   string
		doc    string
		want   string
		maxPer float64 // the bytes Parse may allocate for each input byte, 0 for no bound
	}{
		{"200 real GitHub tools", string(github), "", 0},
		{"200 real Graph tools", string(msgraph), "", 0},
		{"200 tools", restTools(toolList(200, "t", getFields)...), "", 0},
		{"201 tools", restTools(toolList(201, "t", getFields)...), "api holds 201 tools, and a REST API server may hold at most 200. Split the API into two servers, or leave out the tools no role needs", 0},
		{"100,000 empty tools", restTools(strings.Split(strings.Repeat("{},", 100000), ",")[:100000]...), "api holds 100000 tools, and a REST API server may hold at most 200.", 400},

		{"a document of 512 KiB", atSize(t, string(msgraph), 512<<10), "", 0},
		{"a document over 512 KiB", atSize(t, string(msgraph), 512<<10+1), "the document of msgraph is 513 KiB, and a REST API server's document may be at most 512 KiB. Shorten the descriptions, or split the API into two servers", 0},
		{"200 tools aliasing one large tool body", restTools(anchored(200,
			"access: write, description: d, request: {method: POST, path: /items}, body: &b {type: object, properties: {"+fields(60)+"}}",
			"access: write, description: d, request: {method: POST, path: /items}, body: *b")...), "", 1000},

		{"a description of 1,024 two-byte characters", desc(strings.Repeat("é", 1024)), "", 0},
		{"a description of 1,024 four-byte characters", desc(strings.Repeat("\U0001F600", 1024)), "", 0},
		{"a description of 1,025 two-byte characters", desc(strings.Repeat("é", 1025)), "the tool items_get has a description of 1025 characters, and the limit is 1,024.", 0},
		{"200 tools aliasing one long description", restTools(anchored(200,
			"access: read, description: &d "+strings.Repeat("a", 1024)+", request: {method: GET, path: /items}",
			"access: read, description: *d, request: {method: GET, path: /items}")...), "", 150},

		{"a parameter description of 512 two-byte characters", restQuery("in: query, type: string, description: " + strings.Repeat("é", 512)), "", 0},
		{"a parameter description of 513 two-byte characters", restQuery("in: query, type: string, description: " + strings.Repeat("é", 513)), "the parameter q of the tool items_get has a description of 513 characters, and the limit is 512.", 0},
		{"64 parameters aliasing one long description in 200 tools", restTools(anchored(200,
			"access: read, description: d, request: {method: GET, path: /items}, params: &p {"+params(64, ", description: "+strings.Repeat("a", 512))+"}",
			"access: read, description: d, request: {method: GET, path: /items}, params: *p")...), "", 2000},

		{"64 parameters", restGet("/items", params(64, "")), "", 0},
		{"65 parameters", restGet("/items", params(65, "")), "the tool items_get has 65 parameters, and the limit is 64. Keep the parameters an agent needs and leave out the rest", 0},
		{"one mapping of 64 parameters aliased in 200 tools", restTools(anchored(200,
			"access: read, description: d, request: {method: GET, path: /items}, params: &p {"+params(64, "")+"}",
			"access: read, description: d, request: {method: GET, path: /items}, params: *p")...), "", 2000},

		{"a body 10 levels deep", restSet("", nestItems(10)), "", 0},
		{"a body 11 levels deep", restSet("", nestItems(11)), "the tool items_set has a body nested deeper than 10 levels at body.items", 0},
		{"a body 5,000 levels deep", restSet("", nestItems(5000)), "the tool items_set has a body nested deeper than 10 levels at body.items", 120},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			per, err := parseAlloc([]byte(tc.doc))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("Parse refused: %.300v", err)
			case tc.want != "" && err == nil:
				t.Fatalf("Parse took the document, want %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Fatalf("Parse err = %.600v\nwant it to hold %q", err, tc.want)
			case err != nil && len(err.Error()) > 4096:
				t.Errorf("the refusal is %d bytes long, so it grows with the input", len(err.Error()))
			}
			t.Logf("%d bytes, %.1f bytes allocated for each", len(tc.doc), per)
			if tc.maxPer > 0 && per > tc.maxPer {
				t.Errorf("Parse allocated %.1f bytes for each of %d input bytes, over %.0f", per, len(tc.doc), tc.maxPer)
			}
		})
	}
}
