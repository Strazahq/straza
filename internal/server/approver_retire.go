package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// codeRemoveOnPhone is the 403 code of a removal of a phone on the
// self-service page, removeOnPhoneMsg its sentence for an allowed phone and
// removeWaitingMsg the one for a phone that waits to be allowed, each
// formatted with the phone's name. An agent that holds the person's sign-in
// could otherwise remove the phone that confirms new devices and pair a key
// of its own.
const (
	codeRemoveOnPhone = "remove_on_phone"
	removeOnPhoneMsg  = "Straza did not remove %s, because a phone is removed in the Straza app on that phone. " +
		"If you lost the phone, ask your admin to remove it."
	removeWaitingMsg = "Straza did not remove %s, because it waits to be allowed. " +
		"If it is not in your hand, deny it in the Straza app on the phone that you already have."
)

// refusePhoneRemoval answers 403 remove_on_phone to a removal of the phone
// dev on the self-service page, under the person in ctx, whose name
// username is, and records the refusal once per phone in the time a new
// device waits, so that a loop does not fill the chain.
func (a *App) refusePhoneRemoval(w http.ResponseWriter, r *http.Request, dev store.ApproverDevice, username string) {
	if a.waitRefused.first("removal "+dev.ID, time.Now().Add(approval.PendingDeviceWait)) {
		a.auditPhoneRemovalRefused(r.Context(), dev, username)
	}
	name, msg := dev.Name, removeOnPhoneMsg
	if strings.TrimSpace(name) == "" {
		name = "this phone"
	}
	if dev.State == store.ApproverPending {
		msg = removeWaitingMsg
	}
	apiErrorCode(w, http.StatusForbidden, codeRemoveOnPhone, fmt.Sprintf(msg, name))
}

// retireDevice ends the approver device id for its person username, who is
// the actor in ctx, and answers the row as it was. An allowed device goes
// with its records in one transaction. A waiting one turns ended, with the
// records of its cancel, so that its row keeps the person's waiting place
// until its 15 minutes are over, and an agent that cancels its own device
// cannot pair another at once. A device that is gone or ended is
// store.ErrNotFound. A waiting device that a phone answers between the read
// and the write is read once more, and an answered device never waits again.
// A client that leaves stops nothing.
func (a *App) retireDevice(ctx context.Context, id, username string) (store.ApproverDevice, error) {
	ctx, cancel := afterCommit(ctx)
	defer cancel()
	for range 2 {
		dev, err := a.store.Approvers().GetDevice(ctx, id)
		if err != nil {
			return store.ApproverDevice{}, err
		}
		switch dev.State {
		case store.ApproverAllowed:
			events, err := a.deviceGoneEvents(ctx, dev, username, "self", approverRemovedByPerson)
			if err != nil {
				return dev, err
			}
			return dev, a.removeDevice(ctx, id, events)
		case store.ApproverPending:
			events, err := a.deviceGoneEvents(ctx, dev, username, "cancelled", approverCancelled)
			if err != nil {
				return dev, err
			}
			ended, err := approval.MoveWaitingDevice(ctx, a.store.Approvers(), id, store.ApproverEnded, events...)
			if err != nil || ended {
				return dev, err
			}
		default:
			return store.ApproverDevice{}, store.ErrNotFound
		}
	}
	return store.ApproverDevice{}, store.ErrNotFound
}

// recordRetired drops the waiting devices of the person in ctx, each with
// its records, when was, the device that retireDevice retired, was their
// last phone that could confirm one. was has its records from retireDevice.
func (a *App) recordRetired(ctx context.Context, was store.ApproverDevice, username string) {
	a.dropWaitingDevices(ctx, was, username)
}

// removeDevice deletes the approver device id with events in one
// transaction and tries once more when that fails, each time on a context
// that a client which leaves does not end. A device that is gone is
// store.ErrNotFound. At the second try it is removed, because the first one
// may have committed although its answer was lost, and whichever removal
// took the row wrote its own events with it.
func (a *App) removeDevice(ctx context.Context, id string, events []store.OutboxEvent) error {
	try := func() error {
		wctx, cancel := afterCommit(ctx)
		defer cancel()
		return a.store.Approvers().DeleteDevice(wctx, id, events...)
	}
	err := try()
	if err == nil || errors.Is(err, store.ErrNotFound) {
		return err
	}
	retryErr := try()
	if retryErr == nil || errors.Is(retryErr, store.ErrNotFound) {
		return nil
	}
	return errors.Join(err, retryErr)
}

// dropWaitingDevices removes the waiting and the ended devices of the owner
// of was, an approver device that was just deleted, when was was a phone and
// no phone is left that can confirm a device. A device that waited then
// never shows up as a request on the person's next phone, which pairs as a
// first one. Each waiting device goes with its records under the actor in
// ctx. An ended one has its records already. A failure is tried once more,
// then logged, and answers nothing, because the removal has landed and the
// sweep takes the rows when their 15 minutes are over. The end of the
// request does not stop it.
func (a *App) dropWaitingDevices(ctx context.Context, was store.ApproverDevice, username string) {
	if was.UserID == "" || was.State != store.ApproverAllowed || !approval.IsPhone(was) {
		return
	}
	wctx, cancel := afterCommit(ctx)
	defer cancel()
	devs, err := a.store.Approvers().ListDevices(wctx, was.UserID)
	if err != nil {
		a.log.Error(waitingNotDroppedLog, "user", was.UserID, "device", was.ID, "err", err)
		return
	}
	for _, d := range devs {
		if approval.CanConfirm(d.ApproverDevice) {
			return
		}
	}
	drop := func() error {
		dctx, cancel := afterCommit(ctx)
		defer cancel()
		_, err := a.store.Approvers().DeleteWaitingOf(dctx, was.UserID, func(d store.ApproverDevice) ([]store.OutboxEvent, error) {
			if d.State != store.ApproverPending {
				return nil, nil
			}
			return a.deviceGoneEvents(ctx, d, username, "last-phone", approverLastPhoneGone)
		})
		return err
	}
	if drop() == nil {
		return
	}
	if err := drop(); err != nil {
		a.log.Error(waitingNotDroppedLog, "user", was.UserID, "device", was.ID, "err", err)
	}
}

// waitingNotDroppedLog is the Error line of a removed last phone that could
// confirm a device, whose person's waiting devices strazad could not remove with it.
const waitingNotDroppedLog = "approver: the person's last phone that can confirm a device was removed, and the devices that waited for it could not be removed with it. " +
	"No action is needed. They cannot approve, and strazad removes them when their 15 minutes are over."

// waitExpired is the approval service's OnWaitExpired: the records of a new
// device that nobody allowed within its 15 minutes. They name no actor,
// because strazad removes it. An owner that cannot be read is left unnamed.
func (a *App) waitExpired(ctx context.Context, d store.ApproverDevice) ([]store.OutboxEvent, error) {
	ctx = noActor(ctx)
	return a.deviceGoneEvents(ctx, d, a.usernameOf(ctx, d.UserID), "expired", approverNotAllowedInTime)
}

// deviceGoneEvents are the announcement and the approver.revoke record that
// the approver device d of username no longer approves or waits, with what
// ended it as via and reason, for the transaction that ends it.
func (a *App) deviceGoneEvents(ctx context.Context, d store.ApproverDevice, username, via, reason string) ([]store.OutboxEvent, error) {
	return a.deviceEvents(ctx,
		record{"straza.identity.updated", map[string]any{
			"action": "approver-device-revoked", "device": d.ID, "user": d.UserID, "via": via,
		}},
		record{"straza.audit.admin", approverRevokeData(d.ID, d.UserID, username, reason)})
}

// usernameOf reads the name of userID for a record. It answers "" when the
// name cannot be read, so that a failed read leaves the name out of the
// record and holds nothing back.
func (a *App) usernameOf(ctx context.Context, userID string) string {
	u, err := a.store.Users().GetByID(ctx, userID)
	if err != nil {
		return ""
	}
	return u.Username
}
