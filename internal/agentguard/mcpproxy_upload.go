package agentguard

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/filesend"
)

// The second request of a call with files (spec/file-send, section 6): the
// call once more, and behind it the files from the handles that were checked.
// It goes past go-sdk on a connection of its own, and no file is held in
// memory. strazad needs every byte of it before the API gets a whole file, so
// a request that broke off before the last byte of the last file left the
// bridge proves that the call did not run.

// uploadBroke is what the agent reads after such a request. uploadTooSlow is
// for a proxy that ended one before the last byte (cutShort), fileTooLarge
// for a proxy that refused the size of one, and callTooLarge for a proxy that
// refused even the first request, which describes the files and carries none.
const (
	uploadBroke   = "The connection broke during the upload, so %s did not get the whole request. Call the tool again."
	uploadTooSlow = "A proxy in front of the Straza server broke off the upload, probably because it took too long (HTTP %d), so %s did not get the whole request. " +
		"Tell the user that an administrator raises that proxy's time limit for a request."
	fileTooLarge = "A proxy in front of the Straza server refused the file because of its size (HTTP 413), so the tool did not run." + raiseLimit
	callTooLarge = "A proxy in front of the Straza server refused the call because of its size (HTTP 413), so the tool did not run." + raiseLimit
	raiseLimit   = " Tell the user that an administrator raises that proxy's limit for request bodies."
)

// firstRequest is the first request of a call as it went out: its headers and
// its params, which the second one repeats.
type firstRequest struct {
	mu     sync.Mutex
	header http.Header
	params json.RawMessage
}

// filesTransport tells the gateway on every POST that this client can send
// files, and keeps the tools/call of a call that has some.
type filesTransport struct{ base http.RoundTripper }

func (t filesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost {
		return t.base.RoundTrip(req)
	}
	r := req.Clone(req.Context())
	r.Header.Set(filesend.HeaderFiles, "1")
	if c := filesIn(req.Context()); c != nil && req.GetBody != nil {
		if body, err := req.GetBody(); err == nil {
			c.first.keep(r.Header, body)
		}
	}
	return t.base.RoundTrip(r)
}

// keep keeps the request with header and body when it is a tools/call.
func (f *firstRequest) keep(header http.Header, body io.ReadCloser) {
	var msg struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	raw, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || json.Unmarshal(raw, &msg) != nil || msg.Method != "tools/call" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.header, f.params = header.Clone(), msg.Params
}

// again returns the message of the second request, with a new id, and the
// headers of the first.
func (f *firstRequest) again() ([]byte, http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	msg := []byte(`{"jsonrpc":"2.0","id":"file-` + rand.Text() + `","method":"tools/call","params":`)
	return append(append(msg, f.params...), '}'), f.header.Clone()
}

// uploadTransport carries the bridge's second requests for harness. They name
// the harness process in the headers of the first ones. It hands on the
// answers that postedTransport would empty, and the refusal of one request as
// bridgeHTTPClient does.
func uploadTransport(svc *localapi.Client, harness string) http.RoundTripper {
	return notSentTransport{base: harnessTransport{base: svc.Uploads(), harness: harness}}
}

// asked reports whether err, the answer to the first request of c, asks for
// its files, and under which session. The answer counts only for a call that
// has files to send.
func (c *fileCall) asked(err error) (session string, ok bool) {
	said := gatewayAnswered(err)
	if c == nil || c.ticket || said == nil || said.Code != filesend.CodeSend {
		return "", false
	}
	var data struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(said.Data, &data) != nil || !headerWord(data.Session) {
		return "", false
	}
	return data.Session, true
}

// headerWord reports whether s is a session id that the header can carry: 1
// to 128 printable ASCII characters without a space.
func headerWord(s string) bool {
	for i := range len(s) {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return s != "" && len(s) <= 128
}

// send answers the call of ctx, whose first request was answered with
// answered. When that asks for the files it sends them and returns the answer
// to the second request, and otherwise it returns out and answered. A 401 is
// followed by one repeat from the first byte of each file, because the service
// has renewed what strazad refused but cannot send the files again.
func (s *fileSender) send(ctx context.Context, out *mcp.CallToolResult, answered error) (*mcp.CallToolResult, error) {
	c := filesIn(ctx)
	session, ok := c.asked(answered)
	if !ok {
		if c != nil {
			answered = refusedBySize(answered, callTooLarge)
		}
		return out, answered
	}
	out, err := s.post(ctx, c, session)
	var refused *requestRefused
	if errors.As(err, &refused) && refused.status == http.StatusUnauthorized && ctx.Err() == nil {
		forgetRefusal(ctx)
		if out, err = s.post(ctx, c, session); refused.renewed && stateExpired(err) {
			keepSentence(ctx, http.StatusUnauthorized, stillRefused)
		}
	}
	return out, err
}

// post sends the second request of c once and returns what the gateway
// answered to it: a result, a *jsonrpc.Error in the gateway's words, the
// refusal of the request, or the error of a request without an answer.
func (s *fileSender) post(ctx context.Context, c *fileCall, session string) (*mcp.CallToolResult, error) {
	msg, header := c.first.again()
	files := make([]filesend.File, len(c.files))
	for i, f := range c.files {
		files[i] = f.object
	}
	run := &upload{call: c}
	contentType, length, body := filesend.NewBody(msg, files, run.open)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, io.NopCloser(body))
	if err != nil {
		return nil, err
	}
	req.ContentLength = length
	req.Header = header
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Expect", "100-continue")
	req.Header.Set(filesend.HeaderSession, session)
	resp, err := s.upload.RoundTrip(req)
	if err != nil {
		return nil, run.failed(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	var answer struct {
		Result *mcp.CallToolResult `json:"result"`
		Error  *jsonrpc.Error      `json:"error"`
	}
	switch bad := json.Unmarshal(raw, &answer); {
	case err == nil && bad == nil && answer.Error != nil && answer.Error.Message != "":
		return nil, answer.Error
	case err == nil && bad == nil && answer.Result != nil && resp.StatusCode == http.StatusOK:
		return answer.Result, nil
	case err == nil:
		err = &requestRefused{status: resp.StatusCode}
	}
	return nil, run.failed(ctx, err)
}

// upload is one sending of the files of a call.
type upload struct {
	call    *fileCall
	sent    int64                  // the bytes of files that left the bridge
	whole   atomic.Bool            // the last byte of the last file did
	changed atomic.Pointer[string] // the file that no longer held what was checked, as the agent named it
	unread  atomic.Pointer[string] // the file whose reading failed, as the agent named it
}

// open returns the bytes of file i from its start.
func (u *upload) open(i int) (io.Reader, error) {
	f := u.call.files[i]
	r := &checkedReader{up: u, file: f, r: f.bytes(), sum: sha256.New(), left: f.size, last: i == len(u.call.files)-1}
	if f.size == 0 {
		return r, r.end()
	}
	return r, nil
}

// failed returns the error of a sending that ended with err and without an
// answer in the gateway's words. Until the last byte left the bridge the call
// did not run, so the agent may make it again. After it the outcome is
// unknown, as after any call whose answer was lost.
func (u *upload) failed(ctx context.Context, err error) error {
	notSent, marked := ctx.Value(notSentKey{}).(*atomic.Bool)
	var refused *requestRefused
	err = refusedBySize(err, fileTooLarge)
	switch {
	case u.changed.Load() != nil:
		return fileRefused(fileChanged, *u.changed.Load(), u.call.tool)
	case u.unread.Load() != nil:
		return fileRefused(fileStopped, *u.unread.Load(), u.call.tool)
	case errors.As(err, new(fileRefusal)), gatewayAnswered(err) != nil:
		return err
	case errors.As(err, new(*localapi.RefusalError)), errors.Is(err, localapi.ErrUnreachable), u.whole.Load(), marked && notSent.Load():
		return err
	case errors.As(err, &refused) && refused.cutShort():
		return fileRefused(uploadTooSlow, refused.status, u.call.tool)
	case errors.As(err, &refused) && refused.status < http.StatusInternalServerError:
		// The status says more than a broken connection.
		if marked {
			notSent.Store(true)
		}
		return err
	}
	return fileRefused(uploadBroke, u.call.tool)
}

// cutShort reports whether e is the answer of a proxy between the service and
// strazad whose time for one request was over: NGINX and HAProxy answer 408
// then, and Traefik 499. strazad says why it refuses, and a proxy does not.
func (e *requestRefused) cutShort() bool {
	return e.sentence == "" && e.said == nil && (e.status == http.StatusRequestTimeout || e.status == 499)
}

// refusedBySize returns err, the refusal of a request of a call with files, in
// strazad's words when it has some, and as proxied when it is the 413 of a
// proxy between the service and strazad. Such a proxy did not pass the whole
// request on, so the call did not run.
func refusedBySize(err error, proxied string) error {
	var refused *requestRefused
	switch {
	case !errors.As(err, &refused):
	case refused.said != nil:
		return refused.said
	case refused.status == http.StatusRequestEntityTooLarge && refused.sentence == "":
		return fileRefusal(proxied)
	}
	return err
}

// checkedReader reads one file again and holds it against what was checked.
// It gives the last bytes away only when all of them together have the
// SHA-256 that strazad was told, so a file that changed never leaves the
// bridge whole.
type checkedReader struct {
	up   *upload
	file sentFile
	r    io.Reader
	sum  hash.Hash
	left int64
	last bool
}

func (c *checkedReader) Read(p []byte) (int, error) {
	if c.left == 0 {
		if n, err := c.r.Read(p); n > 0 || !errors.Is(err, io.EOF) {
			return 0, c.fault(n, err)
		}
		return 0, io.EOF
	}
	n, err := c.r.Read(p[:min(int64(len(p)), c.left)])
	c.sum.Write(p[:n])
	if c.left -= int64(n); c.left == 0 {
		if err := c.end(); err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, c.fault(n, err)
	}
	c.up.sent += int64(n)
	c.up.call.progress.report(c.up.sent)
	return n, nil
}

// end checks the SHA-256 once every byte was read.
func (c *checkedReader) end() error {
	if base64.RawURLEncoding.EncodeToString(c.sum.Sum(nil)) != c.file.object.Digest.Value {
		return c.fault(0, nil)
	}
	if c.last {
		c.up.whole.Store(true)
	}
	return nil
}

// fault ends the sending. A read that failed for another reason than the end
// of the file, such as a network drive that went away, says nothing about a
// change.
func (c *checkedReader) fault(n int, err error) error {
	if n == 0 && err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		c.up.unread.Store(&c.file.given)
		return err
	}
	c.up.changed.Store(&c.file.given)
	return errChanged
}

// progressEvery is the least time between two notices of progress.
const progressEvery = 500 * time.Millisecond

// progress tells the harness how much of a call's files left the bridge,
// when the harness asked for it. A notice never says less than the one
// before, and none follows the answer.
type progress struct {
	mu     sync.Mutex
	notify func(sent, total int64) // nil when nobody asked, and after stop
	total  int64
	told   int64
	at     time.Time
}

// to makes p report the files of the call of ctx to the harness of req.
func (p *progress) to(ctx context.Context, req *mcp.CallToolRequest, files []sentFile) {
	token := req.Params.GetProgressToken()
	if token == nil || req.Session == nil {
		return
	}
	for _, f := range files {
		p.total += f.size
	}
	p.notify = func(sent, total int64) {
		_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: float64(sent), Total: float64(total)})
	}
}

// report says that sent bytes left the bridge.
func (p *progress) report(sent int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.notify == nil || sent <= p.told || sent < p.total && time.Since(p.at) < progressEvery {
		return
	}
	p.told, p.at = sent, time.Now()
	p.notify(sent, p.total)
}

// stop ends the notices and waits for one under way.
func (p *progress) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.notify = nil
}
