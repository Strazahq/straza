package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestDecideEnforcesAttestationMinimum pins that /v1/decide refuses a token
// below governance.minAttestation the way the gateway does, so the check-in
// exemption of the human clients is no decide bypass: the answer is an
// audited deny, and a managed kit session still gets policy's answer.
func TestDecideEnforcesAttestationMinimum(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) {
		c.Governance.MinAttestation = config.AttestationManaged
	})
	kim := seedIdentity(t, app)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	checkin := func(harness string, managed bool, hashes map[string]string) (string, string) {
		t.Helper()
		code, body := postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token": idToken,
			"harness":  map[string]string{"name": harness, "version": "2.1.0"},
			"attestation": map[string]any{
				"managed": managed, "platform": "linux/amd64", "hashes": hashes,
			},
		})
		if code != http.StatusOK {
			t.Fatalf("%s checkin = %d %v", harness, code, body)
		}
		return body["session_token"].(string), body["session_id"].(string)
	}
	event := map[string]any{"kind": "tool.pre", "tool": "shell.exec", "command": "ls"}

	// The console is exempt at check-in and holds a token below the minimum.
	consoleTok, consoleSes := checkin("console", false, map[string]string{"self": "sha256:aa11"})
	code, dec := decide(t, base, consoleTok, event)
	if code != http.StatusOK || dec["effect"] != "deny" || dec["ruleId"] != "attestation" {
		t.Fatalf("console decide = %d %v, want an attestation deny", code, dec)
	}
	reason, _ := dec["reason"].(string)
	for _, want := range []string{`"advisory"`, `"managed"`, "`straza install --managed --server <server-url> claude-code`", "Straza package"} {
		if !strings.Contains(reason, want) {
			t.Errorf("deny reason %q must say %s", reason, want)
		}
	}

	// The chain shows the refusal once, for this session and person.
	deadline := time.Now().Add(15 * time.Second)
	var refusals int
	for time.Now().Before(deadline) {
		pending, _ := app.store.Outbox().ListUnpublished(context.Background(), 200)
		refusals = 0
		for _, e := range pending {
			if e.Subject == "straza.audit.tool" && strings.Contains(e.CE, `"ruleId":"attestation"`) {
				refusals++
				for _, want := range []string{`"session":"` + consoleSes + `"`, `"user":"` + kim.ID + `"`, `"effect":"deny"`, `"reason":"Straza: attestation level`} {
					if !strings.Contains(e.CE, want) {
						t.Errorf("audit record %s must carry %s", e.CE, want)
					}
				}
			}
		}
		if refusals >= 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if refusals != 1 {
		t.Fatalf("attestation refusals audited = %d, want exactly 1", refusals)
	}

	// A managed kit session is at the minimum and gets policy's answer.
	ctx := context.Background()
	for artifact, h := range map[string]string{"self": "sha256:aa11", "hooks.claude-code": "sha256:cc33"} {
		row := store.AttestationHash{Artifact: artifact, Hash: h, Platform: "linux/amd64"}
		if artifact != "self" {
			row.Harness = "claude-code"
		}
		if _, err := app.store.AttestationHashes().Create(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	kitTok, _ := checkin("claude-code", true, map[string]string{"self": "sha256:aa11", "hooks.claude-code": "sha256:cc33"})
	if code, dec := decide(t, base, kitTok, event); code != http.StatusOK || dec["ruleId"] == "attestation" {
		t.Fatalf("managed kit decide = %d %v, want policy's answer", code, dec)
	}
}

// TestAttestationRefusalNamesTheHarness pins the whole sentence of a token
// below the minimum, at /v1/decide and at the gateway. It names the harness of
// the session without its version, and a harness that the managed install has
// no form for reads the step that its check-in reads. A name that Straza does
// not know is never repeated.
func TestAttestationRefusalNamesTheHarness(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	_ = seedIdentity(t, app)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	const (
		opens    = `Straza: attestation level "advisory" is below the required level "managed". `
		install  = "An administrator installs the Straza package for this system, then runs `straza install --managed --server <server-url> "
		withSudo = "` with sudo, or as an administrator on Windows."
		hookless = install + "claude-code" + withSudo + " This managed configuration also serves agents that run no hooks."
	)
	rows := []struct{ name, harness, version, step string }{
		{"claude-code", "claude-code", "2.1.0", install + "claude-code" + withSudo},
		{"codex", "codex", "0.146.0", install + "codex" + withSudo},
		{"gemini", "gemini", "v0.50", install + "gemini" + withSudo},
		{"a harness without a version", "codex", "", install + "codex" + withSudo},
		{"a version with a slash", "codex", "0.146.0/beta", install + "codex" + withSudo},
		{"exec-wrapper", "exec-wrapper", "1.0", hookless},
		{"python-sdk", "python-sdk", "0.1", hookless},
		{"the console", "console", "dev", hookless},
		{"a name Straza does not know", "claude-cod", "2.1.0", hookless},
	}
	tokens := make([]string, len(rows))
	for i, row := range rows {
		code, body := postJSON(t, base+"/v1/checkin", map[string]any{
			"id_token":    idToken,
			"harness":     map[string]string{"name": row.harness, "version": row.version},
			"attestation": map[string]any{"managed": false, "hashes": map[string]string{"self": "sha256:aa11"}},
		})
		if code != http.StatusOK {
			t.Fatalf("%s: check-in = %d %v", row.name, code, body)
		}
		tokens[i], _ = body["session_token"].(string)
	}
	app.cfg.Governance.MinAttestation = config.AttestationManaged

	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			code, dec := decide(t, base, tokens[i], map[string]any{"kind": "tool.pre", "tool": "shell.exec", "command": "ls"})
			if code != http.StatusOK || dec["effect"] != "deny" || dec["ruleId"] != "attestation" || dec["reason"] != opens+row.step {
				t.Errorf("decide = %d %v, want an attestation deny with the reason\n%s", code, dec, opens+row.step)
			}
			code, gw := postJSONAuth(t, base+"/mcp", tokens[i], map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
			if code != http.StatusForbidden || gw["error"] != opens+row.step {
				t.Errorf("gateway = %d %v, want 403 and\n%s", code, gw, opens+row.step)
			}
		})
	}
}
