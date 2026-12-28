package approval

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// allowDeviceTag is the first line of the message a phone signs to allow or
// deny a new device. A decision starts with a request id and a renewal with
// refresh, so no signature of one passes as another.
const allowDeviceTag = "straza-approver-allow-v1"

// The verdicts on a new device, as the wire and the signed message spell
// them.
const (
	VerdictAllow = "allow"
	VerdictDeny  = "deny"
)

// Errors of the answer to a new device, mapped to HTTP status in the API.
var (
	// ErrBadDeviceVerdict: the verdict is neither allow nor deny (→400).
	ErrBadDeviceVerdict = errors.New("approval: the verdict on a device must be allow or deny")
	// ErrBrowserCannotAllow: the caller is not a phone (→403).
	ErrBrowserCannotAllow = errors.New("approval: only a phone can allow a device")
	// ErrNoWaitingDevice: no device of the person waits with this id (→404).
	ErrNoWaitingDevice = errors.New("approval: no device of the person waits with this id")
	// ErrDeviceAllowed: the device was allowed already (→409).
	ErrDeviceAllowed = errors.New("approval: the device is already allowed")
)

// DeviceVerdict is a phone's signed answer to a new device: the parsed body
// of POST /v1/approver/device-requests/{id}, and the caller its approver
// token proved.
type DeviceVerdict struct {
	DeviceID     string // the new device
	Verdict      string // allow|deny
	TS           int64  // the phone's clock in unix seconds
	SignatureB64 string // base64 ASN.1 DER, variable length
	CallerID     string // the phone
	UserID       string

	// Events answers the records of the answer, which are written in the
	// transaction that changes the device. Nil writes none.
	Events func(DeviceAnswer) ([]store.OutboxEvent, error)
}

// DeviceAnswer is an answer that counted: the new device in its new state,
// the phone that answered, and the fingerprint the phone signed.
type DeviceAnswer struct {
	Device      store.ApproverDevice
	By          store.ApproverDevice
	Fingerprint string
}

// DeviceRequest is one new device that waits, with the fingerprint of its
// key, from which the phone works out the code.
type DeviceRequest struct {
	Device      store.ApproverDevice
	Fingerprint string
}

// allowDeviceMessage is the exact text a phone signs for a verdict on a new
// device: five lines joined by one newline, with none at the end.
func allowDeviceMessage(verdict, deviceID, fingerprint string, ts int64) string {
	return strings.Join([]string{allowDeviceTag, verdict, deviceID, fingerprint, strconv.FormatInt(ts, 10)}, "\n")
}

// keyFingerprint is the lowercase hex SHA-256 of the SubjectPublicKeyInfo
// DER of a stored device key.
func keyFingerprint(publicKeyB64 string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(publicKeyB64))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// confirmingPhone answers the row of the phone deviceID of userID, which
// asks about a new device. A device that is gone, ended or another person's
// is ErrDeviceRevoked, one that waits itself ErrDevicePending, and a browser
// ErrBrowserCannotAllow, because its key signs without asking anyone. The
// stored app build is not judged, because an app that asks has the screen.
func (s *Service) confirmingPhone(ctx context.Context, deviceID, userID string) (store.ApproverDevice, error) {
	dev, err := s.st.Approvers().GetDevice(ctx, deviceID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.ApproverDevice{}, fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
	}
	if err != nil || dev.UserID != userID {
		return store.ApproverDevice{}, ErrDeviceRevoked
	}
	if err := DeviceStanding(dev, s.now()); err != nil {
		return store.ApproverDevice{}, err
	}
	if !IsPhone(dev) {
		return store.ApproverDevice{}, ErrBrowserCannotAllow
	}
	return dev, nil
}

// DeviceRequests answers the devices of userID that wait to be allowed,
// newest first, for the phone deviceID. It writes nothing.
func (s *Service) DeviceRequests(ctx context.Context, deviceID, userID string) ([]DeviceRequest, error) {
	if _, err := s.confirmingPhone(ctx, deviceID, userID); err != nil {
		return nil, err
	}
	devs, err := s.st.Approvers().ListWaitingDevices(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := []DeviceRequest{}
	for _, d := range devs {
		if !errors.Is(DeviceStanding(d, s.now()), ErrDevicePending) {
			continue
		}
		fp, err := keyFingerprint(d.PublicKey)
		if err != nil {
			return nil, err
		}
		out = append(out, DeviceRequest{Device: d, Fingerprint: fp})
	}
	return out, nil
}

// AllowDevice allows or denies a new device with the signature of a phone of
// the same person. It checks, in this order, the verdict, the caller, the
// new device and its 15 minutes, the time, the signature over the message
// built from the stored key, and then writes only while the device still
// waits. So of two answers that cross one counts, and a replayed one finds a
// device that no longer waits. The records of in.Events are written with the
// change. Fail closed on every step.
func (s *Service) AllowDevice(ctx context.Context, in DeviceVerdict) (DeviceAnswer, error) {
	to := ""
	switch in.Verdict {
	case VerdictAllow:
		to = store.ApproverAllowed
	case VerdictDeny:
		to = store.ApproverEnded
	default:
		return DeviceAnswer{}, ErrBadDeviceVerdict
	}
	phone, err := s.confirmingPhone(ctx, in.CallerID, in.UserID)
	if err != nil {
		return DeviceAnswer{}, err
	}
	dev, err := s.waitingDevice(ctx, in.DeviceID, in.UserID)
	if err != nil {
		return DeviceAnswer{}, err
	}
	now, skew := s.now().Unix(), int64(decisionSkew/time.Second)
	if in.TS < now-skew || in.TS > now+skew {
		return DeviceAnswer{}, ErrStaleTimestamp
	}
	pub, err := parseP256SPKI(phone.PublicKey)
	if err != nil {
		return DeviceAnswer{}, ErrBadKey
	}
	fp, err := keyFingerprint(dev.PublicKey)
	if err != nil {
		return DeviceAnswer{}, ErrBadKey
	}
	sig, err := base64.StdEncoding.DecodeString(in.SignatureB64)
	if err != nil {
		return DeviceAnswer{}, ErrBadSignature
	}
	digest := sha256.Sum256([]byte(allowDeviceMessage(in.Verdict, dev.ID, fp, in.TS)))
	if !ecdsa.VerifyASN1(pub, digest[:], sig) {
		return DeviceAnswer{}, ErrBadSignature
	}
	dev.State = to
	ans := DeviceAnswer{Device: dev, By: phone, Fingerprint: fp}
	var events []store.OutboxEvent
	if in.Events != nil {
		if events, err = in.Events(ans); err != nil {
			return DeviceAnswer{}, err
		}
	}
	stands, err := MoveWaitingDevice(ctx, s.st.Approvers(), dev.ID, to, events...)
	if err != nil {
		return DeviceAnswer{}, err
	}
	if !stands {
		if _, err := s.waitingDevice(ctx, in.DeviceID, in.UserID); err != nil {
			return DeviceAnswer{}, err
		}
		return DeviceAnswer{}, ErrNoWaitingDevice
	}
	return ans, nil
}

// MoveWaitingDevice moves the device id of devs from pending to the state to
// and writes events in the same transaction, on a context that a client
// which leaves does not end. The bool reports whether the device now stands
// in to. It is false when another answer moved it first or it is gone.
//
// When the write fails, its change may have committed although the answer
// was lost, so the row is read again. A row that reads to stands, whoever
// moved it there: of two answers that cross, the one that changed the row
// wrote its events with the change and the other wrote none. So the caller
// writes no record for what it is told. A row that still waits, or that
// cannot be read, answers the write's error.
func MoveWaitingDevice(ctx context.Context, devs store.ApproverRepo, id, to string, events ...store.OutboxEvent) (bool, error) {
	wctx, cancel := afterCommit(ctx)
	won, err := devs.SetDeviceState(wctx, id, store.ApproverPending, to, events...)
	cancel()
	if err == nil {
		return won, nil
	}
	rctx, cancel := afterCommit(ctx)
	defer cancel()
	dev, readErr := devs.GetDevice(rctx, id)
	switch {
	case errors.Is(readErr, store.ErrNotFound):
		return false, nil
	case readErr != nil || dev.State == store.ApproverPending:
		return false, err
	}
	return dev.State == to, nil
}

// waitingDevice answers the device id of userID while it waits to be
// allowed. An allowed one is ErrDeviceAllowed. One that is gone, stopped
// waiting or belongs to another person is ErrNoWaitingDevice, which never
// tells the three apart.
func (s *Service) waitingDevice(ctx context.Context, id, userID string) (store.ApproverDevice, error) {
	dev, err := s.st.Approvers().GetDevice(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.ApproverDevice{}, fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
	}
	if err != nil || dev.UserID != userID {
		return store.ApproverDevice{}, ErrNoWaitingDevice
	}
	switch err := DeviceStanding(dev, s.now()); {
	case err == nil:
		return store.ApproverDevice{}, ErrDeviceAllowed
	case errors.Is(err, ErrDevicePending):
		return dev, nil
	default:
		return store.ApproverDevice{}, ErrNoWaitingDevice
	}
}
