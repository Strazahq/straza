package agentguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
)

// TestFileToolsLoseTheirMarks pins what the harness sees of a tool that takes
// a file: the schema without the keyword, and everything else as it was. A
// tool that takes none comes through as it is.
func TestFileToolsLoseTheirMarks(t *testing.T) {
	b := newFileBridge(t, &fileGateway{})
	listed, err := b.harness.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var sent []*mcp.Tool
	if err := json.Unmarshal([]byte(fileTools), &sent); err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != len(sent) {
		t.Fatalf("the harness sees %d tools, want %d", len(listed.Tools), len(sent))
	}
	for _, want := range sent {
		i := slices.IndexFunc(listed.Tools, func(x *mcp.Tool) bool { return x.Name == want.Name })
		got, _ := json.Marshal(listed.Tools[i].InputSchema)
		if strings.Contains(string(got), "x-straza-file") {
			t.Errorf("%s shows the mark to the harness: %s", want.Name, got)
		}
		plain, _ := json.Marshal(filesend.Strip(want.InputSchema.(map[string]any)))
		if string(got) != string(plain) {
			t.Errorf("%s shows %s, want %s", want.Name, got, plain)
		}
	}
}

// TestFileCallSendsFiles pins a call with files from end to end on the
// bridge's side: the file objects in the first request by the order of the
// spec, the second request with the same params and the bytes, and that
// neither request says where a file lies.
func TestFileCallSendsFiles(t *testing.T) {
	g := &fileGateway{}
	b := newFileBridge(t, g)
	one, two, three := "first picture", "", strings.Repeat("0123456789", 20000)
	b.inProject(t, "one.txt", one)
	b.inProject(t, "pictures/two.bin", two)
	cover := b.inProject(t, "pictures/three.txt", three)
	said, err := b.call(t, "ads__assets_mutate", map[string]any{"body": map[string]any{
		"note": "<b>&", "bid": json.Number("1.50"), "pictures": []any{map[string]any{"data": "one.txt"}, map[string]any{"data": "./pictures/two.bin"}}, "cover": cover}})
	if err != nil || said != "uploaded" {
		t.Fatalf("the agent reads %q, %v", said, err)
	}
	calls, uploads, tries := g.took()
	if len(calls) != 1 || len(uploads) != 1 || tries != 1 {
		t.Fatalf("strazad took %d calls and %d uploads, want one of each", len(calls), len(uploads))
	}
	up := uploads[0]
	if up.fault != nil || !slices.Equal(up.files, []string{three, one, two}) {
		t.Errorf("strazad read %d files, %v, want the cover, then the pictures in their order", len(up.files), up.fault)
	}
	files := filesOfCall(calls[0].Params.Arguments)
	var got []string
	for _, f := range files {
		got = append(got, fmt.Sprint(f.ID, " ", f.Name, " ", f.MimeType, " ", f.Size))
	}
	if want := []string{"f1 three.txt text/plain 200000", "f2 one.txt text/plain 13", "f3 two.bin text/plain 0"}; !slices.Equal(got, want) {
		t.Errorf("the first request describes %q, want %q", got, want)
	}
	if string(up.call.raw) != string(calls[0].raw) || !strings.Contains(string(up.call.raw), `"bid":1.50`) {
		t.Errorf("the second request has the params %s, want those of the first, %s", up.call.raw, calls[0].raw)
	}
	if string(up.call.ID) == string(calls[0].ID) || up.call.Method != "tools/call" {
		t.Errorf("the second request is a %s with the id %s, the id of the first", up.call.Method, up.call.ID)
	}
	first, second := calls[0].header, up.call.header
	for k, want := range map[string]string{filesend.HeaderFiles: "1", filesend.HeaderSession: fileSession, "Expect": "100-continue",
		"Mcp-Session-Id": "conn-1", localapi.HeaderHarness: "claude-code", localapi.HeaderHarnessProcess: rigProcess} {
		if second.Get(k) != want {
			t.Errorf("the second request has %s: %q, want %q", k, second.Get(k), want)
		}
	}
	for k, v := range first {
		if k != "Content-Type" && k != "Content-Length" && k != "Connection" && !slices.Equal(second[k], v) {
			t.Errorf("the second request has %s: %q, want the first's %q", k, second[k], v)
		}
	}
	if second.Get("Connection") != "" {
		t.Errorf("the second request says Connection: %q", second.Get("Connection"))
	}
	everything := g.everything()
	for _, secret := range []string{b.base, filepath.Base(b.base), "Project", "pictures/", `pictures\`, "sub"} {
		if strings.Contains(everything, secret) {
			t.Errorf("strazad was sent %q, which says where a file lies", secret)
		}
	}
	if strings.Count(everything, "Straza-Files:[1]") != strings.Count(everything, "POST ") {
		t.Errorf("not every POST says that this client can send files: %s", everything)
	}
}

// TestFileCallReadsAreJudged pins what the service is asked before a byte of
// a file is read: the read of that file under every name it has, for the tool
// that takes it, in the folder and by the process of the bridge.
func TestFileCallReadsAreJudged(t *testing.T) {
	b := newFileBridge(t, &fileGateway{})
	b.inProject(t, "app.aab", zipped(100))
	symlink(t, "app.aab", filepath.Join(b.project, "newest.aab"))
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "newest.aab"}); err != nil || said != "uploaded" {
		t.Fatalf("the agent reads %q, %v", said, err)
	}
	asked := b.svc.decided()
	if len(asked) != 1 {
		t.Fatalf("the service was asked %d times, want once", len(asked))
	}
	req := asked[0]
	paths := []string{filepath.Join(b.project, "app.aab")}
	for _, p := range []string{filepath.Join(b.named, "app.aab"), filepath.Join(b.named, "newest.aab")} {
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if !req.SendsFile || req.NativeTool != "play__bundle_upload" || req.Harness != (localapi.Harness{Name: "claude-code", Version: "mcp"}) ||
		req.Event.Kind != policy.EventToolPre || req.Event.Tool != policy.ToolFileRead || req.Event.Workspace != b.named || !slices.Equal(req.Event.Paths, paths) {
		t.Errorf("the service was asked about %+v, want the read of %q", req, paths)
	}
}

// TestFileCallRefusals pins every sentence an agent reads for a file that is
// not sent, and that nothing at all reaches strazad then.
func TestFileCallRefusals(t *testing.T) {
	deny := func(reason string) func(*fileBridge) {
		return func(b *fileBridge) {
			b.svc.decision = &policy.Decision{Effect: policy.EffectDeny, SetName: "guard", RuleID: "no-env", Reason: reason}
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*fileBridge)
		tool  string // play__bundle_upload when empty
		body  any
		want  string // {in} is the project as the harness names it, {base} the folder above
	}{
		{name: "outside", body: "../outside/key.pem",
			want: "The file ../outside/key.pem lies outside {in}, the folder this harness works in, so nothing was sent. Copy it into that folder and give the new path."},
		{name: "outside, with line breaks in the path", body: "../outside/a\n\u202eb",
			want: "The file ../outside/ab lies outside {in}, the folder this harness works in, so nothing was sent. Copy it into that folder and give the new path."},
		{name: "a folder", body: "sub",
			want: "sub is not a plain file, so nothing was sent. Give the path of a file, or pack a folder into one file first."},
		{name: "a number for a path", body: 7,
			want: "The tool play__bundle_upload was not called, because the argument body takes the path of a file and got 7. Nothing was sent. Correct the arguments, then call the tool again."},
		{name: "a file object that the agent made up", body: map[string]any{"id": "f1"},
			want: `The tool play__bundle_upload was not called, because the argument body takes the path of a file and got {"id":"f1"}. Nothing was sent. Correct the arguments, then call the tool again.`},
		{name: "nothing for a path", body: nil,
			want: "The tool play__bundle_upload was not called, because the argument body takes the path of a file and got null. Nothing was sent. Correct the arguments, then call the tool again."},
		{name: "an empty text for a path", body: "",
			want: `The tool play__bundle_upload was not called, because the argument body takes the path of a file and got "". Nothing was sent. Correct the arguments, then call the tool again.`},
		{name: "an argument below others", tool: "ads__assets_mutate", body: map[string]any{"pictures": []any{map[string]any{"data": "notes.txt"}, map[string]any{"data": true}}},
			want: "The tool ads__assets_mutate was not called, because the argument body.pictures[1].data takes the path of a file and got true. Nothing was sent. Correct the arguments, then call the tool again."},
		{name: "a path that names nothing", body: "build/app.aab",
			want: "There is no file build/app.aab in {in}, the folder this harness works in, so nothing was sent. Check the path, then call the tool again."},
		{name: "a type the tool does not take", body: "notes.txt",
			want: "The file notes.txt is text/plain with 5 bytes, and the tool play__bundle_upload takes application/zip or every image type up to 2 KB. Nothing was sent. Give another file."},
		{name: "a rule that asks for an approval", body: "at.zip", setup: func(b *fileBridge) {
			deny("Straza: the rule guard/ask asks for an approval, so nothing was sent. Tell the user.")(b)
			b.svc.fileRead = localapi.FileReadRefused
		}, want: "Straza: the rule guard/ask asks for an approval, so nothing was sent. Tell the user."},
		{name: "one byte too large", body: "over.zip",
			want: "The file over.zip is application/zip with 2,001 bytes, and the tool play__bundle_upload takes application/zip or every image type up to 2,000 bytes. Nothing was sent. Give another file."},
		{name: "a value of another kind around the file", tool: "ads__assets_mutate", body: "notes.txt",
			want: "The tool ads__assets_mutate was not called, because the argument body is of another kind than the tool's schema says, and the schema marks a file in it. Nothing was sent. Correct the arguments, then call the tool again."},
		{name: "eleven files", tool: "ads__assets_mutate", body: map[string]any{"pictures": elevenPictures()},
			want: "The tool ads__assets_mutate was not called, because the argument body.pictures[10].data is file number 11 of the call, and a call holds at most 10. Nothing was sent. Correct the arguments, then call the tool again."},
		{name: "the second file is refused", tool: "ads__assets_mutate", body: map[string]any{"cover": "notes.txt", "pictures": []any{map[string]any{"data": "gone"}}},
			want: "There is no file gone in {in}, the folder this harness works in, so nothing was sent. Check the path, then call the tool again."},
		{name: "a rule forbids the read", body: "at.zip", setup: deny("Straza: secrets stay here."),
			want: "Straza: this machine's policy forbids reading at.zip (secrets stay here), so nothing was sent. Tell the user."},
		{name: "a rule without a reason", body: "at.zip", setup: deny(""),
			want: "Straza: this machine's policy forbids reading at.zip (no-env), so nothing was sent. Tell the user."},
		{name: "the default deny of an older service", body: "at.zip", setup: func(b *fileBridge) {
			b.svc.decision = &policy.Decision{Effect: policy.EffectDeny, Default: true, Reason: "Straza: file.read is not permitted by default in this profile. Ask an admin for a policy rule that allows it."}
			b.svc.older = true
		}, want: readOldJudge},
		{name: "an older service that allows every read", body: "at.zip", setup: func(b *fileBridge) { b.svc.older = true }, want: readOldJudge},
		{name: "an older service that could not judge", body: "at.zip", setup: func(b *fileBridge) {
			b.svc.journal = &localapi.Journal{FailClosed: true}
			b.svc.older = true
		}, want: readOldJudge},
		{name: "a revoked session on an older service", body: "at.zip", setup: func(b *fileBridge) { b.svc.refuse, b.svc.older = "session revoked (by an admin).", true }, want: readOldJudge},
		{name: "a policy that could not be judged", body: "at.zip", setup: func(b *fileBridge) {
			deny("Straza: session token expired")(b)
			b.svc.journal = &localapi.Journal{FailClosed: true}
		}, want: "Straza: this machine's policy could not be checked, so nothing was sent. Tell the user to run straza doctor."},
		{name: "an approval that is left open", body: "at.zip", setup: func(b *fileBridge) {
			b.svc.decision = &policy.Decision{Effect: policy.EffectAllow, Approve: &policy.ApproveSpec{}}
		}, want: "Straza: this machine's policy could not be checked, so nothing was sent. Tell the user to run straza doctor."},
		{name: "an answer that is no decision", body: "at.zip", setup: func(b *fileBridge) { b.svc.decision = &policy.Decision{} },
			want: "Straza: this machine's policy could not be checked, so nothing was sent. Tell the user to run straza doctor."},
		{name: "no service", body: "at.zip", setup: func(b *fileBridge) {
			b.p.files.decide = func(context.Context, localapi.DecideRequest) (localapi.DecideAnswer, error) {
				return localapi.DecideAnswer{}, localapi.ErrUnreachable
			}
		}, want: "Straza: this machine's policy could not be checked, so nothing was sent. Tell the user to run straza doctor."},
		{name: "a revoked session", body: "at.zip", setup: func(b *fileBridge) { b.svc.refuse = "session revoked (by an admin). Inform the user and stop." },
			want: "Straza: session revoked (by an admin). Inform the user and stop."},
		{name: "a folder above the home folder", body: "app.aab", setup: func(b *fileBridge) { b.p.files.folder = folderOf(t, b.base, b.base) },
			want: "Straza: this harness was started in {base}, which is the home folder or a folder above it, so no file can be sent from here. Tell the user to start it in a project folder."},
		{name: "the root of a drive", body: "app.aab", setup: func(b *fileBridge) {
			root := filepath.VolumeName(b.base) + string(filepath.Separator)
			b.p.files.folder = folderOf(t, root, root)
		}, want: "Straza: this harness was started in {root}, the root of a drive, so no file can be sent from here. Tell the user to start it in a project folder."},
		{name: "a folder that is not known", body: "app.aab", setup: func(b *fileBridge) { b.p.files.folder = folderOf(t, b.base, "") },
			want: "Straza: the folder this harness was started in is not known, so no file can be sent from here. Tell the user to start it in a project folder."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &fileGateway{}
			b := newFileBridge(t, g)
			t.Setenv("HOME", filepath.Join(b.base, "home"))
			t.Setenv("USERPROFILE", filepath.Join(b.base, "home"))
			b.inProject(t, "notes.txt", "notes")
			b.inProject(t, "at.zip", zipped(2000))
			b.inProject(t, "over.zip", zipped(2001))
			if tc.setup != nil {
				tc.setup(b)
			}
			tool := tc.tool
			if tool == "" {
				tool = "play__bundle_upload"
			}
			said, err := b.call(t, tool, map[string]any{"body": tc.body})
			if want := strings.NewReplacer("{in}", b.named, "{base}", b.base, "{root}", filepath.VolumeName(b.base)+string(filepath.Separator)).Replace(tc.want); err == nil || said != want {
				t.Errorf("the agent reads %q, %v\nwant %q", said, err, want)
			}
			if b.svc.older && len(b.svc.decides) != 0 {
				t.Error("an older service judged the read, and its record holds the whole path")
			}
			if calls, _, tries := g.took(); len(calls) != 0 || tries != 0 {
				t.Errorf("strazad got %d calls and %d uploads, want none", len(calls), tries)
			}
		})
	}
}

func elevenPictures() []any {
	var out []any
	for range 11 {
		out = append(out, map[string]any{"data": "notes.txt"})
	}
	return out
}

// TestFileCallNamesAndRights pins what the agent reads for a file whose name
// or whose rights keep it here.
func TestFileCallNamesAndRights(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("Windows has no such names, and root reads every file")
	}
	g := &fileGateway{}
	b := newFileBridge(t, g)
	b.inProject(t, `a"b.zip`, zipped(100))
	for _, name := range []string{"shut.zip", "shut/app.zip"} {
		path := b.inProject(t, name, zipped(100))
		if name != "shut.zip" {
			path = filepath.Dir(path)
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}
	for name, want := range map[string]string{
		`a"b.zip`:      `The name of a"b.zip holds a quote, a backslash or a character that cannot be sent, or has more than 255 bytes, so nothing was sent. Give a copy with another name.`,
		"shut.zip":     "The file shut.zip cannot be read (permission denied), so nothing was sent. Give another file, or tell the user that this one cannot be read.",
		"shut/app.zip": "The file shut/app.zip cannot be read (permission denied), so nothing was sent. Give another file, or tell the user that this one cannot be read.",
	} {
		if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": name}); err == nil || said != want {
			t.Errorf("the agent reads %q, %v\nwant %q", said, err, want)
		}
	}
	if calls, _, tries := g.took(); len(calls) != 0 || tries != 0 {
		t.Errorf("strazad got %d calls and %d uploads, want none", len(calls), tries)
	}
}

// TestFileCallLimit pins a file at the tool's limit, which is sent.
func TestFileCallLimit(t *testing.T) {
	g := &fileGateway{}
	b := newFileBridge(t, g)
	b.inProject(t, "at.zip", zipped(2000))
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "at.zip"}); err != nil || said != "uploaded" {
		t.Errorf("the agent reads %q, %v", said, err)
	}
}

// TestFileCallFromHome pins that a harness in the home folder sends no file
// and still makes every call without one.
func TestFileCallFromHome(t *testing.T) {
	g := &fileGateway{}
	b := newFileBridge(t, g)
	t.Setenv("HOME", b.project)
	t.Setenv("USERPROFILE", b.project)
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "app.aab"}); err == nil || !strings.HasPrefix(said, "Straza: this harness was started in "+b.named+", which is") {
		t.Errorf("the agent reads %q, %v", said, err)
	}
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"track": "beta"}); err != nil || said != "ran without a file" {
		t.Errorf("a call without a file reads %q, %v", said, err)
	}
	if said, err := b.call(t, "play__edits_list", map[string]any{"body": "app.aab"}); err != nil || said != "ran without a file" {
		t.Errorf("a call of another tool reads %q, %v", said, err)
	}
	if asked := b.svc.decided(); len(asked) != 0 {
		t.Errorf("the service was asked about %d reads, want none", len(asked))
	}
}

// TestCallWithoutFileIsUntouched pins that the arguments of a call without a
// file reach strazad as the harness sent them, and that nobody takes an answer
// to such a call for "send the file".
func TestCallWithoutFileIsUntouched(t *testing.T) {
	g := &fileGateway{}
	b := newFileBridge(t, g)
	for _, tool := range []string{"play__bundle_upload", "play__edits_list"} {
		args := json.RawMessage(`{"track":"beta","z":1.50,"a":{"b":[1e3,"é<&>"]}}`)
		if said, err := b.call(t, tool, args); err != nil || said != "ran without a file" {
			t.Fatalf("%s: the agent reads %q, %v", tool, said, err)
		}
		calls, _, _ := g.took()
		if got := calls[len(calls)-1].Params.Arguments; string(got) != string(args) {
			t.Errorf("%s: strazad got %s, want %s", tool, got, args)
		}
	}
	g.first = func(w http.ResponseWriter, call rpcCall) bool { sendTheFile(w, call.ID); return true }
	for _, tool := range []string{"play__bundle_upload", "play__edits_list"} {
		if said, err := b.call(t, tool, map[string]any{"track": "beta"}); err == nil || said != "The call may run. Send the file now." {
			t.Errorf("%s: the agent reads %q, %v, want the error as it came", tool, said, err)
		}
	}
	if _, _, tries := g.took(); tries != 0 {
		t.Errorf("the bridge sent %d uploads for calls without a file", tries)
	}
}

// TestFileCallTicket pins the ticket ahead of a call with a file: the same
// objects under action.args, with the order counted there, and no upload.
func TestFileCallTicket(t *testing.T) {
	g := &fileGateway{first: func(w http.ResponseWriter, call rpcCall) bool {
		if call.Params.Name != "straza__approval_request" {
			return false
		}
		if strings.Contains(string(call.raw), "again") {
			sendTheFile(w, call.ID)
			return true
		}
		fileResult(w, call.ID, "ticket opened")
		return true
	}}
	b := newFileBridge(t, g)
	b.inProject(t, "app.aab", zipped(100))
	action := map[string]any{"tool": "mcp.call", "app": "play", "tool_name": "bundle_upload", "args": map[string]any{"track": "beta", "body": "app.aab"}}
	if said, err := b.call(t, "straza__approval_request", map[string]any{"action": action, "reason": "release"}); err != nil || said != "ticket opened" {
		t.Fatalf("the agent reads %q, %v", said, err)
	}
	if said, err := b.call(t, "play__bundle_upload", action["args"]); err != nil || said != "uploaded" {
		t.Fatalf("the agent reads %q, %v", said, err)
	}
	calls, _, _ := g.took()
	var ticket struct {
		Action struct {
			Args json.RawMessage `json:"args"`
		} `json:"action"`
	}
	if err := json.Unmarshal(calls[0].Params.Arguments, &ticket); err != nil {
		t.Fatal(err)
	}
	if string(ticket.Action.Args) != string(calls[1].Params.Arguments) || !strings.Contains(string(ticket.Action.Args), `"id":"f1"`) {
		t.Errorf("the ticket names %s, and the later call sends %s", ticket.Action.Args, calls[1].Params.Arguments)
	}
	if asked := b.svc.decided(); len(asked) != 2 || asked[0].NativeTool != "play__bundle_upload" {
		t.Errorf("the service was asked %+v, want the read for the tool of the described call", asked)
	}
	if said, err := b.call(t, "straza__approval_request", map[string]any{"action": action, "reason": "again"}); err == nil || said != "The call may run. Send the file now." {
		t.Errorf("the agent reads %q, %v, want the error as it came", said, err)
	}
	action["args"] = map[string]any{"body": "../outside/key.pem"}
	if said, err := b.call(t, "straza__approval_request", map[string]any{"action": action}); err == nil || !strings.Contains(said, "lies outside") {
		t.Errorf("a ticket for a file outside reads %q, %v", said, err)
	}
	for name, args := range map[string]any{
		"a tool nobody lists": map[string]any{"action": map[string]any{"tool": "mcp.call", "app": "play", "tool_name": "other", "args": map[string]any{"body": "app.aab"}}},
		"a shell command":     map[string]any{"action": map[string]any{"tool": "shell.exec", "command": "make"}},
		"no action":           map[string]any{"action": "make"},
		"no arguments":        map[string]any{"action": map[string]any{"tool": "mcp.call", "app": "play", "tool_name": "bundle_upload"}},
	} {
		if said, err := b.call(t, "straza__approval_request", args); err != nil || said != "ticket opened" {
			t.Errorf("%s: the agent reads %q, %v, want strazad's own answer", name, said, err)
		}
	}
	if _, _, tries := g.took(); tries != 1 {
		t.Errorf("the bridge sent %d uploads, want the one of the call itself", tries)
	}
}

// TestFileCallOfOneServerBridge pins the name that the service's record gets
// of a tool whose bridge fronts one server and lists it without the server.
func TestFileCallOfOneServerBridge(t *testing.T) {
	d := newSendDirs(t)
	var asked localapi.DecideRequest
	s := &fileSender{folder: folderOf(t, d.project, d.named), server: "play",
		decide: func(_ context.Context, req localapi.DecideRequest) (localapi.DecideAnswer, error) {
			asked = req
			return localapi.DecideAnswer{}, errors.New("not now")
		}}
	s.learn(fileMarks{"bundle_upload": {"type": "object", "properties": map[string]any{
		"body": map[string]any{"type": "string", "x-straza-file": map[string]any{"types": []any{"*/*"}, "maxBytes": 10}}}}})
	if _, err := s.open(context.Background(), "bundle_upload", json.RawMessage(`{"body":"app.aab"}`)); err == nil || err.Error() != readUndecided {
		t.Errorf("open = %v, want the refusal of a policy that could not be checked", err)
	}
	if asked.NativeTool != "play__bundle_upload" {
		t.Errorf("the service was asked for the tool %q", asked.NativeTool)
	}
}

// TestFileCallOfTheCommand pins the wiring of the command itself: it sends
// files from the folder it was started in, names the process that started it
// where it asks about them, and asks for the harness it fronts.
func TestFileCallOfTheCommand(t *testing.T) {
	d := newSendDirs(t)
	g := &fileGateway{}
	svc := newFakeService(t)
	svc.mcp = g
	t.Setenv("HOME", filepath.Join(d.base, "home"))
	t.Setenv("USERPROFILE", filepath.Join(d.base, "home"))
	t.Chdir(d.project)
	write(t, filepath.Join(d.project, "app.aab"), zipped(100))
	ctx, cancel := context.WithCancel(context.Background())
	ct, st := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- runMCPProxy(ctx, "codex", "", st) }()
	defer func() { cancel(); <-done }()
	harness, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &fileBridge{sendDirs: d, g: g, svc: svc, harness: harness}
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "app.aab"}); err != nil || said != "uploaded" {
		t.Fatalf("the agent reads %q, %v", said, err)
	}
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "../outside/key.pem"}); err == nil || !strings.Contains(said, "lies outside") {
		t.Errorf("a file outside reads %q, %v", said, err)
	}
	asked := svc.decided()
	if len(asked) != 1 || asked[0].Harness.Name != "codex" {
		t.Errorf("the service was asked %+v", asked)
	}
	parent := parentProcess()
	_, uploads, _ := g.took()
	if h := uploads[0].call.header; parent == "" || h.Get(localapi.HeaderHarnessProcess) != parent || h.Get(localapi.HeaderHarness) != "codex" {
		t.Errorf("the upload names the process %q and the harness %q, want %q", h.Get(localapi.HeaderHarnessProcess), h.Get(localapi.HeaderHarness), parent)
	}
	if got := svc.asker(); got != parent {
		t.Errorf("the question about the file names the process %q, want %q", got, parent)
	}
}
