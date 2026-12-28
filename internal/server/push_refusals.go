package server

import (
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/strazahq/straza/internal/authn"
)

// pushRefusedLog is the Info line of one refused live connection, and
// pushRefusedMoreLog the one of a minute that refused more of them than get
// a line.
const (
	pushRefusedLog     = "strazad refused a client's live connection"
	pushRefusedMoreLog = "strazad refused more live connections of clients in the last minute, and only the first 20 got a line of their own"
)

// pushRefusalLines is how many refusals of one minute get a line of their
// own, which pushRefusedMoreLog names.
const pushRefusalLines = 20

// pushRefusals writes the refused live connections to the log. An outage that
// outlasts the session tokens turns a whole fleet away at once, so it writes
// a bounded number of lines a minute and counts the others.
type pushRefusals struct {
	log   *slog.Logger
	now   func() time.Time
	after func(time.Duration, func()) // time.AfterFunc, which a test replaces

	// mu guards the start of the running minute, its lines and the refusals
	// in it that got none.
	mu    sync.Mutex
	since time.Time
	lines int
	more  int
}

func newPushRefusals(log *slog.Logger) *pushRefusals {
	return &pushRefusals{log: log, now: time.Now, after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

// refuse writes the line of one refusal to log, the request's logger, with
// what of user, session and device claims names, or counts it. reason is
// fixed words, so a line never holds a byte of the token.
func (p *pushRefusals) refuse(log *slog.Logger, reason string, claims authn.Claims) {
	own, more := p.take()
	p.logMore(more)
	if !own {
		return
	}
	attrs := []any{"reason", reason}
	for _, a := range [][2]string{{"user", claims.Subject}, {"session", claims.Session}, {"device", claims.Device}} {
		if a[1] != "" {
			attrs = append(attrs, a[0], a[1])
		}
	}
	log.Info(pushRefusedLog, attrs...)
}

// take reports whether a refusal gets a line of its own. The first refusal
// after a minute starts the next one and takes the count of the old one with
// it. The first refusal without a line arms the flush of its minute, so the
// count is written when no other refusal follows.
func (p *pushRefusals) take() (own bool, more int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if now.Sub(p.since) >= time.Minute {
		more = p.more
		p.since, p.lines, p.more = now, 0, 0
	}
	if p.lines < pushRefusalLines {
		p.lines++
		return true, more
	}
	p.more++
	if p.more == 1 {
		p.after(p.since.Add(time.Minute).Sub(now), p.flush)
	}
	return false, more
}

// flush writes the count of a minute that is over. A flush that finds a
// younger minute leaves its count to the flush of that one.
func (p *pushRefusals) flush() {
	p.mu.Lock()
	more := 0
	if p.now().Sub(p.since) >= time.Minute {
		more, p.more = p.more, 0
	}
	p.mu.Unlock()
	p.logMore(more)
}

func (p *pushRefusals) logMore(n int) {
	if n > 0 {
		p.log.Info(pushRefusedMoreLog, "count", n)
	}
}

// pushRejection answers why the push route rejects the session token raw, for
// the log, with the claims it can stand by. err is what its check answered,
// and nil when claims name no session.
func pushRejection(raw string, claims authn.Claims, err error) (string, authn.Claims) {
	switch {
	case raw == "":
		return "session token rejected: the request carried none", claims
	case errors.Is(err, jwt.TokenExpiredError()):
		// jwt.Parse verifies the signature before the expiry, so this server
		// signed the token and its claims are true.
		if tok, err := jwt.ParseInsecure([]byte(raw)); err == nil {
			claims.Subject, _ = tok.Subject()
			_ = tok.Get("ses", &claims.Session)
			_ = tok.Get("dev", &claims.Device)
		}
		return "session token rejected: it has expired", claims
	case err != nil:
		return "session token rejected: it does not verify", claims
	}
	return "session token rejected: it names no session", claims
}
