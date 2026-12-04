package server

import (
	"context"
	"errors"
	"fmt"

	"github.com/strazahq/straza/internal/store"
)

// scimDeactivate is the SCIM Deactivate seam. It writes the disabled status
// with the user's revocation row and straza.revocation.user event in one
// transaction, then runs the rest of the kill switch and removes the user's
// grants, key and devices, also after a write whose answer was lost when
// updateUserFields shows that it committed. A refused write leaves the
// status active, so the identity manager's next reconciliation sends the
// deactivation again. Until then this server refuses the user, because the
// identity manager asked for that and the refusal needs no database.
func (a *App) scimDeactivate(ctx context.Context, userID, reason string) (store.User, error) {
	u, err := a.deactivateUser(ctx, userID, reason, store.RevocationOriginSCIM)
	if err == nil {
		// The status committed, so the answer is a success. A removal that
		// failed runs again at the revive, and stops it if it fails again.
		_ = a.deprovisionLeaver(ctx, u, reason)
	}
	return u, err
}

// deprovisionLeaver removes what the user u, whom an identity manager
// deactivated, could still sign in or decide with once a revive hands the
// row on: an agent's assertion key and the approver devices, through the
// functions the admin user delete uses, and the machine devices, through
// the admin device revoke. Each removal writes the record its admin lane
// writes, with reason. It runs on afterCommit's context, so the request's
// end does not stop it. It is also the SCIM Deprovision seam: it answers,
// and logs, an error when u still holds any of them afterwards or a read
// cannot tell, which stops a revive.
func (a *App) deprovisionLeaver(ctx context.Context, u store.User, reason string) error {
	ctx, cancel := afterCommit(ctx)
	defer cancel()
	a.deprovisionNHIKey(ctx, u.ID, reason)
	a.deprovisionApproverDevices(ctx, u.ID, u.Username, reason)
	a.deprovisionMachineDevices(ctx, u.ID, reason)
	if err := a.leaverHolds(ctx, u.ID); err != nil {
		a.reqlog(ctx).Error("deprovision: the user still holds a key or a device after the removal, so a SCIM revive of the user is refused until a removal succeeds",
			"user", u.ID, "reason", reason, "err", err)
		return err
	}
	return nil
}

// leaverHolds answers what the user userID still holds of an agent key, an
// approver device and a machine device, or the error of a read that could
// not tell, and nil when the user holds none.
func (a *App) leaverHolds(ctx context.Context, userID string) error {
	switch _, err := a.store.Settings().Get(ctx, nhiKeyPrefix+userID); {
	case err == nil:
		return errors.New("the agent key is still registered")
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	phones, err := a.store.Approvers().ListDevices(ctx, userID)
	if err == nil && len(phones) > 0 {
		err = fmt.Errorf("%d approver devices are still enrolled", len(phones))
	}
	if err != nil {
		return err
	}
	machines, err := a.store.Devices().ListByUser(ctx, userID)
	if err == nil && len(machines) > 0 {
		err = fmt.Errorf("%d machine devices are still enrolled", len(machines))
	}
	return err
}

// deprovisionMachineDevices revokes every machine device of the user
// userID as the admin device revoke does, the row, its revocation row and
// event, the denylist entry and the push, and chains one straza.audit.admin
// device.revoke record per device with reason. A device already gone was
// revoked by its own lane and is skipped. A failed list or revoke is logged
// and skipped, never returned.
func (a *App) deprovisionMachineDevices(ctx context.Context, userID, reason string) {
	devs, err := a.store.Devices().ListByUser(ctx, userID)
	if err != nil {
		a.log.Error("deprovision: device list failed", "user", userID, "reason", reason, "err", err)
		return
	}
	for _, d := range devs {
		err := a.revokeDeviceOn(ctx, nil, d, reason, "revoked-admin")
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			a.log.Error("deprovision: device revoke failed", "user", userID, "reason", reason, "device", d.ID, "err", err)
			continue
		}
		a.emitIdentityAudit(ctx, map[string]any{
			"action": actionDeviceRevoke, "target": d.ID, "device": d.ID, "user": userID, "reason": reason,
		})
	}
}
