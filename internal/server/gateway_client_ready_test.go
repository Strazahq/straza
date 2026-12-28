package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestAnAgentWithoutAClientTokenAsksNobody pins the gated call of an agent
// that runs on its own token from Entra. While this server knows by itself
// that it can ask for none, because no key signs or the agent has no Entra
// agent identity, nobody is asked, Entra included, and each call leaves one
// deny record. Then a person is asked, and Entra after them. An approval
// stays unused while no key signs, and runs the call once one does.
func TestAnAgentWithoutAClientTokenAsksNobody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	idp := startEntraIdP(t)
	app, base, _ := testAppCounting(t, withEntraProvider(idp), func(c *config.Config) { c.Approval.GatewayHoldSeconds = 1 })
	seedGatewayUser(t, app, "alice", "dev")
	boss := seedGatewayUser(t, app, "boss", "bosses")
	sam := seedAgent(t, app, "sam", "alice", "dev")
	installCCAppOn(t, app, startGatewayUpstream(t), "crm", "entra-lab")
	catActivate(t, app, "hold-crm", recheckSet("hold-crm", "dev", askRule("hold", "tools: [mcp.call]\n      apps: [crm]", "approve", "roles: [bosses]")))
	requests := func() []store.Approval {
		t.Helper()
		rows, err := app.store.Approvals().PageByState(ctx, "", sam.ID, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	refused := func(when, want string, records, open int) {
		t.Helper()
		tok := agentSessionToken(t, app, base, "sam")
		if raw := echoCall(t, base, tok, "crm"); !strings.Contains(raw, "Straza: the call was not sent to the MCP server crm: agent sam could not get a crm token. "+want) {
			t.Fatalf("%s the call answered %s\nwant %q", when, raw, want)
		}
		awaitMCPRecords(t, app, records, func(d map[string]any) bool {
			reason, _ := d["reason"].(string)
			return d["user"] == sam.ID && d["effect"] == "deny" && strings.Contains(reason, want)
		})
		if rows := requests(); len(rows) != open || open == 1 && rows[0].ConsumedAt != nil {
			t.Fatalf("%s there are the requests %+v, want %d, unused", when, rows, open)
		}
		if got := idp.asked(); len(got) != 0 {
			t.Fatalf("%s Entra was asked for %v", when, got)
		}
	}
	refused("without an agent identity", "The agent has no Entra agent identity on its Straza record.", 1, 0)
	id := entraJoe
	if _, err := app.store.Users().UpdateFields(ctx, sam.ID, store.UserFields{EntraAgentID: &id}, nil); err != nil {
		t.Fatal(err)
	}
	const noKey = "This Straza deployment has no client assertion key that signs"
	refused("without a key that signs", noKey, 1, 0)

	sign := func() string {
		t.Helper()
		key, err := app.assertionKeys.Stage(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.assertionKeys.Promote(ctx, time.Now().Add(2*authn.KeyReloadInterval), key.KID); err != nil {
			t.Fatal(err)
		}
		cert, err := app.assertionKeys.Certificate(ctx, time.Now(), key.KID)
		if err != nil {
			t.Fatal(err)
		}
		idp.upload(t, cert)
		return key.KID
	}
	kid := sign()
	tok := agentSessionToken(t, app, base, "sam")
	call := func() string {
		t.Helper()
		status, _, raw := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "crm__echo", "arguments": map[string]any{"text": "hi", "_straza_justification": "release"}})
		if status != http.StatusOK {
			t.Fatalf("the call answered %d %s", status, raw)
		}
		return string(raw)
	}
	if raw := call(); len(requests()) != 1 || len(idp.asked()) != 0 {
		t.Fatalf("with a key the call answered %s, with %d requests, and Entra was asked for %v, want one request and no question to Entra", raw, len(requests()), idp.asked())
	}
	if _, err := app.approval.Decide(ctx, requests()[0].ID, "approved", boss.ID, "console", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.assertionKeys.Retire(ctx, time.Now(), kid); err != nil {
		t.Fatal(err)
	}
	refused("with the key retired after the approval", noKey, 2, 1)
	sign()
	if raw := call(); !strings.Contains(raw, "echo: hi") || requests()[0].ConsumedAt == nil || len(idp.asked()) != 1 {
		t.Errorf("after the approval the call answered %s, used at %v, and Entra was asked for %v", raw, requests()[0].ConsumedAt, idp.asked())
	}
}
