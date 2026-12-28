package server

import (
	"context"
	"errors"
	"fmt"

	"github.com/strazahq/straza/internal/secrets"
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
		// failed runs again at the next deactivation and at the revive, and
		// stops the revive if it fails again.
		_ = a.deprovisionLeaver(ctx, u, reason)
	}
	return u, err
}

// scimDeprovision is the SCIM Deprovision seam. From the user u who was
// already not active it removes what scimDeactivate removes, the password,
// the grants, the key and the devices, each with its record and only when u
// still holds it, and it answers what deprovisionLeaver answers.
func (a *App) scimDeprovision(ctx context.Context, u store.User, reason string) (store.User, error) {
	u, cleared := a.deprovisionInactive(ctx, u, reason)
	if cleared {
		a.auditUserUpdate(ctx, u, []string{"password"})
	}
	return u, a.deprovisionLeaver(ctx, u, reason)
}

// deprovisionGrants removes every own row of a user who is leaving, OAuth
// grants and pasted tokens, and writes one straza.audit.admin record and one
// event per row, the row's kind on the record. It serves a deactivation by
// an identity source, because that is deprovisioning and a later revive or
// enable must not return with the old grants attached, and the admin API
// user delete, which ends the identity. An admin disable and a lock are
// reversible and leave the rows alone. The change it follows has committed,
// so the request's end stops nothing of it: the delete is one statement
// under afterCommit's bound, and the one load after it has the broker's own.
// A failed delete is logged, never returned, because the kill switch already
// ran and the caller must see success for it, and it may have landed, so the
// credentials are loaded again. A delete that landed and was not loaded is
// recorded like any other.
func (a *App) deprovisionGrants(ctx context.Context, userID, reason string) {
	wctx, cancel := afterCommit(ctx)
	rows, err := a.broker.DeleteUserRows(wctx, userID)
	cancel()
	switch {
	case errors.Is(err, secrets.ErrNotLoaded):
		a.log.Warn(credentialNotLoaded, "user", userID, "reason", reason, "err", err)
		a.retryCredentialLoad()
	case err != nil:
		a.log.Error("deprovision: grant delete failed", "user", userID, "reason", reason, "err", err)
		a.retryCredentialLoad()
		return
	}
	names := make([]string, len(rows))
	nctx, cancel := afterCommit(ctx)
	for i, row := range rows {
		names[i] = row.AppID
		if ap, err := a.store.Apps().GetByID(nctx, row.AppID); err == nil {
			names[i] = ap.Name
		}
	}
	cancel()
	for i, row := range rows {
		a.emitEventCtx(ctx, "straza.audit.admin", map[string]any{
			"action": "apps.grant.remove", "app": names[i], "user": userID,
			"credentialId": row.ID, "kind": row.Kind, "reason": reason,
		})
		a.grantChanged(ctx, names[i])
	}
}

// deprovisionInactive removes what the deactivation of every identity source
// removes, the local password and the own rows, from the user u who was
// already not active when it came, for example because an admin disabled u
// first. It answers the row as stored and whether it cleared a password,
// which the caller records. It revokes nothing and writes no status, because
// whatever made u inactive did that. An identity source sends the same
// deactivation again and again, so with nothing left to remove it costs one
// read and writes nothing. A step that fails is logged, and the next
// deactivation finds what is left.
func (a *App) deprovisionInactive(ctx context.Context, u store.User, reason string) (store.User, bool) {
	cleared := false
	if u.PasswordHash != "" {
		noPassword := ""
		wctx, cancel := afterCommit(ctx)
		written, err := a.store.Users().UpdateFields(wctx, u.ID, store.UserFields{PasswordHash: &noPassword}, nil)
		cancel()
		if err != nil {
			a.log.Error("deprovision: password clear failed", "user", u.ID, "reason", reason, "err", err)
		} else {
			u, cleared = written, true
		}
	}
	rows, err := a.store.Credentials().ListByOwner(ctx, store.CredScopeUser, u.ID)
	if err != nil {
		a.log.Error("deprovision: grant list failed", "user", u.ID, "reason", reason, "err", err)
	}
	if len(rows) > 0 {
		a.deprovisionGrants(ctx, u.ID, reason)
	}
	return u, cleared
}

// deprovisionLeaver removes what the user u, whom an identity manager
// deactivated, could still sign in or decide with once a revive hands the
// row on: an agent's assertion key and the approver devices, through the
// functions the admin user delete uses, and the machine devices, through
// the admin device revoke. Each removal writes the record its admin lane
// writes, with reason. It runs on afterCommit's context, so the request's
// end does not stop it. It answers, and logs, an error when u still holds
// any of them or one of the grants removed before it, or a read cannot tell,
// which stops a revive.
func (a *App) deprovisionLeaver(ctx context.Context, u store.User, reason string) error {
	ctx, cancel := afterCommit(ctx)
	defer cancel()
	a.deprovisionNHIKey(ctx, u.ID, reason)
	a.deprovisionApproverDevices(ctx, u.ID, u.Username, reason)
	a.deprovisionMachineDevices(ctx, u.ID, reason)
	if err := a.leaverHolds(ctx, u.ID); err != nil {
		a.reqlog(ctx).Error("deprovision: the user still holds a stored sign-in, a key or a device after the removal, so a SCIM revive of the user is refused until a removal succeeds",
			"user", u.ID, "reason", reason, "err", err)
		return err
	}
	return nil
}

// leaverHolds answers what the user userID still holds of the own rows, an
// agent key, an approver device and a machine device, or the error of a read
// that could not tell, and nil when the user holds none.
func (a *App) leaverHolds(ctx context.Context, userID string) error {
	rows, err := a.store.Credentials().ListByOwner(ctx, store.CredScopeUser, userID)
	if err == nil && len(rows) > 0 {
		err = fmt.Errorf("%d stored sign-ins are still there", len(rows))
	}
	if err != nil {
		return err
	}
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
