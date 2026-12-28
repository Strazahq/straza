package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/config"
)

// typedCall is a call of Codex's write_stdin, which types text into the
// running shell that shell names.
func typedCall(text string, shell int) localCall {
	return shellCall("write_stdin", text, map[string]any{"chars": text, "session_id": shell})
}

// TestHookTypedTextBindsItsShell pins the hold of a text typed into a
// running shell. The approver sees the input, which says which shell gets
// the text, and the approval runs neither the same text in another shell,
// nor a command that is the same text, nor another text.
func TestHookTypedTextBindsItsShell(t *testing.T) {
	t.Parallel()
	app, base, ada := localKeyApp(t, map[string]string{"fp-fire": fpHoldYAML}, func(c *config.Config) {
		c.Approval.Preview.Enabled = true
	})
	token, _ := checkinClient(t, base, seedDev(t, app, "typist").Username, "codex", "2.6.0")
	held := func(c localCall) (string, approval.Record) {
		t.Helper()
		effect, ref, _ := decideLocal(t, base, token, c)
		rec, err := app.approval.Get(context.Background(), ref)
		if effect != "deny" || err != nil {
			t.Fatalf("%s = %s ref %q (%v), want a hold", c.native, effect, ref, err)
		}
		return ref, rec
	}

	ref, rec := held(typedCall("yes\n", 7))
	const want = "write_stdin\n\n{\n  \"chars\": \"yes\\n\",\n  \"session_id\": 7\n}"
	if rec.ArgsPreview != want || !strings.HasPrefix(rec.Summary, "shell.exec: yes") || !strings.HasPrefix(rec.ArgvHash, "v2:call:") {
		t.Errorf("hold %q with the preview %q and the key %q, want the text and the shell shown, and bound", rec.Summary, rec.ArgsPreview, rec.ArgvHash)
	}
	approveRef(t, app, ref, ada.ID)
	for _, row := range []struct {
		name  string
		other localCall
	}{
		{"the text for another shell", typedCall("yes\n", 9)},
		{"another text for the shell", typedCall("no\n", 7)},
		{"the Bash command of the text", shellCall("Bash", "yes\n", map[string]any{"command": "yes\n"})},
		{"the text with no input beside it", shellCall("write_stdin", "yes\n", nil)},
	} {
		if got, _ := held(row.other); got == ref {
			t.Errorf("%s joined the hold %s", row.name, ref)
		}
	}
	if effect, got, _ := decideLocal(t, base, token, typedCall("yes\n", 7)); effect != "allow" || got != ref {
		t.Errorf("the identical retry = %s ref %q, want allow on %s", effect, got, ref)
	}

	// Reading from the shell types nothing, and the approver still sees
	// which shell it is, as with the tools that read a background shell. A
	// person may open only so many requests in a minute, so another one asks.
	token, _ = checkinClient(t, base, seedDev(t, app, "reader").Username, "codex", "2.6.0")
	if _, rec := held(typedCall("", 7)); rec.ArgsPreview != "write_stdin\n\n{\n  \"chars\": \"\",\n  \"session_id\": 7\n}" {
		t.Errorf("preview of a read %q, want the tool and its input", rec.ArgsPreview)
	}
	if _, rec := held(shellCall("BashOutput", "", map[string]any{"bash_id": "b1"})); rec.ArgsPreview != "BashOutput\n\n{\n  \"bash_id\": \"b1\"\n}" {
		t.Errorf("preview of BashOutput %q, want the tool and its input", rec.ArgsPreview)
	}

	bad := typedCall("yes\n", 7).body()
	bad["toolInput"].(map[string]any)["hash"] = "md5:0"
	if code, out := postJSONAuth(t, base+"/v1/decide", token, bad); code != http.StatusOK || out["effect"] != "deny" || out["reason"] != wantBadHash || out["approvalId"] != nil {
		t.Errorf("a malformed hash = %d %v, want deny with %q", code, out, wantBadHash)
	}
}
