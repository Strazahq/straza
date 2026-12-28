package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestApproverDeviceLifecycle(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		d, err := s.Approvers().InsertDevice(ctx, ApproverDevice{
			UserID: "u-1", Name: "kim-pixel", Platform: "android",
			KeyAlg: "ecdsa-p256", PublicKey: "b64spki", KeySecurityLevel: "strongbox",
			AttestationKind: "play-integrity", AttestationBlob: "blob",
		})
		if err != nil {
			t.Fatalf("InsertDevice: %v", err)
		}
		if !strings.HasPrefix(d.ID, "apd_") {
			t.Errorf("device id = %q, want apd_ prefix", d.ID)
		}
		got, err := s.Approvers().GetDevice(ctx, d.ID)
		if err != nil || got.PublicKey != "b64spki" || got.KeySecurityLevel != "strongbox" {
			t.Fatalf("GetDevice = %+v, %v", got, err)
		}
		if err := s.Approvers().TouchDevice(ctx, d.ID, time.Now().UTC()); err != nil {
			t.Errorf("TouchDevice: %v", err)
		}
		// Revocation: delete makes the row (and thus the token) disappear.
		if err := s.Approvers().DeleteDevice(ctx, d.ID); err != nil {
			t.Fatalf("DeleteDevice: %v", err)
		}
		if _, err := s.Approvers().GetDevice(ctx, d.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("deleted device still present: %v", err)
		}
		if err := s.Approvers().DeleteDevice(ctx, d.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("second delete = %v, want ErrNotFound", err)
		}
	})
}

// TestApproverDeviceList pins ListDevices, the discoverability half of the
// approver-device kill switch. The enroll response goes to the phone, not the
// admin, so the list is where an operator finds the apd_ id that DELETE
// /v1/admin/approvers/{id} needs. Each row carries its push-registration
// count, so "2 enrolled · 1 push route" is attributable to a specific phone.
func TestApproverDeviceList(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		if devs, err := s.Approvers().ListDevices(ctx, ""); err != nil || len(devs) != 0 {
			t.Fatalf("fresh list = %+v, %v; want empty, no error", devs, err)
		}
		pixel, err := s.Approvers().InsertDevice(ctx, ApproverDevice{
			UserID: "u-1", Name: "kim-pixel", Platform: "android",
			KeyAlg: "ecdsa-p256", PublicKey: "b64spki-a", KeySecurityLevel: "strongbox",
		})
		if err != nil {
			t.Fatal(err)
		}
		iphone, err := s.Approvers().InsertDevice(ctx, ApproverDevice{
			UserID: "u-2", Name: "bob-iphone", Platform: "ios",
			KeyAlg: "ecdsa-p256", PublicKey: "b64spki-b", KeySecurityLevel: "secure-enclave",
		})
		if err != nil {
			t.Fatal(err)
		}
		// Two push routes on the pixel, none on the iphone: the counts must
		// attribute, not just total.
		for _, endpoint := range []string{"https://ntfy.example/a", "https://ntfy.example/b"} {
			if err := s.Approvers().UpsertPush(ctx, ApproverPush{
				DeviceID: pixel.ID, Kind: "unifiedpush", TokenOrEndpoint: endpoint,
			}); err != nil {
				t.Fatal(err)
			}
		}

		all, err := s.Approvers().ListDevices(ctx, "")
		if err != nil {
			t.Fatalf("ListDevices: %v", err)
		}
		if len(all) != 2 || all[0].ID != pixel.ID || all[1].ID != iphone.ID {
			t.Fatalf("list = %+v, want [pixel, iphone] in enrolment order", all)
		}
		if all[0].PushRoutes != 2 || all[1].PushRoutes != 0 {
			t.Errorf("push routes = %d/%d, want 2/0", all[0].PushRoutes, all[1].PushRoutes)
		}
		if all[0].Name != "kim-pixel" || all[0].UserID != "u-1" || all[0].KeySecurityLevel != "strongbox" {
			t.Errorf("row fields = %+v, want the enrolled posture", all[0])
		}

		// The user filter scopes; an unknown user is an empty list, not an error.
		mine, err := s.Approvers().ListDevices(ctx, "u-2")
		if err != nil || len(mine) != 1 || mine[0].ID != iphone.ID {
			t.Errorf("ListDevices(u-2) = %+v, %v; want just the iphone", mine, err)
		}
		if none, err := s.Approvers().ListDevices(ctx, "u-ghost"); err != nil || len(none) != 0 {
			t.Errorf("ListDevices(u-ghost) = %+v, %v; want empty", none, err)
		}

		// A revoked device leaves the list immediately (row-backed, like the
		// credential itself).
		if err := s.Approvers().DeleteDevice(ctx, pixel.ID); err != nil {
			t.Fatal(err)
		}
		if after, err := s.Approvers().ListDevices(ctx, ""); err != nil || len(after) != 1 || after[0].ID != iphone.ID {
			t.Errorf("list after delete = %+v, %v; want just the iphone", after, err)
		}
	})
}

// TestApproverDeviceTokenID pins how the approver tokens of a device are
// recorded. A new device reads no token. A set without a held token makes
// the new token current, and makes the old current token the replaced one
// unless a replaced token is recorded already, which stays. A set with a
// held token records only while that token is current, or the row names no
// current token, and the held token then becomes the replaced one.
// Otherwise it records nothing and answers ErrTokenNotCurrent. A clear
// empties the replaced token while the token it names is current. A write
// touches no other device, and a set on a device that is gone answers
// ErrNotFound.
func TestApproverDeviceTokenID(t *testing.T) {
	type op struct {
		dev     int    // index into the case's two devices, -1 for one that is gone
		clear   bool   // ClearDevicePrevToken naming token, instead of a set
		token   string // the token set, or the token a clear names
		held    string // the token the device proved it holds
		wantErr error
	}
	set := func(dev int, token, held string) op { return op{dev: dev, token: token, held: held} }
	clearPrev := func(dev int, token string) op { return op{dev: dev, clear: true, token: token} }
	notCurrent := func(o op) op { o.wantErr = ErrTokenNotCurrent; return o }
	type row struct{ token, prev string }
	cases := []struct {
		name string
		ops  []op
		want [2]row
	}{
		{"a new device reads no token", nil, [2]row{}},
		{"a set without a held token on a new device records no replaced token",
			[]op{set(0, "jti-a", "")}, [2]row{{"jti-a", ""}, {}}},
		{"a set without a held token makes the current token the replaced one",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", "")}, [2]row{{"jti-b", "jti-a"}, {}}},
		{"a set without a held token leaves a replaced token that is recorded",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", ""), set(0, "jti-c", "")}, [2]row{{"jti-c", "jti-a"}, {}}},
		{"a set without a held token after a clear makes the current token the replaced one",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", ""), clearPrev(0, "jti-b"), set(0, "jti-c", "")}, [2]row{{"jti-c", "jti-b"}, {}}},
		{"a set held by the current token makes it the replaced one",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", "jti-a")}, [2]row{{"jti-b", "jti-a"}, {}}},
		{"a set held by the current token replaces a replaced token that is recorded",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", ""), set(0, "jti-c", "jti-b")}, [2]row{{"jti-c", "jti-b"}, {}}},
		{"a set held by the replaced token records nothing",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", ""), notCurrent(set(0, "jti-c", "jti-a"))}, [2]row{{"jti-b", "jti-a"}, {}}},
		{"a set held by a token that is neither current nor replaced records nothing",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", ""), notCurrent(set(0, "jti-c", "jti-x"))}, [2]row{{"jti-b", "jti-a"}, {}}},
		{"a set held by any token on a row that names none makes it the replaced one",
			[]op{set(0, "jti-b", "jti-x")}, [2]row{{"jti-b", "jti-x"}, {}}},
		{"a clear naming the current token empties the replaced one",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", ""), clearPrev(0, "jti-b")}, [2]row{{"jti-b", ""}, {}}},
		{"a clear naming a token that is no longer current changes nothing",
			[]op{set(0, "jti-a", ""), set(0, "jti-b", ""), clearPrev(0, "jti-a")}, [2]row{{"jti-b", "jti-a"}, {}}},
		{"each device keeps its own tokens",
			[]op{set(0, "jti-a", ""), set(1, "jti-b", ""), set(1, "jti-c", "jti-b"), clearPrev(0, "jti-a")},
			[2]row{{"jti-a", ""}, {"jti-c", "jti-b"}}},
		{"a set without a held token on a missing device answers ErrNotFound",
			[]op{{dev: -1, token: "jti-a", wantErr: ErrNotFound}}, [2]row{}},
		{"a set with a held token on a missing device answers ErrNotFound",
			[]op{{dev: -1, token: "jti-a", held: "jti-x", wantErr: ErrNotFound}}, [2]row{}},
		{"a clear on a missing device answers no error", []op{clearPrev(-1, "jti-a")}, [2]row{}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for ci, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				user := fmt.Sprintf("u-token-%d", ci)
				var devs [2]string
				for i := range devs {
					d, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: user, Name: "phone"})
					if err != nil {
						t.Fatalf("InsertDevice: %v", err)
					}
					devs[i] = d.ID
				}
				for i, o := range tc.ops {
					id := "apd_missing"
					if o.dev >= 0 {
						id = devs[o.dev]
					}
					var err error
					if o.clear {
						err = s.Approvers().ClearDevicePrevToken(ctx, id, o.token)
					} else {
						err = s.Approvers().SetDeviceTokenID(ctx, id, o.token, o.held)
					}
					if !errors.Is(err, o.wantErr) {
						t.Fatalf("op %d on %s (%+v) = %v, want %v", i, id, o, err, o.wantErr)
					}
				}
				listed, err := s.Approvers().ListDevices(ctx, user)
				if err != nil || len(listed) != 2 {
					t.Fatalf("ListDevices = %d devices, %v; want 2", len(listed), err)
				}
				for i, id := range devs {
					got, err := s.Approvers().GetDevice(ctx, id)
					if err != nil {
						t.Fatalf("device %d GetDevice: %v", i, err)
					}
					for _, d := range []ApproverDevice{got, listed[0].ApproverDevice, listed[1].ApproverDevice} {
						if d.ID == id && (row{d.TokenID, d.PrevTokenID}) != tc.want[i] {
							t.Errorf("device %d reads token %q and replaced %q, want %q and %q",
								i, d.TokenID, d.PrevTokenID, tc.want[i].token, tc.want[i].prev)
						}
					}
				}
			})
		}
	})
}

// TestApproverDeviceTokenIDCrossing pins that of eight records held by one
// token that run at once, exactly one records, on each driver, and the
// others answer ErrTokenNotCurrent, so that of decisions sent together
// exactly one gets a fresh token. The held token is the row's current one,
// or any token of a row that names none.
func TestApproverDeviceTokenIDCrossing(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for round := 0; round < 20; round++ {
			d, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: fmt.Sprintf("u-cross-%d", round), Name: "phone"})
			if err != nil {
				t.Fatal(err)
			}
			// Odd rounds keep the row naming no token.
			if round%2 == 0 {
				if err := s.Approvers().SetDeviceTokenID(ctx, d.ID, "jti-held", ""); err != nil {
					t.Fatal(err)
				}
			}
			errs := make([]error, 8)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range errs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					errs[i] = s.Approvers().SetDeviceTokenID(ctx, d.ID, fmt.Sprintf("jti-new-%d", i), "jti-held")
				}()
			}
			close(start)
			wg.Wait()
			won := -1
			for i, err := range errs {
				switch {
				case err == nil && won >= 0:
					t.Fatalf("round %d: records %d and %d both recorded", round, won, i)
				case err == nil:
					won = i
				case !errors.Is(err, ErrTokenNotCurrent):
					t.Fatalf("round %d: record %d = %v, want nil or ErrTokenNotCurrent", round, i, err)
				}
			}
			got, err := s.Approvers().GetDevice(ctx, d.ID)
			if err != nil || won < 0 || got.TokenID != fmt.Sprintf("jti-new-%d", won) || got.PrevTokenID != "jti-held" {
				t.Fatalf("round %d: winner %d, the row names %q and replaced %q, %v", round, won, got.TokenID, got.PrevTokenID, err)
			}
		}
	})
}

// TestApproverDeviceAppVersion pins the app version and build a device
// reported last. InsertDevice stores them, a device inserted without them
// reads an empty version and build 0, SetDeviceApp replaces both, and
// GetDevice and ListDevices read them back. A set touches no other device,
// and a set on a device that is gone or reports another build by then
// changes nothing.
func TestApproverDeviceAppVersion(t *testing.T) {
	type set struct {
		dev     int // index into the case's two devices, -1 for one that is gone
		from    int
		version string
		build   int
		won     bool
	}
	type app struct {
		version string
		build   int
	}
	cases := []struct {
		name   string
		insert [2]app
		sets   []set
		want   [2]app
	}{
		{"insert with version and build reads both back",
			[2]app{{"0.1.27", 28}, {}}, nil, [2]app{{"0.1.27", 28}, {}}},
		{"insert without them reads empty and 0",
			[2]app{}, nil, [2]app{}},
		{"SetDeviceApp changes both",
			[2]app{{"0.1.27", 28}, {}}, []set{{0, 28, "0.1.28", 29, true}}, [2]app{{"0.1.28", 29}, {}}},
		{"SetDeviceApp on a device inserted without them",
			[2]app{}, []set{{0, 0, "0.1.28", 29, true}}, [2]app{{"0.1.28", 29}, {}}},
		{"ListDevices carries both, and each device keeps its own",
			[2]app{{"0.1.27", 28}, {"1.0.0", 31}}, []set{{1, 31, "1.0.1", 32, true}}, [2]app{{"0.1.27", 28}, {"1.0.1", 32}}},
		{"the same values set again answer no error",
			[2]app{{"0.1.27", 28}, {}}, []set{{0, 28, "0.1.27", 28, true}}, [2]app{{"0.1.27", 28}, {}}},
		{"another version with the same build changes the version",
			[2]app{{"0.1.27", 28}, {}}, []set{{0, 28, "0.1.27+1", 28, true}}, [2]app{{"0.1.27+1", 28}, {}}},
		{"a set on a missing device changes nothing",
			[2]app{}, []set{{-1, 0, "0.1.28", 29, false}}, [2]app{}},
		{"of two sets from one build the first counts",
			[2]app{{"0.1.31", 39}, {}}, []set{{0, 39, "0.1.30", 38, true}, {0, 39, "0.1.29", 37, false}}, [2]app{{"0.1.30", 38}, {}}},
		{"a set from a build the row had never changes nothing",
			[2]app{{"0.1.31", 39}, {}}, []set{{0, 38, "0.1.29", 37, false}}, [2]app{{"0.1.31", 39}, {}}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for ci, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				user := fmt.Sprintf("u-app-%d", ci)
				var devs [2]string
				for i := range devs {
					d, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: user, Name: "phone", Platform: "android",
						AppVersion: tc.insert[i].version, AppBuild: tc.insert[i].build})
					if err != nil {
						t.Fatalf("InsertDevice: %v", err)
					}
					if d.AppVersion != tc.insert[i].version || d.AppBuild != tc.insert[i].build {
						t.Errorf("device %d InsertDevice answered app %q %d, want %q %d",
							i, d.AppVersion, d.AppBuild, tc.insert[i].version, tc.insert[i].build)
					}
					devs[i] = d.ID
				}
				for i, st := range tc.sets {
					id := "apd_missing"
					if st.dev >= 0 {
						id = devs[st.dev]
					}
					if won, err := s.Approvers().SetDeviceApp(ctx, id, st.from, st.version, st.build); err != nil || won != st.won {
						t.Fatalf("set %d SetDeviceApp(%s, %d, %s, %d) = %v, %v; want %v", i, id, st.from, st.version, st.build, won, err, st.won)
					}
				}
				listed, err := s.Approvers().ListDevices(ctx, user)
				if err != nil {
					t.Fatalf("ListDevices: %v", err)
				}
				if len(listed) != 2 {
					t.Fatalf("ListDevices = %d devices, want 2", len(listed))
				}
				for i, id := range devs {
					got, err := s.Approvers().GetDevice(ctx, id)
					if err != nil || got.AppVersion != tc.want[i].version || got.AppBuild != tc.want[i].build {
						t.Errorf("device %d GetDevice app = %q %d, %v, want %q %d",
							i, got.AppVersion, got.AppBuild, err, tc.want[i].version, tc.want[i].build)
					}
					for _, info := range listed {
						if info.ID == id && (info.AppVersion != tc.want[i].version || info.AppBuild != tc.want[i].build) {
							t.Errorf("device %d ListDevices app = %q %d, want %q %d",
								i, info.AppVersion, info.AppBuild, tc.want[i].version, tc.want[i].build)
						}
					}
				}
			})
		}
	})
}

// TestApproverEnrollTokenOneTime pins the one-time enroll code. The first
// consume of an unused, unexpired code wins and returns the bound user. A
// code that was used answers ErrEnrollTokenUsed, also past its expiry until
// the purge removes it. An unknown code and an expired unused code answer
// ErrNotFound, and a failed consume marks nothing used.
func TestApproverEnrollTokenOneTime(t *testing.T) {
	type consume struct {
		code    int           // index into the case's codes, -1 for one never inserted
		at      time.Duration // after the case's start
		purge   bool          // purge the codes expired at at, instead of a consume
		wantErr error
	}
	cases := []struct {
		name     string
		expires  []time.Duration // one code per entry, expiring that long after the start
		consumes []consume
	}{
		{"first consume wins", []time.Duration{10 * time.Minute}, []consume{
			{code: 0, at: time.Minute},
		}},
		{"second consume answers ErrEnrollTokenUsed", []time.Duration{10 * time.Minute}, []consume{
			{code: 0, at: time.Minute},
			{code: 0, at: 2 * time.Minute, wantErr: ErrEnrollTokenUsed},
		}},
		{"expired unused answers ErrNotFound", []time.Duration{time.Minute}, []consume{
			{code: 0, at: 2 * time.Minute, wantErr: ErrNotFound},
		}},
		{"expired unused answers ErrNotFound again, because a failed consume marks nothing", []time.Duration{time.Minute}, []consume{
			{code: 0, at: 2 * time.Minute, wantErr: ErrNotFound},
			{code: 0, at: 3 * time.Minute, wantErr: ErrNotFound},
		}},
		{"unknown answers ErrNotFound", nil, []consume{
			{code: -1, at: time.Minute, wantErr: ErrNotFound},
		}},
		{"used and past its expiry before the purge answers ErrEnrollTokenUsed", []time.Duration{10 * time.Minute}, []consume{
			{code: 0, at: time.Minute},
			{code: 0, at: 11 * time.Minute, wantErr: ErrEnrollTokenUsed},
		}},
		{"used and purged answers ErrNotFound", []time.Duration{10 * time.Minute}, []consume{
			{code: 0, at: time.Minute},
			{purge: true, at: 11 * time.Minute},
			{code: 0, at: 12 * time.Minute, wantErr: ErrNotFound},
		}},
		{"a used code leaves another code of the same user unused", []time.Duration{10 * time.Minute, 10 * time.Minute}, []consume{
			{code: 0, at: time.Minute},
			{code: 1, at: 2 * time.Minute},
			{code: 0, at: 3 * time.Minute, wantErr: ErrEnrollTokenUsed},
		}},
	}
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for ci, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				// Each case starts a day after the one before, so a purge
				// removes no code of a later case.
				start := time.Now().UTC().Truncate(time.Microsecond).Add(time.Duration(ci) * 24 * time.Hour)
				hash := func(code int) string { return fmt.Sprintf("hash-%d-%d", ci, code) }
				for i, exp := range tc.expires {
					if _, err := s.Approvers().InsertEnrollToken(ctx, ApproverEnrollToken{
						TokenHash: hash(i), UserID: "u-1", Channel: "mobile", CreatedAt: start, ExpiresAt: start.Add(exp),
					}); err != nil {
						t.Fatalf("InsertEnrollToken %d: %v", i, err)
					}
				}
				for i, c := range tc.consumes {
					if c.purge {
						if n, err := s.Approvers().PurgeEnrollTokensBefore(ctx, start.Add(c.at)); err != nil || n == 0 {
							t.Fatalf("step %d PurgeEnrollTokensBefore = %d, %v, want at least one row", i, n, err)
						}
						continue
					}
					tok, err := s.Approvers().ConsumeEnrollToken(ctx, hash(c.code), start.Add(c.at))
					if !errors.Is(err, c.wantErr) {
						t.Fatalf("step %d ConsumeEnrollToken(code %d) = %v, want %v", i, c.code, err, c.wantErr)
					}
					if c.wantErr == nil && (tok.UserID != "u-1" || tok.Channel != "mobile" || tok.UsedAt == nil) {
						t.Errorf("step %d ConsumeEnrollToken = %+v, want the bound user and channel, marked used", i, tok)
					}
				}
			})
		}
	})
}

func TestApproverChallengeSingleUse(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Microsecond)
		mk := func(ch string, ttl time.Duration) {
			if err := s.Approvers().InsertChallenge(ctx, ApproverChallenge{
				Challenge: ch, DeviceID: "apd_1", ApprovalID: "apr_1",
				CreatedAt: now, ExpiresAt: now.Add(ttl),
			}); err != nil {
				t.Fatalf("InsertChallenge %s: %v", ch, err)
			}
		}
		mk("n1", 5*time.Minute)

		// Wrong device / wrong approval must not consume the nonce.
		if won, _ := s.Approvers().ConsumeChallenge(ctx, "n1", "apd_other", "apr_1", now); won {
			t.Error("challenge consumed with wrong device")
		}
		if won, _ := s.Approvers().ConsumeChallenge(ctx, "n1", "apd_1", "apr_other", now); won {
			t.Error("challenge consumed with wrong approval")
		}
		// Correct binding wins exactly once.
		if won, err := s.Approvers().ConsumeChallenge(ctx, "n1", "apd_1", "apr_1", now); err != nil || !won {
			t.Fatalf("ConsumeChallenge = %v, %v (want won)", won, err)
		}
		if won, _ := s.Approvers().ConsumeChallenge(ctx, "n1", "apd_1", "apr_1", now); won {
			t.Error("challenge must be single-use")
		}
		// Expired nonce cannot be consumed.
		mk("n2", time.Minute)
		if won, _ := s.Approvers().ConsumeChallenge(ctx, "n2", "apd_1", "apr_1", now.Add(2*time.Minute)); won {
			t.Error("expired challenge must not be consumable")
		}
		if n, err := s.Approvers().PurgeChallengesBefore(ctx, now.Add(time.Hour)); err != nil || n == 0 {
			t.Errorf("PurgeChallengesBefore = %d, %v", n, err)
		}
	})
}

func TestApproverPushDedupe(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		d, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-1", Name: "kim-pixel"})
		if err != nil {
			t.Fatalf("InsertDevice: %v", err)
		}
		t1 := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
		t2 := t1.Add(90 * time.Second)
		reg := ApproverPush{DeviceID: d.ID, Kind: "fcm", TokenOrEndpoint: "tok-1", RegisteredAt: t1}
		if err := s.Approvers().UpsertPush(ctx, reg); err != nil {
			t.Fatalf("UpsertPush: %v", err)
		}
		// Re-registering the same triple stays ONE row (dedupe) but REFRESHES
		// registered_at: the timestamp means "the app last confirmed this
		// token", the input of the guarded prune (DeletePushBefore). The app
		// re-PUTs on every launch, so a live device keeps outranking stale
		// upstream invalidations.
		reg.RegisteredAt = t2
		if err := s.Approvers().UpsertPush(ctx, reg); err != nil {
			t.Fatalf("UpsertPush dedupe: %v", err)
		}
		targets, err := s.Approvers().ListPushTargets(ctx)
		if err != nil || len(targets) != 1 {
			t.Fatalf("ListPushTargets = %v, %v; want exactly one row", targets, err)
		}
		if !targets[0].RegisteredAt.Equal(t2) {
			t.Errorf("RegisteredAt after re-upsert = %v, want refreshed to %v", targets[0].RegisteredAt, t2)
		}
		if err := s.Approvers().DeletePush(ctx, d.ID, "fcm", "tok-1"); err != nil {
			t.Fatalf("DeletePush: %v", err)
		}
		// Delete of an absent registration is idempotent.
		if err := s.Approvers().DeletePush(ctx, d.ID, "fcm", "tok-1"); err != nil {
			t.Errorf("idempotent DeletePush: %v", err)
		}
	})
}

// TestReplacePushKeepsOneRowPerKind pins ReplacePush for every kind, apns,
// fcm, webpush and unifiedpush: the device keeps one row of that kind, the
// token or endpoint it registered last. Rows of other kinds and of other
// devices stay, a value registered again is refreshed, and each call counts
// the rows it removed. Steps marked upsert seed rows through UpsertPush,
// which can leave several rows of one kind on a device.
func TestReplacePushKeepsOneRowPerKind(t *testing.T) {
	type step struct {
		upsert  bool
		dev     int
		kind    string
		tok     string
		removed int64
	}
	// row is one remaining registration; at is the index of the step that
	// registered it last, which is its registered_at in minutes after t0.
	type row struct {
		dev  int
		kind string
		tok  string
		at   int
	}
	cases := []struct {
		name  string
		steps []step
		want  []row
	}{
		{"apns A then B leaves B", []step{
			{dev: 0, kind: "apns", tok: "A"},
			{dev: 0, kind: "apns", tok: "B", removed: 1},
		}, []row{{0, "apns", "B", 1}}},
		{"apns A, B, A leaves A", []step{
			{dev: 0, kind: "apns", tok: "A"},
			{dev: 0, kind: "apns", tok: "B", removed: 1},
			{dev: 0, kind: "apns", tok: "A", removed: 1},
		}, []row{{0, "apns", "A", 2}}},
		{"apns A and fcm F, then apns B, leaves B and F", []step{
			{dev: 0, kind: "apns", tok: "A"},
			{dev: 0, kind: "fcm", tok: "F"},
			{dev: 0, kind: "apns", tok: "B", removed: 1},
		}, []row{{0, "apns", "B", 2}, {0, "fcm", "F", 1}}},
		{"fcm F then G leaves G", []step{
			{dev: 0, kind: "fcm", tok: "F"},
			{dev: 0, kind: "fcm", tok: "G", removed: 1},
		}, []row{{0, "fcm", "G", 1}}},
		{"webpush W1 then W2 leaves W2", []step{
			{dev: 0, kind: "webpush", tok: "https://push.example/w1"},
			{dev: 0, kind: "webpush", tok: "https://push.example/w2", removed: 1},
		}, []row{{0, "webpush", "https://push.example/w2", 1}}},
		{"unifiedpush U1, U2, U1 leaves U1", []step{
			{dev: 0, kind: "unifiedpush", tok: "https://ntfy.example/u1"},
			{dev: 0, kind: "unifiedpush", tok: "https://ntfy.example/u2", removed: 1},
			{dev: 0, kind: "unifiedpush", tok: "https://ntfy.example/u1", removed: 1},
		}, []row{{0, "unifiedpush", "https://ntfy.example/u1", 2}}},
		{"the same token again refreshes registered_at and removes nothing", []step{
			{dev: 0, kind: "apns", tok: "A"},
			{dev: 0, kind: "apns", tok: "A"},
		}, []row{{0, "apns", "A", 1}}},
		{"two devices of one user keep one row each", []step{
			{dev: 0, kind: "apns", tok: "A"},
			{dev: 1, kind: "apns", tok: "B"},
			{dev: 0, kind: "apns", tok: "C", removed: 1},
		}, []row{{0, "apns", "C", 2}, {1, "apns", "B", 1}}},
		{"two older apns rows both go", []step{
			{upsert: true, dev: 0, kind: "apns", tok: "A1"},
			{upsert: true, dev: 0, kind: "apns", tok: "A2"},
			{dev: 0, kind: "apns", tok: "B", removed: 2},
		}, []row{{0, "apns", "B", 2}}},
		{"two older rows of each kind leave one row of each", []step{
			{upsert: true, dev: 0, kind: "webpush", tok: "https://push.example/w1"},
			{upsert: true, dev: 0, kind: "webpush", tok: "https://push.example/w2"},
			{upsert: true, dev: 0, kind: "unifiedpush", tok: "https://ntfy.example/u1"},
			{upsert: true, dev: 0, kind: "unifiedpush", tok: "https://ntfy.example/u2"},
			{dev: 0, kind: "apns", tok: "A"},
			{dev: 0, kind: "fcm", tok: "F"},
			{dev: 0, kind: "apns", tok: "B", removed: 1},
			{dev: 0, kind: "fcm", tok: "G", removed: 1},
			{dev: 0, kind: "webpush", tok: "https://push.example/w3", removed: 2},
			{dev: 0, kind: "unifiedpush", tok: "https://ntfy.example/u3", removed: 2},
		}, []row{
			{0, "apns", "B", 6},
			{0, "fcm", "G", 7},
			{0, "webpush", "https://push.example/w3", 8},
			{0, "unifiedpush", "https://ntfy.example/u3", 9},
		}},
	}
	t0 := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				devs := make([]string, 2)
				for i := range devs {
					d, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-1", Name: "phone"})
					if err != nil {
						t.Fatalf("InsertDevice: %v", err)
					}
					devs[i] = d.ID
				}
				for i, st := range tc.steps {
					p := ApproverPush{DeviceID: devs[st.dev], Kind: st.kind, TokenOrEndpoint: st.tok,
						RegisteredAt: t0.Add(time.Duration(i) * time.Minute)}
					if st.upsert {
						if err := s.Approvers().UpsertPush(ctx, p); err != nil {
							t.Fatalf("step %d UpsertPush: %v", i, err)
						}
						continue
					}
					removed, err := s.Approvers().ReplacePush(ctx, p)
					if err != nil {
						t.Fatalf("step %d ReplacePush: %v", i, err)
					}
					if removed != st.removed {
						t.Errorf("step %d ReplacePush %s %s removed %d rows, want %d", i, st.kind, st.tok, removed, st.removed)
					}
				}
				targets, err := s.Approvers().ListPushTargets(ctx)
				if err != nil {
					t.Fatalf("ListPushTargets: %v", err)
				}
				got := map[row]bool{}
				for _, x := range targets {
					for i, id := range devs {
						if x.DeviceID == id {
							at := int(x.RegisteredAt.Sub(t0) / time.Minute)
							got[row{i, x.Kind, x.TokenOrEndpoint, at}] = true
						}
					}
				}
				if len(got) != len(tc.want) {
					t.Errorf("rows = %v, want %v", got, tc.want)
				}
				for _, w := range tc.want {
					if !got[w] {
						t.Errorf("row %+v missing; rows = %v", w, got)
					}
				}
			})
		}
	})
}

func TestApproverPushDeletePushBefore(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		d, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-1", Name: "kim-iphone"})
		if err != nil {
			t.Fatalf("InsertDevice: %v", err)
		}
		registered := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
		reg := ApproverPush{DeviceID: d.ID, Kind: "apns", TokenOrEndpoint: "a1b2c3", RegisteredAt: registered}
		if err := s.Approvers().UpsertPush(ctx, reg); err != nil {
			t.Fatalf("UpsertPush: %v", err)
		}
		// A horizon OLDER than the registration must not prune: the device
		// re-confirmed the token after the upstream invalidated it (the APNs
		// 410 race), and unconditional pruning would silently un-ring a live
		// phone forever.
		deleted, err := s.Approvers().DeletePushBefore(ctx, d.ID, "apns", "a1b2c3", registered.Add(-time.Second))
		if err != nil || deleted {
			t.Fatalf("DeletePushBefore (older horizon) = %v, %v; want guard-skip", deleted, err)
		}
		if targets, err := s.Approvers().ListPushTargets(ctx); err != nil || len(targets) != 1 {
			t.Fatalf("registration newer than the horizon must survive: %v, %v", targets, err)
		}
		// A horizon at or after the registration prunes.
		deleted, err = s.Approvers().DeletePushBefore(ctx, d.ID, "apns", "a1b2c3", registered)
		if err != nil || !deleted {
			t.Fatalf("DeletePushBefore (at horizon) = %v, %v; want deleted", deleted, err)
		}
		if targets, err := s.Approvers().ListPushTargets(ctx); err != nil || len(targets) != 0 {
			t.Fatalf("registration at the horizon must prune: %v, %v", targets, err)
		}
		// Idempotent on absent rows.
		if deleted, err := s.Approvers().DeletePushBefore(ctx, d.ID, "apns", "a1b2c3", registered); err != nil || deleted {
			t.Errorf("idempotent DeletePushBefore = %v, %v; want no-op", deleted, err)
		}
	})
}

func TestApproverListPushTargets(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		mustPush := func(deviceID, kind, tok string) {
			t.Helper()
			if err := s.Approvers().UpsertPush(ctx, ApproverPush{DeviceID: deviceID, Kind: kind, TokenOrEndpoint: tok}); err != nil {
				t.Fatalf("UpsertPush %s/%s: %v", deviceID, tok, err)
			}
		}

		// Empty store yields no targets.
		if tg, err := s.Approvers().ListPushTargets(ctx); err != nil || len(tg) != 0 {
			t.Fatalf("empty ListPushTargets = %v, %v; want none", tg, err)
		}

		d1, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-1", Name: "kim-pixel"})
		if err != nil {
			t.Fatalf("InsertDevice d1: %v", err)
		}
		d2, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-2", Name: "lee-phone"})
		if err != nil {
			t.Fatalf("InsertDevice d2: %v", err)
		}
		mustPush(d1.ID, "fcm", "tok-1")
		mustPush(d1.ID, "unifiedpush", "https://ntfy.sh/abc")
		mustPush(d2.ID, "fcm", "tok-2")

		// A registration whose device is later revoked must not be joined (the
		// inner join drops it); deleting the device stops delivery.
		orphan, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-3"})
		if err != nil {
			t.Fatalf("InsertDevice orphan: %v", err)
		}
		mustPush(orphan.ID, "fcm", "tok-3")
		if err := s.Approvers().DeleteDevice(ctx, orphan.ID); err != nil {
			t.Fatalf("DeleteDevice orphan: %v", err)
		}

		targets, err := s.Approvers().ListPushTargets(ctx)
		if err != nil {
			t.Fatalf("ListPushTargets: %v", err)
		}
		if len(targets) != 3 {
			t.Fatalf("targets = %d, want 3 (orphaned registration pruned by the join)", len(targets))
		}
		byUser := map[string]int{}
		for _, x := range targets {
			byUser[x.UserID]++
			if x.TokenOrEndpoint == "tok-1" && x.UserID != "u-1" {
				t.Errorf("tok-1 user = %q, want u-1", x.UserID)
			}
			if x.UserID == "u-3" {
				t.Errorf("revoked device's registration still present: %+v", x)
			}
		}
		if byUser["u-1"] != 2 || byUser["u-2"] != 1 {
			t.Errorf("per-user registration counts = %v, want u-1:2 u-2:1", byUser)
		}
	})
}

// TestApproverCountDevices: the channel-status surface's device count follows
// enrolments and revocations.
func TestApproverCountDevices(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		if n, err := s.Approvers().CountDevices(ctx); err != nil || n != 0 {
			t.Fatalf("empty count = %d, %v; want 0", n, err)
		}
		d1, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-1", Name: "pixel"})
		if err != nil {
			t.Fatalf("InsertDevice: %v", err)
		}
		if _, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-2", Name: "tablet"}); err != nil {
			t.Fatalf("InsertDevice: %v", err)
		}
		if n, _ := s.Approvers().CountDevices(ctx); n != 2 {
			t.Fatalf("count after 2 enrolments = %d, want 2", n)
		}
		if err := s.Approvers().DeleteDevice(ctx, d1.ID); err != nil {
			t.Fatalf("DeleteDevice: %v", err)
		}
		if n, _ := s.Approvers().CountDevices(ctx); n != 1 {
			t.Fatalf("count after revocation = %d, want 1", n)
		}
	})
}
