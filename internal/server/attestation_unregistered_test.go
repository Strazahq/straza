package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestVerifyAttestationBesideBootRows pins the level of a managed claim
// against the rows strazad registers at every boot. A harness for which it
// registers no hooks is judged by its install alone, until an administrator
// adds a row that applies to it. A harness with hooks still answers for them,
// and is advisory on a platform for which strazad registers none.
func TestVerifyAttestationBesideBootRows(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	boot, err := app.store.AttestationHashes().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var claudeHooks string
	for _, row := range boot {
		if row.Artifact == "hooks.claude-code" && row.Platform == "linux/amd64" {
			claudeHooks = row.Hash
		}
	}
	if claudeHooks == "" {
		t.Fatal("boot registered no hooks.claude-code row for linux/amd64")
	}
	selfRow := store.AttestationHash{Artifact: "self", Harness: "exec-wrapper", Hash: "sha256:aa11"}
	pin := store.AttestationHash{Artifact: "self", Platform: "linux/amd64", Hash: "sha256:aa11"}

	cases := []struct {
		name     string
		harness  string
		platform string
		hashes   map[string]string
		added    []store.AttestationHash
		want     string
	}{
		{"exec-wrapper runs no hooks", "exec-wrapper", "linux/amd64",
			map[string]string{"self": "sha256:aa11", "config": "sha256:cfg1"}, nil, store.AttestationManaged},
		{"python-sdk runs no hooks", "python-sdk", "linux/amd64",
			map[string]string{"self": "sha256:aa11", "config": "sha256:cfg1"}, nil, store.AttestationManaged},
		{"a name strazad does not know", "claude-cod", "linux/amd64",
			map[string]string{"self": "sha256:aa11", "config": "sha256:cfg1"}, nil, store.AttestationManaged},
		{"claude-code on a platform strazad registers no hooks for", "claude-code", "linux/riscv64",
			map[string]string{"self": "sha256:aa11", "hooks.claude-code": claudeHooks}, nil, store.AttestationAdvisory},
		{"codex on a platform strazad registers no hooks for", "codex", "linux/riscv64",
			map[string]string{"self": "sha256:aa11"}, nil, store.AttestationAdvisory},
		{"gemini on a platform strazad registers no hooks for", "gemini", "linux/riscv64",
			map[string]string{"self": "sha256:aa11"}, nil, store.AttestationAdvisory},
		{"exec-wrapper on a platform strazad registers no hooks for", "exec-wrapper", "linux/riscv64",
			map[string]string{"self": "sha256:aa11"}, nil, store.AttestationManaged},
		{"claude-code with the published hooks", "claude-code", "linux/amd64",
			map[string]string{"self": "sha256:aa11", "hooks.claude-code": claudeHooks}, nil, store.AttestationManaged},
		{"claude-code without its hooks file", "claude-code", "linux/amd64",
			map[string]string{"self": "sha256:aa11", "config": "sha256:cfg1"}, nil, store.AttestationNone},
		{"claude-code with a changed hooks file", "claude-code", "linux/amd64",
			map[string]string{"self": "sha256:aa11", "hooks.claude-code": "sha256:EVIL"}, nil, store.AttestationNone},
		{"a self row for exec-wrapper accepts its own binary", "exec-wrapper", "linux/amd64",
			map[string]string{"self": "sha256:aa11"}, []store.AttestationHash{selfRow}, store.AttestationManaged},
		{"a self row for exec-wrapper refuses another binary", "exec-wrapper", "linux/amd64",
			map[string]string{"self": "sha256:bb22"}, []store.AttestationHash{selfRow}, store.AttestationNone},
		{"a self row for exec-wrapper refuses a check-in that leaves it out", "exec-wrapper", "linux/amd64",
			map[string]string{"config": "sha256:cfg1"}, []store.AttestationHash{selfRow}, store.AttestationNone},
		{"a self row for exec-wrapper does not judge python-sdk", "python-sdk", "linux/amd64",
			map[string]string{"self": "sha256:bb22"}, []store.AttestationHash{selfRow}, store.AttestationManaged},
		{"a self row without a harness refuses another binary under exec-wrapper", "exec-wrapper", "linux/amd64",
			map[string]string{"self": "sha256:bb22"}, []store.AttestationHash{pin}, store.AttestationNone},
		{"a self row without a harness refuses another binary under python-sdk", "python-sdk", "linux/amd64",
			map[string]string{"self": "sha256:bb22"}, []store.AttestationHash{pin}, store.AttestationNone},
		{"a self row without a harness refuses another binary under an unknown name", "claude-cod", "linux/amd64",
			map[string]string{"self": "sha256:bb22"}, []store.AttestationHash{pin}, store.AttestationNone},
		{"a self row without a harness refuses another binary under claude-code", "claude-code", "linux/amd64",
			map[string]string{"self": "sha256:bb22", "hooks.claude-code": claudeHooks}, []store.AttestationHash{pin}, store.AttestationNone},
		{"a self row without a harness accepts its own binary under an unknown name", "claude-cod", "linux/amd64",
			map[string]string{"self": "sha256:aa11"}, []store.AttestationHash{pin}, store.AttestationManaged},
		{"a self row without a harness judges its own platform only", "exec-wrapper", "linux/arm64",
			map[string]string{"self": "sha256:bb22"}, []store.AttestationHash{pin}, store.AttestationManaged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows := append(append([]store.AttestationHash{}, boot...), tc.added...)
			payload := attestationPayload{Managed: true, Platform: tc.platform, Hashes: tc.hashes}
			if got := verifyAttestation(payload, tc.harness, rows); got != tc.want {
				t.Errorf("verifyAttestation = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCheckinManagedWithoutRow pins the same rule over HTTP under
// governance.minAttestation=managed. A python-sdk check-in of a managed
// install for which nothing is registered gets a session, and the session,
// its token and its one session.start record say managed. A user-mode
// install is refused with the sentence that names the install that also
// serves an agent without hooks, and a self row that somebody registers
// refuses another binary.
func TestCheckinManagedWithoutRow(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) {
		c.Governance.MinAttestation = config.AttestationManaged
	})
	user := seedIdentity(t, app)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	ctx := context.Background()

	checkin := func(managed bool) (int, map[string]any) {
		return postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token": idToken,
			"harness":  map[string]string{"name": "python-sdk", "version": "0.4.0"},
			"attestation": map[string]any{
				"managed": managed, "platform": "linux/amd64",
				"hashes": map[string]string{"self": "sha256:aa11bb"},
			},
		})
	}
	refused := func(name string, code int, body map[string]any, level, step string) {
		t.Helper()
		want := `attestation level "` + level + `" is below the required level "managed". ` + step
		if code != http.StatusForbidden || body["error"] != want {
			t.Errorf("%s = %d %v, want 403 %q", name, code, body, want)
		}
	}

	code, body := checkin(false)
	refused("user-mode check-in", code, body, "advisory", hooklessInstallStep)

	code, body = checkin(true)
	if code != http.StatusOK || body["attestation"] != "managed" {
		t.Fatalf("managed check-in without a row = %d %v, want 200 managed", code, body)
	}
	claims, err := app.tokens.Verify(body["session_token"].(string))
	if err != nil || claims.Attestation != "managed" {
		t.Errorf("token claims = %+v, %v, want managed", claims, err)
	}
	sessions, err := app.store.Sessions().ListByUser(ctx, user.ID)
	if err != nil || len(sessions) != 1 || sessions[0].AttestationLevel != store.AttestationManaged {
		t.Fatalf("sessions = %+v %v, want the one managed session", sessions, err)
	}
	starts := matching(t, app, "straza.identity.updated", func(d map[string]any) bool {
		return d["action"] == "session.start" && d["user"] == user.ID
	})
	if len(starts) != 1 || starts[0]["attestation"] != "managed" || starts[0]["harness"] != "python-sdk" ||
		starts[0]["session"] != sessions[0].ID {
		t.Errorf("session.start records = %v, want one that says managed for python-sdk", starts)
	}

	if _, err := app.store.AttestationHashes().Create(ctx, store.AttestationHash{
		Artifact: "self", Harness: "python-sdk", Hash: "sha256:cc33dd",
	}); err != nil {
		t.Fatal(err)
	}
	code, body = checkin(true)
	refused("managed check-in of another binary", code, body, "none", fmt.Sprintf(changedFileStep, "claude-code"))
}

// TestHumanClientManagedClaimStaysOffTheDataPlane pins over HTTP on the
// enterprise profile that a browser cannot claim a managed install. The human
// clients pass the check-in below the minimum, and the level in the token is
// all that keeps them off the gateway, so a check-in under their names never
// rates managed, with no row that applies and with one that matches.
func TestHumanClientManagedClaimStaysOffTheDataPlane(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) {
		c.Profile = config.ProfileEnterprise
		c.Governance.MinAttestation = config.AttestationManaged
	})
	kim := seedIdentity(t, app)
	idToken := signInToken(t, app, kim, authn.LoginFacts{AuthTime: time.Now()})

	refusedAtGateway := func(harness, rows string, hashes map[string]string, want string) {
		t.Helper()
		code, body := postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token":    idToken,
			"harness":     map[string]string{"name": harness, "version": "dev"},
			"attestation": map[string]any{"managed": true, "platform": "linux/amd64", "hashes": hashes},
		})
		if code != http.StatusOK || body["attestation"] != want {
			t.Fatalf("%s check-in with %s = %d %v, want 200 %s", harness, rows, code, body, want)
		}
		status, _, raw := mcpCall(t, base, body["session_token"].(string), "tools/list", nil)
		if status != http.StatusForbidden || !strings.Contains(string(raw), `attestation level`) {
			t.Errorf("gateway with the %s token and %s = %d %s, want 403 that names the attestation level", harness, rows, status, raw)
		}
	}
	measured := map[string]string{"self": "sha256:aa11bb"}
	for _, harness := range []string{"console", "self-service"} {
		refusedAtGateway(harness, "no row", measured, "advisory")
		refusedAtGateway(harness, "no measurement", map[string]string{}, "none")
	}
	if _, err := app.store.AttestationHashes().Create(context.Background(), store.AttestationHash{
		Artifact: "self", Hash: measured["self"]}); err != nil {
		t.Fatal(err)
	}
	for _, harness := range []string{"console", "self-service"} {
		refusedAtGateway(harness, "a row that matches", measured, "advisory")
	}
}

// TestRetiringTheLastHashRefuses pins over the API that a retired hash never
// lets a client in. Under governance.minAttestation=managed, a client with the
// published hooks of a harness gets a session until the last hooks row of
// that harness is retired. From then on it is advisory and refused, as it is
// on a platform that never had a row, and neither a row for its binary nor a
// start of strazad lets it in again. A person who registers the hash does. A
// harness without published hooks still gets its session.
func TestRetiringTheLastHashRefuses(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) {
		c.Governance.MinAttestation = config.AttestationManaged
	})
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")

	checkin := func(harness, platform string, hashes map[string]string) (int, map[string]any) {
		return postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token":    idToken,
			"harness":     map[string]string{"name": harness, "version": "1.0"},
			"attestation": map[string]any{"managed": true, "platform": platform, "hashes": hashes},
		})
	}
	refused := func(name string, code int, body map[string]any) {
		t.Helper()
		want := `attestation level "advisory" is below the required level "managed". ` + missingHooksRowStep
		if code != http.StatusForbidden || body["error"] != want {
			t.Errorf("%s = %d %v, want 403 %q", name, code, body, want)
		}
	}
	started := func(name string, code int, body map[string]any) {
		t.Helper()
		if code != http.StatusOK || body["attestation"] != "managed" {
			t.Errorf("%s = %d %v, want 200 managed", name, code, body)
		}
	}

	var rows []attestationHashPayload
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/attestation-hashes", idToken, nil, &rows); code != http.StatusOK {
		t.Fatalf("list = %d", code)
	}
	for _, harness := range harnessCfgHarnesses {
		t.Run(harness, func(t *testing.T) {
			hashes := map[string]string{"self": "sha256:aa11bb"}
			for _, row := range rows {
				if row.Harness == harness && row.Platform == "linux/amd64" {
					hashes[row.Artifact] = row.Hash
				}
			}
			if hashes["hooks."+harness] == "" {
				t.Fatalf("boot registered no hooks of %s for linux/amd64", harness)
			}
			code, body := checkin(harness, "linux/amd64", hashes)
			started("check-in before the retirement", code, body)
			code, body = checkin(harness, "linux/riscv64", hashes)
			refused("check-in on a platform without a row", code, body)

			for _, row := range rows {
				if row.Harness != harness {
					continue
				}
				if code := adminReq(t, http.MethodDelete, base+"/v1/admin/attestation-hashes/"+row.ID, idToken, nil, nil); code != http.StatusOK {
					t.Fatalf("retire %s %s = %d", row.Artifact, row.Platform, code)
				}
			}
			code, body = checkin(harness, "linux/amd64", hashes)
			refused("check-in after the last row was retired", code, body)

			if code := adminReq(t, http.MethodPost, base+"/v1/admin/attestation-hashes", idToken, map[string]string{
				"artifact": "self", "harness": harness, "hash": "sha256:aa11bb"}, nil); code != http.StatusCreated {
				t.Fatalf("register the binary of %s = %d", harness, code)
			}
			code, body = checkin(harness, "linux/amd64", hashes)
			refused("check-in with a row for its binary alone", code, body)
		})
	}
	for _, harness := range []string{"exec-wrapper", "python-sdk", "claude-cod"} {
		code, body := checkin(harness, "linux/amd64", map[string]string{"self": "sha256:aa11bb"})
		started("check-in of "+harness+" beside the retired rows", code, body)
	}

	// What a start of strazad runs.
	if err := app.buildHarnessConfigs(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, harness := range harnessCfgHarnesses {
		hashes := map[string]string{"self": "sha256:aa11bb"}
		for _, row := range rows {
			if row.Harness == harness && row.Platform == "linux/amd64" {
				hashes[row.Artifact] = row.Hash
			}
		}
		code, body := checkin(harness, "linux/amd64", hashes)
		refused("check-in of "+harness+" after a start of strazad", code, body)
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/attestation-hashes", idToken, map[string]string{
			"artifact": "hooks." + harness, "harness": harness, "platform": "linux/amd64", "hash": hashes["hooks."+harness]}, nil); code != http.StatusCreated {
			t.Fatalf("register the hooks of %s = %d", harness, code)
		}
		code, body = checkin(harness, "linux/amd64", hashes)
		started("check-in of "+harness+" after a person registered its hash", code, body)
	}
}

// TestAttestationStep pins the next step a refused check-in names. A harness
// without an installer is sent to the install that also serves it, a managed
// claim that lacks only the row of its hooks is told so, and one with a
// changed or a missing file too. Every other check-in names the managed
// install of its own harness.
func TestAttestationStep(t *testing.T) {
	t.Parallel()
	const (
		hookless = "An administrator installs the Straza package for this system, then runs `straza install --managed --server <server-url> claude-code` " +
			"with sudo, or as an administrator on Windows. This managed configuration also serves agents that run no hooks."
		noRow = "This install is managed, but strazad holds no hash of its hook configuration for this system. " +
			"An administrator registers the hash with `strazactl attestation add`, or restarts strazad, which registers " +
			"the hashes of its own release for amd64 and arm64 unless an administrator retired them."
		changed = "This install is managed, but one of its files is missing or does not match the hash registered for it. " +
			"An administrator puts the registered files back with the Straza package and `straza install --managed --server <server-url> "
		orAdd    = "`, or registers the new hash with `strazactl attestation add`."
		install  = "An administrator installs the Straza package for this system, then runs `straza install --managed --server <server-url> "
		withSudo = "` with sudo, or as an administrator on Windows."
	)
	for _, tc := range []struct {
		name, harness, level string
		managed              bool
		want                 string
	}{
		{"a user-mode exec-wrapper", "exec-wrapper", store.AttestationAdvisory, false, hookless},
		{"a user-mode python-sdk", "python-sdk", store.AttestationAdvisory, false, hookless},
		{"an unknown name without a measurement", "claude-cod", store.AttestationNone, false, hookless},
		{"a pinned exec-wrapper with another binary", "exec-wrapper", store.AttestationNone, true, changed + "claude-code" + orAdd},
		{"a user-mode claude-code", "claude-code", store.AttestationAdvisory, false, install + "claude-code" + withSudo},
		{"a user-mode codex", "codex", store.AttestationAdvisory, false, install + "codex" + withSudo},
		{"a user-mode gemini", "gemini", store.AttestationAdvisory, false, install + "gemini" + withSudo},
		{"a claude-code with changed hooks", "claude-code", store.AttestationNone, true, changed + "claude-code" + orAdd},
		{"a codex with changed hooks", "codex", store.AttestationNone, true, changed + "codex" + orAdd},
		{"a gemini with changed hooks", "gemini", store.AttestationNone, true, changed + "gemini" + orAdd},
		{"a claude-code without a measurement", "claude-code", store.AttestationNone, false, install + "claude-code" + withSudo},
		{"a managed claude-code without a row", "claude-code", store.AttestationAdvisory, true, noRow},
		{"a managed codex without a row", "codex", store.AttestationAdvisory, true, noRow},
		{"a managed gemini without a row", "gemini", store.AttestationAdvisory, true, noRow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attestationStep(tc.harness, tc.level, tc.managed); got != tc.want {
				t.Errorf("attestationStep = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRefreshRefusalIgnoresTheClaim pins that the refusal of a refresh does
// not read the managed claim of the refresh body, because the level comes
// from the session row and the body proves nothing about it.
func TestRefreshRefusalIgnoresTheClaim(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	_ = seedIdentity(t, app)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	attestation := map[string]any{"managed": false, "platform": "linux/amd64", "hashes": map[string]string{"self": "sha256:aa11bb"}}
	harness := map[string]string{"name": "claude-code", "version": "2.1.0"}
	code, body := postJSON(t, base+"/v1/checkin", map[string]any{"id_token": idToken, "harness": harness, "attestation": attestation})
	if code != http.StatusOK || body["attestation"] != "advisory" {
		t.Fatalf("check-in = %d %v, want 200 advisory", code, body)
	}

	app.cfg.Governance.MinAttestation = config.AttestationManaged
	attestation["managed"] = true
	code, refresh := postJSON(t, base+"/v1/checkin", map[string]any{
		"session_token": body["session_token"], "harness": harness, "attestation": attestation})
	want := `attestation level "advisory" is below the required level "managed". ` + fmt.Sprintf(managedInstallStep, "claude-code")
	if code != http.StatusForbidden || refresh["error"] != want {
		t.Errorf("refresh = %d %v, want 403 %q", code, refresh, want)
	}
}
