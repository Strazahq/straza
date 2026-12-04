package server

import (
	"context"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// rebuildMemory is how long a rebuild of a session's subject that produced
// no hit is remembered on this server, so a valid token of a session that
// cannot be rebuilt costs at most one rebuild per server in that time.
const rebuildMemory = 5 * time.Second

// rebuildBound is the longest a rebuild runs. It runs on a context the
// request's client does not end, so this bound is what ends it on a store
// that stops answering.
const rebuildBound = 10 * time.Second

// rebuildMemoryCap bounds the sessions whose miss is remembered. At the
// cap, remembering one more first forgets the misses older than
// rebuildMemory, and every miss when none is that old.
const rebuildMemoryCap = 10000

// noSubjectLogMsg is the Info line of a request answered 401 because this
// server holds no subject for its session's token.
const noSubjectLogMsg = "a request got 401 because this server holds no subject for its session and could not rebuild one " +
	"from the store. The client checks in again by itself. The reason field says what the rebuild found"

// The reasons a rebuild gives that are not a check-in gate's own.
const (
	reasonStoreOutage  = "store outage"
	reasonRolesFailed  = "role resolution failed"
	reasonRolesDiffer  = "roles hash differs from the token"
	reasonEntraDiffers = "Entra agent id differs from the token"
)

// rebuildMiss is a rebuild that produced no hit: when it ended, why, and
// whether a 401 that followed logged it.
type rebuildMiss struct {
	at     time.Time
	reason string
	logged bool
}

// subjectFor answers the cache entry of the session claims names, as
// forToken does. When this server holds no live entry for the session, as
// after a restart or on a replica that never saw its check-in, it rebuilds
// the entry from the store once, as a refresh check-in of the session
// would, and reads the cache again. A live entry that does not match the
// token is no miss: the token is stale, and the answer is false with no
// store read. The rebuild writes no answer, record or event of its own,
// mints nothing and touches no session row, so a refusal or a store outage
// in it reads as a miss and the client's check-in gets the precise answer.
// It runs on a context the request's client does not end, bounded by
// rebuildBound, so a client that leaves stops neither the rebuild other
// requests wait for nor the config catch-up it may run.
func (a *App) subjectFor(ctx context.Context, claims authn.Claims) (cachedSubject, bool) {
	if e, ok := a.subjects.forToken(claims); ok {
		return e, true
	}
	a.subjects.rebuildOnce(ctx, claims.Session, func() string {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rebuildBound)
		defer cancel()
		return a.rebuildSubject(rctx, claims)
	})
	return a.subjects.forToken(claims)
}

// rebuildSubject runs what a refresh check-in of the session claims names
// runs before it mints: the same gates on the session, its user and its
// device, then settleSession with the attestation level and the harness of
// the session row. It answers "" when the entry it cached serves claims,
// else the reason it did not. A rebuild that ctx ended, which only its
// bound does, is a store outage.
func (a *App) rebuildSubject(ctx context.Context, claims authn.Claims) string {
	u, ses, no := a.sessionStanding(ctx, claims, claims.Harness)
	if no.code == 0 {
		// The row's harness name stands in for the name a refresh request
		// declares, which the strazactl gate judges, since a rebuild has no
		// request body. sessionStanding has refused that name on the row.
		door := sessionDoor{via: "session-token", label: claims.Harness, declared: ses.HarnessName, harness: ses.HarnessName,
			u: u, sessionID: ses.ID, deviceID: ses.DeviceID, cnf: claims.CNF}
		if no = a.doorRefusal(ctx, door); no.code == 0 {
			no = a.attestationRefusal(door, ses.AttestationLevel)
		}
	}
	if no.code != 0 {
		if ctx.Err() != nil || store.IsUnavailable(no.err) {
			return reasonStoreOutage
		}
		return no.rec.Reason
	}
	settled, refusal, err := a.settleSession(ctx, ses.ID, u, ses.AttestationLevel, ses.HarnessName, ses.HarnessVersion)
	if refusal != "" || err != nil {
		if ctx.Err() != nil || store.IsUnavailable(err) {
			return reasonStoreOutage
		}
		return reasonRolesFailed
	}
	a.relistOnChange(ses.ID, settled)
	ids := make([]string, len(settled.roles))
	for i, role := range settled.roles {
		ids[i] = role.ID
	}
	switch {
	case authn.RolesHash(ids) != claims.RolesHash:
		return reasonRolesDiffer
	case u.EntraAgentID != claims.EntraAgentID:
		return reasonEntraDiffers
	}
	return ""
}

// refuseNoSubject answers the check-in-again 401 to a request whose session
// has no subject on this server for its token, and logs why at Info with
// the session and the lane, once per remembered miss, so at most once per
// session in rebuildMemory. A stale token whose session this server holds
// leaves no line, as no rebuild ran for it.
func (a *App) refuseNoSubject(w http.ResponseWriter, r *http.Request, claims authn.Claims, lane string) {
	if reason, ok := a.subjects.missToLog(claims.Session); ok {
		a.reqlog(r.Context()).Info(noSubjectLogMsg, "session", claims.Session, "lane", lane, "reason", reason)
	}
	apiError(w, http.StatusUnauthorized, sessionStateExpiredMsg)
}

// rebuildOnce runs rebuild for the session unless the cache holds a live
// entry for it or a miss of it within rebuildMemory. One rebuild runs per
// session at a time: a caller that finds one in flight waits for it, or
// for its own ctx, and runs none, and then reads what it cached. rebuild
// answers "" for a hit and the reason otherwise, which is remembered. The
// cache's lock is not held while rebuild runs.
func (c *subjectCache) rebuildOnce(ctx context.Context, sessionID string, rebuild func() string) {
	c.mu.Lock()
	if e, ok := c.m[sessionID]; ok && c.live(e) {
		c.mu.Unlock()
		return
	}
	if done, ok := c.rebuilding[sessionID]; ok {
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	if m, ok := c.misses[sessionID]; ok {
		if c.now().Sub(m.at) < rebuildMemory {
			c.mu.Unlock()
			return
		}
		delete(c.misses, sessionID)
	}
	done := make(chan struct{})
	c.rebuilding[sessionID] = done
	c.mu.Unlock()
	var reason string
	defer func() {
		c.mu.Lock()
		delete(c.rebuilding, sessionID)
		if reason != "" {
			c.rememberMissLocked(sessionID, reason)
		}
		c.mu.Unlock()
		close(done)
	}()
	reason = rebuild()
}

// rememberMissLocked remembers that a rebuild of the session produced no
// hit, for reason, under the bound of rebuildMemoryCap. The caller holds
// c.mu.
func (c *subjectCache) rememberMissLocked(sessionID, reason string) {
	now := c.now()
	if len(c.misses) >= rebuildMemoryCap {
		for id, m := range c.misses {
			if now.Sub(m.at) >= rebuildMemory {
				delete(c.misses, id)
			}
		}
		if len(c.misses) >= rebuildMemoryCap {
			clear(c.misses)
		}
	}
	c.misses[sessionID] = rebuildMiss{at: now, reason: reason}
}

// missToLog answers the reason of the session's miss within rebuildMemory
// the first time it is asked for, and marks it logged.
func (c *subjectCache) missToLog(sessionID string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.misses[sessionID]
	if !ok || m.logged || c.now().Sub(m.at) >= rebuildMemory {
		return "", false
	}
	m.logged = true
	c.misses[sessionID] = m
	return m.reason, true
}
