package manager

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/filesend"
)

// FileSend is what the gateway brings to a call that sends files to a REST
// API server. The files are read while they are sent, and no more than
// restHoldBytes and the buffers of one read are ever held.
type FileSend struct {
	// Files are the files whose objects the arguments hold, in their order.
	Files []filesend.File
	// Open answers the bytes of Files[i]. It is called once for each file, in
	// order, after the file before it was read to its end. The reader ends
	// with io.EOF only for a file that is whole and is the one its object
	// describes, and with any other error the API never gets the end of it.
	Open func(i int) (io.Reader, error)
	// Ended runs once for each file, in order, when Files[i] was read to its
	// end and while that end is still held, or before the API is dialed when
	// all up to there fits the hold. With an error the end of the file stays
	// here.
	Ended func(i int) error
	// Sent runs once, when the API has the whole request or answered before it.
	Sent func()
	// Stop ends a read of a file that waits for bytes, when the call ended
	// before Ended passed the last file.
	Stop func()
}

// restHoldBytes is how much of a request with files is held back until Ended
// passed the file that is being read: the newest bytes, up to the end of that
// file, and for a file sent as text the text of so many bytes. So no API ever
// has the end of a file that did not pass.
const restHoldBytes = 64 << 10

// errBodyStopped ends the reads of a body whose call is over.
var errBodyStopped = errors.New("manager: the call ended before its files were sent")

// fileBody is the body of a request with files. It reads the client's bytes
// as the API takes them, in stages that each go up to the end of a file, and
// gives the last ones of a stage out only once Ended passed that file. The
// text behind the last file is a stage of its own, which Straza wrote before
// the first byte went out and which nothing holds.
type fileBody struct {
	stages []restRequest // stage i ends with the file i, and the last one is the text
	total  int64
	hold   int // how many bytes stay back until Ended passed
	files  *FileSend

	reading sync.Mutex // one Read at a time, which holds what follows
	at      int        // the stage that is being read
	src     io.Reader  // of that stage
	n       int64      // the bytes read of it
	ended   bool       // it was read to its end
	buf     []byte
	r, w    int   // buf[r:w] was read and is not sent
	free    int   // buf[r:r+free] is of a stage that passed
	err     error // what broke the body

	gate     sync.Mutex  // held while Ended runs, and guards answered
	answered bool        // the API answered before the last file passed, and Ended then runs no more
	passed   atomic.Bool // Ended passed the last file
	faulty   atomic.Bool // a file or its check broke the body

	stopped  chan struct{}
	stopOnce sync.Once
}

func newFileBody(req *restRequest, files *FileSend) *fileBody {
	b := &fileBody{total: req.length(), hold: restHoldBytes, files: files, stopped: make(chan struct{})}
	from := 0
	for i, p := range req.Pieces {
		if p.file < 0 {
			continue
		}
		b.stages = append(b.stages, restRequest{Pieces: req.Pieces[from : i+1]})
		from = i + 1
		if p.enc != nil {
			b.hold = max(b.hold, int(encodedLen(p.enc, restHoldBytes)))
		}
	}
	b.stages = append(b.stages, restRequest{Pieces: req.Pieces[from:]})
	b.src, b.buf = b.stages[0].reader(files.Open), make([]byte, 2*b.hold)
	return b
}

// Read gives out what may go to the API now.
func (b *fileBody) Read(p []byte) (int, error) {
	b.reading.Lock()
	defer b.reading.Unlock()
	n, err := b.ready()
	if err != nil {
		return 0, err
	}
	n = copy(p, b.buf[b.r:b.r+n])
	b.r, b.free = b.r+n, max(b.free-n, 0)
	return n, nil
}

// Close does nothing, because stop ends a body.
func (b *fileBody) Close() error { return nil }

// prime reads until a first byte may go out, so that a request whose first
// file fits the hold, or whose first bytes are refused, dials no API before
// that file passed.
func (b *fileBody) prime() error {
	b.reading.Lock()
	defer b.reading.Unlock()
	if _, err := b.ready(); err != io.EOF {
		return err
	}
	return nil
}

// ready reads until bytes may go out and answers how many, at least one, or
// io.EOF once all of them went. The caller holds reading.
func (b *fileBody) ready() (int, error) {
	for {
		select {
		case <-b.stopped:
			return 0, errBodyStopped
		default:
		}
		held, text := b.w-b.r, b.at == len(b.stages)-1
		switch {
		case b.free > 0:
			return b.free, nil
		case b.err != nil:
			return 0, b.broken()
		case text && held > 0:
			return held, nil
		case text && b.ended:
			return 0, io.EOF
		case !text && held > b.hold:
			return held - b.hold, nil
		case b.ended:
			if b.err = b.check(); b.err == nil {
				b.at, b.free, b.n, b.ended = b.at+1, held, 0, false
				b.src = b.stages[b.at].reader(b.files.Open)
			}
			continue
		}
		if b.w == len(b.buf) {
			b.r, b.w = 0, copy(b.buf, b.buf[b.r:b.w])
		}
		n, err := b.src.Read(b.buf[b.w:])
		b.w, b.n = b.w+n, b.n+int64(n)
		if err == io.EOF {
			b.ended = true
		} else if err != nil {
			b.err = err
		}
	}
}

// broken answers the fault of a body, and waits first until the call ended
// when the API answered already: the transport closes the connection on a
// fault, and the answer is still being read from it.
func (b *fileBody) broken() error {
	b.gate.Lock()
	answered := b.answered
	b.gate.Unlock()
	if answered {
		<-b.stopped
	}
	b.faulty.Store(true)
	return b.err
}

// check runs Ended for the file that was read to its end, unless the API
// answered already, and then ends the body, which waits for the end of the
// call.
func (b *fileBody) check() error {
	if due := b.stages[b.at].length(); b.n != due {
		return fmt.Errorf("the files of the call hold %d bytes in place of %d, so Straza did not send the whole request", b.n, due)
	}
	b.gate.Lock()
	defer b.gate.Unlock()
	if b.answered {
		return errBodyStopped
	}
	if err := b.files.Ended(b.at); err != nil {
		return err
	}
	b.passed.Store(b.at == len(b.files.Files)-1)
	return nil
}

// early reports whether the API answered before the last file passed. From
// then on Ended does not run, so the rest never makes the request whole.
func (b *fileBody) early() bool {
	b.gate.Lock()
	defer b.gate.Unlock()
	b.answered = true
	return !b.passed.Load()
}

// end ends the body: a read that waits for bytes of a file returns, and no
// read after it gives any. A body whose last file passed reads nothing more
// from the client, so there is nothing to stop.
func (b *fileBody) end() {
	b.stopOnce.Do(func() {
		close(b.stopped)
		if !b.passed.Load() {
			b.files.Stop()
		}
	})
}

// stop is end, and returns once no read of the body runs, because its bytes
// come from a request that ends with the call.
func (b *fileBody) stop() {
	b.end()
	b.reading.Lock()
	defer b.reading.Unlock()
}

// sendFiles is send for a call with files. The request goes out once, on a
// connection of its own, and is never sent again. An answer that comes
// before the API has the whole request is read as answer reads it when it is a
// 4xx, or a redirect of an upload address, which took no file then. A 5xx is a
// failure of the call, and any other answer below 400 says that the call may
// have run.
func (r *RestRuntime) sendFiles(ctx context.Context, way restWay, p *restPlan, req *http.Request, built *restRequest, files *FileSend) (*mcp.CallToolResult, error) {
	body := newFileBody(built, files)
	defer body.stop()
	// The transport waits for the read it is in before it answers the end of
	// ctx, so the end of ctx must end that read.
	defer context.AfterFunc(ctx, body.end)()
	if err := body.prime(); err != nil {
		return nil, err
	}
	req.Body, req.ContentLength = body, body.total
	if body.total == 0 {
		req.Body = http.NoBody // a length of 0 beside another body reads as unknown
	}
	sent := sync.OnceFunc(files.Sent)
	var connected, written, answers atomic.Bool
	var closed <-chan struct{} // with the connection, and set before the request is written
	wait := restRefusalWait
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			closed = closedWith(info.Conn)
			connected.Store(true)
		},
		GotFirstResponseByte: func() { answers.Store(true) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			switch {
			case info.Err == nil:
				written.Store(true)
				sent()
			case !body.faulty.Load():
				// The API hung up, and it can have answered before. net/http
				// drops that answer once it hears of the failed write, which it
				// does when this returns. It closes the connection after it read
				// the answer, or found that there is none.
				select {
				case <-closed:
				case <-time.After(wait):
				}
			}
		},
	}))
	resp, err := way.do(req)
	if err != nil {
		if connected.Load() && !written.Load() && !answers.Load() && !body.faulty.Load() && ctx.Err() == nil {
			return nil, &ServerLeftError{Server: r.name, Err: err}
		}
		return nil, r.failed(ctx, p, written.Load(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	early := body.early()
	sent() // an answer can come before net/http notes the end of the request
	if early {
		cause := errors.New(strings.TrimSuffix(p.status(resp.StatusCode), "."))
		switch {
		case resp.StatusCode >= 500:
			return nil, &serverEnd{cause}
		case resp.StatusCode < 400 && !p.moved(resp.StatusCode):
			return nil, mayHaveRunErr(p.noAnswer(r.name), cause)
		}
		return r.refusal(ctx, p, resp, way)
	}
	return r.answer(ctx, p, resp, way)
}

// restRefusalWait bounds the read of an answer that came before the API had
// the whole request. A test shortens it.
var restRefusalWait = 10 * time.Second

// closingConn is a connection that tells when net/http closed it.
type closingConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closingConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// dialOnce is dialContext for the connection of one request, a closingConn.
func (r *dialGuard) dialOnce(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := r.dialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &closingConn{Conn: c, closed: make(chan struct{})}, nil
}

// closedWith answers the channel that is closed with c, a closingConn or the
// TLS over one, and nil for any other connection.
func closedWith(c net.Conn) <-chan struct{} {
	for {
		switch over := c.(type) {
		case *tls.Conn:
			c = over.NetConn()
		case *closingConn:
			return over.closed
		default:
			return nil
		}
	}
}

// refusal is answer for a 4xx, or a redirect of an upload address, that came
// before the API had the whole request. The API did not run the call, whatever
// becomes of the text it sends with the status. So a text that breaks off,
// stalls, is over the tool's limit or finds no room in memory is left out, and
// the status answers the call.
func (r *RestRuntime) refusal(ctx context.Context, p *restPlan, resp *http.Response, way restWay) (*mcp.CallToolResult, error) {
	defer time.AfterFunc(restRefusalWait, func() { _ = resp.Body.Close() }).Stop()
	res, err := r.answer(ctx, p, resp, way)
	if refused := (*RefusedError)(nil); err == nil || errors.As(err, &refused) {
		return res, err
	}
	return restResult(resp.StatusCode, true, "", p.status(resp.StatusCode)), nil
}
