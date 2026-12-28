package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/identity"
	"github.com/strazahq/straza/internal/store"
)

// userRows reads path, a paged users list, and answers its rows by username.
func userRows(t *testing.T, path, token string) map[string]map[string]any {
	t.Helper()
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if code := adminReq(t, http.MethodGet, path, token, nil, &page); code != http.StatusOK {
		t.Fatalf("GET %s = %d", path, code)
	}
	rows := map[string]map[string]any{}
	for _, row := range page.Items {
		rows[row["username"].(string)] = row
	}
	return rows
}

// TestUsersCanStartSession pins can_start_session on the paged rows and on
// the detail read of a server with no external identity provider: true for
// an agent or a service account with a registered key or an enrolled
// machine, false for one with neither, and no field for a person. The bare
// list and the answers of a create and an update never carry it.
func TestUsersCanStartSession(t *testing.T) {
	t.Parallel()
	k := newKeyRig(t)
	ctx := context.Background()
	key := func(t *testing.T, u store.User) {
		pub, _ := newEd25519(t)
		k.mustSetKey(t, u, pub)
	}
	machine := func(d store.Device) func(*testing.T, store.User) {
		return func(t *testing.T, u store.User) {
			d.UserID, d.Name = u.ID, "laptop"
			if _, err := k.app.store.Devices().Create(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
	}
	keyed := store.Device{KeyThumbprint: "tp", ClientKind: store.DeviceClientKit}
	yes, no := any(true), any(false)
	cases := []struct {
		user store.User
		give func(*testing.T, store.User)
		want any // nil for no field
	}{
		{store.User{Username: "agent-key", UserType: store.UserTypeAgent}, key, yes},
		{store.User{Username: "agent-machine", UserType: store.UserTypeAgent}, machine(keyed), yes},
		{store.User{Username: "agent-revoked-machine", UserType: store.UserTypeAgent}, func(t *testing.T, u store.User) {
			machine(keyed)(t, u)
			devices, err := k.app.store.Devices().ListByUser(ctx, u.ID)
			if err != nil || len(devices) != 1 {
				t.Fatalf("devices = %v (err %v), want one", devices, err)
			}
			if code := adminReq(t, http.MethodDelete, k.base+"/v1/admin/users/"+u.ID+"/devices/"+devices[0].ID, k.admin, nil, nil); code != http.StatusOK {
				t.Fatalf("revoke the machine = %d", code)
			}
		}, no},
		{store.User{Username: "agent-disabled-machine", UserType: store.UserTypeAgent},
			machine(store.Device{KeyThumbprint: "tp", ClientKind: store.DeviceClientKit, Status: "disabled"}), no},
		{store.User{Username: "agent-old-machine", UserType: store.UserTypeAgent}, machine(store.Device{ClientKind: store.DeviceClientKit}), no},
		{store.User{Username: "agent-removed-key", UserType: store.UserTypeAgent}, func(t *testing.T, u store.User) {
			key(t, u)
			if code, out := k.removeKey(t, u); code != http.StatusOK {
				t.Fatalf("remove the key = %d %v", code, out)
			}
		}, no},
		{store.User{Username: "agent-neither", UserType: store.UserTypeAgent}, nil, no},
		{store.User{Username: "agent-untyped", Attrs: `{"kind":"nhi"}`}, nil, no},
		{store.User{Username: "agent-disabled", UserType: store.UserTypeAgent, Status: store.UserDisabled}, nil, no},
		{store.User{Username: "agent-from-entra", UserType: store.UserTypeAgent, Origin: store.OriginEntra, EntraAgentID: "0e0e0e0e-0000-4000-8000-000000000001"}, nil, no},
		{store.User{Username: "agent-from-scim", UserType: store.UserTypeAgent, Origin: store.OriginSCIM, ExternalID: "idm-agent-1"}, nil, no},
		{store.User{Username: "service-key", UserType: store.UserTypeService}, key, yes},
		{store.User{Username: "service-neither", UserType: store.UserTypeService}, nil, no},
		{store.User{Username: "person"}, nil, nil},
		{store.User{Username: "person-machine"}, machine(keyed), nil},
	}
	ids := map[string]string{}
	for _, tc := range cases {
		u, err := k.app.store.Users().Create(ctx, tc.user)
		if err != nil {
			t.Fatal(err)
		}
		ids[u.Username] = u.ID
		if tc.give != nil {
			tc.give(t, u)
		}
	}

	rows := userRows(t, k.base+"/v1/admin/users?limit=100", k.admin)
	for _, tc := range cases {
		name := tc.user.Username
		row, listed := rows[name]
		if !listed {
			t.Fatalf("%s is missing from the page", name)
		}
		if got := row["can_start_session"]; got != tc.want {
			t.Errorf("%s in the list: can_start_session = %v, want %v", name, got, tc.want)
		}
		var detail map[string]any
		if code := adminReq(t, http.MethodGet, k.base+"/v1/admin/users/"+ids[name], k.admin, nil, &detail); code != http.StatusOK {
			t.Fatalf("read %s = %d", name, code)
		}
		if got := detail["can_start_session"]; got != tc.want {
			t.Errorf("%s on its own: can_start_session = %v, want %v", name, got, tc.want)
		}
	}

	var bare []map[string]any
	if code := adminReq(t, http.MethodGet, k.base+"/v1/admin/users", k.admin, nil, &bare); code != http.StatusOK || len(bare) == 0 {
		t.Fatalf("bare list = %d with %d rows", code, len(bare))
	}
	var created, updated map[string]any
	if code := adminReq(t, http.MethodPost, k.base+"/v1/admin/users", k.admin, map[string]any{"username": "agent-new", "kind": "nhi"}, &created); code != http.StatusCreated {
		t.Fatalf("create = %d", code)
	}
	if code := adminReq(t, http.MethodPatch, k.base+"/v1/admin/users/"+ids["agent-neither"], k.admin, map[string]any{"display": "New"}, &updated); code != http.StatusOK {
		t.Fatalf("update = %d", code)
	}
	for _, row := range append(bare, created, updated) {
		if v, sent := row["can_start_session"]; sent {
			t.Errorf("%v carries can_start_session %v outside the paged list and the detail", row["username"], v)
		}
	}
}

// TestUsersCanStartSessionProvider pins the third way in, an ID token of the
// external identity provider: an agent linked to an account there starts a
// session with no key and no machine, so it reads true, and one that is not
// linked reads false.
func TestUsersCanStartSessionProvider(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	idp := newKeyRig(t)
	bot := idp.agent(t, "linked-bot")
	pub, priv := newEd25519(t)
	idp.mustSetKey(t, bot, pub)

	app, base := testApp(t, func(cfg *config.Config) {
		cfg.OIDC.Issuer = idp.base
		cfg.OIDC.ClientID = "straza"
	})
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	admin, _ := checkinToken(t, app, base)
	for _, u := range []store.User{
		{Username: "linked-bot", UserType: store.UserTypeAgent, Origin: store.OriginSCIM, ExternalID: bot.ID},
		{Username: "entra-bot", UserType: store.UserTypeAgent, Origin: store.OriginEntra, EntraAgentID: "0e0e0e0e-0000-4000-8000-000000000002"},
		{Username: "linked-person", Origin: store.OriginSCIM, ExternalID: "person-1"},
	} {
		if _, err := app.store.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	rows := userRows(t, base+"/v1/admin/users?limit=100", admin)
	for name, want := range map[string]any{"linked-bot": true, "entra-bot": false, "linked-person": nil} {
		if got := rows[name]["can_start_session"]; got != want {
			t.Errorf("%s: can_start_session = %v, want %v", name, got, want)
		}
	}
	// The linked agent holds nothing here and starts a session all the same.
	if code, out := postJSON(t, base+"/v1/checkin", nhiCheckinBody(idp.grant(t, bot, priv))); code != http.StatusOK || out["user"] != "linked-bot" {
		t.Errorf("check-in of the linked agent = %d %v, want 200 as linked-bot", code, out)
	}
}

// startersDown is a store whose SessionStarters fails.
type startersDown struct{ store.Store }

type startersDownUsers struct{ store.UserRepo }

func (s startersDown) Users() store.UserRepo { return startersDownUsers{s.Store.Users()} }

func (startersDownUsers) SessionStarters(context.Context, []string, string) (map[string]bool, error) {
	return nil, errors.New("the database is away")
}

// TestUsersCanStartSessionReadFails pins a failed read: the list answers 500,
// as for its other reads, and the detail leaves the field out, so neither
// says that an agent cannot start a session when nobody looked.
func TestUsersCanStartSessionReadFails(t *testing.T) {
	t.Parallel()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.store = startersDown{a.store} }})
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	admin, _ := checkinToken(t, app, base)
	bot, err := app.store.Users().Create(context.Background(), store.User{Username: "bot", UserType: store.UserTypeAgent})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/users?limit=10", admin, nil, &out); code != http.StatusInternalServerError || out["error"] != "key and machine lookup failed" {
		t.Errorf("list = %d %v, want 500 with the lookup named", code, out["error"])
	}
	var detail map[string]any
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/users/"+bot.ID, admin, nil, &detail); code != http.StatusOK {
		t.Fatalf("detail = %d", code)
	}
	if v, sent := detail["can_start_session"]; sent {
		t.Errorf("detail says can_start_session %v after a failed read, want no field", v)
	}
}

// TestUsersPageReadCount pins what a page of the users list costs beside its
// roles, whose resolver keeps its answers: four reads of the users, one each
// of the sessions and the locks, and no more for 50 agents than for one.
func TestUsersPageReadCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	app, _ := testApp(t)
	for i := range 50 {
		if _, err := app.store.Users().Create(ctx, store.User{Username: fmt.Sprintf("bot-%02d", i), UserType: store.UserTypeAgent}); err != nil {
			t.Fatal(err)
		}
	}
	for _, rows := range []int{1, 50} {
		// A server of its own that is never started, so nothing else reads.
		cs := &countingStore{inner: app.store}
		a := &App{store: cs, resolver: identity.NewResolver(cs), log: slog.New(slog.DiscardHandler)}
		rec := httptest.NewRecorder()
		a.handleUsersList(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/admin/users?q=bot-&limit=%d", rows), nil))
		if n := strings.Count(rec.Body.String(), `"can_start_session":false`); rec.Code != http.StatusOK || n != rows {
			t.Fatalf("a page of %d = %d with %d marked rows", rows, rec.Code, n)
		}
		for repo, n := range cs.snapshot() {
			want := map[string]int64{"users": 4, "sessions": 1, "revocations": 1}[repo]
			if repo != "roles" && n != want {
				t.Errorf("a page of %d agents asked for the %s repo %d times, want %d", rows, repo, n, want)
			}
		}
	}
}
