package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// refreshSession is the session-token lane of check-in: the daemon's refresh
// of a live session. It verifies the token in memory and judges the session
// with judgeSession. On a refusal it answers the request itself and reports
// false. On true the caller mints from the returned row, whose device
// binding, attestation level and harness name are authoritative, so no
// refresh payload can change the minted claims. A key-bound token needs a
// proof from its key. The claims come back for the caller, which mints with
// their cnf and compares their roles hash with the roles it settles.
func (a *App) refreshSession(w http.ResponseWriter, r *http.Request, req checkinRequest) (store.User, store.Session, authn.Claims, bool) {
	claims, err := a.verifySessionToken(w, r, req.SessionToken, "")
	if errors.Is(err, errAnswered) {
		return store.User{}, store.Session{}, authn.Claims{}, false
	}
	if err != nil {
		a.emitAuthnLogin(r, "failure", authnFields{Via: "session-token",
			Harness: harnessLabel(req.Harness), Reason: "session token rejected"})
		apiError(w, http.StatusUnauthorized, "session token rejected: re-enroll or restart the session")
		return store.User{}, store.Session{}, authn.Claims{}, false
	}
	u, ses, ok := a.judgeSession(w, r, claims, "session refresh", harnessLabel(req.Harness))
	return u, ses, claims, ok
}

// unreadSessionUserMsg is the 403 of a session whose user row could not be
// read while the store answers: the refusal fails closed and says so.
const unreadSessionUserMsg = "Straza could not read your user record, so it refuses the request. " +
	"Try again, and check the strazad log if it keeps failing."

// judgeSession judges a verified session token the same way on the refresh,
// the admin plane and the decide routes. It consults the denylist before
// any store read (the push-fed kill switch bites first, as on the
// device-token lane), then checks the session row and its user, so a
// disabled or deleted user and a lock are refused on the next request even
// when the session row stayed active. A session strazactl checked in is
// refused with 403, because strazactl no longer signs in. lane names the
// caller in the outage log and harness is the label the refusal record
// carries. On a refusal it writes one login failure record, answers the
// request itself and reports false. A store outage answers 503 and writes no
// record.
func (a *App) judgeSession(w http.ResponseWriter, r *http.Request, claims authn.Claims, lane, harness string) (store.User, store.Session, bool) {
	u, ses, no := a.sessionStanding(r.Context(), claims, harness)
	if no.code != 0 {
		a.answerGate(w, r, lane, no)
		return store.User{}, store.Session{}, false
	}
	return u, ses, true
}

// sessionStanding is the judgment of judgeSession without its answer: it
// answers the session's user and row, or the refusal with the record it
// writes, harness being the label that record carries. A store error rides
// on the refusal, so a store blip is answered as an outage and not as a
// dead session, which the daemon would drop.
func (a *App) sessionStanding(ctx context.Context, claims authn.Claims, harness string) (store.User, store.Session, gateRefusal) {
	rec := authnFields{Via: "session-token", UserID: claims.Subject, Session: claims.Session, Harness: harness}
	inactive := gateRefused(http.StatusUnauthorized, "session is no longer active", rec, "session is no longer active")
	// A user or device revoke judges the identity: 403, terminal for the
	// client. A session revoke is a stand-down: 401, and a fresh session
	// starts with no human action. The Straza background service starts the
	// kit's sessions again through the key lane.
	if a.denylist.userBlocked(claims.Subject) || a.denylist.deviceBlocked(claims.Device) {
		return store.User{}, store.Session{}, gateRefused(http.StatusForbidden, revokedIdentityMsg, rec, "device or user revoked")
	}
	if a.denylist.blocked(claims) {
		return store.User{}, store.Session{}, inactive
	}
	ses, err := a.store.Sessions().GetByID(ctx, claims.Session)
	if err != nil || ses.Status != store.SessionActive {
		inactive.err = err
		return store.User{}, store.Session{}, inactive
	}
	rec.UserID, rec.Session = ses.UserID, ses.ID
	if ses.HarnessName == strazactlHarness {
		return store.User{}, store.Session{}, gateRefused(http.StatusForbidden, strazactlSignInMsg, rec, strazactlSignInReason)
	}
	u, err := a.store.Users().GetByID(ctx, ses.UserID)
	no := gateRefused(http.StatusForbidden, disabledUserMsg, rec, "user is disabled")
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		no = gateRefused(http.StatusForbidden, unreadSessionUserMsg, rec, "user record could not be read")
	}
	if err != nil || u.Status != store.UserActive {
		no.err = err
		return store.User{}, store.Session{}, no
	}
	return u, ses, gateRefusal{}
}
