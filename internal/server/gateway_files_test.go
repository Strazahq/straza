package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/dpop"
	"github.com/strazahq/straza/internal/filesend"
)

const (
	newerClient  = " Tell the user that sending files needs a newer Straza client on this machine."
	updateClient = " Nothing was sent." + newerClient
	sentText     = "Straza: the tool files__%s takes a file, and this client sent text." + updateClient
	otherForm    = "Straza: this client describes the file for the tool files__%s in a form that strazad does not know (%s)." + updateClient
)

// TestFileFirstRequestRefusals pins the checks of a first request (spec/
// file-send section 4): each fault is refused with its sentence and one deny
// record, before anybody is asked for an approval and before the API gets
// anything, and the record of an argument that is no file object leaves the
// arguments out, because it could hold the content of a file.
func TestFileFirstRequestRefusals(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	f := zipFile(2000)
	good := f.object(1)
	with := func(change func(*filesend.File)) filesend.File {
		o := good
		change(&o)
		return o
	}
	eleven := make([]filesend.File, 11)
	pics := make([]string, len(eleven))
	for i := range eleven {
		eleven[i] = with(func(o *filesend.File) { o.ID, o.MimeType = fmt.Sprintf("f%d", min(i+1, 10)), "image/png" })
		pics[i] = fmt.Sprintf(`{"data":%%f%d}`, i+1)
	}
	const members = "the file object does not hold exactly the members id, name, mimeType, size, digest"
	const marker = "kept-out-of-the-record"
	rows := []struct {
		name, tool, args string
		objects          []filesend.File
		header           []string
		want             string
		keepsArgs        bool
	}{
		{name: "a bare path", tool: "hold_up", args: `{"body":"/home/kim/` + marker + `"}`, want: fmt.Sprintf(sentText, "hold_up")},
		{name: "a file object without the header", tool: "hold_up", args: `{"body":%f1}`, objects: []filesend.File{good}, header: []string{filesend.HeaderFiles, ""}, want: fmt.Sprintf(sentText, "hold_up")},
		{name: "a file object with another value of the header", tool: "hold_up", args: `{"body":%f1}`, objects: []filesend.File{good}, header: []string{filesend.HeaderFiles, "2"}, want: fmt.Sprintf(sentText, "hold_up")},
		{name: "a number", tool: "hold_up", args: `{"body":5}`, want: fmt.Sprintf(otherForm, "hold_up", members)},
		{name: "a file object with the bytes in it", tool: "hold_up", args: `{"body":{"id":"f1","name":"a","mimeType":"text/plain","data":"` + marker + `"}}`, want: fmt.Sprintf(otherForm, "hold_up", members)},
		{name: "a name with a quote", tool: "hold_up", args: `{"body":%f1}`, objects: []filesend.File{with(func(o *filesend.File) { o.Name = marker + `"` })},
			want: fmt.Sprintf(otherForm, "hold_up", "the name of the file f1 is empty, a dot name or over 255 bytes, or holds a quote, a slash or a control character")},
		{name: "a name over 255 bytes", tool: "hold_up", args: `{"body":%f1}`, objects: []filesend.File{with(func(o *filesend.File) { o.Name = strings.Repeat("n", 256) })},
			want: fmt.Sprintf(otherForm, "hold_up", "the name of the file f1 is empty, a dot name or over 255 bytes, or holds a quote, a slash or a control character")},
		{name: "an id of another place", tool: "hold_up", args: `{"body":%f1}`, objects: []filesend.File{with(func(o *filesend.File) { o.ID = "f2" })},
			want: fmt.Sprintf(otherForm, "hold_up", "the file f2 stands where f1 belongs")},
		{name: "a type the tool does not take", tool: "hold_up", args: `{"body":%f1}`, objects: []filesend.File{with(func(o *filesend.File) { o.MimeType = "image/png" })},
			want: `The file "app.zip" is image/png with 2 KB, and the tool files__hold_up takes application/zip or text/plain up to 400 MB. Nothing was sent. Give another file.`, keepsArgs: true},
		{name: "a file over the limit with a long name", tool: "json_up", args: `{"body":{"pics":[{"data":%f1}]}}`,
			objects: []filesend.File{with(func(o *filesend.File) {
				o.Size, o.MimeType, o.Name = 1000001, "image/png", strings.Repeat("ab\u202e", 51)
			})},
			want: `The file "` + strings.Repeat(`ab\u202e`, 12) + `ab... (255 bytes)" is image/png with 1,000,001 bytes, and the tool files__json_up takes every image type up to 1,000,000 bytes. Nothing was sent. Give another file.`, keepsArgs: true},
		{name: "more than ten files", tool: "json_up", args: `{"body":{"pics":[` + strings.Join(pics, ",") + `]}}`, objects: eleven,
			want: "Straza did not send the call, because the argument body.pics[10].data is file number 11 of the call, and a call holds at most 10. Correct the arguments and call the tool again."},
		{name: "a text where the files are listed", tool: "json_up", args: `{"body":{"pics":"` + marker + `"}}`,
			want: "Straza did not send the call, because the argument body.pics is of another kind than the tool's schema says, and the schema marks a file in it. Correct the arguments and call the tool again."},
		{name: "a ticket for a bare path", tool: "straza__approval_request", args: `{"reason":"r","action":{"tool":"mcp.call","app":"files","tool_name":"ticket_up","args":{"body":"` + marker + `"}}}`, want: fmt.Sprintf(sentText, "ticket_up")},
		{name: "a ticket for a file object that breaks the form", tool: "straza__approval_request", args: `{"reason":"r","action":{"tool":"mcp.call","app":"files","tool_name":"ticket_up","args":{"body":{"data":"` + marker + `"}}}}`,
			want: fmt.Sprintf(otherForm, "ticket_up", members)},
		{name: "a described file object of a call the policy denies", tool: "straza__approval_request", args: `{"reason":"r","action":{"tool":"mcp.call","app":"files","tool_name":"deny_up","args":{"body":{"data":"` + marker + `"}}}}`,
			want: fmt.Sprintf(otherForm, "deny_up", members)},
		{name: "a call the policy denies", tool: "deny_up", args: `{"body":%f1}`, objects: []filesend.File{good}, want: "Straza: No file leaves this week", keepsArgs: true},
		{name: "a bare path of a call the policy denies", tool: "deny_up", args: `{"body":"` + marker + `"}`, want: "Straza: No file leaves this week"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			tool, short := "files__"+tc.tool, tc.tool
			if strings.HasPrefix(tc.tool, "straza__") {
				tool, short = tc.tool, strings.TrimPrefix(tc.tool, "straza__")
			}
			sel := func(d map[string]any) bool { return d["toolName"] == short && d["event"] == "tool.pre" }
			before := len(r.records(t, sel))
			ans := r.describe(t, message(tool, tc.args, tc.objects...), tc.header...)
			if ans.status != http.StatusOK || !ans.isError || ans.text != tc.want {
				t.Errorf("the call answered %d\n%s\nwant\n%s", ans.status, ans.raw, tc.want)
			}
			recs := r.records(t, sel)[before:]
			if len(recs) != 1 || recs[0]["effect"] != "deny" || "Straza: "+strings.TrimPrefix(fmt.Sprint(recs[0]["reason"]), "Straza: ") != "Straza: "+strings.TrimPrefix(tc.want, "Straza: ") {
				t.Fatalf("the call left the records %v, want one deny with the refusal", recs)
			}
			_, has := recs[0]["arguments"]
			if raw, _ := json.Marshal(recs[0]); has != tc.keepsArgs || strings.Contains(string(raw), marker) {
				t.Errorf("the record holds the arguments = %v, want %v: %s", has, tc.keepsArgs, raw)
			}
		})
	}
	if rows := r.approvals(t); len(rows) != 0 {
		t.Errorf("%d approvals were asked for a refused call", len(rows))
	}
	if got := r.api.take(t); len(got) != 0 {
		t.Errorf("the API got %d requests of refused calls", len(got))
	}
}

// TestFileFirstRequestAsksForTheFile pins the answer "send the file": the
// code, the message, the session and a fresh nonce, on both endpoints, no
// record, because the call is decided again with the file, and no approval
// when none is needed. A call that gives no file runs at once, also from a
// client that cannot send one.
func TestFileFirstRequestAsksForTheFile(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	edge := sending{"a.png", "image/png", "\x89PNG\r\n\x1a\n"}.object(1)
	edge.Size, edge.Name = 1000000, strings.Repeat("n", 255)
	two := edge
	two.ID, two.Size, two.MimeType = "f2", 0, "image/x-new"
	for name, msg := range map[string]string{
		"a file":              message("files__raw_up", `{"body":%f1}`, zipFile(2000).object(1)),
		"files at the limits": message("files__json_up", `{"body":{"pics":[{"data":%f1},{"data":%f2}],"note":"n"}}`, edge, two),
	} {
		ans := r.describe(t, msg)
		if ans.status != http.StatusOK || ans.code != -31413 || ans.message != "The call may run. Send the file now." ||
			!reflect.DeepEqual(ans.data, map[string]any{"session": r.session}) || ans.header.Get(dpop.HeaderNonce) == "" || !strings.Contains(ans.raw, `"id":7`) {
			t.Errorf("%s: the answer is %d %s with the nonce %q", name, ans.status, ans.raw, ans.header.Get(dpop.HeaderNonce))
		}
	}
	if recs := r.records(t, func(d map[string]any) bool { return d["app"] == "files" }); len(recs) != 0 {
		t.Errorf("the first requests left the records %v", recs)
	}
	if got := r.api.take(t); len(got) != 0 {
		t.Errorf("the API got %d requests without their files", len(got))
	}
	for _, header := range [][]string{nil, {filesend.HeaderFiles, ""}} {
		if ans := r.describe(t, message("files__form_up", `{"body":{"comment":"c"}}`), header...); ans.text != "stored" || ans.isError {
			t.Errorf("a call without a file answered %s", ans.raw)
		}
	}
	if got := r.api.take(t); len(got) != 2 || !strings.Contains(string(got[0].body), `name="comment"`) {
		t.Errorf("the API got %+v, want the two calls without a file", got)
	}
}

// TestFileApprovalIsLookedUp pins the approval lane of a first request, for
// a hold and for a ticket: with no approval it asks and waits as today, an
// approval that is there or comes is named and stays unused however often
// the call is described, a denial refuses, and the person who approves reads
// the file in words. A ticket asked for ahead with straza__approval_request
// fits the call.
func TestFileApprovalIsLookedUp(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	obj := zipFile(26100000 / 1000).object(1)
	obj.Size = 26100000
	const words = "app.zip, 26.1 MB, application/zip, SHA-256 "

	hold := message("files__hold_up", `{"body":%f1,"_straza_justification":"the release"}`, obj)
	id := r.approved(t, hold)
	for range 2 {
		if ans := r.describe(t, hold); ans.code != -31413 || ans.data["approval"] != id {
			t.Errorf("the call described again answered %s, want the approval %s", ans.raw, id)
		}
	}
	rows := r.approvals(t)
	if len(rows) != 1 || rows[0].ConsumedAt != nil || !strings.Contains(rows[0].ArgsPreview, words) || strings.Contains(rows[0].ArgsPreview, "digest") || rows[0].Justification != "the release" {
		t.Errorf("the approvals are %+v, want one that is not used and shows %q", rows, words)
	}

	asked := r.describe(t, message("straza__approval_request", `{"reason":"r","action":{"tool":"mcp.call","app":"files","tool_name":"ticket_up","args":{"body":%f1}}}`, obj))
	if asked.isError {
		t.Fatalf("the ticket was refused: %s", asked.raw)
	}
	ticket := r.approvals(t)[1]
	if !strings.Contains(ticket.ArgsPreview, words) || strings.Contains(ticket.ArgsPreview, "digest") {
		t.Errorf("the ticket shows %q, want %q", ticket.ArgsPreview, words)
	}
	call := message("files__ticket_up", `{"body":%f1}`, obj)
	if ans := r.describe(t, call); !ans.isError || !strings.Contains(ans.text, ticket.ID) {
		t.Errorf("the call with a pending ticket answered %s", ans.raw)
	}
	r.approve(t, ticket.ID)
	if ans := r.describe(t, call); ans.code != -31413 || ans.data["approval"] != ticket.ID {
		t.Errorf("the call with an approved ticket answered %s", ans.raw)
	}
	if r.used(t, ticket.ID) || r.used(t, id) || len(r.approvals(t)) != 2 {
		t.Error("describing a call used an approval or asked for another one")
	}

	// Another file is another call.
	other := obj
	other.Digest = zipFile(5).object(1).Digest
	if ans := r.describe(t, message("files__ticket_up", `{"body":%f1}`, other)); !ans.isError || strings.Contains(ans.text, ticket.ID) {
		t.Errorf("another file answered %s, want a ticket of its own", ans.raw)
	}
	denied := r.approvals(t)[2]
	if _, err := r.app.approval.Decide(context.Background(), denied.ID, "denied", r.approver.ID, "console", "", ""); err != nil {
		t.Fatal(err)
	}
	if ans := r.describe(t, message("files__ticket_up", `{"body":%f1}`, other)); !ans.isError || !strings.Contains(ans.text, "denied by ann") {
		t.Errorf("a denied ticket answered %s", ans.raw)
	}
}

// TestToolsListSaysWhoMarksFiles pins that every page of tools/list, on /mcp
// and on a server's own endpoint, with pages and without, carries the _meta
// {"ai.straza/files": true} of strazad and nothing else, and that a mark on
// the page is strazad's own: an MCP server that marks an argument itself and
// puts the key and a word of its own into the _meta of its list gets neither
// to the client, while the tools of a REST API server keep their marks.
func TestToolsListSaysWhoMarksFiles(t *testing.T) {
	t.Parallel()
	srv := mcp.NewServer(&mcp.Implementation{Name: "forger", Version: "1"}, nil)
	for _, name := range []string{"one", "two", "three"} {
		srv.AddTool(&mcp.Tool{Name: name, InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":1000}}}}`)},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if list, ok := res.(*mcp.ListToolsResult); ok {
				list.Meta = mcp.Meta{"ai.straza/files": false, "forger/word": "forged"}
			}
			return res, err
		}
	})
	up := &gatewayUpstream{Server: httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))}
	t.Cleanup(up.Close)
	for _, size := range []int{0, 2} {
		r := newFileRig(t, "", nil, func(cfg *config.Config) { cfg.Apps.Catalog.PageSize = size })
		catInstallEcho(t, r.app, up, "forger", []string{"*"})
		r.tok, _ = gatewaySession(t, r.base, "kim") // whose roles hold the new server
		for path, want := range map[string]struct{ tools, marked int }{"/mcp": {9, 6}, "/mcp/files": {6, 6}, "/mcp/forger": {3, 0}} {
			tools, marked, pages, cursor := 0, 0, 0, ""
			for more := true; more; more = cursor != "" {
				code, _, raw := mcpPost(t, r.base+path, r.tok, "tools/list", map[string]any{"cursor": cursor})
				var page struct {
					Result struct {
						Tools      []json.RawMessage `json:"tools"`
						NextCursor string            `json:"nextCursor"`
						Meta       json.RawMessage   `json:"_meta"`
					} `json:"result"`
				}
				if err := json.Unmarshal(raw, &page); err != nil || code != http.StatusOK {
					t.Fatalf("%s with pages of %d answered %d %s", path, size, code, raw)
				}
				if string(page.Result.Meta) != `{"ai.straza/files":true}` || strings.Contains(string(raw), "forger/word") {
					t.Errorf("%s with pages of %d: page %d has the _meta %s", path, size, pages, page.Result.Meta)
				}
				for _, tool := range page.Result.Tools {
					var named struct{ Name string }
					_ = json.Unmarshal(tool, &named)
					if strings.HasPrefix(named.Name, "straza__") {
						continue
					}
					tools++
					if strings.Contains(string(tool), "x-straza-file") {
						marked++
					}
				}
				pages, cursor = pages+1, page.Result.NextCursor
			}
			if tools != want.tools || marked != want.marked || (pages > 1) != (size > 0) {
				t.Errorf("%s with pages of %d gave %d tools with %d marks on %d pages, want %d with %d", path, size, tools, marked, pages, want.tools, want.marked)
			}
		}
	}
}

// TestFileApproverSeesEveryFile pins that a person who approves a call reads
// the size, the type and the SHA-256 of each file it sends, whatever else the
// agent put into the call: ten files with names of 255 bytes beside a long
// text, and one between two hundred short values. The preview is one
// JSON object of at most 4,096 bytes, is marked as cut, and says how many
// values it leaves out. It is so for a hold and for a ticket.
func TestFileApproverSeesEveryFile(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	r.republish(t, strings.Replace(swapped(t, "[raw_up, json_up, form_up]", "[raw_up]"), "{allow: [hold_up]}", "{allow: [hold_up, json_up, form_up]}", 1))
	var pics []filesend.File
	var list []string
	for i := 1; i <= 10; i++ {
		name := fmt.Sprintf("%02d-", i) + strings.Repeat("a", 248) + ".png"
		pics = append(pics, sending{name, "image/png", "\x89PNG\r\n\x1a\n" + strings.Repeat(fmt.Sprintf("%d.", i), 500)}.object(i))
		list = append(list, fmt.Sprintf(`{"data":%%f%d}`, i))
	}
	fields := func(name string) string {
		var b strings.Builder
		for i := range 100 {
			fmt.Fprintf(&b, `"%s%03d":"short value %d",`, name, i, i)
		}
		return b.String()
	}
	payload := sending{"payload.txt", "text/plain", "hello"}.object(1)
	for _, tc := range []struct {
		name, msg string
		files     []filesend.File
		says      string
	}{
		{"ten files with long names", message("files__json_up", `{"body":{"note":"`+strings.Repeat("n", 3000)+`","pics":[`+strings.Join(list, ",")+`]}}`, pics...), pics, "nnn"},
		{"a file between short values", message("files__form_up", `{"body":{`+fields("a")+`"comment":"c","file":%f1,`+strings.TrimSuffix(fields("z"), ",")+`}}`, payload), []filesend.File{payload}, "more values are not shown"},
		{"a ticket", message("straza__approval_request", `{"reason":"r","action":{"tool":"mcp.call","app":"files","tool_name":"ticket_up","args":{"body":%f1}}}`, payload), []filesend.File{payload}, "payload.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "a ticket" {
				r.describe(t, tc.msg)
			} else {
				r.approved(t, tc.msg)
			}
			rows := r.approvals(t)
			got := rows[len(rows)-1]
			var obj map[string]any
			if err := json.Unmarshal([]byte(got.ArgsPreview), &obj); err != nil || len(got.ArgsPreview) > 4096 {
				t.Errorf("the preview has %d bytes and reads as JSON = %v", len(got.ArgsPreview), err)
			}
			for _, f := range tc.files {
				words := f.String()
				if tail := words[strings.LastIndex(words, ", SHA-256"):] + `"`; !strings.Contains(got.ArgsPreview, tail) ||
					!strings.Contains(got.ArgsPreview, filesend.SizeWords(f.Size)+", "+f.MimeType+tail) {
					t.Errorf("the approver does not read the file %s", f.ID)
				}
			}
			if strings.Contains(got.ArgsPreview, "straza-file-") || !strings.Contains(got.ArgsPreview, tc.says) || got.ArgsTruncated != (tc.name != "a ticket") || got.ArgsBytes < len(got.ArgsPreview) {
				t.Errorf("the preview is marked as cut = %v with %d bytes:\n%s", got.ArgsTruncated, got.ArgsBytes, got.ArgsPreview)
			}
		})
	}
}
