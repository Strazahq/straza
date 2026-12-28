package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/store"
)

// movedWords is the sentence of a request whose item was made from an
// object that changed since, spelled out so a change of it fails here.
func movedWords(object string) string {
	return object + " changed after you read it, so saving this would undo that change. Open it again and make your change on what is live now."
}

// onEachDatabase runs fn on SQLite, and on a Postgres database of its own
// when STRAZA_TEST_POSTGRES_DSN names a server.
func onEachDatabase(t *testing.T, fn func(t *testing.T, mutate func(*config.Config))) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		fn(t, func(*config.Config) {})
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		dsn := freshPostgresDSN(t)
		fn(t, func(c *config.Config) { c.Store = config.Store{Driver: config.DriverPostgres, DSN: dsn} })
	})
}

// listed answers the row of the server name as bearer's GET /v1/admin/apps
// answers it, as raw JSON members, or nil when the list leaves it out.
func (f *draftsFixture) listed(t *testing.T, bearer, name string) map[string]any {
	t.Helper()
	var rows []map[string]any
	if code := adminReq(t, http.MethodGet, f.base+"/v1/admin/apps", bearer, nil, &rows); code != http.StatusOK {
		t.Fatalf("list the servers = %d", code)
	}
	for _, row := range rows {
		if row["name"] == name {
			return row
		}
	}
	return nil
}

// fingerprint is the fingerprint the servers list answers for name.
func (f *draftsFixture) fingerprint(t *testing.T, name string) string {
	t.Helper()
	fp, ok := f.listed(t, f.root, name)["fingerprint"].(string)
	if !ok || fp == "" {
		t.Fatalf("the list answers the server %s with no fingerprint", name)
	}
	return fp
}

// TestListedFingerprintIsTheDraftsBase pins that a row of the servers list
// carries the fingerprint that a draft of that server is stamped with, for
// the server's own admin too, and that a change of the server moves it.
func TestListedFingerprintIsTheDraftsBase(t *testing.T) {
	t.Parallel()
	onEachDatabase(t, func(t *testing.T, mutate func(*config.Config)) {
		f := newDraftsFixture(t, nil, mutate)
		first := f.fingerprint(t, "github")
		a := f.create(t, f.root, draftApp("github", "https://api.github.example/mcp", "Another description."))
		if a.Draft.Items[0].Base != first {
			t.Errorf("the draft's base is %q, and the list answered %q", a.Draft.Items[0].Base, first)
		}
		if got := f.listed(t, f.erin, "github")["fingerprint"]; got != first {
			t.Errorf("the server's own admin reads the fingerprint %v, want %q", got, first)
		}
		putServer(t, f.app, draftApp("github", "https://api.github.example/mcp", "Changed elsewhere."))
		if moved := f.fingerprint(t, "github"); moved == first {
			t.Errorf("the fingerprint stayed %q after the server changed", moved)
		}
	})
}

// TestListedFingerprintOfAnUnreadableManifest pins that a row whose stored
// manifest cannot be compared stays in the list with an empty fingerprint,
// which a draft compares nothing with.
func TestListedFingerprintOfAnUnreadableManifest(t *testing.T) {
	t.Parallel()
	f := newDraftsFixture(t, nil)
	row, err := f.app.store.Apps().GetByName(context.Background(), "jira")
	if err != nil {
		t.Fatal(err)
	}
	row.Manifest = `{"kind": "App", "big": 1e99999999999999999999}`
	if _, err := f.app.store.Apps().Update(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	got, ok := f.listed(t, f.root, "jira")["fingerprint"]
	if !ok || got != "" {
		t.Errorf("fingerprint = %v (present %v), want an empty one", got, ok)
	}
}

// baseRow is one item list of TestExpectedBase: its items, and the object
// the refusal names when one of them moved.
type baseRow struct {
	name  string
	items []map[string]any
	moved string
}

// baseRoute is one route of TestExpectedBase as one caller sends it, with
// the statuses of a request it takes.
type baseRoute struct {
	name string
	ok   []int
	send func(items []map[string]any) (int, wireAnswer)
}

// TestExpectedBase pins expected_base on the check, create and update routes
// and on the working draft: an item whose live object still has the
// fingerprint goes through, one whose object changed or is gone refuses the
// whole request with 409 and stores nothing, and a value left out or empty
// compares nothing. An update compares with the live object and never with
// the base the draft holds, which here is an older one.
func TestExpectedBase(t *testing.T) {
	t.Parallel()
	onEachDatabase(t, func(t *testing.T, mutate func(*config.Config)) {
		f := newDraftsFixture(t, nil, mutate)
		ctx := context.Background()
		githubDoc := draftApp("github", "https://api.github.example/mcp", "My change.")
		jiraDoc := draftApp("jira", "https://jira.example/mcp", "My change.")

		writer, _ := f.mintToken(t, "writer", "drafts:read,drafts:write,apps:read,apps:write,identity:read,policy:read")

		// The drafts that the updates revise hold github with the base it has
		// now, and github changes after that.
		oldGithub := f.fingerprint(t, "github")
		held := map[string]string{}
		for who, bearer := range map[string]string{"a person": f.console, "a token": writer} {
			held[who] = f.create(t, bearer, githubDoc).Draft.ID
		}
		putServer(t, f.app, draftApp("github", "https://api.github.example/mcp", "Changed by someone else."))
		liveGithub, liveJira := f.fingerprint(t, "github"), f.fingerprint(t, "jira")

		gone := putServer(t, f.app, draftApp("gone", "https://gone.example/mcp", "Soon removed."))
		goneFP := f.fingerprint(t, "gone")
		if err := f.app.store.Apps().SoftDelete(ctx, gone.ID); err != nil {
			t.Fatal(err)
		}

		if _, err := f.app.store.Roles().Create(ctx, store.Role{Name: "team", Kind: store.RoleKindBusiness, Description: "The team."}); err != nil {
			t.Fatal(err)
		}
		roleFP, _ := liveOf(t, f.app, "team")
		set, err := f.app.store.Policies().Create(ctx, store.PolicySet{Name: "no-shell", Priority: 10, YAMLSource: draftSet("no-shell"), Status: "draft"})
		if err != nil {
			t.Fatal(err)
		}
		setFP := store.FingerprintPolicySet(set)

		item := func(kind, name, op, doc string, expected ...any) map[string]any {
			it := map[string]any{"kind": kind, "name": name, "op": op, "doc": doc}
			if len(expected) > 0 {
				it["expected_base"] = expected[0]
			}
			return it
		}
		github := func(expected ...any) map[string]any { return item("App", "github", "put", githubDoc, expected...) }
		jira := func(expected ...any) map[string]any { return item("App", "jira", "put", jiraDoc, expected...) }
		role := func(expected ...any) map[string]any {
			return item("Role", "team", "put", draftRole("team", "Another description."), expected...)
		}
		policy := func(expected ...any) map[string]any {
			return item("PolicySet", "no-shell", "put", setText("no-shell", "Straza: another reason"), expected...)
		}
		rows := []baseRow{
			{"equal", []map[string]any{github(liveGithub)}, ""},
			{"the base of an earlier read", []map[string]any{github(oldGithub)}, "The server github"},
			{"a value that is no fingerprint", []map[string]any{github("not-a-fingerprint")}, "The server github"},
			{"the live fingerprint in capitals", []map[string]any{github(strings.ToUpper(liveGithub))}, "The server github"},
			{"left out", []map[string]any{github()}, ""},
			{"empty", []map[string]any{github("")}, ""},
			{"the fingerprint of another server", []map[string]any{github(liveJira)}, "The server github"},
			{"base alone, which stays ignored", []map[string]any{{"kind": "App", "name": "github", "op": "put", "doc": githubDoc, "base": oldGithub}}, ""},
			{"a server that never existed", []map[string]any{item("App", "nowhere", "put", draftApp("nowhere", "https://nowhere.example/mcp", "New."), liveGithub)}, "The server nowhere"},
			{"a server that is gone", []map[string]any{item("App", "gone", "put", draftApp("gone", "https://gone.example/mcp", "My change."), goneFP)}, "The server gone"},
			{"a new server with no value", []map[string]any{item("App", "fresh", "put", draftApp("fresh", "https://fresh.example/mcp", "New."))}, ""},
			{"a removal, equal", []map[string]any{item("App", "github", "remove", "", liveGithub)}, ""},
			{"a removal, other", []map[string]any{item("App", "github", "remove", "", oldGithub)}, "The server github"},
			{"a role, equal", []map[string]any{role(roleFP)}, ""},
			{"a role, other", []map[string]any{role(liveGithub)}, "The role team"},
			{"a policy, equal, stored and turned off", []map[string]any{policy(setFP)}, ""},
			{"a policy, other", []map[string]any{policy(roleFP)}, "The policy no-shell"},
			{"several, all equal", []map[string]any{github(liveGithub), jira(liveJira), role(roleFP), policy(setFP)}, ""},
			{"several, the last one moved", []map[string]any{jira(liveJira), role(), github(oldGithub)}, "The server github"},
			{"several, two moved, the first is named", []map[string]any{jira(liveJira), policy(roleFP), github(oldGithub)}, "The policy no-shell"},
		}

		// state is everything a refused request must leave as it was.
		state := func() string {
			var b strings.Builder
			for _, id := range []string{held["a person"], held["a token"]} {
				row, items := f.stored(t, id)
				fmt.Fprintf(&b, "%s@%d %+v\n", id, row.Revision, items)
			}
			if row, items, err := f.app.store.Drafts().BySlot(ctx, "working:"+f.kim.ID); err == nil {
				fmt.Fprintf(&b, "working %d@%d %+v\n", row.ID, row.Revision, items)
			}
			fmt.Fprintf(&b, "%d drafts, %d records", f.drafts(t), auditActions(t, f.app, "draft.create")+auditActions(t, f.app, "draft.update")+auditActions(t, f.app, "draft.check"))
			return b.String()
		}
		discard := func(bearer, id string) {
			if code, a := f.call(t, http.MethodPost, "/v1/admin/drafts/"+id+"/discard", bearer, nil); code != http.StatusOK {
				t.Fatalf("discard draft %s = %d %q", id, code, a.Error)
			}
		}

		routes := []baseRoute{{"the working draft of a person", []int{http.StatusCreated, http.StatusOK}, func(items []map[string]any) (int, wireAnswer) {
			return f.call(t, http.MethodPost, "/v1/admin/drafts", f.console, map[string]any{"items": items, "working": true})
		}}}
		for who, bearer := range map[string]string{"a person": f.console, "a token": writer} {
			routes = append(routes, baseRoute{"check by " + who, []int{http.StatusOK}, func(items []map[string]any) (int, wireAnswer) {
				return f.call(t, http.MethodPost, "/v1/admin/drafts/check", bearer, map[string]any{"items": items})
			}}, baseRoute{"create by " + who, []int{http.StatusCreated}, func(items []map[string]any) (int, wireAnswer) {
				code, a := f.call(t, http.MethodPost, "/v1/admin/drafts", bearer, map[string]any{"items": items})
				if code == http.StatusCreated {
					discard(bearer, a.Draft.ID)
				}
				return code, a
			}}, baseRoute{"update by " + who, []int{http.StatusOK}, func(items []map[string]any) (int, wireAnswer) {
				row, _ := f.stored(t, held[who])
				return f.call(t, http.MethodPut, "/v1/admin/drafts/"+held[who], bearer, map[string]any{"revision": row.Revision, "items": items})
			}})
		}

		for _, route := range routes {
			for _, tc := range rows {
				before := state()
				code, a := route.send(tc.items)
				if tc.moved == "" {
					if !slices.Contains(route.ok, code) {
						t.Errorf("%s, %s = %d %q %v, want %v", route.name, tc.name, code, a.Error, a.Findings, route.ok)
					}
					continue
				}
				if code != http.StatusConflict || a.Error != movedWords(tc.moved) {
					t.Errorf("%s, %s = %d %q, want 409 %q", route.name, tc.name, code, a.Error, movedWords(tc.moved))
				}
				if after := state(); after != before {
					t.Errorf("%s, %s: the refused request changed the store\nfrom %s\nto   %s", route.name, tc.name, before, after)
				}
			}
		}
	})
}

// TestExpectedBaseMeetsTheOtherRefusals pins where the comparison stands: a
// caller who may not read the object gets the read refusal, whether its
// value matches or not, an item that intake refuses for sure keeps intake's
// answer, the check compares the items it reads beside one, and a value of
// another type is a body that does not decode.
func TestExpectedBaseMeetsTheOtherRefusals(t *testing.T) {
	t.Parallel()
	f := newDraftsFixture(t, nil)
	live := f.fingerprint(t, "github")
	doc := draftApp("github", "https://api.github.example/mcp", "My change.")
	put := func(name, doc string, expected any) map[string]any {
		return map[string]any{"kind": "App", "name": name, "op": "put", "doc": doc, "expected_base": expected}
	}
	refusedAtIntake := put("jira", "not: a manifest", "not-a-fingerprint")
	for _, tc := range []struct {
		name, bearer, path string
		items              []map[string]any
		code               int
		words              string
	}{
		{"a caller who may not read the server, equal", f.ada, "/v1/admin/drafts", []map[string]any{put("github", doc, live)}, http.StatusForbidden, "Drafting the server github needs"},
		{"a caller who may not read the server, other", f.ada, "/v1/admin/drafts", []map[string]any{put("github", doc, "not-a-fingerprint")}, http.StatusForbidden, "Drafting the server github needs"},
		{"the same on the check", f.ada, "/v1/admin/drafts/check", []map[string]any{put("github", doc, "not-a-fingerprint")}, http.StatusForbidden, "Drafting the server github needs"},
		{"the server's own admin, equal", f.erin, "/v1/admin/drafts/check", []map[string]any{put("github", doc, live)}, http.StatusOK, ""},
		{"the server's own admin, other", f.erin, "/v1/admin/drafts/check", []map[string]any{put("github", doc, "not-a-fingerprint")}, http.StatusConflict, movedWords("The server github")},
		{"an item refused at intake on the create", f.root, "/v1/admin/drafts", []map[string]any{refusedAtIntake}, http.StatusUnprocessableEntity, ""},
		{"an item refused at intake on the check", f.root, "/v1/admin/drafts/check", []map[string]any{refusedAtIntake}, http.StatusOK, ""},
		{"a moved item beside one refused at intake", f.root, "/v1/admin/drafts/check", []map[string]any{refusedAtIntake, put("github", doc, "not-a-fingerprint")}, http.StatusConflict, movedWords("The server github")},
		{"a value that is no string", f.root, "/v1/admin/drafts/check", []map[string]any{put("github", doc, 7)}, http.StatusBadRequest, "The request body is not a draft:"},
	} {
		code, a := f.call(t, http.MethodPost, tc.path, tc.bearer, map[string]any{"items": tc.items})
		if code != tc.code || !strings.HasPrefix(a.Error, tc.words) {
			t.Errorf("%s = %d %q %v, want %d %q", tc.name, code, a.Error, a.Findings, tc.code, tc.words)
		}
	}
	if n := f.drafts(t); n != 0 {
		t.Errorf("the refused requests stored %d drafts", n)
	}
}

// TestExpectedBaseOfAServerTheCallerMayNotChange pins that expected_base
// tells a caller nothing about a server they may read and not change: the
// check, create and update routes answer the live fingerprint and a wrong
// one with the same 403, before they compare any item of the request, and
// store nothing. The fingerprint is made of the manifest unmasked, so a 409
// for one value and not for another would confirm a guess at a masked one.
func TestExpectedBaseOfAServerTheCallerMayNotChange(t *testing.T) {
	t.Parallel()
	onEachDatabase(t, func(t *testing.T, mutate func(*config.Config)) {
		f := newDraftsFixture(t, nil, mutate, func(c *config.Config) { c.Admin.RoleAreas["readers"] = []string{"apps:read"} })
		ctx := context.Background()
		if _, err := f.app.store.Roles().Create(ctx, store.Role{Name: "readers"}); err != nil {
			t.Fatal(err)
		}
		mkHuman(t, f.app, "enid", f.adminRole(t, f.github), "readers")
		enid := loginDeviceFlow(t, f.base, "enid", "hunter2!")

		gone := putServer(t, f.app, draftApp("gone", "https://gone.example/mcp", "Soon removed."))
		goneFP := f.fingerprint(t, "gone")
		if err := f.app.store.Apps().SoftDelete(ctx, gone.ID); err != nil {
			t.Fatal(err)
		}
		live := map[string]string{"github": f.fingerprint(t, "github"), "jira": f.fingerprint(t, "jira"), "gone": goneFP}
		put := func(name, base string) map[string]any {
			it := map[string]any{"kind": "App", "name": name, "op": "put", "doc": draftApp(name, "https://"+name+".example/mcp", "My change.")}
			if base != "" {
				it["expected_base"] = base
			}
			return it
		}
		held := f.create(t, f.token, draftApp("jira", "https://jira.example/mcp", "My change.")).Draft.ID
		tokenWords := scopeRefusal(true, "apps:write")
		roleWords := drafts.ServerAdminRefusal(f.adminRole(t, f.jira))

		const wrong = "not-a-fingerprint"
		for _, tc := range []struct {
			name, bearer string
			// items is the request for the value base of jira.
			items func(base string) []map[string]any
			words string
		}{
			{"a token with apps:read", f.token, func(base string) []map[string]any { return []map[string]any{put("jira", base)} }, tokenWords},
			{"a person with apps:read who may draft roles", f.nell, func(base string) []map[string]any { return []map[string]any{put("jira", base)} }, roleWords},
			{"the admin of another server with apps:read", enid, func(base string) []map[string]any { return []map[string]any{put("jira", base)} }, roleWords},
			{"beside a moved server they may change", enid, func(base string) []map[string]any { return []map[string]any{put("github", wrong), put("jira", base)} }, roleWords},
			{"beside a server that is gone", f.token, func(base string) []map[string]any { return []map[string]any{put("gone", wrong), put("jira", base)} }, tokenWords},
			{"on a removal", f.token, func(base string) []map[string]any {
				return []map[string]any{{"kind": "App", "name": "jira", "op": "remove", "doc": "", "expected_base": base}}
			}, tokenWords},
		} {
			for _, route := range []struct{ name, method, path string }{
				{"check", http.MethodPost, "/v1/admin/drafts/check"},
				{"create", http.MethodPost, "/v1/admin/drafts"},
				{"update", http.MethodPut, "/v1/admin/drafts/" + held},
			} {
				if route.name == "update" && tc.bearer != f.token {
					continue
				}
				before := f.drafts(t)
				for _, value := range []struct{ name, base string }{{"right", live["jira"]}, {"wrong", wrong}} {
					body := map[string]any{"items": tc.items(value.base)}
					if route.name == "update" {
						body["revision"] = 1
					}
					code, a := f.call(t, route.method, route.path, tc.bearer, body)
					if code != http.StatusForbidden || a.Error != tc.words {
						t.Errorf("%s, %s with the %s value = %d %q, want 403 %q", tc.name, route.name, value.name, code, a.Error, tc.words)
					}
				}
				if row, _ := f.stored(t, held); row.Revision != 1 || f.drafts(t) != before {
					t.Errorf("%s, %s: a refused request changed the drafts", tc.name, route.name)
				}
			}
		}

		// A request that names no value drafts as before, and a server that is
		// gone answers every value alike.
		for _, tc := range []struct {
			name, bearer string
			items        []map[string]any
			code         int
			words        string
		}{
			{"no value", f.token, []map[string]any{put("jira", "")}, http.StatusOK, ""},
			{"their own server, right", enid, []map[string]any{put("github", live["github"])}, http.StatusOK, ""},
			{"their own server, wrong", enid, []map[string]any{put("github", wrong)}, http.StatusConflict, movedWords("The server github")},
			{"a server that is gone, its last value", f.token, []map[string]any{put("gone", live["gone"])}, http.StatusConflict, movedWords("The server gone")},
			{"a server that is gone, another value", f.token, []map[string]any{put("gone", wrong)}, http.StatusConflict, movedWords("The server gone")},
		} {
			if code, a := f.call(t, http.MethodPost, "/v1/admin/drafts/check", tc.bearer, map[string]any{"items": tc.items}); code != tc.code || a.Error != tc.words {
				t.Errorf("%s = %d %q, want %d %q", tc.name, code, a.Error, tc.code, tc.words)
			}
		}
	})
}

// TestExpectedBaseMovesAHeldBase pins that a save made from the live server
// takes that server as its base, also when the draft holds the item from
// before someone else's publish: the save is not stale, Check again keeps
// what was typed, and another item of the draft keeps its own old base.
func TestExpectedBaseMovesAHeldBase(t *testing.T) {
	t.Parallel()
	onEachDatabase(t, func(t *testing.T, mutate func(*config.Config)) {
		f := newDraftsFixture(t, nil, mutate)
		const url = "https://api.github.example/mcp"
		putServer(t, f.app, draftApp("github", url, "First."))
		putServer(t, f.app, draftApp("tickets", url, "First."))
		put := func(name, words string) map[string]any {
			return map[string]any{"kind": "App", "name": name, "op": "put", "doc": draftApp(name, url, words), "expected_base": f.fingerprint(t, name)}
		}
		save := func(items ...map[string]any) wireAnswer {
			t.Helper()
			code, a := f.call(t, http.MethodPost, "/v1/admin/drafts", f.console, map[string]any{"working": true, "items": items})
			if code != http.StatusOK && code != http.StatusCreated {
				t.Fatalf("save = %d %q", code, a.Error)
			}
			return a
		}
		save(put("github", "Mine."), put("tickets", "Mine."))
		putServer(t, f.app, draftApp("github", url, "Second."))
		putServer(t, f.app, draftApp("tickets", url, "Second."))

		a := save(put("github", "First."))
		stale := []string{}
		for _, r := range a.Verdict.Refused {
			stale = append(stale, r.Code+" "+r.Object)
		}
		if want := []string{"draft.stale App/tickets"}; !slices.Equal(stale, want) {
			t.Errorf("the save is refused for %q, want %q", stale, want)
		}
		code, b := f.call(t, http.MethodPost, "/v1/admin/drafts/"+a.Draft.ID+"/rebase", f.console, map[string]any{"revision": a.Draft.Revision})
		if code != http.StatusOK && code != http.StatusConflict {
			t.Fatalf("check again = %d %q", code, b.Error)
		}
		_, held := f.call(t, http.MethodGet, "/v1/admin/drafts/"+a.Draft.ID, f.console, nil)
		for _, it := range held.Draft.Items {
			if it.Name == "github" && !strings.Contains(it.Doc, "First.") {
				t.Errorf("Check again changed the document to %s", it.Doc)
			}
		}
	})
}
