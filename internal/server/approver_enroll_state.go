package server

import (
	"fmt"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// codeEnrollTokenUsed is the 401 code of an enroll code that was used
// already, and approverEnrollUsedMsg its sentence. The app deletes the key
// it made for this enrollment and keeps the pairing it had.
const (
	codeEnrollTokenUsed   = "enroll_token_used"
	approverEnrollUsedMsg = "This code was already used. If that was not you, deny the new device in the Straza app on your phone, or ask your admin to remove it. " +
		"Make a new code to pair this device."
)

// codeDevicePending is the 403 code of a device that waits to be allowed,
// which keeps its key and asks again. codeDeviceWaiting is the 409 code of an
// enrollment and of a mint while another new device of the person holds the
// one waiting place.
const (
	codeDevicePending = "device_pending"
	codeDeviceWaiting = "device_waiting"
)

// The sentences of a device that waits and of a held waiting place, each
// formatted with a time in signInTimeLayout. The two Ended ones are for a
// place whose holder waits no more, so they ask nobody to deny it.
const (
	approverPendingMsg = "This device cannot approve yet, because it waits to be allowed. " +
		"Allow it in the Straza app on your phone before %s, or pair it again after that."
	approverEnrollWaitingMsg = "This device was not paired, because another device already waits to be allowed. " +
		"If that device is not in your hand, deny it in the Straza app on your phone. You can pair this device with a new code after %s."
	approverEnrollEndedMsg = "This device was not paired, because the device that was denied or cancelled still holds the one place for a new device. " +
		"You can pair this device with a new code after %s."
	approverMintWaitingMsg = "Straza did not make a code, because another device already waits to be allowed. " +
		"If that device is not in your hand, deny it in the Straza app on your phone. You can make a new code after %s."
	approverMintEndedMsg = "Straza did not make a code, because the device that was denied or cancelled still holds the one place for a new device. " +
		"You can make a new code after %s."
)

// answerWaitingPlace answers 409 device_waiting with the time the waiting
// place frees, in the sentence waiting or, when its holder was denied or
// cancelled, in the sentence ended.
func answerWaitingPlace(w http.ResponseWriter, holderEnded bool, waiting, ended string, until time.Time) {
	msg := waiting
	if holderEnded {
		msg = ended
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": fmt.Sprintf(msg, until.Format(signInTimeLayout)), "code": codeDeviceWaiting, "wait_until": until,
	})
}

// refusePendingDevice answers 403 device_pending to a device that waits to
// be allowed, with the time its wait ends, and records the refusal once per
// device. A 403 makes every app build keep its key.
func (a *App) refusePendingDevice(w http.ResponseWriter, r *http.Request, dev store.ApproverDevice, u store.User, c authn.ApproverClaims) {
	a.auditApproverRefusal(r, c, codeDevicePending, authnFields{Via: approverTokenVia, User: u.Username,
		UserID: c.Subject, Device: c.Device, Reason: approverPendingReason})
	until := approval.WaitEnds(dev)
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": fmt.Sprintf(approverPendingMsg, until.Format(signInTimeLayout)), "code": codeDevicePending, "pending_until": until,
	})
}

// refuseWaitingEnroll answers an enrollment that found the person's waiting
// place held, and records the first refusal of each code. The code stays
// unspent and good for its ten minutes.
func (a *App) refuseWaitingEnroll(w http.ResponseWriter, r *http.Request, wait *approval.DeviceWaitingError, platform string) {
	if a.waitRefused.first("code "+wait.CodeID, time.Now().Add(approval.EnrollTokenTTL)) {
		a.auditApproverEnrollRefused(r.Context(), wait, platform)
	}
	answerWaitingPlace(w, wait.Ended, approverEnrollWaitingMsg, approverEnrollEndedMsg, wait.Until)
}

// refuseWaitingMint answers a mint for u while a new device of u holds the
// waiting place, and reports whether it answered. It records the first
// refusal for each device that holds the place. A failed read answers 500
// and makes no code.
func (a *App) refuseWaitingMint(w http.ResponseWriter, r *http.Request, u store.User) bool {
	holder, held, err := a.approval.WaitingPlace(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "could not mint enroll token", err)
		return true
	}
	if !held {
		return false
	}
	until, ended := approval.WaitEnds(holder), holder.State == store.ApproverEnded
	if a.waitRefused.first("mint "+holder.ID, until) {
		a.auditMintWaiting(r.Context(), u, ended)
	}
	answerWaitingPlace(w, ended, approverMintWaitingMsg, approverMintEndedMsg, until)
	return true
}
