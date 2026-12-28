package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// lineBreakSentence refuses a value that no request could carry.
const lineBreakSentence = "the secret holds a line break or another character that an HTTP header cannot carry, so it was not stored. Paste it again as one line, exactly as it was issued to you"

// TestAppSecretSetRefusesALineBreak pins the secret route on a value with a
// line break or another control byte. A server that is reached over HTTP
// could never send it, so the value is refused with the sentence, for the
// server's row and a role's, changes no row and writes no record. A tab and
// letters outside ASCII pass, as a header carries them. A private key has
// line breaks and is only signed with, and a process reads its secret from
// an environment variable, which may hold several lines, so both are stored.
func TestAppSecretSetRefusesALineBreak(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	putServer(t, app, restDoc("headerapi", petBase, petList, petStatic))
	putServer(t, app, restDoc("sharedapi", petBase, petList, petTok+"    agents: shared\n"))
	putServer(t, app, restDoc("secretapi", petBase, petList, petToken))
	putServer(t, app, restDoc("signapi", petBase, petList, strings.Replace(petToken, "grant: secret", "grant: assertion", 1)))
	putServer(t, app, reachManifest("process", "\n    kind: command\n    command: {exec: npx, args: [\"-y\", \"example-mcp\"]}",
		"\n  credential:\n    kind: static\n    inject: {as: env, name: APP_KEY}"))
	role, err := app.store.Roles().Create(ctx, store.Role{Name: "headerapi-callers", Kind: store.RoleKindApplication})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.ToolBindings().Create(ctx, store.ToolBinding{RoleID: role.ID, AppID: mustApp(t, app, "headerapi").ID, ToolMatcher: `["*"]`}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, server, role, value string
		stored                    bool
	}{
		{"a line break at the end", "headerapi", "", "not a real value\n", false},
		{"a line break inside", "headerapi", "", "not a real\nvalue", false},
		{"a carriage return", "headerapi", "", "not a real\rvalue", false},
		{"a NUL byte", "headerapi", "", "not a real\x00value", false},
		{"a delete character", "headerapi", "", "not a real\x7fvalue", false},
		{"a line break for a role", "headerapi", "headerapi-callers", "not a real value\n", false},
		{"a tab", "headerapi", "", "not a\treal value", true},
		{"letters outside ASCII", "headerapi", "", "not a réal välue", true},
		{"one line for a role", "headerapi", "headerapi-callers", "not a real value", true},
		{"a line break over a stored value", "headerapi", "", "another value\n", false},
		{"a line break on the secret agents share", "sharedapi", "", "not a real value\n", false},
		{"a line break in a client secret", "secretapi", "", "not a real value\n", false},
		{"a private key for a server that signs with one", "signapi", "", pemText, true},
		{"several lines for a process", "process", "", "not a real value\nof two lines\n", true},
	}
	listed := func(server string) []map[string]any {
		t.Helper()
		var out []map[string]any
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps/"+server+"/secrets", bearer, nil, &out); code != http.StatusOK {
			t.Fatalf("list the secrets of %s = %d", server, code)
		}
		return out
	}
	for _, tc := range cases {
		before := listed(tc.server)
		since := outboxSince(t, app)
		raw, err := json.Marshal(map[string]any{"role": tc.role, "value": tc.value})
		if err != nil {
			t.Fatal(err)
		}
		code, answer, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps/"+tc.server+"/secrets", bearer, "application/json", raw)
		var got struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(answer, &got)
		records := since("straza.audit.admin", func(map[string]any) bool { return true })
		if tc.stored {
			if code != http.StatusCreated || len(records) != 1 {
				t.Errorf("%s: %d %s with the records %v, want 201 and one record", tc.name, code, answer, records)
			}
			continue
		}
		if code != http.StatusBadRequest || got.Error != lineBreakSentence {
			t.Errorf("%s: %d %q, want 400 %q", tc.name, code, got.Error, lineBreakSentence)
		}
		if after := listed(tc.server); !reflect.DeepEqual(after, before) || len(records) != 0 {
			t.Errorf("%s: the secrets went from %v to %v with the records %v, want no change and no record", tc.name, before, after, records)
		}
	}
}

// TestListingCredentialSetRefusesALineBreak pins the same refusal on the
// listing credential, which always goes out in a header: the value is not
// stored, the stored one stays, and nothing is recorded.
func TestListingCredentialSetRefusesALineBreak(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	listed := putServer(t, app, listingManifest("http://127.0.0.1:1/mcp"))
	held := ""
	for _, tc := range []struct {
		name, value string
		stored      bool
	}{
		{"a line break with nothing stored", "not a real value\n", false},
		{"one line", "not a real value", true},
		{"a line break at the end", "another value\n", false},
		{"a carriage return", "another\rvalue", false},
		{"a NUL byte", "another\x00value", false},
		{"a tab", "another\tvalue", true},
	} {
		since := outboxSince(t, app)
		var out map[string]any
		code := adminReq(t, http.MethodPost, base+"/v1/admin/apps/objects-demo/objects/credential", bearer, map[string]any{"value": tc.value}, &out)
		records := since("straza.audit.admin", func(map[string]any) bool { return true })
		if tc.stored {
			held = tc.value
			if code != http.StatusCreated || len(records) != 1 {
				t.Errorf("%s: %d %v with the records %v, want 201 and one record", tc.name, code, out, records)
			}
		} else if code != http.StatusBadRequest || out["error"] != lineBreakSentence || len(records) != 0 {
			t.Errorf("%s: %d %v with the records %v, want 400 with the sentence and no record", tc.name, code, out, records)
		}
		got := ""
		if s := app.broker.ListingSecret(listed.ID); s != nil {
			got = s.Value
		}
		if got != held {
			t.Errorf("%s: the listing credential is %q afterwards, want %q", tc.name, got, held)
		}
	}
}
