package scim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// userWrite is one call a test captured from Deps.UserWritten.
type userWrite struct {
	action  string
	id      string
	changed []string
}

// userWrittenServer builds a Server over st whose UserWritten captures
// every call, and answers its mux and the captured calls.
func userWrittenServer(t *testing.T, st store.Store) (*http.ServeMux, *[]userWrite) {
	t.Helper()
	var writes []userWrite
	s := New(Deps{
		Store:           st,
		Authenticate:    func(r *http.Request, _ string) (context.Context, int, string) { return r.Context(), 0, "" },
		Deactivate:      deactivateIn(st),
		Reactivate:      func(context.Context, string) {},
		Deprovision:     deprovisionNothing,
		IdentityChanged: func(context.Context, string, string) {},
		UserWritten: func(_ context.Context, action string, u store.User, changed []string) {
			writes = append(writes, userWrite{action, u.ID, changed})
		},
		DeactivationFailed: func(*http.Request, error) (int, string) {
			return http.StatusInternalServerError, "the deactivation was not saved"
		},
	})
	mux := http.NewServeMux()
	s.Routes(mux)
	return mux, &writes
}

// deactivateIn answers a Deps.Deactivate that writes the disabled status
// through st's Update, where the server's hook writes it with the user's
// revocation in one transaction.
func deactivateIn(st store.Store) func(context.Context, string, string) (store.User, error) {
	return func(ctx context.Context, id, _ string) (store.User, error) {
		u, err := st.Users().GetByID(ctx, id)
		if err != nil {
			return store.User{}, err
		}
		u.Status = store.UserDisabled
		return st.Users().Update(ctx, u)
	}
}

// deprovisionNothing is a Deps.Deprovision for a user that holds no key
// and no device, so a revive goes on.
func deprovisionNothing(_ context.Context, u store.User, _ string) (store.User, error) { return u, nil }

// seedSCIMUser stores a SCIM-born user with every writable field set.
func seedSCIMUser(t *testing.T, st store.Store, username string) store.User {
	t.Helper()
	u, err := st.Users().Create(context.Background(), store.User{
		Username: username, ExternalID: "idm-" + username, Email: username + "@x.io",
		Display: "Ada", Title: "Engineer", Status: store.UserActive, Origin: store.OriginSCIM,
		UserType: store.UserTypeHuman, AgencyMode: store.AgencyInteractive, Sponsor: "kim", SwarmID: "s-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// TestUserPatchReportsChangedFieldNames pins the changed list a SCIM PATCH
// reports: one admin API field name per field whose stored value changed,
// in one fixed order, and no report for a PATCH that changes nothing.
func TestUserPatchReportsChangedFieldNames(t *testing.T) {
	st := newPlanesTestStore(t)
	mux, writes := userWrittenServer(t, st)
	for _, tc := range []struct {
		name string
		ops  string
		want []string
	}{
		{"nothing", `{"op":"replace","path":"title","value":"Engineer"}`, nil},
		{"username", `{"op":"replace","path":"userName","value":"renamed"}`, []string{"username"}},
		{"external_id", `{"op":"replace","path":"externalId","value":"idm-2"}`, []string{"external_id"}},
		{"email", `{"op":"replace","path":"emails","value":[{"value":"new@x.io","primary":true}]}`, []string{"email"}},
		{"display", `{"op":"replace","path":"displayName","value":"Ada L"}`, []string{"display"}},
		{"title", `{"op":"remove","path":"title"}`, []string{"title"}},
		{"status", `{"op":"replace","path":"active","value":false}`, []string{"status"}},
		{"user_type", `{"op":"replace","path":"userType","value":"agent"}`, []string{"user_type"}},
		{"agency_mode", `{"op":"replace","path":"agencyMode","value":"autonomous"}`, []string{"agency_mode"}},
		{"sponsor", `{"op":"replace","path":"sponsor","value":"lin"}`, []string{"sponsor"}},
		{"swarm_id", `{"op":"remove","path":"swarmId"}`, []string{"swarm_id"}},
		{"ephemeral", `{"op":"replace","path":"ephemeral","value":true}`, []string{"ephemeral"}},
		{"several in the fixed order",
			`{"op":"replace","path":"sponsor","value":""},{"op":"replace","path":"active","value":false},{"op":"replace","path":"userName","value":"renamed-too"}`,
			[]string{"username", "status", "sponsor"}},
	} {
		u := seedSCIMUser(t, st, "u-"+tc.name)
		*writes = nil
		rec := scimReq(t, mux, http.MethodPatch, "/scim/v2/Users/"+u.ID,
			`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[`+tc.ops+`]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: PATCH = %d %s", tc.name, rec.Code, rec.Body)
		}
		if tc.want == nil {
			if len(*writes) != 0 {
				t.Errorf("%s: reported %v, want nothing", tc.name, *writes)
			}
			continue
		}
		if len(*writes) != 1 || (*writes)[0].action != UserUpdated || (*writes)[0].id != u.ID || !slices.Equal((*writes)[0].changed, tc.want) {
			t.Errorf("%s: reported %v, want one %s of %s with changed %v", tc.name, *writes, UserUpdated, u.ID, tc.want)
		}
	}
}

// statusFailStore fails every user Update that writes the disabled
// status, so a write's field write lands and its status write does not.
type statusFailStore struct{ store.Store }

func (s statusFailStore) Users() store.UserRepo { return statusFailUsers{s.Store.Users()} }

type statusFailUsers struct{ store.UserRepo }

func (u statusFailUsers) Update(ctx context.Context, row store.User) (store.User, error) {
	if row.Status == store.UserDisabled {
		return store.User{}, errors.New("the store refused the status write")
	}
	return u.UserRepo.Update(ctx, row)
}

// sponsorRaceStore lands another writer's sponsor change between each user
// write and its read-back, so the row read back differs from the row the
// handler wrote.
type sponsorRaceStore struct{ store.Store }

func (s sponsorRaceStore) Users() store.UserRepo { return sponsorRaceUsers{s.Store.Users()} }

type sponsorRaceUsers struct{ store.UserRepo }

func (u sponsorRaceUsers) Update(ctx context.Context, row store.User) (store.User, error) {
	if _, err := u.UserRepo.Update(ctx, row); err != nil {
		return store.User{}, err
	}
	row.Sponsor = "another-writer"
	return u.UserRepo.Update(ctx, row)
}

func (u sponsorRaceUsers) UpdateRenaming(ctx context.Context, row store.User) (store.User, []string, error) {
	if _, _, err := u.UserRepo.UpdateRenaming(ctx, row); err != nil {
		return store.User{}, nil, err
	}
	row.Sponsor = "another-writer"
	return u.UserRepo.UpdateRenaming(ctx, row)
}

// titleWrites are a PATCH and a PUT that change only the title of a user
// seedSCIMUser stored, with active set to the given value.
func titleWrites(active string) []struct {
	method string
	body   func(u store.User) string
} {
	return []struct {
		method string
		body   func(u store.User) string
	}{
		{http.MethodPatch, func(store.User) string {
			return `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` +
				`{"op":"replace","path":"title","value":"Staff engineer"},{"op":"replace","path":"active","value":` + active + `}]}`
		}},
		{http.MethodPut, func(u store.User) string {
			return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"` + u.Username +
				`","externalId":"` + u.ExternalID + `","displayName":"` + u.Display + `","title":"Staff engineer",` +
				`"emails":[{"value":"` + u.Email + `","primary":true}],"active":` + active + `}`
		}},
	}
}

// TestUserWriteReportsStoredFieldsWhenStatusWriteFails pins that a PATCH or
// a PUT whose field write lands and whose status write fails answers 500
// and still reports the fields it stored, and not the status it did not.
func TestUserWriteReportsStoredFieldsWhenStatusWriteFails(t *testing.T) {
	st := newPlanesTestStore(t)
	mux, writes := userWrittenServer(t, statusFailStore{st})
	for _, w := range titleWrites("false") {
		u := seedSCIMUser(t, st, "fail-"+strings.ToLower(w.method))
		*writes = nil
		rec := scimReq(t, mux, w.method, "/scim/v2/Users/"+u.ID, w.body(u))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s = %d %s, want 500", w.method, rec.Code, rec.Body)
		}
		stored, err := st.Users().GetByID(context.Background(), u.ID)
		if err != nil || stored.Title != "Staff engineer" || stored.Status != store.UserActive {
			t.Fatalf("%s: stored row = %+v err %v, want the new title and still active", w.method, stored, err)
		}
		if len(*writes) != 1 || (*writes)[0].action != UserUpdated || (*writes)[0].id != u.ID || !slices.Equal((*writes)[0].changed, []string{"title"}) {
			t.Errorf("%s: reported %v, want one %s of %s with changed [title]", w.method, *writes, UserUpdated, u.ID)
		}
	}
}

// TestUserWriteReportsTheWrittenRowNotTheReadBack pins that a PATCH or a
// PUT reports the fields of the row it wrote against the row it read: a
// sponsor another writer changed between the write and its read-back is
// not this write's change, so it never enters the report.
func TestUserWriteReportsTheWrittenRowNotTheReadBack(t *testing.T) {
	st := newPlanesTestStore(t)
	mux, writes := userWrittenServer(t, sponsorRaceStore{st})
	for _, w := range titleWrites("true") {
		u := seedSCIMUser(t, st, "race-"+strings.ToLower(w.method))
		*writes = nil
		rec := scimReq(t, mux, w.method, "/scim/v2/Users/"+u.ID, w.body(u))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s, want 200", w.method, rec.Code, rec.Body)
		}
		if stored, err := st.Users().GetByID(context.Background(), u.ID); err != nil || stored.Sponsor != "another-writer" {
			t.Fatalf("%s: stored sponsor = %q err %v, want the other writer's value, or the test proves nothing", w.method, stored.Sponsor, err)
		}
		if len(*writes) != 1 || (*writes)[0].action != UserUpdated || (*writes)[0].id != u.ID || !slices.Equal((*writes)[0].changed, []string{"title"}) {
			t.Errorf("%s: reported %v, want one %s of %s with changed [title] and never the other writer's sponsor", w.method, *writes, UserUpdated, u.ID)
		}
	}
}

// TestDeprovisionOfAnInactiveUser pins which SCIM writes ask for the removal
// of what an already inactive user still holds: each write that asks for a
// deactivation, once and with the reason, and answers the row that removal
// answered, also when something is left. A write that says nothing about active, one that enables the
// user, and a deactivation of an active user do not ask for it.
func TestDeprovisionOfAnInactiveUser(t *testing.T) {
	const patch = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[%s]}`
	off := fmt.Sprintf(patch, `{"op":"replace","path":"active","value":false}`)
	for _, tc := range []struct {
		name, method, body string
		active             bool // the user is active before the write
		asked              bool
		status             string // afterwards
	}{
		{"PATCH active false", http.MethodPatch, off, false, true, store.UserDisabled},
		{"PATCH active False with no path", http.MethodPatch, fmt.Sprintf(patch, `{"op":"replace","value":{"active":"False"}}`), false, true, store.UserDisabled},
		{"PATCH active false and a title", http.MethodPatch, fmt.Sprintf(patch, `{"op":"replace","path":"title","value":"Lead"},{"op":"replace","path":"active","value":false}`), false, true, store.UserDisabled},
		{"PATCH active true and then false", http.MethodPatch, fmt.Sprintf(patch, `{"op":"replace","path":"active","value":true},{"op":"replace","path":"active","value":false}`), false, true, store.UserDisabled},
		{"PUT active false", http.MethodPut, `{"userName":"USERNAME","active":false}`, false, true, store.UserDisabled},
		{"DELETE", http.MethodDelete, "", false, true, store.UserDisabled},
		{"PATCH of a title", http.MethodPatch, fmt.Sprintf(patch, `{"op":"replace","path":"title","value":"Lead"}`), false, false, store.UserDisabled},
		{"PATCH active true", http.MethodPatch, fmt.Sprintf(patch, `{"op":"replace","path":"active","value":true}`), false, false, store.UserActive},
		{"PUT with no active", http.MethodPut, `{"userName":"USERNAME"}`, false, false, store.UserActive},
		{"PATCH active false of an active user", http.MethodPatch, off, true, false, store.UserDisabled},
		{"PATCH of a title of an active user", http.MethodPatch, fmt.Sprintf(patch, `{"op":"replace","path":"title","value":"Lead"}`), true, false, store.UserActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newPlanesTestStore(t)
			var asked []string
			s := New(Deps{
				Store:        st,
				Authenticate: func(r *http.Request, _ string) (context.Context, int, string) { return r.Context(), 0, "" },
				Deactivate:   deactivateIn(st),
				Deprovision: func(_ context.Context, u store.User, reason string) (store.User, error) {
					asked = append(asked, u.ID+" "+reason)
					u.Display = "as stored"
					return u, errors.New("a device is left")
				},
				Reactivate:      func(context.Context, string) {},
				IdentityChanged: func(context.Context, string, string) {},
			})
			mux := http.NewServeMux()
			s.Routes(mux)
			u := seedSCIMUser(t, st, "leaver")
			if !tc.active {
				if _, err := deactivateIn(st)(context.Background(), u.ID, ""); err != nil {
					t.Fatal(err)
				}
			}
			rec := scimReq(t, mux, tc.method, "/scim/v2/Users/"+u.ID, strings.ReplaceAll(tc.body, "USERNAME", u.Username))
			if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
				t.Fatalf("%s = %d %s", tc.method, rec.Code, rec.Body)
			}
			var want []string
			if tc.asked {
				want = []string{u.ID + " deactivated via SCIM"}
			}
			if !slices.Equal(asked, want) {
				t.Errorf("the removal was asked for %v, want %v", asked, want)
			}
			if tc.asked && tc.method != http.MethodDelete && !strings.Contains(rec.Body.String(), "as stored") {
				t.Errorf("the answer %s does not carry the row the removal answered", rec.Body)
			}
			if after, err := st.Users().GetByID(context.Background(), u.ID); err != nil || after.Status != tc.status {
				t.Errorf("the user reads %q, %v; want %s", after.Status, err, tc.status)
			}
		})
	}
}
