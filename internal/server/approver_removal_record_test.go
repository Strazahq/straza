package server

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// refuseRevokeRecord makes the database refuse the approver.revoke record of
// the device id until the answered call.
func refuseRevokeRecord(t *testing.T, app *App, id string) (allow func()) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(app.cfg.SQLitePath()))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	run := func(stmt string) {
		t.Helper()
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE TRIGGER refuse_record BEFORE INSERT ON events_outbox
		WHEN NEW.ce LIKE '%approver.revoke%' AND NEW.ce LIKE '%` + id + `%'
		BEGIN SELECT RAISE(ABORT, 'the test refuses the record'); END`)
	return func() { t.Helper(); run(`DROP TRIGGER refuse_record`) }
}

// revokesOf counts the approver.revoke records and the announcements of the
// device id among recs.
func revokesOf(recs []string, id string) (records, announced int) {
	for _, rec := range recs {
		switch {
		case !strings.Contains(rec, id):
		case strings.HasPrefix(rec, "straza.audit.admin ") && strings.Contains(rec, `"approver.revoke"`):
			records++
		case strings.HasPrefix(rec, "straza.identity.updated ") && strings.Contains(rec, `"approver-device-revoked"`):
			announced++
		}
	}
	return records, announced
}

// TestApproverRemovalStandsWithItsRecord pins, for every way an approver
// device is removed, that the device stays when the database refuses its
// approver.revoke record, with nothing announced, and that the removal sent
// again once the record can be written writes each once. The routes of a
// person and an admin answer 500, and a removal that follows another change
// lets that change stand.
func TestApproverRemovalStandsWithItsRecord(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	admin, _ := checkinToken(t, app, base)
	scim := mintProvisioningToken(t, base, admin)

	del := func(path, bearer string) int {
		return adminReq(t, http.MethodDelete, base+path, bearer, nil, nil)
	}
	active := func(id string, on string) int {
		code, _ := scimReq(t, http.MethodPatch, base, scim, "/scim/v2/Users/"+id,
			`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":`+on+`}]}`)
		return code
	}
	person := func(t *testing.T, name string) store.User { return mkHuman(t, app, name) }
	viaSCIM := func(t *testing.T, name string) store.User {
		u, err := app.store.Users().GetByID(ctx, scimCreateUser(t, base, scim, `{"userName":"`+name+`","active":true}`))
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	allowed := store.ApproverDevice{Platform: "android"}
	for _, tc := range []struct {
		name   string
		owner  func(t *testing.T, name string) store.User
		device store.ApproverDevice
		remove func(t *testing.T, owner store.User, d newDevice) int
		// refused is the status while the record is refused, and done the
		// one of the removal sent again, 0 when it cannot be sent again.
		refused, done int
	}{
		{"the device's own token", person, allowed, func(_ *testing.T, _ store.User, d newDevice) int {
			return del("/v1/approver/enrollment", d.token)
		}, http.StatusInternalServerError, http.StatusNoContent},
		{"the self route", person, store.ApproverDevice{Platform: "browser"}, func(t *testing.T, owner store.User, d newDevice) int {
			_, session := storedSession(t, app, owner.ID, "", "self-service")
			return del("/v1/self/devices/"+d.ID, session)
		}, http.StatusInternalServerError, http.StatusNoContent},
		{"the admin route", person, allowed, func(_ *testing.T, _ store.User, d newDevice) int {
			return del("/v1/admin/approvers/"+d.ID, admin)
		}, http.StatusInternalServerError, http.StatusOK},
		{"the admin route, a waiting device", person, store.ApproverDevice{Platform: "android", State: store.ApproverPending}, func(_ *testing.T, _ store.User, d newDevice) int {
			return del("/v1/admin/approvers/"+d.ID, admin)
		}, http.StatusInternalServerError, http.StatusOK},
		{"a user delete", person, allowed, func(_ *testing.T, owner store.User, _ newDevice) int {
			return del("/v1/admin/users/"+owner.ID, admin)
		}, http.StatusOK, 0},
		{"a SCIM deactivation", viaSCIM, allowed, func(_ *testing.T, owner store.User, _ newDevice) int {
			return active(owner.ID, "false")
		}, http.StatusOK, http.StatusOK},
		{"a waiting device after the person's last phone", person, store.ApproverDevice{Platform: "browser", State: store.ApproverPending}, func(t *testing.T, owner store.User, _ newDevice) int {
			return del("/v1/admin/approvers/"+phone39(t, app, owner, "phone").ID, admin)
		}, http.StatusOK, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := tc.owner(t, strings.ReplaceAll(tc.name, " ", "-"))
			tc.device.UserID = owner.ID
			d := putDevice(t, app, tc.device, time.Minute)
			state := deviceState(t, app, d.ID)

			allow := refuseRevokeRecord(t, app, d.ID)
			code := 0
			recs := recordsDuring(t, app, func() { code = tc.remove(t, owner, d) })
			allow()
			if code != tc.refused {
				t.Errorf("the removal without its record = %d, want %d", code, tc.refused)
			}
			if got := deviceState(t, app, d.ID); got != state {
				t.Errorf("the device whose record was refused reads %q, want %q", got, state)
			}
			if records, announced := revokesOf(recs, d.ID); records != 0 || announced != 0 {
				t.Errorf("the refused removal wrote %d records and %d announcements, want none", records, announced)
			}
			if tc.done == 0 {
				return
			}
			recs = recordsDuring(t, app, func() { code = tc.remove(t, owner, d) })
			if code != tc.done || deviceState(t, app, d.ID) != "gone" {
				t.Errorf("the removal sent again = %d and leaves the device %s, want %d and gone", code, deviceState(t, app, d.ID), tc.done)
			}
			if records, announced := revokesOf(recs, d.ID); records != 1 || announced != 1 {
				t.Errorf("the removal sent again wrote %d records and %d announcements, want one of each", records, announced)
			}
		})
	}
}

// DeleteWaitingOf fails once while "approvers.waiting.once" is armed.
func (a faultApprovers) DeleteWaitingOf(ctx context.Context, userID string, record func(store.ApproverDevice) ([]store.OutboxEvent, error)) ([]store.ApproverDevice, error) {
	if err := a.f.fault("approvers.waiting.once"); err != nil {
		a.f.arm("approvers.waiting.once", nil)
		return nil, err
	}
	return a.ApproverRepo.DeleteWaitingOf(ctx, userID, record)
}

// TestLastPhoneTakesWaitingDevicesAtTheSecondTry pins that a removal of the
// waiting devices that failed once is tried again, so the device that waited
// goes with the person's last phone and with one record.
func TestLastPhoneTakesWaitingDevicesAtTheSecondTry(t *testing.T) {
	t.Parallel()
	app, base, faults := testAppFault(t)
	lin := mkHuman(t, app, "lin")
	phone := phone39(t, app, lin, "phone")
	waits := putDevice(t, app, store.ApproverDevice{UserID: lin.ID, Platform: "browser", State: store.ApproverPending}, time.Minute)
	faults.arm("approvers.waiting.once", pgDown)
	code := 0
	recs := recordsDuring(t, app, func() {
		code = adminReq(t, http.MethodDelete, base+"/v1/approver/enrollment", phone.token, nil, nil)
	})
	if got := deviceState(t, app, waits.ID); code != http.StatusNoContent || got != "gone" {
		t.Errorf("the removal = %d and leaves the waiting device %s, want 204 and gone", code, got)
	}
	for _, id := range []string{phone.ID, waits.ID} {
		if records, announced := revokesOf(recs, id); records != 1 || announced != 1 {
			t.Errorf("%s has %d records and %d announcements, want one of each", id, records, announced)
		}
	}
}
