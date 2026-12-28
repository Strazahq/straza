package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/strazahq/straza/internal/store"
)

// PendingDeviceWait is how long a new approver device waits to be allowed,
// and how long one that stopped waiting still holds its person's one
// waiting place, both counted from its enrollment.
const PendingDeviceWait = 15 * time.Minute

// minConfirmingAppBuild is the lowest Straza approver app build that can
// confirm a new device. strazad reads it against the build a phone reported
// last. Whoever holds the phone's approver token reports it, so the server
// records a report that falls below it. A phone below it has no screen to
// confirm a device on, so a person whose phones are all older pairs a new
// device as if they had none.
const minConfirmingAppBuild = 39

// The reasons the approver.enroll record gives for the state of a new
// device.
const (
	enrolledNoPhone    = "the person has no allowed phone"
	enrolledNoNewPhone = "no phone of the person runs an app that can confirm a device"
	enrolledToConfirm  = "the person has a phone that can confirm it"
)

// ErrDevicePending is the answer to a device that waits to be allowed, which
// may not decide or allow anything yet (→403 device_pending).
var ErrDevicePending = errors.New("approval: the approver device waits to be allowed")

// DeviceWaitingError refuses an enrollment because another new device of
// the person holds the one waiting place (→409 device_waiting). The code
// stays unspent.
type DeviceWaitingError struct {
	Until    time.Time // when the place frees
	HolderID string    // the device that holds it
	Ended    bool      // that device was denied or cancelled and waits no more
	CodeID   string    // the row id of the code, never the code
	Name     string    // the refused device's name as strazad would keep it
	UserID   string
	Username string
}

// Error is the refusal in the words of the package's other errors.
func (*DeviceWaitingError) Error() string { return "approval: another device waits to be allowed" }

// IsPhone reports whether d enrolled as a phone. The device declares its
// platform, and the code it used limits it to phones or to browsers.
func IsPhone(d store.ApproverDevice) bool { return surfaceForPlatform(d.Platform) == "phone" }

// CanConfirm reports whether d can confirm a new device of its person: an
// allowed phone whose app is new enough and which called strazad after its
// enrollment. The answer of an enrollment can be lost, and the app then
// deletes the key. Such a phone stands in the store and nobody holds it, so
// it must not keep its person from pairing another.
func CanConfirm(d store.ApproverDevice) bool {
	return d.State == store.ApproverAllowed && IsPhone(d) && d.AppBuild >= minConfirmingAppBuild && d.LastSeenAt != nil
}

// WaitEnds is when the wait of d ends and its waiting place frees, in whole
// seconds, so that an answer's time and its sentence agree.
func WaitEnds(d store.ApproverDevice) time.Time {
	return d.CreatedAt.Add(PendingDeviceWait).UTC().Truncate(time.Second)
}

// DeviceStanding answers nil for a device that may act, ErrDevicePending for
// one that waits to be allowed, and ErrDeviceRevoked for one that stopped
// waiting, for one past its 15 minutes that the sweep has not reached and
// for a state this build does not know.
func DeviceStanding(d store.ApproverDevice, now time.Time) error {
	switch {
	case d.State == store.ApproverAllowed:
		return nil
	case d.State == store.ApproverPending && now.Before(WaitEnds(d)):
		return ErrDevicePending
	default:
		return ErrDeviceRevoked
	}
}

// judgeNewDevice answers what the devices of a person make of a new one:
// its state, the reason of it, and the device that holds the waiting place
// when the new one would have to wait and cannot. Of several holders it
// answers the one that holds the place longest.
func judgeNewDevice(devs []store.ApproverDeviceInfo, now time.Time) (state, reason string, holder store.ApproverDevice) {
	state, reason = store.ApproverAllowed, enrolledNoPhone
	for _, d := range devs {
		switch {
		case CanConfirm(d.ApproverDevice):
			state, reason = store.ApproverPending, enrolledToConfirm
		case state == store.ApproverAllowed && d.State == store.ApproverAllowed && IsPhone(d.ApproverDevice):
			reason = enrolledNoNewPhone
		}
		if d.State != store.ApproverAllowed && now.Before(WaitEnds(d.ApproverDevice)) &&
			(holder.ID == "" || d.CreatedAt.After(holder.CreatedAt)) {
			holder = d.ApproverDevice
		}
	}
	if state == store.ApproverAllowed {
		holder = store.ApproverDevice{}
	}
	return state, reason, holder
}

// WaitingPlace answers the device that holds the waiting place of userID,
// and whether one does. A person without a phone that can confirm a device
// has no waiting place, because their next device is allowed at once.
func (s *Service) WaitingPlace(ctx context.Context, userID string) (store.ApproverDevice, bool, error) {
	devs, err := s.st.Approvers().ListDevices(ctx, userID)
	if err != nil {
		return store.ApproverDevice{}, false, err
	}
	_, _, holder := judgeNewDevice(devs, s.now())
	return holder, holder.ID != "", nil
}

// maxDeviceName is how many characters strazad keeps of the name of an
// approver device.
const maxDeviceName = 64

// keptDeviceName is what strazad keeps of the name a device gives itself: at
// most maxDeviceName characters, without control and format characters and
// line and paragraph separators, and without spaces around it. Whoever
// enrolls the device chooses the name, and the phone that confirms the
// device shows it beside Allow, so it must not reorder or hide text there.
func keptDeviceName(sent string) string {
	var b strings.Builder
	kept := 0
	for _, r := range sent {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) || (kept == 0 && unicode.IsSpace(r)) {
			continue
		}
		b.WriteRune(r)
		if kept++; kept == maxDeviceName {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// withoutOwnCode is name without its digits when they hold, in order, the
// six digits that the device of publicKeyB64 shows its person. The person
// reads them there and types them on their phone, which proves that they
// hold the device. A name that carries them would show them on the phone
// and in every list.
func withoutOwnCode(name, publicKeyB64 string) string {
	code, err := deviceCode(publicKeyB64)
	if err != nil {
		return name
	}
	var digits strings.Builder
	for _, r := range name {
		if d, ok := digitOf(r); ok {
			digits.WriteByte(d)
		}
	}
	if !strings.Contains(digits.String(), code) {
		return name
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if _, ok := digitOf(r); ok {
			return -1
		}
		return r
	}, name))
}

// deviceCode is the code that a new device shows, as the self-service page
// and the app work it out: the first 4 bytes of the key's SHA-256 as a big
// endian number, modulo 1000000. strazad never sends it.
func deviceCode(publicKeyB64 string) (string, error) {
	fp, err := keyFingerprint(publicKeyB64)
	if err != nil {
		return "", err
	}
	n, err := strconv.ParseUint(fp[:8], 16, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n%1000000), nil
}

// digitOf answers the ASCII digit that r stands for in any script. Each run
// of decimal digits in Unicode begins at a zero and counts up in tens. A
// circled, raised or lowered digit counts as its digit too.
func digitOf(r rune) (byte, bool) {
	const ascii = "0123456789"
	if unicode.Is(unicode.Nd, r) {
		zero := r
		for unicode.Is(unicode.Nd, zero-1) {
			zero--
		}
		return ascii[(r-zero)%10], true
	}
	for _, digits := range otherDigits {
		if i := slices.Index(digits, r); i >= 0 {
			return ascii[i], true
		}
	}
	return 0, false
}

// otherDigits are the digits 0 to 9 in the forms outside Unicode's decimal
// ranges that still read as one digit.
var otherDigits = [][]rune{
	[]rune("⓪①②③④⑤⑥⑦⑧⑨"), []rune("⓿❶❷❸❹❺❻❼❽❾"), []rune("🄋➀➁➂➃➄➅➆➇➈"), []rune("🄌➊➋➌➍➎➏➐➑➒"),
	[]rune("⁰¹²³⁴⁵⁶⁷⁸⁹"), []rune("₀₁₂₃₄₅₆₇₈₉"),
}

// readEnrollCode reads the enroll code without spending it. One that is
// unknown, expired or used is refused as the spend refuses it.
func (s *Service) readEnrollCode(ctx context.Context, code string) (store.ApproverEnrollToken, error) {
	tok, err := s.st.Approvers().GetEnrollToken(ctx, sha256hex(code))
	switch {
	case err != nil:
		return store.ApproverEnrollToken{}, ErrEnrollTokenInvalid
	case tok.UsedAt != nil:
		return store.ApproverEnrollToken{}, ErrEnrollTokenUsed
	case !tok.ExpiresAt.After(s.now()):
		return store.ApproverEnrollToken{}, ErrEnrollTokenInvalid
	}
	return tok, nil
}

// newDeviceState answers the state and the reason an enrollment of in with
// code would store, and spends nothing. A held waiting place answers a
// DeviceWaitingError, unless the code would enroll nothing anyway: then the
// spend answers its own refusal, which says nothing of the person's devices.
// A person who cannot be read is an error, so that a database fault never
// passes a held place. The caller holds enrollMu.
func (s *Service) newDeviceState(ctx context.Context, code store.ApproverEnrollToken, in EnrollInput) (state, reason string, err error) {
	devs, err := s.st.Approvers().ListDevices(ctx, code.UserID)
	if err != nil {
		return "", "", err
	}
	state, reason, holder := judgeNewDevice(devs, s.now())
	if holder.ID == "" {
		return state, reason, nil
	}
	u, err := s.enrollsFor(ctx, code, in.Platform)
	switch {
	case err == nil:
		return "", "", &DeviceWaitingError{Until: WaitEnds(holder), HolderID: holder.ID, Ended: holder.State == store.ApproverEnded,
			CodeID: code.ID, Name: in.Name, UserID: u.ID, Username: u.Username}
	case !errors.Is(err, ErrEnrollTokenInvalid):
		return "", "", err
	}
	return state, reason, nil
}

// enrollsFor answers the person the code enrolls a device of platform for.
// The person must be active and off the denylist, and the code must be made
// for that kind of device. Any other channel stamp fails closed, the empty
// one of a code minted before every code had a channel included. A person
// who cannot be read answers the store's error.
func (s *Service) enrollsFor(ctx context.Context, code store.ApproverEnrollToken, platform string) (store.User, error) {
	u, err := s.st.Users().GetByID(ctx, code.UserID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.User{}, err
	}
	if err != nil || u.Status != store.UserActive || s.userBlocked(u.ID) {
		return store.User{}, ErrEnrollTokenInvalid
	}
	surface := surfaceForPlatform(platform)
	if (code.Channel == EnrollChannelMobile && surface == "phone") || (code.Channel == EnrollChannelBrowser && surface == "browser") {
		return u, nil
	}
	return store.User{}, ErrEnrollTokenInvalid
}

// storeNewDevice stores the new device d, whose code is spent, with events
// in the same transaction, so that no device stands without its record. An
// insert that fails may have committed although its answer was lost, so the
// row is read again, and a device that landed is stored. The error names
// the device. A client that leaves stops neither step.
func (s *Service) storeNewDevice(ctx context.Context, d store.ApproverDevice, events ...store.OutboxEvent) error {
	ictx, cancel := afterCommit(ctx)
	_, err := s.st.Approvers().InsertDevice(ictx, d, events...)
	cancel()
	if err == nil {
		return nil
	}
	rctx, cancel := afterCommit(ctx)
	defer cancel()
	if _, readErr := s.st.Approvers().GetDevice(rctx, d.ID); readErr == nil {
		return nil
	}
	return fmt.Errorf("store the approver device %s: %w", d.ID, err)
}

// afterCommit answers the context of one step that follows a committed
// change: ctx's values without its cancel or its deadline, so a client that
// left cannot cut it, and at most recordInsertTimeout for the store.
func afterCommit(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), recordInsertTimeout)
}

// sweepWaitingDevices removes the devices that stopped waiting or waited 15
// minutes without an answer. Each row goes in one transaction with its
// records, so of several replicas one writes them, and a row that fails
// waits for the next sweep. OnWaitExpired makes the records of a device that
// waited to the end. An ended one has its records from when it ended and
// goes without another.
func (s *Service) sweepWaitingDevices(ctx context.Context) {
	gone, err := s.st.Approvers().DeleteWaitingBefore(ctx, s.now().Add(-PendingDeviceWait), func(d store.ApproverDevice) ([]store.OutboxEvent, error) {
		if d.State != store.ApproverPending || s.OnWaitExpired == nil {
			return nil, nil
		}
		return s.OnWaitExpired(ctx, d)
	})
	if err != nil {
		s.log.Warn("approver waiting device sweep: delete failed", "err", err)
	}
	for _, d := range gone {
		if d.State == store.ApproverPending {
			s.log.Info("approver: a device that waited to be allowed was removed after 15 minutes", "device", d.ID, "user", d.UserID)
		}
	}
}
