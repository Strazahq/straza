package server

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/snapshot"
	"github.com/strazahq/straza/internal/store"
)

// activateWithNames makes a snapshot of the active documents with the table
// names the active one, as another release of strazad left it.
func activateWithNames(t *testing.T, app *App, names policy.ToolNames) string {
	t.Helper()
	ctx := context.Background()
	other := snapshot.New(app.store, app.snapKeys, nil, policy.EffectAllow, 900, nil)
	other.ServeToolNames(names)
	if err := other.Load(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := other.Build(ctx, other.Current().ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.Snapshots().ReplaceActive(ctx, store.Snapshot{ID: b.ID, SignerKeyID: b.SignerKeyID, Blob: b.Blob}, b.Base, nil); err != nil {
		t.Fatal(err)
	}
	return b.ID
}

// tornSnapshots is a store that cannot replace the active snapshot.
type tornSnapshots struct{ store.Store }

type tornSnapshotRepo struct{ store.SnapshotRepo }

func (tornSnapshots) Close() error { return nil }

func (s tornSnapshots) Snapshots() store.SnapshotRepo { return tornSnapshotRepo{s.Store.Snapshots()} }

func (tornSnapshotRepo) ReplaceActive(context.Context, store.Snapshot, string, []store.OutboxEvent) error {
	return errors.New("the disk is full")
}

// bootAgain builds a second strazad on app's store and key, wrapped by wrap,
// and answers it with its log. It serves nothing and stops with the test.
func bootAgain(t *testing.T, app *App, st store.Store) (*App, *syncBuffer) {
	t.Helper()
	cfg := app.cfg
	cfg.DataDir, cfg.Server.Listen = eventstest.Dir(t), "127.0.0.1:0"
	cfg.Secrets.KEKFile = app.cfg.KEKFile()
	log, logs := captureLogger()
	ctx, cancel := context.WithCancel(context.Background())
	b, err := build(ctx, cfg, log, st)
	if err != nil {
		cancel()
		t.Fatalf("the second boot failed: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		b.close()
	})
	return b, logs
}

// namesEvents answers the policy.updated events of the strazad source in
// app's outbox and every re-seal record there.
func namesEvents(t *testing.T, app *App, source string) (updated, records []recordedEvent) {
	t.Helper()
	rows, err := app.store.Outbox().ListRecent(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		var ce struct {
			Source string         `json:"source"`
			Data   map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(row.CE), &ce); err != nil {
			t.Fatal(err)
		}
		ev := recordedEvent{subject: row.Subject, source: ce.Source, data: ce.Data, raw: row.CE}
		switch {
		case row.Subject == "straza.policy.updated" && ce.Source == source:
			updated = append(updated, ev)
		case row.Subject == "straza.audit.admin" && ce.Data["action"] == "policies.tool-names":
			records = append(records, ev)
		}
	}
	return updated, records
}

// TestBootSealsItsToolNames pins what a strazad does that starts on a
// snapshot another release sealed: it makes one new snapshot with its own
// table, says so in one straza.policy.updated and one straza.audit.admin
// record with no actor, both snapshot ids and at most 50 names with a count
// of the rest, and a strazad that starts after it writes nothing.
func TestBootSealsItsToolNames(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	ctx := context.Background()
	mine, err := agentguard.ServedToolNames()
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, table := range mine {
		total += len(table.Kinds)
	}
	if first := app.snapshots.Current().ID; first == "" {
		t.Fatal("the first boot left no snapshot")
	}
	if _, records := namesEvents(t, app, ""); len(records) != 0 {
		t.Fatalf("the first boot of an empty store wrote %v, want no re-seal", records)
	}

	// A snapshot with one name less, one more and one with another kind.
	few := maps.Clone(mine)
	codex := policy.HarnessToolNames{Kinds: maps.Clone(mine["codex"].Kinds), Inputs: maps.Clone(mine["codex"].Inputs)}
	delete(codex.Kinds, "webrun")
	delete(codex.Inputs, "webrun")
	codex.Kinds["Bash"], codex.Kinds["retired"] = policy.ToolFileRead, policy.ToolFileRead
	few["codex"] = codex

	rows := []struct {
		name  string
		names policy.ToolNames
		check func(t *testing.T, data map[string]any)
	}{
		{"a table that differs in three names", few, func(t *testing.T, data map[string]any) {
			if fmt.Sprint(data["added"], data["changed"], data["removed"]) != "[codex/webrun] [codex/Bash] [codex/retired]" || data["more"] != nil {
				t.Errorf("record %v, want webrun added, Bash changed and retired removed", data)
			}
		}},
		{"no table, as a release before it left it", nil, func(t *testing.T, data map[string]any) {
			added, _ := data["added"].([]any)
			if len(added) != 50 || added[0] != "claude-code/Agent" || data["more"] != float64(total-50) || data["changed"] != nil || data["removed"] != nil {
				t.Errorf("record names %d of %d with more %v, want the first 50 in order and a count of the rest", len(added), total, data["more"])
			}
		}},
	}
	seen, fields := 0, map[string]any{}
	for _, row := range rows {
		old := activateWithNames(t, app, row.names)
		b, logs := bootAgain(t, app, keptStore{app.store})
		act, err := app.store.Snapshots().GetActive(ctx)
		if err != nil || act.ID == old || b.snapshots.Current().ID != act.ID {
			t.Fatalf("%s: active %q (%v), served %q, want one new snapshot", row.name, act.ID, err, b.snapshots.Current().ID)
		}
		_, open, err := policy.OpenSnapshot(act.Blob, act.ID, func(kid string) (ed25519.PublicKey, bool) { return b.snapKeys.Public(ctx, kid) })
		if err != nil || !reflect.DeepEqual(open.ToolNames, mine) {
			t.Errorf("%s: the active snapshot carries another table than this strazad's (%v)", row.name, err)
		}
		updated, records := namesEvents(t, app, b.instance)
		if seen++; len(updated) != 1 || updated[0].data["snapshot"] != act.ID || len(records) != seen {
			t.Fatalf("%s: policy events %+v and %d records, want one new one of each from this strazad", row.name, updated, len(records))
		}
		data := records[slices.IndexFunc(records, func(r recordedEvent) bool { return r.source == b.instance })].data
		noActorIn(t, data)
		if data["snapshot"] != act.ID || data["previousSnapshot"] != old {
			t.Errorf("%s: record %v, want the snapshot %s in the place of %s", row.name, data, act.ID, old)
		}
		row.check(t, data)
		maps.Copy(fields, data)
		if strings.Contains(logs.String(), "could not store its table") {
			t.Errorf("%s: a boot that stored its table logged a failure:\n%s", row.name, logs.String())
		}
		c, _ := bootAgain(t, app, keptStore{app.store})
		if again, after := namesEvents(t, app, c.instance); c.snapshots.Current().ID != act.ID || len(again) != 0 || len(after) != seen {
			t.Errorf("%s: the next boot serves %q and left %d records, want the same snapshot and no new record", row.name, c.snapshots.Current().ID, len(after))
		}
	}
	if got, want := fieldNames(fields), exampleFields(t, "valid-audit-admin-policies-tool-names.json"); got != want {
		t.Errorf("the records carry the fields %s, the example of spec/events %s", got, want)
	}
}

// TestBootKeepsTheTableItCannotStore pins a re-seal the database refuses:
// strazad starts, serves the snapshot that was active, writes no event and
// says so in one Warn line, word for word.
func TestBootKeepsTheTableItCannotStore(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	old := activateWithNames(t, app, nil)
	b, logs := bootAgain(t, app, tornSnapshots{app.store})
	if got := b.snapshots.Current().ID; got != old {
		t.Errorf("serves %q, want the snapshot %q that was active", got, old)
	}
	if updated, records := namesEvents(t, app, b.instance); len(updated) != 0 || len(records) != 0 {
		t.Errorf("%d policy events and %d records, want none", len(updated), len(records))
	}
	var lines []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "tool names") {
			lines = append(lines, line)
		}
	}
	const want = "strazad could not store its table of harness tool names, so clients keep the table they have until the next publish or restart."
	if len(lines) != 1 || !strings.Contains(lines[0], `level=WARN msg="`+want+`"`) || !strings.Contains(lines[0], "the disk is full") {
		t.Errorf("log lines %q, want one Warn %q with the cause", lines, want)
	}
}

// TestSetThatNamesAServedToolKeepsWorking pins the upgrade of a set that
// allowed a tool by name before Straza classified it: it still validates,
// takes an unrelated edit and activates again, and still decides the call
// as an older client and as this release's client send it. A new set may
// not allow the name, and is told the kind to use, and a rule on that kind
// allows it.
func TestSetThatNamesAServedToolKeepsWorking(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	tok, _ := checkinToken(t, app, base)
	kinds := map[string]string{"collaborationspawn_agent": "task.spawn", "webrun": "net.fetch", "write_stdin": "shell.exec",
		"list_mcp_resources": "file.read", "read_mcp_resource": "file.read"}
	names := slices.Sorted(maps.Keys(kinds))
	set := func(name, reason string) string {
		return "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: { name: " + name + " }\nspec:\n  match: { roles: [dev] }\n  rules:\n" +
			"    - id: codex-tools\n      tools: [other]\n      toolNames: { allow: [" + strings.Join(names, ", ") + "] }\n" +
			"    - id: no-curl\n      tools: [shell.exec]\n      command: { denyPatterns: [\"curl *\"] }\n      effect: deny\n      reason: \"" + reason + "\"\n"
	}
	// The set was published before the names had a kind.
	activateTexts(t, app, map[string]string{"codex-builtins": set("codex-builtins", "no curl")})
	if err := app.converge(context.Background()); err != nil {
		t.Fatal(err)
	}
	app.configMu.Lock()
	app.policyMark = store.PolicyMark{} // the next run settles the set's row, as a boot does
	app.configMu.Unlock()
	convert(t, app)
	token, _ := checkinToken(t, app, base)
	decides := func(when, command, wantEffect, wantRule string) {
		t.Helper()
		for _, name := range names {
			event := map[string]any{"kind": "tool.pre", "tool": kinds[name]}
			if name == "write_stdin" {
				event["command"] = command
			}
			for sent, body := range map[string]map[string]any{
				"an older client":        {"event": map[string]any{"kind": "tool.pre", "tool": "other", "toolName": name, "args": map[string]any{"chars": command}}},
				"a client with the name": {"event": event, "nativeTool": name},
			} {
				effect, rule := "allow", "codex-tools"
				if name == "write_stdin" && sent == "a client with the name" {
					effect, rule = wantEffect, wantRule
				}
				code, dec := postJSONAuth(t, base+"/v1/decide", token, body)
				if code != http.StatusOK || dec["effect"] != effect || dec["ruleId"] != rule {
					t.Errorf("%s, %s from %s: %d %v, want %s by %s", when, name, sent, code, dec, effect, rule)
				}
			}
		}
	}
	decides("before the edit", "ls", "allow", "codex-tools")
	decides("before the edit", "curl x", "deny", "no-curl")

	var res map[string]any
	edited := set("codex-builtins", "curl is off")
	if code := yamlReq(t, http.MethodPost, base+"/v1/admin/policies/validate", tok, edited, &res); code != http.StatusOK {
		t.Fatalf("validate the edited set = %d (%v), want 200", code, res)
	}
	applyPolicyYAML(t, base, tok, edited, http.StatusOK)
	if code := adminReq(t, "POST", base+"/v1/admin/policies/codex-builtins/activate", tok, map[string]string{"status": "active"}, &res); code != http.StatusOK {
		t.Fatalf("activate the edited set = %d (%v), want 200", code, res)
	}
	token, _ = checkinToken(t, app, base)
	decides("after the edit", "ls", "allow", "codex-tools")
	decides("after the edit", "curl x", "deny", "no-curl")

	if code := yamlReq(t, http.MethodPost, base+"/v1/admin/policies/validate", tok, set("a-new-set", "no curl"), &res); code != http.StatusBadRequest {
		t.Fatalf("validate a new set that allows the names = %d (%v), want 400", code, res)
	}
	for _, name := range names {
		if want := fmt.Sprintf("toolNames.allow names %s, which Straza already classifies as %s. Allow it with a %s rule", name, kinds[name], kinds[name]); !strings.Contains(fmt.Sprint(res["error"]), want) {
			t.Errorf("refusal %v, want it to say %q", res["error"], want)
		}
	}
	byKind := "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: { name: by-kind }\nspec:\n  priority: 900\n  match: { roles: [dev] }\n  rules:\n" +
		"    - id: read-by-kind\n      tools: [file.read]\n      effect: allow\n"
	applyPolicyYAML(t, base, tok, byKind, http.StatusCreated)
	if code := adminReq(t, "POST", base+"/v1/admin/policies/by-kind/activate", tok, map[string]string{"status": "active"}, &res); code != http.StatusOK {
		t.Fatalf("activate a rule on file.read = %d (%v), want 200", code, res)
	}
	token, _ = checkinToken(t, app, base)
	for _, name := range []string{"list_mcp_resources", "read_mcp_resource"} {
		body := map[string]any{"event": map[string]any{"kind": "tool.pre", "tool": "file.read"}, "nativeTool": name}
		if code, dec := postJSONAuth(t, base+"/v1/decide", token, body); code != http.StatusOK || dec["effect"] != "allow" || dec["ruleId"] != "read-by-kind" {
			t.Errorf("%s under a rule on file.read: %d %v, want allow by read-by-kind", name, code, dec)
		}
	}
}

// TestServedNameKeepsTheApprovalKey pins the approval of a renamed tool
// across two clients: write_stdin read from the snapshot's table by a
// client that does not know the name gets the approval key that a client
// with the name compiled in gives the call, and other text gets another, as
// does the same text for another running shell.
func TestServedNameKeepsTheApprovalKey(t *testing.T) {
	t.Parallel()
	adapters, err := agentguard.LoadAdapters()
	if err != nil {
		t.Fatal(err)
	}
	names, err := agentguard.ServedToolNames()
	if err != nil {
		t.Fatal(err)
	}
	codex := adapters["codex"]
	old := *codex
	old.Tools = maps.Clone(codex.Tools)
	old.ToolInputs = maps.Clone(codex.ToolInputs)
	delete(old.Tools, "write_stdin")
	delete(old.ToolInputs, "write_stdin")
	keys := map[string]bool{}
	texts := []string{"deploy\n", "deploy --now\n", "", strings.Repeat("deploy ", 4000)}
	for i := range 2 * len(texts) {
		chars, shell := texts[i/2], 7+i%2
		raw, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": "s1", "cwd": "/w", "tool_name": "write_stdin",
			"tool_input": map[string]any{"session_id": shell, "chars": chars}})
		send := func(a *agentguard.Adapter) localapi.DecideRequest {
			payload, err := agentguard.ParsePayload(raw)
			if err != nil {
				t.Fatal(err)
			}
			n, err := agentguard.Normalize(a, payload)
			if err != nil {
				t.Fatal(err)
			}
			req := localapi.DecideRequest{Harness: localapi.Harness{Name: "codex"}, Event: n.Event, NativeTool: n.NativeTool, ToolInput: n.ToolInput}
			req.Event.NativeTool = n.NativeTool
			return req
		}
		key := func(req localapi.DecideRequest) string {
			if req.ToolInput == nil {
				t.Fatalf("no tool input beside %+v", req.Event)
			}
			return keyOf(t, req.Event, &ToolInput{Text: req.ToolInput.Text, Hash: req.ToolInput.Hash})
		}
		compiled := send(codex)
		served, ok := old.ReadServed(names["codex"], send(&old))
		if !ok {
			t.Fatal("the older client did not read write_stdin from the table")
		}
		want := key(compiled)
		if got := key(served); got != want || keys[want] {
			t.Errorf("chars %.12q for shell %d: key %q, a client with the name compiled in gives %q, want one key for one text and shell", chars, shell, got, want)
		}
		keys[want] = true
	}
}
