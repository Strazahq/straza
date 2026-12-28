package server

import (
	"context"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// approverTokenVia names the credential of the signed phone lane in a
// straza.audit.authn record: the approver token minted from the device key.
const approverTokenVia = "approver-token"

// approverSupersededMsg is requireApprover's 401 token_expired answer to an
// approver token that a newer token of its device replaced, and
// approverSupersededReason the reason of its straza.audit.authn record.
const (
	approverSupersededMsg = "This approver token was replaced by a newer one for the same device, so strazad no longer accepts it. " +
		"Use the newer token, or renew with the device key at POST /v1/approver/refresh."
	approverSupersededReason = "the approver token was replaced by a newer one"
)

// approverTokenUnrecordedMsg is the 500 of a refresh whose new token's id
// strazad could not record while the store answers.
const approverTokenUnrecordedMsg = "strazad could not record the renewed approver token, so it handed none out, " +
	"and the device's token is as it was before this renewal. Renew again in a minute. " +
	"If it fails again, an administrator finds the cause in the strazad log under the correlation id of this answer."

// approverGraceNotEndedLog is the Warn line of a request with the current
// approver token whose end of the replaced token's grace was not written.
const approverGraceNotEndedLog = "approver auth: the end of the replaced approver token's grace could not be written, " +
	"so that token is still accepted. No action is needed. The device's next request with its current token writes it."

// approverTokenKey carries the id of the approver token that the gate
// accepted, which a decision that renews records as the token it holds.
type approverTokenKey struct{}

// issueApproverToken mints the approver token of deviceID for userID and
// records its id on the device row, which makes it the device's current
// token. heldID, the bearer of a decision, must be the current token, or the
// row names none, and it then becomes the replaced one. Otherwise the write
// answers store.ErrTokenNotCurrent. Without heldID, at enroll and refresh, the
// current token becomes the replaced one unless a replaced token is
// recorded, which stays. requireApprover accepts the replaced token until
// the device first uses the current one. A failed mint answers "" and the
// error. A failed write of the id answers the token and the write's error,
// so that enroll can still hand the token out, and refresh and decide can
// hold it back.
func (a *App) issueApproverToken(ctx context.Context, userID, deviceID, heldID string) (token string, ttl time.Duration, err error) {
	ttl = authn.DefaultApproverTokenTTL
	token, err = a.tokens.MintApproverToken(userID, deviceID, ttl)
	if err != nil {
		return "", 0, err
	}
	// The mint does not answer the token's id, so the verify reads it. The
	// key that signed is always in the verify set.
	claims, err := a.tokens.VerifyApproverToken(token)
	if err != nil {
		return "", 0, err
	}
	return token, ttl, a.store.Approvers().SetDeviceTokenID(ctx, deviceID, claims.JTI, heldID)
}

// approverRefusal is the value of App.approverRefused, which is keyed by the
// device: the id of the approver token whose refusal is on the chain, empty
// for a device that waits to be allowed, and the reason of that refusal.
type approverRefusal struct{ jti, reason string }

// auditApproverInactive writes the straza.audit.authn login failure of
// requireApprover's user_inactive refusal. The reason comes from the same
// checks that refuse, in the login lanes' words: a user row that is gone or
// not active is "user is disabled", the lock denylist "user is locked". u is
// zero when the row could not be read, and the record then names the userId
// only.
func (a *App) auditApproverInactive(r *http.Request, u store.User, c authn.ApproverClaims, readErr error) {
	reason := "user is locked"
	if readErr != nil || u.Status != store.UserActive {
		reason = "user is disabled"
	}
	a.auditApproverRefusal(r, c, codeUserInactive, authnFields{Via: approverTokenVia, User: u.Username, UserID: c.Subject, Reason: reason})
}

// auditApproverRefusal writes the straza.audit.authn login failure f of a
// refusal that the phone repeats at each poll, named by its code. Each
// replica marks, per device, the token and reason it last recorded, and
// marks before the write, so refusals that arrive together write one
// record, and a token refused again for the same reason writes none. A
// device that waits to be allowed is marked without its token, because it
// may renew as often as it likes and its wait is one refusal. A
// failed write puts the previous mark back unless another refusal moved it
// since, so the next refusal writes the record. A request that the gate
// accepts removes the device's mark, so the next refusal writes again. The
// write outlives the request and gets emitEventCtx's one retry, each try
// waiting at most auditInsertTimeout, because the refusal has already
// happened when the phone's connection drops. A write lost after the retry
// is not counted as a lost record, because the next refused request writes
// it.
func (a *App) auditApproverRefusal(r *http.Request, c authn.ApproverClaims, code string, f authnFields) {
	mark := approverRefusal{jti: c.JTI, reason: f.Reason}
	if code == codeDevicePending {
		mark.jti = ""
	}
	prev, seen := a.approverRefused.Swap(c.Device, mark)
	if seen && prev == mark {
		return
	}
	if !a.writeApproverRefusal(r, c, code, f) {
		if seen {
			a.approverRefused.CompareAndSwap(c.Device, mark, prev)
		} else {
			a.approverRefused.CompareAndDelete(c.Device, mark)
		}
	}
}

// writeApproverRefusal writes the login failure f of a refusal named by its
// code and reports whether it is in the outbox, which the caller's mark
// needs to know and emitEventCtx does not say. A failure is logged.
func (a *App) writeApproverRefusal(r *http.Request, c authn.ApproverClaims, code string, f authnFields) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), auditInsertTimeout)
	defer cancel()
	ev, err := a.cloudEvent(ctx, "straza.audit.authn", authnPayload("login", "failure", f, r))
	if err == nil {
		err = a.insertRecord(ctx, ev)
	}
	if err != nil {
		a.log.Error("approver auth: the "+code+" refusal record could not be written; the next refused request writes it",
			"user", c.Subject, "device", c.Device, "err", err)
	}
	return err == nil
}

// auditApproverSuperseded writes the straza.audit.authn login failure of
// requireApprover's refusal of a replaced approver token, naming the device.
// A copied token that polls writes one record: each replica marks, per
// device, the last replaced token it records, and marks it before the write,
// so refusals that arrive together write one record. A failed write puts the
// previous mark back unless another token moved it since, so the next
// refusal writes the record. The mark holds one token per device, so two
// replaced tokens of one device used in turn write a record each time. The
// write is bounded and retried as auditApproverInactive's is.
func (a *App) auditApproverSuperseded(r *http.Request, u store.User, c authn.ApproverClaims) {
	prev, seen := a.approverSuperseded.Swap(c.Device, c.JTI)
	if seen && prev == c.JTI {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), auditInsertTimeout)
	defer cancel()
	f := authnFields{Via: approverTokenVia, User: u.Username, UserID: c.Subject, Device: c.Device, Reason: approverSupersededReason}
	ev, err := a.cloudEvent(ctx, "straza.audit.authn", authnPayload("login", "failure", f, r))
	if err == nil {
		err = a.insertRecord(ctx, ev)
	}
	if err != nil {
		if seen {
			a.approverSuperseded.CompareAndSwap(c.Device, c.JTI, prev)
		} else {
			a.approverSuperseded.CompareAndDelete(c.Device, c.JTI)
		}
		a.log.Error("approver auth: the record of a replaced approver token could not be written; the next refusal of that token writes it",
			"user", c.Subject, "device", c.Device, "err", err)
	}
}

// auditApproverNonPerson writes the straza.audit.authn login failure of a
// signed decision refused because its user is not a person, naming the
// request it tried to decide. Each decision spends its own single-use
// challenge, so the record is written once per decision. u is zero when the
// row could not be read, and the record then names the userId only.
func (a *App) auditApproverNonPerson(r *http.Request, u store.User, userID, approvalID string) {
	a.emitAuthnLogin(r, "failure", authnFields{Via: approverTokenVia, User: u.Username, UserID: userID,
		ApprovalID: approvalID, Reason: "only a person can decide a request"})
}
