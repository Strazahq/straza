package server

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ---- SSE hub (server→client notifications, per live session) ----
//
// The gateway advertises capabilities.tools.listChanged and keeps one standing
// SSE stream per live client (GET /mcp). broadcast fans a notification out to
// every stream; notifyUser targets the streams of one user. Both send
// non-blocking and drop on a slow consumer by design: there is no resumability,
// the client re-lists on reconnect and the proxy's periodic resync is the
// backstop for a dropped notification.

type sseHub struct {
	mu   sync.Mutex
	subs map[int64]*noticeStream
	next int64
	// tellAgain is how long notifyUser folds the repeats for one stream.
	tellAgain time.Duration
	// closing is closed by close and ends every stream.
	closing   chan struct{}
	closeOnce sync.Once
}

// noticeStream is one open stream: the session and the user that opened it,
// and the view (toolView) its client was last told of. A client keeps its
// stream when Straza closes an idle session and the next message starts a new
// one, so the session is often one that ended, and the user is not.
type noticeStream struct {
	ch                  chan string
	session, user, view string
	own                 bool      // the session that opened it reported view
	told                time.Time // when it was last told
	again               bool      // a repeat is on its way
}

func newSSEHub() *sseHub {
	return &sseHub{subs: map[int64]*noticeStream{}, tellAgain: 10 * time.Second, closing: make(chan struct{})}
}

// close ends every open stream and any stream that starts later, for the
// same reason as pushHub.close: the main listener's Shutdown would otherwise
// wait out its whole bound for every connected MCP client.
func (h *sseHub) close() { h.closeOnce.Do(func() { close(h.closing) }) }

func (h *sseHub) broadcast(msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.subs {
		select {
		case s.ch <- msg:
		default: // slow stream: drop; the client re-lists on reconnect
		}
	}
}

// notifyUser tells the streams of m's user that their tools changed, with the
// same non-blocking send as broadcast. No other user's stream hears it.
//
// A stream that m's session opened is told each time. Another stream of the
// user may belong to a window that works on a later session by now, which the
// server cannot see. It is told at once when its client was last told of
// another view. That can be too early: the window's session may not be
// renewed yet, and a list with its old token is refused. So each further
// session that reports the same change tells the stream again, at most once
// in tellAgain, until the session that opened it reports the change itself.
// The start of a session changes nothing for the other windows, so it tells
// only a stream with another view.
func (h *sseHub) notifyUser(m relistMsg, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, s := range h.subs {
		switch {
		case s.session == m.Session:
			s.tell(msg, m.View, true)
		case m.User == "" || m.View == "" || s.user != m.User:
		case s.view != m.View:
			s.tell(msg, m.View, false)
		case !s.own && !s.again && !m.Started:
			s.again = true
			time.AfterFunc(h.tellAgain-time.Since(s.told), func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				s.again = false
				if h.subs[id] == s && s.view == m.View && !s.own {
					s.tell(msg, m.View, false)
				}
			})
		}
	}
}

// tell sends msg to the stream and notes the view its client now knows of,
// and whether the session that opened the stream reported it. A slow stream
// drops the message and keeps its view, so the next report tells it. The
// caller holds the hub's lock.
func (s *noticeStream) tell(msg, view string, own bool) {
	select {
	case s.ch <- msg:
		s.told = time.Now()
		if view != "" {
			s.view, s.own = view, own
		}
	default:
	}
}

// serve keeps one SSE stream open until the client disconnects.
func (h *sseHub) serve(w http.ResponseWriter, r *http.Request, session, user, view string) {
	fl, ok := w.(http.Flusher)
	if !ok || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		apiError(w, http.StatusMethodNotAllowed, "GET /mcp requires Accept: text/event-stream")
		return
	}
	ch := make(chan string, 8)
	h.mu.Lock()
	h.next++
	id := h.next
	h.subs[id] = &noticeStream{ch: ch, session: session, user: user, view: view}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs, id)
		h.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	fl.Flush()

	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.closing:
			return
		case msg := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", msg)
			fl.Flush()
		case <-heartbeat.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		}
	}
}
