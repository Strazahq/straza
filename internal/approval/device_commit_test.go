package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// deviceHooks stand between a service and the writes and reads of an
// approver device. A nil hook passes the call through.
type deviceHooks struct {
	store.Store
	setState func(ctx context.Context, commit func() (bool, error)) (bool, error)
	spend    func(ctx context.Context) // before an enroll code is spent
	spent    func()                    // after an enroll code was spent
	insert   func(ctx context.Context, commit func() error) error
	read     error
}

func (h *deviceHooks) Approvers() store.ApproverRepo { return hookedDevices{h.Store.Approvers(), h} }

type hookedDevices struct {
	store.ApproverRepo
	h *deviceHooks
}

func (r hookedDevices) SetDeviceState(ctx context.Context, id, from, to string, events ...store.OutboxEvent) (bool, error) {
	commit := func() (bool, error) { return r.ApproverRepo.SetDeviceState(ctx, id, from, to, events...) }
	if r.h.setState == nil {
		return commit()
	}
	return r.h.setState(ctx, commit)
}

func (r hookedDevices) ConsumeEnrollToken(ctx context.Context, hash string, at time.Time) (store.ApproverEnrollToken, error) {
	if r.h.spend != nil {
		r.h.spend(ctx)
	}
	tok, err := r.ApproverRepo.ConsumeEnrollToken(ctx, hash, at)
	if r.h.spent != nil {
		r.h.spent()
	}
	return tok, err
}

func (r hookedDevices) InsertDevice(ctx context.Context, d store.ApproverDevice, events ...store.OutboxEvent) (store.ApproverDevice, error) {
	if r.h.insert == nil {
		return r.ApproverRepo.InsertDevice(ctx, d, events...)
	}
	stored := d
	err := r.h.insert(ctx, func() (err error) {
		stored, err = r.ApproverRepo.InsertDevice(ctx, d, events...)
		return err
	})
	return stored, err
}

func (r hookedDevices) GetDevice(ctx context.Context, id string) (store.ApproverDevice, error) {
	if r.h.read != nil {
		return store.ApproverDevice{}, r.h.read
	}
	return r.ApproverRepo.GetDevice(ctx, id)
}

// errLost is a write whose answer the connection lost.
var errLost = errors.New("unexpected EOF")

// userReads answers err to the first fails reads of a user.
type userReads struct {
	store.Store
	fails int
	err   error
}

func (s *userReads) Users() store.UserRepo { return countedUsers{s.Store.Users(), s} }

type countedUsers struct {
	store.UserRepo
	s *userReads
}

func (r countedUsers) GetByID(ctx context.Context, id string) (store.User, error) {
	if r.s.fails > 0 {
		r.s.fails--
		return store.User{}, r.s.err
	}
	return r.UserRepo.GetByID(ctx, id)
}

// TestEnrollHeldPlaceUserUnread pins that a database fault never passes a
// held waiting place: when the person cannot be read, the enrollment
// answers the fault, stores no device and leaves the code unspent. A person
// who is gone keeps the answer of a code that opens nothing.
func TestEnrollHeldPlaceUserUnread(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		want  error
		again error // the same code once the store answers
	}{
		{"the store fails", pgDown, pgDown, nil},
		{"the request ends", context.Canceled, context.Canceled, nil},
		{"the person is gone", store.ErrNotFound, ErrEnrollTokenInvalid, ErrEnrollTokenUsed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			kim := h.seedUser(t, "kim")
			h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "phone", Platform: "ios", AppBuild: confirmBuild})
			holder, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "holder", State: store.ApproverPending})
			grant, err := h.svc.MintEnrollToken(context.Background(), kim.ID, EnrollChannelBrowser)
			if err != nil {
				t.Fatal(err)
			}
			reads := 1
			if errors.Is(tc.err, store.ErrNotFound) {
				reads = 2 // the person stays gone for the spend
			}
			h.svc.st = &userReads{h.st, reads, tc.err}
			res, err := h.enrollWith(t, grant.Token, "browser", 0)
			if !errors.Is(err, tc.want) {
				t.Errorf("Enroll = %+v, %v; want %v", res, err, tc.want)
			}
			if devs, _ := h.st.Approvers().ListDevices(context.Background(), kim.ID); len(devs) != 2 {
				t.Errorf("%d devices stand, want the phone and the holder", len(devs))
			}
			h.svc.st = h.st
			if err := h.st.Approvers().DeleteDevice(context.Background(), holder.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := h.enrollWith(t, grant.Token, "browser", 0); !errors.Is(err, tc.again) {
				t.Errorf("the code once the place is free = %v, want %v", err, tc.again)
			}
		})
	}
}

// answerEvent is the event of a test's answer to a new device.
func answerEvent(by, state string) store.OutboxEvent {
	return store.OutboxEvent{Subject: "x.answer", CE: by + " " + state}
}

// answerEvents are the events of the answers that are in the outbox.
func answerEvents(t *testing.T, st store.Store) []string {
	t.Helper()
	rows, err := st.Outbox().ListRecent(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range slices.Backward(rows) {
		if r.Subject == "x.answer" {
			out = append(out, r.CE)
		}
	}
	return out
}

// verdictOf is phone's signed verdict on dev, with the event of the answer.
func verdictOf(t *testing.T, h *harness, phone, dev store.ApproverDevice, sign func(msg string) string, verdict string) DeviceVerdict {
	t.Helper()
	ts := h.svc.now().Unix()
	return DeviceVerdict{DeviceID: dev.ID, Verdict: verdict, TS: ts, CallerID: phone.ID, UserID: phone.UserID,
		SignatureB64: sign(allowDeviceMessage(verdict, dev.ID, fingerprintOf(t, dev.PublicKey), ts)),
		Events: func(a DeviceAnswer) ([]store.OutboxEvent, error) {
			return []store.OutboxEvent{answerEvent(a.By.Name, a.Device.State)}, nil
		}}
}

// TestAllowDeviceAnswerLost pins what a phone is told and what is recorded
// when the store fails the write of its answer, alone and while another
// answer lands at the same instant: the phone is told what the device then
// is, and the outbox holds one event for the one change, by whoever made it.
func TestAllowDeviceAnswerLost(t *testing.T) {
	// other lands state as another answer does, by the phone other or, with
	// no event of a phone, by the device itself.
	other := func(t *testing.T, h *harness, id, state string, events ...store.OutboxEvent) {
		t.Helper()
		if won, err := h.st.Approvers().SetDeviceState(context.Background(), id, "pending", state, events...); err != nil || !won {
			t.Fatalf("the other answer = %v, %v", won, err)
		}
	}
	type hook func(t *testing.T, h *harness, hooks *deviceHooks, id string, commit func() (bool, error)) (bool, error)
	refused := func(state string, events ...store.OutboxEvent) hook {
		return func(t *testing.T, h *harness, _ *deviceHooks, id string, _ func() (bool, error)) (bool, error) {
			other(t, h, id, state, events...)
			return false, errLost
		}
	}
	lost := func(t *testing.T, _ *harness, _ *deviceHooks, _ string, commit func() (bool, error)) (bool, error) {
		if won, err := commit(); err != nil || !won {
			t.Fatalf("the commit = %v, %v", won, err)
		}
		return false, errLost
	}
	for _, tc := range []struct {
		name, verdict string
		write         hook
		err           error
		reads         string
		events        []string
	}{
		{"an allow that landed", "allow", lost, nil, "allowed", []string{"Pixel 7 allowed"}},
		{"a deny that landed", "deny", lost, nil, "ended", []string{"Pixel 7 ended"}},
		{"an allow that did not land", "allow", func(*testing.T, *harness, *deviceHooks, string, func() (bool, error)) (bool, error) {
			return false, errLost
		}, errLost, "pending", nil},
		{"an allow that did not land, beside another phone's allow", "allow", refused("allowed", answerEvent("iPad", "allowed")),
			nil, "allowed", []string{"iPad allowed"}},
		{"an allow that did not land, beside another phone's deny", "allow", refused("ended", answerEvent("iPad", "ended")),
			ErrNoWaitingDevice, "ended", []string{"iPad ended"}},
		{"a deny that did not land, beside another phone's allow", "deny", refused("allowed", answerEvent("iPad", "allowed")),
			ErrDeviceAllowed, "allowed", []string{"iPad allowed"}},
		{"a deny that did not land, beside the device's own cancel", "deny", refused("ended"), nil, "ended", nil},
		{"an allow that crossed another phone's allow and got its answer", "allow",
			func(t *testing.T, h *harness, _ *deviceHooks, id string, commit func() (bool, error)) (bool, error) {
				other(t, h, id, "allowed", answerEvent("iPad", "allowed"))
				return commit()
			}, ErrDeviceAllowed, "allowed", []string{"iPad allowed"}},
		{"an allow of a device that was removed at that instant", "allow",
			func(t *testing.T, h *harness, _ *deviceHooks, id string, _ func() (bool, error)) (bool, error) {
				if err := h.st.Approvers().DeleteDevice(context.Background(), id); err != nil {
					t.Fatal(err)
				}
				return false, errLost
			}, ErrNoWaitingDevice, "gone", nil},
		{"an allow that landed while the store cannot be read", "allow",
			func(t *testing.T, h *harness, hooks *deviceHooks, id string, commit func() (bool, error)) (bool, error) {
				hooks.read = pgDown
				return lost(t, h, hooks, id, commit)
			}, errLost, "allowed", []string{"Pixel 7 allowed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			kim := h.seedUser(t, "kim")
			phone, key := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 7", AppBuild: confirmBuild})
			waits, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 8", State: store.ApproverPending})
			hooks := &deviceHooks{Store: h.st}
			hooks.setState = func(_ context.Context, commit func() (bool, error)) (bool, error) {
				return tc.write(t, h, hooks, waits.ID, commit)
			}
			h.svc.st = hooks
			in := verdictOf(t, h, phone, waits, func(msg string) string { return signText(t, key, msg) }, tc.verdict)
			got, err := h.svc.AllowDevice(context.Background(), in)
			if !errors.Is(err, tc.err) || (tc.err == nil && got.Device.State != tc.reads) {
				t.Errorf("AllowDevice = %+v, %v; want %s, %v", got.Device, err, tc.reads, tc.err)
			}
			if s := h.stateOf(t, waits.ID); s != tc.reads {
				t.Errorf("the new device reads %q, want %q", s, tc.reads)
			}
			if evs := answerEvents(t, h.st); !slices.Equal(evs, tc.events) {
				t.Errorf("the events = %v, want %v", evs, tc.events)
			}

			// The phone tries once more. Nothing it hears then adds an event
			// for a change that has one.
			hooks.read, hooks.setState = nil, nil
			if _, err := h.svc.AllowDevice(context.Background(), in); (err == nil) != (tc.reads == "pending") {
				t.Errorf("the second try = %v, want it to count only when the first changed nothing", err)
			}
			want := tc.events
			if tc.reads == "pending" {
				want = []string{"Pixel 7 allowed"}
			}
			if evs := answerEvents(t, h.st); !slices.Equal(evs, want) {
				t.Errorf("the events after the second try = %v, want %v", evs, want)
			}
		})
	}

	t.Run("an answer whose records cannot be built", func(t *testing.T) {
		h := newHarness(t)
		kim := h.seedUser(t, "kim")
		phone, key := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 7", AppBuild: confirmBuild})
		waits, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 8", State: store.ApproverPending})
		in := verdictOf(t, h, phone, waits, func(msg string) string { return signText(t, key, msg) }, "allow")
		in.Events = func(DeviceAnswer) ([]store.OutboxEvent, error) { return nil, errLost }
		if _, err := h.svc.AllowDevice(context.Background(), in); !errors.Is(err, errLost) || h.stateOf(t, waits.ID) != "pending" {
			t.Errorf("AllowDevice = %v and the device reads %q, want the error and pending", err, h.stateOf(t, waits.ID))
		}
	})
}

// TestAllowDeviceOutlivesItsCaller pins that a phone which leaves while its
// answer is written never leaves a changed device behind an error, whenever
// it leaves.
func TestAllowDeviceOutlivesItsCaller(t *testing.T) {
	h := newHarness(t)
	kim := h.seedUser(t, "kim")
	phone, key := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 7", AppBuild: confirmBuild})
	sign := func(msg string) string { return signText(t, key, msg) }
	hooks := &deviceHooks{Store: h.st}
	h.svc.st = hooks
	changed := 0
	for i := range 301 {
		waits, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 8", State: store.ApproverPending})
		in := verdictOf(t, h, phone, waits, sign, "allow")
		ctx, cancel := context.WithCancel(context.Background())
		hooks.setState = nil
		if i == 0 {
			// The first leaves at the write itself.
			hooks.setState = func(wctx context.Context, commit func() (bool, error)) (bool, error) {
				cancel()
				if _, bounded := wctx.Deadline(); !bounded || wctx.Err() != nil {
					t.Errorf("the write runs with the deadline %v and the error %v, want a bound and none", bounded, wctx.Err())
				}
				return commit()
			}
		} else {
			time.AfterFunc(time.Duration(i*2)*time.Microsecond, cancel)
		}
		_, err := h.svc.AllowDevice(ctx, in)
		cancel()
		state := h.stateOf(t, waits.ID)
		if (err == nil) != (state == "allowed") || (i == 0 && err != nil) {
			t.Fatalf("round %d: AllowDevice = %v and the device reads %q", i, err, state)
		}
		if state == "allowed" {
			changed++
		}
	}
	if evs := answerEvents(t, h.st); len(evs) != changed {
		t.Errorf("%d devices were allowed and %d events written, want one each", changed, len(evs))
	}
}

// TestAllowDeviceOnceRecorded pins one event for one change while many
// phones answer the same device at once.
func TestAllowDeviceOnceRecorded(t *testing.T) {
	h := newHarness(t)
	kim := h.seedUser(t, "kim")
	waits, _ := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: "Pixel 8", State: store.ApproverPending})
	var in []DeviceVerdict
	for i := range 12 {
		phone, key := h.putDevice(t, store.ApproverDevice{UserID: kim.ID, Name: fmt.Sprintf("phone-%d", i), AppBuild: confirmBuild})
		in = append(in, verdictOf(t, h, phone, waits, func(msg string) string { return signText(t, key, msg) }, []string{"allow", "deny"}[i%2]))
	}
	var wg sync.WaitGroup
	for _, v := range in {
		wg.Go(func() { _, _ = h.svc.AllowDevice(context.Background(), v) })
	}
	wg.Wait()
	evs := answerEvents(t, h.st)
	if len(evs) != 1 || !strings.HasSuffix(evs[0], " "+h.stateOf(t, waits.ID)) {
		t.Errorf("the events = %v and the device reads %q, want one event with that state", evs, h.stateOf(t, waits.ID))
	}
}

// TestEnrollInsertLost pins what stands of a new device when the store fails
// its insert, whose code is spent by then: a device stands with its record
// or not at all, and one that landed is enrolled as if there were no error,
// unless it cannot be read either.
func TestEnrollInsertLost(t *testing.T) {
	land := func(_ context.Context, commit func() error) error {
		if err := commit(); err != nil {
			return err
		}
		return errLost
	}
	fail := func(context.Context, func() error) error { return errLost }
	for _, tc := range []struct {
		name    string
		insert  func(context.Context, func() error) error
		read    error
		err     error
		devices int
	}{
		{"it landed", land, nil, nil, 1},
		{"it did not land", fail, nil, errLost, 0},
		{"it landed and cannot be read", land, pgDown, errLost, 1},
		{"it did not land and cannot be read", fail, pgDown, errLost, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			kim := h.seedUser(t, "kim")
			h.svc.st = &deviceHooks{Store: h.st, read: tc.read, insert: tc.insert}
			grant, err := h.svc.MintEnrollToken(context.Background(), kim.ID, EnrollChannelMobile)
			if err != nil {
				t.Fatal(err)
			}
			_, spki := genP256(t)
			in := EnrollInput{EnrollToken: grant.Token, Name: "Pixel 8", Platform: "android", KeyAlg: "ecdsa-p256", PublicKeyB64: spki,
				Events: func(r EnrollResult) ([]store.OutboxEvent, error) {
					return []store.OutboxEvent{answerEvent(r.DeviceID, r.State)}, nil
				}}
			res, err := h.svc.Enroll(context.Background(), in)
			if !errors.Is(err, tc.err) {
				t.Fatalf("Enroll = %+v, %v; want %v", res, err, tc.err)
			}
			devs, lerr := h.st.Approvers().ListDevices(context.Background(), kim.ID)
			if lerr != nil || len(devs) != tc.devices {
				t.Fatalf("%d devices stand, %v; want %d", len(devs), lerr, tc.devices)
			}
			var want []string
			for _, d := range devs {
				want = append(want, d.ID+" allowed")
			}
			if evs := answerEvents(t, h.st); !slices.Equal(evs, want) {
				t.Errorf("the events = %v, want %v", evs, want)
			}
			if err == nil && (res.DeviceID != devs[0].ID || res.State != "allowed" || res.Reason != noPhone || res.Username != "kim" || res.Name != "Pixel 8") {
				t.Errorf("Enroll = %+v, want the stored device %s", res, devs[0].ID)
			}
			if err != nil && !strings.Contains(err.Error(), "apd_") {
				t.Errorf("the error %q names no device id", err)
			}
			h.svc.st = h.st
			if _, err := h.svc.Enroll(context.Background(), in); !errors.Is(err, ErrEnrollTokenUsed) {
				t.Errorf("the code again = %v, want ErrEnrollTokenUsed", err)
			}
		})
	}

	t.Run("its records cannot be built", func(t *testing.T) {
		h := newHarness(t)
		kim := h.seedUser(t, "kim")
		grant, err := h.svc.MintEnrollToken(context.Background(), kim.ID, EnrollChannelMobile)
		if err != nil {
			t.Fatal(err)
		}
		_, spki := genP256(t)
		_, err = h.svc.Enroll(context.Background(), EnrollInput{EnrollToken: grant.Token, Name: "Pixel 8", Platform: "android", KeyAlg: "ecdsa-p256",
			PublicKeyB64: spki, Events: func(EnrollResult) ([]store.OutboxEvent, error) { return nil, errLost }})
		if devs, lerr := h.st.Approvers().ListDevices(context.Background(), kim.ID); !errors.Is(err, errLost) || lerr != nil || len(devs) != 0 {
			t.Errorf("Enroll = %v and %d devices stand, %v; want the error and none", err, len(devs), lerr)
		}
	})
}

// TestEnrollNeverSpendsForALeavingClient pins that a client which leaves at
// any moment of its enrollment finds its code unspent or its device stored,
// never a spent code without a device.
func TestEnrollNeverSpendsForALeavingClient(t *testing.T) {
	h := newHarness(t)
	kim := h.seedUser(t, "kim")
	stored := 0
	for i := range 301 {
		grant, err := h.svc.MintEnrollToken(context.Background(), kim.ID, EnrollChannelMobile)
		if err != nil {
			t.Fatal(err)
		}
		_, spki := genP256(t)
		ctx, cancel := context.WithCancel(context.Background())
		if i == 0 {
			// The first leaves at the spend itself.
			h.svc.st = &deviceHooks{Store: h.st, spend: func(sctx context.Context) {
				cancel()
				if _, bounded := sctx.Deadline(); !bounded || sctx.Err() != nil {
					t.Errorf("the spend runs with the deadline %v and the error %v, want a bound and none", bounded, sctx.Err())
				}
			}}
		} else {
			h.svc.st = h.st
			time.AfterFunc(time.Duration(i*2)*time.Microsecond, cancel)
		}
		_, err = h.svc.Enroll(ctx, EnrollInput{EnrollToken: grant.Token, Name: "Pixel 8", Platform: "android", KeyAlg: "ecdsa-p256", PublicKeyB64: spki})
		cancel()
		code, cerr := h.st.Approvers().GetEnrollToken(context.Background(), sha256hex(grant.Token))
		devs, derr := h.st.Approvers().ListDevices(context.Background(), kim.ID)
		if cerr != nil || derr != nil {
			t.Fatal(cerr, derr)
		}
		if len(devs) > stored != (code.UsedAt != nil) || (err == nil) != (code.UsedAt != nil) {
			t.Fatalf("round %d: Enroll = %v, the code is spent: %v, and %d devices stand after %d", i, err, code.UsedAt != nil, len(devs), stored)
		}
		stored = len(devs)
	}
	if stored == 0 {
		t.Error("no round stored a device")
	}
}

// TestEnrollOutlivesItsCaller pins that a client which leaves once its code
// is spent gets its device stored, on a context with a bound.
func TestEnrollOutlivesItsCaller(t *testing.T) {
	h := newHarness(t)
	kim := h.seedUser(t, "kim")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hooks := &deviceHooks{Store: h.st, spent: cancel}
	hooks.insert = func(wctx context.Context, commit func() error) error {
		if _, bounded := wctx.Deadline(); !bounded || wctx.Err() != nil {
			t.Errorf("the insert runs with the deadline %v and the error %v, want a bound and none", bounded, wctx.Err())
		}
		return commit()
	}
	grant, err := h.svc.MintEnrollToken(ctx, kim.ID, EnrollChannelMobile)
	if err != nil {
		t.Fatal(err)
	}
	h.svc.st = hooks
	_, spki := genP256(t)
	res, err := h.svc.Enroll(ctx, EnrollInput{EnrollToken: grant.Token, Name: "Pixel 8", Platform: "android", KeyAlg: "ecdsa-p256", PublicKeyB64: spki})
	if err != nil || h.stateOf(t, res.DeviceID) != "allowed" {
		t.Errorf("Enroll = %+v, %v; want a stored device", res, err)
	}
}
