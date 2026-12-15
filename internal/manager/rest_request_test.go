package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// restContentTool is the tool of the example in SPEC.md section 9, which
// the GitHub example file does not hold.
const restContentTool = `{name: repos_get-content, access: read, description: Gets the contents of a file or directory in a repository., ` +
	`request: {method: GET, path: '/repos/{owner}/{repo}/contents/{path}'}, params: {owner: {in: path, type: string, required: true}, ` +
	`repo: {in: path, type: string, required: true}, path: {in: path, type: string, slashes: true, required: true}, ` +
	`ref: {in: query, type: string, description: The name of the commit/branch/tag.}}, responseHeaders: [Link]}`

// restCall is one call of a tool and the request it must make: the method
// and the URL, the headers beside Accept and User-Agent as name and value
// pairs, and the body, which a request carries exactly when the pairs set
// Content-Type.
type restCall struct {
	name, tool, args string
	line             string
	header           []string
	body             string
}

const (
	ctJSON = "application/json"
	ctForm = "application/x-www-form-urlencoded"
)

// checkRestCall runs c against plans and compares the request.
func checkRestCall(t *testing.T, plans *restPlans, base string, fixed []RestHeader, c restCall) {
	t.Helper()
	plan := plans.byName[c.tool]
	if plan == nil {
		t.Fatalf("no tool %s", c.tool)
	}
	req, err := plan.request(base, fixed, json.RawMessage(c.args))
	if err != nil {
		t.Fatalf("the call is refused: %v", err)
	}
	if got := req.Method + " " + req.URL; got != c.line {
		t.Errorf("the request line is\n%s\nwant\n%s", got, c.line)
	}
	want := http.Header{}
	want.Set("Accept", "application/json")
	want.Set("User-Agent", "straza")
	for i := 0; i+1 < len(c.header); i += 2 {
		want.Set(c.header[i], c.header[i+1])
	}
	if !reflect.DeepEqual(req.Header, want) {
		t.Errorf("the headers are\n%v\nwant\n%v", req.Header, want)
	}
	for name, values := range req.Header {
		if name != http.CanonicalHeaderKey(name) || len(values) != 1 {
			t.Errorf("the header %q holds %q, want one value under the canonical name", name, values)
		}
	}
	switch {
	case want.Get("Content-Type") == "" && req.Body != nil:
		t.Errorf("the request carries the body %q, want none", req.Body)
	case want.Get("Content-Type") != "" && (req.Body == nil || string(req.Body) != c.body):
		t.Errorf("the body is\n%q\nwant\n%q", req.Body, c.body)
	}
}

// TestRestExamples is the golden table of the request builder: for each
// of the seven real examples, calls of at least three of its tools and the
// request each makes, derived from the request rules and the example
// file's own text.
func TestRestExamples(t *testing.T) {
	examples := []struct {
		file  string
		calls []restCall
	}{
		{"valid-rest-github.yaml", []restCall{
			{"search", "search_repos", `{"q":"tetris language:assembly","sort":"stars","order":"desc","per_page":30}`,
				"GET https://api.github.com/search/repositories?order=desc&per_page=30&q=tetris%20language%3Aassembly&sort=stars", nil, ""},
			{"comments", "issues_list-comments", `{"owner":"octocat","repo":"Hello-World","issue_number":1347,"since":"2024-01-01T00:00:00Z","per_page":10}`,
				"GET https://api.github.com/repos/octocat/Hello-World/issues/1347/comments?per_page=10&since=2024-01-01T00%3A00%3A00Z", nil, ""},
			{"create", "repos_create-for-authenticated-user", `{"body":{"name":"Hello-World","description":"This is your first repo!","homepage":"https://github.com","private":false,"is_template":true}}`,
				"POST https://api.github.com/user/repos", []string{"Content-Type", ctJSON},
				`{"description":"This is your first repo!","homepage":"https://github.com","is_template":true,"name":"Hello-World","private":false}`},
			{"delete a file", "repos_delete-file", `{"owner":"octocat","repo":"Hello-World","path":"docs/notes/hello.txt","body":{"message":"my commit message","sha":"329688480d39049927147c162b9d2deaf885005f","committer":{"name":"Monalisa Octocat","email":"octocat@github.com"}}}`,
				"DELETE https://api.github.com/repos/octocat/Hello-World/contents/docs/notes/hello.txt", []string{"Content-Type", ctJSON},
				`{"committer":{"email":"octocat@github.com","name":"Monalisa Octocat"},"message":"my commit message","sha":"329688480d39049927147c162b9d2deaf885005f"}`},
			{"tokens", "orgs_list-pat-grants", `{"org":"github","owner":["octocat","monalisa"],"per_page":5,"sort":"created_at","direction":"desc"}`,
				"GET https://api.github.com/orgs/github/personal-access-tokens?direction=desc&owner=octocat&owner=monalisa&per_page=5&sort=created_at", nil, ""},
		}},
		{"valid-rest-stripe.yaml", []restCall{
			{"search", "GetCustomersSearch", `{"query":"name:'fakename' AND metadata['foo']:'bar'","expand":["data.default_source"],"limit":10}`,
				"GET https://api.stripe.com/v1/customers/search?expand%5B%5D=data.default_source&limit=10&query=name%3A%27fakename%27%20AND%20metadata%5B%27foo%27%5D%3A%27bar%27", nil, ""},
			{"customer", "GetCustomersCustomer", `{"customer":"cus_NffrFeUfNV2Hib","expand":["subscriptions","tax"]}`,
				"GET https://api.stripe.com/v1/customers/cus_NffrFeUfNV2Hib?expand%5B%5D=subscriptions&expand%5B%5D=tax", nil, ""},
			{"delete without a body", "DeleteCustomersCustomer", `{"customer":"cus_NffrFeUfNV2Hib"}`,
				"DELETE https://api.stripe.com/v1/customers/cus_NffrFeUfNV2Hib", nil, ""},
			{"delete with an empty body", "DeleteCustomersCustomer", `{"customer":"cus_NffrFeUfNV2Hib","body":{}}`,
				"DELETE https://api.stripe.com/v1/customers/cus_NffrFeUfNV2Hib", []string{"Content-Type", ctForm}, ""},
			{"row 4: form_brackets two deep with a list", "PostPromotionCodes",
				`{"body":{"promotion":{"type":"coupon","coupon":"Z4OV52SU"},"code":"SPRING 25","expand":["promotion","customer"],"restrictions":{"currency_options":{"eur":{"minimum_amount":1000}},"first_time_transaction":true},"metadata":{"order_id":"6735"}}}`,
				"POST https://api.stripe.com/v1/promotion_codes", []string{"Content-Type", ctForm},
				"code=SPRING%2025&expand%5B0%5D=promotion&expand%5B1%5D=customer&metadata%5Border_id%5D=6735&promotion%5Bcoupon%5D=Z4OV52SU&promotion%5Btype%5D=coupon" +
					"&restrictions%5Bcurrency_options%5D%5Beur%5D%5Bminimum_amount%5D=1000&restrictions%5Bfirst_time_transaction%5D=true"},
			{"meter", "PostBillingMeters", `{"body":{"display_name":"Search API Calls","event_name":"ai_search_api","default_aggregation":{"formula":"sum"},"customer_mapping":{"event_payload_key":"stripe_customer_id","type":"by_id"},"value_settings":{"event_payload_key":"value"}}}`,
				"POST https://api.stripe.com/v1/billing/meters", []string{"Content-Type", ctForm},
				"customer_mapping%5Bevent_payload_key%5D=stripe_customer_id&customer_mapping%5Btype%5D=by_id&default_aggregation%5Bformula%5D=sum" +
					"&display_name=Search%20API%20Calls&event_name=ai_search_api&value_settings%5Bevent_payload_key%5D=value"},
		}},
		{"valid-rest-slack.yaml", []restCall{
			{"channels", "conversations_list", `{"exclude_archived":true,"types":"public_channel,private_channel","limit":20}`,
				"GET https://slack.com/api/conversations.list?exclude_archived=true&limit=20&types=public_channel%2Cprivate_channel", nil, ""},
			{"history", "conversations_history", `{"channel":"C123ABC456","oldest":1512085950.000216,"inclusive":true,"limit":1}`,
				"GET https://slack.com/api/conversations.history?channel=C123ABC456&inclusive=true&limit=1&oldest=1512085950.000216", nil, ""},
			{"post", "chat_postMessage", `{"body":{"channel":"C123ABC456","text":"Hello & welcome","unfurl_links":false}}`,
				"POST https://slack.com/api/chat.postMessage", []string{"Content-Type", ctForm}, "channel=C123ABC456&text=Hello%20%26%20welcome&unfurl_links=false"},
			{"react", "reactions_add", `{"body":{"channel":"C123ABC456","name":"thumbsup","timestamp":"1234567890.123456"}}`,
				"POST https://slack.com/api/reactions.add", []string{"Content-Type", ctForm}, "channel=C123ABC456&name=thumbsup&timestamp=1234567890.123456"},
			{"delete", "chat_delete", `{"body":{"channel":"C1","ts":1405894322.002768}}`,
				"POST https://slack.com/api/chat.delete", []string{"Content-Type", ctForm}, "channel=C1&ts=1405894322.002768"},
		}},
		{"valid-rest-twilio.yaml", []restCall{
			{"messages", "ListMessage", `{"AccountSid":"AC123","To":"+15558881111","DateSent_lt":"2024-01-01","PageSize":20}`,
				"GET https://api.twilio.com/2010-04-01/Accounts/AC123/Messages.json?DateSent%3C=2024-01-01&PageSize=20&To=%2B15558881111", nil, ""},
			{"row 5: form with a list", "CreateMessage",
				`{"AccountSid":"AC123","body":{"To":"+15558675310","From":"+15017122661","Body":"Hi there","MediaUrl":["https://c1.staticflickr.com/3/2899/14341091933_1e92e62d12_b.jpg","https://demo.twilio.com/owl.png"]}}`,
				"POST https://api.twilio.com/2010-04-01/Accounts/AC123/Messages.json", []string{"Content-Type", ctForm},
				"Body=Hi%20there&From=%2B15017122661&MediaUrl=https%3A%2F%2Fc1.staticflickr.com%2F3%2F2899%2F14341091933_1e92e62d12_b.jpg" +
					"&MediaUrl=https%3A%2F%2Fdemo.twilio.com%2Fowl.png&To=%2B15558675310"},
			{"delete", "DeleteMessage", `{"AccountSid":"AC123","Sid":"SM123"}`, "DELETE https://api.twilio.com/2010-04-01/Accounts/AC123/Messages/SM123.json", nil, ""},
			{"end a call", "UpdateCall", `{"AccountSid":"AC123","Sid":"CA123","body":{"Status":"completed"}}`,
				"POST https://api.twilio.com/2010-04-01/Accounts/AC123/Calls/CA123.json", []string{"Content-Type", ctForm}, "Status=completed"},
			{"numbers", "ListIncomingPhoneNumber", `{"AccountSid":"AC123","Beta":false,"PhoneNumber":"+1415*"}`,
				"GET https://api.twilio.com/2010-04-01/Accounts/AC123/IncomingPhoneNumbers.json?Beta=false&PhoneNumber=%2B1415%2A", nil, ""},
		}},
		{"valid-rest-msgraph.yaml", []restCall{
			{"users", "users.user.ListUser", `{"ConsistencyLevel":"eventual","count":true,"filter":"startswith(displayName,'a')","select":["displayName","id"],"top":5}`,
				"GET https://graph.microsoft.com/v1.0/users?%24count=true&%24filter=startswith%28displayName%2C%27a%27%29&%24select=displayName,id&%24top=5",
				[]string{"ConsistencyLevel", "eventual"}, ""},
			{"report", "reports.getEmailActivityCounts", `{"period":"D7"}`, "GET https://graph.microsoft.com/v1.0/reports/getEmailActivityCounts(period='D7')", nil, ""},
			{"row 3: a quote inside quotes", "reports.getEmailActivityCounts", `{"period":"D7') or ('x"}`,
				"GET https://graph.microsoft.com/v1.0/reports/getEmailActivityCounts(period='D7%27%29%20or%20%28%27x')", nil, ""},
			{"move", "users.user.messages.message.move", `{"user-id":"48d31887-5fad-4d73-a9f5-3c356e68a038","message-id":"AAMkADhAAAW-VPeAAA=","body":{"DestinationId":"deleteditems"}}`,
				"POST https://graph.microsoft.com/v1.0/users/48d31887-5fad-4d73-a9f5-3c356e68a038/messages/AAMkADhAAAW-VPeAAA%3D/move",
				[]string{"Content-Type", ctJSON}, `{"DestinationId":"deleteditems"}`},
			{"delete", "users.DeleteMessages", `{"user-id":"u1","message-id":"m1","If-Match":"W/\"abc\""}`,
				"DELETE https://graph.microsoft.com/v1.0/users/u1/messages/m1", []string{"If-Match", `W/"abc"`}, ""},
			{"reviews", "accessReviews.definitions.filterByCurrentUser", `{"on":"reviewer","top":2}`,
				"GET https://graph.microsoft.com/v1.0/identityGovernance/accessReviews/definitions/filterByCurrentUser(on='reviewer')?%24top=2", nil, ""},
		}},
		{"valid-rest-notion.yaml", []restCall{
			{"users", "get-users", `{"page_size":100}`, "GET https://api.notion.com/v1/users?page_size=100", []string{"Notion-Version", "2025-09-03"}, ""},
			{"self", "get-self", `{}`, "GET https://api.notion.com/v1/users/me", []string{"Notion-Version", "2025-09-03"}, ""},
			{"search", "post-search", `{"body":{"query":"External tasks","filter":{"value":"page","property":"object"},"sort":{"direction":"ascending","timestamp":"last_edited_time"}}}`,
				"POST https://api.notion.com/v1/search", []string{"Notion-Version", "2025-09-03", "Content-Type", ctJSON},
				`{"filter":{"property":"object","value":"page"},"query":"External tasks","sort":{"direction":"ascending","timestamp":"last_edited_time"}}`},
			{"query", "query-data-source", `{"data_source_id":"ds1","filter_properties":["title","iAk8"],"body":{"page_size":10,"sorts":[{"property":"Name","direction":"ascending"}]}}`,
				"POST https://api.notion.com/v1/data_sources/ds1/query?filter_properties=title&filter_properties=iAk8",
				[]string{"Notion-Version", "2025-09-03", "Content-Type", ctJSON}, `{"page_size":10,"sorts":[{"direction":"ascending","property":"Name"}]}`},
			{"delete", "delete-a-block", `{"block_id":"b1"}`, "DELETE https://api.notion.com/v1/blocks/b1", []string{"Notion-Version", "2025-09-03"}, ""},
		}},
		{"valid-rest-google-play.yaml", []restCall{
			{"reviews", "androidpublisher.reviews.list", `{"packageName":"com.example.app","maxResults":10,"translationLanguage":"de-AT"}`,
				"GET https://androidpublisher.googleapis.com/androidpublisher/v3/applications/com.example.app/reviews?maxResults=10&translationLanguage=de-AT", nil, ""},
			{"commit with the fixed value", "androidpublisher.edits.commit", `{"packageName":"com.example.app","editId":"e1"}`,
				"POST https://androidpublisher.googleapis.com/androidpublisher/v3/applications/com.example.app/edits/e1:commit?changesNotSentForReview=true", nil, ""},
			{"users", "androidpublisher.users.list", `{"parent":"developers/123","pageSize":-1}`,
				"GET https://androidpublisher.googleapis.com/androidpublisher/v3/developers/123/users?pageSize=-1", nil, ""},
			{"reply", "androidpublisher.reviews.reply", `{"packageName":"com.example.app","reviewId":"r1","body":{"replyText":"Thanks!"}}`,
				"POST https://androidpublisher.googleapis.com/androidpublisher/v3/applications/com.example.app/reviews/r1:reply",
				[]string{"Content-Type", ctJSON}, `{"replyText":"Thanks!"}`},
			{"orders", "androidpublisher.orders.batchget", `{"packageName":"com.example.app","orderIds":["GPA.1","GPA.2"]}`,
				"GET https://androidpublisher.googleapis.com/androidpublisher/v3/applications/com.example.app/orders:batchGet?orderIds=GPA.1&orderIds=GPA.2", nil, ""},
		}},
	}
	for _, ex := range examples {
		plans, spec := restExample(t, ex.file)
		tools := map[string]bool{}
		for _, c := range ex.calls {
			tools[c.tool] = true
			t.Run(strings.TrimSuffix(strings.TrimPrefix(ex.file, "valid-rest-"), ".yaml")+"/"+c.name, func(t *testing.T) {
				checkRestCall(t, plans, spec.BaseURL, spec.Headers, c)
			})
		}
		if len(tools) < 3 {
			t.Errorf("%s has calls of %d tools, want at least 3", ex.file, len(tools))
		}
	}
}

// TestRestRequestRows pins the rows that build a request. The rows that
// refuse are in TestRestRefusals.
func TestRestRequestRows(t *testing.T) {
	content := restCompiled(t, restDoc("github", "{baseUrl: https://api.github.com, tools: ["+restContentTool+"]}", ""))
	github, _ := restExample(t, "valid-rest-github.yaml")
	msgraph, _ := restExample(t, "valid-rest-msgraph.yaml")
	slack, _ := restExample(t, "valid-rest-slack.yaml")
	form := restCompiled(t, restSet("form", `{type: object, properties: {a: {type: [string, "null"]}, l: {type: array, items: {type: [integer, "null"]}}, z: {type: boolean}}}`))
	brackets := restCompiled(t, restSet("form_brackets", `{type: object, properties: {o: {type: object}, e: {type: array}}}`))
	json := restCompiled(t, restSet("json", `{type: object, properties: {a: {type: [string, "null"]}}}`))
	const twenty = "12345678901234567890"
	accept := []RestHeader{{Name: "Accept", Value: "application/vnd.github+json"}, {Name: "X-GitHub-Api-Version", Value: "2022-11-28"}}
	traced := restCompiled(t, restTools(`{name: traced, access: read, description: Traced., request: {method: GET, path: /t}, params: {trace: {in: header, name: x-trace, type: string}}}`))
	lower := []RestHeader{{Name: "accept", Value: "text/plain"}, {Name: "x-trace", Value: "fixed"}, {Name: "X-TRACE", Value: "fixed again"}}
	rows := []struct {
		plans *restPlans
		base  string
		fixed []RestHeader
		call  restCall
	}{
		{content, "https://api.github.com", nil, restCall{"row 1: three parts", "repos_get-content", `{"owner":"octocat","repo":"hello","path":"docs/api/readme.md","ref":"main"}`,
			"GET https://api.github.com/repos/octocat/hello/contents/docs/api/readme.md?ref=main", nil, ""}},
		{content, "https://api.github.com", nil, restCall{"row 1: %2e%2e stays a name", "repos_get-content", `{"owner":"o","repo":"r","path":"%2e%2e/x"}`,
			"GET https://api.github.com/repos/o/r/contents/%252e%252e/x", nil, ""}},
		{content, "https://api.github.com", nil, restCall{"row 1: a part with ? and #", "repos_get-content", `{"owner":"o","repo":"r","path":"a?b#c/d e.md"}`,
			"GET https://api.github.com/repos/o/r/contents/a%3Fb%23c/d%20e.md", nil, ""}},
		{content, "https://api.github.com", nil, restCall{"row 2: a/b without slashes", "repos_get-content", `{"owner":"a/b","repo":"r","path":"x"}`,
			"GET https://api.github.com/repos/a%2Fb/r/contents/x", nil, ""}},
		{msgraph, "https://graph.microsoft.com/v1.0", nil, restCall{"row 6: comma", "users.user.ListUser", `{"select":["a,b","c&d","e f"]}`,
			"GET https://graph.microsoft.com/v1.0/users?%24select=a%2Cb,c%26d,e%20f", nil, ""}},
		{msgraph, "https://graph.microsoft.com/v1.0", nil, restCall{"row 6: comma with no entry", "users.user.ListUser", `{"select":[]}`,
			"GET https://graph.microsoft.com/v1.0/users", nil, ""}},
		{github, "https://api.github.com", nil, restCall{"row 6: repeat", "orgs_list-pat-grants", `{"org":"o","owner":["a,b","c&d","e f"]}`,
			"GET https://api.github.com/orgs/o/personal-access-tokens?owner=a%2Cb&owner=c%26d&owner=e%20f", nil, ""}},
		{github, "https://api.github.com", nil, restCall{"row 7: twenty digits in the path and the query", "issues_list-comments",
			`{"owner":"o","repo":"r","issue_number":` + twenty + `,"page":-` + twenty + `}`,
			"GET https://api.github.com/repos/o/r/issues/" + twenty + "/comments?page=-" + twenty, nil, ""}},
		{github, "https://api.github.com", nil, restCall{"row 7: twenty digits in a JSON body", "repos_create-for-authenticated-user",
			`{"body":{"name":"n","team_id":` + twenty + `}}`, "POST https://api.github.com/user/repos", []string{"Content-Type", ctJSON},
			`{"name":"n","team_id":` + twenty + `}`}},
		{github, "https://api.github.com", nil, restCall{"row 8: a doubled key", "repos_get", `{"owner":"a","owner":"octocat","repo":"r"}`,
			"GET https://api.github.com/repos/octocat/r", nil, ""}},
		{github, "https://api.github.com", nil, restCall{"row 8: a doubled body key", "repos_create-for-authenticated-user", `{"body":{"name":5,"name":"Hello"}}`,
			"POST https://api.github.com/user/repos", []string{"Content-Type", ctJSON}, `{"name":"Hello"}`}},
		{github, "https://api.github.com", nil, restCall{"a JSON body without HTML escapes", "repos_create-for-authenticated-user",
			`{"body":{"name":"<a&b>","homepage":"\u2028"}}`, "POST https://api.github.com/user/repos", []string{"Content-Type", ctJSON},
			`{"homepage":"\u2028","name":"<a&b>"}`}},
		{github, "https://api.github.com", accept, restCall{"the server's headers after the defaults", "repos_get", `{"owner":"o","repo":"r"}`,
			"GET https://api.github.com/repos/o/r", []string{"Accept", "application/vnd.github+json", "X-GitHub-Api-Version", "2022-11-28"}, ""}},
		{form, "https://api.example.com", nil, restCall{"form leaves out a null", "items_set", `{"body":{"a":null,"l":[1,null,2],"z":true}}`,
			"POST https://api.example.com/items", []string{"Content-Type", ctForm}, "l=1&l=2&z=true"}},
		{brackets, "https://api.example.com", nil, restCall{"form_brackets leaves out a null", "items_set", `{"body":{"o":{"b":[null,{"c":"x y"},[]],"a":null,"d":{}},"e":[[1,[true]]]}}`,
			"POST https://api.example.com/items", []string{"Content-Type", ctForm}, "e%5B0%5D%5B0%5D=1&e%5B0%5D%5B1%5D%5B0%5D=true&o%5Bb%5D%5B1%5D%5Bc%5D=x%20y"}},
		{json, "https://api.example.com", nil, restCall{"JSON keeps a null", "items_set", `{"body":{"a":null}}`,
			"POST https://api.example.com/items", []string{"Content-Type", ctJSON}, `{"a":null}`}},
		{traced, "https://api.example.com", lower, restCall{"headers in lower case under one canonical name", "traced", `{"trace":"given"}`,
			"GET https://api.example.com/t", []string{"Accept", "text/plain", "X-Trace", "given"}, ""}},
		{traced, "https://api.example.com", lower, restCall{"a fixed header in lower case under its canonical name", "traced", `{}`,
			"GET https://api.example.com/t", []string{"Accept", "text/plain", "X-Trace", "fixed again"}, ""}},
		{brackets, "https://api.example.com", nil, restCall{"a _method below the top level", "items_set", `{"body":{"o":{"_method":"DELETE"}}}`,
			"POST https://api.example.com/items", []string{"Content-Type", ctForm}, "o%5B_method%5D=DELETE"}},
		{brackets, "https://api.example.com", nil, restCall{"a .method below the top level", "items_set", `{"body":{"o":{".method":"DELETE"}}}`,
			"POST https://api.example.com/items", []string{"Content-Type", ctForm}, "o%5B.method%5D=DELETE"}},
		{json, "https://api.example.com", nil, restCall{"a .method in a JSON body, whose keys are read as they are", "items_set", `{"body":{".method":"DELETE"}}`,
			"POST https://api.example.com/items", []string{"Content-Type", ctJSON}, `{".method":"DELETE"}`}},
		{slack, "https://slack.com/api", nil, restCall{"a space and method in a form body, which PHP reads as method", "chat_postMessage",
			`{"body":{"channel":"C1"," method":"DELETE"}}`, "POST https://slack.com/api/chat.postMessage", []string{"Content-Type", ctForm}, "%20method=DELETE&channel=C1"}},
		{brackets, "https://api.example.com", nil, restCall{"a space and method in a form_brackets body", "items_set", `{"body":{" method":"DELETE"}}`,
			"POST https://api.example.com/items", []string{"Content-Type", ctForm}, "%20method=DELETE"}},
	}
	for _, r := range rows {
		t.Run(r.call.name, func(t *testing.T) {
			checkRestCall(t, r.plans, r.base, r.fixed, r.call)
		})
	}
}

// TestRestRequestLeavesNoHost pins that a request whose URL would not go
// to the base's scheme and host is not built, and that the error is
// Straza's fault, not a refusal of the arguments.
func TestRestRequestLeavesNoHost(t *testing.T) {
	plans := restCompiled(t, restTools(restOKTool))
	for _, base := range []string{"https://api.example.com:x", "https://[::1", "api.example.com", "/items", ""} {
		_, err := plans.byName["items_get"].request(base, nil, json.RawMessage(`{"id":"a"}`))
		var refusal *restRefusal
		if err == nil || errors.As(err, &refusal) {
			t.Errorf("the base %q answers %v, want a fault of Straza", base, err)
		}
	}
}

// restAlloc runs the call args of plan and answers the bytes it
// allocated, with the request and the error.
func restAlloc(plan *restPlan, base string, args string) (uint64, *restRequest, error) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	req, err := plan.request(base, nil, json.RawMessage(args))
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, req, err
}

// TestRestRequestLimit pins the bound SPEC.md section 9.6 allows on a
// request: the URL and the body together hold at most restMaxRequestBytes, in
// the path, the query and each encoding of a body. A request at the limit is
// built, one byte more is refused, and arguments that are small on the wire
// and large once written are refused with a bounded allocation, so the
// request over the limit is never built whole.
func TestRestRequestLimit(t *testing.T) {
	const base, limit = "https://api.example.com", restMaxRequestBytes
	plans := restCompiled(t, restTools(restOKTool,
		`{name: q, access: read, description: Q., request: {method: GET, path: /items}, params: {q: {in: query, type: string}, `+
			`r: {in: query, name: '`+strings.Repeat("!", 128)+`', type: string, list: repeat}}}`,
		`{name: js, access: write, description: J., request: {method: POST, path: /items}, body: {type: object, properties: {s: {type: string}}}}`,
		`{name: fo, access: write, description: F., request: {method: POST, path: /items, encoding: form}, body: {type: object, properties: {s: {type: string}}}}`,
		`{name: fb, access: write, description: B., request: {method: POST, path: /items, encoding: form_brackets}, body: {type: object, properties: {o: {type: object}}}}`,
		`{name: both, access: write, description: Both., request: {method: POST, path: /both, encoding: form}, params: {q: {in: query, type: string}}, `+
			`body: {type: object, properties: {s: {type: string}}}}`))
	// fill answers text that restEscape writes as exactly n bytes, mostly
	// spaces, so the arguments stay near a third of what is written.
	fill := func(n int) string { return strings.Repeat(" ", n/3) + strings.Repeat("a", n%3) }
	edges := []struct {
		name, tool string
		n          int // the bytes of the written value at the limit
		args       func(n int) string
	}{
		{"a path", "items_get", limit - len(base+"/items/"), func(n int) string { return `{"id":"` + fill(n) + `"}` }},
		{"a query", "q", limit - len(base+"/items?q="), func(n int) string { return `{"q":"` + fill(n) + `"}` }},
		{"a JSON body", "js", limit - len(base+"/items") - len(`{"s":""}`), func(n int) string { return `{"body":{"s":"` + strings.Repeat("a", n) + `"}}` }},
		{"a form body", "fo", limit - len(base+"/items") - len("s="), func(n int) string { return `{"body":{"s":"` + fill(n) + `"}}` }},
		{"a form_brackets body", "fb", limit - len(base+"/items") - len("o%5Bk%5D="), func(n int) string { return `{"body":{"o":{"k":"` + fill(n) + `"}}}` }},
		{"a URL and a body together", "both", limit - len(base+"/both?q=") - limit/2 - len("s="),
			func(n int) string { return `{"q":"` + fill(limit/2) + `","body":{"s":"` + fill(n) + `"}}` }},
	}
	for _, e := range edges {
		t.Run(e.name+" at the limit", func(t *testing.T) {
			args := e.args(e.n)
			alloc, req, err := restAlloc(plans.byName[e.tool], base, args)
			t.Logf("%d bytes of arguments, %d bytes allocated", len(args), alloc)
			if err != nil {
				t.Fatalf("the call is refused: %v", err)
			}
			if got := len(req.URL) + len(req.Body); got != limit {
				t.Errorf("the URL and the body hold %d bytes, want %d", got, limit)
			}
			if bound := 6*uint64(limit) + 16*uint64(len(args)); alloc > bound {
				t.Errorf("the call allocated %d bytes, over %d", alloc, bound)
			}
		})
		t.Run(e.name+" one byte over the limit", func(t *testing.T) {
			args := e.args(e.n + 1)
			alloc, _, err := restAlloc(plans.byName[e.tool], base, args)
			t.Logf("%d bytes of arguments, %d bytes allocated", len(args), alloc)
			if err == nil || err.Error() != restRefused(restTooLarge) {
				t.Fatalf("the call answers %v, want the refusal of a request over the limit", err)
			}
			if bound := 3*uint64(limit) + 16*uint64(len(args)); alloc > bound {
				t.Errorf("the call allocated %d bytes, over %d", alloc, bound)
			}
		})
	}
	slack, _ := restExample(t, "valid-rest-slack.yaml")
	stripe, _ := restExample(t, "valid-rest-stripe.yaml")
	long := strings.Repeat("!", 64<<10)
	empties := func(n int) string { return strings.TrimSuffix(strings.Repeat(`"",`, n), ",") }
	large := []struct {
		name string
		plan *restPlan
		args string
	}{
		{"Slack chat_postMessage, a list under a long name", slack.byName["chat_postMessage"],
			`{"body":{"channel":"C1","` + long + `":[` + empties(1000) + `]}}`},
		{"Stripe PostPromotionCodes, a list below a long name", stripe.byName["PostPromotionCodes"],
			`{"body":{"promotion":{"type":"coupon"},"restrictions":{"currency_options":{"` + long + `":{"x":[` + empties(1000) + `]}}}}}`},
		{"a repeat list of empty strings under a long wire name", plans.byName["q"], `{"r":[` + empties(30_000) + `]}`},
		{"Stripe GetBalance, a repeat list of empty strings", stripe.byName["GetBalance"], `{"expand":[` + empties(600_000) + `]}`},
	}
	for _, c := range large {
		t.Run(c.name, func(t *testing.T) {
			alloc, _, err := restAlloc(c.plan, base, c.args)
			t.Logf("%d bytes of arguments, %d bytes allocated", len(c.args), alloc)
			if err == nil || err.Error() != restRefused(restTooLarge) {
				t.Fatalf("the call answers %v, want the refusal of a request over the limit", err)
			}
			// A buffer that doubles toward the limit and stops at it has
			// allocated less than three times the limit in all.
			if bound := 3*uint64(limit) + 64*uint64(len(c.args)); alloc > bound {
				t.Errorf("the call allocated %d bytes, over %d", alloc, bound)
			}
		})
	}
}

// TestRestBracketsCost pins that a form_brackets body costs time and
// memory in proportion to its arguments, also where an entry writes
// nothing: nulls, empty lists and empty objects under one long key, and a
// deep nest of one-entry objects under long keys. The long key's escaped
// form fills its slice exactly, so a name built afresh for each entry
// would copy the whole key once for each.
func TestRestBracketsCost(t *testing.T) {
	plans := restCompiled(t, restTools(
		`{name: charge, access: write, description: Charge., request: {method: POST, path: /c, encoding: form_brackets}, body: {type: object}}`,
		`{name: plain, access: write, description: Plain., request: {method: POST, path: /c, encoding: form}, body: {type: object}}`))
	const size, entries = 4 << 20, 99_000 // under the gateway's 100,000 values
	list := func(entry string) string { return "[" + entry + strings.Repeat(","+entry, entries-1) + "]" }
	// key answers a key that fills the arguments to near size beside the
	// list, whose escaped form fills its slice exactly.
	key := func(list string) string {
		probe := restEscape(nil, strings.Repeat("a", (size-len(list)-len(`{"body":{"":}}`))*3/4))
		k := strings.Repeat("a", cap(probe))
		if got := restEscape(nil, k); cap(got) != len(got) {
			t.Fatalf("the key leaves %d spare bytes", cap(got)-len(got))
		}
		return k
	}
	nest := func(depth, width int, leaf string) string {
		k := strings.Repeat("a", width)
		return `{"body":` + strings.Repeat(`{"`+k+`":`, depth) + leaf + strings.Repeat("}", depth+1)
	}
	cases := []struct {
		name, tool, args, body string
	}{
		{"99,000 nulls under a long key", "charge", `{"body":{"` + key(list("null")) + `":` + list("null") + `}}`, ""},
		{"99,000 empty lists under a long key", "charge", `{"body":{"` + key(list("[]")) + `":` + list("[]") + `}}`, ""},
		{"99,000 empty objects under a long key", "charge", `{"body":{"` + key(list("{}")) + `":` + list("{}") + `}}`, ""},
		{"120 one-entry objects under long keys", "charge", nest(120, 34_000, "null"), ""},
		{"120 one-entry objects under long keys with a value", "charge", nest(120, 34_000, `"x"`),
			strings.Repeat("a", 34_000) + strings.Repeat("%5B"+strings.Repeat("a", 34_000)+"%5D", 119) + "=x"},
		{"99,000 nulls under a long key in a form body", "plain", `{"body":{"` + key(list("null")) + `":` + list("null") + `}}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if len(c.args) > size {
				t.Fatalf("the arguments are %d bytes, over %d", len(c.args), size)
			}
			perByte, took, req, err := restMeasure(plans.byName[c.tool], []byte(c.args))
			t.Logf("%d bytes of arguments: %.1f bytes allocated for each, %v", len(c.args), perByte, took)
			if err != nil {
				t.Fatalf("the call is refused: %v", err)
			}
			if string(req.Body) != c.body {
				t.Errorf("the body is %d bytes, want %d", len(req.Body), len(c.body))
			}
			if perByte > 64 {
				t.Errorf("the call allocated %.1f bytes for each byte of the arguments, over 64", perByte)
			}
			if took > 5*time.Second {
				t.Errorf("the call took %v, over 5 s", took)
			}
		})
	}
}

// TestRestJSONBody pins that a JSON body is what encoding/json writes
// without HTML escapes, for every escape a string can need.
func TestRestJSONBody(t *testing.T) {
	plans := restCompiled(t, restSet("json", `{type: object}`))
	for _, body := range []string{
		`{"s":"\"\\\n\r\t\b\f\u0001\u001f\u007f\u2028\u2029<>&\u00e9\ufffd/"}`,
		`{"n":[1.50,-0,1e400,12345678901234567890,0.1e-7],"o":{"b":null,"a":true,"":false},"e":[],"m":{}}`,
		`{"z":"\ud800 a lone surrogate"}`,
	} {
		req, err := plans.byName["items_set"].request("https://api.example.com", nil, json.RawMessage(`{"body":`+body+`}`))
		if err != nil {
			t.Fatalf("%s is refused: %v", body, err)
		}
		var v any
		dec := json.NewDecoder(strings.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		if want := restStdJSON(t, v); string(req.Body) != want {
			t.Errorf("the body is\n%s\nwant\n%s", req.Body, want)
		}
	}
}

// restStdJSON answers v as encoding/json writes it without HTML escapes.
func restStdJSON(t *testing.T, v any) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// TestRestEscape pins the one encoder of the path, the query and a form
// body.
func TestRestEscape(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"AZaz09-._~", "AZaz09-._~"},
		{"a b", "a%20b"},
		{"a+b/c?d#e&f=g", "a%2Bb%2Fc%3Fd%23e%26f%3Dg"},
		{"[]{}%'\"", "%5B%5D%7B%7D%25%27%22"},
		{"\u00e9\u20ac", "%C3%A9%E2%82%AC"},
		{"\x00\x7f\xff", "%00%7F%FF"},
	} {
		if got := string(restEscape(nil, c.in)); got != c.want {
			t.Errorf("restEscape(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// restFuzzDoc is a server with a tool of every parameter kind and a body,
// once as JSON and once as form_brackets.
var restFuzzDoc = restDoc("fz", "{baseUrl: 'https://api.example.com/v1', headers: [{name: X-Version, value: '1'}], tools: ["+
	restFuzzTool("every_json", "json")+", "+restFuzzTool("every_form", "form_brackets")+", "+restFuzzTool("every_plain", "form")+"]}", "")

func restFuzzTool(name, enc string) string {
	props := `{name: {type: string, maxLength: 5}, tags: {type: array, uniqueItems: true, items: {type: string}}, size: {type: integer, minimum: 0}}`
	if enc != "form" {
		props = `{name: {type: string, maxLength: 5}, tags: {type: array, uniqueItems: true, items: {type: string}}, size: {type: integer, minimum: 0}, deep: {type: object}}`
	}
	return `{name: ` + name + `, access: write, description: Every kind., request: {method: POST, path: '/a/{p}/b/{s}/c{n}-{i}/{flag}/end', encoding: ` + enc + `}, params: {` +
		`p: {in: path, type: string, required: true}, s: {in: path, type: string, slashes: true, required: true}, n: {in: path, type: number, required: true}, ` +
		`i: {in: path, type: integer, required: true}, flag: {in: path, type: boolean, required: true}, q: {in: query, type: string}, ` +
		`qi: {in: query, type: integer, enum: [1, 2, 3]}, qn: {in: query, type: number}, qb: {in: query, type: boolean}, ` +
		`qr: {in: query, type: string, list: repeat}, qc: {in: query, type: integer, list: comma}, qf: {in: query, type: string, fixed: always}, ` +
		`h: {in: header, name: X-Thing, type: string}, hf: {in: header, name: X-Fixed, type: string, fixed: set}}, ` +
		`body: {type: object, properties: ` + props + `}}`
}

// FuzzRestRequest pins that for any arguments request either refuses or
// builds a request to the base's scheme and host whose path holds no
// segment that is empty, . or .. once decoded, whose headers hold no line
// break, and whose JSON body is JSON.
func FuzzRestRequest(f *testing.F) {
	m, err := Parse([]byte(restFuzzDoc))
	if err != nil {
		f.Fatal(err)
	}
	plans, err := compileRest("fz", m.Straza.Runtime.Rest)
	if err != nil {
		f.Fatal(err)
	}
	base := m.Straza.Runtime.Rest.BaseURL
	for _, seed := range []string{
		`{"p":"x","s":"a/b","n":1.5,"i":2,"flag":true}`,
		`{"p":".","s":"a/b","n":1,"i":2,"flag":false}`,
		`{"p":"%2e%2e","s":"%2e/%2E%2e","n":-0,"i":-1,"flag":true,"q":"a b","qr":["x","y"],"qc":[1,2],"h":"v"}`,
		`{"p":"x","s":"a//b","n":1,"i":1,"flag":true}`,
		`{"p":"x","s":"a","n":1,"i":1,"flag":true,"body":{"name":"ab","tags":["a","b"],"size":3,"deep":{"a":[{"b":null}]}}}`,
		`{"p":"x/y","s":"..","n":1e2,"i":1,"flag":true,"qi":2}`,
		`{"p":"x","s":"a","n":1,"i":1,"flag":true,"h":"a\r\nb"}`,
		`{"p":"x","s":"a","n":1,"i":1,"flag":true,"p":"."}`,
	} {
		f.Add([]byte(seed))
	}
	baseURL, _ := url.Parse(base)
	f.Fuzz(func(t *testing.T, args []byte) {
		for _, plan := range plans.byName {
			req, err := plan.request(base, m.Straza.Runtime.Rest.Headers, args)
			var refusal *restRefusal
			if err != nil {
				if !errors.As(err, &refusal) {
					t.Fatalf("%s answers an error that is no refusal: %v", plan.tool.Name, err)
				}
				continue
			}
			u, perr := url.Parse(req.URL)
			if perr != nil || u.Scheme != baseURL.Scheme || u.Host != baseURL.Host || u.Fragment != "" {
				t.Fatalf("%s builds the URL %q off the base %q", plan.tool.Name, req.URL, base)
			}
			for seg := range strings.SplitSeq(strings.TrimPrefix(u.EscapedPath(), "/"), "/") {
				if d, derr := url.PathUnescape(seg); derr != nil || d == "" || d == "." || d == ".." {
					t.Fatalf("%s builds the path %q with the segment %q", plan.tool.Name, u.EscapedPath(), seg)
				}
			}
			for name, vs := range req.Header {
				for _, v := range vs {
					if strings.ContainsAny(v, "\r\n\x00") {
						t.Fatalf("%s sends the header %s with %q", plan.tool.Name, name, v)
					}
				}
			}
			if plan.tool.Request.Encoding == "json" && req.Body != nil {
				var in map[string]any
				dec := json.NewDecoder(bytes.NewReader(args))
				dec.UseNumber()
				if err := dec.Decode(&in); err != nil || string(req.Body) != restStdJSON(t, in["body"]) {
					t.Fatalf("%s sends the JSON body %q, which is not what encoding/json writes", plan.tool.Name, req.Body)
				}
			}
		}
	})
}
