package server

import (
	"context"
	"errors"

	"github.com/strazahq/straza/internal/store"
)

// deprovisionApproverDevices deletes every approver device of a user that
// an admin deleted or an identity manager deactivated, emits one
// straza.identity.updated per device, the event the admin device revoke
// writes, with the reason, and chains one straza.audit.admin record
// approver.revoke per device that names the device and the user. A failed
// list or delete is logged and skipped, never returned: the user row is
// already deleted or disabled, so requireApprover refuses the user before
// the device matters. A device already gone was revoked by its own lane and
// is skipped. The caller passes a context that a client disconnect cannot
// cancel.
func (a *App) deprovisionApproverDevices(ctx context.Context, userID, username, reason string) {
	if userID == "" {
		return // ListDevices reads an empty id as every user's devices
	}
	devs, err := a.store.Approvers().ListDevices(ctx, userID)
	if err != nil {
		a.log.Error("deprovision: approver device list failed", "user", userID, "reason", reason, "err", err)
		return
	}
	for _, d := range devs {
		err := a.store.Approvers().DeleteDevice(ctx, d.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			a.log.Error("deprovision: approver device delete failed", "user", userID, "reason", reason, "device", d.ID, "err", err)
			continue
		}
		a.emitEventCtx(ctx, "straza.identity.updated", map[string]any{
			"action": "approver-device-revoked", "device": d.ID, "user": userID,
			"via": "admin", "reason": reason,
		})
		a.auditApproverRevoke(ctx, d.ID, userID, username, reason)
	}
}

// actionApproverRevoke is the straza.audit.admin action of an approver
// device that was removed: by its owner, by an admin, by a user delete or by
// a SCIM deactivation or revive.
const actionApproverRevoke = "approver.revoke"

// The reasons of the approver.revoke record of a device that its owner or
// an admin removed by hand.
const (
	approverRemovedByPerson = "removed by the person"
	approverRemovedByAdmin  = "removed by an admin"
)

// actorViaApproverToken is the actorVia of the approver.revoke record of a
// device that removed itself with its own approver token, the one
// credential that route presents.
const actorViaApproverToken = "approver-token"

// auditApproverRevoke chains the approver.revoke record of one approver
// device that was deleted, under the actor ctx holds. It names the device
// as target and device, and the owner as user and username when the caller
// read them, so an empty userID or username leaves that field out rather
// than make it up.
func (a *App) auditApproverRevoke(ctx context.Context, deviceID, userID, username, reason string) {
	data := map[string]any{"action": actionApproverRevoke, "target": deviceID, "device": deviceID, "reason": reason}
	if userID != "" {
		data["user"] = userID
	}
	if username != "" {
		data["username"] = username
	}
	a.emitIdentityAudit(ctx, data)
}
