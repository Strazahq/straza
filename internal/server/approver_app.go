package server

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// minApproverAppBuild is the lowest Straza approver app build strazad
// serves its queue and decisions to. The app keeps the Android and iOS
// build numbers in step, so one number serves both. The build header is a
// claim anyone with the bearer can set, so this is a compatibility rule and
// not a control.
//
// The last build a phone reported also decides whether the next device of
// its person waits to be allowed (approval.CanConfirm). A report that takes
// that from a phone is recorded as approver.confirm-lost and not refused,
// because a person who went back to an older app could otherwise neither
// confirm a new device nor pair one.
const minApproverAppBuild = 29

// codeAppOutdated is the 426 code of a phone whose app build is below
// minApproverAppBuild. The app keeps its key and its pairing on it.
const codeAppOutdated = "app_outdated"

// approverOutdatedMsg is the 426 sentence of an outdated app, and
// approverOutdatedReason the reason of its straza.audit.authn record.
const (
	approverOutdatedMsg = "The request was refused because this version of the Straza approver app is older than this Straza deployment accepts. " +
		"Update the app, then open it again. Your pairing and key are kept."
	approverOutdatedReason = "the approver app is older than strazad accepts"
)

// requireCurrentApp is requireApprover for the routes that show or answer a
// request: GET /v1/approver/pending, GET /v1/approver/history,
// POST /v1/approver/decide and the two routes of a new device. After the
// other checks of requireApprover it refuses a device that is no phone and
// comes without its person's session (browserSignedIn), a device that waits
// to be allowed with 403 device_pending, and a phone below
// minApproverAppBuild with 426 app_outdated. The other approver routes stay
// open to all three, so that such a device can still be rung, renew its
// token and be removed.
func (a *App) requireCurrentApp(next func(w http.ResponseWriter, r *http.Request, deviceID, userID string)) http.HandlerFunc {
	return a.approverGate(next, true)
}

// approverAppOutdated reports whether build, the app build a request of a
// device of platform reports, is below the minimum. Only a phone is judged,
// because strazad serves the browser approver itself. A build header that
// is missing or invalid reads as build 0 and is below it.
func approverAppOutdated(platform string, build int) bool {
	switch platform {
	case "android", "ios":
		return build < minApproverAppBuild
	default:
		return false
	}
}

// refuseOutdatedApp answers 426 app_outdated with the minimum build and
// writes the refusal's record. It sends no Upgrade header, because there is
// no protocol to name.
func (a *App) refuseOutdatedApp(w http.ResponseWriter, r *http.Request, u store.User, c authn.ApproverClaims) {
	a.auditApproverRefusal(r, c, codeAppOutdated, authnFields{Via: approverTokenVia, User: u.Username,
		UserID: c.Subject, Device: c.Device, Reason: approverOutdatedReason})
	writeJSON(w, http.StatusUpgradeRequired, map[string]any{
		"error": approverOutdatedMsg, "code": codeAppOutdated, "min_app_build": minApproverAppBuild,
	})
}

// markSeen records the first call of dev after its enrollment as its
// last-seen time, on whichever route it is, and answers dev with the time.
// A phone counts as one that can confirm a device only from then on
// (approval.CanConfirm). Later calls are not written here. A failed write is
// ignored, and the next call writes again.
func (a *App) markSeen(ctx context.Context, dev store.ApproverDevice) store.ApproverDevice {
	if dev.LastSeenAt == nil {
		now := time.Now()
		_ = a.store.Approvers().TouchDevice(ctx, dev.ID, now)
		dev.LastSeenAt = &now
	}
	return dev
}

// recordDeviceApp writes the app version and build of a request to the
// device row when both are valid and the pair differs from the row. When
// either header is missing or invalid it writes nothing, and the row keeps
// the pair it had. It rides the row the gate has already read, so a request
// that changes nothing writes nothing. A failed write is ignored, as
// TouchDevice's is, and the next request writes again.
//
// A report that takes from a phone of username that it can confirm a device
// writes one approver.confirm-lost record with the row. The write counts
// only while the row holds the build the gate read, so of requests that
// cross only one lowers the build and records it.
func (a *App) recordDeviceApp(ctx context.Context, dev store.ApproverDevice, username, version string, build int) {
	version, build = approverAppPair(version, build)
	if version == "" || (version == dev.AppVersion && build == dev.AppBuild) {
		return
	}
	now := dev
	now.AppVersion, now.AppBuild = version, build
	var events []store.OutboxEvent
	if approval.CanConfirm(dev) && !approval.CanConfirm(now) {
		var err error
		if events, err = a.confirmLostEvents(ctx, dev, build, username); err != nil {
			return
		}
	}
	_, _ = a.store.Approvers().SetDeviceApp(ctx, dev.ID, dev.AppBuild, version, build, events...)
}

// approverAppPair answers the version and build strazad stores for a
// device, which it keeps only as a pair: both when both are valid, and ""
// and 0 when either is missing or invalid.
func approverAppPair(version string, build int) (string, int) {
	if version == "" || build == 0 {
		return "", 0
	}
	return version, build
}

// approverAppHeaders reads the app version and build the Straza approver app
// sends on every approver request. A version is 1 to 32 characters from
// letters, digits, dot, plus, underscore and hyphen, and a build 1 to 9
// decimal digits of value 1 or more. A header that is missing or has any
// other form answers an empty version or build 0.
func approverAppHeaders(r *http.Request) (version string, build int) {
	if v := r.Header.Get("X-Straza-App-Version"); validAppVersion(v) {
		version = v
	}
	if b := r.Header.Get("X-Straza-App-Build"); len(b) >= 1 && len(b) <= 9 && allDigits(b) {
		if n, err := strconv.Atoi(b); err == nil && n >= 1 {
			build = n
		}
	}
	return version, build
}

// validAppVersion reports whether v is an app version strazad keeps for the
// device list.
func validAppVersion(v string) bool {
	if len(v) < 1 || len(v) > 32 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '+', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// allDigits reports whether every byte of s is an ASCII decimal digit.
func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
