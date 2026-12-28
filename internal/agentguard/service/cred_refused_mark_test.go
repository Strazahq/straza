package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/spool"
)

// refreshesSent returns how many refreshes and check-ins the running service
// sent.
func (r *credRig) refreshesSent() int { return len(r.sent.carrying("POST /v1/checkin ")) }

// TestCredForeign403RevokesNothing pins a 403 to an upload that does not
// carry strazad's own words: something in front of strazad gave it, so it
// says nothing about the session. The service renews nothing for it, even
// while that something would refuse the renewal too, and the window works on
// once it is gone.
func TestCredForeign403RevokesNothing(t *testing.T) {
	for _, row := range []struct {
		name string
		set  func(l *fakeLanes)
	}{
		{"a page for every request", func(l *fakeLanes) { l.front = true }},
		{"a JSON error with other words", func(l *fakeLanes) { l.uploadMsg, l.refreshFail = "forbidden", http.StatusForbidden }},
		{"other words that name Straza", func(l *fakeLanes) {
			l.uploadMsg, l.refreshFail = "blocked: Straza: this device or user has been revoked", http.StatusForbidden
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.s.drainEvery = time.Hour
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			before := r.refreshesSent()
			r.srv.with(func() {
				r.srv.auditFail = http.StatusForbidden
				row.set(&r.srv.lanes)
			})
			a := r.spoolOne(t, alice)
			r.s.drainOnce(a)
			if st := r.s.Status(alice).Spool; st.LastError == "" || st.Pending != 1 {
				t.Fatalf("positive control: spool %+v, want a refused upload and its record kept", st)
			}
			r.srv.with(func() { r.srv.auditFail, r.srv.lanes = 0, fakeLanes{} })
			if n := r.refreshesSent() - before; n != 0 {
				t.Errorf("the service sent %d renewals, want none", n)
			}
			if got := r.revokedOf(alice, "w1"); got != "" {
				t.Fatalf("the window is revoked for %q, want it live", got)
			}
			if _, err := r.s.Decide(context.Background(), ses, toolPre, "", "", nil); err != nil {
				t.Fatalf("a decision afterwards: %v", err)
			}
		})
	}
}

// TestCredRefusedUploadAfterEarlierRenewal pins that a renewal after a
// refused upload does not hide a revoke that comes later: the window whose
// session was checked in again, or whose renewed token took an upload since,
// is revoked at a refused upload once the user is disabled. The next renewal
// waits for the drain's 15 seconds after the first.
func TestCredRefusedUploadAfterEarlierRenewal(t *testing.T) {
	for _, row := range []struct {
		name      string
		reacquire bool // strazad revoked the session alone, so the window checks in again
		accepted  bool // an upload is accepted before the user is disabled
	}{
		{"checked in again, then an upload accepted", true, true},
		{"checked in again and no upload since", true, false},
		{"renewed, then an upload accepted", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.srv.with(func() { r.srv.pushRefuse = http.StatusNotFound })
			r.enroll(alice)
			first, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the service to do without a push stream", func() bool { return r.pushOf(alice, "w1") == localapi.PushOff })
			a, hs, err := r.s.held(first)
			if err != nil {
				t.Fatal(err)
			}
			r.srv.with(func() {
				r.srv.lanes.refuseToken = a.tokenOf(hs)
				if row.reacquire {
					r.srv.sessions = map[string]fakeSession{}
				}
			})
			r.spoolOne(t, alice)
			r.s.drainOnce(a)
			if changed := a.copyOf(hs).ID != first.ID; changed != row.reacquire {
				t.Fatalf("positive control: a new session %v, want %v", changed, row.reacquire)
			}
			if row.accepted {
				r.s.drainOnce(a)
				r.waitDrained(t, alice)
			}
			r.srv.with(func() { r.srv.auditFail, r.srv.refreshRefuse = http.StatusForbidden, identityRefusal })
			_, before := r.srv.counts()
			r.spoolOne(t, alice)
			r.clock.Advance(15*time.Second - time.Millisecond)
			r.s.drainOnce(a)
			if _, refreshes := r.srv.counts(); refreshes != before {
				t.Fatalf("%d refreshes within 15 seconds of the first, want none", refreshes-before)
			}
			r.clock.Advance(time.Millisecond)
			r.s.drainOnce(a)
			if got := r.revokedOf(alice, "w1"); got != identityReason {
				t.Fatalf("the window is revoked for %q, want strazad's sentence", got)
			}
		})
	}
}

// TestCredAlternatingLaneRenewsEvery15Seconds pins a lane whose uploads are
// refused and accepted in turn: each accepted one makes the next refusal
// news, and still at most one renewal goes out in the drain's 15 seconds.
func TestCredAlternatingLaneRenewsEvery15Seconds(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	a := r.s.account(alice.UID)
	for second := range 30 {
		for _, status := range []int{http.StatusForbidden, 0} {
			r.srv.with(func() { r.srv.auditFail = status })
			r.spoolOne(t, alice)
			r.s.drainOnce(a)
		}
		want := 1 + second/15
		if _, refreshes := r.srv.counts(); refreshes != want {
			t.Fatalf("%d refreshes after %d seconds, want %d", refreshes, second, want)
		}
		r.clock.Advance(time.Second)
	}
}

// TestCredSessionRevokeOfAnotherWindow pins what a revoke of one session
// alone does while its push stream is down and another window of the same
// person uploads: the uploads go out under the session with the most time
// left and are accepted, so the revoked window works on until its own next
// renewal, which starts a new session for it.
func TestCredSessionRevokeOfAnotherWindow(t *testing.T) {
	r := newCredRig(t)
	r.s.drainEvery = time.Hour
	r.srv.with(func() { r.srv.pushRefuse = http.StatusNotFound })
	r.enroll(alice)
	first, err := r.start(alice, "w1")
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(10 * time.Second)
	second, err := r.start(alice, "w2")
	if err != nil {
		t.Fatal(err)
	}
	a, hs, err := r.s.held(first)
	if err != nil {
		t.Fatal(err)
	}
	token := a.tokenOf(hs)
	r.srv.with(func() {
		r.srv.lanes.refuseToken = token
		delete(r.srv.sessions, token)
	})
	for range 5 {
		r.spoolOne(t, alice)
		r.s.drainOnce(a)
	}
	r.waitDrained(t, alice)
	if got := a.copyOf(hs).ID; got != first.ID {
		t.Fatalf("the window holds the session %s before its renewal, want %s", got, first.ID)
	}
	r.clock.Advance(tokenLife - renewBefore)
	now, err := r.s.Session(context.Background(), alice, first.Harness, false)
	if err != nil || now.ID == first.ID {
		t.Fatalf("the window after its renewal: session %q, %v, want a new one", now.ID, err)
	}
	if other, err := r.s.Session(context.Background(), alice, second.Harness, false); err != nil || other.ID != second.ID {
		t.Fatalf("the other window: session %q, %v, want %q", other.ID, err, second.ID)
	}
}

// bubbleStore returns a credStore for a synctest bubble with one account
// that holds one live session, whose requests to strazad answer answers. It
// runs no drain loop.
func bubbleStore(t *testing.T, answer roundTrip) (*credStore, *account, *heldSession) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := &credStore{ctx: ctx, now: time.Now, base: answer, log: slog.New(slog.DiscardHandler),
		drainEvery: 15 * time.Second, pushCheck: 5 * time.Second, pushSilence: time.Minute, pushSpread: 10 * time.Second}
	a := &account{uid: alice.UID, dir: t.TempDir(), keyLock: newCtxLock(), fetchLock: newCtxLock(), nonces: &nonceCache{now: s.now},
		kick: make(chan struct{}, 1), sessions: map[sessKey]*heldSession{}, failed: map[string]fetchFailure{},
		rec: &enrollment{ServerURL: "http://strazad.test", Kind: localapi.KindPerson, DeviceID: "dev-1"}}
	a.spool = spool.NewSpool(filepath.Join(a.dir, spoolFile))
	a.setKey(s, key)
	h := localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w1"}
	hs := &heldSession{lock: newCtxLock(), token: "not-a-real-token",
		s: Session{UID: a.uid, Harness: h, ID: "ses-1", ServerURL: a.rec.ServerURL, IssuedAt: s.now(), ExpiresAt: s.now().Add(time.Hour)}}
	a.sessions[sessKey{h.Name, h.Session}] = hs
	return s, a, hs
}

// answerWith is an answer of strazad to req.
func answerWith(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

// TestRefusedUploadRenewalHasItsOwnTime pins that the renewal after a
// refused upload gets the time of any other renewal, and not what the drain
// left of its 20 seconds: an upload refused after 19 seconds and a refresh
// answered after 5 more still revoke the window.
func TestRefusedUploadRenewalHasItsOwnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wait := func(req *http.Request, d time.Duration) error {
			select {
			case <-req.Context().Done():
				return req.Context().Err()
			case <-time.After(d):
				return nil
			}
		}
		s, a, hs := bubbleStore(t, func(req *http.Request) (*http.Response, error) {
			slow, sentence := 19*time.Second, uploadIdentityRefusal
			if req.URL.Path == "/v1/checkin" {
				slow, sentence = 5*time.Second, identityRefusal
			}
			if err := wait(req, slow); err != nil {
				return nil, err
			}
			return answerWith(req, http.StatusForbidden, `{"error":"`+sentence+`"}`), nil
		})
		if err := a.spool.AppendCE("straza.audit.tool", map[string]any{"session": "ses-1", "effect": "allow"}); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		s.drainOnce(a)
		if got := a.revocation(hs); got != identityReason {
			t.Fatalf("the window is revoked for %q after %v, want strazad's sentence", got, time.Since(start))
		}
		if took := time.Since(start); took != 24*time.Second {
			t.Fatalf("the drain and its renewal took %v, want 24 seconds", took)
		}
	})
}

// TestRefusalAfterAcceptedFileRevokes pins a drain whose first spool file is
// accepted and whose second is refused, under a token an earlier refusal had
// renewed: the accepted file says that the refusal is a new one, so the
// session is renewed and the window revoked.
func TestRefusalAfterAcceptedFileRevokes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		uploads := 0
		s, a, hs := bubbleStore(t, func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/v1/checkin" {
				return answerWith(req, http.StatusForbidden, `{"error":"`+identityRefusal+`"}`), nil
			}
			if uploads++; uploads == 1 {
				return answerWith(req, http.StatusOK, `{"accepted":1}`), nil
			}
			return answerWith(req, http.StatusForbidden, `{"error":"`+uploadIdentityRefusal+`"}`), nil
		})
		hs.vouched = hs.token
		for _, name := range []string{"000000000001", "000000000002"} {
			path := filepath.Join(a.dir, "audit-pending-0197fa3d-0000-7abc-9def-"+name+".jsonl")
			line := `{"specversion":"1.0","id":"` + name + `","type":"straza.audit.tool","source":"straza","data":{"session":"s"}}` + "\n"
			if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s.drainOnce(a)
		if got := a.revocation(hs); uploads != 2 || got != identityReason {
			t.Fatalf("after %d uploads the window is revoked for %q, want two and strazad's sentence", uploads, got)
		}
	})
}

// TestPushWaitStartsOver pins the waits of one push stream: they grow over
// five connects that fail, and a stream that then connected and dropped
// waits like one that never failed.
func TestPushWaitStartsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var asked []time.Time
		s, a, hs := bubbleStore(t, func(req *http.Request) (*http.Response, error) {
			asked = append(asked, time.Now())
			switch n := len(asked); {
			case n <= 5:
				return answerWith(req, http.StatusServiceUnavailable, `{"error":"push lane at capacity"}`), nil
			case n == 6:
				return answerWith(req, http.StatusOK, "event: ready\ndata: {}\n\n"), nil
			}
			return answerWith(req, http.StatusNotFound, `{}`), nil // no push lane, which ends the loop
		})
		s.pushLoop(s.ctx, a, hs, hs.s.ID)
		if len(asked) != 7 {
			t.Fatalf("the service asked for the stream %d times, want 7", len(asked))
		}
		for i, least := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 20 * time.Second, 0} {
			if w := asked[i+1].Sub(asked[i]); w < least || w >= least+10*time.Second {
				t.Errorf("wait %d is %v, want from %v to %v", i+1, w, least, least+10*time.Second)
			}
		}
	})
}
