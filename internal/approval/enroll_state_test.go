package approval

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// The reasons an enrollment gives for the state of the new device, word for
// word.
const (
	noPhone     = "the person has no allowed phone"
	noNewPhone  = "no phone of the person runs an app that can confirm a device"
	hasNewPhone = "the person has a phone that can confirm it"
)

// tryEnroll mints a code for userID and enrolls a device of platform with
// it, and answers the code too.
func (h *harness) tryEnroll(t *testing.T, userID, platform string, build int) (EnrollResult, string, error) {
	t.Helper()
	channel := EnrollChannelMobile
	if platform == "browser" {
		channel = EnrollChannelBrowser
	}
	grant, err := h.svc.MintEnrollToken(context.Background(), userID, channel)
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.enrollWith(t, grant.Token, platform, build)
	return res, grant.Token, err
}

// enrollWith enrolls a device of platform with a fresh key and the code.
func (h *harness) enrollWith(t *testing.T, code, platform string, build int) (EnrollResult, error) {
	t.Helper()
	_, spki := genP256(t)
	return h.svc.Enroll(context.Background(), EnrollInput{EnrollToken: code, Name: "new " + platform, Platform: platform,
		KeyAlg: "ecdsa-p256", PublicKeyB64: spki, KeySecurityLevel: "strongbox", AttestationKind: "none",
		AppVersion: "0.1.31", AppBuild: build})
}

// TestEnrollState is the table of what a person's devices make of a new one.
func TestEnrollState(t *testing.T) {
	phone := func(build int) store.ApproverDevice {
		return store.ApproverDevice{Name: "phone", Platform: "ios", AppBuild: build}
	}
	cases := []struct {
		name   string
		kim    []store.ApproverDevice
		unseen []store.ApproverDevice // of kim too, and made no call since they were enrolled
		lee    []store.ApproverDevice
		state  string
		reason string
	}{
		{name: "no device", state: "allowed", reason: noPhone},
		{name: "browsers only", kim: []store.ApproverDevice{{Platform: "browser"}, {Platform: "browser", AppBuild: 39}}, state: "allowed", reason: noPhone},
		{name: "a phone of build 39", kim: []store.ApproverDevice{phone(39)}, state: "pending", reason: hasNewPhone},
		{name: "an android phone of a later build", kim: []store.ApproverDevice{{Platform: "android", AppBuild: 52}}, state: "pending", reason: hasNewPhone},
		{name: "a phone of build 38", kim: []store.ApproverDevice{phone(38)}, state: "allowed", reason: noNewPhone},
		{name: "a phone that reported no build", kim: []store.ApproverDevice{phone(0)}, state: "allowed", reason: noNewPhone},
		{name: "a phone of build 39 that never called", unseen: []store.ApproverDevice{phone(39)}, state: "allowed", reason: noNewPhone},
		{name: "one that never called and one that did", kim: []store.ApproverDevice{phone(39)}, unseen: []store.ApproverDevice{phone(39)}, state: "pending", reason: hasNewPhone},
		{name: "one that never called and an older one that did", kim: []store.ApproverDevice{phone(38)}, unseen: []store.ApproverDevice{phone(39)}, state: "allowed", reason: noNewPhone},
		{name: "an old phone and a new one", kim: []store.ApproverDevice{phone(30), phone(39)}, state: "pending", reason: hasNewPhone},
		{name: "a device of a platform nobody knows", kim: []store.ApproverDevice{{Platform: "toaster", AppBuild: 39}}, state: "allowed", reason: noPhone},
		{name: "a waiting phone of build 39 allows nobody", kim: []store.ApproverDevice{{Platform: "ios", AppBuild: 39, State: "pending"}}, state: "allowed", reason: noPhone},
		{name: "a denied phone of build 39 allows nobody", kim: []store.ApproverDevice{{Platform: "ios", AppBuild: 39, State: "ended"}}, state: "allowed", reason: noPhone},
		{name: "a phone of another person", lee: []store.ApproverDevice{phone(39)}, state: "allowed", reason: noPhone},
		{name: "a phone, and only a waiting phone of another person", kim: []store.ApproverDevice{phone(39)},
			lee: []store.ApproverDevice{{Platform: "ios", AppBuild: 39, State: "pending"}}, state: "pending", reason: hasNewPhone},
	}
	for _, tc := range cases {
		for _, platform := range []string{"android", "browser"} {
			t.Run(tc.name+", a new "+platform, func(t *testing.T) {
				h := newHarness(t)
				kim, lee := h.seedUser(t, "kim"), h.seedUser(t, "lee")
				for _, d := range tc.kim {
					d.UserID = kim.ID
					h.putDevice(t, d)
				}
				for _, d := range tc.unseen {
					d.UserID = kim.ID
					h.putUnseen(t, d)
				}
				for _, d := range tc.lee {
					d.UserID = lee.ID
					h.putDevice(t, d)
				}
				before := time.Now()
				res, _, err := h.tryEnroll(t, kim.ID, platform, 39)
				if err != nil {
					t.Fatalf("Enroll: %v", err)
				}
				if res.State != tc.state || res.Reason != tc.reason || h.stateOf(t, res.DeviceID) != tc.state {
					t.Errorf("Enroll = %q because %q, and the row reads %q; want %q because %q",
						res.State, res.Reason, h.stateOf(t, res.DeviceID), tc.state, tc.reason)
				}
				if tc.state == "allowed" {
					if !res.PendingUntil.IsZero() {
						t.Errorf("an allowed device waits until %v, want no time", res.PendingUntil)
					}
					return
				}
				if left := res.PendingUntil.Sub(before); left < 14*time.Minute+58*time.Second || left > 15*time.Minute+5*time.Second {
					t.Errorf("the device waits %v, want 15 minutes", left)
				}
				if d, err := h.st.Approvers().GetDevice(context.Background(), res.DeviceID); err != nil || !WaitEnds(d).Equal(res.PendingUntil) {
					t.Errorf("the stored device waits until %v, %v; want the %v of the answer", WaitEnds(d), err, res.PendingUntil)
				}
			})
		}
	}
}

// TestEnrollWaitingPlace pins that one new device of a person waits at a
// time, that a refusal leaves the code unspent, and that a device that
// stopped waiting keeps the place until its 15 minutes are over.
func TestEnrollWaitingPlace(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		holder store.ApproverDevice
		age    time.Duration
		held   bool
	}{
		{"a waiting device holds the place", store.ApproverDevice{State: "pending"}, time.Minute, true},
		{"a denied or cancelled device holds it", store.ApproverDevice{State: "ended", Platform: "browser"}, time.Minute, true},
		{"a waiting device in its last second", store.ApproverDevice{State: "pending"}, 15*time.Minute - 2*time.Second, true},
		{"a waiting device past its 15 minutes", store.ApproverDevice{State: "pending"}, 15 * time.Minute, false},
		{"a denied device past its 15 minutes", store.ApproverDevice{State: "ended"}, 15 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			kim := h.seedUser(t, "kim")
			at := time.Now()
			h.svc.now = func() time.Time { return at }
			h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Platform: "ios", AppBuild: confirmBuild})
			tc.holder.UserID, tc.holder.CreatedAt = kim.ID, at.Add(-tc.age)
			holder, _ := h.putDevice(t, tc.holder)

			res, code, err := h.tryEnroll(t, kim.ID, "browser", 0)
			place, held, perr := h.svc.WaitingPlace(ctx, kim.ID)
			if !tc.held {
				if err != nil || res.State != "pending" {
					t.Fatalf("Enroll = %+v, %v; want a waiting device", res, err)
				}
				return
			}
			var wait *DeviceWaitingError
			if !errors.As(err, &wait) || wait.HolderID != holder.ID || !wait.Until.Equal(WaitEnds(holder)) ||
				wait.UserID != kim.ID || wait.Username != "kim" || wait.CodeID == "" {
				t.Fatalf("Enroll = %+v, %#v; want the refusal that names the holder and its time", res, err)
			}
			if perr != nil || !held || place.ID != holder.ID {
				t.Errorf("WaitingPlace = %+v, %v, %v; want the holder", place, held, perr)
			}
			if devs, _ := h.st.Approvers().ListDevices(ctx, kim.ID); len(devs) != 2 {
				t.Errorf("a refused enrollment left %d devices, want the 2 there were", len(devs))
			}
			// The code is unspent, so it works once the place is free.
			at = at.Add(15 * time.Minute)
			if err := h.st.Approvers().DeleteDevice(ctx, holder.ID); err != nil {
				t.Fatal(err)
			}
			at = at.Add(-15 * time.Minute)
			if res, err := h.enrollWith(t, code, "browser", 0); err != nil || res.State != "pending" {
				t.Errorf("the same code after the place freed = %+v, %v; want a waiting device", res, err)
			}
		})
	}

	t.Run("a person without such a phone has no waiting place", func(t *testing.T) {
		h := newHarness(t)
		kim := h.seedUser(t, "kim")
		h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Platform: "ios", AppBuild: 38})
		h.putDevice(t, store.ApproverDevice{UserID: kim.ID, State: "pending"})
		if _, held, err := h.svc.WaitingPlace(ctx, kim.ID); err != nil || held {
			t.Errorf("WaitingPlace = %v, %v; want it free", held, err)
		}
		if res, _, err := h.tryEnroll(t, kim.ID, "browser", 0); err != nil || res.State != "allowed" {
			t.Errorf("Enroll = %+v, %v; want an allowed device", res, err)
		}
	})

	t.Run("of two holders the later one counts", func(t *testing.T) {
		h := newHarness(t)
		kim := h.seedUser(t, "kim")
		at := h.svc.now()
		h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Platform: "ios", AppBuild: confirmBuild})
		later, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, State: "ended", CreatedAt: at.Add(-time.Minute)})
		h.putDevice(t, store.ApproverDevice{UserID: kim.ID, State: "pending", CreatedAt: at.Add(-5 * time.Minute)})
		if place, held, err := h.svc.WaitingPlace(ctx, kim.ID); err != nil || !held || place.ID != later.ID {
			t.Errorf("WaitingPlace = %+v, %v, %v; want the device that was enrolled last", place, held, err)
		}
	})

	// A code that opens nothing keeps its own refusal and says nothing of
	// the person's devices.
	t.Run("a code of the wrong kind or of a locked person", func(t *testing.T) {
		h := newHarness(t)
		kim := h.seedUser(t, "kim")
		h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Platform: "ios", AppBuild: confirmBuild})
		h.putDevice(t, store.ApproverDevice{UserID: kim.ID, State: "pending"})
		grant, err := h.svc.MintEnrollToken(ctx, kim.ID, EnrollChannelMobile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.enrollWith(t, grant.Token, "browser", 0); !errors.Is(err, ErrEnrollTokenInvalid) {
			t.Errorf("a phone code for a browser = %v, want ErrEnrollTokenInvalid", err)
		}
		if _, err := h.enrollWith(t, grant.Token, "ios", 39); !errors.Is(err, ErrEnrollTokenUsed) {
			t.Errorf("the same code again = %v, want ErrEnrollTokenUsed", err)
		}
		h.svc.UserBlocked = func(string) bool { return true }
		if _, _, err := h.tryEnroll(t, kim.ID, "ios", 39); !errors.Is(err, ErrEnrollTokenInvalid) {
			t.Errorf("a code of a locked person = %v, want ErrEnrollTokenInvalid", err)
		}
		if _, err := h.enrollWith(t, "no such code", "ios", 39); !errors.Is(err, ErrEnrollTokenInvalid) {
			t.Errorf("an unknown code = %v, want ErrEnrollTokenInvalid", err)
		}
	})
}

// TestEnrollNameWithoutOwnCode pins that a new device cannot carry its own
// six digits in its name, in any script and however they are split, and
// that a name with other digits stays as it is.
func TestEnrollNameWithoutOwnCode(t *testing.T) {
	key := readDeviceVectors(t).Keys[1]
	if key.Code != "558699" {
		t.Fatalf("the second key shows %s, and the names below hold 558699", key.Code)
	}
	h := newHarness(t)
	kim := h.seedUser(t, "kim")
	for _, tc := range []struct{ name, sent, kept string }{
		{"the code", "558699", ""},
		{"the code in a sentence", "Type 558699 to finish pairing", "Type  to finish pairing"},
		{"the code as it is shown", "Pixel (558 699)", "Pixel ( )"},
		{"the code split by words", "First 558 and then 699", "First  and then"},
		{"other digits before it", "Pixel 8 558699", "Pixel"},
		{"full-width digits", "Pixel 558699", "Pixel"},
		{"Arabic digits", "Pixel ٥٥٨٦٩٩", "Pixel"},
		{"circled and raised digits", "Pixel ⑤⑤⑧⁶⁹⁹", "Pixel"},
		{"mathematical digits", "Pixel 𝟓𝟓𝟖𝟼𝟿𝟿", "Pixel"},
		{"the digits in another order", "Pixel 699558", "Pixel 699558"},
		{"five of the digits", "Pixel 55869", "Pixel 55869"},
		{"another device's name", "Lena's iPhone 17", "Lena's iPhone 17"},
	} {
		grant, err := h.svc.MintEnrollToken(context.Background(), kim.ID, EnrollChannelBrowser)
		if err != nil {
			t.Fatal(err)
		}
		res, err := h.svc.Enroll(context.Background(), EnrollInput{EnrollToken: grant.Token, Name: tc.sent, Platform: "browser", PublicKeyB64: key.PublicKey})
		if err != nil {
			t.Fatalf("%s: Enroll = %v, want no refusal for a name", tc.name, err)
		}
		dev, err := h.st.Approvers().GetDevice(context.Background(), res.DeviceID)
		if err != nil || dev.Name != tc.kept || res.Name != tc.kept {
			t.Errorf("%s: strazad keeps %q and answers %q, %v; want %q", tc.name, dev.Name, res.Name, err, tc.kept)
		}
	}
}

// TestEnrollDeviceName pins the name strazad keeps of what a device calls
// itself, which the phone that confirms it shows beside Allow. No name
// refuses the device.
func TestEnrollDeviceName(t *testing.T) {
	const wide = "\U0001F4F1" // four bytes in UTF-8
	h := newHarness(t)
	kim := h.seedUser(t, "kim")
	for _, tc := range []struct{ name, sent, kept string }{
		{"an ordinary name", "Lena's iPhone 17 (work)", "Lena's iPhone 17 (work)"},
		{"a name in another script", "Телефон Лены", "Телефон Лены"},
		{"64 characters of four bytes", strings.Repeat(wide, 64), strings.Repeat(wide, 64)},
		{"65 characters of four bytes", strings.Repeat(wide, 65), strings.Repeat(wide, 64)},
		{"a megabyte", strings.Repeat("x", 1<<20), strings.Repeat("x", 64)},
		{"a right-to-left override", "Pixel \u202e8 lexiP", "Pixel 8 lexiP"},
		{"a newline", "Pixel 8\nAllowed", "Pixel 8Allowed"},
		{"a line and a paragraph separator", "Pixel\u2028 8\u2029", "Pixel 8"},
		{"a zero-width space and a byte order mark", "\ufeffPi\u200bxel 8", "Pixel 8"},
		{"a NUL character", "Pixel\x00 8", "Pixel 8"},
		{"only control characters", "\x00\x07\n\t\x7f\u0085", ""},
		{"spaces around it, one behind a dropped character", " \u200b \tPixel 8 \u202c ", "Pixel 8"},
		{"a space at the cut", strings.Repeat("x", 63) + " yz", strings.Repeat("x", 63)},
		{"no name", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant, err := h.svc.MintEnrollToken(context.Background(), kim.ID, EnrollChannelBrowser)
			if err != nil {
				t.Fatal(err)
			}
			_, spki := genP256(t)
			res, err := h.svc.Enroll(context.Background(), EnrollInput{EnrollToken: grant.Token, Name: tc.sent, Platform: "browser", PublicKeyB64: spki})
			if err != nil {
				t.Fatalf("Enroll = %v, want no refusal for a name", err)
			}
			d, err := h.st.Approvers().GetDevice(context.Background(), res.DeviceID)
			if err != nil || d.Name != tc.kept || res.Name != tc.kept {
				t.Errorf("the row keeps %q and the answer names %q, %v; want %q", d.Name, res.Name, err, tc.kept)
			}
		})
	}
}

// TestSweepWaitingDevices pins what the sweep removes: a pending device past
// its 15 minutes, which the callback hears once, and an ended one, which it
// does not hear. An allowed device and a young waiting one stay.
func TestSweepWaitingDevices(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	kim := h.seedUser(t, "kim")
	at := h.svc.now()
	old := at.Add(-15*time.Minute - time.Second)
	waited, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "waited", State: "pending", CreatedAt: old})
	ended, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "ended", State: "ended", CreatedAt: old})
	allowed, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "allowed", CreatedAt: old})
	young, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "young", State: "pending", CreatedAt: at.Add(-14 * time.Minute)})

	var mu sync.Mutex
	var heard []string
	h.svc.OnWaitExpired = func(_ context.Context, d store.ApproverDevice) ([]store.OutboxEvent, error) {
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, d.ID+" "+d.UserID+" "+d.Name)
		return nil, nil
	}
	h.svc.sweepWaitingDevices(ctx)
	h.svc.sweepWaitingDevices(ctx)

	if want := []string{waited.ID + " " + kim.ID + " waited"}; !slices.Equal(heard, want) {
		t.Errorf("the callback heard %q, want %q", heard, want)
	}
	for id, want := range map[string]string{waited.ID: "gone", ended.ID: "gone", allowed.ID: "allowed", young.ID: "pending"} {
		if got := h.stateOf(t, id); got != want {
			t.Errorf("after the sweep %s reads %q, want %q", id, got, want)
		}
	}

	// A service without the callback still removes the device.
	h.svc.OnWaitExpired = nil
	bare, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, State: "pending", CreatedAt: old})
	h.svc.sweepWaitingDevices(ctx)
	if got := h.stateOf(t, bare.ID); got != "gone" {
		t.Errorf("a sweep without the callback left the device %q, want it gone", got)
	}
}

// TestSweptDeviceStandsWithItsRecords pins that the sweep removes a device
// that waited to the end with its records or not at all: one whose records
// cannot be made or written stays for the next sweep, holds no other device
// back, and then goes with one record.
func TestSweptDeviceStandsWithItsRecords(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.st.Outbox().Insert(ctx, store.OutboxEvent{ID: "taken", Subject: "x.taken", CE: "{}"}); err != nil {
		t.Fatal(err)
	}
	kim := h.seedUser(t, "kim")
	old := h.svc.now().Add(-16 * time.Minute)
	put := func(name string) string {
		d, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: name, State: "pending", CreatedAt: old})
		return d.ID
	}
	unmade, refused, fine := put("unmade"), put("refused"), put("fine")
	broken := true
	h.svc.OnWaitExpired = func(ctx context.Context, d store.ApproverDevice) ([]store.OutboxEvent, error) {
		// The server reads the owner's name here, so the store must answer.
		if _, err := h.st.Users().GetByID(ctx, d.UserID); err != nil {
			return nil, err
		}
		ev := store.OutboxEvent{Subject: "x.gone", CE: `{"device":"` + d.ID + `"}`}
		if broken && d.ID == unmade {
			return nil, errors.New("the record cannot be made")
		}
		if broken && d.ID == refused {
			return []store.OutboxEvent{ev, {ID: "taken", Subject: "x.gone", CE: "{}"}}, nil
		}
		return []store.OutboxEvent{ev}, nil
	}
	recorded := func() map[string]int {
		rows, err := h.st.Outbox().ListRecent(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		n := map[string]int{}
		for _, r := range rows {
			for _, id := range []string{unmade, refused, fine} {
				if strings.Contains(r.CE, id) {
					n[id]++
				}
			}
		}
		return n
	}

	h.svc.sweepWaitingDevices(ctx)
	if a, b, c := h.stateOf(t, unmade), h.stateOf(t, refused), h.stateOf(t, fine); a != "pending" || b != "pending" || c != "gone" {
		t.Errorf("after the sweep without records the devices read %s, %s and %s, want pending, pending and gone", a, b, c)
	}
	if n := recorded(); n[unmade] != 0 || n[refused] != 0 || n[fine] != 1 {
		t.Errorf("the sweep wrote %v, want one record of %s alone", n, fine)
	}
	broken = false
	h.svc.sweepWaitingDevices(ctx)
	h.svc.sweepWaitingDevices(ctx)
	for _, id := range []string{unmade, refused, fine} {
		if got, n := h.stateOf(t, id), recorded()[id]; got != "gone" || n != 1 {
			t.Errorf("after the next sweep %s reads %s with %d records, want gone with one", id, got, n)
		}
	}
}

// TestDeviceRequestPush pins who is rung for a new device: every route of
// each phone of the person that can confirm it, with kind decide and the
// new device's id, and nobody else.
func TestDeviceRequestPush(t *testing.T) {
	h := newHarness(t)
	rec := attachPush(t, h)
	ctx := context.Background()
	kim, lee := h.seedUser(t, "kim"), h.seedUser(t, "lee")
	route := func(d store.ApproverDevice, routes ...string) store.ApproverDevice {
		t.Helper()
		d, _ = h.putDevice(t, d)
		for _, r := range routes {
			kind := "fcm"
			if r == "apns" {
				kind = "apns"
			}
			if err := h.st.Approvers().UpsertPush(ctx, store.ApproverPush{DeviceID: d.ID, Kind: kind, TokenOrEndpoint: d.Name + " " + r}); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	one := route(store.ApproverDevice{UserID: kim.ID, Name: "one", Platform: "ios", AppBuild: confirmBuild}, "fcm", "apns")
	two := route(store.ApproverDevice{UserID: kim.ID, Name: "two", AppBuild: confirmBuild + 1}, "fcm")
	route(store.ApproverDevice{UserID: kim.ID, Name: "old app", AppBuild: confirmBuild - 1}, "fcm")
	route(store.ApproverDevice{UserID: kim.ID, Name: "browser", Platform: "browser", AppBuild: confirmBuild}, "fcm")
	route(store.ApproverDevice{UserID: kim.ID, Name: "denied", AppBuild: confirmBuild, State: "ended"}, "fcm")
	route(store.ApproverDevice{UserID: lee.ID, Name: "of lee", AppBuild: confirmBuild}, "fcm")
	waits := route(store.ApproverDevice{UserID: kim.ID, Name: "new", AppBuild: confirmBuild, State: "pending"}, "fcm")

	h.svc.AnnounceDevice(waits.ID, kim.ID, WaitEnds(waits))
	got := waitPush(t, rec, 3, 5*time.Second)
	assertNoPush(t, rec, 100*time.Millisecond)
	var tokens []string
	for _, p := range got {
		if p.kind != "decide" || p.ref != waits.ID || p.user != kim.ID || (p.device != one.ID && p.device != two.ID) {
			t.Errorf("push %+v, want kind decide with the new device's id to a phone of kim that can confirm it", p)
		}
		tokens = append(tokens, p.token)
	}
	slices.Sort(tokens)
	if !slices.Equal(tokens, []string{"one apns", "one fcm", "two fcm"}) {
		t.Errorf("the push went to %q, want each route of the two phones once", tokens)
	}

	// Without a push channel nothing is sent and nothing fails.
	h.svc.push = nil
	h.svc.AnnounceDevice(waits.ID, kim.ID, WaitEnds(waits))
}
