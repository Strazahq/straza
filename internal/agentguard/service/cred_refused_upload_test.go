package service

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/spool"
)

// identityRefusal is strazad's sentence for a session of a revoked user or
// device, and identityReason the reason a window it revoked keeps.
const (
	identityRefusal = "Straza: this device or user has been revoked. Contact your administrator"
	identityReason  = "this device or user has been revoked. Contact your administrator"
)

// counts returns how many audit uploads and how many refreshes reached
// strazad.
func (f *fakeStrazad) counts() (uploads, refreshes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lanes.uploads, f.refreshes
}

// spoolOne puts one record into c's spool and starts no drain.
func (r *credRig) spoolOne(t *testing.T, c Caller) *account {
	t.Helper()
	a := r.s.account(c.UID)
	if err := a.spool.AppendCE("straza.audit.tool", map[string]any{"session": "s", "effect": "allow"}); err != nil {
		t.Fatal(err)
	}
	return a
}

// startDrained starts c's window id and returns once the drain loop has done
// the drain that every session start asks for, with the count of uploads at
// zero. It spools a record first, because a drain of an empty spool leaves no
// trace to wait for. A test that counts the uploads of its own drains needs
// this: the loop can wake late, and then it uploads beside them.
func (r *credRig) startDrained(t *testing.T, c Caller, id string) Session {
	t.Helper()
	r.spoolOne(t, c)
	ses, err := r.start(c, id)
	if err != nil {
		t.Fatal(err)
	}
	r.waitDrained(t, c)
	r.srv.with(func() { r.srv.lanes.uploads = 0 })
	return ses
}

// revokedOf returns the reason c's window id was revoked for, "" while it is
// live.
func (r *credRig) revokedOf(c Caller, id string) string {
	for _, ss := range r.s.Status(c).Sessions {
		if ss.Harness.Session == id {
			return ss.Revoked
		}
	}
	return ""
}

// TestCredRefusedUploadRevokes pins what a session of a disabled user costs
// once strazad refuses its audit upload with 403 while its push stream says
// nothing: the service renews the session at once, that one refresh is
// refused with strazad's sentence, and the window is revoked with it, so the
// next decision is refused. No upload and no refresh follows, because no
// live session is left. A session whose strazad has no push lane learns of
// the revoke in the same way, as the service log says.
func TestCredRefusedUploadRevokes(t *testing.T) {
	const noLane = "the server has no push lane, so a revocation of this session reaches it at its next renewal, and a lock of its user or device with the next audit upload"
	for _, row := range []struct {
		name, window string
		noLane       bool
	}{
		{name: "a window", window: "w1"},
		{name: "a session without a window name"},
		{name: "a window of a server with no push lane", window: "w1", noLane: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.s.drainEvery = time.Hour
			if row.noLane {
				r.srv.with(func() { r.srv.pushRefuse = http.StatusNotFound })
			}
			r.enroll(alice)
			ses, err := r.start(alice, row.window)
			if err != nil {
				t.Fatal(err)
			}
			if row.noLane {
				waitFor(t, "the line of a server with no push lane", func() bool { return logged(r, noLane) == 1 })
			} else {
				r.waitStream(t, alice, row.window)
			}
			r.srv.with(func() { r.srv.auditFail, r.srv.refreshRefuse = http.StatusForbidden, identityRefusal })
			if _, err := r.s.Decide(context.Background(), ses, toolPre, "", "", nil); err != nil {
				t.Fatalf("positive control: the decision before the upload: %v", err)
			}
			if err := r.s.Record(alice, "straza.audit.tool", map[string]any{"session": ses.ID, "effect": "allow"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the window's revocation", func() bool { return r.revokedOf(alice, row.window) != "" })
			if got := r.revokedOf(alice, row.window); got != identityReason {
				t.Fatalf("the window is revoked for %q, want strazad's sentence", got)
			}
			var refused *Refused
			want := revokedRefusal(identityReason, ses.Harness, false).Sentence
			if _, err := r.s.Decide(context.Background(), ses, toolPre, "", "", nil); !errors.As(err, &refused) || refused.Sentence != want {
				t.Fatalf("the next decision: %v, want %q", err, want)
			}
			for range 3 {
				r.s.drainOnce(r.s.account(alice.UID))
			}
			if uploads, refreshes := r.srv.counts(); uploads != 1 || refreshes != 1 {
				t.Fatalf("%d uploads and %d refreshes, want one of each", uploads, refreshes)
			}
		})
	}
}

// TestCredRefusedUploadReacquires pins a 403 to the upload whose refresh is
// refused with 401, as for a revoke of the session alone: the window checks
// in again once through the enrollment and goes on, and the kept record
// uploads under the new session.
func TestCredRefusedUploadReacquires(t *testing.T) {
	r := newCredRig(t)
	r.s.drainEvery = time.Hour
	r.enroll(alice)
	first := r.startDrained(t, alice, "w1")
	r.waitStream(t, alice, "w1")
	a, hs, err := r.s.held(first)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := r.checkins()
	r.srv.with(func() { r.srv.lanes.refuseToken, r.srv.sessions = a.tokenOf(hs), map[string]fakeSession{} })
	r.spoolOne(t, alice)
	r.s.drainOnce(a)
	if after, _ := r.checkins(); after != before+1 {
		t.Fatalf("%d key check-ins followed the refused upload, want one", after-before)
	}
	now, err := r.s.Session(context.Background(), alice, first.Harness, false)
	if err != nil || now.ID == first.ID {
		t.Fatalf("the window after the re-acquire: session %q, %v, want a new session", now.ID, err)
	}
	if _, err := r.s.Decide(context.Background(), now, toolPre, "", "", nil); err != nil {
		t.Fatalf("a decision after the re-acquire: %v", err)
	}
	r.s.drainOnce(a)
	r.waitDrained(t, alice)
	if after, _ := r.checkins(); after != before+1 {
		t.Fatalf("%d key check-ins in all, want one", after-before)
	}
	if uploads, refreshes := r.srv.counts(); uploads != 2 || refreshes != 1 {
		t.Fatalf("%d uploads and %d refreshes, want the refused upload, the accepted one and one refresh", uploads, refreshes)
	}
	r.srv.assertCounters(t)
}

// TestCredRefusedLaneRenewsOnce pins an upload lane that strazad refuses
// while it accepts the renewal, as two replicas that disagree do: twenty
// drains cost one renewal, those after the drain's 15 seconds too, and one
// more once the token was renewed for another reason and is refused again.
// The window stays live and the record stays in the spool.
func TestCredRefusedLaneRenewsOnce(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	ses, err := r.start(alice, "w1")
	if err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	r.srv.with(func() { r.srv.auditFail = http.StatusForbidden })
	a := r.spoolOne(t, alice)
	drain := func(want int) {
		t.Helper()
		before, _ := r.srv.counts()
		for range 10 {
			r.s.drainOnce(a)
		}
		uploads, refreshes := r.srv.counts()
		if uploads < before+10 {
			t.Fatalf("positive control: %d uploads, want ten", uploads-before)
		}
		if refreshes != want {
			t.Fatalf("%d refreshes after the drains, want %d", refreshes, want)
		}
	}
	drain(1)
	r.clock.Advance(16 * time.Second)
	drain(1)
	r.renewNow(t, ses)
	drain(3)
	if got := r.revokedOf(alice, "w1"); got != "" {
		t.Fatalf("the window is revoked for %q, want it live", got)
	}
	if n, err := a.spool.Pending(); err != nil || n != 1 {
		t.Fatalf("the spool holds %d records, %v, want the refused one", n, err)
	}
}

// TestCredRefusedUploadTriesAgain pins a renewal after a refused upload that
// strazad did not judge: the window stays live, and a later refused upload
// renews it again, whose refusal then revokes it. However many uploads are
// refused meanwhile, the next renewal waits for the drain's 15 seconds.
func TestCredRefusedUploadTriesAgain(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			r.startDrained(t, alice, "w1")
			r.waitStream(t, alice, "w1")
			r.srv.with(func() {
				r.srv.auditFail, r.srv.refreshRefuse, r.srv.lanes.refreshFail = http.StatusForbidden, identityRefusal, status
			})
			a := r.spoolOne(t, alice)
			r.s.drainOnce(a)
			r.srv.with(func() { r.srv.lanes.refreshFail = 0 })
			for range 5 {
				r.s.drainOnce(a)
			}
			r.clock.Advance(15*time.Second - time.Millisecond)
			r.s.drainOnce(a)
			if got := r.revokedOf(alice, "w1"); got != "" {
				t.Fatalf("the window is revoked for %q before the second renewal", got)
			}
			if uploads, refreshes := r.srv.counts(); uploads != 7 || refreshes != 1 {
				t.Fatalf("%d uploads and %d refreshes within 15 seconds, want 7 and one", uploads, refreshes)
			}
			r.clock.Advance(time.Millisecond)
			r.s.drainOnce(a)
			if got := r.revokedOf(alice, "w1"); got != identityReason {
				t.Fatalf("the window is revoked for %q after the second renewal, want strazad's sentence", got)
			}
			if uploads, refreshes := r.srv.counts(); uploads != 8 || refreshes != 2 {
				t.Fatalf("%d uploads and %d refreshes, want 8 and two", uploads, refreshes)
			}
		})
	}
}

// TestCredRefusedUploadRevokesEveryWindow pins that one refused upload is
// enough to revoke every window of a disabled user: the drain runs again at
// once after each revocation and uploads with the next live session. It
// ends with the last window. The drain ticker never fires here.
func TestCredRefusedUploadRevokesEveryWindow(t *testing.T) {
	r := newCredRig(t)
	r.s.drainEvery = time.Hour
	r.enroll(alice)
	windows := []string{"w1", "w2", "w3"}
	for _, id := range windows {
		if _, err := r.start(alice, id); err != nil {
			t.Fatal(err)
		}
		r.waitStream(t, alice, id)
	}
	r.srv.with(func() { r.srv.auditFail, r.srv.refreshRefuse = http.StatusForbidden, identityRefusal })
	if err := r.s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range windows {
		waitFor(t, "the revocation of "+id, func() bool { return r.revokedOf(alice, id) == identityReason })
	}
	time.Sleep(200 * time.Millisecond)
	if uploads, refreshes := r.srv.counts(); uploads != len(windows) || refreshes != len(windows) {
		t.Fatalf("%d uploads and %d refreshes, want %d of each", uploads, refreshes, len(windows))
	}
}

// TestCredFailedUploadRenewsNothing pins the upload failures that say
// nothing about the session: none of them renews it, and the record stays
// for the next drain.
func TestCredFailedUploadRenewsNothing(t *testing.T) {
	for _, row := range []struct {
		name string
		fail func(f *fakeStrazad)
	}{
		{"400", func(f *fakeStrazad) { f.auditFail = http.StatusBadRequest }},
		{"401", func(f *fakeStrazad) { f.auditFail = http.StatusUnauthorized }},
		{"404", func(f *fakeStrazad) { f.auditFail = http.StatusNotFound }},
		{"413", func(f *fakeStrazad) { f.auditFail = http.StatusRequestEntityTooLarge }},
		{"429", func(f *fakeStrazad) { f.auditFail = http.StatusTooManyRequests }},
		{"500", func(f *fakeStrazad) { f.auditFail = http.StatusInternalServerError }},
		{"503", func(f *fakeStrazad) { f.auditFail = http.StatusServiceUnavailable }},
		{"a broken connection", func(f *fakeStrazad) { f.lanes.cutUploads = true }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.s.drainEvery = time.Hour
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			before, _ := r.checkins()
			r.srv.with(func() { row.fail(r.srv) })
			a := r.spoolOne(t, alice)
			r.s.drainOnce(a)
			if st := r.s.Status(alice); st.Spool.LastError == "" || st.Spool.Pending != 1 || st.Sessions[0].Revoked != "" {
				t.Fatalf("positive control: status %+v, want a failed drain, its record kept and a live window", st)
			}
			uploads, refreshes := r.srv.counts()
			if after, _ := r.checkins(); uploads == 0 || refreshes != 0 || after != before {
				t.Fatalf("%d uploads, %d refreshes and %d key check-ins, want no renewal", uploads, refreshes, after-before)
			}
		})
	}
}

// TestCredRefusedUploadKeepsOtherRenewal pins that a session that changed
// while its upload was on the way is not renewed for the 403 that upload
// then gets: one that another caller renewed keeps that renewal's token, and
// one that was revoked keeps the reason of that revoke.
func TestCredRefusedUploadKeepsOtherRenewal(t *testing.T) {
	const pushed = "kill-switch push from the server"
	for _, row := range []struct {
		name      string
		meanwhile func(t *testing.T, r *credRig, ses Session)
		refreshes int
		revoked   string
	}{
		{"renewed meanwhile", func(t *testing.T, r *credRig, ses Session) { r.renewNow(t, ses) }, 1, ""},
		{"revoked meanwhile", func(t *testing.T, r *credRig, ses Session) {
			a, hs, err := r.s.held(ses)
			if err != nil {
				t.Fatal(err)
			}
			r.s.revoke(a, hs, ses.ID, pushed)
		}, 0, pushed},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.s.drainEvery = time.Hour
			hold := holdAnswer(t, r, "/v1/audit/batch")
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			r.srv.with(func() { r.srv.auditFail = http.StatusForbidden })
			hold.armed.Store(true)
			a := r.spoolOne(t, alice)
			drained := make(chan struct{})
			go func() {
				r.s.drainOnce(a)
				close(drained)
			}()
			waitFor(t, "the upload to be answered", closed(hold.entered))
			row.meanwhile(t, r, ses)
			hold.free()
			waitFor(t, "the drain to end", closed(drained))
			if _, refreshes := r.srv.counts(); refreshes != row.refreshes {
				t.Fatalf("%d refreshes, want %d", refreshes, row.refreshes)
			}
			if got := r.revokedOf(alice, "w1"); got != row.revoked {
				t.Fatalf("the window is revoked for %q, want %q", got, row.revoked)
			}
		})
	}
}

// TestCredCloseWaitsForRefusedUpload pins a service that stops while a
// refused upload renews its session and strazad's answer to the refresh is
// on its way: close returns only once that renewal has ended, the state
// directory does not change afterwards, and the next service finds the
// window revoked when the answer refused it and live when it did not.
func TestCredCloseWaitsForRefusedUpload(t *testing.T) {
	for _, row := range []struct{ name, refused, revoked string }{
		{"the refresh is refused", identityRefusal, identityReason},
		{"the refresh is accepted", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.s.drainEvery = time.Hour
			hold := holdAnswer(t, r, "/v1/checkin")
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			r.srv.with(func() { r.srv.auditFail, r.srv.refreshRefuse = http.StatusForbidden, row.refused })
			hold.armed.Store(true)
			if err := r.s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the refresh to be answered", closed(hold.entered))
			stopped := make(chan struct{})
			go func() {
				r.stop()
				close(stopped)
			}()
			select {
			case <-stopped:
				t.Fatal("close returned while a drain was still renewing its session")
			case <-time.After(200 * time.Millisecond):
			}
			hold.free()
			waitFor(t, "close to return once the renewal ended", closed(stopped))
			before := stateListing(t, r.dir)
			time.Sleep(100 * time.Millisecond)
			after := stateListing(t, r.dir)
			for path, was := range before {
				if after[path] != was {
					t.Fatalf("%s changed after close returned: %q to %q", path, was, after[path])
				}
			}
			if len(after) != len(before) {
				t.Fatalf("the state directory holds %d entries after close returned, and %d later", len(before), len(after))
			}
			r.srv.with(func() { r.srv.auditFail = 0 })
			r.open()
			if got := r.revokedOf(alice, "w1"); got != row.revoked {
				t.Fatalf("the next service holds the window revoked for %q, want %q", got, row.revoked)
			}
		})
	}
}

// TestCredCloseEndsRefusedUploadRenewal pins that a stop ends the renewal of
// a refused upload that strazad does not answer, instead of waiting for it.
func TestCredCloseEndsRefusedUploadRenewal(t *testing.T) {
	r := newCredRig(t)
	r.s.drainEvery = time.Hour
	r.enroll(alice)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	hold := make(chan struct{})
	defer close(hold)
	r.srv.with(func() { r.srv.auditFail, r.srv.refreshHold = http.StatusForbidden, hold })
	if err := r.s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the refresh to reach strazad", func() bool {
		_, refreshes := r.srv.counts()
		return refreshes == 1
	})
	stopped := make(chan struct{})
	go func() {
		r.stop()
		close(stopped)
	}()
	waitFor(t, "close to return", closed(stopped))
	if n, _ := spool.NewSpool(filepath.Join(r.dir, "u", alice.UID, spoolFile)).Pending(); n != 1 {
		t.Fatalf("the spool holds %d records after the stop, want the refused one", n)
	}
}

// TestCredSilentPushStream pins the push stream of a dead connection, on
// which nothing arrives and which nothing ends: after pushSilence the service
// opens it again, logs that once, and status shows the new stream connected.
// Comment lines alone keep one stream open for several times pushSilence. A
// stream that went silent while its user was disabled ends with the window
// revoked, because strazad refuses the new one and the renewal after it.
func TestCredSilentPushStream(t *testing.T) {
	const line = "the push stream went silent, so it is opened again"
	for _, row := range []struct {
		name     string
		comments bool // strazad sends comment lines from the first stream on
		disabled bool // the user is disabled while the first stream is silent
		streams  int  // the streams strazad opened by the end
		lines    int  // the log lines of a silent stream
		revoked  string
	}{
		{name: "nothing arrives", streams: 2, lines: 1},
		{name: "comment lines alone", comments: true, streams: 1},
		{name: "nothing arrives and the user is disabled", disabled: true, streams: 1, lines: 1, revoked: identityReason},
	} {
		t.Run(row.name, func(t *testing.T) {
			const beat = 25 * time.Millisecond
			r := newCredRig(t)
			r.s.pushSilence = 500 * time.Millisecond
			if row.comments {
				r.srv.with(func() { r.srv.lanes.comments = beat })
			}
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			r.srv.with(func() {
				// The stream opened after the silent one lives on.
				r.srv.lanes.comments = beat
				if row.disabled {
					r.srv.pushRefuse, r.srv.refreshRefuse = http.StatusUnauthorized, identityRefusal
				}
			})
			streams := func() (n int) {
				r.srv.with(func() { n = len(r.srv.lanes.streamAt) })
				return n
			}
			switch {
			case row.disabled:
				waitFor(t, "the window's revocation", func() bool { return r.revokedOf(alice, "w1") != "" })
				var refused *Refused
				if _, err := r.s.Decide(context.Background(), ses, toolPre, "", "", nil); !errors.As(err, &refused) || refused.Sentence != revokedSentence(row.revoked) {
					t.Fatalf("a decision after the revoke: %v", err)
				}
			case !row.comments:
				waitFor(t, "the stream to open again", func() bool { return streams() == 2 && r.pushOf(alice, "w1") == localapi.PushConnected })
			}
			time.Sleep(4 * r.s.pushSilence)
			if got := streams(); got != row.streams {
				t.Fatalf("strazad opened %d streams, want %d", got, row.streams)
			}
			if got := r.revokedOf(alice, "w1"); got != row.revoked {
				t.Fatalf("the window is revoked for %q, want %q", got, row.revoked)
			}
			if got := r.pushOf(alice, "w1"); (got == localapi.PushConnected) != (row.revoked == "") {
				t.Fatalf("status shows the stream %q", got)
			}
			lines := loggedAt(t, r, "INFO", line)
			if len(lines) != row.lines {
				t.Fatalf("log %q, want %d lines %q", strings.Join(r.logs.messages(), "\n"), row.lines, line)
			}
			for _, l := range lines {
				if l["uid"] != alice.UID || l["session"] != ses.ID {
					t.Fatalf("the line %v, want the uid %s and the session %s", l, alice.UID, ses.ID)
				}
			}
		})
	}
}

// TestCredPushSilenceOutlastsHeartbeats pins how long a push stream may stay
// silent: two of strazad's comment lines, which come every 25 seconds, and
// 10 seconds more.
func TestCredPushSilenceOutlastsHeartbeats(t *testing.T) {
	if r := newCredRig(t); r.s.pushSilence != 60*time.Second {
		t.Fatalf("a push stream may stay silent for %v, want 60 seconds", r.s.pushSilence)
	}
}
