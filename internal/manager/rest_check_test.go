package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// restRefused answers the whole refusal whose middle part is middle.
func restRefused(middle string) string {
	return "Straza did not send the call, because " + middle + ". Correct the arguments and call the tool again."
}

// restKeywordsTool is a tool whose body uses every keyword the checker
// takes, so each reason of a body refusal has a row.
const restKeywordsTool = `{name: kw, access: write, description: Every keyword., request: {method: POST, path: /kw}, body: {type: object, ` +
	`properties: {n: {type: number, minimum: 1, maximum: 10, multipleOf: 0.1}, x: {type: number, exclusiveMinimum: 0, exclusiveMaximum: 1}, ` +
	`i: {type: integer}, s: {type: string, minLength: 2, maxLength: 3, format: email, title: S, description: A string., default: ab}, ` +
	`l: {type: array, minItems: 1, maxItems: 2, uniqueItems: true}, o: {type: object, minProperties: 1, maxProperties: 1}, ` +
	`e: {enum: [1, a, null, [1, {b: 2}]]}, c: {const: {k: [1, 2]}}, sn: {type: [string, "null"]}, ` +
	`items: {type: array, items: {type: object, properties: {name: {type: string}}, required: [name], additionalProperties: false}}, ` +
	`m: {type: object, additionalProperties: {type: integer}}}, additionalProperties: false}}`

// TestRestRefusals pins every refusal sentence of the argument check, on
// the real examples and on tools written for one rule.
func TestRestRefusals(t *testing.T) {
	github, _ := restExample(t, "valid-rest-github.yaml")
	slack, _ := restExample(t, "valid-rest-slack.yaml")
	msgraph, _ := restExample(t, "valid-rest-msgraph.yaml")
	stripe, _ := restExample(t, "valid-rest-stripe.yaml")
	notion, _ := restExample(t, "valid-rest-notion.yaml")
	play, _ := restExample(t, "valid-rest-google-play.yaml")
	own := restCompiled(t, restTools(restKeywordsTool,
		`{name: lists, access: read, description: Lists., request: {method: GET, path: /lists}, params: {`+
			`b: {in: query, type: boolean, list: repeat}, i: {in: query, type: integer, list: comma}, n: {in: query, type: number, list: repeat, required: true}, `+
			`e: {in: query, type: number, enum: [1, 2.5]}}}`,
		`{name: tagged, access: read, description: Tagged., request: {method: GET, path: '/t/{tag}'}, params: {tag: {in: path, type: string, required: true}}}`))
	content := restCompiled(t, restDoc("github", "{baseUrl: https://api.github.com, tools: ["+restContentTool+"]}", ""))
	open := restCompiled(t, restSet("form_brackets", `{type: object, properties: {o: {type: object}}}`))
	long := strings.Repeat("x", 70)
	cases := []struct {
		name  string
		plans *restPlans
		tool  string
		args  string
		want  string
	}{
		{"an array", github, "repos_get", `[1]`, "the arguments are not one JSON object"},
		{"null", github, "repos_get", `null`, "the arguments are not one JSON object"},
		{"two objects", github, "repos_get", `{"owner":"o","repo":"r"} {}`, "the arguments are not one JSON object"},
		{"text after the object", github, "repos_get", `{"owner":"o","repo":"r"} x`, "the arguments are not one JSON object"},
		{"cut JSON", github, "repos_get", `{"owner":"o"`, "the arguments are not one JSON object"},
		{"an unknown argument", github, "search_repos", `{"q":"tetris","colour":"red"}`, "the tool search_repos takes no argument colour"},
		{"an unknown argument shown cut", github, "search_repos", `{"q":"t","` + long + `":1}`, "the tool search_repos takes no argument " + long[:64]},
		{"an unknown argument with a control character", github, "search_repos", `{"q":"t","a\u0007b":1}`, "the tool search_repos takes no argument aU+0007b"},
		{"a fixed argument", play, "androidpublisher.edits.commit", `{"packageName":"com.example.app","editId":"e1","changesNotSentForReview":false}`,
			"the argument changesNotSentForReview is fixed by the server and cannot be set"},
		{"a missing argument", github, "search_repos", `{}`, "the argument q is required"},
		{"empty arguments", github, "search_repos", ``, "the argument q is required"},
		{"a missing body", notion, "create-a-comment", `{}`, "the argument body is required"},
		{"an empty list of a required parameter", own, "lists", `{"n":[]}`, "the argument n is required"},
		{"a string for a whole number", github, "search_repos", `{"q":"t","per_page":"10"}`, "the argument per_page must be a whole number"},
		{"a fraction for a whole number", github, "search_repos", `{"q":"t","per_page":10.0}`, "the argument per_page must be a whole number"},
		{"an exponent for a whole number", github, "search_repos", `{"q":"t","per_page":1e1}`, "the argument per_page must be a whole number"},
		{"null for a string", github, "search_repos", `{"q":null}`, "the argument q must be a string"},
		{"a number for a string", github, "search_repos", `{"q":5}`, "the argument q must be a string"},
		{"a string for a number", slack, "conversations_history", `{"oldest":"1512085950"}`, "the argument oldest must be a number"},
		{"a number past float64", slack, "conversations_history", `{"oldest":1e400}`, "the argument oldest must be a number"},
		{"a string for a boolean", slack, "conversations_list", `{"exclude_archived":"true"}`, "the argument exclude_archived must be true or false"},
		{"a string for a list", github, "orgs_list-pat-grants", `{"org":"o","owner":"octocat"}`, "the argument owner must be a list of strings"},
		{"a number in a list of strings", github, "orgs_list-pat-grants", `{"org":"o","owner":["a",1]}`, "the argument owner must be a list of strings"},
		{"a fraction in a list of whole numbers", own, "lists", `{"n":[1],"i":[1.5]}`, "the argument i must be a list of whole numbers"},
		{"a string in a list of numbers", own, "lists", `{"n":["1"]}`, "the argument n must be a list of numbers"},
		{"a number in a list of booleans", own, "lists", `{"n":[1],"b":[true,0]}`, "the argument b must be a list of true or false values"},
		{"a value off the enum", github, "search_repos", `{"q":"t","sort":"name"}`, "the argument sort must be one of the values the tool lists"},
		{"a number off the enum", own, "lists", `{"n":[1],"e":2.4}`, "the argument e must be one of the values the tool lists"},
		{"a path value off the enum", msgraph, "accessReviews.definitions.filterByCurrentUser", `{"on":"everyone"}`, "the argument on must be one of the values the tool lists"},
		{"an empty path argument", github, "repos_get", `{"owner":"","repo":"r"}`, "the argument owner is empty, and it fills a place in the path"},
		{"a path argument with a NUL", github, "repos_get", `{"owner":"oct\u0000cat","repo":"r"}`, "the argument owner holds a control character, and it fills a place in the path"},
		{"a path argument with DEL", github, "repos_get", `{"owner":"a\u007fb","repo":"r"}`, "the argument owner holds a control character, and it fills a place in the path"},
		{"a path argument with a line break", github, "repos_get", `{"owner":"a\nb","repo":"r"}`, "the argument owner holds a control character, and it fills a place in the path"},
		// A server on IIS reads a backslash as a slash, so ..\.. would reach
		// another path with the credential.
		{"a path argument with a backslash", github, "repos_get", `{"owner":"..\\..\\admin","repo":"r"}`, "the argument owner holds a backslash, and it fills a place in the path"},
		{"a slashes argument with a backslash", content, "repos_get-content", `{"owner":"o","repo":"r","path":"docs/..\\secret"}`, "the argument path holds a backslash, and it fills a place in the path"},
		{"row 1: ..", content, "repos_get-content", `{"owner":"o","repo":"r","path":"docs/../secret"}`, "the argument path holds an empty part, . or .. between its slashes"},
		{"row 1: .", content, "repos_get-content", `{"owner":"o","repo":"r","path":"./docs"}`, "the argument path holds an empty part, . or .. between its slashes"},
		{"row 1: an empty part", content, "repos_get-content", `{"owner":"o","repo":"r","path":"docs//readme.md"}`, "the argument path holds an empty part, . or .. between its slashes"},
		{"row 1: a trailing slash", content, "repos_get-content", `{"owner":"o","repo":"r","path":"docs/"}`, "the argument path holds an empty part, . or .. between its slashes"},
		{"row 1: a slash first", content, "repos_get-content", `{"owner":"o","repo":"r","path":"/docs"}`, "the argument path holds an empty part, . or .. between its slashes"},
		{"row 1: an empty path", content, "repos_get-content", `{"owner":"o","repo":"r","path":""}`, "the argument path is empty, and it fills a place in the path"},
		{"a segment of .", github, "repos_get", `{"owner":".","repo":"r"}`, "the arguments would make a path segment that is empty, or one that is . or .. and would point at another path"},
		{"a segment of ..", own, "tagged", `{"tag":".."}`, "the arguments would make a path segment that is empty, or one that is . or .. and would point at another path"},
		{"row 9: a header with a line break", msgraph, "users.user.ListUser", `{"ConsistencyLevel":"eventual\r\nX-Evil: 1"}`,
			"the argument ConsistencyLevel holds a character a header cannot carry"},
		{"a header with a letter past ASCII", msgraph, "users.DeleteMessages", `{"user-id":"u","message-id":"m","If-Match":"\u00e9"}`,
			"the argument If-Match holds a character a header cannot carry"},
		{"a body on a tool without one", github, "search_repos", `{"q":"t","body":{}}`, "the tool search_repos takes no body"},
		{"row 10: an unknown argument", play, "androidpublisher.edits.commit", `{"packageName":"p","editId":"e","validate":true}`,
			"the tool androidpublisher.edits.commit takes no argument validate"},
		{"a body of the wrong type", github, "repos_create-for-authenticated-user", `{"body":[]}`, "body does not fit the tool's body: it must be an object"},
		{"a property of the wrong type", github, "repos_create-for-authenticated-user", `{"body":{"name":5}}`, "body.name does not fit the tool's body: it must be a string"},
		{"a missing property", github, "repos_create-for-authenticated-user", `{"body":{"private":true}}`, "body does not fit the tool's body: the property name is required"},
		{"a nested missing property", github, "repos_create-or-update-file-contents", `{"owner":"o","repo":"r","path":"a","body":{"message":"m","content":"c","committer":{"name":"n"}}}`,
			"body.committer does not fit the tool's body: the property email is required"},
		{"a property off the enum", stripe, "PostBillingMeters", `{"body":{"default_aggregation":{"formula":"max"},"display_name":"d","event_name":"e"}}`,
			"body.default_aggregation.formula does not fit the tool's body: it is not one of the allowed values"},
		{"a property not allowed", stripe, "PostBillingMeters", `{"body":{"default_aggregation":{"formula":"sum"},"display_name":"d","event_name":"e","colour":"red"}}`,
			"body does not fit the tool's body: the property colour is not allowed"},
		{"a property too long", stripe, "PostBillingMeters", `{"body":{"default_aggregation":{"formula":"sum"},"display_name":"d","event_name":"` + strings.Repeat("e", 101) + `"}}`,
			"body.event_name does not fit the tool's body: it is longer than allowed"},
		{"null in a string", own, "kw", `{"body":{"s":null}}`, "body.s does not fit the tool's body: it must be a string"},
		{"a string in a string or null", own, "kw", `{"body":{"sn":1}}`, "body.sn does not fit the tool's body: it must be a string or null"},
		{"a fraction in a whole number", own, "kw", `{"body":{"i":1.5}}`, "body.i does not fit the tool's body: it must be a whole number"},
		{"below the minimum", own, "kw", `{"body":{"n":0.5}}`, "body.n does not fit the tool's body: it is below the minimum"},
		{"above the maximum", own, "kw", `{"body":{"n":10.5}}`, "body.n does not fit the tool's body: it is above the maximum"},
		{"at the exclusive minimum", own, "kw", `{"body":{"x":0}}`, "body.x does not fit the tool's body: it is below the minimum"},
		{"at the exclusive maximum", own, "kw", `{"body":{"x":1e0}}`, "body.x does not fit the tool's body: it is above the maximum"},
		{"off the step", own, "kw", `{"body":{"n":1.05}}`, "body.n does not fit the tool's body: it is not a multiple of the step"},
		{"too short", own, "kw", `{"body":{"s":"\u00e9"}}`, "body.s does not fit the tool's body: it is shorter than allowed"},
		{"too long in code points", own, "kw", `{"body":{"s":"\u00e9\u00e9\u00e9\u00e9"}}`, "body.s does not fit the tool's body: it is longer than allowed"},
		{"too few entries", own, "kw", `{"body":{"l":[]}}`, "body.l does not fit the tool's body: it has fewer entries than allowed"},
		{"too many entries", own, "kw", `{"body":{"l":[1,2,3]}}`, "body.l does not fit the tool's body: it has more entries than allowed"},
		{"two equal entries", own, "kw", `{"body":{"l":[1,1.0]}}`, "body.l does not fit the tool's body: two of its entries are equal"},
		{"two equal objects", own, "kw", `{"body":{"l":[{"a":1,"b":[true]},{"b":[true],"a":10e-1}]}}`, "body.l does not fit the tool's body: two of its entries are equal"},
		{"too few properties", own, "kw", `{"body":{"o":{}}}`, "body.o does not fit the tool's body: it has fewer properties than allowed"},
		{"too many properties", own, "kw", `{"body":{"o":{"a":1,"b":2}}}`, "body.o does not fit the tool's body: it has more properties than allowed"},
		{"off a body enum", own, "kw", `{"body":{"e":[1,{"b":3}]}}`, "body.e does not fit the tool's body: it is not one of the allowed values"},
		{"off the const", own, "kw", `{"body":{"c":{"k":[2,1]}}}`, "body.c does not fit the tool's body: it is not one of the allowed values"},
		{"a place of four steps", own, "kw", `{"body":{"items":[{"name":"a"},{"name":"b"},{"name":"c"},{"name":7}]}}`,
			"body.items[3].name does not fit the tool's body: it must be a string"},
		{"a property under additionalProperties", own, "kw", `{"body":{"m":{"a":1,"b":"x"}}}`, "body.m.b does not fit the tool's body: it must be a whole number"},
		{"row 8: a doubled key whose last value is wrong", github, "repos_get", `{"owner":"octocat","owner":"","repo":"r"}`,
			"the argument owner is empty, and it fills a place in the path"},
		{"row 8: a doubled body key whose last value is wrong", github, "repos_create-for-authenticated-user", `{"body":{"name":"Hello","name":5}}`,
			"body.name does not fit the tool's body: it must be a string"},
		// A value the encoding form cannot carry, an object or a nested list
		// that additionalProperties lets through, is refused.
		{"an object the encoding form cannot carry", slack, "chat_postMessage", `{"body":{"channel":"C1","extra":{"a":1}}}`,
			"body.extra does not fit the tool's body: it must be a string, a number, true or false, or a list of these"},
		{"a nested list the encoding form cannot carry", slack, "chat_postMessage", `{"body":{"channel":"C1","extra":[["a"]]}}`,
			"body.extra does not fit the tool's body: it must be a string, a number, true or false, or a list of these"},
		{"_method in an open JSON body", notion, "post-search", `{"body":{"query":"q","_method":"DELETE"}}`,
			"body does not fit the tool's body: the property _method is not allowed"},
		{"_method in an open form body", slack, "chat_postMessage", `{"body":{"channel":"C1","_method":"DELETE"}}`,
			"body does not fit the tool's body: the property _method is not allowed"},
		{"_method in an open form_brackets body", open, "items_set", `{"body":{"_method":"DELETE"}}`,
			"body does not fit the tool's body: the property _method is not allowed"},
		{"_method beside a value the schema refuses", open, "items_set", `{"body":{"o":5,"_method":"DELETE"}}`,
			"body does not fit the tool's body: the property _method is not allowed"},
		// PHP drops the leading spaces of a top-level form name and reads
		// each space, . and unmatched [ as _, so these spellings reach a PHP
		// API as _method.
		{".method in an open form body", slack, "chat_postMessage", `{"body":{"channel":"C1",".method":"DELETE"}}`,
			"body does not fit the tool's body: the property .method is not allowed"},
		{"[method in an open form body", slack, "chat_postMessage", `{"body":{"channel":"C1","[method":"DELETE"}}`,
			"body does not fit the tool's body: the property [method is not allowed"},
		{"a space and _method in an open form body", slack, "chat_postMessage", `{"body":{"channel":"C1"," _method":"DELETE"}}`,
			"body does not fit the tool's body: the property  _method is not allowed"},
		{"two spaces and .method in an open form body", slack, "chat_postMessage", `{"body":{"channel":"C1","  .method":"DELETE"}}`,
			"body does not fit the tool's body: the property   .method is not allowed"},
		{"_method and a NUL in an open form body", slack, "chat_postMessage", `{"body":{"channel":"C1","_method\u0000x":"DELETE"}}`,
			"body does not fit the tool's body: the property _methodU+0000x is not allowed"},
		{"a space, .method and a NUL in an open form_brackets body", open, "items_set", `{"body":{" .method\u0000":"DELETE"}}`,
			"body does not fit the tool's body: the property  .methodU+0000 is not allowed"},
		{".method in an open form_brackets body", open, "items_set", `{"body":{".method":"DELETE"}}`,
			"body does not fit the tool's body: the property .method is not allowed"},
		{"[method in an open form_brackets body", open, "items_set", `{"body":{"[method":"DELETE"}}`,
			"body does not fit the tool's body: the property [method is not allowed"},
		{"a space and _method in an open form_brackets body", open, "items_set", `{"body":{" _method":"DELETE"}}`,
			"body does not fit the tool's body: the property  _method is not allowed"},
		{"two spaces and .method in an open form_brackets body", open, "items_set", `{"body":{"  .method":"DELETE"}}`,
			"body does not fit the tool's body: the property   .method is not allowed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan := c.plans.byName[c.tool]
			if plan == nil {
				t.Fatalf("no tool %s", c.tool)
			}
			req, err := plan.request("https://api.example.com", nil, json.RawMessage(c.args))
			var refusal *restRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("the call is not refused: %v, %+v", err, req)
			}
			if req != nil {
				t.Errorf("the call is refused and a request was built: %+v", req)
			}
			if want := restRefused(c.want); refusal.Error() != want || refusal.text != want {
				t.Errorf("the refusal is\n%s\nwant\n%s", refusal.Error(), want)
			}
		})
	}
}

// TestRestChecks pins the arguments the check lets through that a row of
// TestRestRefusals is close to.
func TestRestChecks(t *testing.T) {
	own := restCompiled(t, restTools(restKeywordsTool,
		`{name: lists, access: read, description: Lists., request: {method: GET, path: /lists}, params: {n: {in: query, type: number, list: repeat}, e: {in: query, type: number, enum: [1, 2.5]}}}`))
	for _, c := range []struct{ tool, args string }{
		{"lists", `{"e":1.0}`},
		{"lists", `{"e":25e-1}`},
		{"lists", `{"n":[1e-400,-0]}`},
		{"kw", `{"body":{"i":1.0,"n":1e1,"x":0.5,"s":"\u00e9\u00e9\u00e9","l":[1,"1"],"o":{"a":null},"sn":null}}`},
		{"kw", `{"body":{"n":1.3}}`},
		{"kw", `{"body":{"n":9.9}}`},
		{"kw", `{"body":{"n":0.7e1}}`},
		{"kw", `{"body":{"e":[1,{"b":2.0}]}}`},
		{"kw", `{"body":{"e":null,"c":{"k":[1,2]}}}`},
		{"kw", `{"body":{"items":[{"name":"a"}],"m":{"a":-0}}}`},
	} {
		if _, err := own.byName[c.tool].request("https://api.example.com", nil, json.RawMessage(c.args)); err != nil {
			t.Errorf("%s %s is refused: %v", c.tool, c.args, err)
		}
	}
}

// restMeasure runs the call args of plan and answers the bytes it
// allocated for each byte of args, the time it took and its error.
func restMeasure(plan *restPlan, args []byte) (float64, time.Duration, *restRequest, error) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	req, err := plan.request("https://api.example.com", nil, args)
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(len(args)), took, req, err
}

// TestRestCheckCost pins that the argument check costs time and memory in
// proportion to the bytes of the arguments, with a 4 MiB body of 100,000
// values against uniqueItems, and with a body of many empty lists, which
// is small on the wire and large in memory.
func TestRestCheckCost(t *testing.T) {
	plans := restCompiled(t, restTools(
		`{name: unique, access: write, description: Unique., request: {method: POST, path: /u}, body: {type: object, properties: {items: {type: array, uniqueItems: true, items: {type: string}}}}}`,
		`{name: empty, access: write, description: Empty., request: {method: POST, path: /e}, body: {type: object, properties: {items: {type: array, items: {type: array, maxItems: 0}}}}}`))
	const size = 4 << 20
	pad := func(b *strings.Builder) []byte {
		b.WriteString("]}")
		b.WriteString(strings.Repeat(" ", size-b.Len()-1))
		b.WriteString("}")
		return []byte(b.String())
	}
	var unique strings.Builder
	unique.WriteString(`{"body":{"items":[`)
	for i := range 100_000 {
		if i > 0 {
			unique.WriteString(",")
		}
		fmt.Fprintf(&unique, `"%038d"`, i)
	}
	var empty strings.Builder
	empty.WriteString(`{"body":{"items":[[]`)
	for empty.Len() < size-16 {
		empty.WriteString(",[]")
	}
	cases := []struct {
		name, tool string
		args       []byte
		refused    string
	}{
		{"100,000 unique strings", "unique", pad(&unique), ""},
		{"many empty lists", "empty", pad(&empty), ""},
	}
	dup := []byte(strings.Replace(string(cases[0].args), fmt.Sprintf(`"%038d"]`, 99_999), fmt.Sprintf(`"%038d"]`, 0), 1))
	cases = append(cases, struct {
		name, tool string
		args       []byte
		refused    string
	}{"100,000 strings, the last equal to the first", "unique", dup, "body.items does not fit the tool's body: two of its entries are equal"})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if len(c.args) != size {
				t.Fatalf("the arguments are %d bytes, want %d", len(c.args), size)
			}
			perByte, took, req, err := restMeasure(plans.byName[c.tool], c.args)
			t.Logf("%s: %d bytes, %.1f bytes allocated for each, %v", c.name, len(c.args), perByte, took)
			switch {
			case c.refused != "" && (err == nil || err.Error() != restRefused(c.refused)):
				t.Errorf("the call answers %v, want the refusal %s", err, c.refused)
			case c.refused == "" && (err != nil || len(req.Body) == 0):
				t.Errorf("the call is refused: %v", err)
			}
			// Most of it is the decode into Go values: about 45 bytes for
			// each byte of many empty lists, where the check allocates
			// nothing it can measure.
			if perByte > 64 {
				t.Errorf("the call allocated %.1f bytes for each byte of the arguments, over 64", perByte)
			}
			if took > 20*time.Second {
				t.Errorf("the call took %v, over 20 s", took)
			}
		})
	}
}
