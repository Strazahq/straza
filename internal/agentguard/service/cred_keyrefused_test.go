package service

import (
	"net/http"
	"strings"
	"testing"
)

// TestKeyRefusalIsReported pins the refusal of this machine's key that the
// status shows: the server's sentence of the last check-in it answered with a
// 403, until a check-in succeeds or the machine is enrolled again. An answer
// that says nothing of the key changes nothing.
func TestKeyRefusalIsReported(t *testing.T) {
	const gone = "This server no longer knows this machine's key."
	long := strings.Repeat("é", maxEventField)
	refuses := func(sentence string) func(*credRig) {
		return func(r *credRig) { r.srv.with(func() { r.srv.checkinRefuse, r.srv.lanes.checkinFail = sentence, 0 }) }
	}
	fails := func(status int) func(*credRig) {
		return func(r *credRig) { r.srv.with(func() { r.srv.checkinRefuse, r.srv.lanes.checkinFail = "", status }) }
	}
	rows := []struct {
		name  string
		steps []func(*credRig) // each one before a start of a new window
		want  string
	}{
		{"a start that succeeds", []func(*credRig){refuses("")}, ""},
		{"a refused start", []func(*credRig){refuses(gone)}, gone},
		{"the last of two refusals", []func(*credRig){refuses("Another reason."), refuses(gone)}, gone},
		{"a start that succeeds after a refused one", []func(*credRig){refuses(gone), refuses("")}, ""},
		{"a busy server", []func(*credRig){fails(http.StatusTooManyRequests)}, ""},
		{"a busy server after a refused start", []func(*credRig){refuses(gone), fails(http.StatusTooManyRequests)}, gone},
		{"a server error after a refused start", []func(*credRig){refuses(gone), fails(http.StatusInternalServerError)}, gone},
		{"a 403 without a reason, as from a proxy", []func(*credRig){refuses("HTTP 403")}, ""},
		{"an enrollment after a refused start", []func(*credRig){refuses(gone), func(r *credRig) { r.enroll(alice); fails(http.StatusTooManyRequests)(r) }}, ""},
		{"a sentence without an end", []func(*credRig){refuses(long)}, long[:maxEventField]},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			for i, step := range row.steps {
				step(r)
				_, _ = r.start(alice, "w"+string(rune('a'+i)))
			}
			if e := r.s.Status(alice).Enrollment; e == nil || e.KeyRefused != row.want {
				t.Errorf("the status reports %.80q, want %.80q", e.KeyRefused, row.want)
			}
		})
	}
}
