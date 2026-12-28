package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/entragraph"
	"github.com/strazahq/straza/internal/scim"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// TestDeactivationOfAnInactiveAccount pins what an identity manager's
// deactivation does to an account that is already not active, because an
// administrator disabled it first. It removes the person's own rows, the
// local password, the approver devices, the machine enrollments and the
// agent key, each with its one record, and it revokes the user no second
// time and writes no status. Only what is still there leaves a record, and
// the same deactivation sent again writes no record, no revocation and no
// event about what went. After an administrator enables the account, no
// call is answered with the old sign-in. A SCIM write that does not ask for
// a deactivation keeps everything.
func TestDeactivationOfAnInactiveAccount(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	token := mintProvisioningToken(t, base, bearer)
	ctx := context.Background()
	server, err := app.store.Apps().Create(ctx, store.App{Name: "srv", RuntimeKind: "remote", Manifest: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	patchUser := func(t *testing.T, id string, body map[string]any) {
		t.Helper()
		if code := adminReq(t, http.MethodPatch, base+"/v1/admin/users/"+id, bearer, body, nil); code != http.StatusOK {
			t.Fatalf("admin PATCH = %d", code)
		}
	}
	send := func(method, body string, want int) func(*testing.T, string, string) {
		return func(t *testing.T, id, username string) {
			t.Helper()
			if code, out := scimReq(t, method, base, token, "/scim/v2/Users/"+id, strings.ReplaceAll(body, "USERNAME", username)); code != want {
				t.Fatalf("SCIM %s = %d %v, want %d", method, code, out, want)
			}
		}
	}
	patch := func(op string) func(*testing.T, string, string) {
		return send(http.MethodPatch, `{"schemas":["`+scim.SchemaPatch+`"],"Operations":[`+op+`]}`, http.StatusOK)
	}
	cases := []struct {
		name       string
		deactivate func(t *testing.T, id, username string)
		// What the account holds. all stands for every one of the five.
		row, password, phone, machine, key, all bool
		keeps                                   bool
	}{
		{name: "PATCH active false", deactivate: patch(`{"op":"replace","path":"active","value":false}`), all: true},
		{name: "PATCH with no path", deactivate: patch(`{"op":"replace","value":{"active":"False"}}`), all: true},
		{name: "PUT with active false", deactivate: send(http.MethodPut, `{"schemas":["`+scim.SchemaUser+`"],"userName":"USERNAME","active":false}`, http.StatusOK), all: true},
		{name: "DELETE", deactivate: send(http.MethodDelete, "", http.StatusNoContent), all: true},
		{name: "only a sign-in is left", deactivate: send(http.MethodDelete, "", http.StatusNoContent), row: true},
		{name: "only the password is left", deactivate: send(http.MethodDelete, "", http.StatusNoContent), password: true},
		{name: "only an approver device is left", deactivate: send(http.MethodDelete, "", http.StatusNoContent), phone: true},
		{name: "only a machine enrollment is left", deactivate: send(http.MethodDelete, "", http.StatusNoContent), machine: true},
		{name: "only the agent key is left", deactivate: send(http.MethodDelete, "", http.StatusNoContent), key: true},
		{name: "nothing is left", deactivate: send(http.MethodDelete, "", http.StatusNoContent)},
		{name: "PATCH of a title alone", deactivate: patch(`{"op":"replace","path":"title","value":"Engineer"}`), all: true, keeps: true},
		{name: "an administrator disables it again", deactivate: func(t *testing.T, id, _ string) {
			patchUser(t, id, map[string]any{"status": "disabled"})
		}, all: true, keeps: true},
	}
	for i, tc := range cases {
		if tc.all {
			tc.row, tc.password, tc.phone, tc.machine, tc.key = true, true, true, true, true
		}
		t.Run(tc.name, func(t *testing.T) {
			username := fmt.Sprintf("leaver-%d@x.io", i)
			id := scimCreateUser(t, base, token, `{"userName":"`+username+`","active":true}`)
			var credential string
			if tc.row {
				credential = dueGrant(t, app, server.ID, id, false).ID
			}
			if tc.password {
				patchUser(t, id, map[string]any{"password": "correct-horse-7"})
			}
			holds := func() enrolled {
				t.Helper()
				return enrolledOf(t, app, id)
			}
			if tc.phone {
				enrollApprover(t, app, id)
			}
			if tc.machine {
				seedKeyDevice(t, app, newKeyHolder(t, base), id)
			}
			if tc.key {
				if err := app.store.Settings().Set(ctx, nhiKeyPrefix+id, `{"public_key":"a2V5"}`); err != nil {
					t.Fatal(err)
				}
			}
			patchUser(t, id, map[string]any{"status": "disabled"})
			had := enrolled{phones: count(tc.phone), machines: count(tc.machine), keys: count(tc.key)}
			if got := holds(); got != had {
				t.Fatalf("control: after the administrator's disable the account holds %+v, want %+v", got, had)
			}
			revocations := func() int {
				t.Helper()
				rows, err := app.store.Revocations().ListByTarget(ctx, store.RevokeUser, id)
				if err != nil {
					t.Fatal(err)
				}
				return len(rows)
			}
			revoked := revocations()
			about := func(d map[string]any) bool { return d["user"] == id }
			every := func(map[string]any) bool { return true }

			since := outboxSince(t, app)
			tc.deactivate(t, id, username)
			after, err := app.store.Users().GetByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if after.Status != store.UserDisabled {
				t.Errorf("the account reads %q, want disabled", after.Status)
			}
			wantRow, wantPassword := tc.row && !tc.keeps, tc.password && !tc.keeps
			if left := len(userGrants(t, app, id)); (left == 0) != (!tc.row || wantRow) {
				t.Errorf("the account holds %d rows afterwards", left)
			}
			if (after.PasswordHash == "") != (!tc.password || wantPassword) {
				t.Errorf("the account holds a password %v afterwards", after.PasswordHash != "")
			}
			wantLeft, wantGone := had, enrolled{}
			if !tc.keeps {
				wantLeft, wantGone = wantGone, wantLeft
			}
			if got := holds(); got != wantLeft {
				t.Errorf("the account holds %+v afterwards, want %+v", got, wantLeft)
			}
			for action, want := range map[string]int{actionApproverRevoke: wantGone.phones, actionDeviceRevoke: wantGone.machines, actionNHIKeyRemoved: wantGone.keys} {
				got := since("straza.audit.admin", func(d map[string]any) bool { return about(d) && d["action"] == action })
				if len(got) != want {
					t.Errorf("the %s records = %v, want %d", action, got, want)
				}
				for _, rec := range got {
					if rec["reason"] != "deactivated via SCIM" || rec["actor"] != "conformance" {
						t.Errorf("the %s record = %v, want the reason and the provisioning token as the actor", action, rec)
					}
				}
			}
			removed := since("straza.audit.admin", func(d map[string]any) bool { return about(d) && d["action"] == "apps.grant.remove" })
			events := since("straza.apps.updated", every)
			if wantRow {
				if len(removed) != 1 || removed[0]["app"] != "srv" || removed[0]["credentialId"] != credential ||
					removed[0]["kind"] != store.CredOAuth || removed[0]["reason"] != "deactivated via SCIM" || removed[0]["actor"] != "conformance" {
					t.Errorf("the apps.grant.remove records = %v, want one for srv with the provisioning token as the actor", removed)
				}
				if len(events) != 1 || events[0]["change"] != "grant" || events[0]["app"] != "srv" {
					t.Errorf("the events to the other replicas = %v, want one grant change of srv", events)
				}
			} else if len(removed) != 0 || len(events) != 0 {
				t.Errorf("the records %v and the events %v, want none", removed, events)
			}
			cleared := since("straza.audit.admin", func(d map[string]any) bool {
				return about(d) && d["action"] == actionUserUpdate && fmt.Sprint(d["changed"]) == "[password]"
			})
			if wantPassword {
				if len(cleared) != 1 || cleared[0]["actor"] != "conformance" {
					t.Errorf("the user.update records of the password = %v, want one with the provisioning token as the actor", cleared)
				}
			} else if len(cleared) != 0 {
				t.Errorf("the user.update records of the password = %v, want none", cleared)
			}
			if tc.keeps {
				patchUser(t, id, map[string]any{"status": "active"})
				if value, _, held := storedRow(t, app, server.ID, id); !held || value != "old words" {
					t.Errorf("after an enable the account's sign-in is held %v", held)
				}
				return
			}
			if n := revocations(); n != revoked {
				t.Errorf("the account has %d revocation rows, want the %d of the administrator's disable", n, revoked)
			}
			if got := since("straza.revocation.user", every); len(got) != 0 {
				t.Errorf("a second revocation went out: %v", got)
			}
			if got := since("straza.audit.identity", func(d map[string]any) bool { return about(d) && d["action"] == "user.killed" }); len(got) != 0 {
				t.Errorf("a second user.killed record was written: %v", got)
			}

			again := outboxSince(t, app)
			tc.deactivate(t, id, username)
			for _, subject := range []string{"straza.audit.admin", "straza.audit.identity", "straza.revocation.user", "straza.revocation.device", "straza.apps.updated"} {
				if got := again(subject, every); len(got) != 0 {
					t.Errorf("the same deactivation again wrote on %s: %v", subject, got)
				}
			}
			if got := again("straza.identity.updated", func(d map[string]any) bool { return d["action"] != nil }); len(got) != 0 {
				t.Errorf("the same deactivation again wrote about a device: %v", got)
			}
			patchUser(t, id, map[string]any{"status": "active"})
			if got := app.broker.ForUser(server.ID, id); got.Present || got.Secret != nil {
				t.Errorf("after an enable the removed sign-in is answered: present %v", got.Present)
			}
		})
	}
}

// enrolled counts what a person signs in or decides with beside the own
// rows and the password.
type enrolled struct{ phones, machines, keys int }

func count(holds bool) int {
	if holds {
		return 1
	}
	return 0
}

func enrolledOf(t *testing.T, app *App, userID string) enrolled {
	t.Helper()
	ctx := context.Background()
	phones, err := app.store.Approvers().ListDevices(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	machines, err := app.store.Devices().ListByUser(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = app.store.Settings().Get(ctx, nhiKeyPrefix+userID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return enrolled{len(phones), len(machines), count(err == nil)}
}

// TestLeftoversThatFailedGoAtTheNextDeactivation pins that a removal which
// failed is finished by the deactivation sent again: the answer is a success
// both times, the device that stayed leaves its one record at the second,
// and what went at the first leaves none there.
func TestLeftoversThatFailedGoAtTheNextDeactivation(t *testing.T) {
	t.Parallel()
	log, _ := captureLogger()
	app, base, ls := testAppLeaving(t, log)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	token := mintProvisioningToken(t, base, bearer)
	id := scimCreateUser(t, base, token, `{"userName":"halfway@x.io","active":true}`)
	enrollApprover(t, app, id)
	seedKeyDevice(t, app, newKeyHolder(t, base), id)
	if code := adminReq(t, http.MethodPatch, base+"/v1/admin/users/"+id, bearer, map[string]any{"status": "disabled"}, nil); code != http.StatusOK {
		t.Fatalf("admin PATCH = %d", code)
	}
	ls.arm(beforeApproverDelete, refuseDeletes(2)) // a removal tries the delete twice
	for i, want := range []struct {
		left            enrolled
		phones, machine int // the records of this deactivation
	}{{enrolled{phones: 1}, 0, 1}, {enrolled{}, 1, 0}} {
		since := outboxSince(t, app)
		if code, out := scimReq(t, http.MethodDelete, base, token, "/scim/v2/Users/"+id, ""); code != http.StatusNoContent {
			t.Fatalf("deactivation %d = %d %v, want 204", i+1, code, out)
		}
		if got := enrolledOf(t, app, id); got != want.left {
			t.Errorf("after deactivation %d the account holds %+v, want %+v", i+1, got, want.left)
		}
		of := func(action string) int {
			return len(since("straza.audit.admin", func(d map[string]any) bool { return d["user"] == id && d["action"] == action }))
		}
		if p, m := of(actionApproverRevoke), of(actionDeviceRevoke); p != want.phones || m != want.machine {
			t.Errorf("deactivation %d left %d approver and %d device records, want %d and %d", i+1, p, m, want.phones, want.machine)
		}
	}
}

// TestEntraDeactivationOfAnInactiveAccount pins the same rule for the Entra
// sync: a person whom an administrator disabled first loses the own rows and
// the local password at the pass that reads the account as disabled, each
// with one record of origin entra, no actor and the reason, and with no
// second revocation. The approver devices and the machine enrollments stay,
// as they do when Entra disables an active person. Every later pass writes
// nothing.
func TestEntraDeactivationOfAnInactiveAccount(t *testing.T) {
	t.Parallel()
	app := entraSyncApp(t, "people")
	ctx := context.Background()
	server, err := app.store.Apps().Create(ctx, store.App{Name: "srv", RuntimeKind: "remote", Manifest: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	ben, err := app.store.Users().Create(ctx, store.User{Username: "ben@example.com", ExternalID: "oid-ben", Origin: store.OriginEntra, PasswordHash: "a stored hash"})
	if err != nil {
		t.Fatal(err)
	}
	row := dueGrant(t, app, server.ID, ben.ID, false)
	enrollApprover(t, app, ben.ID)
	seedKeyDevice(t, app, newKeyHolder(t, app.cfg.Server.PublicURL), ben.ID)
	disabled := store.UserDisabled
	if _, err := app.store.Users().UpdateFields(ctx, ben.ID, store.UserFields{Status: &disabled}, nil); err != nil {
		t.Fatal(err)
	}
	graph := &stubGraph{}
	syncer := app.entraSyncer(graph)
	syncer.Pass(ctx) // creates the groups
	off := false
	graph.members = []entragraph.Member{{ID: "oid-ben", Kind: entragraph.KindUser, Enabled: &off, UPN: "ben@example.com"}}

	since := outboxSince(t, app)
	syncer.Pass(ctx)
	after, err := app.store.Users().GetByID(ctx, ben.ID)
	if err != nil || after.Status != store.UserDisabled || after.PasswordHash != "" {
		t.Errorf("ben after the pass = %+v, %v; want disabled with no password", after, err)
	}
	if left := userGrants(t, app, ben.ID); len(left) != 0 {
		t.Errorf("ben holds %d rows after the pass, want none", len(left))
	}
	if got, want := enrolledOf(t, app, ben.ID), (enrolled{phones: 1, machines: 1}); got != want {
		t.Errorf("ben holds %+v after the pass, want %+v kept", got, want)
	}
	const reason = "the account is disabled in Entra"
	every := func(map[string]any) bool { return true }
	removed := since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == "apps.grant.remove" })
	if len(removed) != 1 || removed[0]["credentialId"] != row.ID || removed[0]["user"] != ben.ID || removed[0]["reason"] != reason {
		t.Fatalf("the apps.grant.remove records = %v, want one for ben's row", removed)
	}
	noActorIn(t, removed[0])
	updated := since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == actionUserUpdate })
	if len(updated) != 1 || updated[0]["user"] != ben.ID || fmt.Sprint(updated[0]["changed"]) != "[password]" ||
		updated[0]["origin"] != store.OriginEntra || updated[0]["reason"] != reason {
		t.Fatalf("the user.update records = %v, want one of the password", updated)
	}
	noActorIn(t, updated[0])
	for _, subject := range []string{"straza.revocation.user", "straza.audit.identity"} {
		if got := since(subject, every); len(got) != 0 {
			t.Errorf("the pass wrote on %s, want no second revocation: %v", subject, got)
		}
	}
	if got := since("straza.apps.updated", every); len(got) != 1 {
		t.Errorf("the events to the other replicas = %v, want one", got)
	}

	again := outboxSince(t, app)
	syncer.Pass(ctx)
	aboutBen := func(d map[string]any) bool { return d["user"] == ben.ID || d["id"] == ben.ID || d["change"] == "grant" }
	for _, subject := range []string{"straza.audit.admin", "straza.audit.identity", "straza.identity.updated", "straza.apps.updated"} {
		if got := again(subject, aboutBen); len(got) != 0 {
			t.Errorf("a later pass wrote on %s: %v", subject, got)
		}
	}
}

// TestLeaverRowsGoWithOneLoad pins the removal of a leaver's rows when one
// load of the credentials takes longer than the bound of a write: every row
// is gone with one statement and one load, each row leaves one record and
// one event that name its server, and this process has loaded the change. A
// deactivation by either identity source and an administrator's delete use
// the same removal.
func TestLeaverRowsGoWithOneLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		remove func(app *App, base, bearer, id string) error
	}{
		{"an identity manager deactivates", func(app *App, _, _, id string) error {
			_, err := app.scimDeactivate(context.Background(), id, "deactivated via SCIM")
			return err
		}},
		{"Entra disables", func(app *App, _, _, id string) error {
			_, err := app.entraPeople().Disable(context.Background(), id, "the account is disabled in Entra")
			return err
		}},
		{"an administrator deletes", func(_ *App, base, bearer, id string) error {
			req, err := http.NewRequest(http.MethodDelete, base+"/v1/admin/users/"+id, nil)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+bearer)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("the delete answered %d", resp.StatusCode)
			}
			return nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, buf := captureLogger()
			app, base, fs := testAppLoadFault(t, log)
			seedGatewayUser(t, app, "kim", AdminRole)
			bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
			ctx := context.Background()
			leaver, err := app.store.Users().Create(ctx, store.User{Username: "leaver"})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{} // the credential id and its server
			servers := map[string]string{}
			for i := range 5 {
				s, err := app.store.Apps().Create(ctx, store.App{Name: fmt.Sprintf("srv-%d", i), RuntimeKind: "remote", Manifest: "{}"})
				if err != nil {
					t.Fatal(err)
				}
				servers[s.ID] = s.Name
				want[dueGrant(t, app, s.ID, leaver.ID, false).ID] = s.Name
			}
			since := outboxSince(t, app)
			loads, deletes := fs.loads.Load(), fs.deletes.Load()
			fs.slow.Store(int64(auditInsertTimeout + 500*time.Millisecond))
			err = tc.remove(app, base, bearer, leaver.ID)
			fs.slow.Store(0)
			if err != nil {
				t.Fatal(err)
			}
			if left := userGrants(t, app, leaver.ID); len(left) != 0 {
				t.Errorf("%d of 5 rows are left", len(left))
			}
			if l, d := fs.loads.Load()-loads, fs.deletes.Load()-deletes; l != 1 || d != 1 {
				t.Errorf("the removal took %d loads and %d statements, want one of each", l, d)
			}
			removed := map[string]string{}
			for _, d := range since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == "apps.grant.remove" }) {
				removed[fmt.Sprint(d["credentialId"])] += fmt.Sprint(d["app"])
			}
			if fmt.Sprint(removed) != fmt.Sprint(want) {
				t.Errorf("the records name %v, want one for each of %v", removed, want)
			}
			events := map[string]int{}
			for _, d := range since("straza.apps.updated", func(d map[string]any) bool { return d["change"] == "grant" }) {
				events[fmt.Sprint(d["app"])]++
			}
			for id, name := range servers {
				if events[name] != 1 {
					t.Errorf("%d events name %s, want one", events[name], name)
				}
				if got := app.broker.ForUser(id, leaver.ID); got.Present || got.Secret != nil {
					t.Errorf("this process still holds the row on %s", name)
				}
			}
			if strings.Contains(buf.String(), "could not load it") {
				t.Errorf("the load was cut: %s", buf.String())
			}
		})
	}
}

// TestLeaverRowsNotLoaded pins the other end of the same removal: when the
// one load fails, this process answers none of the removed sign-ins, on any
// server, and still writes one record for each row.
func TestLeaverRowsNotLoaded(t *testing.T) {
	t.Parallel()
	log, _ := captureLogger()
	app, _, fs := testAppLoadFault(t, log)
	ctx := context.Background()
	leaver, err := app.store.Users().Create(ctx, store.User{Username: "leaver"})
	if err != nil {
		t.Fatal(err)
	}
	stays, err := app.store.Users().Create(ctx, store.User{Username: "stays"})
	if err != nil {
		t.Fatal(err)
	}
	var servers []store.App
	for i := range 3 {
		s, err := app.store.Apps().Create(ctx, store.App{Name: fmt.Sprintf("srv-%d", i), RuntimeKind: "remote", Manifest: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		servers = append(servers, s)
		for _, u := range []store.User{leaver, stays} {
			if _, err := app.broker.SetToken(ctx, s.ID, u.ID, "words of "+u.Username, secrets.GrantMeta{AllowAgents: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	fs.failing.Store(true)
	app.deprovisionGrants(ctx, leaver.ID, "user deleted by admin")
	for _, s := range servers {
		if got := app.broker.ForUser(s.ID, leaver.ID); got.Secret != nil || got.AllowAgents {
			t.Errorf("%s still answers the removed token of the leaver", s.Name)
		}
		if got := app.broker.ForUser(s.ID, stays.ID); got.Secret == nil || got.Secret.Value != "words of stays" {
			t.Errorf("%s no longer answers the token of the person who stays", s.Name)
		}
	}
	fs.failing.Store(false)
	if got := grantRemoveEvents(t, app, leaver.ID); len(got) != 3 {
		t.Errorf("the apps.grant.remove records = %v, want three", got)
	}
}

// TestSCIMReviveRemovesWhatAnAdminDisableKept pins a SCIM create that hands
// the row of a disabled account on. An administrator's disable keeps what
// the person holds, so the revive removes all of it first, each with its one
// record and the reason, and the newcomer gets the row with none of it. A
// removal that fails stops the revive with the sentence and leaves the
// account disabled as it was, and the create sent again revives it. A create
// that revives nothing removes nothing.
func TestSCIMReviveRemovesWhatAnAdminDisableKept(t *testing.T) {
	t.Parallel()
	app, base, ls := testAppLeaving(t, slog.New(slog.DiscardHandler))
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	token := mintProvisioningToken(t, base, bearer)
	ctx := context.Background()
	server, err := app.store.Apps().Create(ctx, store.App{Name: "srv", RuntimeKind: "remote", Manifest: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		name     string
		refusals int  // how many removals of the rows the store refuses
		active   bool // no administrator disabled the account
	}{
		{name: "every removal lands"},
		{name: "the removal of the rows fails once", refusals: 1},
		{name: "the account is active", active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			username := fmt.Sprintf("rehired-%d@x.io", i)
			id := scimCreateUser(t, base, token, `{"userName":"`+username+`","externalId":"hr-1-`+username+`","active":true}`)
			dueGrant(t, app, server.ID, id, false)
			enrollApprover(t, app, id)
			seedKeyDevice(t, app, newKeyHolder(t, base), id)
			if err := app.store.Settings().Set(ctx, nhiKeyPrefix+id, `{"public_key":"a2V5"}`); err != nil {
				t.Fatal(err)
			}
			set := map[string]any{"password": "correct-horse-7"}
			if !tc.active {
				set["status"] = "disabled"
			}
			if code := adminReq(t, http.MethodPatch, base+"/v1/admin/users/"+id, bearer, set, nil); code != http.StatusOK {
				t.Fatalf("admin PATCH = %d", code)
			}
			all := enrolled{phones: 1, machines: 1, keys: 1}
			create := func() (int, map[string]any) {
				t.Helper()
				return scimReq(t, http.MethodPost, base, token, "/scim/v2/Users",
					`{"userName":"`+username+`","externalId":"hr-2-`+username+`","displayName":"Another Person","active":true}`)
			}
			since := outboxSince(t, app)
			if tc.active {
				if code, out := create(); code != http.StatusConflict {
					t.Errorf("the create = %d %v, want 409", code, out)
				}
				if got := enrolledOf(t, app, id); got != all || len(userGrants(t, app, id)) != 1 {
					t.Errorf("the active account holds %+v and %d rows afterwards, want everything", got, len(userGrants(t, app, id)))
				}
				return
			}
			if tc.refusals > 0 {
				ls.arm(beforeGrantRemoval, refuseDeletes(tc.refusals))
				code, out := create()
				ls.arm(beforeGrantRemoval, nil)
				if code != http.StatusInternalServerError || out["detail"] != wantReviveRefused {
					t.Errorf("the create whose removal fails = %d %v, want 500 with the sentence", code, out)
				}
				if u, err := app.store.Users().GetByID(ctx, id); err != nil || u.Status != store.UserDisabled || u.ExternalID != "hr-1-"+username {
					t.Errorf("the row after the refused revive = %+v, %v; want it disabled as it was", u, err)
				}
				if n := len(userGrants(t, app, id)); n != 1 {
					t.Errorf("%d rows after the refused revive, want the one that was not removed", n)
				}
			}
			if code, out := create(); code != http.StatusCreated || out["id"] != id {
				t.Fatalf("the create = %d %v, want 201 with id %s", code, out, id)
			}
			u, err := app.store.Users().GetByID(ctx, id)
			if err != nil || u.Status != store.UserActive || u.PasswordHash != "" {
				t.Errorf("the revived row = %+v, %v; want it active with no password", u, err)
			}
			if got, n := enrolledOf(t, app, id), len(userGrants(t, app, id)); got != (enrolled{}) || n != 0 {
				t.Errorf("the revived account holds %+v and %d rows, want nothing", got, n)
			}
			if got := app.broker.ForUser(server.ID, id); got.Present || got.Secret != nil {
				t.Error("the revived account is answered with the earlier sign-in")
			}
			for _, action := range []string{"apps.grant.remove", actionApproverRevoke, actionDeviceRevoke, actionNHIKeyRemoved} {
				got := since("straza.audit.admin", func(d map[string]any) bool { return d["user"] == id && d["action"] == action })
				if len(got) != 1 || got[0]["reason"] != "revived via SCIM" || got[0]["actor"] != "conformance" {
					t.Errorf("the %s records = %v, want one with the reason revived via SCIM and the provisioning token as the actor", action, got)
				}
			}
			cleared := since("straza.audit.admin", func(d map[string]any) bool {
				return d["user"] == id && d["action"] == actionUserUpdate && fmt.Sprint(d["changed"]) == "[password]"
			})
			if len(cleared) != 1 {
				t.Errorf("the user.update records of the password = %v, want one", cleared)
			}
		})
	}
}

// TestLeaverRowsWhoseDeleteLostItsAnswer pins a deactivation whose delete of
// the person's rows landed while its answer was lost: the process answers
// none of the rows from then on, also after an administrator enables the
// account, and loads what the store holds once the database answers again.
func TestLeaverRowsWhoseDeleteLostItsAnswer(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, base, fs := testAppLoadFault(t, log)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	token := mintProvisioningToken(t, base, bearer)
	server, err := app.store.Apps().Create(context.Background(), store.App{Name: "srv", RuntimeKind: "remote", Manifest: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	id := scimCreateUser(t, base, token, `{"userName":"lost@x.io","active":true}`)
	dueGrant(t, app, server.ID, id, false)
	fs.lost.Store(true)
	code, out := scimReq(t, http.MethodDelete, base, token, "/scim/v2/Users/"+id, "")
	fs.lost.Store(false)
	if code != http.StatusNoContent {
		t.Fatalf("the deactivation = %d %v, want 204", code, out)
	}
	if n := len(userGrants(t, app, id)); n != 0 {
		t.Fatalf("control: the store holds %d rows, want none", n)
	}
	if code := adminReq(t, http.MethodPatch, base+"/v1/admin/users/"+id, bearer, map[string]any{"status": "active"}, nil); code != http.StatusOK {
		t.Fatalf("admin PATCH = %d", code)
	}
	if got := app.broker.ForUser(server.ID, id); got.Secret != nil {
		t.Error("the process answers the removed sign-in")
	}
	if !strings.Contains(buf.String(), "deprovision: grant delete failed") {
		t.Errorf("the log does not name the delete: %s", buf.String())
	}
	waitFor(t, "the load of what the store holds", func() bool { return !app.broker.ForUser(server.ID, id).Present })
}
