package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// filesDoc is the App document of the REST server files at base. Its tools
// send a file in each encoding, and the raw one stands under a name for each
// rule of filePolicy. The tail goes under straza, such as limits.
func filesDoc(base, tail string) string {
	// A fast machine makes more calls in a second than a server takes by
	// default, so only a test that sets a limit meets one.
	if !strings.Contains(tail, "limits:") {
		tail += "  limits: {rps: 10000}\n"
	}
	doc := `apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: files}
server: {name: straza.test/files, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: ` + fmt.Sprintf("%q", base) + `
      tools:
`
	for _, name := range []string{"raw_up", "hold_up", "ticket_up", "deny_up"} {
		doc += `        - name: ` + name + `
          access: write
          description: Sends a file.
          request: {method: POST, path: /` + name + `, encoding: raw}
          body:
            type: string
            x-straza-file: {types: [application/zip, text/plain], maxBytes: 400000000}
`
	}
	return doc + `        - name: json_up
          access: write
          description: Sends pictures in a list.
          request: {method: POST, path: /json_up}
          body:
            type: object
            properties:
              note: {type: string}
              pics:
                type: array
                items:
                  type: object
                  properties:
                    data:
                      type: string
                      x-straza-file: {types: [image/*], maxBytes: 1000000, as: dataUrl}
                  required: [data]
        - name: form_up
          access: write
          description: Sends a form with a file or without one.
          request: {method: POST, path: /form_up, encoding: multipart}
          body:
            type: object
            properties:
              comment: {type: string}
              file:
                type: string
                x-straza-file: {types: ['*/*'], maxBytes: 1000}
            required: [comment]
` + tail
}

// filePolicy allows every tool of the server files for the role dev, holds
// hold_up for a person, asks a ticket for ticket_up and denies deny_up.
const filePolicy = `
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: files-rules}
spec:
  match: {roles: [dev]}
  rules:
    - id: files-allow
      tools: [mcp.call]
      apps: [files]
      toolNames: {allow: [raw_up, json_up, form_up]}
      effect: allow
    - id: files-hold
      tools: [mcp.call]
      apps: [files]
      toolNames: {allow: [hold_up]}
      effect: allow
      mode: approve
      approve: {roles: [file-approvers], timeoutSeconds: 60, retryTTLSeconds: 60}
    - id: files-ticket
      tools: [mcp.call]
      apps: [files]
      toolNames: {allow: [ticket_up]}
      effect: allow
      mode: approve
      approve: {class: ticket, roles: [file-approvers]}
    - id: files-deny
      tools: [mcp.call]
      apps: [files]
      toolNames: {deny: [deny_up]}
      effect: deny
      reason: "No file leaves this week"
    - id: straza-allow
      tools: [mcp.call]
      apps: [straza]
      toolNames: {allow: ["approval_*"]}
      effect: allow
`

// arrival is one request as the stand-in API saw it.
type arrival struct {
	path   string
	body   []byte // the first MiB of it
	bytes  int64
	sum    [32]byte
	whole  bool
	header http.Header
}

// fileVendor is an API on loopback that takes files. answer decides what it
// does with a request: it reads the body with read, which records it, and
// answers. The default reads everything and answers "stored".
type fileVendor struct {
	*httptest.Server
	mu      sync.Mutex
	answer  func(w http.ResponseWriter, r *http.Request, read func() arrival)
	got     []arrival
	running int // the requests it works on
}

func newFileVendor(t *testing.T) *fileVendor {
	t.Helper()
	v := &fileVendor{}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		answer := v.answer
		v.running++
		v.mu.Unlock()
		defer func() {
			v.mu.Lock()
			v.running--
			v.mu.Unlock()
		}()
		read := func() arrival {
			h, head := sha256.New(), &bytes.Buffer{}
			n, err := io.Copy(io.MultiWriter(h, &headWriter{w: head, left: 1 << 20}), r.Body)
			got := arrival{path: r.URL.Path, body: head.Bytes(), bytes: n, whole: err == nil, header: r.Header}
			copy(got.sum[:], h.Sum(nil))
			v.mu.Lock()
			v.got = append(v.got, got)
			v.mu.Unlock()
			return got
		}
		if answer != nil {
			answer(w, r, read)
			return
		}
		read()
		_, _ = io.WriteString(w, "stored")
	}))
	t.Cleanup(v.Close)
	return v
}

// headWriter keeps the first bytes that are written to it.
type headWriter struct {
	w    io.Writer
	left int
}

func (h *headWriter) Write(p []byte) (int, error) {
	n := min(len(p), h.left)
	h.left -= n
	_, err := h.w.Write(p[:n])
	return len(p), err
}

// does sets what the API does from now on, nil for the default.
func (v *fileVendor) does(answer func(w http.ResponseWriter, r *http.Request, read func() arrival)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.answer = answer
}

// take answers the requests that arrived since the last take, once the API
// works on none any more.
func (v *fileVendor) take(t *testing.T) (got []arrival) {
	t.Helper()
	waitFor(t, "the API to be done", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.running == 0 {
			got, v.got = v.got, nil
			return true
		}
		return false
	})
	return got
}

// wholes answers how many of the requests since the last take had a whole
// body.
func (v *fileVendor) wholes(t *testing.T) int {
	t.Helper()
	n := 0
	for _, a := range v.take(t) {
		if a.whole {
			n++
		}
	}
	return n
}

// fileRig is one strazad with the server files over a stand-in API, a person
// with the role dev, and a person who approves.
type fileRig struct {
	app      *App
	base     string
	api      *fileVendor
	log      *syncBuffer
	row      store.App
	user     store.User
	approver store.User
	tok      string
	session  string
	set      store.PolicySet
}

// newFileRig boots a fileRig. tail goes into the App document under straza,
// and pre runs on the App before it serves.
func newFileRig(t *testing.T, tail string, pre func(*App), mutate ...func(*config.Config)) *fileRig {
	t.Helper()
	r := &fileRig{api: newFileVendor(t), log: &syncBuffer{}}
	r.app, r.base = testAppPreRun(t, []func(*App){func(a *App) {
		a.log = slog.New(slog.NewJSONHandler(r.log, nil))
		a.uploads.log = a.log
		if pre != nil {
			pre(a)
		}
	}}, append([]func(*config.Config){func(cfg *config.Config) { cfg.Approval.Preview.Enabled = true }}, mutate...)...)
	r.seed(t, tail)
	return r
}

// seed stores the server files, the two people and the policy, and checks
// the first person in.
func (r *fileRig) seed(t *testing.T, tail string) {
	t.Helper()
	ctx := context.Background()
	r.user = seedGatewayUser(t, r.app, "kim", "dev")
	r.approver = seedApprover(t, r.app, "ann", "file-approvers")
	mf, err := managerParse(t, filesDoc(r.api.URL, tail))
	if err != nil {
		t.Fatal(err)
	}
	if r.row, err = r.app.manager.Install(ctx, mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	catReach(t, r.app, "dev", r.row, `["*"]`)
	r.set = catActivate(t, r.app, "files-rules", filePolicy)
	catWaitRunning(t, r.app, "files")
	r.tok, r.session = gatewaySession(t, r.base, "kim")
}

// sending is one file of a test: its content, its name and its type.
type sending struct{ name, mime, content string }

// object is the file object of the content under the id fi.
func (s sending) object(i int) filesend.File {
	sum := sha256.Sum256([]byte(s.content))
	return filesend.File{ID: fmt.Sprintf("f%d", i), Name: s.name, MimeType: s.mime, Size: int64(len(s.content)),
		Digest: filesend.Digest{Algorithm: "sha-256", Value: base64.RawURLEncoding.EncodeToString(sum[:])}}
}

// zipFile is a file of n bytes that shows application/zip, without a byte
// pattern that repeats.
func zipFile(n int) sending {
	b := make([]byte, 0, n+64)
	b = append(b, "PK\x03\x04"...)
	for i := 0; len(b) < n; i++ {
		b = fmt.Appendf(b, "%d.", i)
	}
	return sending{"app.zip", "application/zip", string(b[:n])}
}

// message is the tools/call of tool with args, in which %f1, %f2 and so on
// stand for the objects.
func message(tool, args string, objects ...filesend.File) string {
	for i := len(objects); i > 0; i-- {
		raw, _ := json.Marshal(objects[i-1])
		args = strings.ReplaceAll(args, fmt.Sprintf("%%f%d", i), string(raw))
	}
	return `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
}

// fileAnswer is what the client read: the HTTP status and the headers, the
// text of a result with whether it is an error, or the code, the message and
// the data of a JSON-RPC error.
type fileAnswer struct {
	status  int
	header  http.Header
	text    string
	isError bool
	code    int
	message string
	data    map[string]any
	raw     string
}

func readFileAnswer(t *testing.T, resp *http.Response) fileAnswer {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Errorf("the answer cannot be read: %v", err)
	}
	var msg struct {
		Result struct {
			IsError bool                    `json:"isError"`
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(raw, &msg)
	ans := fileAnswer{status: resp.StatusCode, header: resp.Header, isError: msg.Result.IsError, raw: string(raw)}
	for _, c := range msg.Result.Content {
		ans.text += c.Text
	}
	var rpc struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if json.Unmarshal(msg.Error, &rpc) == nil {
		ans.code, ans.message, ans.data = rpc.Code, rpc.Message, rpc.Data
	}
	return ans
}

// describe sends a first request to /mcp as a client that can send files,
// unless header names another value for Straza-Files.
func (r *fileRig) describe(t *testing.T, msg string, header ...string) fileAnswer {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, r.base+"/mcp", strings.NewReader(msg))
	req.Header.Set("Authorization", "Bearer "+r.tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(filesend.HeaderFiles, "1")
	for i := 0; i+1 < len(header); i += 2 {
		if req.Header.Set(header[i], header[i+1]); header[i+1] == "" {
			req.Header.Del(header[i])
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return readFileAnswer(t, resp)
}

// carriedCall is a second request before it is sent. A test changes what goes
// out.
type carriedCall struct {
	url    string
	client *http.Client
	header http.Header
	ctype  string
	length int64
	body   io.Reader
}

// carry builds the second request of msg with the files behind it, whose
// objects describe them as they were hashed. open answers the bytes that go
// out, the contents when nil.
func (r *fileRig) carry(msg string, objects []filesend.File, open func(i int) (io.Reader, error)) *carriedCall {
	s := &carriedCall{url: r.base + "/mcp", client: fileClientHTTP, header: http.Header{}}
	s.ctype, s.length, s.body = filesend.NewBody([]byte(msg), objects, open)
	s.header.Set("Authorization", "Bearer "+r.tok)
	s.header.Set(filesend.HeaderFiles, "1")
	s.header.Set("Expect", "100-continue")
	return s
}

// contents answers the bytes of the files as they were hashed.
func contents(files ...sending) func(int) (io.Reader, error) {
	return func(i int) (io.Reader, error) { return strings.NewReader(files[i].content), nil }
}

// fileClientHTTP sends each request on a connection of its own, as the spec
// says.
var fileClientHTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, ExpectContinueTimeout: 10 * time.Second}}

// do sends the request and answers what came back, or the client's error.
func (s *carriedCall) do(ctx context.Context, t *testing.T) (fileAnswer, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, io.NopCloser(s.body))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength, req.Header = s.length, s.header
	req.Header.Set("Content-Type", s.ctype)
	resp, err := s.client.Do(req)
	if err != nil {
		return fileAnswer{}, err
	}
	return readFileAnswer(t, resp), nil
}

// upload sends the file behind the call of tool, whose whole body it is, and
// answers what came back.
func (r *fileRig) upload(t *testing.T, tool string, f sending) fileAnswer {
	t.Helper()
	obj := f.object(1)
	ans, err := r.carry(message(tool, `{"body":%f1}`, obj), []filesend.File{obj}, contents(f)).do(t.Context(), t)
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

// gatedReader gives the bytes of a file and stops once, before the last n of
// them, until go is closed. reached is closed when it stands there.
type gatedReader struct {
	r       io.Reader
	reached chan struct{}
	resume  chan struct{}
}

// gated answers a reader of content that waits before its last n bytes.
func gated(content string, n int) (*gatedReader, func(int) (io.Reader, error)) {
	g := &gatedReader{reached: make(chan struct{}), resume: make(chan struct{})}
	at := len(content) - n
	g.r = io.MultiReader(strings.NewReader(content[:at]), g, strings.NewReader(content[at:]))
	return g, func(int) (io.Reader, error) { return g.r, nil }
}

// Read waits, and gives nothing.
func (g *gatedReader) Read([]byte) (int, error) {
	close(g.reached)
	<-g.resume
	return 0, io.EOF
}

// approvals answers the approvals of the person, oldest first.
func (r *fileRig) approvals(t *testing.T) []store.Approval {
	t.Helper()
	rows, err := r.app.store.Approvals().PageByState(context.Background(), "", r.user.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

// approve has ann approve the approval id.
func (r *fileRig) approve(t *testing.T, id string) {
	t.Helper()
	if _, err := r.app.approval.Decide(context.Background(), id, "approved", r.approver.ID, "console", "", ""); err != nil {
		t.Fatal(err)
	}
}

// approved describes the call msg of a held tool, has ann approve it while
// it waits, and answers the approval that the answer "send the file" names.
func (r *fileRig) approved(t *testing.T, msg string) string {
	t.Helper()
	known := len(r.approvals(t))
	got := make(chan fileAnswer, 1)
	go func() { got <- r.describe(t, msg) }()
	waitFor(t, "the request for an approval", func() bool {
		select {
		case ans := <-got:
			t.Fatalf("the call was not held but answered %s", ans.raw)
		default:
		}
		return len(r.approvals(t)) == known+1
	})
	rows := r.approvals(t)
	id := rows[len(rows)-1].ID
	r.approve(t, id)
	if ans := <-got; ans.code != filesend.CodeSend || ans.data["approval"] != id {
		t.Fatalf("the approved call answered %s, want the files asked for with the approval %s", ans.raw, id)
	}
	return id
}

// used reports whether the approval id is used.
func (r *fileRig) used(t *testing.T, id string) bool {
	t.Helper()
	rec, err := r.app.store.Approvals().GetByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rec.ConsumedAt != nil
}

// records answers the straza.audit.mcp records of the session that sel
// takes, in the order they were queued, once the queue holds a record that
// was made after them.
func (r *fileRig) records(t *testing.T, sel func(map[string]any) bool) []map[string]any {
	t.Helper()
	mark := fmt.Sprintf("fence-%d", time.Now().UnixNano())
	if !r.app.auditMCP(context.Background(), mcpAuditRecord{claims: authn.Claims{Subject: r.user.ID, Session: r.session},
		ev: policy.Event{Tool: policy.ToolMCPCall, ToolName: mark}, decision: policy.Decision{Effect: policy.EffectDeny}}) {
		t.Fatal("the audit queue takes no record")
	}
	var out []map[string]any
	waitFor(t, "the records of the calls", func() bool {
		out = nil
		rows, err := r.app.store.Outbox().ListAfter(context.Background(), "", []string{"straza.audit.mcp"}, 100000)
		if err != nil {
			t.Fatal(err)
		}
		done := false
		for _, row := range rows {
			var ce struct {
				ID   string         `json:"id"`
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal([]byte(row.CE), &ce); err != nil {
				t.Fatal(err)
			}
			if ce.Data["toolName"] == mark {
				done = true
			} else if sel(ce.Data) {
				ce.Data["id"] = ce.ID
				out = append(out, ce.Data)
			}
		}
		return done
	})
	return out
}

// moving waits until n uploads were decided and move their bytes. A client's
// file can stand in the buffers of the connection long before that.
func (r *fileRig) moving(t *testing.T, n int) {
	t.Helper()
	waitFor(t, "the uploads to move", func() bool {
		r.app.uploads.mu.Lock()
		defer r.app.uploads.mu.Unlock()
		return len(r.app.uploads.running) == n
	})
}

// idle fails unless strazad holds nothing of an upload any more: no slot and
// no memory.
func (r *fileRig) idle(t *testing.T) {
	t.Helper()
	waitFor(t, "the slot and the memory of an upload to be free", func() bool {
		s := r.app.uploads
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.n == 0 && len(s.users) == 0 && len(s.running) == 0 && r.app.mem.inFlight.Load() == 0
	})
}
