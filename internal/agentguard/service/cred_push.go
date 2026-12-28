package service

import (
	"bufio"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/dpop"
	"github.com/strazahq/straza/internal/sameorigin"
)

// pushHeaderTimeout bounds the wait for a push stream's answer headers.
const pushHeaderTimeout = 15 * time.Second

// What stream answers beside an HTTP status: pushRevoked for a delivered
// revocation, and pushInFront for a 403 of something in front of strazad.
const (
	pushRevoked = -1
	pushInFront = -2
)

// pushInFrontEvery is how often the service log says at most that something in
// front of strazad refuses the push streams of a user.
const pushInFrontEvery = 10 * time.Minute

func (hs *heldSession) pushState() string {
	hs.pushMu.Lock()
	defer hs.pushMu.Unlock()
	if hs.push == "" {
		return localapi.PushOff
	}
	return hs.push
}

// setPush records the stream state of the stream whose context is ctx. A
// stream another one replaced records nothing.
func (hs *heldSession) setPush(ctx context.Context, state string) {
	hs.pushMu.Lock()
	defer hs.pushMu.Unlock()
	if ctx.Err() == nil {
		hs.push = state
	}
}

// stopPush ends hs's push stream.
func (hs *heldSession) stopPush() {
	hs.pushMu.Lock()
	defer hs.pushMu.Unlock()
	if hs.cancelPush != nil {
		hs.cancelPush()
		hs.cancelPush = nil
	}
	hs.push = localapi.PushOff
}

// startPush runs one /v1/push stream for hs's current server session,
// ending the one it had. The stream is proven once at connect.
func (s *credStore) startPush(a *account, hs *heldSession) {
	ctx, cancel := context.WithCancel(s.ctx)
	hs.pushMu.Lock()
	if hs.cancelPush != nil {
		hs.cancelPush()
	}
	hs.cancelPush, hs.push = cancel, localapi.PushConnecting
	hs.pushMu.Unlock()
	go s.pushLoop(ctx, a, hs, a.copyOf(hs).ID)
}

// pushToken returns hs's token while hs still holds the server session id
// and that session is neither revoked nor past its time.
func (s *credStore) pushToken(a *account, hs *heldSession, id string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	live := hs.s.ID == id && hs.revoked == "" && hs.token != "" && s.now().Before(hs.s.ExpiresAt)
	return hs.token, live
}

// pushLoop keeps hs's stream for the server session id open until ctx ends,
// the session is revoked, re-acquired or has lapsed, or the server has no
// push lane. The stream is an accelerator: a refresh near expiry catches a
// revocation it missed, and the next audit upload a lock of the user or the
// device (drainOnce).
func (s *credStore) pushLoop(ctx context.Context, a *account, hs *heldSession, id string) {
	failed := 0
	for ctx.Err() == nil {
		token, live := s.pushToken(a, hs, id)
		if !live {
			break
		}
		status, connected := s.stream(ctx, a, hs, id, token)
		if _, live := s.pushToken(a, hs, id); !live {
			break
		}
		switch {
		case ctx.Err() != nil, status == pushRevoked:
			return
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
			s.log.Info("the server has no push lane, so a revocation of this session reaches it at its next renewal, and a lock of its user or device with the next audit upload", "uid", a.uid)
			hs.setPush(ctx, localapi.PushOff)
			return
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			// strazad refuses the stream of a revoked session, user or
			// device, and a revocation published while the stream was down
			// is never sent as an event. So the session is renewed at once,
			// and the renewal's own 401 and 403 rules decide.
			rctx, cancel := context.WithTimeout(s.ctx, requestTimeout)
			s.renew(rctx, a, hs, true)
			cancel()
		case status == pushInFront:
			s.repeats.warn(s.log, pushInFrontEvery, "push "+a.uid, "something in front of strazad refused the push stream, "+
				"so a revocation of a session here reaches it at its next renewal, and a lock of its user or device with the next audit upload. "+
				"Let GET /v1/push through to strazad", "uid", a.uid, "status", http.StatusForbidden)
		}
		if connected {
			failed = 0
		} else {
			failed++
		}
		hs.setPush(ctx, localapi.PushConnecting)
		select {
		case <-ctx.Done():
			return
		case <-time.After(pushWait(failed, s.pushSpread)):
		}
	}
	hs.setPush(ctx, localapi.PushOff)
}

// pushWait returns how long the service waits before it opens a push stream
// again after failed connects in a row: 2 seconds after the first, doubled
// up to 20, and a random time up to spread on top. A restart of strazad or a
// network break ends the streams of every machine in the same second, and
// the random part keeps them from all coming back in the same second too.
func pushWait(failed int, spread time.Duration) time.Duration {
	var least time.Duration
	if failed > 0 {
		least = min(time.Second<<min(failed, 5), 20*time.Second)
	}
	return least + rand.N(spread) // #nosec G404 -- spreads load, not a security boundary
}

// stream opens one push connection under token and handles its events
// until the server ends it, the session lapses or no line arrives for
// pushSilence, as on a connection that died without a reset. It returns the
// HTTP status, 0 for a transport error, pushRevoked or pushInFront, and
// whether the server's ready event arrived.
func (s *credStore) stream(ctx context.Context, a *account, hs *heldSession, id, token string) (int, bool) {
	rec, _, err := a.ready()
	if err != nil {
		return 0, false
	}
	a.mu.Lock()
	proofs := a.proofs
	a.mu.Unlock()
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, strings.TrimRight(rec.ServerURL, "/")+"/v1/push", nil)
	if err != nil {
		return 0, false
	}
	req.Header.Set("Authorization", dpop.Scheme+" "+token)
	req.Header.Set("Accept", "text/event-stream")
	timer := time.AfterFunc(pushHeaderTimeout, cancel)
	defer timer.Stop()
	resp, err := (&http.Client{Transport: proofs, CheckRedirect: sameorigin.CheckCredentialed}).Do(req)
	if err != nil {
		return 0, false
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		// The timer still runs, so it bounds the body too.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if !strazadForbids(answer{status: resp.StatusCode, body: body}.refusal("/v1/push")) {
			return pushInFront, false
		}
		return resp.StatusCode, false
	default:
		return resp.StatusCode, false
	}
	timer.Stop()
	go func() {
		t := time.NewTicker(s.pushCheck)
		defer t.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-t.C:
				if _, live := s.pushToken(a, hs, id); !live {
					cancel()
					return
				}
			}
		}
	}()
	silence := time.AfterFunc(s.pushSilence, func() {
		s.log.Info("the push stream went silent, so it is opened again", "uid", a.uid, "session", id)
		cancel()
	})
	defer silence.Stop()
	connected, event := false, ""
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		silence.Reset(s.pushSilence)
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if line != "" {
			continue
		}
		switch event {
		case "ready":
			connected = true
			hs.setPush(ctx, localapi.PushConnected)
		case "revocation":
			s.revoke(a, hs, id, "kill-switch push from the server")
			return pushRevoked, true
		case "policy", "roles":
			// Neither event carries anything this service trusts. Each
			// says that the server now answers a renewal differently.
			seen := hs.renewals.started.Load()
			go func() {
				pctx, pcancel := context.WithTimeout(s.ctx, requestTimeout)
				defer pcancel()
				s.renewAfter(pctx, a, hs, seen)
			}()
		}
		event = ""
	}
	return 0, connected
}

// revoke marks hs revoked for reason when it still holds the server
// session id, drops its token, saves the mark and ends its stream. A revoke
// heard again keeps the time of the first, so it does not end a session that
// started since. The service keeps running, and the window's next session
// start checks in again. The mark is written even while the service stops,
// because it only narrows access and a revocation lost there would let the
// window run on.
func (s *credStore) revoke(a *account, hs *heldSession, id, reason string) {
	a.mu.Lock()
	if hs.s.ID != id {
		a.mu.Unlock()
		return
	}
	if hs.revoked == "" {
		hs.revokedAt = a.stamp(s.now())
	}
	hs.revoked, hs.token = reason, ""
	s.writeSessions(a)
	a.mu.Unlock()
	hs.stopPush()
	s.log.Warn("the server revoked a session, so its window is denied until it starts again", "uid", a.uid, "session", id)
}
