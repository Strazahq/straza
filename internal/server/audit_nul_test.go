package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// holdsNUL reports whether a decoded JSON value holds a NUL character in a
// key or a string, which is what a real \u0000 escape decodes to.
func holdsNUL(v any) bool {
	switch t := v.(type) {
	case string:
		return strings.ContainsRune(t, 0)
	case map[string]any:
		for k, e := range t {
			if strings.ContainsRune(k, 0) || holdsNUL(e) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if holdsNUL(e) {
				return true
			}
		}
	}
	return false
}

// chainedNULRecord waits for the chain record whose data.command is
// command and answers its data, after it checked that the stored ce parses
// and holds no real NUL escape.
func chainedNULRecord(t *testing.T, app *App, command string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
		recs, _ := app.store.Audit().List(context.Background(), 0, 1000)
		for _, rec := range recs {
			var ce map[string]any
			if err := json.Unmarshal([]byte(rec.CE), &ce); err != nil {
				t.Fatalf("chained record %.300s does not parse: %v", rec.CE, err)
			}
			if holdsNUL(ce) {
				t.Fatalf("chained record %.300s still holds a NUL escape", rec.CE)
			}
			if data, _ := ce["data"].(map[string]any); data["command"] == command {
				return data
			}
		}
	}
	t.Fatalf("the record of %q never reached the chain", command)
	return nil
}

// TestAuditBatchSpellsNULsAsText pins that a record uploaded with a NUL in
// a key and in a value reaches the chain with each NUL spelled as the text
// \u0000, so the stored ce parses and Postgres can cast it.
func TestAuditBatchSpellsNULsAsText(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedIdentity(t, app)
	token, _ := checkinToken(t, app, base)
	batch := map[string]any{"events": []map[string]any{{
		"type": "straza.audit.tool",
		"data": map[string]any{"event": "tool.pre", "tool": "shell.exec", "command": "batch\x00ls", "k\x00ey": []any{map[string]any{"v": "\x00\x00"}}},
	}}}
	if code, resp := postJSONAuth(t, base+"/v1/audit/batch", token, batch); code != http.StatusOK || resp["accepted"] != float64(1) {
		t.Fatalf("batch = %d %v, want 200 with the record accepted", code, resp)
	}
	data := chainedNULRecord(t, app, `batch\u0000ls`)
	nested, _ := data[`k\u0000ey`].([]any)
	if len(nested) != 1 || nested[0].(map[string]any)["v"] != `\u0000\u0000` {
		t.Fatalf("data = %v, want the key and the nested value spelled with the text \\u0000", data)
	}
}

// TestDecideSpellsNULsAsText pins that a decision whose command, paths,
// workspace, agentType and agentId hold a NUL is recorded with each NUL
// spelled as the text \u0000, so the stored ce parses and Postgres can
// cast it.
func TestDecideSpellsNULsAsText(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedIdentity(t, app)
	token, _ := checkinToken(t, app, base)
	code, dec := postJSONAuth(t, base+"/v1/decide", token, map[string]any{
		"event": map[string]any{
			"kind": "tool.pre", "tool": "shell.exec", "command": "decide\x00ls",
			"paths": []string{"/w/\x00"}, "workspace": "/w\x00",
		},
		"agentType": "r\x00", "agentId": "a\x00",
	})
	if code != http.StatusOK || dec["effect"] == nil {
		t.Fatalf("decide = %d %v, want its decision", code, dec)
	}
	data := chainedNULRecord(t, app, `decide\u0000ls`)
	paths, _ := data["paths"].([]any)
	if len(paths) != 1 || paths[0] != `/w/\u0000` || data["workspace"] != `/w\u0000` ||
		data["agentType"] != `r\u0000` || data["agentId"] != `a\u0000` {
		t.Fatalf("data = %v, want every field spelled with the text \\u0000", data)
	}
}
