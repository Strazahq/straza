package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// eachDatabase runs fn against a strazad over SQLite and against one over a
// Postgres database of its own, when STRAZA_TEST_POSTGRES_DSN names a server.
func eachDatabase(t *testing.T, fn func(t *testing.T, app *App, base string), mutators ...func(*config.Config)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		app, base := testApp(t, mutators...)
		fn(t, app, base)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := freshPostgresDSN(t)
		app, base := testApp(t, append(mutators, func(cfg *config.Config) {
			cfg.Store = config.Store{Driver: config.DriverPostgres, DSN: dsn}
		})...)
		fn(t, app, base)
	})
}

// renewalWorker answers a refresh worker over app's store and broker, as a
// second replica runs one when broker is another broker, whose provider p
// runs during before it answers a renewal with the token words. An empty
// words plays a provider that refuses. The worker logs into the buffer.
func renewalWorker(t *testing.T, app *App, broker *secrets.Broker, words string, during func()) (*secrets.Refresher, *syncBuffer) {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if during != nil {
			during()
		}
		w.Header().Set("Content-Type", "application/json")
		if words == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"next renewal words","expires_in":28800}`, words)
	}))
	t.Cleanup(provider.Close)
	buf := &syncBuffer{}
	return secrets.NewRefresher(secrets.RefresherOpts{
		Store: app.store, Broker: broker,
		Providers: map[string]secrets.ProviderConfig{"p": {Name: "p", ClientID: "c", ClientSecret: "s", TokenURL: provider.URL}},
		Log:       slog.New(slog.NewTextHandler(buf, nil)),
	}), buf
}

// dueGrant stores a sign-in of the user on the server that the next pass of
// a refresh worker renews.
func dueGrant(t *testing.T, app *App, serverID, userID string, agents bool) store.Credential {
	t.Helper()
	soon := time.Now().Add(5 * time.Minute)
	row, err := app.broker.SetGrant(context.Background(), serverID, userID,
		secrets.Grant{AccessToken: "old words", RefreshToken: "renewal words"},
		secrets.GrantMeta{Provider: "p", ExpiresAt: &soon, AllowAgents: agents})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// storedRow reads what the store holds for one person on one server, as a
// strazad that starts now would answer it: the value and the agents opt-in,
// and false when the person holds no row.
func storedRow(t *testing.T, app *App, serverID, userID string) (value string, agents, held bool) {
	t.Helper()
	fresh := secrets.NewBroker(app.store, app.kek)
	if err := fresh.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := fresh.ForUser(serverID, userID)
	if got.Secret != nil {
		value = got.Secret.Value
	}
	return value, got.AllowAgents, got.Present
}

// TestRenewalAgainstAChange pins what a renewal of a sign-in leaves when
// the sign-in changes while the provider answers. A sign-in that was removed
// stays removed, by the person or by an identity manager, and leaves one
// Info line. A newer value stays, and the renewed one is dropped with no
// line. The agents switch and the renewed token are both kept, because the
// provider may take the old refresh token only once. What the store holds is
// what the process answers.
func TestRenewalAgainstAChange(t *testing.T) {
	t.Parallel()
	const line = "A sign-in was removed while Straza renewed it, so the renewed one was not stored."
	type row struct {
		app              *App
		base, scim       string
		serverID, userID string
	}
	remove := func(t *testing.T, r row) {
		t.Helper()
		if err := r.app.broker.DeleteGrant(context.Background(), r.serverID, r.userID); err != nil {
			t.Errorf("DeleteGrant: %v", err)
		}
	}
	signIn := func(t *testing.T, r row) {
		t.Helper()
		if _, err := r.app.broker.SetGrant(context.Background(), r.serverID, r.userID,
			secrets.Grant{AccessToken: "newer words", RefreshToken: "newer renewal words"}, secrets.GrantMeta{Provider: "p"}); err != nil {
			t.Errorf("SetGrant: %v", err)
		}
	}
	agents := func(allow bool) func(*testing.T, row) {
		return func(t *testing.T, r row) {
			t.Helper()
			if _, err := r.app.broker.SetAllowAgents(context.Background(), r.serverID, r.userID, allow); err != nil {
				t.Errorf("SetAllowAgents: %v", err)
			}
		}
	}
	cases := []struct {
		name    string
		agents  bool // the opt-in before the renewal
		during  func(t *testing.T, r row)
		refuses bool // the provider refuses the renewal

		want       string // the value the person's row answers, "" for no row
		wantAgents bool
		renewed    int
		lines      int
	}{
		{name: "the row does not change", want: "renewed words", renewed: 1},
		{name: "the row does not change and lets agents in", agents: true, want: "renewed words", wantAgents: true, renewed: 1},
		{name: "the person disconnects", during: remove, lines: 1},
		{name: "an identity manager deactivates the person", during: func(t *testing.T, r row) {
			scimPatch(t, r.base, r.scim, r.userID, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
				"Operations":[{"op":"replace","path":"active","value":false}]}`)
		}, lines: 1},
		{name: "an identity manager removes the person", during: func(t *testing.T, r row) {
			if code, out := scimReq(t, http.MethodDelete, r.base, r.scim, "/scim/v2/Users/"+r.userID, ""); code != http.StatusNoContent {
				t.Errorf("SCIM DELETE = %d %v", code, out)
			}
		}, lines: 1},
		{name: "the person disconnects and signs in again", during: func(t *testing.T, r row) { remove(t, r); signIn(t, r) }, want: "newer words", lines: 1},
		{name: "the person lets agents in", during: agents(true), want: "renewed words", wantAgents: true, renewed: 1},
		{name: "the person shuts agents out", agents: true, during: agents(false), want: "renewed words", renewed: 1},
		{name: "the person signs in again", during: signIn, want: "newer words"},
		{name: "a pasted token replaces the sign-in", during: func(t *testing.T, r row) {
			if _, err := r.app.broker.SetToken(context.Background(), r.serverID, r.userID, "pasted words", secrets.GrantMeta{AllowAgents: true}); err != nil {
				t.Errorf("SetToken: %v", err)
			}
		}, want: "pasted words", wantAgents: true},
		{name: "a second worker renews it first", during: func(t *testing.T, r row) {
			other := secrets.NewBroker(r.app.store, r.app.kek)
			worker, _ := renewalWorker(t, r.app, other, "words of the second worker", nil)
			if n, err := worker.RefreshDue(context.Background()); err != nil || n != 1 {
				t.Errorf("the second worker renewed %d, %v; want 1", n, err)
			}
		}, want: "words of the second worker"},
		{name: "an administrator disables the person, which keeps the row", during: func(t *testing.T, r row) {
			disabled := store.UserDisabled
			if _, err := r.app.store.Users().UpdateFields(context.Background(), r.userID, store.UserFields{Status: &disabled}, nil); err != nil {
				t.Errorf("UpdateFields: %v", err)
			}
		}, want: "renewed words", renewed: 1},
		{name: "the provider refuses", refuses: true, want: "old words"},
		{name: "the provider refuses a sign-in that was removed", refuses: true, during: remove},
	}
	eachDatabase(t, func(t *testing.T, app *App, base string) {
		ctx := context.Background()
		kim := seedIdentity(t, app)
		grantAdmin(t, app, kim.ID)
		scim := mintProvisioningToken(t, base, loginDeviceFlow(t, base, "kim", "hunter2!"))
		for i, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				server, err := app.store.Apps().Create(ctx, store.App{Name: fmt.Sprintf("renew-%d", i), RuntimeKind: "remote"})
				if err != nil {
					t.Fatal(err)
				}
				r := row{app: app, base: base, scim: scim, serverID: server.ID,
					userID: scimCreateUser(t, base, scim, fmt.Sprintf(`{"userName":"renew-%d@x.io","active":true}`, i))}
				read := dueGrant(t, app, server.ID, r.userID, tc.agents)
				// A row that stays due would be renewed by the next case's pass.
				defer remove(t, r)

				words := "renewed words"
				if tc.refuses {
					words = ""
				}
				worker, log := renewalWorker(t, app, app.broker, words, func() {
					if tc.during != nil {
						tc.during(t, r)
					}
				})
				n, err := worker.RefreshDue(ctx)
				if err != nil || n != tc.renewed {
					t.Errorf("the pass renewed %d, %v; want %d", n, err, tc.renewed)
				}
				value, agents, held := storedRow(t, app, server.ID, r.userID)
				if value != tc.want || agents != tc.wantAgents || held != (tc.want != "") {
					t.Errorf("the store holds %q with the opt-in %v (held %v), want %q with %v", value, agents, held, tc.want, tc.wantAgents)
				}
				cached := app.broker.ForUser(server.ID, r.userID)
				// The second worker has a cache of its own, so this process
				// learns its renewal at the next reload.
				if got := ""; tc.name != "a second worker renews it first" {
					if cached.Secret != nil {
						got = cached.Secret.Value
					}
					if got != value || cached.AllowAgents != agents || cached.Present != held {
						t.Errorf("the process answers %q with the opt-in %v (held %v), and the store holds %q with %v (held %v)",
							got, cached.AllowAgents, cached.Present, value, agents, held)
					}
				}
				out := log.String()
				if got := strings.Count(out, line); got != tc.lines {
					t.Errorf("the worker logged the removal %d times, want %d: %s", got, tc.lines, out)
				}
				if tc.lines == 1 && (!strings.Contains(out, "app="+server.Name) || !strings.Contains(out, "credential="+read.ID)) {
					t.Errorf("the line %q does not name the server and the credential %s", out, read.ID)
				}
				if tc.lines == 0 && !tc.refuses && out != "" {
					t.Errorf("the worker logged %q, want nothing", out)
				}
			})
		}
	})
}

// TestAgentsSwitchAgainstARenewal pins that the agents switch and a renewal
// of the same sign-in in the same instant both survive, whichever is stored
// first: the row holds the renewed token and the new position.
func TestAgentsSwitchAgainstARenewal(t *testing.T) {
	t.Parallel()
	eachDatabase(t, func(t *testing.T, app *App, _ string) {
		ctx := context.Background()
		server, err := app.store.Apps().Create(ctx, store.App{Name: "switch-api", RuntimeKind: "remote"})
		if err != nil {
			t.Fatal(err)
		}
		ann, err := app.store.Users().Create(ctx, store.User{Username: "ann"})
		if err != nil {
			t.Fatal(err)
		}
		worker, log := renewalWorker(t, app, app.broker, "renewed words", nil)
		for i := range 50 {
			allow := i%2 == 0
			dueGrant(t, app, server.ID, ann.ID, !allow)
			var wg sync.WaitGroup
			start := make(chan struct{})
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				if n, err := worker.RefreshDue(ctx); err != nil || n != 1 {
					t.Errorf("run %d: the pass renewed %d, %v; want 1", i, n, err)
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				// The provider answers over a connection, so a switch that
				// starts a little later lands around the worker's write.
				time.Sleep(time.Duration(i%10) * 200 * time.Microsecond)
				if _, err := app.broker.SetAllowAgents(ctx, server.ID, ann.ID, allow); err != nil {
					t.Errorf("run %d: SetAllowAgents: %v", i, err)
				}
			}()
			close(start)
			wg.Wait()
			if value, agents, _ := storedRow(t, app, server.ID, ann.ID); value != "renewed words" || agents != allow {
				t.Fatalf("run %d: the store holds %q with the opt-in %v, want the renewed token with %v", i, value, agents, allow)
			}
		}
		if out := log.String(); out != "" {
			t.Errorf("the worker logged %q, want nothing", out)
		}
	})
}

// TestStoreAgainstADeactivation pins that a sign-in or a pasted token that
// is stored in the instant an identity manager deactivates its owner leaves
// no row: it is refused, or the deactivation removes it.
func TestStoreAgainstADeactivation(t *testing.T) {
	t.Parallel()
	stores := []struct {
		name string
		put  func(ctx context.Context, app *App, serverID, userID string) error
	}{
		{"a sign-in that finishes", func(ctx context.Context, app *App, serverID, userID string) error {
			_, err := app.broker.SetGrant(ctx, serverID, userID, secrets.Grant{AccessToken: "late words"}, secrets.GrantMeta{Provider: "p"})
			return err
		}},
		{"a pasted token", func(ctx context.Context, app *App, serverID, userID string) error {
			_, err := app.broker.SetToken(ctx, serverID, userID, "late words", secrets.GrantMeta{})
			return err
		}},
	}
	eachDatabase(t, func(t *testing.T, app *App, _ string) {
		ctx := context.Background()
		server, err := app.store.Apps().Create(ctx, store.App{Name: "leave-api", RuntimeKind: "remote"})
		if err != nil {
			t.Fatal(err)
		}
		for i, st := range stores {
			stored, refused := 0, 0
			for run := range 25 {
				u, err := app.store.Users().Create(ctx, store.User{Username: fmt.Sprintf("leaver-%d-%d", i, run)})
				if err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				start := make(chan struct{})
				wg.Add(2)
				var putErr error
				go func() {
					defer wg.Done()
					<-start
					time.Sleep(time.Duration(run%5) * 500 * time.Microsecond)
					putErr = st.put(ctx, app, server.ID, u.ID)
				}()
				go func() {
					defer wg.Done()
					<-start
					if _, err := app.deactivateUser(ctx, u.ID, "deactivated via SCIM", store.RevocationOriginSCIM); err != nil {
						t.Errorf("%s, run %d: deactivateUser: %v", st.name, run, err)
					}
				}()
				close(start)
				wg.Wait()
				switch {
				case putErr == nil:
					stored++
				case errors.Is(putErr, store.ErrOwnerNotActive):
					refused++
				default:
					t.Errorf("%s, run %d: the store answered %v, want stored or refused for the account", st.name, run, putErr)
				}
				if rows := userGrants(t, app, u.ID); len(rows) != 0 {
					t.Errorf("%s, run %d: %d rows are left after the deactivation (the store answered %v), want none", st.name, run, len(rows), putErr)
				}
				if app.broker.ForUser(server.ID, u.ID).Present {
					t.Errorf("%s, run %d: the process still answers a row", st.name, run)
				}
			}
			t.Logf("%s: %d stored and removed, %d refused", st.name, stored, refused)
		}
	})
}

// TestStoreForAnInactiveAccountIsRefused pins what the routes answer when
// the account of a connection's owner is not active any more: 409 with the
// sentence that names the owner, no row, no record of a connection and no
// event to the other replicas. An administrator pastes a token for the
// disabled agent joe, and alice's account is deactivated while the provider
// redeems the code of her own sign-in.
func TestStoreForAnInactiveAccountIsRefused(t *testing.T) {
	t.Parallel()
	const sentence = "Straza did not store this, because the account of %s is not active any more."
	provider := startOAuthProviderMock(t, 0)
	eachDatabase(t, func(t *testing.T, app *App, base string) {
		ctx := context.Background()
		up, gh := startGatewayUpstream(t), startGithubMock(t)
		alice := seedGatewayUser(t, app, "alice", "dev")
		seedGatewayUser(t, app, "kim", AdminRole)
		joe := seedAgent(t, app, "joe", "alice", "dev")
		installTokenApp(t, app, up, "tokapp", "sponsor")
		installOAuthGithubApp(t, app, gh.URL)
		kimTok, aliceTok := sessionToken(t, base, "kim"), sessionToken(t, base, "alice")
		disabled := store.UserDisabled
		if _, err := app.store.Users().UpdateFields(ctx, joe.ID, store.UserFields{Status: &disabled}, nil); err != nil {
			t.Fatal(err)
		}
		authorize, _, _ := startConnect(t, base, aliceTok)
		resp, _ := browserReturn(t, authorize, provider, "alice")
		handed := handedOver(t, resp)

		cases := []struct {
			name, owner, id string
			send            func() (int, string)
		}{
			{"a paste for another user", "joe", joe.ID, func() (int, string) {
				var out map[string]any
				code := adminReq(t, http.MethodPost, base+"/v1/connect/tokapp", kimTok, map[string]any{"token": "words of joe", "user": "joe"}, &out)
				says, _ := out["error"].(string)
				return code, says
			}},
			{"the person's own sign-in", "alice", alice.ID, func() (int, string) {
				provider.mu.Lock()
				provider.onToken = func() {
					if _, err := app.deactivateUser(ctx, alice.ID, "deactivated via SCIM", store.RevocationOriginSCIM); err != nil {
						t.Errorf("deactivateUser: %v", err)
					}
				}
				provider.mu.Unlock()
				return finishConnect(t, base, aliceTok, map[string]string{"code": handed.Get("code"), "state": handed.Get("state")})
			}},
		}
		for _, tc := range cases {
			since := outboxSince(t, app)
			code, says := tc.send()
			if want := fmt.Sprintf(sentence, tc.owner); code != http.StatusConflict || !strings.Contains(says, want) {
				t.Errorf("%s = %d %s, want 409 with %q", tc.name, code, says, want)
			}
			if rows := userGrants(t, app, tc.id); len(rows) != 0 {
				t.Errorf("%s left %d rows, want none", tc.name, len(rows))
			}
			for _, action := range []string{"token.connect", "oauth.connect"} {
				if got := since("straza.identity.updated", func(d map[string]any) bool { return d["action"] == action }); len(got) != 0 {
					t.Errorf("%s wrote the records %v, want none", tc.name, got)
				}
			}
			if got := since("straza.apps.updated", func(map[string]any) bool { return true }); len(got) != 0 {
				t.Errorf("%s sent the events %v, want none", tc.name, got)
			}
		}
	}, withOAuthGithub(provider))
}
