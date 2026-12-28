package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/store"
)

// removalRisk answers the server.removal risk of the raw answer out, with
// the risk digest of its verdict.
func removalRisk(t *testing.T, out []byte) (before, key, digest string) {
	t.Helper()
	var a struct {
		Verdict struct {
			Risks []struct {
				Code   string `json:"code"`
				Before string `json:"before"`
				Key    string `json:"key"`
			} `json:"risks"`
			RiskDigest string `json:"risk_digest"`
		} `json:"verdict"`
	}
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("%v in %s", err, out)
	}
	for _, r := range a.Verdict.Risks {
		if r.Code == "server.removal" {
			return r.Before, r.Key, a.Verdict.RiskDigest
		}
	}
	t.Fatalf("no server.removal in %s", out)
	return "", "", ""
}

// TestServerFingerprintNeedsTheChange pins who reads the fingerprint of a
// server. It is made of the manifest unmasked, so it confirms a guess at a
// value the answers mask. The servers list, the check, the create, the
// update and the read of a draft, and the change record of a published one
// hold it exactly when the caller may change the server, whoever wrote the
// draft. A removal's risk leaves it out the same way, and so do the hashes
// made over it.
func TestServerFingerprintNeedsTheChange(t *testing.T) {
	t.Parallel()
	onEachDatabase(t, func(t *testing.T, mutate func(*config.Config)) {
		f := newDraftsFixture(t, nil, mutate, func(c *config.Config) {
			c.Admin.RoleAreas["proposers"] = []string{"apps:read", "drafts:read", "drafts:write"}
		})
		mkRole(t, f, "proposers", "")
		mkHuman(t, f.app, "rita", "proposers")
		rita := loginDeviceFlow(t, f.base, "rita", "hunter2!")
		send := func(method, path, bearer string, body any, want int) []byte {
			t.Helper()
			var raw []byte
			if body != nil {
				raw, _ = json.Marshal(body)
			}
			code, out, _ := adminBytes(t, method, f.base+path, bearer, "application/json", raw)
			if code != want {
				t.Fatalf("%s %s = %d %s, want %d", method, path, code, out, want)
			}
			return out
		}

		// A published change of github, whose record holds the fingerprint
		// from before it and the one after it, which is the live one.
		first := f.fingerprint(t, "github")
		githubDoc := draftApp("github", "https://api.github.example/mcp", "Changed.")
		if code, out := f.send(t, f.root, directReq{method: http.MethodPost, path: "/v1/admin/apps", ctype: "application/yaml", body: []byte(githubDoc)}); code != http.StatusCreated {
			t.Fatalf("change github = %d %s", code, out)
		}
		live := f.fingerprint(t, "github")
		rows, err := f.app.store.Drafts().List(context.Background(), store.DraftFilter{State: string(drafts.StatePublished)}, 0, 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("published drafts = %d, %v", len(rows), err)
		}
		published := "/v1/admin/drafts/" + strconv.FormatInt(rows[0].ID, 10)

		items := map[string]any{"items": []map[string]any{{"kind": "App", "name": "github", "op": "put", "doc": draftApp("github", "https://api.github.example/mcp", "Again.")}}}
		removal := map[string]any{"items": []map[string]any{{"kind": "App", "name": "github", "op": "remove", "doc": ""}}}
		before, key, digest := removalRisk(t, send(http.MethodPost, "/v1/admin/drafts/check", f.root, removal, http.StatusOK))
		if before != live || digest == "" {
			t.Fatalf("root reads the removal's before %q and digest %q, want %q and a digest", before, digest, live)
		}

		for _, who := range []struct {
			name, bearer string
			changes      bool
		}{
			{"root", f.root, true},
			{"the server's own admin", f.erin, true},
			{"a token with apps:read and drafts:write", f.token, false},
			{"a person with apps:read and drafts:write", rita, false},
		} {
			answers := map[string][]byte{
				"the servers list": send(http.MethodGet, "/v1/admin/apps", who.bearer, nil, http.StatusOK),
				"the check":        send(http.MethodPost, "/v1/admin/drafts/check", who.bearer, items, http.StatusOK),
				"the create":       send(http.MethodPost, "/v1/admin/drafts", who.bearer, items, http.StatusCreated),
			}
			var made wireAnswer
			if err := json.Unmarshal(answers["the create"], &made); err != nil {
				t.Fatal(err)
			}
			own := "/v1/admin/drafts/" + made.Draft.ID
			answers["the read of a draft they wrote"] = send(http.MethodGet, own, who.bearer, nil, http.StatusOK)
			answers["the update"] = send(http.MethodPut, own, who.bearer, map[string]any{"revision": 1, "items": items["items"]}, http.StatusOK)
			answers["the read of a published draft"] = send(http.MethodGet, published, who.bearer, nil, http.StatusOK)
			for name, out := range answers {
				if got := bytes.Contains(out, []byte(live)); got != who.changes {
					t.Errorf("%s: %s holds the live fingerprint %v, want %v", who.name, name, got, who.changes)
				}
			}
			if got := bytes.Contains(answers["the read of a published draft"], []byte(first)); got != who.changes {
				t.Errorf("%s: the change record holds the earlier fingerprint %v, want %v", who.name, got, who.changes)
			}

			gotBefore, gotKey, gotDigest := removalRisk(t, send(http.MethodPost, "/v1/admin/drafts/check", who.bearer, removal, http.StatusOK))
			if who.changes && (gotBefore != before || gotKey != key || gotDigest != digest) {
				t.Errorf("%s: the removal reads %q, %q, %q, want root's", who.name, gotBefore, gotKey, gotDigest)
			}
			if !who.changes && (gotBefore != "" || gotKey == key || gotKey == "" || gotDigest != "") {
				t.Errorf("%s: the removal reads before %q, key %q (root's %q), digest %q", who.name, gotBefore, gotKey, key, gotDigest)
			}
		}

		// A role's fingerprint covers nothing an answer masks, so it stays
		// for every reader of the role.
		mkRole(t, f, "team", store.RoleKindBusiness)
		role := map[string]any{"items": []map[string]any{{"kind": "Role", "name": "team", "op": "put", "doc": draftRole("team", "Words.")}}}
		if fp, _ := liveOf(t, f.app, "team"); !bytes.Contains(send(http.MethodPost, "/v1/admin/drafts/check", f.token, role, http.StatusOK), []byte(fp)) {
			t.Error("a reader of a role reads no base of it")
		}
	})
}

// TestAgentStatusLeavesOutTheFingerprint pins that straza__draft_status
// answers a removal's risk without the server's fingerprint and without the
// key made over it, because no agent changes a server.
func TestAgentStatusLeavesOutTheFingerprint(t *testing.T) {
	t.Parallel()
	f := drafts.Finding{Code: "server.removal", Class: drafts.ClassRisk, Object: "App/jira", Sentence: "Publishing removes jira.", Before: "the-fingerprint", After: "removed"}
	other := drafts.Finding{Code: "server.host", Class: drafts.ClassRisk, Object: "App/jira", Before: "a.example", After: "b.example"}
	av, err := json.Marshal(drafts.AgentVerdict{Checked: true, Risks: []drafts.Finding{f, other}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := agentStatus(store.DraftRow{ID: 7, Revision: 1, CheckedRevision: 1, State: string(drafts.StateOpen), AgentVerdict: string(av)})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if text := string(raw); strings.Contains(text, f.Before) || strings.Contains(text, f.Key()) || !strings.Contains(text, "Publishing removes jira.") {
		t.Errorf("the status answers %s", text)
	}
	if text := string(raw); !strings.Contains(text, "a.example") || !strings.Contains(text, other.Key()) {
		t.Errorf("the status cut a line with no fingerprint: %s", text)
	}
}

// TestRevisionDigestNeedsTheChange pins who reads the digest of a draft's
// revision. It is made of the revision's documents unmasked, so it confirms
// a guess at a value the answers mask, as a server's fingerprint does. The
// read of a draft holds the digest of its newest revision when the caller
// reads the base of every item, so for a server only when the caller may
// change it. The digest of an earlier revision, whose items the server does
// not keep, goes to a caller who reads every base alone. Every other
// revision field stays, and no other drafts route answers a digest.
func TestRevisionDigestNeedsTheChange(t *testing.T) {
	t.Parallel()
	onEachDatabase(t, func(t *testing.T, mutate func(*config.Config)) {
		f := newDraftsFixture(t, nil, mutate, func(c *config.Config) {
			c.Admin.RoleAreas["proposers"] = []string{"apps:read", "drafts:read", "drafts:write"}
			c.Admin.RoleAreas["server-admins"] = []string{"apps:read", "apps:write", "drafts:read"}
			c.Admin.RoleAreas["every-area"] = []string{"apps:read", "apps:write", "identity:read", "policy:read", "drafts:read"}
		})
		callers := map[string]string{"root": f.root, "the server's own admin": f.erin, "a token that reads every area": f.token, "drafts:read alone": f.ada}
		for name, role := range map[string]string{"rita": "proposers", "sam": "server-admins", "eva": "every-area"} {
			mkRole(t, f, role, "")
			mkHuman(t, f.app, name, role)
			callers[role] = f.login(t, name)
		}
		github := func(words string) string { return draftApp("github", "https://api.github.example/mcp", words) }
		put := func(kind, name, doc string) map[string]any {
			return map[string]any{"kind": kind, "name": name, "op": "put", "doc": doc}
		}
		send := func(method, path, bearer string, body map[string]any, want int) []byte {
			t.Helper()
			var raw []byte
			if body != nil {
				raw, _ = json.Marshal(body)
			}
			code, out, _ := adminBytes(t, method, f.base+path, bearer, "application/json", raw)
			if code != want {
				t.Fatalf("%s %s = %d %s, want %d", method, path, code, out, want)
			}
			return out
		}

		for _, tc := range []struct {
			name string
			// revisions are the items of each revision, written by root.
			revisions [][]map[string]any
			publish   bool
			// want names the revisions whose digest each caller reads, and
			// "404" for a draft the caller may not read.
			want map[string]string
		}{
			{"a server changed twice", [][]map[string]any{{put("App", "github", github("One."))}, {put("App", "github", github("Two."))}}, false,
				map[string]string{"root": "1 2", "every-area": "1 2", "server-admins": "2", "the server's own admin": "2"}},
			{"another server in the first revision", [][]map[string]any{{put("App", "jira", draftApp("jira", "https://jira.example/mcp", "One."))}, {put("App", "github", github("Three."))}}, false,
				map[string]string{"root": "1 2", "every-area": "1 2", "server-admins": "2", "the server's own admin": "2"}},
			{"a server's removal", [][]map[string]any{{{"kind": "App", "name": "github", "op": "remove", "doc": ""}}}, false,
				map[string]string{"root": "1", "every-area": "1", "server-admins": "1", "the server's own admin": "1"}},
			{"a new server", [][]map[string]any{{put("App", "linear", draftApp("linear", "https://linear.example/mcp", "New."))}}, false,
				map[string]string{"root": "1", "every-area": "1", "server-admins": "1", "the server's own admin": "404"}},
			{"a role", [][]map[string]any{{put("Role", "team", draftRole("team", "Words."))}}, false,
				map[string]string{"root": "1", "every-area": "1", "a token that reads every area": "1", "the server's own admin": "404"}},
			{"a policy set", [][]map[string]any{{put("PolicySet", "guard", draftSet("guard"))}}, false,
				map[string]string{"root": "1", "every-area": "1", "a token that reads every area": "1", "the server's own admin": "404"}},
			{"a server and a role", [][]map[string]any{{put("App", "github", github("Four.")), put("Role", "team", draftRole("team", "Words."))}}, false,
				map[string]string{"root": "1", "every-area": "1", "the server's own admin": "404"}},
			{"a published change of a server", [][]map[string]any{{put("App", "github", github("Five."))}}, true,
				map[string]string{"root": "1", "every-area": "1", "server-admins": "1", "the server's own admin": "1"}},
		} {
			var made wireAnswer
			writes := [][]byte{send(http.MethodPost, "/v1/admin/drafts/check", f.root, map[string]any{"items": tc.revisions[0]}, http.StatusOK),
				send(http.MethodPost, "/v1/admin/drafts", f.root, map[string]any{"items": tc.revisions[0]}, http.StatusCreated)}
			if err := json.Unmarshal(writes[1], &made); err != nil {
				t.Fatal(err)
			}
			path := "/v1/admin/drafts/" + made.Draft.ID
			for i, items := range tc.revisions[1:] {
				writes = append(writes, send(http.MethodPut, path, f.root, map[string]any{"revision": i + 1, "items": items}, http.StatusOK))
			}
			for _, out := range append(writes, send(http.MethodGet, "/v1/admin/drafts?state=all", f.root, nil, http.StatusOK)) {
				if bytes.Contains(out, []byte(`"digest"`)) {
					t.Errorf("%s: a route other than the read of the draft answers a digest: %s", tc.name, out)
				}
			}
			if tc.publish {
				if code, a := f.publishAll(t, f.root, made.Draft.ID); code != http.StatusOK {
					t.Fatalf("%s: publish = %d %+v", tc.name, code, a)
				}
			}
			id, _ := strconv.ParseInt(made.Draft.ID, 10, 64)
			stored, err := f.app.store.Drafts().Revisions(context.Background(), id)
			if err != nil || len(stored) != len(tc.revisions) {
				t.Fatalf("%s: %d stored revisions, %v", tc.name, len(stored), err)
			}
			for who, bearer := range callers {
				if tc.want[who] == "404" {
					send(http.MethodGet, path, bearer, nil, http.StatusNotFound)
					continue
				}
				out := send(http.MethodGet, path, bearer, nil, http.StatusOK)
				var got struct {
					Revisions []map[string]any `json:"revisions"`
				}
				if err := json.Unmarshal(out, &got); err != nil || len(got.Revisions) != len(stored) {
					t.Fatalf("%s: %s reads %d revisions, %v", tc.name, who, len(got.Revisions), err)
				}
				var read []string
				for i, rev := range got.Revisions {
					n := strconv.Itoa(stored[i].Revision)
					if rev["revision"] != float64(stored[i].Revision) || rev["author"] == nil || rev["door"] != "api" || rev["created_at"] == nil {
						t.Errorf("%s: %s reads the revision %v", tc.name, who, rev)
					}
					switch digest, held := rev["digest"]; {
					case held && digest == stored[i].Digest:
						read = append(read, n)
					case held:
						t.Errorf("%s: %s reads the digest %v of revision %s, want the stored one or no field", tc.name, who, digest, n)
					case bytes.Contains(out, []byte(stored[i].Digest)):
						t.Errorf("%s: %s reads the digest of revision %s elsewhere in the answer", tc.name, who, n)
					}
				}
				if text := strings.Join(read, " "); text != tc.want[who] {
					t.Errorf("%s: %s reads the digests of the revisions %q, want %q", tc.name, who, text, tc.want[who])
				}
			}
		}
	})
}
