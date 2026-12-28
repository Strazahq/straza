package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// wantReviveRefused is the SCIM detail of a revive whose removal failed,
// pinned verbatim.
const wantReviveRefused = "Straza did not revive the deactivated user with this userName, because it could not remove " +
	"every stored sign-in, approver device, machine key and agent key that the user still held. The user stays deactivated. " +
	"Send the create again, and if it fails again, the strazad log names the cause."

// beforeApproverDelete is the point where a leavingStore runs an armed hook
// before the delete of an approver device.
const beforeApproverDelete = "before approver device delete"

func (s *leavingStore) Approvers() store.ApproverRepo {
	return leavingApprovers{s.Store.Approvers(), s}
}

type leavingApprovers struct {
	store.ApproverRepo
	s *leavingStore
}

func (r leavingApprovers) DeleteDevice(ctx context.Context, id string, events ...store.OutboxEvent) error {
	if err := r.s.run(ctx, beforeApproverDelete); err != nil {
		return err
	}
	return r.ApproverRepo.DeleteDevice(ctx, id, events...)
}

// refuseDeletes answers a hook that refuses the first n calls, every call
// when n is below 0, as a store that refuses a write does.
func refuseDeletes(n int) func(context.Context) error {
	var mu sync.Mutex
	return func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if n == 0 {
			return nil
		}
		n--
		return errors.New("the store refused the delete")
	}
}

// TestSCIMReviveRemovesWhatTheLeaverStillHolds pins the removal a SCIM
// revive runs before it hands a deactivated row on. A leaver deactivated via
// SCIM by an older strazad, whose deactivation removed no devices, and one
// whose removal failed at the deactivation, still hold an approver phone or a
// machine key. The revive removes them first, each with its record and the
// reason revived via SCIM, so the old phone answers 401 and the old key 403
// after it. A revive whose removal fails answers 500 with the sentence and
// leaves the row deactivated as it was, and the create sent again revives
// it once the removal succeeds.
func TestSCIMReviveRemovesWhatTheLeaverStillHolds(t *testing.T) {
	t.Parallel()
	app, base, ls := testAppLeaving(t, slog.New(slog.DiscardHandler))
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	token := mintProvisioningToken(t, base, loginDeviceFlow(t, base, "kim", "hunter2!"))
	meta := apiTokenByName(t, app, "conformance")
	ctx := context.Background()
	patchInactive := func(t *testing.T, uid string) {
		scimPatch(t, base, token, uid, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
			"Operations":[{"op":"replace","path":"active","value":false}]}`)
	}
	cases := []struct {
		name, userName string
		// leave deactivates the leaver uid as the case needs.
		leave func(t *testing.T, uid string)
		// refusals is how many approver device deletes the store refuses
		// from the leave on, -1 for every one until the case lifts it. A
		// removal deletes a device twice before it gives up.
		refusals int
		// phoneReason and keyReason are the reasons of the one record that
		// the removal of the phone and of the machine key writes.
		phoneReason, keyReason string
	}{
		{"a leaver deactivated before the deactivation removed devices", "early@x.io", func(t *testing.T, uid string) {
			// A deactivation as an older strazad ran it: status,
			// revocation, sessions and grants, no device removal.
			if _, err := app.deactivateUser(ctx, uid, "deactivated via SCIM", store.RevocationOriginSCIM); err != nil {
				t.Fatal(err)
			}
		}, 0, "revived via SCIM", "revived via SCIM"},
		{"a removal that failed at the deactivation", "halfway@x.io", patchInactive, 2,
			"revived via SCIM", "deactivated via SCIM"},
		{"a revive whose removal fails", "stuck@x.io", patchInactive, -1,
			"revived via SCIM", "deactivated via SCIM"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer ls.arm(beforeApproverDelete, nil)
			uid := scimCreateUser(t, base, token, `{"userName":"`+tc.userName+`","externalId":"leaver-`+tc.userName+`","active":true}`)
			_, phone, phoneTok := enrollApprover(t, app, uid)
			h := newKeyHolder(t, base)
			seedKeyDevice(t, app, h, uid)
			if code, out := h.checkin(); code != http.StatusOK {
				t.Fatalf("control: the machine key before leaving = %d %v, want 200", code, out)
			}
			if tc.refusals != 0 {
				ls.arm(beforeApproverDelete, refuseDeletes(tc.refusals))
			}
			tc.leave(t, uid)
			if _, err := app.store.Approvers().GetDevice(ctx, phone); err != nil {
				t.Fatalf("control: the phone's row after the deactivation: %v, want it left for the revive", err)
			}

			revive := `{"userName":"` + tc.userName + `","externalId":"newcomer-` + tc.userName + `","active":true}`
			if tc.refusals < 0 {
				code, out := scimReq(t, "POST", base, token, "/scim/v2/Users", revive)
				if code != http.StatusInternalServerError || out["detail"] != wantReviveRefused {
					t.Fatalf("revive whose removal fails = %d %v, want 500 %q", code, out, wantReviveRefused)
				}
				u, err := app.store.Users().GetByID(ctx, uid)
				if err != nil || u.Status != store.UserDisabled || u.ExternalID != "leaver-"+tc.userName {
					t.Errorf("the row after the refused revive = %+v %v, want it deactivated as it was", u, err)
				}
				if _, err := app.store.Approvers().GetDevice(ctx, phone); err != nil {
					t.Errorf("the phone's row after the refused revive: %v, want it still there", err)
				}
				ls.arm(beforeApproverDelete, nil)
			}
			if code, out := scimReq(t, "POST", base, token, "/scim/v2/Users", revive); code != http.StatusCreated || out["id"] != uid {
				t.Fatalf("revive = %d %v, want 201 with id %s", code, out, uid)
			}

			if _, err := app.store.Approvers().GetDevice(ctx, phone); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the old phone's row after the revive: err = %v, want ErrNotFound", err)
			}
			if code, _, out := callJSON(t, http.MethodGet, base+"/v1/approver/pending", phoneTok, nil); code != http.StatusUnauthorized || out["code"] != codeDeviceRevoked {
				t.Errorf("the old phone after the revive = %d %v, want 401 %s", code, out, codeDeviceRevoked)
			}
			if code, out := h.checkin(); code != http.StatusForbidden || out["error"] != unknownKeyText(app) {
				t.Errorf("the old machine key after the revive = %d %v, want 403 %q", code, out, unknownKeyText(app))
			}
			for _, rec := range []struct{ action, device, reason string }{
				{actionApproverRevoke, phone, tc.phoneReason},
				{actionDeviceRevoke, h.device, tc.keyReason},
			} {
				got := auditActionsFor(t, app, rec.action, rec.device)
				if len(got) != 1 {
					t.Errorf("%s records for %s = %d %v, want exactly one", rec.action, rec.device, len(got), got)
					continue
				}
				want := map[string]any{"user": uid, "reason": rec.reason, "actor": "conformance", "actorId": meta.ID, "actorVia": "api-token"}
				for k, v := range want {
					if got[0][k] != v {
						t.Errorf("%s record %s = %v, want %v (record %v)", rec.action, k, got[0][k], v, got[0])
					}
				}
			}
		})
	}
}
