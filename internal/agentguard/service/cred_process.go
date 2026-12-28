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

// boundProcess returns process, the harness process a session start or a
// proxied request names, and none for a name over localapi.ProcessMax bytes.
func boundProcess(process string) string {
	if len(process) > localapi.ProcessMax {
		return ""
	}
	return process
}

// processWindow returns the window of harness that process runs, revoked or
// not, and nil when no held window's last start named process. The harness
// process of a window lives through a clear and a resume, so of several
// windows the one that started last is the one it runs.
//
// This picks the session a call is recorded, limited and revoked under. It
// is no access check, because any process of the person can name any of their
// windows anyway.
func (a *account) processWindow(harness, process string) *heldSession {
	if process == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var own *heldSession
	for k, hs := range a.sessions {
		if k.name == harness && hs.process == process && (own == nil || hs.boundAt.After(own.boundAt)) {
			own = hs
		}
	}
	return own
}

// errWindowIdle answers what the bridge sends by itself (Caller.Periodic) when
// its window has no usable session. Such a window is one that nobody uses, and
// a renewal would start a session for it every time, also after a revoke it
// did not hear of.
var errWindowIdle = errors.New("the window is idle, so nothing is renewed for a request that no call asked for")

// processSession is session for a caller c that named no window but the
// harness h, with own as the window its process runs. It goes on as if h had
// named that window, which renews a lapsed one and refuses a revoked one. A
// start does no more than that, because only the window's own session start
// may bring back what was revoked. What the bridge sends by itself uses the
// session as it is.
func (s *credStore) processSession(ctx context.Context, a *account, c Caller, h localapi.Harness, own *heldSession, start bool) (Session, error) {
	before := a.copyOf(own)
	h.Session = before.Harness.Session
	if c.Periodic && a.revocation(own) == "" {
		ses, usable := a.usable(own, s.now())
		if !usable {
			return Session{}, errWindowIdle
		}
		ses.ByProcess, ses.Periodic, ses.CallerVersion = true, true, h.Version
		return ses, nil
	}
	if start {
		if err := s.startLapsed(ctx, a, own); err != nil {
			return Session{}, err
		}
	}
	ses, err := s.lookup(ctx, a, h, true, false, origin{})
	ses.ByProcess, ses.CallerVersion = true, h.Version
	ses.Reused = start && err == nil && ses.ID == before.ID
	return ses, err
}

// startLapsed renews own when it lapsed, and returns the refusal of a start
// whose renewal failed, so that the bridge does not go on with a session that
// is over. One that strazad did not answer has the status 503, after which the
// bridge waits and tries again. A refusal of strazad keeps its own.
func (s *credStore) startLapsed(ctx context.Context, a *account, own *heldSession) error {
	if s.now().Before(a.copyOf(own).ExpiresAt) {
		return nil
	}
	err := s.tryRenew(ctx, a, own, false)
	if err == nil || a.revocation(own) != "" {
		return nil // the lookup answers for a revoked one
	}
	refusal := checkinRefusal(a.copyOf(own).ServerURL, err)
	var refused *Refused
	if unreached(err) && errors.As(refusal, &refused) {
		refused.Status = http.StatusServiceUnavailable
	}
	return refusal
}

// unreached reports whether err, a failed renewal, says that strazad is away
// or not ready, so that a later try can succeed: no answer at all, or a 502, a
// 503, a 504 or an agentguard.ProxyError, which a proxy gives in any text while
// strazad restarts, and strazad itself with a 503 while its database is out of
// reach. A 408 or a 429 with no reason comes from a proxy too.
func unreached(err error) bool {
	var status *agentguard.StatusError
	if !errors.As(err, &status) {
		return unanswered(err)
	}
	switch status.Status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return status.Msg == fmt.Sprintf("HTTP %d", status.Status)
	}
	return agentguard.ProxyError(status.Status)
}

// bindProcess keeps process on hs, the window h that a session start at asked
// reused, and counts that start as the last one of process. It saves only what
// changes the answer of processWindow, so a loop of starts of one window costs
// no save.
func (s *credStore) bindProcess(a *account, hs *heldSession, h localapi.Harness, process string, asked time.Time) {
	if h.Session == "" {
		return // the nameless session, or a window its caller did not name
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if hs.process == process && !a.boundSince(hs) {
		return
	}
	was := hs.process
	hs.process, hs.boundAt = process, asked
	if was != process {
		// A window whose file named no process may still run in the one it had.
		hs.byName = hs.byName && was == ""
		a.dropTools(was)
	}
	s.saveSessions(a)
}

// boundSince reports whether the process of hs started another window after
// hs. The caller holds a.mu.
func (a *account) boundSince(hs *heldSession) bool {
	for _, other := range a.sessions {
		if other.process == hs.process && hs.process != "" && other.boundAt.After(hs.boundAt) {
			return true
		}
	}
	return false
}
