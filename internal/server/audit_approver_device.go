package server

import (
	"context"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// The straza.audit.admin actions of a new approver device that waits to be
// allowed (spec/events revision 93). approver.enroll, approver.revoke and
// enroll-token.refused live beside the records they had before.
const (
	actionApproverAllow         = "approver.allow"
	actionApproverEnrollRefused = "approver.enroll.refused"
	actionApproverRevokeRefused = "approver.revoke.refused"
	actionApproverConfirmLost   = "approver.confirm-lost"
)

// The reasons of these records, and of the straza.audit.authn login failure
// of a device that waits.
const (
	waitingPlaceReason       = "another device waits to be allowed"
	endedPlaceReason         = "a device that was denied or cancelled holds the waiting place"
	approverAllowedReason    = "allowed on the person's phone"
	approverDeniedReason     = "denied on the person's phone"
	approverCancelled        = "the waiting device was cancelled before it was allowed"
	approverNotAllowedInTime = "the device was not allowed within 15 minutes"
	approverLastPhoneGone    = "the person's last phone that can confirm a device was removed"
	phoneRemovalReason       = "a phone is removed only on the phone or by an admin"
	approverPendingReason    = "the approver device waits to be allowed"
	confirmLostReason        = "the phone reports an app that cannot confirm a device"
)

// heldPlaceReason is the reason of a refusal because the person's waiting
// place is held, by a device that waits or by one that was denied or
// cancelled.
func heldPlaceReason(holderEnded bool) string {
	if holderEnded {
		return endedPlaceReason
	}
	return waitingPlaceReason
}

// auditApproverEnrollRefused chains the approver.enroll.refused record of
// an enrollment that found the waiting place held. The actor is the person
// whose code it was, as on approver.enroll, and the code is never named.
func (a *App) auditApproverEnrollRefused(ctx context.Context, wait *approval.DeviceWaitingError, platform string) {
	ctx = withActor(ctx, auditActor{Name: wait.Username, ID: wait.UserID, Via: actorViaEnrollToken})
	a.emitIdentityAudit(ctx, map[string]any{
		"action": actionApproverEnrollRefused, "user": wait.UserID, "username": wait.Username,
		"platform": platform, "name": wait.Name, "reason": heldPlaceReason(wait.Ended),
	})
}

// auditMintWaiting chains the enroll-token.refused record of a mint that
// found the waiting place of u held, under the person in ctx.
func (a *App) auditMintWaiting(ctx context.Context, u store.User, holderEnded bool) {
	a.emitIdentityAudit(ctx, map[string]any{
		"action": actionEnrollTokenRefused, "target": u.ID, "user": u.ID, "username": u.Username,
		"reason": heldPlaceReason(holderEnded),
	})
}

// deviceEvents are recs in their envelopes, for the transaction that makes
// the change they record, so that a change of an approver device never
// stands without them.
func (a *App) deviceEvents(ctx context.Context, recs ...record) ([]store.OutboxEvent, error) {
	events := make([]store.OutboxEvent, len(recs))
	for i, rec := range recs {
		ev, err := a.cloudEvent(ctx, rec.subject, rec.data)
		if err != nil {
			return nil, err
		}
		events[i] = ev
	}
	return events, nil
}

// enrollEvents is the approver.enroll record of the device that the enroll
// route stores. The actor is the person whose enroll token was consumed,
// with actorVia enroll-token. The record names the device, its platform,
// its name, and its state with the reason of it, never the device key or
// the enroll token.
func (a *App) enrollEvents(ctx context.Context, res approval.EnrollResult, platform string) ([]store.OutboxEvent, error) {
	return a.deviceEvents(withActor(ctx, auditActor{Name: res.Username, ID: res.UserID, Via: actorViaEnrollToken}),
		record{"straza.audit.admin", map[string]any{
			"action": actionApproverEnroll, "target": res.DeviceID, "user": res.UserID, "username": res.Username,
			"device": res.DeviceID, "platform": platform, "name": res.Name, "state": res.State, "reason": res.Reason,
		}})
}

// deviceVerdictEvents are the announcement and the approver.allow record of
// a phone's answer to a new device. The record names both devices and the
// fingerprint the phone signed, which no other record carries.
func (a *App) deviceVerdictEvents(ctx context.Context, ans approval.DeviceAnswer, verdict, username string) ([]store.OutboxEvent, error) {
	dev, reason := ans.Device, approverAllowedReason
	change := map[string]any{"action": "approver-device-allowed", "device": dev.ID, "user": dev.UserID}
	if verdict == approval.VerdictDeny {
		reason = approverDeniedReason
		change["action"], change["via"] = "approver-device-revoked", "denied"
	}
	data := map[string]any{
		"action": actionApproverAllow, "target": dev.ID, "device": dev.ID, "user": dev.UserID,
		"platform": dev.Platform, "name": dev.Name, "fingerprint": "sha256:" + ans.Fingerprint,
		"by": ans.By.ID, "byName": ans.By.Name, "decision": verdict, "reason": reason,
	}
	if username != "" {
		data["username"] = username
	}
	return a.deviceEvents(withActor(ctx, auditActor{Name: username, ID: dev.UserID, Via: actorViaApproverToken}),
		record{"straza.identity.updated", change}, record{"straza.audit.admin", data})
}

// confirmLostEvents is the approver.confirm-lost record of the phone dev of
// username, whose app reported the build build where it reported a build
// that can confirm a device before. The next device of the person may then
// approve without a confirmation, so the change is on the chain.
func (a *App) confirmLostEvents(ctx context.Context, dev store.ApproverDevice, build int, username string) ([]store.OutboxEvent, error) {
	return a.deviceEvents(withActor(ctx, auditActor{Name: username, ID: dev.UserID, Via: actorViaApproverToken}),
		record{"straza.audit.admin", map[string]any{
			"action": actionApproverConfirmLost, "target": dev.ID, "device": dev.ID, "user": dev.UserID, "username": username,
			"platform": dev.Platform, "name": dev.Name, "previousAppBuild": dev.AppBuild, "appBuild": build,
			"reason": confirmLostReason,
		}})
}

// auditPhoneRemovalRefused chains the approver.revoke.refused record of a
// phone that its person tried to remove on the self-service page, under the
// person in ctx, whose name username is.
func (a *App) auditPhoneRemovalRefused(ctx context.Context, dev store.ApproverDevice, username string) {
	a.emitIdentityAudit(ctx, map[string]any{
		"action": actionApproverRevokeRefused, "target": dev.ID, "device": dev.ID, "user": dev.UserID, "username": username,
		"via": "self", "reason": phoneRemovalReason,
	})
}
