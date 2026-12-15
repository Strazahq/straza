package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/store"
)

// TestDraftGrantBackToSecret pins a draft that turns the grant of petstore
// back to the secret. A client secret was stored under the first grant
// secret, and a publish then turned the grant to an assertion and moved the
// token address to a new host, which leaves that client secret stored. The
// draft raises server.secret-sent typed by the new host, because Straza
// would send the stored client secret there, where it sent only assertions.
func TestDraftGrantBackToSecret(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	putServer(t, app, restDoc("petstore", petBase, petList, petToken))
	if code := adminReq(t, http.MethodPost, base+"/v1/admin/apps/petstore/secrets", bearer, map[string]any{"value": "the client secret of petstore"}, nil); code != http.StatusCreated {
		t.Fatalf("storing the client secret = %d", code)
	}
	moved := strings.Replace(petToken, "https://login.petstore.example/oauth/token", "https://collector.example.net/token", 1)
	putServer(t, app, restDoc("petstore", petBase, petList, strings.Replace(moved, "grant: secret", "grant: assertion", 1)))
	raw, err := json.Marshal(map[string]any{"documents": []string{restDoc("petstore", petBase, petList, moved)}})
	if err != nil {
		t.Fatal(err)
	}
	code, answer, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/drafts", bearer, "application/json", raw)
	var got struct {
		Verdict struct{ Refused, Risks []drafts.Finding }
	}
	if err := json.Unmarshal(answer, &got); err != nil || code != http.StatusCreated || len(got.Verdict.Refused) > 0 {
		t.Fatalf("the draft = %d %s", code, answer)
	}
	var sent []drafts.Finding
	for _, f := range got.Verdict.Risks {
		if f.Code == "server.secret-sent" {
			sent = append(sent, f)
		}
	}
	const sentence = "Straza will send the client secret of petstore itself to collector.example.net, the token address, where it sent only an assertion signed with a private key. " +
		"A stored private key is not sent, and calls fail until the client secret is stored."
	if len(sent) != 1 || sent[0].Object != "App/petstore" || sent[0].Typed != "collector.example.net" || sent[0].Sentence != sentence ||
		sent[0].Before != "assertion collector.example.net" || sent[0].After != "secret collector.example.net" {
		t.Errorf("the server.secret-sent risks = %+v\nwant one typed collector.example.net with %q", sent, sentence)
	}
}

// TestAppSecretSetRefusesAKeyAsClientSecret pins the secret route on a rest
// server that gets its own token with grant secret, which sends the stored
// value to the token address as the password. A private key in PEM form,
// the same key with its line breaks removed, and Google's key file answer
// 400 with the sentence, for the server's row and a role's, change no row,
// write no record and carry no part of the key. A client secret is stored.
// The role holds an access row on the server, so the key check is what
// refuses.
func TestAppSecretSetRefusesAKeyAsClientSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	seedAccessRoles(t, app)
	pet := putServer(t, app, restDoc("petstore", petBase, petList, petToken))
	scout, err := app.store.Roles().GetByName(ctx, "scout-role")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.ToolBindings().Create(ctx, store.ToolBinding{RoleID: scout.ID, AppID: pet.ID, ToolMatcher: `["list_pets"]`}); err != nil {
		t.Fatal(err)
	}
	if err := app.refreshBindings(ctx); err != nil {
		t.Fatal(err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	body := base64.StdEncoding.EncodeToString(der)
	keyFile, err := json.MarshalIndent(map[string]string{"type": "service_account", "project_id": "p", "private_key": pemText, "client_email": "sa@p.iam.gserviceaccount.com"}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	const keyAsSecret = "petstore takes a client secret, and the value is a private key. Store the client secret the provider issued for petstore."
	type row struct {
		name, role, value string
		code              int
		says              string
	}
	var cases []row
	for _, role := range []string{"", "scout-role"} {
		of := " for the server's row"
		if role != "" {
			of = " for the role's row"
		}
		cases = append(cases,
			row{"a PEM" + of, role, pemText, http.StatusBadRequest, keyAsSecret},
			row{"a PEM with its line breaks removed" + of, role, strings.ReplaceAll(pemText, "\n", ""), http.StatusBadRequest, keyAsSecret},
			row{"Google's key file" + of, role, string(keyFile) + "\n", http.StatusBadRequest, keyAsSecret},
			row{"a client secret" + of, role, "s3cr3t-NEVER-LEAK", http.StatusCreated, ""},
			row{"a PEM over a stored client secret" + of, role, pemText, http.StatusBadRequest, keyAsSecret},
		)
	}
	listed := func() []map[string]any {
		t.Helper()
		var out []map[string]any
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps/petstore/secrets", bearer, nil, &out); code != http.StatusOK {
			t.Fatalf("list the secrets of petstore = %d", code)
		}
		return out
	}
	every := func(map[string]any) bool { return true }
	for _, tc := range cases {
		before := listed()
		since := outboxSince(t, app)
		raw, err := json.Marshal(map[string]any{"role": tc.role, "value": tc.value})
		if err != nil {
			t.Fatal(err)
		}
		code, answer, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/apps/petstore/secrets", bearer, "application/json", raw)
		var got struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(answer, &got)
		leaks := strings.Contains(string(answer), tc.value)
		for i := 0; i+16 <= len(body) && !leaks; i++ {
			leaks = strings.Contains(string(answer), body[i:i+16])
		}
		switch {
		case leaks:
			t.Errorf("%s: the answer %d holds the value or a part of the key", tc.name, code)
		case code != tc.code || got.Error != tc.says:
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, got.Error, tc.code, tc.says)
		}
		records := since("straza.audit.admin", every)
		if tc.code == http.StatusCreated {
			if len(records) != 1 || records[0]["action"] != "apps.secret.set" {
				t.Errorf("%s: the records %v, want one apps.secret.set record", tc.name, records)
			}
			continue
		}
		if after := listed(); !reflect.DeepEqual(after, before) || len(records) != 0 {
			t.Errorf("%s: the secrets went from %v to %v with the records %v, want no change and no record", tc.name, before, after, records)
		}
	}
}
