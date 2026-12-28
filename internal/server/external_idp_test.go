package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestExternalIdPLogin wires two strazad instances together: one acts as the
// external OIDC IdP, the other is the platform configured against it. A
// user unknown to the platform logs in via the IdP and is JIT
// provisioned at checkin.
func TestExternalIdPLogin(t *testing.T) {
	t.Parallel()
	// Instance 1: the "IdP", whose built-in issuer is a discoverable OIDC
	// provider.
	idpApp, idpBase := testApp(t)
	seedIdentity(t, idpApp) // creates user kim at the IdP

	// Instance 2: the platform, pointed at the IdP. JIT on (standalone
	// default); ClientID matches the device-flow client.
	platform, platformBase := testApp(t, func(cfg *config.Config) {
		cfg.OIDC.Issuer = idpBase
		cfg.OIDC.ClientID = "straza"
		cfg.OIDC.JITProvision = true
	})

	// kim exists at the IdP only.
	if _, err := platform.store.Users().GetByUsername(context.Background(), "kim"); err == nil {
		t.Fatal("kim must not pre-exist on the platform")
	}

	idToken := loginDeviceFlow(t, idpBase, "kim", "hunter2!")
	code, checkin := postJSON(t, platformBase+"/v1/checkin", map[string]any{
		"id_token":    idToken,
		"harness":     map[string]string{"name": "claude-code", "version": "2.1.0"},
		"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
	})
	if code != http.StatusOK {
		t.Fatalf("external checkin = %d %v", code, checkin)
	}

	// JIT provisioned with the IdP subject linked.
	u, err := platform.store.Users().GetByUsername(context.Background(), "kim")
	if err != nil {
		t.Fatalf("JIT user missing: %v", err)
	}
	if u.ExternalID == "" || u.Email != "kim@x.io" {
		t.Errorf("provisioned user: %+v", u)
	}

	// The platform's own token service accepts the minted session token.
	claims, err := platform.tokens.Verify(checkin["session_token"].(string))
	if err != nil || claims.Subject != u.ID {
		t.Fatalf("session token: %+v, %v", claims, err)
	}

	// With JIT off, an unknown IdP identity is refused.
	strictPlatform, strictBase := testApp(t, func(cfg *config.Config) {
		cfg.OIDC.Issuer = idpBase
		cfg.OIDC.ClientID = "straza"
		cfg.OIDC.JITProvision = false
	})
	code, body := postJSON(t, strictBase+"/v1/checkin", map[string]any{
		"id_token":    idToken,
		"harness":     map[string]string{"name": "claude-code", "version": "2.1.0"},
		"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("strict platform = %d %v", code, body)
	}
	if _, err := strictPlatform.store.Users().GetByUsername(context.Background(), "kim"); err == nil {
		t.Fatal("strict platform must not provision users")
	}
}

// TestEnterpriseBootstrapAdmin pins the enterprise first-admin story: a
// fresh enterprise store (nothing seeded, JIT off) reaches a working admin
// through one config line (`oidc.bootstrapAdmin`), and the grant is
// one-shot: once ANY straza-admin assignment exists, the knob is inert and
// a revoked bootstrap admin is never resurrected by logging in again.
func TestEnterpriseBootstrapAdmin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	idpApp, idpBase := testApp(t)
	seedIdentity(t, idpApp) // kim exists at the IdP only

	platform, platformBase := testApp(t, func(cfg *config.Config) {
		cfg.Profile = config.ProfileEnterprise
		cfg.OIDC.Issuer = idpBase
		cfg.OIDC.ClientID = "straza"
		cfg.OIDC.JITProvision = false
		cfg.OIDC.BootstrapAdmin = "kim"
	})

	// The enterprise discovery doc points logins at the external IdP.
	doc, status := getIdPDoc(t, platformBase)
	if status != http.StatusOK || doc["issuer"] != idpBase || doc["client_id"] != "straza" {
		t.Fatalf("idp.json = %d %v", status, doc)
	}

	checkinAs := func(idToken string) (int, map[string]any) {
		return postJSON(t, platformBase+"/v1/checkin", map[string]any{
			"id_token":    idToken,
			"harness":     map[string]string{"name": "console", "version": "dev"},
			"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
		})
	}

	// First login: kim is provisioned despite JIT off and granted admin.
	nudges := listenRolesNudges(t, platform)
	code, checkin := checkinAs(loginDeviceFlow(t, idpBase, "kim", "hunter2!"))
	if code != http.StatusOK {
		t.Fatalf("bootstrap checkin = %d %v", code, checkin)
	}
	kim, err := platform.store.Users().GetByUsername(ctx, "kim")
	if err != nil {
		t.Fatalf("bootstrap user missing: %v", err)
	}
	// The grant is a role change like any other, so kim's other sessions
	// hear one role nudge.
	if got := nudges.take(t, platform); len(got) != 1 || got[0].subject != rolesPushSubject(kim.ID) {
		t.Fatalf("the bootstrap grant published %v, want one role nudge for kim", got)
	}
	adminAssignments := func() []string {
		role, err := platform.store.Roles().GetByName(ctx, AdminRole)
		if err != nil {
			t.Fatalf("admin role: %v", err)
		}
		all, err := platform.store.Roles().ListAllAssignments(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, a := range all {
			if a.RoleID == role.ID {
				ids = append(ids, a.ID+"="+a.SubjectID)
			}
		}
		return ids
	}
	// kim's bootstrap grant plus the standing break-glass assignment
	// (which deliberately does not make the knob inert).
	if got := adminAssignments(); len(got) != 2 {
		t.Fatalf("admin assignments after bootstrap = %v, want kim's + break-glass", got)
	}

	// The minted session token really is an admin session: it reaches a
	// working admin without touching the DB.
	req, _ := http.NewRequest(http.MethodGet, platformBase+"/v1/admin/users", nil)
	req.Header.Set("Authorization", "Bearer "+checkin["session_token"].(string))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin API with bootstrap session = %d", resp.StatusCode)
	}

	// Re-login: no duplicate assignment.
	if code, _ := checkinAs(loginDeviceFlow(t, idpBase, "kim", "hunter2!")); code != http.StatusOK {
		t.Fatal("re-login failed")
	}
	if got := adminAssignments(); len(got) != 2 {
		t.Fatalf("re-login duplicated the grant: %v", got)
	}

	// One-shot: hand admin to someone else, revoke kim's, and logging in again
	// must NOT resurrect it (the knob is inert once role management exists).
	role, _ := platform.store.Roles().GetByName(ctx, AdminRole)
	other, err := platform.store.Users().Create(ctx, store.User{Username: "real-admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := platform.store.Roles().Assign(ctx, store.RoleAssignment{
		SubjectKind: store.SubjectUser, SubjectID: other.ID, RoleID: role.ID,
	}); err != nil {
		t.Fatal(err)
	}
	for _, a := range mustAssignments(t, platform) {
		if a.RoleID == role.ID && a.SubjectID == kim.ID {
			if err := platform.store.Roles().Unassign(ctx, a.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if code, _ := checkinAs(loginDeviceFlow(t, idpBase, "kim", "hunter2!")); code != http.StatusOK {
		t.Fatal("post-revocation login failed")
	}
	for _, a := range mustAssignments(t, platform) {
		if a.RoleID == role.ID && a.SubjectID == kim.ID {
			t.Fatal("revoked bootstrap admin was resurrected by re-login")
		}
	}
}

// bootstrapRecordStore wraps a platform's store for
// TestEnterpriseBootstrapAdminRecord. While failAssign is set every role
// assignment fails. While hold is set each reader of all assignments waits
// until a second one has arrived, so two sign-ins both find no admin before
// either assigns, and missed says a reader waited for the second in vain.
type bootstrapRecordStore struct {
	store.Store
	mu         sync.Mutex
	failAssign bool
	hold       chan struct{}
	readers    int
	missed     bool
}

func (s *bootstrapRecordStore) Roles() store.RoleRepo {
	return bootstrapRecordRoles{s.Store.Roles(), s}
}

type bootstrapRecordRoles struct {
	store.RoleRepo
	s *bootstrapRecordStore
}

func (r bootstrapRecordRoles) Assign(ctx context.Context, as store.RoleAssignment) (store.RoleAssignment, error) {
	r.s.mu.Lock()
	fail := r.s.failAssign
	r.s.mu.Unlock()
	if fail {
		return store.RoleAssignment{}, errors.New("the database refused the write")
	}
	return r.RoleRepo.Assign(ctx, as)
}

func (r bootstrapRecordRoles) ListAllAssignments(ctx context.Context) ([]store.RoleAssignment, error) {
	r.s.mu.Lock()
	hold := r.s.hold
	if hold != nil {
		r.s.readers++
		if r.s.readers == 2 {
			close(hold)
		}
	}
	r.s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-time.After(10 * time.Second):
			r.s.mu.Lock()
			r.s.missed = true
			r.s.mu.Unlock()
		}
	}
	return r.RoleRepo.ListAllAssignments(ctx)
}

// TestEnterpriseBootstrapAdminRecord pins the audit record of the grant that
// oidc.bootstrapAdmin makes at sign-in: the grant chains exactly one
// roles.assign record that names the assignment, the person, straza-admin,
// origin admin and the reason, and no actor, because a sign-in is nobody's
// admin request. A sign-in that grants nothing chains no record.
func TestEnterpriseBootstrapAdminRecord(t *testing.T) {
	t.Parallel()
	const reason = "first admin from oidc.bootstrapAdmin at sign-in"
	idpApp, idpBase := testApp(t)
	seedIdentity(t, idpApp) // kim exists at the IdP only
	checkin := func(base, idToken string) int {
		code, _ := postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token":    idToken,
			"harness":     map[string]string{"name": "console", "version": "dev"},
			"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
		})
		return code
	}
	adminPlane := func(base, idToken string) int {
		var out any
		return adminReq(t, http.MethodGet, base+"/v1/admin/users", idToken, nil, &out)
	}
	cases := []struct {
		name      string
		bootstrap string // oidc.bootstrapAdmin
		jit       bool
		setup     func(t *testing.T, app *App, s *bootstrapRecordStore)
		lane      func(base, idToken string) int
		signIns   int
		together  bool // the sign-ins run at once, after both read the store
		wantCode  int
		wantGrant bool // kim holds one straza-admin row afterwards
		records   int  // roles.assign records the sign-ins chain
	}{
		{name: "the first sign-in of the named person chains one record", bootstrap: "kim",
			lane: checkin, signIns: 1, wantCode: http.StatusOK, wantGrant: true, records: 1},
		{name: "a second sign-in chains no second record", bootstrap: "kim",
			lane: checkin, signIns: 2, wantCode: http.StatusOK, wantGrant: true, records: 1},
		{name: "two first sign-ins that race leave one row and one record", bootstrap: "kim",
			setup: func(t *testing.T, app *App, s *bootstrapRecordStore) {
				// The person exists before the first sign-in, as a row a
				// provisioning lane wrote, so both sign-ins reach the grant.
				if _, err := app.store.Users().Create(context.Background(), store.User{Username: "kim", Email: "kim@x.io"}); err != nil {
					t.Fatal(err)
				}
				s.mu.Lock()
				s.hold = make(chan struct{})
				s.mu.Unlock()
			},
			lane: checkin, signIns: 2, together: true, wantCode: http.StatusOK, wantGrant: true, records: 1},
		{name: "the first sign-in on the admin plane chains one record", bootstrap: "kim",
			lane: adminPlane, signIns: 1, wantCode: http.StatusOK, wantGrant: true, records: 1},
		{name: "a sign-in when a real admin exists chains no record", bootstrap: "kim",
			setup: func(t *testing.T, app *App, _ *bootstrapRecordStore) {
				ctx := context.Background()
				role, err := app.store.Roles().GetByName(ctx, AdminRole)
				if err != nil {
					t.Fatal(err)
				}
				other, err := app.store.Users().Create(ctx, store.User{Username: "real-admin"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := app.store.Roles().Assign(ctx, store.RoleAssignment{
					SubjectKind: store.SubjectUser, SubjectID: other.ID, RoleID: role.ID,
				}); err != nil {
					t.Fatal(err)
				}
			},
			lane: checkin, signIns: 1, wantCode: http.StatusOK},
		{name: "a sign-in of another person chains no record", bootstrap: "ada", jit: true,
			lane: checkin, signIns: 1, wantCode: http.StatusOK},
		{name: "a failed assignment chains no record", bootstrap: "kim",
			setup: func(_ *testing.T, _ *App, s *bootstrapRecordStore) {
				s.mu.Lock()
				s.failAssign = true
				s.mu.Unlock()
			},
			lane: checkin, signIns: 1, wantCode: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := &bootstrapRecordStore{}
			platform, base := testAppPreRun(t, []func(*App){func(a *App) { s.Store = a.store; a.store = s }}, func(cfg *config.Config) {
				cfg.Profile = config.ProfileEnterprise
				cfg.OIDC.Issuer = idpBase
				cfg.OIDC.ClientID = "straza"
				cfg.OIDC.JITProvision = tc.jit
				cfg.OIDC.BootstrapAdmin = tc.bootstrap
			})
			if tc.setup != nil {
				tc.setup(t, platform, s)
			}
			since := outboxSince(t, platform)
			tokens := make([]string, tc.signIns)
			for i := range tokens {
				tokens[i] = loginDeviceFlow(t, idpBase, "kim", "hunter2!")
			}
			codes := make([]int, tc.signIns)
			if tc.together {
				var wg sync.WaitGroup
				for i := range tokens {
					wg.Add(1)
					go func() {
						defer wg.Done()
						codes[i] = tc.lane(base, tokens[i])
					}()
				}
				wg.Wait()
				s.mu.Lock()
				missed := s.missed
				s.mu.Unlock()
				if missed {
					t.Fatal("setup: the two sign-ins did not both read the assignments before either assigned")
				}
			} else {
				for i := range tokens {
					codes[i] = tc.lane(base, tokens[i])
				}
			}
			for i, code := range codes {
				if code != tc.wantCode {
					t.Fatalf("sign-in %d = %d, want %d", i+1, code, tc.wantCode)
				}
			}

			kim, err := platform.store.Users().GetByUsername(ctx, "kim")
			if err != nil {
				t.Fatalf("kim after the sign-in: %v", err)
			}
			role, err := platform.store.Roles().GetByName(ctx, AdminRole)
			if err != nil {
				t.Fatal(err)
			}
			var held []store.RoleAssignment
			for _, as := range mustAssignments(t, platform) {
				if as.RoleID == role.ID && as.SubjectID == kim.ID {
					held = append(held, as)
				}
			}
			if want := map[bool]int{true: 1, false: 0}[tc.wantGrant]; len(held) != want {
				t.Fatalf("straza-admin rows of kim = %+v, want %d", held, want)
			}
			got := since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == actionRolesAssign })
			if len(got) != tc.records {
				t.Fatalf("roles.assign records = %v, want %d", got, tc.records)
			}
			if tc.records == 0 {
				return
			}
			rec := got[0]
			for key, want := range map[string]any{
				"target": held[0].ID, "user": kim.ID, "role": AdminRole,
				"roleId": role.ID, "origin": "admin", "reason": reason,
			} {
				if rec[key] != want {
					t.Errorf("record %s = %v, want %v", key, rec[key], want)
				}
			}
			for _, key := range []string{"actor", "actorId", "actorVia"} {
				if v, ok := rec[key]; ok {
					t.Errorf("record %s = %v, want no actor on a sign-in's grant", key, v)
				}
			}
		})
	}
}

// TestBootstrapAdminNameHints pins the two Warn lines that say why
// oidc.bootstrapAdmin did not make a person the first admin, both written
// only while no admin exists. A sign-in that is accepted under a name that
// differs from the setting only by case logs one line that names both. A
// sign-in refused as not provisioned while the setting is set logs one line
// that names the setting.
// An exact match, another name, an empty setting and a refusal while an
// admin exists log neither, and no line changes the answer, the grant or the
// record of the refused sign-in.
func TestBootstrapAdminNameHints(t *testing.T) {
	t.Parallel()
	caseLine := fmt.Sprintf("the sign-in name %q differs from oidc.bootstrapAdmin %q only by case, and Straza compares names exactly, so this person was not made the first admin. "+
		"Set oidc.bootstrapAdmin to the name as the identity provider sends it and restart strazad.", "kim", "Kim")
	hintLine := fmt.Sprintf("this sign-in was refused while no admin exists and oidc.bootstrapAdmin is %q. "+
		"If this person is meant to be the first admin, the name the identity provider sends as preferred_username must equal the setting exactly, also by case. "+
		"Correct the setting and restart strazad.", "Kim")
	idpApp, idpBase := testApp(t)
	seedIdentity(t, idpApp) // kim exists at the IdP only
	checkin := func(base, idToken string) int {
		code, _ := postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token":    idToken,
			"harness":     map[string]string{"name": "console", "version": "dev"},
			"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
		})
		return code
	}
	enroll := func(base, idToken string) int {
		code, _ := postJSON(t, base+"/v1/enroll", map[string]any{"id_token": idToken, "client_kind": "human"})
		return code
	}
	stored := func(name string) func(*testing.T, *App) {
		return func(t *testing.T, app *App) {
			if _, err := app.store.Users().Create(context.Background(), store.User{Username: name, Origin: store.OriginSCIM}); err != nil {
				t.Fatal(err)
			}
		}
	}
	adminExists := func(t *testing.T, app *App) {
		ctx := context.Background()
		role, err := app.store.Roles().GetByName(ctx, AdminRole)
		if err != nil {
			t.Fatal(err)
		}
		other, err := app.store.Users().Create(ctx, store.User{Username: "real-admin"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.store.Roles().Assign(ctx, store.RoleAssignment{
			SubjectKind: store.SubjectUser, SubjectID: other.ID, RoleID: role.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name      string
		bootstrap string // oidc.bootstrapAdmin
		jit       bool
		setup     func(t *testing.T, app *App)
		lane      func(base, idToken string) int
		wantCode  int
		wantGrant bool // kim holds straza-admin afterwards
		caseLines int
		hintLines int
		refusals  int // login records with the reason "login not accepted"
	}{
		{name: "a name that differs by case with JIT on", bootstrap: "Kim", jit: true,
			lane: checkin, wantCode: http.StatusOK, caseLines: 1},
		{name: "a name that differs by case while an admin exists logs no line", bootstrap: "Kim", jit: true, setup: adminExists,
			lane: checkin, wantCode: http.StatusOK},
		{name: "a name that differs by case with JIT off", bootstrap: "Kim",
			lane: checkin, wantCode: http.StatusUnauthorized, hintLines: 1, refusals: 1},
		{name: "a name that differs by case with JIT off at enroll", bootstrap: "Kim",
			lane: enroll, wantCode: http.StatusUnauthorized, hintLines: 1},
		{name: "an exact match with JIT off logs neither line", bootstrap: "kim",
			lane: checkin, wantCode: http.StatusOK, wantGrant: true},
		{name: "an exact match of a person stored in another case", bootstrap: "kim", setup: stored("Kim"),
			lane: checkin, wantCode: http.StatusOK, wantGrant: true},
		{name: "the stored username in another case than the identity provider's", bootstrap: "Kim", setup: stored("Kim"),
			lane: checkin, wantCode: http.StatusOK, wantGrant: true},
		{name: "a person stored under the setting's name in a third case", bootstrap: "KIM", setup: stored("Kim"),
			lane: checkin, wantCode: http.StatusOK, caseLines: 1},
		{name: "an exact match with JIT on logs neither line", bootstrap: "kim", jit: true,
			lane: checkin, wantCode: http.StatusOK, wantGrant: true},
		{name: "another name with JIT on logs neither line", bootstrap: "ada", jit: true,
			lane: checkin, wantCode: http.StatusOK},
		{name: "a refused sign-in while an admin exists logs no hint", bootstrap: "Kim", setup: adminExists,
			lane: checkin, wantCode: http.StatusUnauthorized, refusals: 1},
		{name: "a refused sign-in with the setting empty logs no hint",
			lane: checkin, wantCode: http.StatusUnauthorized, refusals: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			logs := &syncBuffer{}
			platform, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = slog.New(slog.NewJSONHandler(logs, nil)) }}, func(cfg *config.Config) {
				cfg.Profile = config.ProfileEnterprise
				cfg.OIDC.Issuer = idpBase
				cfg.OIDC.ClientID = "straza"
				cfg.OIDC.JITProvision = tc.jit
				cfg.OIDC.BootstrapAdmin = tc.bootstrap
			})
			if tc.setup != nil {
				tc.setup(t, platform)
			}
			if code := tc.lane(base, loginDeviceFlow(t, idpBase, "kim", "hunter2!")); code != tc.wantCode {
				t.Fatalf("sign-in = %d, want %d", code, tc.wantCode)
			}

			granted := false
			if kim, err := platform.store.Users().GetByUsernameAnyCase(ctx, "kim"); err == nil {
				role, err := platform.store.Roles().GetByName(ctx, AdminRole)
				if err != nil {
					t.Fatal(err)
				}
				for _, as := range mustAssignments(t, platform) {
					granted = granted || (as.RoleID == role.ID && as.SubjectID == kim.ID)
				}
			}
			if granted != tc.wantGrant {
				t.Errorf("kim holds straza-admin = %v, want %v", granted, tc.wantGrant)
			}
			warns := func(msg string) int {
				n := 0
				for _, line := range strings.Split(logs.String(), "\n") {
					var rec struct{ Level, Msg string }
					if json.Unmarshal([]byte(line), &rec) == nil && rec.Level == "WARN" && rec.Msg == msg {
						n++
					}
				}
				return n
			}
			if n := warns(strings.ReplaceAll(caseLine, `"Kim"`, strconv.Quote(tc.bootstrap))); n != tc.caseLines {
				t.Errorf("Warn lines on the letter case = %d, want %d. Log:\n%s", n, tc.caseLines, logs)
			}
			if n := warns(hintLine); n != tc.hintLines {
				t.Errorf("Warn lines on the refused sign-in = %d, want %d. Log:\n%s", n, tc.hintLines, logs)
			}
			notAccepted := func(d map[string]any) bool { return d["reason"] == "login not accepted" }
			deadline := time.Now().Add(10 * time.Second)
			for countAuthn(t, platform, notAccepted) < tc.refusals && time.Now().Before(deadline) {
				time.Sleep(30 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
			if n := countAuthn(t, platform, notAccepted); n != tc.refusals {
				t.Errorf("login records with the reason \"login not accepted\" = %d, want %d", n, tc.refusals)
			}
		})
	}
}

func mustAssignments(t *testing.T, app *App) []store.RoleAssignment {
	t.Helper()
	all, err := app.store.Roles().ListAllAssignments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// TestExternalBreakGlassRefused pins that an account named break-glass at the
// identity provider never becomes the platform's emergency admin. The session
// exchange and the admin plane answer 403 with the sentence, each refusal is
// one login failure record and one warning, the platform's break-glass row
// gains no external id, and nobody is provisioned.
func TestExternalBreakGlassRefused(t *testing.T) {
	t.Parallel()
	idpApp, idpBase := testApp(t)
	setPasswordDirect(t, idpApp, BreakGlassUsername, "idp-side-secret")
	const want = "the account break-glass at your identity provider cannot sign in to Straza, because break-glass is the local emergency admin and signs in with its own password only. Rename or remove that account at the identity provider."
	const reason = "external identity names the break-glass account"
	for _, jit := range []bool{false, true} {
		t.Run(fmt.Sprintf("provisioning %v", jit), func(t *testing.T) {
			ctx := context.Background()
			logger, logs := captureLogger()
			platform, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = logger }}, func(cfg *config.Config) {
				cfg.OIDC.Issuer, cfg.OIDC.ClientID, cfg.OIDC.JITProvision = idpBase, "straza", jit
			})
			before, _ := platform.store.Users().List(ctx)
			idToken := loginDeviceFlow(t, idpBase, BreakGlassUsername, "idp-side-secret")

			code, checkin := postJSON(t, base+"/v1/checkin", map[string]any{
				"id_token":    idToken,
				"harness":     map[string]string{"name": "console", "version": "1"},
				"attestation": map[string]any{"managed": false, "hashes": map[string]string{}},
			})
			if code != http.StatusForbidden || checkin["error"] != want || checkin["session_token"] != nil {
				t.Errorf("session exchange = %d %v, want 403 %q and no session", code, checkin, want)
			}
			var answer any
			code = adminReq(t, "GET", base+"/v1/admin/apps", idToken, nil, &answer)
			if refused, _ := answer.(map[string]any); code != http.StatusForbidden || refused["error"] != want {
				t.Errorf("admin plane = %d %v, want 403 %q", code, answer, want)
			}

			bg, err := platform.store.Users().GetByUsername(ctx, BreakGlassUsername)
			if err != nil || bg.ExternalID != "" {
				t.Errorf("the platform's break-glass row = %+v, %v, want it with no external id", bg, err)
			}
			if after, _ := platform.store.Users().List(ctx); len(after) != len(before) {
				t.Errorf("users = %d, want the %d from before the attempts", len(after), len(before))
			}
			records := func() int {
				return countAuthn(t, platform, func(d map[string]any) bool { return d["reason"] == reason })
			}
			record := waitAuthn(t, platform, "the refused break-glass login", func(d map[string]any) bool { return d["reason"] == reason })
			if record["outcome"] != "failure" || record["via"] != "id-token" || record["user"] != BreakGlassUsername || record["userId"] != nil {
				t.Errorf("record = %v, want a failure via id-token that names break-glass and no user id", record)
			}
			deadline := time.Now().Add(10 * time.Second)
			for records() < 2 && time.Now().Before(deadline) {
				time.Sleep(30 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
			if n := records(); n != 2 {
				t.Errorf("login failure records = %d, want one per refused call, 2", n)
			}
			if n := strings.Count(logs.String(), "BREAK-GLASS: an external identity"); n != 2 {
				t.Errorf("warnings = %d, want one per refused call, 2", n)
			}
		})
	}
}

// TestBreakGlassExternalLinkWarnsAtBoot pins the boot check for a deployment
// where an external identity was linked to the break-glass row before the
// verifier refused it: the row keeps the link as evidence and boot warns with
// the next steps, and a row without a link warns nothing.
func TestBreakGlassExternalLinkWarnsAtBoot(t *testing.T) {
	t.Parallel()
	logger, logs := captureLogger()
	testAppPreRun(t, []func(*App){func(a *App) {
		ctx := context.Background()
		a.log = logger
		if err := a.ensureBreakGlass(ctx); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(logs.String(), "BREAK-GLASS") {
			t.Errorf("a row without a link warned: %s", logs.String())
		}
		bg, err := a.store.Users().GetByUsername(ctx, BreakGlassUsername)
		if err != nil {
			t.Fatal(err)
		}
		bg.ExternalID = "subject-from-before"
		if _, err := a.store.Users().Update(ctx, bg); err != nil {
			t.Fatal(err)
		}
		if err := a.ensureBreakGlass(ctx); err != nil {
			t.Fatal(err)
		}
		out := logs.String()
		if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "externalId=subject-from-before") || !strings.Contains(out, "strazactl users set-password break-glass") {
			t.Errorf("boot warning = %q, want a WARN with the external id and the password command", out)
		}
		if after, _ := a.store.Users().GetByUsername(ctx, BreakGlassUsername); after.ExternalID != "subject-from-before" {
			t.Errorf("the link was changed to %q, want it kept as evidence", after.ExternalID)
		}
	}})
}
