package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// The answers a phone gives to a new device of its person. Both routes take
// requireCurrentApp, so a device that waits itself never reaches them.

// The sentences of the refused answers.
const (
	browserCannotAllowMsg = "A browser cannot allow a new device, because it does not ask for your fingerprint, face or screen lock. " +
		"Allow the device in the Straza app on your phone."
	noWaitingDeviceMsg = "This device no longer waits, so this answer changed nothing. " +
		"It was denied, cancelled or removed, or its 15 minutes ran out. To pair it, make a new code once its 15 minutes are over."
	badDeviceVerdictMsg = "Straza did not allow or deny the device, because the request said neither. Update the Straza app and try again."
)

// deviceRequestPayload is one new device on GET /v1/approver/device-requests.
// It is the one answer that carries the fingerprint of a device key, from
// which the phone works out the code the person types.
type deviceRequestPayload struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Platform       string    `json:"platform"`
	CreatedAt      time.Time `json:"created_at"`
	PendingUntil   time.Time `json:"pending_until"`
	KeyFingerprint string    `json:"key_fingerprint"`
}

// handleApproverDeviceRequests serves GET /v1/approver/device-requests: the
// new devices of the phone's person that wait to be allowed, newest first.
func (a *App) handleApproverDeviceRequests(w http.ResponseWriter, r *http.Request, deviceID, userID string) {
	reqs, err := a.approval.DeviceRequests(r.Context(), deviceID, userID)
	if err != nil {
		a.answerDeviceRequestError(w, r, err)
		return
	}
	out := make([]deviceRequestPayload, len(reqs))
	for i, q := range reqs {
		out[i] = deviceRequestPayload{
			ID: q.Device.ID, Name: q.Device.Name, Platform: q.Device.Platform,
			CreatedAt: q.Device.CreatedAt, PendingUntil: approval.WaitEnds(q.Device), KeyFingerprint: q.Fingerprint,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

type deviceVerdictRequest struct {
	Verdict   string `json:"verdict"`
	TS        int64  `json:"ts"`
	Signature string `json:"signature"`
}

// handleApproverDeviceVerdict serves POST /v1/approver/device-requests/{id}:
// the phone's signed allow or deny of a new device. An answer that counts
// writes one approver.allow record and the announcement of the change with
// the change itself. A refused one writes nothing, as a refused decision
// does.
func (a *App) handleApproverDeviceVerdict(w http.ResponseWriter, r *http.Request, deviceID, userID string) {
	var req deviceVerdictRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "malformed JSON body")
		return
	}
	username := a.usernameOf(r.Context(), userID)
	ans, err := a.approval.AllowDevice(r.Context(), approval.DeviceVerdict{
		DeviceID: r.PathValue("id"), Verdict: req.Verdict, TS: req.TS, SignatureB64: req.Signature,
		CallerID: deviceID, UserID: userID,
		Events: func(ans approval.DeviceAnswer) ([]store.OutboxEvent, error) {
			return a.deviceVerdictEvents(r.Context(), ans, req.Verdict, username)
		},
	})
	if err != nil {
		a.answerDeviceRequestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": ans.Device.State})
}

// answerDeviceRequestError maps a refusal of the two routes to its answer.
// challenge_rejected is one coarse code for the signature and the time, as
// on a decision. device_pending and device_revoked stand here for a caller
// whose row changed after the gate read it.
func (a *App) answerDeviceRequestError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, approval.ErrBadDeviceVerdict):
		apiError(w, http.StatusBadRequest, badDeviceVerdictMsg)
	case errors.Is(err, approval.ErrBrowserCannotAllow):
		apiErrorCode(w, http.StatusForbidden, codeNotAuthorized, browserCannotAllowMsg)
	case errors.Is(err, approval.ErrNoWaitingDevice):
		apiError(w, http.StatusNotFound, noWaitingDeviceMsg)
	case errors.Is(err, approval.ErrDeviceAllowed):
		writeJSON(w, http.StatusConflict, map[string]string{"state": store.ApproverAllowed})
	case errors.Is(err, approval.ErrStaleTimestamp), errors.Is(err, approval.ErrBadSignature), errors.Is(err, approval.ErrBadKey):
		apiErrorCode(w, http.StatusUnauthorized, codeChallengeRejected, err.Error())
	case errors.Is(err, approval.ErrDevicePending):
		apiErrorCode(w, http.StatusForbidden, codeDevicePending, err.Error())
	case errors.Is(err, approval.ErrDeviceRevoked):
		apiErrorCode(w, http.StatusUnauthorized, codeDeviceRevoked, err.Error())
	default:
		a.answerApproverStoreFailure(w, r, "approver device request", err)
	}
}
