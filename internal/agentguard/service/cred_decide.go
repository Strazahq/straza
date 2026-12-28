package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/trace"
	"github.com/strazahq/straza/internal/policy"
)

// busyRetries is how many more times Decide asks after a 429, which
// strazad answers while its memory budget for requests in flight is full,
// and busyWaitMax bounds each wait before it asks again. Three quick asks
// and two waits take about 4 seconds, inside onlineBudget, whose deadline
// cuts a slower run short.
const (
	busyRetries = 2
	busyWaitMax = 2 * time.Second
)

// Decide asks strazad's /v1/decide for ses. A 401 means the server
// verified nothing beyond the token, as after a restart, so the session is
// renewed once, through a refresh that keeps the session id and its
// pending approval exemptions, or a re-acquire when the token itself is
// refused, and the decide is asked again. A 429 judged nothing about the
// session, so it renews nothing: Decide waits and asks again, at most
// busyRetries times, and returns the last 429 when ctx ends during a wait.
// input rides beside the event on every ask.
func (s *credStore) Decide(ctx context.Context, ses Session, ev policy.Event, agentType, agentID string, input *localapi.ToolInput) (DecideOutcome, error) {
	a, hs, err := s.held(ses)
	if err != nil {
		return DecideOutcome{}, err
	}
	_, api, err := a.ready()
	if err != nil {
		return DecideOutcome{}, err
	}
	call := trace.CallFrom(ctx)
	if call == nil {
		call = &trace.Call{}
		ctx = trace.WithCall(ctx, call)
	}
	var out DecideOutcome
	for busy := 0; ; {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		out.Answer, err = api.Decide(dctx, a.tokenOf(hs), ev, agentType, agentID, input)
		cancel()
		var refuse *agentguard.StatusError
		// Only a case that continues asks again. Every other way out of
		// the switch, an answer included, ends the asks with err.
		switch {
		case !errors.As(err, &refuse):
		case refuse.Status == http.StatusUnauthorized && !out.Bounced:
			out.Bounced = true
			if hs, err = s.bounce(ctx, a, ses, hs, err); err == nil {
				continue
			}
		case refuse.Status == http.StatusTooManyRequests && busy < busyRetries:
			busy++
			if busyWait(ctx, refuse.RetryAfter) {
				continue
			}
		}
		break
	}
	out.Status, out.Correlation = call.Get()
	return out, err
}

// busyWait waits after, a 429's Retry-After, or busyWaitMax when after
// is 0 or longer, and reports false when ctx ends first.
func busyWait(ctx context.Context, after time.Duration) bool {
	if after <= 0 || after > busyWaitMax {
		after = busyWaitMax
	}
	t := time.NewTimer(after)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// bounce renews hs after the decide 401 cause. It returns nil when hs holds
// a fresh token. A refresh refused other than with 401 and a re-acquire the
// server refused return their own error. A re-acquire that failed on this
// machine returns cause, because the server's refusal is what stopped the
// decision. A lapsed window re-acquires with no refresh, and that
// re-acquire follows cause too. For a caller that named no window, hs may be
// a window it must not renew, and the session that takes its place comes
// back, or cause when there is none.
func (s *credStore) bounce(ctx context.Context, a *account, ses Session, hs *heldSession, cause error) (*heldSession, error) {
	bctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if !a.renews(ses, hs) {
		a.reject(hs, a.tokenOf(hs))
		if next, err := s.replacement(bctx, a, ses); err == nil {
			return next, nil
		}
		return hs, cause
	}
	if err := hs.lock.lock(bctx); err != nil {
		return hs, cause
	}
	defer hs.lock.unlock()
	lapsed := s.now().Sub(a.copyOf(hs).ExpiresAt) > refreshRefusedAfter
	reacquired, err := s.renewNow(bctx, a, hs)
	reacquired = reacquired || lapsed
	class, detail := renewalClass(reacquired, err)
	s.recordRenewal(a, hs, class, detail)
	var refuse *agentguard.StatusError
	switch {
	case err == nil:
		return hs, nil
	case !reacquired || errors.As(err, &refuse):
		return hs, err
	}
	return hs, cause
}

// replacement returns the session that takes the place of the window ses
// names, which ses's caller did not name and which is not usable any more.
func (s *credStore) replacement(ctx context.Context, a *account, ses Session) (*heldSession, error) {
	next, err := s.lookup(ctx, a, ses.caller(), false, false, origin{})
	if err != nil {
		return nil, err
	}
	next.Nameless, next.CallerVersion = true, ses.CallerVersion
	_, hs, err := s.held(next)
	return hs, err
}

// renews reports whether a call on ses may renew hs: a caller that named no
// window never renews a window.
func (a *account) renews(ses Session, hs *heldSession) bool {
	return !ses.Nameless || a.copyOf(hs).Harness.Session == ""
}

// Transport sends a request for ses to strazad with the session token and
// a fresh proof, renewing the token first when it is near expiry.
func (s *credStore) Transport(ses Session) http.RoundTripper {
	return sessionTransport{s: s, ses: ses}
}

// sessionTransport is the RoundTripper Transport returns.
type sessionTransport struct {
	s   *credStore
	ses Session
}

// sentToken is the session token a request went out with, the held session it
// was taken from and when it expires.
type sentToken struct {
	hs    *heldSession
	token string
	until time.Time
}

// RoundTrip sends req under the session's token with a proof from the
// enrollment's key. A 401 that is not the nonce challenge renews the
// session once, through a refresh or a re-acquire, and the request is sent
// once more with the new token when its body can be sent again. A 401 that
// comes back after a renewal carries localapi.HeaderRenewed. Any other
// answer, a 403 included, comes back as it is. A caller that named no window
// moves to the session that takes a window's place instead of renewing it,
// and what the bridge sends by itself renews nothing.
func (t sessionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, _, err := t.trip(req)
	return resp, err
}

// trip is RoundTrip, and also returns the token the answer was given to.
func (t sessionTransport) trip(req *http.Request) (*http.Response, sentToken, error) {
	a, hs, err := t.s.held(t.ses)
	if err == nil {
		hs, err = t.current(req.Context(), a, hs)
	}
	var getBody func() (io.ReadCloser, error)
	var once io.ReadCloser
	if err == nil {
		getBody, once, err = replayable(req)
	} else if req.Body != nil {
		_ = req.Body.Close()
	}
	if err != nil {
		return nil, sentToken{}, err
	}
	resp, sent, err := t.send(req, a, hs, getBody, once)
	if err != nil || t.ses.Periodic || !tokenRefused(resp) {
		return resp, sent, err
	}
	refused := t.s.now()
	if a.renews(t.ses, hs) {
		// Also for a body that cannot be sent again, so the caller's own
		// repeat goes out under a new token.
		t.s.renew(req.Context(), a, hs, true)
		if getBody == nil {
			if a.mintedSince(hs, refused) {
				resp.Header.Set(localapi.HeaderRenewed, localapi.RenewedSince)
			}
			return resp, sent, nil
		}
	} else {
		a.reject(hs, sent.token)
		if getBody == nil {
			return resp, sent, nil
		}
		switch hs, err = t.s.replacement(req.Context(), a, t.ses); {
		case errors.As(err, new(*standInError)):
			return resp, sent, nil
		case err != nil:
			_ = resp.Body.Close()
			return nil, sentToken{}, err
		}
	}
	if a.tokenOf(hs) == sent.token {
		return resp, sent, nil
	}
	discard(resp)
	minted := a.mintedSince(hs, refused)
	if resp, sent, err = t.send(req, a, hs, getBody, nil); err == nil && minted && tokenRefused(resp) {
		resp.Header.Set(localapi.HeaderRenewed, localapi.RenewedRefused)
	}
	return resp, sent, err
}

// mintedSince reports whether this service got hs's token at at or later.
func (a *account) mintedSince(hs *heldSession, at time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !hs.minted.Before(at)
}

// tokenRefused reports whether resp is a 401 that refuses the session token,
// and not one that asks for a fresh nonce.
func tokenRefused(resp *http.Response) bool {
	return resp.StatusCode == http.StatusUnauthorized && !nonceChallenge(resp)
}

// discard reads the rest of resp's body, up to a bound, and closes it, so its
// connection can carry the next request.
func discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// current returns the session of a that a request of t goes out on: hs,
// which t's caller was given, renewed when it is near expiry, or the
// replacement of a window that caller did not name and that is not usable any
// more. What the bridge sends by itself goes out on hs as it is.
func (t sessionTransport) current(ctx context.Context, a *account, hs *heldSession) (*heldSession, error) {
	if t.ses.Periodic {
		_, _, err := a.ready()
		return hs, err
	}
	if a.renews(t.ses, hs) {
		t.s.renew(ctx, a, hs, false)
	} else if _, usable := a.usable(hs, t.s.now()); !usable {
		next, err := t.s.replacement(ctx, a, t.ses)
		var dial *net.OpError
		switch {
		case errors.As(err, &dial) && dial.Op == "dial":
			return nil, err // the proxy words a server out of reach
		case err != nil:
			return nil, checkinRefusal(t.ses.ServerURL, err)
		}
		hs = next
	}
	_, _, err := a.ready()
	return hs, err
}

// send sends one copy of req under hs's current token and returns the
// token it used.
func (t sessionTransport) send(req *http.Request, a *account, hs *heldSession, getBody func() (io.ReadCloser, error), once io.ReadCloser) (*http.Response, sentToken, error) {
	a.mu.Lock()
	sent, revoked := sentToken{hs, hs.token, hs.s.ExpiresAt}, hs.revoked
	a.mu.Unlock()
	if sent.token == "" {
		if once != nil {
			_ = once.Close()
		}
		return nil, sent, revokedRefusal(revoked, t.ses.caller(), t.ses.ByProcess)
	}
	resp, err := a.sendUnder(req, sent.token, getBody, once)
	if err == nil {
		resp.Header.Del(localapi.HeaderRenewed) // the service's own mark, which trip sets
	}
	return resp, sent, err
}

// sendUnder sends one copy of req under token with a fresh proof. The body
// comes from getBody, or from once for a body that cannot be sent twice.
func (a *account) sendUnder(req *http.Request, token string, getBody func() (io.ReadCloser, error), once io.ReadCloser) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.Body, out.GetBody = once, getBody
	if getBody != nil {
		body, err := getBody()
		if err != nil {
			return nil, err
		}
		out.Body = body
	}
	out.Header.Del("Cookie")
	out.Header.Set("Authorization", "DPoP "+token)
	a.mu.Lock()
	proofs := a.proofs
	a.mu.Unlock()
	return proofs.RoundTrip(out)
}
