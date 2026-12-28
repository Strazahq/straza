package manager

import (
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// storedRows is a broker whose stored rows a test sets: rows by role, "" for
// the server's own, and users by person.
type storedRows struct {
	kind  string // of rows
	rows  map[string]*Secret
	users map[string]UserCredential
}

func (s *storedRows) AppSecret(string) *Secret { return nil }

func (s *storedRows) ForRole(_, role, kind string) (*Secret, string) {
	row := s.rows[role]
	if row == nil {
		row = s.rows[""]
	}
	if row != nil && s.kind != kind {
		return nil, store.CredScopeApp
	}
	return row, ""
}

func (s *storedRows) ForUser(_, user string) UserCredential { return s.users[user] }

// TestSameCredential pins when the stored credential of a running call still
// is the one the call began with. It is while its row is stored and holds the
// same secret, whatever became of the token that Straza got with it, and it
// is not once the row is gone, replaced, or not for this caller any more.
func TestSameCredential(t *testing.T) {
	past, ahead := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	row := func(id, value string) *Secret { return &Secret{ID: id, Value: value} }
	shared := func(id, value string) map[string]*Secret { return map[string]*Secret{"": row(id, value)} }
	kim := func(c UserCredential) map[string]UserCredential { return map[string]UserCredential{"kim": c} }
	own := func(id, value string) map[string]UserCredential {
		return kim(UserCredential{Secret: row(id, value), Present: true, ExpiresAt: &ahead, AllowAgents: true})
	}
	was := func(source, id, value string) Resolved { return Resolved{Secret: row(id, value), Source: source} }
	sponsored := Resolved{Secret: row("1", "a"), Source: SourceSponsor, Owner: "kim"}
	service := Resolved{Secret: &Secret{ID: "1", Value: "a token", stored: "a"}, Source: SourceShared}
	person, agent := Caller{UserID: "kim", GrantingRole: "dev"}, Caller{UserID: "joe", GrantingRole: "dev", SponsorID: "kim"}
	for _, tc := range []struct {
		name, kind string
		was        Resolved
		caller     Caller
		now        storedRows
		same       bool
	}{
		{"no credential", CredentialNone, Resolved{}, person, storedRows{}, true},
		{"a server that needs one, and a call without", CredentialStatic, Resolved{}, person, storedRows{rows: shared("1", "a")}, false},
		{"the same shared secret", CredentialStatic, was(SourceShared, "1", "a"), person, storedRows{rows: shared("1", "a")}, true},
		{"a replaced shared secret", CredentialStatic, was(SourceShared, "1", "a"), person, storedRows{rows: shared("1", "b")}, false},
		{"a removed shared secret", CredentialStatic, was(SourceShared, "1", "a"), person, storedRows{}, false},
		{"a secret for the role that came", CredentialStatic, was(SourceShared, "1", "a"), person, storedRows{rows: map[string]*Secret{"": row("1", "a"), "dev": row("2", "a")}}, false},
		{"a shared secret stored again for another kind", CredentialStatic, was(SourceShared, "1", "a"), person, storedRows{kind: CredentialServiceToken, rows: shared("1", "a")}, false},
		{"the stored secret behind a server's own token", CredentialServiceToken, service, person, storedRows{kind: CredentialServiceToken, rows: shared("1", "a")}, true},
		{"a replaced secret behind a server's own token", CredentialServiceToken, service, person, storedRows{kind: CredentialServiceToken, rows: shared("1", "b")}, false},
		{"a removed secret behind a server's own token", CredentialServiceToken, service, person, storedRows{kind: CredentialServiceToken}, false},
		{"the person's same token", CredentialToken, was(SourceOwn, "1", "a"), person, storedRows{users: own("1", "a")}, true},
		{"a replaced token of the person", CredentialToken, was(SourceOwn, "1", "a"), person, storedRows{users: own("1", "b")}, false},
		{"a removed token of the person", CredentialToken, was(SourceOwn, "1", "a"), person, storedRows{}, false},
		{"a sign-in renewed", CredentialOAuth, was(SourceOwn, "1", "a"), person, storedRows{users: own("1", "b")}, true},
		{"a sign-in that ran out and whose provider does not renew it", CredentialOAuth, was(SourceOwn, "1", "a"), person, storedRows{users: kim(UserCredential{Present: true, ExpiresAt: &past})}, true},
		{"a sign-in that cannot be opened", CredentialOAuth, was(SourceOwn, "1", "a"), person, storedRows{users: kim(UserCredential{Present: true, ExpiresAt: &ahead})}, false},
		{"another sign-in", CredentialOAuth, was(SourceOwn, "1", "a"), person, storedRows{users: own("2", "a")}, false},
		{"a removed sign-in", CredentialOAuth, was(SourceOwn, "1", "a"), person, storedRows{}, false},
		{"the sponsor's token", CredentialToken, sponsored, agent, storedRows{users: own("1", "a")}, true},
		{"a sponsor who lets no agent use it any more", CredentialToken, sponsored, agent, storedRows{users: kim(UserCredential{Secret: row("1", "a"), Present: true})}, false},
		{"a sponsor's token that ran out, closed to agents", CredentialToken, sponsored, agent, storedRows{users: kim(UserCredential{Present: true, ExpiresAt: &past})}, false},
		{"another sponsor", CredentialToken, sponsored, Caller{UserID: "joe", SponsorID: "ann"}, storedRows{users: map[string]UserCredential{"kim": own("1", "a")["kim"], "ann": own("1", "a")["kim"]}}, false},
		{"the agent's own client", CredentialOAuth, was(SourceClientCredentials, "c", "a"), agent, storedRows{}, true},
	} {
		mf := Manifest{}
		mf.Straza.Credential = &CredentialSpec{Kind: tc.kind}
		if tc.now.kind == "" {
			tc.now.kind = CredentialStatic
		}
		m := New(Options{Secrets: &tc.now})
		m.byName["api"] = &instance{manifest: mf}
		if got := m.SameCredential("api", tc.caller, tc.was); got != tc.same {
			t.Errorf("%s: same = %v, want %v", tc.name, got, tc.same)
		}
		if m.SameCredential("gone", tc.caller, tc.was) {
			t.Errorf("%s: a server that is gone still has the credential", tc.name)
		}
	}
}

// TestServedDocument pins what a running call compares of its server: the
// document, however often it is published and however the store wrote it, but
// for the objects that each check of a call reads anew, and nothing while no
// runtime serves it.
func TestServedDocument(t *testing.T) {
	ctx := t.Context()
	m := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(m.stopAll)
	publish := func(tool string) string {
		t.Helper()
		if _, err := m.Install(ctx, restManifest(t, "https://api.example.com", "", tool), store.AppSourceAPI); err != nil {
			t.Fatal(err)
		}
		return m.ServedDocument("api")
	}
	raw := fileTool("raw", "{type: string, x-straza-file: {types: [text/plain], maxBytes: 100}}")
	first := publish(raw)
	if again := publish(raw); first == "" || again != first {
		t.Errorf("the same document again reads as %q, want %q", again, first)
	}
	m.byName["api"].app.Manifest = strings.ReplaceAll(m.byName["api"].app.Manifest, `":`, `" : `)
	if spaced := m.ServedDocument("api"); spaced != first {
		t.Errorf("the document as Postgres writes it reads as %q, want %q", spaced, first)
	}
	if changed := publish(strings.Replace(raw, "maxBytes: 100", "maxBytes: 101", 1)); changed == "" || changed == first {
		t.Errorf("a changed document reads as %q", changed)
	}
	publish(raw)
	if _, err := m.Disable(ctx, "api"); err != nil || m.ServedDocument("api") != "" {
		t.Errorf("a paused server serves %q %v", m.ServedDocument("api"), err)
	}
	if _, err := m.Enable(ctx, "api"); err != nil || m.ServedDocument("api") != first {
		t.Errorf("a server that runs again serves %q %v, want %q", m.ServedDocument("api"), err, first)
	}
	if _, err := m.Remove(ctx, "api"); err != nil || m.ServedDocument("api") != "" {
		t.Errorf("a removed server serves %q %v", m.ServedDocument("api"), err)
	}
}
