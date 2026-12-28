package agentguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/filesend"
)

// fileTools are the tools that the stand-in strazad lists: one that takes a
// file as its body, one that takes several beside other arguments, and one
// that takes none.
const fileTools = `[
{"name":"play__bundle_upload","description":"Uploads a bundle.","inputSchema":{"type":"object","properties":{
  "body":{"type":"string","description":"The bundle.","x-straza-file":{"types":["application/zip","image/*"],"maxBytes":2000,"sendAs":"application/octet-stream"}},
  "track":{"type":"string"}}}},
{"name":"ads__assets_mutate","inputSchema":{"type":"object","properties":{"body":{"type":"object","properties":{
  "note":{"type":"string"},
  "pictures":{"type":"array","items":{"type":"object","properties":{"data":{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":5000000000}}}}},
  "cover":{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":5000000000}}}}}}},
{"name":"play__edits_list","inputSchema":{"type":"object","properties":{"body":{"type":"string"}}}},
{"name":"straza__approval_request","inputSchema":{"type":"object","properties":{"action":{"type":"object"},"reason":{"type":"string"}}}}
]`

// rpcCall is one JSON-RPC message that the stand-in strazad took.
type rpcCall struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"params"`
	raw    json.RawMessage // the params as they came
	header http.Header
}

// uploadSeen is one second request as the stand-in strazad read it.
type uploadSeen struct {
	call  rpcCall
	files []string // the bytes of each file, or their SHA-256 where big is set
	fault error    // why the body was not taken, nil for a whole one
}

// fileGateway is a stand-in for strazad that takes files, built of the parts
// of spec/file-send that strazad itself reads a request with.
type fileGateway struct {
	// first answers a tools/call instead of "send the file", and second a
	// request with files, n counted from 1. They answer false to go on.
	first  func(w http.ResponseWriter, call rpcCall) bool
	second func(w http.ResponseWriter, r *http.Request, n int) bool
	// asked runs right before "send the file" is answered.
	asked func()
	// big keeps the SHA-256 of a file and not its bytes.
	big bool
	// pages are the results of tools/list in their order, the one page of
	// fileTools with strazad's word on its marks when empty.
	pages []string

	mu      sync.Mutex
	calls   []rpcCall
	uploads []uploadSeen
	tries   int
	seen    bytes.Buffer // everything that came but the bytes of files
}

const fileSession = "0199f3a2-6c8d-7e21-9f30-4b5c6d7e8f02"

func (g *fileGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	fmt.Fprintln(&g.seen, r.Method, r.URL, r.Header)
	g.mu.Unlock()
	switch {
	case r.Method == http.MethodGet:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	case r.Method != http.MethodPost:
		return
	}
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		g.takeFiles(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	call := parseCall(raw, r.Header)
	g.mu.Lock()
	g.seen.Write(raw)
	if call.Method == "tools/call" {
		g.calls = append(g.calls, call)
	}
	g.mu.Unlock()
	switch call.Method {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "conn-1")
		writeRPC(w, call.ID, map[string]any{"result": map[string]any{"protocolVersion": "2025-06-18",
			"capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "strazad", "version": "1"}}})
	case "tools/list":
		writeRPC(w, call.ID, map[string]any{"result": json.RawMessage(g.page(call.raw))})
	case "tools/call":
		if g.first != nil && g.first(w, call) {
			return
		}
		if !strings.Contains(string(call.Params.Arguments), `"digest"`) {
			fileResult(w, call.ID, "ran without a file")
			return
		}
		if g.asked != nil {
			g.asked()
		}
		sendTheFile(w, call.ID)
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// listPage is a result of tools/list with tools, with strazad's word on its
// marks when own is set.
func listPage(tools string, own bool) string {
	if own {
		return `{"_meta":{"ai.straza/files":true},"tools":` + tools + `}`
	}
	return `{"tools":` + tools + `}`
}

// lists sets what every tools/list answers from now on.
func (g *fileGateway) lists(pages ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pages = pages
}

// page is the page of the catalog that params ask for. The cursor of a page
// is its number.
func (g *fileGateway) page(params json.RawMessage) string {
	var asked struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(params, &asked)
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.pages) == 0 {
		return listPage(fileTools, true)
	}
	n, _ := strconv.Atoi(asked.Cursor)
	if n == len(g.pages)-1 {
		return g.pages[n]
	}
	return fmt.Sprintf(`{"nextCursor":"%d",%s`, n+1, g.pages[n][1:])
}

func parseCall(raw []byte, header http.Header) rpcCall {
	var msg struct {
		Params json.RawMessage `json:"params"`
	}
	call := rpcCall{header: header.Clone()}
	_ = json.Unmarshal(raw, &call)
	_ = json.Unmarshal(raw, &msg)
	call.raw = msg.Params
	return call
}

// sendTheFile is the answer of spec/file-send, section 5.
func sendTheFile(w http.ResponseWriter, id json.RawMessage) {
	writeRPC(w, id, map[string]any{"error": map[string]any{"code": filesend.CodeSend, "message": "The call may run. Send the file now.",
		"data": map[string]any{"session": fileSession, "approval": "0199f3a4-1b2c-7d3e-8f40-5a6b7c8d9e0f", "later": 1}}})
}

func fileResult(w http.ResponseWriter, id json.RawMessage, text string) {
	writeRPC(w, id, map[string]any{"result": map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}})
}

// takeFiles reads a second request as strazad does and answers it.
func (g *fileGateway) takeFiles(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.tries++
	n := g.tries
	g.mu.Unlock()
	if g.second != nil && g.second(w, r, n) {
		return
	}
	seen := g.read(r)
	g.mu.Lock()
	g.uploads = append(g.uploads, seen)
	g.mu.Unlock()
	if seen.fault != nil {
		writeRPC(w, seen.call.ID, map[string]any{"error": map[string]any{"code": -32000, "message": "not whole: " + seen.fault.Error()}})
		return
	}
	fileResult(w, seen.call.ID, "uploaded")
}

func (g *fileGateway) read(r *http.Request) (seen uploadSeen) {
	parts, err := filesend.NewParts(r.Header.Get("Content-Type"), r.Body)
	if err != nil {
		seen.fault = err
		return seen
	}
	raw, err := parts.Call(1 << 20)
	if err != nil {
		seen.fault = err
		return seen
	}
	seen.call = parseCall(raw, r.Header)
	g.mu.Lock()
	g.seen.Write(raw)
	g.mu.Unlock()
	for _, f := range filesOfCall(seen.call.Params.Arguments) {
		body, err := parts.File(f)
		if err != nil {
			seen.fault = err
			return seen
		}
		var kept bytes.Buffer
		sum := sha256.New()
		to := io.Writer(sum)
		if !g.big {
			to = io.MultiWriter(sum, &kept)
		}
		_, err = io.Copy(to, body)
		got := base64.RawURLEncoding.EncodeToString(sum.Sum(nil))
		if g.big {
			kept.WriteString(got)
		}
		seen.files = append(seen.files, kept.String())
		if err == nil && got != f.Digest.Value {
			err = errors.New("the digest differs")
		}
		if err != nil {
			seen.fault = err
			return seen
		}
	}
	seen.fault = parts.End()
	return seen
}

// filesOfCall returns the file objects in args in the order of their ids.
func filesOfCall(args json.RawMessage) []filesend.File {
	found := map[string]filesend.File{}
	var walk func(v json.RawMessage)
	walk = func(v json.RawMessage) {
		var f filesend.File
		var object map[string]json.RawMessage
		var list []json.RawMessage
		switch {
		case json.Unmarshal(v, &f) == nil && f.ID != "":
			found[f.ID] = f
		case json.Unmarshal(v, &object) == nil:
			for _, x := range object {
				walk(x)
			}
		case json.Unmarshal(v, &list) == nil:
			for _, x := range list {
				walk(x)
			}
		}
	}
	walk(args)
	var out []filesend.File
	for i := 1; len(out) < len(found); i++ {
		out = append(out, found[fmt.Sprintf("f%d", i)])
	}
	return out
}

func (g *fileGateway) took() (calls []rpcCall, uploads []uploadSeen, tries int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]rpcCall(nil), g.calls...), append([]uploadSeen(nil), g.uploads...), g.tries
}

// everything returns all that reached strazad but the bytes of files.
func (g *fileGateway) everything() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.seen.String()
}

// fileBridge is a bridge in a project folder, with a harness in front of it
// and a fake service with g as strazad behind it.
type fileBridge struct {
	sendDirs
	g       *fileGateway
	svc     *fakeService
	p       *mcpProxy
	harness *mcp.ClientSession

	mu       sync.Mutex
	progress []mcp.ProgressNotificationParams
}

// rigProcess is the harness process that the bridges of these tests name.
const rigProcess = "101@1766480000000000000"

func newFileBridge(t *testing.T, g *fileGateway) *fileBridge {
	t.Helper()
	b := &fileBridge{sendDirs: newSendDirs(t), g: g, svc: newFakeService(t)}
	b.svc.mcp = g
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc := NewServiceClient()
	b.p = newMCPProxy(nil)
	b.p.ctx = ctx
	b.p.dial = newGatewayDialer(b.p, fromProcess(bridgeHTTPClient(svc, "claude-code"), rigProcess), gatewayEndpoint(""))
	b.p.files = newFileSender(svc, "claude-code", "", rigProcess, b.project, b.named)
	root := b.p.files.folder.root
	t.Cleanup(func() { _ = root.Close() })
	cs, err := b.p.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	srv := b.p.serve(cs)
	b.p.resync(ctx)
	ct, st := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, st) }()
	b.harness, err = mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			b.mu.Lock()
			b.progress = append(b.progress, *req.Params)
			b.mu.Unlock()
		}}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.p.session().Close() })
	t.Cleanup(func() { _ = b.harness.Close() })
	t.Cleanup(b.p.stopResyncs)
	return b
}

// call makes one tool call as the agent and returns what it reads: the text
// of the result, or the message of the error.
func (b *fileBridge) call(t *testing.T, name string, args any) (string, error) {
	t.Helper()
	res, err := b.harness.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		var rpc *jsonrpc.Error
		if !errors.As(err, &rpc) {
			t.Fatalf("the call failed with %v, which is no JSON-RPC error", err)
		}
		return rpc.Message, err
	}
	var out strings.Builder
	for _, c := range res.Content {
		out.WriteString(c.(*mcp.TextContent).Text)
	}
	return out.String(), nil
}

// zipped returns the text of a file of n bytes that shows application/zip.
func zipped(n int) string { return "PK\x03\x04" + strings.Repeat("z", n-4) }

// inProject writes text to the file name of the project and returns its path.
func (b *fileBridge) inProject(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(b.project, name)
	write(t, path, text)
	return path
}

// change edits the file at path in place.
func change(t *testing.T, path string, edit func(f *os.File) error) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err == nil {
		err = errors.Join(edit(f), f.Close())
	}
	if err != nil {
		t.Error(err)
	}
}
