package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// DeleteDevice fails while "approvers.delete" is armed, as a database that
// refuses the write does. While "approvers.delete.gone" is armed it deletes
// the row and then deletes it again, which answers ErrNotFound, as a removal
// that another request finished first does. "approvers.delete.once" fails
// one delete, and "approvers.delete.lost" commits one and then answers the
// armed error. The hook onState runs first.
func (a faultApprovers) DeleteDevice(ctx context.Context, id string, events ...store.OutboxEvent) error {
	a.f.call(&a.f.onState)
	if err := a.f.fault("approvers.delete"); err != nil {
		return err
	}
	if err := a.f.fault("approvers.delete.once"); err != nil {
		a.f.arm("approvers.delete.once", nil)
		return err
	}
	if err := a.f.fault("approvers.delete.lost"); err != nil {
		a.f.arm("approvers.delete.lost", nil)
		return errors.Join(a.ApproverRepo.DeleteDevice(ctx, id, events...), err)
	}
	if a.f.fault("approvers.delete.gone") != nil {
		if err := a.ApproverRepo.DeleteDevice(ctx, id); err != nil {
			return err
		}
	}
	return a.ApproverRepo.DeleteDevice(ctx, id, events...)
}

// TestApproverRevokeRecord pins the straza.audit.admin approver.revoke record
// of every lane that removes an approver device (spec/events revision 86). A
// removal with the device's own token, on the self route and on the admin
// route writes exactly one record with the reason and the actor the revision
// names, beside its straza.identity.updated event. The admin route names the
// owner only when it read the device and the owner first. A 404, a refused
// caller, a write the database refused twice and a device another request
// removed first write none, and a write that failed once or lost its answer
// writes one. A user delete and a SCIM deactivation each keep writing their
// own record.
func TestApproverRevokeRecord(t *testing.T) {
	t.Parallel()
	app, base, fs := testAppFault(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	adminSession, _ := checkinToken(t, app, base)
	botID, bot := mintConnectToken(t, base, adminSession, "approvals-bot", "approvals:write")
	_, reader := mintConnectToken(t, base, adminSession, "reader", "changes:read")
	scim := mintProvisioningToken(t, base, adminSession)
	scimID := apiTokenByName(t, app, "conformance").ID
	lin := mkHuman(t, app, "lin")
	mo := mkHuman(t, app, "max")
	_, linSession := storedSession(t, app, lin.ID, "", "self-service")
	_, linHarness := storedSession(t, app, lin.ID, "", "claude-code")
	linIDToken, err := app.tokens.MintIDToken(lin.ID, "straza", time.Hour, lin.Username, lin.Email)
	if err != nil {
		t.Fatal(err)
	}

	// remove names the device, or id when the row sets one, on one lane
	// and answers the status.
	type remove func(t *testing.T, owner store.User, device, deviceToken string) int
	ownToken := func(t *testing.T, _ store.User, _, deviceToken string) int {
		return adminReq(t, http.MethodDelete, base+"/v1/approver/enrollment", deviceToken, nil, nil)
	}
	ownRoute := func(bearer string) remove {
		return func(t *testing.T, _ store.User, _, _ string) int {
			return adminReq(t, http.MethodDelete, base+"/v1/approver/enrollment", bearer, nil, nil)
		}
	}
	selfRoute := func(bearer string) remove {
		return func(t *testing.T, _ store.User, device, _ string) int {
			return adminReq(t, http.MethodDelete, base+"/v1/self/devices/"+device, bearer, nil, nil)
		}
	}
	adminRoute := func(bearer string) remove {
		return func(t *testing.T, _ store.User, device, _ string) int {
			return adminReq(t, http.MethodDelete, base+"/v1/admin/approvers/"+device, bearer, nil, nil)
		}
	}
	userDelete := func(t *testing.T, owner store.User, _, _ string) int {
		return adminReq(t, http.MethodDelete, base+"/v1/admin/users/"+owner.ID, adminSession, nil, nil)
	}
	scimDeactivate := func(t *testing.T, owner store.User, _, _ string) int {
		code, _ := scimReq(t, http.MethodPatch, base, scim, "/scim/v2/Users/"+owner.ID,
			`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`)
		return code
	}

	the := func(u store.User) func(*testing.T) store.User { return func(*testing.T) store.User { return u } }
	person := func(name string) func(*testing.T) store.User {
		return func(t *testing.T) store.User { return mkHuman(t, app, name) }
	}
	scimPerson := func(name string) func(*testing.T) store.User {
		return func(t *testing.T) store.User {
			u, err := app.store.Users().GetByID(ctx, scimCreateUser(t, base, scim, `{"userName":"`+name+`","active":true}`))
			if err != nil {
				t.Fatal(err)
			}
			return u
		}
	}

	const (
		missing  = "apd_01a1ddbc-0000-7000-8000-000000000000"
		byPerson = "removed by the person"
		byAdmin  = "removed by an admin"
	)
	cases := []struct {
		name   string
		owner  func(*testing.T) store.User
		fault  string
		id     string
		remove remove
		status int
		// reason, actor, actorID and via are the record's; an empty reason
		// wants no record. named wants user and username.
		reason, actor, actorID, via string
		named                       bool
	}{
		{"the device's own token", the(lin), "", "", ownToken, http.StatusNoContent,
			byPerson, "lin", lin.ID, "approver-token", true},
		{"the device's own route with a session token", the(lin), "", "", ownRoute(linSession), http.StatusUnauthorized,
			"", "", "", "", false},
		{"the device's own token, a write the database refused", the(lin), "approvers.delete", "", ownToken, http.StatusInternalServerError,
			"", "", "", "", false},
		{"the device's own token, a write that failed once", the(lin), "approvers.delete.once", "", ownToken, http.StatusNoContent,
			byPerson, "lin", lin.ID, "approver-token", true},
		{"the device's own token, a write whose answer was lost", the(lin), "approvers.delete.lost", "", ownToken, http.StatusNoContent,
			byPerson, "lin", lin.ID, "approver-token", true},
		{"the device's own token, a device another request removed first", the(lin), "approvers.delete.gone", "", ownToken, http.StatusNoContent,
			"", "", "", "", false},

		{"the self route with a self-service session", the(lin), "", "", selfRoute(linSession), http.StatusNoContent,
			byPerson, "lin", lin.ID, "session", true},
		{"the self route with an ID token", the(lin), "", "", selfRoute(linIDToken), http.StatusNoContent,
			byPerson, "lin", lin.ID, "login", true},
		{"the self route, another person's device", the(mo), "", "", selfRoute(linSession), http.StatusNotFound,
			"", "", "", "", false},
		{"the self route, a missing id", the(lin), "", missing, selfRoute(linSession), http.StatusNotFound,
			"", "", "", "", false},
		{"the self route, a coding harness session", the(lin), "", "", selfRoute(linHarness), http.StatusForbidden,
			"", "", "", "", false},
		{"the self route, a write the database refused", the(lin), "approvers.delete", "", selfRoute(linSession), http.StatusInternalServerError,
			"", "", "", "", false},
		{"the self route, a write whose answer was lost", the(lin), "approvers.delete.lost", "", selfRoute(linSession), http.StatusNoContent,
			byPerson, "lin", lin.ID, "session", true},
		{"the self route, a device another request removed first", the(lin), "approvers.delete.gone", "", selfRoute(linSession), http.StatusNotFound,
			"", "", "", "", false},

		{"the admin route with a session", the(lin), "", "", adminRoute(adminSession), http.StatusOK,
			byAdmin, "kim", kim.ID, "session", true},
		{"the admin route with an admin API token", the(lin), "", "", adminRoute(bot), http.StatusOK,
			byAdmin, "approvals-bot", botID, "api-token", true},
		{"the admin route, the device could not be read", the(lin), "approvers", "", adminRoute(adminSession), http.StatusOK,
			byAdmin, "kim", kim.ID, "session", false},
		{"the admin route, the owner could not be read", the(lin), "users", "", adminRoute(bot), http.StatusOK,
			byAdmin, "approvals-bot", botID, "api-token", false},
		{"the admin route, a missing id", the(lin), "", missing, adminRoute(adminSession), http.StatusNotFound,
			"", "", "", "", false},
		{"the admin route, a token without the approvals area", the(lin), "", "", adminRoute(reader), http.StatusForbidden,
			"", "", "", "", false},
		{"the admin route, a write the database refused", the(lin), "approvers.delete", "", adminRoute(adminSession), http.StatusInternalServerError,
			"", "", "", "", false},
		{"the admin route, a write that failed once", the(lin), "approvers.delete.once", "", adminRoute(adminSession), http.StatusOK,
			byAdmin, "kim", kim.ID, "session", true},
		{"the admin route, a write whose answer was lost", the(lin), "approvers.delete.lost", "", adminRoute(adminSession), http.StatusOK,
			byAdmin, "kim", kim.ID, "session", true},
		{"the admin route, a device another request removed first", the(lin), "approvers.delete.gone", "", adminRoute(adminSession), http.StatusNotFound,
			"", "", "", "", false},

		{"a user delete", person("pia"), "", "", userDelete, http.StatusOK,
			"user deleted by admin", "kim", kim.ID, "session", true},
		{"a user delete, a removal whose answer was lost", person("pat"), "approvers.delete.lost", "", userDelete, http.StatusOK,
			"user deleted by admin", "kim", kim.ID, "session", true},
		{"a SCIM deactivation, a removal that failed once", scimPerson("leaves@x.io"), "approvers.delete.once", "", scimDeactivate, http.StatusOK,
			"deactivated via SCIM", "conformance", scimID, "api-token", true},
		{"a SCIM deactivation", scimPerson("leaver@x.io"), "", "", scimDeactivate, http.StatusOK,
			"deactivated via SCIM", "conformance", scimID, "api-token", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner := tc.owner(t)
			platform := "android"
			if strings.HasPrefix(tc.name, "the self route") {
				platform = "browser" // the self route removes no phone
			}
			_, device, deviceToken := enrollApproverOn(t, app, owner.ID, platform)
			named := device
			if tc.id != "" {
				named = tc.id
			}
			if tc.fault != "" {
				fs.arm(tc.fault, pgDown)
			}
			code := tc.remove(t, owner, named, deviceToken)
			fs.disarm()
			if code != tc.status {
				t.Fatalf("the removal = %d, want %d", code, tc.status)
			}
			var got []map[string]any
			for _, ev := range adminAuditEvents(t, app) {
				if ev["action"] == actionApproverRevoke && (ev["target"] == device || ev["target"] == tc.id) {
					got = append(got, ev)
				}
			}
			if tc.reason == "" {
				if len(got) != 0 {
					t.Errorf("approver.revoke records = %v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("approver.revoke records = %d %v, want exactly one", len(got), got)
			}
			want := map[string]any{"action": actionApproverRevoke, "target": device, "device": device,
				"reason": tc.reason, "actor": tc.actor, "actorId": tc.actorID, "actorVia": tc.via}
			if tc.named {
				want["user"], want["username"] = owner.ID, owner.Username
			}
			if string(mustJSON(got[0])) != string(mustJSON(want)) {
				t.Errorf("the record\n got %s\nwant %s", mustJSON(got[0]), mustJSON(want))
			}
			revoked := 0
			for _, ev := range identityUpdatedEvents(t, app) {
				if ev["action"] == "approver-device-revoked" && ev["device"] == device {
					revoked++
				}
			}
			if revoked != 1 {
				t.Errorf("approver-device-revoked events for the device = %d, want 1 beside the record", revoked)
			}
		})
	}
}
