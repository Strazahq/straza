package service

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// uploadSessionRefusal and uploadIdentityRefusal are the sentences strazad
// refuses an audit upload with, for a revoked session and for a revoked user
// or device (handleAuditBatch in internal/server/api_audit.go).
// TestCredAgainstRealStrazad holds them against a real strazad.
const (
	uploadSessionRefusal = "Straza: this session has been revoked, so its audit events are refused and stay in the spool. " +
		"Start a new session: its check-in uses this device's existing enrollment, and the spool uploads under it"
	uploadIdentityRefusal = "Straza: this device or user has been revoked, so its audit events are refused. Contact your administrator"
)

// fakeLanes is what a test makes the audit upload and the push stream do,
// beside auditFail and pushRefuse, and what they counted.
type fakeLanes struct {
	// uploads counts the audit batches that arrived, refused or not.
	uploads int
	// refuseToken, when set, is the one session token whose audit batches
	// get the 403 of a revoked session.
	refuseToken string
	// front, when set, answers every request with a 403 page of its own
	// before strazad sees it, as a proxy does. uploadMsg, when set, is the
	// sentence of every refused audit batch.
	front     bool
	uploadMsg string
	// away, when set, answers every request instead of strazad, as while
	// strazad is stopped.
	away http.HandlerFunc
	// cutUploads closes the connection of every audit batch without an
	// answer.
	cutUploads bool
	// refreshFail, when set, is the status every refresh gets, as from a
	// proxy in front of a stopped strazad.
	refreshFail int
	// checkinFail, when set, is the status every key check-in gets, as a
	// strazad that is too busy answers.
	checkinFail int
	// pushRefused counts the push connects that pushRefuse refused.
	pushRefused int
	// streamAt is when each push stream was opened, and comments, when set, is
	// how often a stream opened from then on sends a comment line. Without it
	// a stream sends nothing after its ready event, as a dead connection does.
	streamAt []time.Time
	comments time.Duration
}

// refusedInFront answers as something in front of strazad when the test asks
// for it, and reports whether it did.
func (f *fakeStrazad) refusedInFront(w http.ResponseWriter, r *http.Request) bool {
	f.mu.Lock()
	front, away := f.lanes.front, f.lanes.away
	f.mu.Unlock()
	switch {
	case away != nil:
		away(w, r)
	case front:
		http.Error(w, "<html>Forbidden</html>", http.StatusForbidden)
	}
	return front || away != nil
}

func (f *fakeStrazad) auditBatch(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.lanes.uploads++
	fail, cut, token := f.auditFail, f.lanes.cutUploads, f.lanes.refuseToken
	msg := f.lanes.uploadMsg
	f.mu.Unlock()
	if msg == "" {
		msg = "the audit store is down"
		if fail == http.StatusForbidden {
			msg = uploadIdentityRefusal
		}
	}
	switch {
	case cut:
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	case fail != 0:
		f.fail(w, fail, msg)
		return
	case token != "" && r.Header.Get("Authorization") == "DPoP "+token:
		f.fail(w, http.StatusForbidden, uploadSessionRefusal)
		return
	}
	if _, ok := f.bound(w, r); ok {
		var body struct {
			Events []json.RawMessage `json:"events"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.batches += len(body.Events)
		f.mu.Unlock()
		f.ok(w, map[string]int{"accepted": len(body.Events)})
	}
}

func (f *fakeStrazad) push(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	refuse, comments := f.pushRefuse, f.lanes.comments
	if refuse != 0 {
		f.lanes.pushRefused++
	}
	f.mu.Unlock()
	if refuse != 0 {
		f.fail(w, refuse, "session revoked")
		return
	}
	if _, ok := f.bound(w, r); !ok {
		return
	}
	f.mu.Lock()
	f.lanes.streamAt = append(f.lanes.streamAt, time.Now())
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "event: ready\ndata: {}\n\n")
	w.(http.Flusher).Flush()
	var tick <-chan time.Time
	if comments > 0 {
		t := time.NewTicker(comments)
		defer t.Stop()
		tick = t.C
	}
	events := f.pushEvents
	for {
		select {
		case ev := <-events:
			if ev == "close" {
				return
			}
			for _, e := range strings.Split(ev, ",") {
				_, _ = io.WriteString(w, "event: "+e+"\ndata: {}\n\n")
			}
			w.(http.Flusher).Flush()
			events = nil // one stream takes one event
		case <-tick:
			_, _ = io.WriteString(w, ": keepalive\n\n")
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		}
	}
}
