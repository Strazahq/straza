package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// TestSCIMUserNameInAnotherCase pins that userName is one name in any upper
// and lower case, as RFC 7643 says of it: a filter finds the user, a create
// or a rename onto it is a 409, a returner's create revives the row with its
// spelling, and an agent's manager is found.
func TestSCIMUserNameInAnotherCase(t *testing.T) {
	t.Parallel()
	app, base, token := scimTestSetup(t)
	ctx := context.Background()
	ada := scimCreateUser(t, base, token, `{"userName":"ada@x.io","active":true}`)
	ben := scimCreateUser(t, base, token, `{"userName":"ben@x.io","active":true}`)
	// A pair that an older strazad stored.
	var ids []string
	for _, name := range []string{"Kim@x.io", "KIM@x.io"} {
		u, err := app.store.Users().Create(ctx, store.User{Username: "old-" + name + strings.Repeat("x", len(ids)), Origin: store.OriginSCIM})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, u.ID)
		storetest.StoreUsername(t, app.cfg.SQLitePath(), u.ID, name)
	}
	names := func(t *testing.T, name string) []string {
		t.Helper()
		code, out := scimReq(t, "GET", base, token, "/scim/v2/Users?filter="+url.QueryEscape(`userName eq "`+name+`"`), "")
		if code != http.StatusOK {
			t.Fatalf("filter %s = %d %v", name, code, out)
		}
		var got []string
		rows, _ := out["Resources"].([]any)
		for _, r := range rows {
			got = append(got, r.(map[string]any)["userName"].(string))
		}
		return got
	}
	for _, tc := range []struct {
		name string
		want int
	}{{"ADA@x.io", 1}, {"ada@x.io", 1}, {"Kim@x.io", 1}, {"kim@x.io", 2}, {"eve@x.io", 0}} {
		if got := names(t, tc.name); len(got) != tc.want {
			t.Errorf("filter %s answers %v, want %d users", tc.name, got, tc.want)
		}
	}

	conflict := func(t *testing.T, method, path, body string) {
		t.Helper()
		if code, out := scimReq(t, method, base, token, path, body); code != http.StatusConflict || out["scimType"] != "uniqueness" {
			t.Errorf("%s %s %s = %d %v, want a uniqueness 409", method, path, body, code, out)
		}
	}
	conflict(t, "POST", "/scim/v2/Users", `{"userName":"Ada@X.io","active":true}`)
	conflict(t, "POST", "/scim/v2/Users", `{"userName":"kim@x.io","active":true}`)
	conflict(t, "PATCH", "/scim/v2/Users/"+ben, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"userName","value":"ADA@x.io"}]}`)
	conflict(t, "PUT", "/scim/v2/Users/"+ben, `{"userName":"ADA@x.io","active":true}`)
	if u, err := app.store.Users().GetByID(ctx, ben); err != nil || u.Username != "ben@x.io" {
		t.Errorf("ben after the refused renames = %+v, %v", u, err)
	}

	// The user's own name in another case is the same name, so nothing is
	// renamed and a policy that names ben@x.io goes on to match.
	code, out := scimReq(t, "PATCH", base, token, "/scim/v2/Users/"+ben, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"userName","value":"Ben@x.io"}]}`)
	if code != http.StatusOK || out["userName"] != "ben@x.io" {
		t.Errorf("a rename to another case = %d %v, want 200 and the stored spelling", code, out)
	}

	agent := scimCreateUser(t, base, token, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User","urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"],`+
		`"userName":"nova","userType":"agent","active":true,"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User":{"manager":{"value":"ADA@X.IO"}}}`)
	if u, err := app.store.Users().GetByID(ctx, agent); err != nil || u.Sponsor != "ada@x.io" {
		t.Errorf("the agent's sponsor = %q, %v, want ada@x.io as stored", u.Sponsor, err)
	}

	bot := scimCreateUser(t, base, token, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User","urn:straza:params:scim:schemas:extension:2.0:User"],`+
		`"userName":"orbit","userType":"agent","active":true,"urn:straza:params:scim:schemas:extension:2.0:User":{"sponsor":"Ben@X.io"}}`)
	if u, err := app.store.Users().GetByID(ctx, bot); err != nil || u.Sponsor != "ben@x.io" {
		t.Errorf("the sponsor of the second agent = %q, %v, want ben@x.io as stored", u.Sponsor, err)
	}

	if code, _ := scimReq(t, "DELETE", base, token, "/scim/v2/Users/"+ada, ""); code != http.StatusNoContent {
		t.Fatalf("DELETE = %d", code)
	}
	code, out = scimReq(t, "POST", base, token, "/scim/v2/Users", `{"userName":"ADA@x.io","active":true}`)
	if code != http.StatusCreated || out["id"] != ada || out["userName"] != "ada@x.io" {
		t.Errorf("a returner in another case = %d %v, want 201, the id %s and the stored spelling", code, out, ada)
	}
}

// TestAdminCreateInAnotherCase pins that the admin API creates no second
// user whose name differs from another one only in case.
func TestAdminCreateInAnotherCase(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	grantAdmin(t, app, seedIdentity(t, app).ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	for name, want := range map[string]int{"KIM": http.StatusConflict, "kim": http.StatusConflict, "lee": http.StatusCreated} {
		if code := adminReq(t, "POST", base+"/v1/admin/users", bearer, map[string]string{"username": name}, nil); code != want {
			t.Errorf("create %s = %d, want %d", name, code, want)
		}
	}
}

// TestPasswordSignInInAnotherCase pins that a person signs in with a password
// under the username in any upper and lower case.
func TestPasswordSignInInAnotherCase(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	grantAdmin(t, app, seedIdentity(t, app).ID)
	if bearer := loginDeviceFlow(t, base, "KIM", "hunter2!"); bearer == "" {
		t.Error("no token for KIM, want a sign-in as kim")
	}
}

// TestDeactivationSurvivesANameConflict pins that a SCIM replace or patch
// that deactivates a user and gives them a name another user has locks the
// user out all the same, says so in its 409 and writes one record.
func TestDeactivationSurvivesANameConflict(t *testing.T) {
	t.Parallel()
	app, base, token := scimTestSetup(t)
	ctx := context.Background()
	scimCreateUser(t, base, token, `{"userName":"ada@x.io","active":true}`)
	for _, tc := range []struct{ name, method, body string }{
		{"a replace in another case", "PUT", `{"userName":"ADA@x.io","active":false}`},
		{"a replace of the exact name", "PUT", `{"userName":"ada@x.io","active":false}`},
		{"a patch", "PATCH", `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"userName","value":"ADA@x.io"},{"op":"replace","path":"active","value":false}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := strings.ReplaceAll(tc.name, " ", "-") + "@x.io"
			id := scimCreateUser(t, base, token, `{"userName":"`+name+`","active":true}`)
			since := outboxSince(t, app)
			code, out := scimReq(t, tc.method, base, token, "/scim/v2/Users/"+id, tc.body)
			if want := "userName already exists. The user is deactivated, and no other change of this request is stored"; code != http.StatusConflict || out["detail"] != want {
				t.Errorf("answer = %d %v, want 409 %q", code, out, want)
			}
			u, err := app.store.Users().GetByID(ctx, id)
			if err != nil || u.Status != store.UserDisabled || u.Username != name {
				t.Errorf("the user after it = %+v, %v, want disabled under the old name", u, err)
			}
			if recs := since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == "user.update" }); len(recs) != 1 {
				t.Errorf("%d user.update records, want 1: %v", len(recs), recs)
			}
		})
	}
}

// TestStartNamesOldPairs pins that a start with two users of one name in
// different case says so and names them, and that one without says nothing.
func TestStartNamesOldPairs(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	logs := &syncBuffer{}
	// An App of its own holds the log, because the running one still writes its
	// start lines.
	start := &App{store: app.store, log: slog.New(slog.NewJSONHandler(logs, nil))}
	ctx := context.Background()
	start.warnNameVariants(ctx)
	if got := logs.String(); got != "" {
		t.Errorf("log without a pair = %s, want nothing", got)
	}
	for _, name := range []string{"Kim@x.io", "KIM@x.io"} {
		u, err := app.store.Users().Create(ctx, store.User{Username: "old-" + strings.ReplaceAll(name, "IM", "imm")})
		if err != nil {
			t.Fatal(err)
		}
		storetest.StoreUsername(t, app.cfg.SQLitePath(), u.ID, name)
	}
	start.warnNameVariants(ctx)
	if got := logs.String(); !strings.Contains(got, "KIM@x.io, Kim@x.io") || !strings.Contains(got, "Delete the ones nobody uses") {
		t.Errorf("log with a pair = %s, want both names and what to do", got)
	}
}
