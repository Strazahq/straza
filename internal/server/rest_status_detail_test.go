package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// petShared is the credential block of a rest server with each caller's
// token, whose agents fall back to the shared secret.
const petShared = "  credential:\n    kind: token\n    agents: shared\n    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"

// TestRestStatusDetailOpensWithTheWarning pins that the degraded detail of
// a rest server whose own secret was saved for the other credential kind
// opens with the sentence of the draft check's warning on the same
// document, word for word, so the list and the check cannot drift apart: a
// server moved to its own token whose stored row was saved to be sent, and
// a caller kind whose shared secret was saved for the token address. The
// server's tool stays listed while it is degraded.
func TestRestStatusDetailOpensWithTheWarning(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	install := func(t *testing.T, doc string) store.App {
		t.Helper()
		var installed appPayload
		if code := rawReq(t, http.MethodPost, base+"/v1/admin/apps", root, "application/yaml", []byte(doc), &installed); code != http.StatusCreated {
			t.Fatalf("install = %d %+v", code, installed)
		}
		return mustApp(t, app, installed.Name)
	}
	storeRow := func(t *testing.T, row store.App, kind string) {
		t.Helper()
		if _, err := app.broker.Set(ctx, row.ID, "", kind, "a stored secret"); err != nil {
			t.Fatal(err)
		}
	}
	rows := []struct {
		name, doc, code string
		// before leaves the state the draft is checked against, and after
		// settles the status the list shows.
		before, after func(t *testing.T, doc string)
	}{
		{name: "switched", doc: restDoc("switched", petBase, petList, petToken), code: "ready.secret-other-kind",
			before: func(t *testing.T, _ string) {
				storeRow(t, install(t, restDoc("switched", petBase, petList, petStatic)), store.CredStatic)
			}, after: func(t *testing.T, doc string) { install(t, doc) }},
		{name: "shared", doc: restDoc("shared", petBase, petList, petShared), code: "ready.secret-other-kind",
			before: func(t *testing.T, doc string) { storeRow(t, install(t, doc), store.CredServiceToken) },
			after: func(t *testing.T, _ string) {
				if code := adminReq(t, http.MethodPost, base+"/v1/admin/apps/shared/health", root, nil, nil); code != http.StatusOK {
					t.Fatalf("recheck = %d", code)
				}
			}},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			tc.before(t, tc.doc)
			var created wireAnswer
			if code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts", root, map[string]any{"documents": []string{tc.doc}}, &created); code != http.StatusCreated {
				t.Fatalf("create the draft = %d %q %v", code, created.Error, created.Findings)
			}
			var sentence string
			for _, f := range created.Verdict.Warnings {
				if f.Code == tc.code {
					sentence = f.Sentence
				}
			}
			if sentence == "" {
				t.Fatalf("the draft's warnings %+v hold no %s", created.Verdict.Warnings, tc.code)
			}
			tc.after(t, tc.doc)
			var listed []appPayload
			if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps", root, nil, &listed); code != http.StatusOK {
				t.Fatalf("list = %d", code)
			}
			found := false
			for _, p := range listed {
				if p.Name != tc.name {
					continue
				}
				found = true
				if p.Status != manager.StatusDegraded || !strings.HasPrefix(p.Detail, sentence+" ") {
					t.Errorf("the list shows %s %s with %q\nwant degraded, opening with the warning %q", p.Name, p.Status, p.Detail, sentence)
				}
				if len(p.Tools) != 1 || p.Tools[0] != "list_pets" {
					t.Errorf("the list shows the tools %v of %s while degraded, want list_pets", p.Tools, p.Name)
				}
			}
			if !found {
				t.Errorf("the list %+v does not show %s", listed, tc.name)
			}
		})
	}
}
