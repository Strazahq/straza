package server

import (
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// readAwayTime bounds how long readAway reads of one body.
const readAwayTime = time.Second

// readAway serves next and then reads what next left of an HTTP/1 body, once
// the answer is on its way. net/http closes a connection with an unread body
// only after half a second, so that the client can read the answer, and the
// kernel holds the unread part, about half a MiB for each connection, until
// then. That memory counts against the pod, but neither against Go's memory
// limit nor against the memory budget. So a client that sent large bodies
// nobody read, even without a valid token, ended a small pod within a
// second. HTTP/2 bounds unread bodies with its flow control. A client that
// waits for 100 Continue sent no body, so nothing is read from it.
func readAway(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 || r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		// next gets a copy, because net/http looks at the type of r.Body to
		// judge how much of the body is left.
		body := &watchedBody{ReadCloser: r.Body}
		inner := r.WithContext(r.Context())
		inner.Body = body
		next.ServeHTTP(w, inner)
		if body.ended.Load() || r.Header.Get("Expect") != "" && !body.begun.Load() {
			return
		}
		ctl := http.NewResponseController(w)
		_ = ctl.Flush()
		_ = ctl.SetReadDeadline(time.Now().Add(readAwayTime))
		_, _ = io.Copy(io.Discard, body)
	})
}

// watchedBody is a request body that notes whether it was read and whether
// it was read to its end. A handler can hand it to another goroutine.
type watchedBody struct {
	io.ReadCloser
	begun, ended atomic.Bool
}

// Read reads the body and notes its first read and any end or failure.
func (b *watchedBody) Read(p []byte) (int, error) {
	b.begun.Store(true)
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.ended.Store(true)
	}
	return n, err
}
