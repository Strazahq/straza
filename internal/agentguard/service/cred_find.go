package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// find returns the held session of h: the window h.Session names, or for an
// empty h.Session what a caller that names no window goes by at now. That is
// the first of these it holds for h.Name:
//   - the usable window that expires last
//   - the session revoked last, when every other one started before that
//     revoke, so the caller is refused however long another one lives on
//   - the nameless session, when none was revoked since it started
//   - the window that lapsed last, which that caller never renews, so it only
//     says that a nameless session is checked in
func (a *account) find(h localapi.Harness, now time.Time) *heldSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	if h.Session != "" {
		return a.sessions[sessKey{h.Name, h.Session}]
	}
	var live, lapsed, nameless, revoked *heldSession
	var started time.Time
	for k, hs := range a.sessions {
		if k.name != h.Name {
			continue
		}
		if hs.revoked != "" {
			if revoked == nil || hs.revokedAt.After(revoked.revokedAt) {
				revoked = hs
			}
			continue
		}
		if hs.started.After(started) {
			started = hs.started
		}
		switch {
		case k.id == "":
			nameless = hs
		case hs.usable(now):
			live = expiresLast(live, hs)
		default:
			lapsed = expiresLast(lapsed, hs)
		}
	}
	switch {
	case live != nil:
		return live
	case revoked != nil && !started.After(revoked.revokedAt):
		return revoked
	case nameless != nil && (revoked == nil || nameless.started.After(revoked.revokedAt)):
		return nameless
	}
	return lapsed
}

// expiresLast returns the one of x and y that expires later, y when x is nil.
func expiresLast(x, y *heldSession) *heldSession {
	if x != nil && !y.s.ExpiresAt.After(x.s.ExpiresAt) {
		return x
	}
	return y
}

// usable reports whether hs is live at now for a caller that may not renew
// it: not revoked, unexpired, and with a token strazad has not answered with
// a 401. The caller holds the account's mu.
func (hs *heldSession) usable(now time.Time) bool {
	return hs.revoked == "" && hs.token != hs.rejected && now.Before(hs.s.ExpiresAt)
}

// usable is hs.usable under a's mu, with the copy of hs the API half sees.
func (a *account) usable(hs *heldSession, now time.Time) (Session, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return hs.s, hs.usable(now)
}

// reject notes that strazad answered token with a 401, so hs is not usable
// until its own window has renewed it.
func (a *account) reject(hs *heldSession, token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	hs.rejected = token
}

// lookup finds the session of h, and renews or starts it as Session says. A
// caller that names no window uses a window only while it is usable and never
// renews one, because a window whose harness is gone would live on through
// such calls, past the revoke of the window the caller runs in. Where only
// lapsed windows are left, it gets a nameless session instead. When that
// check-in fails, lookup returns the window's copy with a *standInError.
// byProcess says that the caller did not name h and h is the window its
// harness process runs, which words the refusal of a revoked one.
func (s *credStore) lookup(ctx context.Context, a *account, h localapi.Harness, byProcess, start bool, from origin) (Session, error) {
	if _, _, err := a.ready(); err != nil {
		return Session{}, err
	}
	asked := a.stampNow(s.now())
	hs := a.find(h, s.now())
	if hs == nil {
		if !start {
			return Session{}, &Refused{Status: http.StatusConflict, Sentence: a.noSession(h)}
		}
		return s.start(ctx, a, h, from, asked, checkinRefusal)
	}
	if rev := a.revocation(hs); rev != "" && !start {
		return a.copyOf(hs), revokedRefusal(rev, h, byProcess)
	} else if rev == "" {
		ses, usable := a.usable(hs, s.now())
		switch {
		case ses.Harness.Session == h.Session:
			before := ses.ID
			ses = s.renew(ctx, a, hs, start && (!usable || !a.mintedWithin(hs, s.now(), startRefreshAfter)))
			if start && ses.ID != before {
				s.startedAgain(a, hs, asked)
			}
			rev = a.revocation(hs)
			switch {
			case rev != "" && !start:
				return a.copyOf(hs), revokedRefusal(rev, h, byProcess)
			case rev == "" && (!start || s.now().Before(ses.ExpiresAt)):
				if start {
					s.bindProcess(a, hs, h, from.process, asked)
				}
				ses.Reused = start && ses.ID == before
				return ses, nil
			}
		case usable:
			ses.Reused = start
			return ses, nil
		case !start:
			return s.standIn(ctx, a, h, hs, asked)
		}
	}
	from.folder = a.startFolder(hs, from.folder)
	return s.start(ctx, a, h, from, asked, checkinRefusal)
}

// startedAgain counts hs as started at asked, because the harness started its
// window again and the renewal checked in a new session for it. A caller that
// names no window then sees a start newer than a revoke from before asked.
func (s *credStore) startedAgain(a *account, hs *heldSession, asked time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if asked.After(hs.started) {
		hs.started = asked
		s.saveSessions(a)
	}
}

// standInError is the failed check-in of a nameless session that was to
// stand in for a lapsed window.
type standInError struct{ err error }

func (e *standInError) Error() string { return e.err.Error() }
func (e *standInError) Unwrap() error { return e.err }

// standIn checks in a nameless session of h in the folder of window, the
// lapsed one that says h.Name was in use. A failure lands on window as the
// failure of its own renewal would: strazad judged the enrollment they share,
// so a refusal for good revokes window, and the next call is refused without
// asking strazad again.
func (s *credStore) standIn(ctx context.Context, a *account, h localapi.Harness, window *heldSession, asked time.Time) (Session, error) {
	ses, err := s.start(ctx, a, h, origin{folder: a.startFolder(window, "")}, asked, func(_ string, err error) error { return err })
	// A revoke heard since the lookup refuses the caller, who asked for no
	// start.
	if hs := a.find(h, s.now()); hs != nil {
		if rev := a.revocation(hs); rev != "" {
			return a.copyOf(hs), revokedRefusal(rev, h, false)
		}
	}
	if err == nil {
		return ses, nil
	}
	class, detail := renewalClass(!unanswered(err), err)
	s.recordRenewal(a, window, class, detail)
	if rev := a.revocation(window); rev != "" {
		return a.copyOf(window), revokedRefusal(rev, h, false)
	}
	return a.copyOf(window), &standInError{err}
}

// stamp returns the time of a start or a revoke at now, for started and
// revokedAt: now, or just after the last stamp when the clock did not move on
// from it. So starts and revokes compare in the order this service saw them,
// whatever the clock did. The time has no monotonic reading, because the
// sessions file keeps none and a saved time must compare after a restart as
// it did before. The caller holds a.mu.
func (a *account) stamp(now time.Time) time.Time {
	at := now.Round(0)
	if !at.After(a.stamped) {
		at = a.stamped.Add(1)
	}
	a.stamped = at
	return at
}

// stampNow is stamp for a caller that does not hold a.mu.
func (a *account) stampNow(now time.Time) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stamp(now)
}

// revokedRefusal is the refusal of a session the server revoked for reason,
// in the words for caller: a window, a harness that named none, or with
// byProcess a bridge that got caller by its process.
func revokedRefusal(reason string, caller localapi.Harness, byProcess bool) *Refused {
	sentence := revokedSentence(reason)
	switch {
	case byProcess:
		sentence = revokedBridgeSentence(reason)
	case caller.Session == "":
		sentence = revokedNamelessSentence(reason, caller.Name)
	}
	return &Refused{Status: http.StatusForbidden, Sentence: sentence}
}

// refusedStart is why strazad refused the start of a window, and when.
type refusedStart struct {
	reason string
	at     time.Time
}

// noSession words the refusal of h, which has no session: why strazad refused
// its last start, or the advice to start again when that can help. An agent
// kit or a harness can drop what the start itself answered.
func (a *account) noSession(h localapi.Harness) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if last, refused := a.refusedStarts[sessKey{h.Name, h.Session}]; refused {
		return fmt.Sprintf(refusedStartFormat, last.reason)
	}
	return noSessionSentence
}

// noteStart keeps err, the result of h's start at now, when it is strazad's
// refusal, and drops the kept one of an earlier start for any other result. At
// maxWindows the oldest one makes room.
func (a *account) noteStart(h localapi.Harness, err error, now time.Time) {
	class, reason := renewalClass(true, err)
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.refusedStarts, sessKey{h.Name, h.Session})
	if class != RenewTerminal {
		return
	}
	if len(a.refusedStarts) >= maxWindows {
		var oldest sessKey
		for k, r := range a.refusedStarts {
			if first := a.refusedStarts[oldest]; first.at.IsZero() || r.at.Before(first.at) {
				oldest = k
			}
		}
		delete(a.refusedStarts, oldest)
	}
	a.refusedStarts[sessKey{h.Name, h.Session}] = refusedStart{cutUTF8(reason, maxEventField), a.stamp(now)}
}

// noteKeyAnswer keeps the server's sentence when err, the result of a check-in
// with a's key, is a 403, and drops the kept one when the check-in succeeded. A
// 403 without a reason comes from something in front of strazad, and like
// every other failure it says nothing of the key.
func (a *account) noteKeyAnswer(err error) {
	var refuse *agentguard.StatusError
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case err == nil:
		a.keyRefused = ""
	case errors.As(err, &refuse) && refuse.Status == http.StatusForbidden && refuse.Msg != fmt.Sprintf("HTTP %d", refuse.Status):
		a.keyRefused = cutUTF8(refuse.Msg, maxEventField)
	}
}
