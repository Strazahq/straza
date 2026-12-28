package agentguard

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/trace"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
)

// A tool of a REST API server can take a file (spec/file-send). The harness
// sees an argument that takes a path. The bridge opens the file, puts its
// name, type, size and SHA-256 in place of the path, and sends the call. When
// strazad answers that the call may run, the bridge sends it once more with
// the file behind it (mcpproxy_upload.go). The path stays on this machine.

// The sentences an agent reads when a file of its call was not sent. One that
// begins with "Straza:" tells it not to try again.
const (
	fileOutside    = "The file %s lies outside %s, the folder this harness works in, so nothing was sent. Copy it into that folder and give the new path."
	fileNone       = "There is no file %s in %s, the folder this harness works in, so nothing was sent. Check the path, then call the tool again."
	fileNoPlain    = "%s is not a plain file, so nothing was sent. Give the path of a file, or pack a folder into one file first."
	fileBadName    = "The name of %s holds a quote, a backslash or a character that cannot be sent, or has more than 255 bytes, so nothing was sent. Give a copy with another name."
	fileUnreadable = "The file %s cannot be read (%s), so nothing was sent. Give another file, or tell the user that this one cannot be read."
	fileNoFit      = "The file %s is %s with %s, and the tool %s takes %s up to %s. Nothing was sent. Give another file."
	fileChanged    = "The file %s changed after it was checked, so %s did not get the whole request. Call the tool again."
	fileStopped    = "The file %s could not be read to its end, so %s did not get the whole request. Call the tool again. If this repeats, tell the user."
	fileBadArgs    = "The tool %s was not called, because %s. Nothing was sent. Correct the arguments, then call the tool again."
	fileNoText     = "the argument %s takes the path of a file and got %s" // for fileBadArgs

	folderRoot    = "Straza: this harness was started in %s, the root of a drive, so no file can be sent from here. Tell the user to start it in a project folder."
	folderWide    = "Straza: this harness was started in %s, which is the home folder or a folder above it, so no file can be sent from here. Tell the user to start it in a project folder."
	folderUnknown = "Straza: the folder this harness was started in is not known, so no file can be sent from here. Tell the user to start it in a project folder."

	readForbidden = "Straza: this machine's policy forbids reading %s (%s), so nothing was sent. Tell the user."
	readUndecided = "Straza: this machine's policy could not be checked, so nothing was sent. Tell the user to run straza doctor."
	readOldJudge  = "Straza: the Straza service on this machine is older than straza mcp and cannot judge a file that a tool sends, so nothing was sent. Tell the user to finish the update of the Straza client, which restarts the service."
)

// fileRefusal is the error of a call that did not run, with the sentence the
// agent reads as it is.
type fileRefusal string

func (e fileRefusal) Error() string { return string(e) }

func fileRefused(format string, args ...any) error {
	return fileRefusal(fmt.Sprintf(format, args...))
}

// fileSender puts files in place of the paths of a call and sends them.
type fileSender struct {
	folder  *sendFolder
	harness localapi.Harness
	// decide asks the service whether this machine's policy lets the bridge
	// read a file.
	decide func(context.Context, localapi.DecideRequest) (localapi.DecideAnswer, error)
	// server is the one server the bridge fronts, empty for all of them, and
	// endpoint and upload reach the gateway through the service.
	server, endpoint string
	upload           http.RoundTripper

	mu      sync.Mutex
	schemas fileMarks
}

// fileMarks are the input schemas, by the name of the tool, whose marks of
// files are strazad's word.
type fileMarks map[string]map[string]any

// newFileSender returns the sender of a bridge for harness and server that
// process started in the folder dir, which the harness named folder. process
// is empty when the system names none.
func newFileSender(svc *localapi.Client, harness, server, process, dir, folder string) *fileSender {
	return &fileSender{
		folder:  openSendFolder(dir, folder),
		harness: localapi.Harness{Name: harness, Version: proxyHarnessVersion},
		decide:  svc.For(process).Decide,
		server:  server, endpoint: gatewayEndpoint(server),
		upload: uploadTransport(svc, harness),
	}
}

// learn keeps the marks of a whole listing in place of those it had.
func (s *fileSender) learn(marks fileMarks) {
	s.mu.Lock()
	s.schemas = marks
	s.mu.Unlock()
}

// listPages lists the tools of cs as the harness sees them, and the marks of
// their files. Only a page with filesend.ListMarksKey brings marks, and its
// schemas lose the keyword. The schemas of any other page stay as they came,
// because an older strazad passes on what an MCP server wrote, and a mark of
// such a server would make the bridge send it what it knows of a file. page
// runs after each page.
func listPages(ctx context.Context, cs *mcp.ClientSession, page func()) (tools []*mcp.Tool, marks fileMarks, err error) {
	marks = fileMarks{}
	params := &mcp.ListToolsParams{}
	for {
		res, err := cs.ListTools(ctx, params)
		if err != nil {
			return tools, nil, err
		}
		page()
		own, _ := res.Meta[filesend.ListMarksKey].(bool)
		for _, t := range res.Tools {
			delete(marks, t.Name)
			if schema, ok := t.InputSchema.(map[string]any); ok && own {
				marks[t.Name] = schema
				shown := *t // go-sdk may keep the page it answered
				shown.InputSchema = filesend.Strip(schema)
				t = &shown
			}
			tools = append(tools, t)
		}
		if res.NextCursor == "" {
			return tools, marks, nil
		}
		params.Cursor = res.NextCursor
	}
}

// approvalRequestTool is strazad's tool that asks for an approval ahead of a
// call. The arguments of that call stand under action.args.
const approvalRequestTool = mcpServerName + "__approval_request"

// marked returns the schema that marks the files in the arguments args of the
// tool name, and the tool that takes them: name itself, or for
// approvalRequestTool the tool of the call it describes. It is nil for a tool
// that is not listed.
func (s *fileSender) marked(name string, args json.RawMessage) (schema map[string]any, tool string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != approvalRequestTool {
		return s.schemas[name], name
	}
	var in struct {
		Action struct {
			App      string `json:"app"`
			ToolName string `json:"tool_name"`
		} `json:"action"`
	}
	_ = json.Unmarshal(args, &in) // strazad refuses arguments it cannot read
	tool = in.Action.App + "__" + in.Action.ToolName
	described := s.schemas[tool]
	if described == nil {
		return nil, tool
	}
	under := func(name string, v map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": map[string]any{name: v}}
	}
	return under("action", under("args", described)), tool
}

// fileCall is one tool call and the files it sends.
type fileCall struct {
	tool   string          // the tool that takes the files, for the sentences
	args   json.RawMessage // with a file object in place of each path
	files  []sentFile
	ticket bool // the call asks for an approval and sends no file itself

	first    firstRequest
	progress progress
}

// sentFile is one open file of a call and the object that describes it.
type sentFile struct {
	*openFile
	object filesend.File
	given  string // the path as the agent gave it, for a sentence
}

// close closes the files of c.
func (c *fileCall) close() {
	for _, f := range c.files {
		_ = f.f.Close()
	}
}

// callKey carries the *fileCall of a tool call that holds files.
type callKey struct{}

// filesIn returns the fileCall that ctx carries, nil for a call with none.
func filesIn(ctx context.Context) *fileCall {
	c, _ := ctx.Value(callKey{}).(*fileCall)
	return c
}

// callTool answers the harness's call req of the mirrored tool name. A call
// whose arguments name files goes on with the files' objects, and it is
// refused here, before anything is sent, when one of them may not be sent.
// Every other call goes on as it came.
func (p *mcpProxy) callTool(ctx context.Context, name string, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	start := time.Now()
	c, err := p.files.open(ctx, name, req.Params.Arguments)
	if err != nil {
		err = refusedUnsent(err.Error())
		p.journalCall(name, nil, err, &trace.Call{}, start, false)
		return nil, err
	}
	if len(c.files) == 0 {
		return p.callGateway(ctx, name, req.Params.Arguments)
	}
	defer c.close()
	c.progress.to(ctx, req, c.files)
	defer c.progress.stop()
	return p.callGateway(context.WithValue(ctx, callKey{}, c), name, c.args)
}

// open opens the files that the arguments args of the tool name give paths
// for, and describes each one in its place. The caller closes what it
// returns. Its errors are sentences for the agent, and then nothing stays
// open.
func (s *fileSender) open(ctx context.Context, name string, args json.RawMessage) (*fileCall, error) {
	schema, tool := s.marked(name, args)
	c := &fileCall{tool: tool, ticket: name == approvalRequestTool}
	var at *place
	out, err := filesend.Walk(schema, args, func(field string, m filesend.Mark, v any) (any, error) {
		if at == nil {
			here, err := s.place()
			if err != nil {
				return nil, err
			}
			at = &here
		}
		path, _ := v.(string)
		if path == "" {
			raw, _ := json.Marshal(v)
			return nil, fmt.Errorf(fileNoText, field, boundSentence(string(raw)))
		}
		f, err := s.take(ctx, tool, m, path, *at)
		if err != nil {
			return nil, err
		}
		f.object.ID = "f" + strconv.Itoa(len(c.files)+1)
		c.files = append(c.files, f)
		return f.object, nil
	})
	if err != nil {
		c.close()
		if !errors.As(err, new(fileRefusal)) {
			err = fileRefused(fileBadArgs, tool, strings.TrimSuffix(err.Error(), "."))
		}
		return nil, err
	}
	c.args = out
	return c, nil
}

// place returns where the folder lies, or the refusal of a folder that no
// file is sent from.
func (s *fileSender) place() (place, error) {
	at, err := s.folder.here()
	switch {
	case errors.Is(err, errFolderRoot):
		return at, fileRefused(folderRoot, boundSentence(s.folder.named))
	case errors.Is(err, errFolderHome):
		return at, fileRefused(folderWide, boundSentence(s.folder.named))
	case err != nil:
		return at, fileRefusal(folderUnknown)
	}
	return at, nil
}

// take opens the file path for the tool, and lets it pass by the folder's
// rule, by this machine's policy, by the mark m, and by nothing else. The
// policy is asked about the open file before a byte of it is read.
func (s *fileSender) take(ctx context.Context, tool string, m filesend.Mark, path string, at place) (sentFile, error) {
	f := sentFile{given: boundSentence(path)}
	var err error
	if f.openFile, err = s.folder.open(path, at); err != nil {
		return sentFile{}, s.untaken(err, f.given, tool)
	}
	if err = s.mayRead(ctx, tool, f); err == nil {
		err = f.describe(ctx, m, tool)
	}
	if err != nil {
		_ = f.f.Close()
		return sentFile{}, s.untaken(err, f.given, tool)
	}
	return f, nil
}

// untaken words err, why the file given was not taken for tool. An err that is
// a sentence stays as it is.
func (s *fileSender) untaken(err error, given, tool string) error {
	var unreadable unreadableError
	switch {
	case errors.As(err, new(fileRefusal)):
		return err
	case errors.Is(err, errOutside):
		return fileRefused(fileOutside, given, boundSentence(s.folder.named))
	case errors.Is(err, errNoFile):
		return fileRefused(fileNone, given, boundSentence(s.folder.named))
	case errors.Is(err, errNotPlain):
		return fileRefused(fileNoPlain, given)
	case errors.Is(err, errName):
		return fileRefused(fileBadName, given)
	case errors.As(err, &unreadable):
		return fileRefused(fileUnreadable, given, unreadable.why)
	case errors.Is(err, errUndecidable):
		return fileRefusal(readUndecided)
	}
	return fileRefused(fileChanged, given, tool)
}

// mayRead asks the service whether this machine's policy lets the tool have
// f. Only an allow with nothing left open lets it. A refusal of the service
// itself, such as that of a revoked session, reaches the agent in its own
// words, as it would for the call.
func (s *fileSender) mayRead(ctx context.Context, tool string, f sentFile) error {
	if s.server != "" {
		tool = s.server + "__" + tool
	}
	ans, err := s.decide(ctx, localapi.DecideRequest{
		Harness: s.harness, SendsFile: true, NativeTool: tool,
		Event: policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolFileRead, Paths: f.paths, Workspace: filepath.Clean(s.folder.named)},
	})
	d := ans.Decision
	var refused *localapi.RefusalError
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
		return fileRefusal(readOldJudge) // it does not know the route
	case errors.As(err, &refused):
		return fileRefusal(denyLine(refused.Msg))
	case err != nil || ans.FileRead == "" || ans.Journal.FailClosed:
		return fileRefusal(readUndecided)
	case d.Effect == policy.EffectDeny && ans.FileRead == localapi.FileReadRefused:
		return fileRefusal(boundSentence(d.Reason))
	case d.Effect == policy.EffectDeny:
		why := boundSentence(strings.TrimSuffix(strings.TrimPrefix(d.Reason, "Straza: "), "."))
		return fileRefused(readForbidden, f.given, cmp.Or(why, d.RuleID))
	case d.Effect != policy.EffectAllow || Unresolved(d):
		return fileRefusal(readUndecided)
	}
	return nil
}

// describe reads the open file and fills in its object: the type by its
// first bytes, the size and the SHA-256. It refuses a file that the mark m
// does not take, before it reads the rest.
func (f *sentFile) describe(ctx context.Context, m filesend.Mark, tool string) error {
	head := make([]byte, 512)
	n, err := f.f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return openError(err, errChanged)
	}
	kind, fits := filesend.TypeOf(m.Types, head[:n])
	if !fits || f.size > m.MaxBytes {
		if !fits {
			kind, _ = filesend.TypeOf([]string{"*/*"}, head[:n])
		}
		size, limit := filesend.SizesApart(f.size, m.MaxBytes)
		return fileRefused(fileNoFit, f.given, kind, size, tool, filesend.TypeWords(m.Types), limit)
	}
	sum := sha256.New()
	read, err := io.Copy(sum, &untilDone{ctx: ctx, r: f.bytes()})
	if err != nil {
		return openError(err, errChanged)
	}
	if read != f.size {
		return errChanged
	}
	f.object = filesend.File{Name: f.name, MimeType: kind, Size: f.size,
		Digest: filesend.Digest{Algorithm: "sha-256", Value: base64.RawURLEncoding.EncodeToString(sum.Sum(nil))}}
	return nil
}

// bytes reads the open file from its start to one byte past the size it had
// when it was opened, so a file that grew shows it.
func (f *openFile) bytes() io.Reader { return io.NewSectionReader(f.f, 0, f.size+1) }

// untilDone reads r until ctx ends.
type untilDone struct {
	ctx context.Context
	r   io.Reader
}

func (u *untilDone) Read(p []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(p)
}
