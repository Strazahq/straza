package server

import (
	"context"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// rebuildMemory is how long this server remembers, by the token's id, that
// a rebuild for a token produced no hit. That token gets no rebuild in that
// time, and neither does any token of a session that holds
// rebuildMissesPerSession such misses, so a session costs at most
// rebuildMissesPerSession rebuilds from the store per server in that time,
// each token once. A drop of the session's entry, as a role change this
// server hears makes, forgets the misses of its tokens.
const rebuildMemory = 5 * time.Second

// rebuildMissesPerSession is how many misses younger than rebuildMemory one
// session may hold on this server. A token of a session that holds this
// many gets no rebuild and the check-in-again 401, until one of them is
// older than rebuildMemory or a drop forgets them.
const rebuildMissesPerSession = 4

// rebuildBound is the longest a rebuild runs. It runs on a context the
// request's client does not end, so this bound is what ends it on a store
// that stops answering.
const rebuildBound = 10 * time.Second

// rebuildMemoryCap bounds the misses remembered, one for each token, of
// whichever sessions. At the cap, remembering one more first forgets the
// misses older than rebuildMemory, and every miss when none is that old.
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

// rebuildMiss is a rebuild for one token that produced no hit: when it
// ended, why, and whether a 401 that followed logged it.
type rebuildMiss struct {
	at     time.Time
	reason string
	logged bool
}

// subjectFor answers the cache entry of the session claims names, as
// forToken does. When this server holds no live entry of the token's roles
// for the session, as after a restart, on a replica that never saw its
// check-in, or when the entry and the token straddle a role change, it
// rebuilds the entry from the store once, as a refresh check-in of the
// session would, and reads the cache again. A live entry of the token's
// roles that differs from it in the Entra agent id is no miss, and the
// answer is false with no store read. The rebuild writes no answer, record
// or event of its own, mints nothing and touches no session row, so a
// refusal or a store outage in it reads as a miss and the client's check-in
// gets the precise answer. It runs on a context the request's client does
// not end, bounded by rebuildBound, so a client that leaves stops neither
// the rebuild other requests wait for nor the config catch-up it may run.
func (a *App) subjectFor(ctx context.Context, claims authn.Claims) (cachedSubject, bool) {
	if e, ok := a.subjects.forToken(claims); ok {
		return e, true
	}
	a.rebuildFor(ctx, claims)
	return a.subjects.forToken(claims)
}

// subjectNow answers the entry this server holds for the session claims
// names, whatever roles and Entra agent id the token carries, because a
// change since the token was minted gives the session another entry. When
// this server holds no live entry it rebuilds one from the store once, as
// subjectFor does, and reads the cache again. A token whose time has passed
// always forces the rebuild, because no new request passes on it and the
// store may have ended its session since the entry was cached.
func (a *App) subjectNow(ctx context.Context, claims authn.Claims) (cachedSubject, bool) {
	if !a.subjects.now().Before(claims.Expiry) {
		a.subjects.drop(claims.Session)
	} else if e, ok := a.subjects.lookup(claims.Session); ok {
		return e, true
	}
	a.rebuildFor(ctx, claims)
	return a.subjects.lookup(claims.Session)
}

// rebuildFor rebuilds the entry of the session claims names from the store,
// under the limits of rebuildOnce, for subjectFor and subjectNow.
func (a *App) rebuildFor(ctx context.Context, claims authn.Claims) {
	a.subjects.rebuildOnce(ctx, claims, func() string {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rebuildBound)
		defer cancel()
		return a.rebuildSubject(rctx, claims)
	})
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
			no = a.attestationRefusal(door, ses.AttestationLevel, false)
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
	a.relistOnChange(u.ID, ses.ID, settled, false, false)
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
// the session and the lane, once per remembered miss of its token. A token
// whose Entra agent id alone differs from the entry this server holds
// leaves no line, as no rebuild ran for it.
func (a *App) refuseNoSubject(w http.ResponseWriter, r *http.Request, claims authn.Claims, lane string) {
	if reason, ok := a.subjects.missToLog(claims.Session, claims.JTI); ok {
		a.reqlog(r.Context()).Info(noSubjectLogMsg, "session", claims.Session, "lane", lane, "reason", reason)
	}
	apiError(w, http.StatusUnauthorized, sessionStateExpiredMsg)
}

// rebuildOnce runs rebuild for the session claims names unless the cache
// holds a live entry for it of the token's roles hash, a miss of the token,
// by its id, within rebuildMemory, or rebuildMissesPerSession misses of the
// session within it, counted after the session's older misses are
// forgotten. One rebuild runs per session at a time: a caller that finds
// one in flight waits for it, or for its own ctx, and runs none, and then
// reads what it cached. rebuild answers "" for a hit and the reason
// otherwise, which is remembered for the token. The cache's lock is not
// held while rebuild runs.
func (c *subjectCache) rebuildOnce(ctx context.Context, claims authn.Claims, rebuild func() string) {
	sessionID, tokenID := claims.Session, claims.JTI
	c.mu.Lock()
	if e, ok := c.m[sessionID]; ok && c.live(e) && e.rolesHash == claims.RolesHash {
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
	now := c.now()
	for tok, m := range c.misses[sessionID] {
		if now.Sub(m.at) >= rebuildMemory {
			c.forgetMissLocked(sessionID, tok)
		}
	}
	if _, ok := c.misses[sessionID][tokenID]; ok || len(c.misses[sessionID]) >= rebuildMissesPerSession {
		c.mu.Unlock()
		return
	}
	done := make(chan struct{})
	c.rebuilding[sessionID] = done
	c.mu.Unlock()
	var reason string
	defer func() {
		c.mu.Lock()
		delete(c.rebuilding, sessionID)
		if reason != "" {
			c.rememberMissLocked(sessionID, tokenID, reason)
		}
		c.mu.Unlock()
		close(done)
	}()
	reason = rebuild()
}

// rememberMissLocked remembers that a rebuild for the token tokenID of the
// session produced no hit, for reason, under the bound of rebuildMemoryCap.
// The caller holds c.mu.
func (c *subjectCache) rememberMissLocked(sessionID, tokenID, reason string) {
	now := c.now()
	if c.missCount >= rebuildMemoryCap {
		for id, byToken := range c.misses {
			for tok, m := range byToken {
				if now.Sub(m.at) >= rebuildMemory {
					c.forgetMissLocked(id, tok)
				}
			}
		}
		if c.missCount >= rebuildMemoryCap {
			clear(c.misses)
			c.missCount = 0
		}
	}
	if c.misses[sessionID] == nil {
		c.misses[sessionID] = map[string]rebuildMiss{}
	}
	if _, ok := c.misses[sessionID][tokenID]; !ok {
		c.missCount++
	}
	c.misses[sessionID][tokenID] = rebuildMiss{at: now, reason: reason}
}

// forgetMissLocked forgets the miss of the token tokenID of the session,
// and the session's key with its last miss. The caller holds c.mu.
func (c *subjectCache) forgetMissLocked(sessionID, tokenID string) {
	byToken := c.misses[sessionID]
	if _, ok := byToken[tokenID]; !ok {
		return
	}
	delete(byToken, tokenID)
	c.missCount--
	if len(byToken) == 0 {
		delete(c.misses, sessionID)
	}
}

// forgetSessionMissesLocked forgets the misses of every token of the
// session. The caller holds c.mu.
func (c *subjectCache) forgetSessionMissesLocked(sessionID string) {
	c.missCount -= len(c.misses[sessionID])
	delete(c.misses, sessionID)
}

// missReason answers the reason of the miss of the token tokenID of the
// session within rebuildMemory, "" for none.
func (c *subjectCache) missReason(sessionID, tokenID string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m, ok := c.misses[sessionID][tokenID]
	if !ok || c.now().Sub(m.at) >= rebuildMemory {
		return ""
	}
	return m.reason
}

// missToLog answers the reason of the miss of the token tokenID of the
// session within rebuildMemory the first time it is asked for, and marks it
// logged.
func (c *subjectCache) missToLog(sessionID, tokenID string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.misses[sessionID][tokenID]
	if !ok || m.logged || c.now().Sub(m.at) >= rebuildMemory {
		return "", false
	}
	m.logged = true
	c.misses[sessionID][tokenID] = m
	return m.reason, true
}
