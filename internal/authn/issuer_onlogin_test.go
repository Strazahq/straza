package authn

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// TestOnLoginCarriesTheSubmit pins that OnLogin hands its observer the
// password submit it accepted, on the authorize page and on the device
// page, so the observer reads the source address and the user agent of the
// sign-in. It fires once for an accepted password, before any code or grant
// is redeemed, and never for a refused one.
func TestOnLoginCarriesTheSubmit(t *testing.T) {
	const agent = "straza-test-browser/1"
	cases := []struct {
		name     string
		page     string // "/oidc/authorize" or "/oidc/device"
		only     string // LoginOnly
		user     string
		password string
		want     bool // OnLogin fires once with the submit
	}{
		{name: "the right password on the authorize page", page: "/oidc/authorize", user: "kim", password: "hunter2!", want: true},
		{name: "the right password on the device page", page: "/oidc/device", user: "kim", password: "hunter2!", want: true},
		{name: "the emergency account on the authorize page", page: "/oidc/authorize", only: "kim", user: "kim", password: "hunter2!", want: true},
		{name: "the emergency account on the device page", page: "/oidc/device", only: "kim", user: "kim", password: "hunter2!", want: true},
		{name: "a wrong password on the authorize page", page: "/oidc/authorize", user: "kim", password: "nope"},
		{name: "a wrong password on the device page", page: "/oidc/device", user: "kim", password: "nope"},
		{name: "another account on the emergency authorize page", page: "/oidc/authorize", only: "kim", user: "bob", password: "hunter2!"},
		{name: "another account on the emergency device page", page: "/oidc/device", only: "kim", user: "bob", password: "hunter2!"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newIssuerFixture(t)
			f.issuer.LoginOnly = tc.only
			hash, err := storetest.PasswordHash("hunter2!")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.users.Create(context.Background(), store.User{Username: "bob", Email: "bob@x.io", PasswordHash: hash}); err != nil {
				t.Fatal(err)
			}
			type login struct {
				userID, username string
				r                *http.Request
			}
			var logins []login
			f.issuer.OnLogin = func(userID, username string, r *http.Request) {
				logins = append(logins, login{userID, username, r})
			}

			form := url.Values{"username": {tc.user}, "password": {tc.password}}
			if tc.page == "/oidc/authorize" {
				_, challenge := pkce(t)
				for k, v := range authzParams(challenge) {
					form[k] = v
				}
			} else {
				_, auth := f.postForm(t, "/oidc/device_authorization", url.Values{"client_id": {"straza"}})
				form.Set("user_code", auth["user_code"].(string))
			}
			req, err := http.NewRequest(http.MethodPost, f.srv.URL+tc.page, strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("User-Agent", agent)
			resp, err := noFollow.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()

			if !tc.want {
				if len(logins) != 0 {
					t.Fatalf("OnLogin fired %d times on a refused submit, want none", len(logins))
				}
				return
			}
			if len(logins) != 1 {
				t.Fatalf("OnLogin fired %d times, want once", len(logins))
			}
			got := logins[0]
			if got.userID != f.user.ID || got.username != "kim" {
				t.Errorf("OnLogin saw %q %q, want %q kim", got.userID, got.username, f.user.ID)
			}
			if got.r == nil {
				t.Fatal("OnLogin request = nil, want the submit request")
			}
			if got.r.Method != http.MethodPost || got.r.URL.Path != tc.page || got.r.UserAgent() != agent || got.r.RemoteAddr == "" {
				t.Errorf("OnLogin request = %s %s from %q with %q, want POST %s from the client with %q",
					got.r.Method, got.r.URL.Path, got.r.RemoteAddr, got.r.UserAgent(), tc.page, agent)
			}
		})
	}
}
