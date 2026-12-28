package manager

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// traceKey is the context key under which a tool call and a ping carry the
// callTrace that markTrace writes.
type traceKey struct{}

// callTrace records what became of the POST that carries one request:
// sent once net/http wrote it whole, and status, the HTTP status of the
// answer, 0 while none came. tooLarge is set once an answer under the
// trace passed maxAnswerBytes, noMemory once the call's charge refused an
// answer under it, and cancel, when set, then ends the call's context.
type callTrace struct {
	sent     atomic.Bool
	status   atomic.Int32
	tooLarge atomic.Bool
	noMemory atomic.Bool
	cancel   context.CancelCauseFunc
}

// answerTooLarge marks the trace and cancels the call's context. The SDK
// does not resume an event stream whose call's context ended, and Call
// answers AnswerTooLargeError for the mark.
func (t *callTrace) answerTooLarge() {
	t.tooLarge.Store(true)
	if t.cancel != nil {
		t.cancel(&AnswerTooLargeError{})
	}
}

// answerNoMemory marks the trace and cancels the call's context as
// answerTooLarge does, and Call answers ErrAnswerNoMemory for the mark.
func (t *callTrace) answerNoMemory() {
	t.noMemory.Store(true)
	if t.cancel != nil {
		t.cancel(ErrAnswerNoMemory)
	}
}

// refusedWith answers the status the upstream answered the call's POST with
// in place of running it, a 4xx status other than 408, and 0 for any other
// answer or none. A 404 to the call's session is among them, which the MCP
// streamable HTTP transport gives for a session the server does not know.
func (t *callTrace) refusedWith() int {
	if s := int(t.status.Load()); s >= 400 && s < 500 && s != http.StatusRequestTimeout {
		return s
	}
	return 0
}

// gone reports whether err, the end of the traced request, says that the
// upstream no longer has the session: the POST was answered with 404, or the
// SDK says that the server lost the session, or that the connection was
// closed before the POST was answered. The SDK also gives the last error to a
// request that was answered and whose answer ended the connection, such as a
// 401 or an answer that broke off, and that one is not gone.
func (t *callTrace) gone(err error) bool {
	switch t.status.Load() {
	case http.StatusNotFound:
		return true
	case 0:
		return errors.Is(err, mcp.ErrSessionMissing) || errors.Is(err, mcp.ErrConnectionClosed)
	}
	return errors.Is(err, mcp.ErrSessionMissing)
}

// ran reports whether the upstream may have run the call: its POST was
// written whole, and the upstream did not answer it with a status it gives
// in place of running a call.
func (t *callTrace) ran() bool { return t.sent.Load() && t.refusedWith() == 0 }

// markTrace writes the callTrace a POST's context carries under traceKey.
// While the call's context lasts, the POST that carries the call is the
// only POST under it, so the trace speaks of that very call. A POST counts
// as sent once net/http wrote it whole or the server answered it, so a
// failed dial or TLS handshake, a dial Straza's address check refused and a
// connection the server closed as idle before it read the POST leave it
// unsent.
type markTrace struct{ base http.RoundTripper }

func (m markTrace) RoundTrip(req *http.Request) (*http.Response, error) {
	tr, _ := req.Context().Value(traceKey{}).(*callTrace)
	if tr == nil || req.Method != http.MethodPost {
		return m.base.RoundTrip(req)
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				tr.sent.Store(true)
			}
		},
	}))
	guardReplay(req)
	resp, err := m.base.RoundTrip(req)
	switch {
	case err == nil:
		// An answer shows that the server got the POST. net/http can hand
		// it over before it reports the write, since it sends the headers
		// of a call ahead of its body.
		tr.sent.Store(true)
		if c := resp.StatusCode; c >= 100 && c <= 999 {
			tr.status.Store(int32(c))
		}
	case strings.Contains(err.Error(), serverClosedIdle):
		// The server had closed the idle connection while the POST was
		// written to it, so the server never read it.
		tr.sent.Store(false)
	}
	return resp, err
}

// serverClosedIdle is the text of net/http's unexported error for a request
// written to a keep-alive connection the server had already closed as idle.
const serverClosedIdle = "http: server closed idle connection"

// errBodySent is what the GetBody of a call's POST answers once net/http
// read a byte of its body.
var errBodySent = errors.New("the request body was already sent")

// guardReplay lets net/http send req again only while no byte of its body
// was read. net/http's HTTP/2 transport sends a request again after the
// server resets its stream, also once the server read it whole, and it
// takes the body for that from GetBody. The body and every body GetBody
// gives mark one flag when a byte is read, and GetBody answers errBodySent
// from then on. A request with no body, or whose body net/http cannot give
// again, is left as it is.
func guardReplay(req *http.Request) {
	again := req.GetBody
	if req.Body == nil || req.Body == http.NoBody || again == nil {
		return
	}
	read := new(atomic.Bool)
	req.Body = readMark{req.Body, read}
	req.GetBody = func() (io.ReadCloser, error) {
		if read.Load() {
			return nil, errBodySent
		}
		b, err := again()
		if err != nil {
			return nil, err
		}
		return readMark{b, read}, nil
	}
}

// readMark is a request body that sets read once a byte of it is read.
type readMark struct {
	io.ReadCloser
	read *atomic.Bool
}

func (b readMark) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.read.Store(true)
	}
	return n, err
}
