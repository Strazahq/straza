package server

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestSecondPersonHoldsAStoredSecretSentAgain pins that under
// admin.secondPerson a server's own admin cannot alone make Straza send a
// secret that is stored for the server and sent nowhere today. erin
// administers jira, which names no credential. While no secret is stored,
// her draft that turns it static lists no risk. Once the server's own
// secret is stored, the same draft lists server.secret-sent with the host,
// her publish and her direct write are refused, and another person
// publishes the draft.
func TestSecondPersonHoldsAStoredSecretSentAgain(t *testing.T) {
	t.Parallel()
	f, lars, _ := secondPersonFixture(t)
	erin, err := f.app.store.Users().GetByUsername(context.Background(), "erin")
	if err != nil {
		t.Fatal(err)
	}
	grantRole(t, f.app, erin.ID, f.adminRole(t, f.jira))
	doc := draftApp("jira", "https://jira.example/mcp", "The Jira server.") +
		"  credential:\n    kind: static\n    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"
	id := f.create(t, f.erin, doc).Draft.ID
	if _, v := f.read(t, f.erin, id); len(v.Risks) != 0 {
		t.Errorf("with no secret stored the draft lists %+v, want no risk", v.Risks)
	}
	if _, err := f.app.broker.Set(context.Background(), f.jira.ID, "", store.CredStatic, "not-a-real-secret"); err != nil {
		t.Fatal(err)
	}
	const want = "Straza will send jira's stored secret to jira.example in a header, which it does not send there today."
	if _, v := f.read(t, f.erin, id); !slices.ContainsFunc(v.Risks, func(r pubFinding) bool {
		return r.Code == "server.secret-sent" && r.Sentence == want && r.Ack == "typed" && r.Typed == "jira.example"
	}) {
		t.Errorf("with the secret stored the draft lists %+v, want server.secret-sent %q typed by the host", v.Risks, want)
	}
	if code, a := f.publishAll(t, f.erin, id); code != http.StatusConflict || a.Error != secondPersonAuthorRefusal {
		t.Errorf("erin's publish of her own draft = %d %q, want 409 %q", code, a.Error, secondPersonAuthorRefusal)
	}
	var direct struct {
		Error string `json:"error"`
	}
	if code := rawReq(t, http.MethodPost, f.base+"/v1/admin/apps", f.erin, "application/yaml", []byte(doc), &direct); code != http.StatusConflict || direct.Error != secondPersonDirectRefusal {
		t.Errorf("erin's direct write = %d %q, want 409 %q", code, direct.Error, secondPersonDirectRefusal)
	}
	if code, a := f.publishAll(t, lars, id); code != http.StatusOK {
		t.Errorf("lars publishes erin's draft = %d %q, want 200", code, a.Error)
	}
}

// TestReadWorldReadsTheLoopbackSetting pins that the World says whether
// this deployment sets apps.allowLoopbackUpstreams, which the risk of a
// loopback address reads.
func TestReadWorldReadsTheLoopbackSetting(t *testing.T) {
	t.Parallel()
	for _, allowed := range []bool{true, false} {
		app, _ := testApp(t, func(c *config.Config) { c.Apps.AllowLoopbackUpstreams = allowed })
		w, err := app.readWorld(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if w.AllowLoopbackUpstreams != allowed {
			t.Errorf("the World says %v of a deployment that sets %v", w.AllowLoopbackUpstreams, allowed)
		}
	}
}
