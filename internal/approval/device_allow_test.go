package approval

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// confirmBuild is the lowest app build whose phone can confirm a new
// device, word for word so that a change of the constant fails here.
const confirmBuild = 39

// signText signs the SHA-256 of msg with priv, in base64, as the app does.
func signText(t *testing.T, priv *ecdsa.PrivateKey, msg string) string {
	t.Helper()
	d := sha256.Sum256([]byte(msg))
	sig, err := ecdsa.SignASN1(rand.Reader, priv, d[:])
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

// fingerprintOf is the lowercase hex SHA-256 of a base64 public key's bytes,
// worked out here and not by the code under test.
func fingerprintOf(t *testing.T, spki string) string {
	t.Helper()
	der, err := base64.StdEncoding.DecodeString(spki)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// putDevice stores a device with a key of its own, which called strazad when
// it was enrolled, as a phone in use has, and answers it and the key.
func (h *harness) putDevice(t *testing.T, d store.ApproverDevice) (store.ApproverDevice, *ecdsa.PrivateKey) {
	t.Helper()
	if d.LastSeenAt == nil {
		at := h.svc.now()
		d.LastSeenAt = &at
	}
	return h.putUnseen(t, d)
}

// putUnseen is putDevice for a device that made no call unless d says so.
func (h *harness) putUnseen(t *testing.T, d store.ApproverDevice) (store.ApproverDevice, *ecdsa.PrivateKey) {
	t.Helper()
	priv, spki := genP256(t)
	d.PublicKey = spki
	if d.Platform == "" {
		d.Platform = "android"
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = h.svc.now()
	}
	d, err := h.st.Approvers().InsertDevice(context.Background(), d)
	if err != nil {
		t.Fatalf("InsertDevice(%s): %v", d.Name, err)
	}
	return d, priv
}

// stateOf is the state a device's row reads, and "gone" for no row.
func (h *harness) stateOf(t *testing.T, id string) string {
	t.Helper()
	d, err := h.st.Approvers().GetDevice(context.Background(), id)
	if errors.Is(err, store.ErrNotFound) {
		return "gone"
	}
	if err != nil {
		t.Fatal(err)
	}
	return d.State
}

// deviceVectors is pkg/api/testdata/approver-device-v1.json.
type deviceVectors struct {
	Keys []struct {
		Name        string `json:"name"`
		PublicKey   string `json:"public_key"`
		Fingerprint string `json:"fingerprint"`
		Code        string `json:"code"`
		Shown       string `json:"shown"`
	} `json:"keys"`
	Messages []struct {
		Name        string `json:"name"`
		Signer      string `json:"signer"`
		Verdict     string `json:"verdict"`
		DeviceID    string `json:"device_id"`
		Fingerprint string `json:"fingerprint"`
		TS          int64  `json:"ts"`
		Message     string `json:"message"`
		SHA256      string `json:"sha256"`
		Signature   string `json:"signature"`
	} `json:"messages"`
}

func readDeviceVectors(t *testing.T) deviceVectors {
	t.Helper()
	raw, err := os.ReadFile("../../pkg/api/testdata/approver-device-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var v deviceVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestAllowDeviceMessage holds strazad to the vectors the app and the
// self-service page read: the fingerprint and the code of each key, the
// signed message byte for byte, and its signature.
func TestAllowDeviceMessage(t *testing.T) {
	v := readDeviceVectors(t)
	if len(v.Keys) < 4 || len(v.Messages) < 4 {
		t.Fatalf("the vectors hold %d keys and %d messages, want at least 4 of each", len(v.Keys), len(v.Messages))
	}
	keyOf := map[string]string{}
	zeros, high := false, false
	for _, k := range v.Keys {
		keyOf[k.Name] = k.PublicKey
		fp, err := keyFingerprint(k.PublicKey)
		if err != nil || fp != k.Fingerprint || fp != strings.ToLower(fp) {
			t.Errorf("%s: fingerprint = %q, %v; want %q", k.Name, fp, err, k.Fingerprint)
		}
		b, err := hex.DecodeString(k.Fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		n := binary.BigEndian.Uint32(b[:4])
		code, err := deviceCode(k.PublicKey)
		if err != nil || code != k.Code || k.Shown != code[:3]+" "+code[3:] {
			t.Errorf("%s: code = %q, %v; want %q, shown in two groups of three and not as %q", k.Name, code, err, k.Code, k.Shown)
		}
		zeros, high = zeros || strings.HasPrefix(code, "00"), high || n >= 1<<31
	}
	if !zeros || !high {
		t.Errorf("the vectors hold a code with leading zeros: %v, and a number a signed 32-bit value cannot hold: %v; want both", zeros, high)
	}
	for _, m := range v.Messages {
		if got := allowDeviceMessage(m.Verdict, m.DeviceID, m.Fingerprint, m.TS); got != m.Message {
			t.Errorf("%s: message = %q, want %q", m.Name, got, m.Message)
		}
		sum := sha256.Sum256([]byte(m.Message))
		if hex.EncodeToString(sum[:]) != m.SHA256 {
			t.Errorf("%s: sha256 = %x, want %s", m.Name, sum, m.SHA256)
		}
		pub, err := parseP256SPKI(keyOf[m.Signer])
		if err != nil {
			t.Fatalf("%s: the signer %q has no key: %v", m.Name, m.Signer, err)
		}
		sig, err := base64.StdEncoding.DecodeString(m.Signature)
		if err != nil || !ecdsa.VerifyASN1(pub, sum[:], sig) {
			t.Errorf("%s: the signature does not verify under the key of %q", m.Name, m.Signer)
		}
	}
}

// TestAllowDevice is the table of who may allow a new device and with what.
// Every refusal leaves the new device waiting as it was.
func TestAllowDevice(t *testing.T) {
	type rig struct {
		h                        *harness
		phone, browser, waits, c store.ApproverDevice
		phoneKey, browserKey     *ecdsa.PrivateKey
		waitsKey                 *ecdsa.PrivateKey
		lee                      store.User
	}
	// answer is a well formed allow of the waiting device by the phone.
	answer := func(t *testing.T, r *rig) DeviceVerdict {
		ts := r.h.svc.now().Unix()
		return DeviceVerdict{DeviceID: r.waits.ID, Verdict: "allow", TS: ts, CallerID: r.phone.ID, UserID: r.phone.UserID,
			SignatureB64: signText(t, r.phoneKey, allowDeviceMessage("allow", r.waits.ID, fingerprintOf(t, r.waits.PublicKey), ts))}
	}
	resign := func(t *testing.T, r *rig, in DeviceVerdict, priv *ecdsa.PrivateKey) DeviceVerdict {
		in.SignatureB64 = signText(t, priv, allowDeviceMessage(in.Verdict, r.waits.ID, fingerprintOf(t, r.waits.PublicKey), in.TS))
		return in
	}
	cases := []struct {
		name  string
		in    func(t *testing.T, r *rig) DeviceVerdict
		err   error
		reads string // the state of the new device after the call
	}{
		{"allow wins", answer, nil, "allowed"},
		{"deny turns ended", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.Verdict = "deny"
			return resign(t, r, in, r.phoneKey)
		}, nil, "ended"},
		{"a phone whose stored build is below 39 asks, so it can", func(t *testing.T, r *rig) DeviceVerdict {
			if won, err := r.h.st.Approvers().SetDeviceApp(context.Background(), r.phone.ID, confirmBuild, "0.1.29", 30); err != nil || !won {
				t.Fatal(won, err)
			}
			return answer(t, r)
		}, nil, "allowed"},
		{"a ts of exactly 5 minutes ago", func(t *testing.T, r *rig) DeviceVerdict {
			at := r.h.svc.now()
			r.h.svc.now = func() time.Time { return at }
			in := answer(t, r)
			in.TS = at.Add(-5 * time.Minute).Unix()
			return resign(t, r, in, r.phoneKey)
		}, nil, "allowed"},
		{"a browser caller", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.CallerID = r.browser.ID
			return resign(t, r, in, r.browserKey)
		}, ErrBrowserCannotAllow, "pending"},
		{"the waiting device allows itself", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.CallerID = r.waits.ID
			return resign(t, r, in, r.waitsKey)
		}, ErrDevicePending, "pending"},
		{"an ended caller", func(t *testing.T, r *rig) DeviceVerdict {
			d, priv := r.h.putDevice(t, store.ApproverDevice{UserID: r.phone.UserID, Name: "denied", State: store.ApproverEnded})
			in := answer(t, r)
			in.CallerID = d.ID
			return resign(t, r, in, priv)
		}, ErrDeviceRevoked, "pending"},
		{"a caller whose row is gone", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			if err := r.h.st.Approvers().DeleteDevice(context.Background(), r.phone.ID); err != nil {
				t.Fatal(err)
			}
			return in
		}, ErrDeviceRevoked, "pending"},
		{"a caller of another person than the token names", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.UserID = r.lee.ID
			return in
		}, ErrDeviceRevoked, "pending"},
		{"a target of another person", func(t *testing.T, r *rig) DeviceVerdict {
			d, priv := r.h.putDevice(t, store.ApproverDevice{UserID: r.lee.ID, Name: "lee phone", AppBuild: confirmBuild})
			in := answer(t, r)
			in.CallerID, in.UserID = d.ID, r.lee.ID
			return resign(t, r, in, priv)
		}, ErrNoWaitingDevice, "pending"},
		{"a target that nobody has", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.DeviceID = "apd_gone"
			return in
		}, ErrNoWaitingDevice, "pending"},
		{"a target already allowed", func(t *testing.T, r *rig) DeviceVerdict {
			if _, err := r.h.svc.AllowDevice(context.Background(), answer(t, r)); err != nil {
				t.Fatal(err)
			}
			in := answer(t, r)
			in.Verdict = "deny"
			return resign(t, r, in, r.phoneKey)
		}, ErrDeviceAllowed, "allowed"},
		{"a target already denied", func(t *testing.T, r *rig) DeviceVerdict {
			if won, err := r.h.st.Approvers().SetDeviceState(context.Background(), r.waits.ID, "pending", "ended"); err != nil || !won {
				t.Fatal(won, err)
			}
			return answer(t, r)
		}, ErrNoWaitingDevice, "ended"},
		{"a target past its 15 minutes", func(t *testing.T, r *rig) DeviceVerdict {
			later := r.h.svc.now().Add(15 * time.Minute)
			r.h.svc.now = func() time.Time { return later }
			return answer(t, r)
		}, ErrNoWaitingDevice, "pending"},
		{"the phone names itself", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.DeviceID = r.phone.ID
			return in
		}, ErrDeviceAllowed, "pending"},
		{"a ts 6 minutes ago", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.TS -= 360
			return resign(t, r, in, r.phoneKey)
		}, ErrStaleTimestamp, "pending"},
		{"a ts 6 minutes ahead", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.TS += 360
			return resign(t, r, in, r.phoneKey)
		}, ErrStaleTimestamp, "pending"},
		{"a ts other than the signed one", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.TS++
			return in
		}, ErrBadSignature, "pending"},
		{"no signature", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = ""
			return in
		}, ErrBadSignature, "pending"},
		{"a signature that is not base64", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = "not base64!"
			return in
		}, ErrBadSignature, "pending"},
		{"the signature of another key", func(t *testing.T, r *rig) DeviceVerdict {
			return resign(t, r, answer(t, r), r.waitsKey)
		}, ErrBadSignature, "pending"},
		{"an allow signed for one device and sent for another", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = signText(t, r.phoneKey, allowDeviceMessage("allow", r.c.ID, fingerprintOf(t, r.c.PublicKey), in.TS))
			return in
		}, ErrBadSignature, "pending"},
		{"an allow that names the right id and another key", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = signText(t, r.phoneKey, allowDeviceMessage("allow", r.waits.ID, fingerprintOf(t, r.c.PublicKey), in.TS))
			return in
		}, ErrBadSignature, "pending"},
		{"a deny signature sent as an allow", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = signText(t, r.phoneKey, allowDeviceMessage("deny", r.waits.ID, fingerprintOf(t, r.waits.PublicKey), in.TS))
			return in
		}, ErrBadSignature, "pending"},
		{"a message with a newline at its end", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = signText(t, r.phoneKey, allowDeviceMessage("allow", r.waits.ID, fingerprintOf(t, r.waits.PublicKey), in.TS)+"\n")
			return in
		}, ErrBadSignature, "pending"},
		{"a decide message", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = signDecision(t, r.phoneKey, r.waits.ID, "allow", fingerprintOf(t, r.waits.PublicKey), in.TS)
			return in
		}, ErrBadSignature, "pending"},
		{"a refresh message", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.SignatureB64 = signRefresh(t, r.phoneKey, r.waits.ID, fingerprintOf(t, r.waits.PublicKey))
			return in
		}, ErrBadSignature, "pending"},
		{"the verdict approve", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.Verdict = "approve"
			return resign(t, r, in, r.phoneKey)
		}, ErrBadDeviceVerdict, "pending"},
		{"no verdict", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			in.Verdict = ""
			return resign(t, r, in, r.phoneKey)
		}, ErrBadDeviceVerdict, "pending"},
		{"the store goes away", func(t *testing.T, r *rig) DeviceVerdict {
			in := answer(t, r)
			r.h.svc.st = &flakyStore{Store: r.h.st, devErr: pgDown}
			return in
		}, ErrStoreUnavailable, "pending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			kim := h.seedUser(t, "kim")
			r := &rig{h: h, lee: h.seedUser(t, "lee")}
			r.phone, r.phoneKey = h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 7", AppVersion: "0.1.31", AppBuild: confirmBuild})
			r.browser, r.browserKey = h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Edge", Platform: "browser"})
			r.waits, r.waitsKey = h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 8", State: store.ApproverPending})
			r.c, _ = h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Chrome", Platform: "browser", State: store.ApproverPending})

			got, err := h.svc.AllowDevice(context.Background(), tc.in(t, r))
			if !errors.Is(err, tc.err) {
				t.Fatalf("AllowDevice = %+v, %v; want %v", got, err, tc.err)
			}
			if s := h.stateOf(t, r.waits.ID); s != tc.reads {
				t.Errorf("the new device reads %q, want %q", s, tc.reads)
			}
			if s := h.stateOf(t, r.c.ID); s != "pending" {
				t.Errorf("the other waiting device reads %q, want pending", s)
			}
			if tc.err != nil {
				return
			}
			if got.Device.ID != r.waits.ID || got.Device.State != tc.reads || got.By.ID != r.phone.ID ||
				got.Fingerprint != fingerprintOf(t, r.waits.PublicKey) {
				t.Errorf("AllowDevice = %+v, want the new device as %s, by the phone, with its fingerprint", got, tc.reads)
			}
		})
	}
}

// TestAllowDeviceOnce pins that of answers that cross only one counts, and
// that the row reads what that one said.
func TestAllowDeviceOnce(t *testing.T) {
	h := newHarness(t)
	kim := h.seedUser(t, "kim")
	phone, key := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 7", AppBuild: confirmBuild})
	for round := range 5 {
		waits, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 8", State: store.ApproverPending})
		ts := h.svc.now().Unix()
		var wg sync.WaitGroup
		var mu sync.Mutex
		won := []string{}
		for i := range 6 {
			verdict := []string{"allow", "deny"}[i%2]
			in := DeviceVerdict{DeviceID: waits.ID, Verdict: verdict, TS: ts, CallerID: phone.ID, UserID: kim.ID,
				SignatureB64: signText(t, key, allowDeviceMessage(verdict, waits.ID, fingerprintOf(t, waits.PublicKey), ts))}
			wg.Go(func() {
				got, err := h.svc.AllowDevice(context.Background(), in)
				if err == nil {
					mu.Lock()
					won = append(won, got.Device.State)
					mu.Unlock()
				} else if !errors.Is(err, ErrDeviceAllowed) && !errors.Is(err, ErrNoWaitingDevice) {
					t.Errorf("a losing answer = %v, want ErrDeviceAllowed or ErrNoWaitingDevice", err)
				}
			})
		}
		wg.Wait()
		if len(won) != 1 || h.stateOf(t, waits.ID) != won[0] {
			t.Fatalf("round %d: the answers %q counted and the row reads %q, want one answer and its state", round, won, h.stateOf(t, waits.ID))
		}
	}
}

// TestDeviceRequests pins the list a phone reads: the person's waiting
// devices, newest first, with the fingerprint of each key, and a browser and
// a waiting caller refused.
func TestDeviceRequests(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	kim, lee := h.seedUser(t, "kim"), h.seedUser(t, "lee")
	at := h.svc.now()
	phone, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 7", AppBuild: confirmBuild})
	browser, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Edge", Platform: "browser"})
	first, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 8", State: store.ApproverPending, CreatedAt: at.Add(-2 * time.Minute)})
	second, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Chrome", Platform: "browser", State: store.ApproverPending, CreatedAt: at.Add(-time.Minute)})
	h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "denied", State: store.ApproverEnded})
	h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "too old", State: store.ApproverPending, CreatedAt: at.Add(-15 * time.Minute)})
	h.putDevice(t, store.ApproverDevice{UserID: lee.ID, Name: "of lee", State: store.ApproverPending})

	got, err := h.svc.DeviceRequests(ctx, phone.ID, kim.ID)
	if err != nil || len(got) != 2 || got[0].Device.ID != second.ID || got[1].Device.ID != first.ID {
		t.Fatalf("DeviceRequests = %+v, %v; want Chrome and then Pixel 8", got, err)
	}
	for i, d := range []store.ApproverDevice{second, first} {
		if got[i].Fingerprint != fingerprintOf(t, d.PublicKey) {
			t.Errorf("%s: fingerprint = %q, want the SHA-256 of its key", d.Name, got[i].Fingerprint)
		}
	}
	for _, tc := range []struct {
		name, device, user string
		err                error
	}{
		{"a browser", browser.ID, kim.ID, ErrBrowserCannotAllow},
		{"a waiting device", first.ID, kim.ID, ErrDevicePending},
		{"a device of another person", phone.ID, lee.ID, ErrDeviceRevoked},
		{"a device that is gone", "apd_gone", kim.ID, ErrDeviceRevoked},
	} {
		if got, err := h.svc.DeviceRequests(ctx, tc.device, tc.user); !errors.Is(err, tc.err) || got != nil {
			t.Errorf("%s: DeviceRequests = %+v, %v; want %v", tc.name, got, err, tc.err)
		}
	}
}

// TestDecideSignedRefusesPending pins that the service refuses the decision
// of a device that is not allowed, whatever the route in front of it does.
func TestDecideSignedRefusesPending(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	nova := h.seedUser(t, "nova")
	kim := h.seedUser(t, "kim", "sec-approvers")
	for _, tc := range []struct {
		name, state string
		age         time.Duration
		err         error
	}{
		{"waiting", store.ApproverPending, 0, ErrDevicePending},
		{"waiting past its 15 minutes", store.ApproverPending, 15 * time.Minute, ErrDeviceRevoked},
		{"ended", store.ApproverEnded, 0, ErrDeviceRevoked},
		{"allowed", store.ApproverAllowed, 24 * time.Hour, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := policy.ApproveSpec{Roles: []string{"sec-approvers"}, TimeoutSeconds: 90, RetryTTLSeconds: 60}
			rec, err := h.svc.Request(ctx, req("s-"+tc.name, nova.ID, "nova", spec))
			if err != nil {
				t.Fatal(err)
			}
			dev, priv := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: tc.name, State: tc.state, CreatedAt: h.svc.now().Add(-tc.age)})
			ch, err := h.svc.mintChallenge(ctx, dev.ID, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			ts := h.svc.now().Unix()
			_, err = h.svc.DecideSigned(ctx, SignedDecision{RequestID: rec.ID, Verdict: "approve", Challenge: ch, TS: ts,
				SignatureB64: signDecision(t, priv, rec.ID, "approve", ch, ts), DeviceID: dev.ID, DeciderUserID: kim.ID})
			if !errors.Is(err, tc.err) {
				t.Fatalf("DecideSigned = %v, want %v", err, tc.err)
			}
			want := StatePending
			if tc.err == nil {
				want = StateApproved
			}
			if cur, err := h.svc.Get(ctx, rec.ID); err != nil || cur.State != want {
				t.Errorf("the request reads %q, %v; want %q", cur.State, err, want)
			}
		})
	}
}

// TestRefreshSignedEnded pins that a device that waits renews its token, and
// that an ended one and one past its 15 minutes read as revoked.
func TestRefreshSignedEnded(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	kim := h.seedUser(t, "kim")
	for _, tc := range []struct {
		name, state string
		age         time.Duration
		err         error
	}{
		{"waiting", store.ApproverPending, 0, nil},
		{"waiting past its 15 minutes", store.ApproverPending, 15 * time.Minute, ErrDeviceRevoked},
		{"ended", store.ApproverEnded, 0, ErrDeviceRevoked},
		{"allowed", store.ApproverAllowed, 24 * time.Hour, nil},
	} {
		dev, priv := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: tc.name, State: tc.state, CreatedAt: h.svc.now().Add(-tc.age)})
		ch, err := h.svc.RefreshChallenge(ctx, dev.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = h.svc.RefreshSigned(ctx, RefreshInput{DeviceID: dev.ID, Challenge: ch, SignatureB64: signRefresh(t, priv, dev.ID, ch)})
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: RefreshSigned = %v, want %v", tc.name, err, tc.err)
		}
	}
}
