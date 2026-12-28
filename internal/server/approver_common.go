package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// Machine-readable 401 codes for the approver surface. The mobile app branches
// on these before touching its hardware key: token_expired ⇒ attempt a
// device-key-signed refresh (KEEP the key); device_revoked ⇒ the device was
// retired, DESTROY the key; the rest ⇒ the credential is unusable and a refresh
// cannot fix it. Without this signal the app treats every 401 as revocation and
// self-destructs its key at natural expiry.
const (
	codeMissingToken  = "missing_token"
	codeTokenExpired  = "token_expired"
	codeTokenInvalid  = "token_invalid"
	codeDeviceRevoked = "device_revoked"
	codeUserInactive  = "user_inactive"
)

// codeInvalidCursor is the 400 classifier on the history feed when the opaque
// pagination cursor fails to decode or carries an unknown version. Unlike the
// 401 codes above it is NOT an auth failure: the app drops the cursor and
// re-fetches from the top; the hardware key is untouched (mirrors the tool
// catalog's fail-closed "re-issue from the start").
const codeInvalidCursor = "invalid_cursor"

// Decide-path outcome codes. The verification family is deliberately COARSE:
// codeChallengeRejected is the SINGLE code for every unverifiable decide, so a
// stale or skewed timestamp, a bad or unparseable device key, a bad signature,
// and a missing, expired or replayed challenge all collapse into it. Per-cause
// codes would hand an attacker a signature oracle telling a forger WHY a
// forgery failed. The app reads challenge_rejected as one instruction, re-fetch
// a fresh challenge and retry the decision, and NEVER destroys its hardware key
// on it; device_revoked stays the only decide-path key-destroy signal.
//
// codeNotAuthorized is the 403 classifier: the bound user may not decide THIS
// record (a fresh approve-role check found none, ErrNotApprover, or four-eyes
// bars self-approval, ErrSelfApproval). It is an authorization outcome, not a
// credential fault: token and key stay valid, so the app shows "you can't
// approve this" and leaves the key untouched.
const (
	codeChallengeRejected = "challenge_rejected"
	codeNotAuthorized     = "not_authorized"
)

// apiErrorCode writes the approver-scoped error envelope {"error":…,"code":…}.
// It is deliberately separate from the shared apiError (api_identity.go), whose
// {"error":…} shape every other surface depends on; only the approver 401s and
// refresh failures carry the extra machine-readable code.
func apiErrorCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// failCode is apiErrorCode for 5xx answers: the same coded
// envelope plus correlation_id, and exactly one Error record carrying the
// id (middleware.go logFailure). The app's classifier keys on `code`, which
// is untouched; `correlation_id` is NOT the approval `request_id`.
func (a *App) failCode(w http.ResponseWriter, r *http.Request, status int, code, msg string, err error) {
	a.logFailure(r, strconv.Itoa(status), msg, err, "code", code)
	a.countHTTPError(r, strconv.Itoa(status))
	writeJSON(w, status, map[string]string{"error": msg, "code": code, correlationKey: reqID(r.Context())})
}

// answerApproverStoreFailure answers a failed store step of the approver
// surface that is no revocation: 503 service_unavailable with Retry-After
// for an outage, and 500 service_unavailable for any other failure, such as
// a schema error while a migration runs. Both carry loginOutageBody, the
// cause goes to the log, and the app keeps its key, which device_revoked or
// a 404 on the refresh challenge would make it destroy.
func (a *App) answerApproverStoreFailure(w http.ResponseWriter, r *http.Request, lane string, err error) {
	if a.answerOutageCode(w, r, lane, err) {
		return
	}
	a.failCode(w, r, http.StatusInternalServerError, codeServiceUnavailable, loginOutageBody, fmt.Errorf("%s: %w", lane, err))
}

// The mobile approver surface. Every handler is a thin HTTP shell over the
// internal/approval service; the crypto, eligibility, and store logic live
// there. Enrolment is unauthenticated (the one-time enroll token IS the
// credential); every other approver route requires a use=approver device token
// (requireApprover); a session/login/device/connect token is refused.
// A device that waits to be allowed on another phone of its person reaches
// only the routes of requireApprover, and one that stopped waiting none.

// requireApprover authenticates a mobile approver device token and hands the
// handler the (deviceID, userID) it binds. Verification is row-backed: the
// device row must still exist (deleting it revokes the device) and the bound
// user must be active AND off the in-memory revocation denylist (the
// admin/external kill switch never touches users.status, so the status check
// alone would leave a locked user's phone deciding approvals), and the token
// must be the one the row names, when the row names one, or the replaced
// token the row names, until the device first uses the current one. Fail
// closed on anything else. It serves the routes that a device which waits
// to be allowed and an outdated app may still call: the push routes and the
// removal of itself. requireCurrentApp refuses both.
func (a *App) requireApprover(next func(w http.ResponseWriter, r *http.Request, deviceID, userID string)) http.HandlerFunc {
	return a.approverGate(next, false)
}

// approverGate is requireApprover, and requireCurrentApp when queue is set.
// With queue set, a device that is no phone also needs its person's session
// (browserSignedIn), which is judged before anything is written for the
// device. Every request of an allowed device that passes the token, device,
// user, current-token and session checks records the app version and build it
// reports. The state is judged before that, on the row the gate has read, so
// a device that waits writes nothing to its row but the time of its first
// call.
func (a *App) approverGate(next func(w http.ResponseWriter, r *http.Request, deviceID, userID string), queue bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw := bearerToken(r)
		if raw == "" {
			apiErrorCode(w, http.StatusUnauthorized, codeMissingToken, "missing bearer token")
			return
		}
		claims, err := a.tokens.VerifyApproverToken(raw)
		if err != nil {
			apiErrorCode(w, http.StatusUnauthorized, approverVerifyErrorCode(err), "approver token rejected")
			return
		}
		dev, err := a.store.Approvers().GetDevice(r.Context(), claims.Device)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.answerApproverStoreFailure(w, r, "approver auth", err)
			return
		}
		if err != nil || dev.UserID != claims.Subject {
			// The device row is the credential; its absence is revocation.
			apiErrorCode(w, http.StatusUnauthorized, codeDeviceRevoked, "approver device revoked. Re-enroll")
			return
		}
		u, err := a.store.Users().GetByID(r.Context(), claims.Subject)
		if err != nil && a.answerOutageCode(w, r, "approver auth", err) {
			return
		}
		if err != nil || u.Status != store.UserActive || a.denylist.userBlocked(claims.Subject) {
			a.auditApproverInactive(r, u, claims, err)
			apiErrorCode(w, http.StatusUnauthorized, codeUserInactive, "user is not active")
			return
		}
		if dev.TokenID != "" && dev.TokenID != claims.JTI && (dev.PrevTokenID == "" || dev.PrevTokenID != claims.JTI) {
			// A newer token of the device replaced this one, which is not
			// the replaced token the row keeps. token_expired makes the app
			// renew with its key and keep it. A row that names no token
			// accepts any, until its next refresh records one.
			a.auditApproverSuperseded(r, u, claims)
			apiErrorCode(w, http.StatusUnauthorized, codeTokenExpired, approverSupersededMsg)
			return
		}
		standing := approval.DeviceStanding(dev, time.Now())
		waits := errors.Is(standing, approval.ErrDevicePending)
		if standing != nil && !waits {
			// The device stopped waiting without being allowed. Its row is
			// about to go, and its key opens nothing.
			apiErrorCode(w, http.StatusUnauthorized, codeDeviceRevoked, "approver device revoked. Re-enroll")
			return
		}
		if queue && !a.browserSignedIn(w, r, dev, u, claims) {
			return
		}
		dev = a.markSeen(r.Context(), dev)
		if waits && queue {
			a.refusePendingDevice(w, r, dev, u, claims)
			return
		}
		version, build := approverAppHeaders(r)
		if !waits {
			a.recordDeviceApp(r.Context(), dev, u.Username, version, build)
		}
		if queue && approverAppOutdated(dev.Platform, build) {
			a.refuseOutdatedApp(w, r, u, claims)
			return
		}
		if dev.PrevTokenID != "" && dev.TokenID == claims.JTI {
			// The device holds its current token, so the grace of the one
			// it replaced ends. It is written once per renewal.
			if err := a.store.Approvers().ClearDevicePrevToken(r.Context(), dev.ID, dev.TokenID); err != nil {
				a.log.Warn(approverGraceNotEndedLog, "user", claims.Subject, "device", dev.ID, "err", err)
			}
		}
		if !waits {
			// A device that waits keeps its mark, or a push route it
			// registers between two polls would let each poll write again.
			a.approverRefused.Delete(claims.Device)
		}
		next(w, r.WithContext(context.WithValue(r.Context(), approverTokenKey{}, claims.JTI)), dev.ID, claims.Subject)
	}
}

// approverVerifyErrorCode classifies a VerifyApproverToken failure as
// token_expired vs token_invalid. The jwx expiry sentinel propagates through
// VerifyApproverToken's %w wrap (pinned empirically by
// TestApproverTokenExpiredSentinelProbe), so a plain errors.Is is authoritative
// and no unverified re-parse is needed. The distinction is the whole point of the
// codes: token_expired routes the app to a key-preserving refresh, everything
// else (bad signature, wrong purpose, malformed) to token_invalid.
func approverVerifyErrorCode(err error) string {
	if errors.Is(err, jwt.TokenExpiredError()) {
		return codeTokenExpired
	}
	return codeTokenInvalid
}
