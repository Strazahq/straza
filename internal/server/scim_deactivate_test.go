package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/strazahq/straza/internal/scim"
	"github.com/strazahq/straza/internal/store"
)

// scimSend sends one SCIM request with the raw body and answers the status,
// the request id the server answered with and the decoded body.
func scimSend(t *testing.T, method, url, token, body string) (int, string, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/scim+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, resp.Header.Get(requestIDHeader), out
}

// UpdateRenaming, the attribute write of a SCIM PUT and PATCH, fails while
// "users.attributes" is armed, before it writes anything. While
// "users.attributes.lost" is armed it commits and then answers the armed
// error, as a commit whose answer the connection lost does.
func (u faultUsers) UpdateRenaming(ctx context.Context, row store.User) (store.User, []string, error) {
	if err := u.f.fault("users.attributes"); err != nil {
		return store.User{}, nil, err
	}
	written, moved, err := u.UserRepo.UpdateRenaming(ctx, row)
	if lost := u.f.fault("users.attributes.lost"); err == nil && lost != nil {
		return written, moved, lost
	}
	return written, moved, err
}

// TestSCIMDeactivationCommitsWithItsRevocation pins the SCIM deactivation
// an identity manager such as midPoint sends, a PATCH of active false, a PUT
// with active false and a DELETE, which write the disabled status, the
// revocation row of origin scim and its straza.revocation.user event
// together. A refused write answers a SCIM 500 whose detail says the
// deactivation was not saved, with one Error record and one error count,
// and leaves the user active with its session and grant, refused only by
// this server's denylist until strazactl users unlock. The identity
// manager's next reconciliation resends it, and the resend lands each record
// once. A write without a clear answer is settled by asking the store. A
// committed one finishes as a clean commit, one that did not commit gets the
// not-saved detail, and one the store cannot settle keeps the unsure detail.
func TestSCIMDeactivationCommitsWithItsRevocation(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, base, fs := testAppFaultLog(t, log)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	token := mintProvisioningToken(t, base, bearer)
	ctx := context.Background()
	const reason = "deactivated via SCIM"
	lostConn := &pgconn.PgError{Severity: "FATAL", Code: "08006", Message: "connection failure during the commit"}
	connClosed := closedConnErr{}

	writes := []struct {
		name, method, route, identity string
		body                          func(username string) string
		ok                            int
	}{
		{name: "PATCH active false", method: http.MethodPatch, route: "PATCH /scim/v2/Users/{id}",
			identity: "straza.identity.updated", ok: http.StatusOK,
			body: func(string) string {
				return `{"schemas":["` + scim.SchemaPatch + `"],"Operations":[{"op":"replace","path":"active","value":false}]}`
			}},
		{name: "PUT with active false", method: http.MethodPut, route: "PUT /scim/v2/Users/{id}",
			identity: "straza.identity.updated", ok: http.StatusOK,
			body: func(username string) string {
				return `{"schemas":["` + scim.SchemaUser + `"],"userName":"` + username + `","externalId":"idm-` + username + `","active":false}`
			}},
		{name: "DELETE", method: http.MethodDelete, route: "DELETE /scim/v2/Users/{id}",
			identity: "straza.identity.deactivated", ok: http.StatusNoContent,
			body: func(string) string { return "" }},
	}
	faults := []struct {
		name   string
		arm    []string
		err    error
		unsure bool
		// landed marks a write that committed before its answer was lost.
		landed bool
	}{
		{name: "a healthy store"},
		{name: "the status write is refused", arm: []string{"users.write"}, err: pgDown},
		{name: "the attribute write and the status write are refused", arm: []string{"users.attributes", "users.write"}, err: pgDown},
		{name: "the revocation row is refused", arm: []string{"revocations"}, err: pgDown},
		{name: "the event is refused", arm: []string{"outbox:straza.revocation.user"}, err: pgDown},
		{name: "a commit whose connection failed before its answer", arm: []string{"users.write.lost"}, err: lostConn, landed: true},
		{name: "a commit whose connection pgx closed before its answer", arm: []string{"users.write.lost"}, err: connClosed, landed: true},
		{name: "a write that ends without an answer and did not commit", arm: []string{"users.write"}, err: lostConn},
		{name: "a write that ends without an answer the store cannot settle", arm: []string{"users.write", "users.committed"}, err: lostConn, unsure: true},
	}
	// holds checks what the store and this server hold for the user id
	// after n deactivations landed, 0 or 1.
	holds := func(t *testing.T, identity, id, session string, n int) {
		t.Helper()
		row, err := app.store.Users().GetByID(ctx, id)
		want := store.UserActive
		if n == 1 {
			want = store.UserDisabled
		}
		if err != nil || row.Status != want {
			t.Errorf("the user reads %q (%v), want %s", row.Status, err, want)
		}
		rows, err := app.store.Revocations().ListByTarget(ctx, store.RevokeUser, id)
		if err != nil || len(rows) != n {
			t.Errorf("revocation rows = %d (%v), want %d", len(rows), err, n)
		}
		for _, rv := range rows {
			if rv.Reason != reason || rv.Origin != store.RevocationOriginSCIM {
				t.Errorf("revocation row = %+v, want reason %q and origin scim", rv, reason)
			}
		}
		if got := eventsNaming(t, app, "straza.revocation.user", "user", id); len(got) != n {
			t.Errorf("straza.revocation.user events = %v, want %d", got, n)
		}
		var killed []map[string]any
		for _, rec := range eventsNaming(t, app, "straza.audit.identity", "user", id) {
			if rec["action"] == "user.killed" {
				killed = append(killed, rec)
			}
		}
		if len(killed) != n {
			t.Errorf("user.killed records = %v, want %d", killed, n)
		}
		for _, rec := range killed {
			if rec["origin"] != "scim" || rec["sessionsRevoked"] != float64(1) {
				t.Errorf("user.killed record = %v, want origin scim and one session", rec)
			}
		}
		updates := 0
		for _, rec := range eventsNaming(t, app, "straza.audit.admin", "user", id) {
			changed, _ := rec["changed"].([]any)
			if rec["action"] == actionUserUpdate && slices.Contains(changed, any("status")) {
				updates++
			}
		}
		if updates != n {
			t.Errorf("user.update records that name the status = %d, want %d", updates, n)
		}
		if got := eventsNaming(t, app, identity, "id", id); len(got) != n {
			t.Errorf("%s events = %v, want %d", identity, got, n)
		}
		if got := grantRemoveEvents(t, app, id); len(got) != n {
			t.Errorf("apps.grant.remove records = %v, want %d", got, n)
		}
		if got := userGrants(t, app, id); len(got) != 1-n {
			t.Errorf("grant rows = %d, want %d", len(got), 1-n)
		}
		wantSession := store.SessionActive
		if n == 1 {
			wantSession = store.SessionRevoked
		}
		if ses, err := app.store.Sessions().GetByID(ctx, session); err != nil || ses.Status != wantSession {
			t.Errorf("the user's session is %q (%v), want %s", ses.Status, err, wantSession)
		}
		if !app.denylist.userBlocked(id) {
			t.Error("this server's denylist admits the user")
		}
	}
	for i, w := range writes {
		for j, fault := range faults {
			t.Run(w.name+" with "+fault.name, func(t *testing.T) {
				username := fmt.Sprintf("leaver%d%d", i, j)
				id := scimCreateUser(t, base, token, `{"schemas":["`+scim.SchemaUser+`"],"userName":"`+username+`","externalId":"idm-`+username+`","active":true}`)
				session, _ := storedSession(t, app, id, "", "console")
				grantUserApp(t, app, "gh-"+username, id)
				counted := func() float64 {
					n, _, _ := metricSample(t, app, "straza_http_errors_total", map[string]string{"route": w.route, "status": "500"})
					return n
				}
				before := counted()
				send := func() (int, string, map[string]any) {
					return scimSend(t, w.method, base+"/scim/v2/Users/"+id, token, w.body(username))
				}
				for _, key := range fault.arm {
					fs.arm(key, fault.err)
				}
				code, reqID, out := send()
				fs.disarm()
				var tagged []string
				for _, rec := range errorRecords(buf) {
					if strings.Contains(rec, "correlation_id="+reqID) {
						tagged = append(tagged, rec)
					}
				}
				if fault.arm == nil || fault.landed {
					if code != w.ok {
						t.Fatalf("%s = %d %v, want %d", w.name, code, out, w.ok)
					}
					if w.ok == http.StatusOK && (out["id"] != id || out["active"] != false) {
						t.Errorf("%s answered %v, want the user resource with active false", w.name, out)
					}
					if len(tagged) != 0 || counted() != before {
						t.Errorf("Error records %q and %v error counts, want none", tagged, counted()-before)
					}
					holds(t, w.identity, id, session, 1)
					return
				}
				want := fmt.Sprintf(scimDeactivationNotSavedMsg, reqID)
				if fault.unsure {
					want = fmt.Sprintf(scimDeactivationUnsureMsg, reqID)
				}
				schemas, _ := out["schemas"].([]any)
				if code != http.StatusInternalServerError || out["status"] != "500" || out["detail"] != want ||
					len(schemas) != 1 || schemas[0] != scim.SchemaError {
					t.Errorf("%s = %d %v, want a SCIM 500 with the detail %q", w.name, code, out, want)
				}
				if len(tagged) != 1 || !strings.Contains(tagged[0], fault.err.Error()) || !strings.Contains(tagged[0], "status=500") {
					t.Errorf("Error records under %s = %q, want one with status 500 that names the cause", reqID, tagged)
				}
				if got := counted() - before; got != 1 {
					t.Errorf("error counts of %s = %v, want 1", w.route, got)
				}
				holds(t, w.identity, id, session, 0)
				// The detail says strazactl users unlock lifts this server's
				// refusal, which no revocation row backs.
				if code, _, out := callJSON(t, http.MethodPost, base+"/v1/admin/users/"+id+"/unlock", bearer, nil); code != http.StatusOK {
					t.Fatalf("unlock = %d %v, want 200", code, out)
				}
				if app.denylist.userBlocked(id) {
					t.Error("this server's denylist still refuses the user after the unlock")
				}
				// The identity manager's next reconciliation sees an active
				// user and sends the deactivation again.
				if code, _, out := send(); code != w.ok {
					t.Fatalf("the resend = %d %v, want %d", code, out, w.ok)
				}
				holds(t, w.identity, id, session, 1)
			})
		}
	}
}

// TestSCIMDeactivationOutlivesTheAttributeWrite pins a SCIM PUT and PATCH
// whose attribute write, which stands before the status write, fails. A
// request that asks for active false still deactivates: the user is refused
// and reads disabled, its session is revoked, and exactly one user.killed
// record of origin scim says so. A request that does not ask for it changes
// nothing. Either way the answer is a 500 that says what may not be stored
// and to send the request again, one Error record names the user and the
// cause, and the resend lands without a second user.killed record. A write
// that was stored and lost its answer is a 200 with no Error record and one
// user.update record that names every field, which the resend does not
// repeat.
func TestSCIMDeactivationOutlivesTheAttributeWrite(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, base, fs := testAppFaultLog(t, log)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	token := mintProvisioningToken(t, base, loginDeviceFlow(t, base, "kim", "hunter2!"))
	ctx := context.Background()
	lostConn := &pgconn.PgError{Severity: "FATAL", Code: "08006", Message: "connection failure during the commit"}
	patch := func(ops string) string {
		return `{"schemas":["` + scim.SchemaPatch + `"],"Operations":[` + ops + `]}`
	}
	const (
		off   = `{"op":"replace","path":"active","value":false}`
		on    = `{"op":"replace","path":"active","value":true}`
		title = `{"op":"replace","path":"title","value":"Engineer"}`
	)
	put := func(username, active string) string {
		return `{"schemas":["` + scim.SchemaUser + `"],"userName":"` + username + `","externalId":"idm-` + username + `","title":"Engineer"` + active + `}`
	}
	notStored := func(id string) string {
		return "The write to Straza's database failed, so the changes to this user may not be stored. " +
			"Send the request again. If it fails again, the strazad log names the cause under user id " + id + "."
	}
	deactivatedOnly := func(id string) string {
		return "The user is deactivated, but the write of the other changes in this request to Straza's database failed, so they may not be stored. " +
			"Send the request again. If it fails again, the strazad log names the cause under user id " + id + "."
	}
	for i, tc := range []struct {
		name, method, body string // body "" is put with active
		active             string
		arm                string
		err                error
		ends               bool // the request deactivates the user
		title              string
		stored             bool // the failed attribute write was stored
	}{
		{name: "PATCH active false", method: http.MethodPatch, body: patch(off), arm: "users.attributes", err: pgDown, ends: true},
		{name: "PATCH active false and a title", method: http.MethodPatch, body: patch(title + "," + off), arm: "users.attributes", err: pgDown, ends: true, title: "Engineer"},
		{name: "PATCH active false whose attribute commit lost its answer", method: http.MethodPatch, body: patch(title + "," + off), arm: "users.attributes.lost", err: lostConn, ends: true, title: "Engineer", stored: true},
		{name: "PATCH of a title whose commit lost its answer", method: http.MethodPatch, body: patch(title), arm: "users.attributes.lost", err: lostConn, title: "Engineer", stored: true},
		{name: "PUT with active false whose attribute commit lost its answer", method: http.MethodPut, active: `,"active":false`, arm: "users.attributes.lost", err: lostConn, ends: true, title: "Engineer", stored: true},
		{name: "PUT with active false", method: http.MethodPut, active: `,"active":false`, arm: "users.attributes", err: pgDown, ends: true, title: "Engineer"},
		{name: "PUT with active false and data the store refuses", method: http.MethodPut, active: `,"active":"False"`, arm: "users.attributes", err: store.ErrInvalidData, ends: true, title: "Engineer"},
		{name: "PATCH of a title", method: http.MethodPatch, body: patch(title), arm: "users.attributes", err: pgDown, title: "Engineer"},
		{name: "PATCH active true", method: http.MethodPatch, body: patch(on), arm: "users.attributes", err: pgDown},
		{name: "PATCH active false that a later operation takes back", method: http.MethodPatch, body: patch(off + "," + on), arm: "users.attributes", err: pgDown},
		{name: "PUT with active true", method: http.MethodPut, active: `,"active":true`, arm: "users.attributes", err: pgDown, title: "Engineer"},
		{name: "PUT without active", method: http.MethodPut, arm: "users.attributes", err: pgDown, title: "Engineer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			username := fmt.Sprintf("half%d", i)
			body := tc.body
			if body == "" {
				body = put(username, tc.active)
			}
			id := scimCreateUser(t, base, token, `{"schemas":["`+scim.SchemaUser+`"],"userName":"`+username+`","externalId":"idm-`+username+`","active":true}`)
			session, _ := storedSession(t, app, id, "", "console")
			// holds checks who the user is after the request and what was
			// recorded about it.
			holds := func(when string) {
				t.Helper()
				status, sessionStatus, records := store.UserActive, store.SessionActive, 0
				if tc.ends {
					status, sessionStatus, records = store.UserDisabled, store.SessionRevoked, 1
				}
				if row, err := app.store.Users().GetByID(ctx, id); err != nil || row.Status != status {
					t.Errorf("%s: the user reads %q (%v), want %s", when, row.Status, err, status)
				}
				if ses, err := app.store.Sessions().GetByID(ctx, session); err != nil || ses.Status != sessionStatus {
					t.Errorf("%s: the user's session is %q (%v), want %s", when, ses.Status, err, sessionStatus)
				}
				if app.denylist.userBlocked(id) != tc.ends {
					t.Errorf("%s: this server refuses the user = %v, want %v", when, !tc.ends, tc.ends)
				}
				killed := eventsNaming(t, app, "straza.audit.identity", "user", id)
				if len(killed) != records {
					t.Errorf("%s: straza.audit.identity records = %v, want %d", when, killed, records)
				}
				for _, rec := range killed {
					if rec["action"] != "user.killed" || rec["origin"] != "scim" || rec["reason"] != "deactivated via SCIM" {
						t.Errorf("%s: record = %v, want user.killed of origin scim", when, rec)
					}
				}
				updates := 0
				for _, rec := range eventsNaming(t, app, "straza.audit.admin", "user", id) {
					if changed, _ := rec["changed"].([]any); rec["action"] == actionUserUpdate && slices.Contains(changed, any("status")) {
						updates++
					}
				}
				if updates != records {
					t.Errorf("%s: user.update records that name the status = %d, want %d", when, updates, records)
				}
				titled := 0
				for _, rec := range eventsNaming(t, app, "straza.audit.admin", "user", id) {
					if changed, _ := rec["changed"].([]any); rec["action"] == actionUserUpdate && slices.Contains(changed, any("title")) {
						titled++
					}
				}
				if tc.stored && titled != 1 {
					t.Errorf("%s: user.update records that name the title = %d, want 1", when, titled)
				}
			}
			buf.Reset()
			fs.arm(tc.arm, tc.err)
			code, _, out := scimSend(t, tc.method, base+"/scim/v2/Users/"+id, token, body)
			fs.disarm()
			want := notStored(id)
			if tc.ends {
				want = deactivatedOnly(id)
			}
			if tc.stored {
				if recs := errorRecords(buf); code != http.StatusOK || out["title"] != tc.title || len(recs) != 0 {
					t.Errorf("%s = %d %v with the Error records %q, want 200 with the title and none", tc.name, code, out, recs)
				}
			} else if code != http.StatusInternalServerError || out["detail"] != want {
				t.Errorf("%s = %d %v, want 500 with the detail %q", tc.name, code, out, want)
			}
			if recs := errorRecords(buf); !tc.stored && (len(recs) != 1 || !strings.Contains(recs[0], "user="+id) || !strings.Contains(recs[0], tc.err.Error())) {
				t.Errorf("Error records = %q, want one that names the user and %q", recs, tc.err)
			}
			holds("after the failure")
			if code, _, out := scimSend(t, tc.method, base+"/scim/v2/Users/"+id, token, body); code != http.StatusOK {
				t.Fatalf("the resend = %d %v, want 200", code, out)
			}
			holds("after the resend")
			if row, err := app.store.Users().GetByID(ctx, id); err != nil || row.Title != tc.title {
				t.Errorf("the title reads %q (%v) after the resend, want %q", row.Title, err, tc.title)
			}
		})
	}
}

// TestSCIMDeactivationPastTheBound pins the one record of a SCIM
// deactivation whose write answers only after adminWriteBound: the answer
// is the bound's SCIM 503, and the request leaves exactly one Error record
// and one error count, those of the 503. The write committed before its
// answer was lost, so the store shows that it committed and the handler
// finishes as after a clean commit: its held-back answer is a 200, the user
// reads disabled, its session is revoked with one user.killed record, its
// grant is removed with one apps.grant.remove record, and this server's
// denylist refuses it. It shrinks the bound, so it does not run in parallel.
func TestSCIMDeactivationPastTheBound(t *testing.T) {
	old := adminWriteBound
	adminWriteBound = 300 * time.Millisecond
	t.Cleanup(func() { adminWriteBound = old })
	logger, logs := captureLogger()
	app, base, ls := testAppLeaving(t, logger)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	token := mintProvisioningToken(t, base, loginDeviceFlow(t, base, "kim", "hunter2!"))
	id := scimCreateUser(t, base, token, `{"schemas":["`+scim.SchemaUser+`"],"userName":"late","externalId":"idm-late","active":true}`)
	session, _ := storedSession(t, app, id, "", "console")
	grantUserApp(t, app, "gh-late", id)
	const route = "PATCH /scim/v2/Users/{id}"
	ls.arm(afterUpdate, untilBound)
	logs.Reset()
	code, reqID, out := scimSend(t, http.MethodPatch, base+"/scim/v2/Users/"+id, token,
		`{"schemas":["`+scim.SchemaPatch+`"],"Operations":[{"op":"replace","path":"active","value":false}]}`)
	if detail, _ := out["detail"].(string); code != http.StatusServiceUnavailable || !strings.Contains(detail, "did not finish within") {
		t.Fatalf("PATCH past the bound = %d %v, want the bound's 503", code, out)
	}
	var records []string
	for _, rec := range errorRecords(logs) {
		if strings.Contains(rec, "correlation_id="+reqID) {
			records = append(records, rec)
		}
	}
	if len(records) != 1 || !strings.Contains(records[0], "status=503") || !strings.Contains(records[0], "answered 200") {
		t.Errorf("Error records under %s = %q, want the one record of the 503 that names the held-back 200", reqID, records)
	}
	for status, want := range map[string]float64{"503": 1, "500": 0} {
		if n, _, _ := metricSample(t, app, "straza_http_errors_total", map[string]string{"route": route, "status": status}); n != want {
			t.Errorf("straza_http_errors_total %s %s = %v, want %v", route, status, n, want)
		}
	}
	if row, err := app.store.Users().GetByID(context.Background(), id); err != nil || row.Status != store.UserDisabled {
		t.Errorf("the user reads %q (%v), want disabled, because the write committed", row.Status, err)
	}
	if ses, err := app.store.Sessions().GetByID(context.Background(), session); err != nil || ses.Status != store.SessionRevoked {
		t.Errorf("the user's session is %q (%v), want revoked", ses.Status, err)
	}
	if got := eventsNaming(t, app, "straza.audit.identity", "user", id); len(got) != 1 || got[0]["action"] != "user.killed" {
		t.Errorf("straza.audit.identity records of the user = %v, want one user.killed", got)
	}
	if got := userGrants(t, app, id); len(got) != 0 {
		t.Errorf("grant rows = %d, want none, because the deactivation committed", len(got))
	}
	if got := grantRemoveEvents(t, app, id); len(got) != 1 {
		t.Errorf("apps.grant.remove records = %v, want 1", got)
	}
	if !app.denylist.userBlocked(id) {
		t.Error("this server's denylist admits the user")
	}
}

// beforeGrantRemoval is the point where a leavingStore runs an armed hook
// before the statement that removes a user's own credential rows.
const beforeGrantRemoval = "before grant removal"

func (s *leavingStore) Credentials() store.CredentialRepo {
	return leavingCredentials{s.Store.Credentials(), s}
}

type leavingCredentials struct {
	store.CredentialRepo
	s *leavingStore
}

func (c leavingCredentials) DeleteByOwner(ctx context.Context, scope, owner string) ([]store.Credential, error) {
	if err := c.s.run(ctx, beforeGrantRemoval); err != nil {
		return nil, err
	}
	return c.CredentialRepo.DeleteByOwner(ctx, scope, owner)
}

// TestSCIMDeactivationOnAHungGrantRemoval pins the bound of the grant removal
// that follows a clean SCIM deactivation. A store that stops answering the
// delete of the user's grants holds the request only until that removal's own
// bound, auditInsertTimeout, ends the delete, so the answer is the write
// bound's SCIM 503 after about adminWriteBound plus auditInsertTimeout. The
// delete sees a deadline, and the kill switch before it has run: the user
// reads disabled with one user.killed record. It shrinks the bound, so it
// does not run in parallel.
func TestSCIMDeactivationOnAHungGrantRemoval(t *testing.T) {
	old := adminWriteBound
	adminWriteBound = 300 * time.Millisecond
	t.Cleanup(func() { adminWriteBound = old })
	app, base, ls := testAppLeaving(t, slog.New(slog.DiscardHandler))
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	token := mintProvisioningToken(t, base, loginDeviceFlow(t, base, "kim", "hunter2!"))
	id := scimCreateUser(t, base, token, `{"schemas":["`+scim.SchemaUser+`"],"userName":"hang","externalId":"idm-hang","active":true}`)
	grantUserApp(t, app, "gh-hang", id)
	var bounded atomic.Bool
	ls.arm(beforeGrantRemoval, func(ctx context.Context) error {
		_, ok := ctx.Deadline()
		bounded.Store(ok)
		return untilBound(ctx)
	})
	start := time.Now()
	code, _, out := scimSend(t, http.MethodPatch, base+"/scim/v2/Users/"+id, token,
		`{"schemas":["`+scim.SchemaPatch+`"],"Operations":[{"op":"replace","path":"active","value":false}]}`)
	took := time.Since(start)
	if detail, _ := out["detail"].(string); code != http.StatusServiceUnavailable || !strings.Contains(detail, "did not finish within") {
		t.Errorf("PATCH whose grant removal hangs = %d %v, want the bound's 503", code, out)
	}
	if limit := adminWriteBound + auditInsertTimeout + 2*time.Second; took > limit {
		t.Errorf("PATCH whose grant removal hangs answered after %v, want within %v", took, limit)
	}
	if !bounded.Load() {
		t.Error("the grant removal ran on a context without a deadline")
	}
	if row, err := app.store.Users().GetByID(context.Background(), id); err != nil || row.Status != store.UserDisabled {
		t.Errorf("the user reads %q (%v), want disabled", row.Status, err)
	}
	if got := eventsNaming(t, app, "straza.audit.identity", "user", id); len(got) != 1 || got[0]["action"] != "user.killed" {
		t.Errorf("straza.audit.identity records of the user = %v, want one user.killed", got)
	}
}
