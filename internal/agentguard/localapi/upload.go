package localapi

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"sync"
	"time"
)

// continueWait is how long a request that carries files waits for a 100
// Continue before it sends its body all the same (spec/file-send, section
// 6.1).
const continueWait = 10 * time.Second

// errAnswered ends a body whose request was answered before the body was
// sent. The answer is what the caller reads.
var errAnswered = errors.New("the request was answered before its body was sent")

// UploadTransport makes t, which nobody uses yet, the transport of requests
// that carry files. It speaks HTTP/1.1, sends each request once and on a
// connection of its own, waits for the 100 Continue, and takes no more of the
// body once the final answer has come.
func UploadTransport(t *http.Transport) http.RoundTripper {
	t.ExpectContinueTimeout = continueWait
	// A connection that never goes idle serves no second request. The request
	// does not say Connection: close, because a reverse proxy written in Go
	// that reads it cuts off an answer that comes before the end of the body.
	t.MaxIdleConnsPerHost = -1
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	// A clone of a transport that spoke HTTP/2 would still offer it here.
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if t.TLSClientConfig != nil {
		tlsConfig = t.TLSClientConfig.Clone()
	}
	tlsConfig.NextProtos = []string{"http/1.1"}
	t.TLSClientConfig = tlsConfig
	dial := t.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &answerFirst{Conn: conn, closed: make(chan struct{})}, nil
	}
	return stopAtAnswer{t}
}

// answerFirst is a connection on which the answer of a server that closed it
// is still read. Such a server answers a request it refuses and closes the
// connection under the rest of the body. net/http then gives up the request
// for the failed write, although the answer lies in the socket, so a failed
// write waits until the reading side has read it and closed the connection.
type answerFirst struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

// answerWait bounds that wait, for a connection whose reading side never ends,
// and the wait for the end of the header of an answer that has begun.
const answerWait = 5 * time.Second

func (c *answerFirst) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil {
		select {
		case <-c.closed:
		case <-time.After(answerWait):
		}
	}
	return n, err
}

func (c *answerFirst) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// stopAtAnswer stops the body of a request at the final answer, also at one
// that comes in place of the 100 Continue, after which net/http would send the
// body all the same. A body that ended with an error at that point would close
// the connection and cut the answer off, so it waits until the caller has
// closed the answer's body.
type stopAtAnswer struct{ base http.RoundTripper }

func (t stopAtAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body == nil {
		return t.base.RoundTrip(req)
	}
	b := &stoppable{body: req.Body, over: make(chan struct{}), done: req.Context().Done()}
	out := req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotFirstResponseByte: b.pause,
		Got1xxResponse:       func(int, textproto.MIMEHeader) error { b.resume(); return nil },
	}))
	out.Body, out.GetBody = b, nil
	resp, err := t.base.RoundTrip(out)
	if err != nil {
		_ = b.Close()
		return nil, err
	}
	b.answered()
	resp.Body = closesBoth{ReadCloser: resp.Body, request: b}
	return resp, nil
}

// closesBoth is the body of an answer, whose Close also ends the body of its
// request.
type closesBoth struct {
	io.ReadCloser
	request *stoppable
}

func (c closesBoth) Close() error {
	_ = c.request.Close()
	return c.ReadCloser.Close()
}

// stoppable is the body of a request that stops at the answer. Close returns
// at once, also while a Read waits for the sender, and that Read then closes
// the body behind it.
type stoppable struct {
	body io.ReadCloser
	over chan struct{}   // closed by Close
	done <-chan struct{} // of the request's context

	mu      sync.Mutex
	answer  chan struct{} // of an answer that has begun, closed when it is an interim one
	whole   bool          // the header of the final answer has come
	reading bool
	closed  bool
}

// pause stops the body, because an answer has begun.
func (b *stoppable) pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.answer == nil {
		b.answer = make(chan struct{})
	}
}

// answered stops the body for good, because the final answer is here and its
// reader closes it.
func (b *stoppable) answered() {
	b.pause()
	b.mu.Lock()
	b.whole = true
	b.mu.Unlock()
}

// resume lets the body go on, because the answer was an interim one such as
// 100 Continue.
func (b *stoppable) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.answer != nil {
		close(b.answer)
		b.answer = nil
	}
}

// goesOn reports whether the sender gets more of the body. While an answer
// has begun it waits to see which one: it is true after an interim answer, and
// false once Close follows the final one.
func (b *stoppable) goesOn() bool {
	for {
		b.mu.Lock()
		answer, closed := b.answer, b.closed
		b.mu.Unlock()
		if closed || answer == nil {
			return !closed
		}
		if !b.settled(answer) {
			return false
		}
	}
}

// settled waits until answer has turned out an interim one or Close has come.
// It gives up when the request is over, and when the header of the answer has
// not ended after answerWait. net/http returns from a request only after its
// body, so without that end a hop that dies inside the header of its answer
// would hold the request for good.
func (b *stoppable) settled(answer <-chan struct{}) bool {
	timer := time.NewTimer(answerWait)
	defer timer.Stop()
	late := timer.C
	for {
		select {
		case <-answer:
			return true
		case <-b.over:
			return true
		case <-b.done:
			return false
		case <-late:
			b.mu.Lock()
			whole := b.whole
			b.mu.Unlock()
			if !whole {
				return false
			}
			// The caller has the answer and may read it for longer.
			late = nil
		}
	}
}

func (b *stoppable) Read(p []byte) (int, error) {
	if !b.goesOn() {
		return 0, errAnswered
	}
	b.mu.Lock()
	b.reading = !b.closed
	b.mu.Unlock()
	if !b.reading {
		return 0, errAnswered
	}
	n, err := b.body.Read(p)
	b.mu.Lock()
	b.reading = false
	closed := b.closed
	b.mu.Unlock()
	if closed {
		_ = b.body.Close()
		return 0, errAnswered
	}
	return n, err
}

func (b *stoppable) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	close(b.over)
	if b.reading {
		return nil
	}
	return b.body.Close()
}
