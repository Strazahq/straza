package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// objectsDraftServer serves the objects draft route of app behind the
// server admin guard, as the route table registers it.
func objectsDraftServer(t *testing.T, app *App) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/admin/apps/{id}/objects/draft", app.requireServerAdmin(app.handleAppObjectsDraft))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestAppObjectsDraft pins the pre-fill route: a server whose tools carry
// no mark, one that is not running and one whose marks break a rule are
// refused with the sentence that says what to do; a server whose pinned
// block already matches its marks gets nothing to draft; and otherwise one
// draft of the api door opens whose server put is the live manifest with
// the declared block, keeping the pinned plural and every pinned mark
// stricter than the server's.
func TestAppObjectsDraft(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	route := objectsDraftServer(t, app)
	twoListers, _ := objectsUpstream(t, map[string]mcp.Meta{"whoami": {"ai.straza/lists-objects": map[string]any{"type": "repo"}}})
	marked, _ := objectsUpstream(t, nil)
	plain := startEchoUpstream(t)

	install := func(name, url, block string) {
		t.Helper()
		body := strings.Replace(objectsManifest(url, block), "name: repos}", "name: "+name+"}", 1)
		var out map[string]any
		if code := rawReq(t, "POST", base+"/v1/admin/apps", bearer, "application/yaml", []byte(body), &out); code != http.StatusCreated {
			t.Fatalf("install %s = %d %v", name, code, out)
		}
		waitAppStatus(t, base, bearer, name, "running")
	}
	install("plain", plain.URL, "")
	install("faulty", twoListers.URL, "")
	install("stopped", marked.URL, "")
	install("unpinned", marked.URL, "")
	install("matching", marked.URL, pinnedRepos)
	install("stricter", marked.URL, `  objects:
    type: repo
    plural: repositories
    list: {tool: repo_list}
    tools:
      repo_read: all
`)
	if code := adminReq(t, "POST", base+"/v1/admin/apps/stopped/disable", bearer, nil, nil); code != http.StatusOK {
		t.Fatalf("disable = %d", code)
	}

	refusals := []struct {
		app, want string
		code      int
	}{
		{"nothing", "unknown server", http.StatusNotFound},
		{"plain", "plain declares no objects: none of its tools carries an ai.straza/object mark. Write straza.objects in its manifest by hand, or ask the server's author to mark its tools.", http.StatusConflict},
		{"stopped", "stopped is not running, so Straza cannot read its tool marks. Start it, then draft again.", http.StatusConflict},
		{"faulty", "faulty marks 2 listing tools: repo_list, whoami. A server has one listing tool, so its author must keep the ai.straza/lists-objects mark on one of them. Fix the marks on the server, or write straza.objects in its manifest by hand.", http.StatusConflict},
	}
	for _, tc := range refusals {
		var out map[string]any
		if code := adminReq(t, "POST", route+"/v1/admin/apps/"+tc.app+"/objects/draft", bearer, nil, &out); code != tc.code || out["error"] != tc.want {
			t.Errorf("%s: draft = %d %v, want %d %q", tc.app, code, out, tc.code, tc.want)
		}
	}

	var same map[string]any
	if code := adminReq(t, "POST", route+"/v1/admin/apps/matching/objects/draft", bearer, nil, &same); code != http.StatusOK ||
		same["unchanged"] != true || same["sentence"] != "matching's pinned repos already match its marks. Nothing to draft." {
		t.Errorf("matching: draft = %d %v, want 200 unchanged", code, same)
	}

	declared := manager.ObjectsSpec{Type: "repo",
		List: manager.ObjectListSpec{Tool: "repo_list", Attributes: []manager.ObjectAttribute{{Name: "area", SetBy: "org"}}},
		Tools: map[string]manager.ToolReach{
			"repo_read": {Reach: manager.ReachArgument, Argument: "repo"},
			"whoami":    {Reach: manager.ReachNone},
		}}
	stricter := declared
	stricter.Plural = "repositories"
	stricter.Tools = map[string]manager.ToolReach{"repo_read": {Reach: manager.ReachAll}, "whoami": {Reach: manager.ReachNone}}
	for name, want := range map[string]manager.ObjectsSpec{"unpinned": declared, "stricter": stricter} {
		var out struct {
			Draft   draftPayload `json:"draft"`
			Verdict struct {
				Refused []map[string]any `json:"refused"`
			} `json:"verdict"`
		}
		if code := adminReq(t, "POST", route+"/v1/admin/apps/"+name+"/objects/draft", bearer, nil, &out); code != http.StatusCreated || len(out.Verdict.Refused) > 0 {
			t.Errorf("%s: draft = %d refused %v, want 201 with nothing refused", name, code, out.Verdict.Refused)
			continue
		}
		d := out.Draft
		if d.Door != "api" || d.Note != "" || len(d.Items) != 1 ||
			d.Items[0].Kind != "App" || d.Items[0].Name != name || d.Items[0].Op != "put" {
			t.Errorf("%s: draft = %+v, want one App put of the api door with no note", name, d)
			continue
		}
		mf, err := manager.Parse([]byte(d.Items[0].Doc))
		if err != nil {
			t.Errorf("%s: the drafted manifest does not parse: %v", name, err)
			continue
		}
		if mf.Straza.Objects == nil || !reflect.DeepEqual(*mf.Straza.Objects, want) {
			t.Errorf("%s: drafted objects = %+v, want %+v", name, mf.Straza.Objects, want)
		}
		row, err := app.store.Apps().GetByName(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		live, _ := manager.FromJSON(row.Manifest)
		live.Straza.Objects, mf.Straza.Objects = nil, nil
		if a, b := objectsTestJSON(t, live), objectsTestJSON(t, mf); a != b {
			t.Errorf("%s: the drafted manifest differs from live beyond objects:\n%s\n%s", name, b, a)
		}
	}
}

// TestAppObjectsDraftOfAnUnreadServer pins the answer for a server that runs
// and whose tool list Straza could not read, here one on per-user sign-in
// that answers its tool list only to a caller's credential: the draft route
// says that the list was not read and where the reason stands, and never
// that the server is not running, which would send an administrator to start
// a server that runs. A stop of the same server gets that sentence.
func TestAppObjectsDraftOfAnUnreadServer(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, withOAuthGithub(startOAuthProviderMock(t, 0)))
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	route := objectsDraftServer(t, app)
	inner, err := url.Parse(markedUpstream(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(inner)
	var asked atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(`"tools/list"`)) && r.Header.Get("Authorization") == "" {
			asked.Add(1)
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(up.Close)
	var installed map[string]any
	if code := rawReq(t, "POST", base+"/v1/admin/apps", bearer, "application/yaml", []byte(oauthManifest(up.URL)), &installed); code != http.StatusCreated {
		t.Fatalf("install = %d %v", code, installed)
	}
	waitAppStatus(t, base, bearer, "github", "degraded")
	if asked.Load() == 0 {
		t.Fatal("control: Straza never asked the server for its tools")
	}

	draft := func(want string) {
		t.Helper()
		var out map[string]any
		if code := adminReq(t, "POST", route+"/v1/admin/apps/github/objects/draft", bearer, nil, &out); code != http.StatusConflict || out["error"] != want {
			t.Errorf("draft = %d %v, want 409 %q", code, out, want)
		}
	}
	draft("github: its tool list was not read yet. An administrator reads why with strazactl apps show github")
	if code := adminReq(t, "POST", base+"/v1/admin/apps/github/disable", bearer, nil, nil); code != http.StatusOK {
		t.Fatalf("disable = %d", code)
	}
	draft("github is not running, so Straza cannot read its tool marks. Start it, then draft again.")
}

// markedUpstream is an MCP server with a listing tool and n more tools that
// each carry an ai.straza/object mark, and answers its address.
func markedUpstream(t *testing.T, n int) string {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "marked", Version: "1.0.0"}, nil)
	type noArgs struct{}
	answer := func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "[]"}}}, nil, nil
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "repo_list", Description: "list repos", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Meta: mcp.Meta{"ai.straza/lists-objects": map[string]any{"type": "repo"}}}, answer)
	for i := range n {
		mcp.AddTool(srv, &mcp.Tool{Name: fmt.Sprintf("repo_tool_%04d", i), Description: "a repo tool",
			Meta: mcp.Meta{"ai.straza/object": map[string]any{"type": "repo", "reach": "none"}}}, answer)
	}
	up := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(up.Close)
	return up.URL
}

// TestAppObjectsDraftReadsTheYAML pins that the pre-fill route reads the
// manifest it drafts against the limits of a draft's YAML before intake, as
// the drafts routes read a body: 1,000 marked tools open a draft, and 1,001
// are refused with the draft.yaml sentence of a mapping of more than 1,000
// keys, since each marked tool is a key of straza.objects.tools, and open
// none.
func TestAppObjectsDraftReadsTheYAML(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	bearer := loginDeviceFlow(t, base, "kim", "hunter2!")
	route := objectsDraftServer(t, app)
	tooMany := regexp.MustCompile(`^The mapping at line \d+ holds more than 1,000 keys\. Split it into smaller mappings\.$`)
	countDrafts := func() int {
		t.Helper()
		rows, err := app.store.Drafts().List(context.Background(), store.DraftFilter{}, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	cases := []struct {
		name         string
		tools        int
		code, opened int
	}{
		{"thousand", 1000, http.StatusCreated, 1},
		{"overflow", 1001, http.StatusUnprocessableEntity, 0},
	}
	for _, tc := range cases {
		body := strings.Replace(objectsManifest(markedUpstream(t, tc.tools), ""), "name: repos}", "name: "+tc.name+"}", 1)
		var installed map[string]any
		if code := rawReq(t, "POST", base+"/v1/admin/apps", bearer, "application/yaml", []byte(body), &installed); code != http.StatusCreated {
			t.Fatalf("install %s = %d %v", tc.name, code, installed)
		}
		waitAppStatus(t, base, bearer, tc.name, "running")
		before := countDrafts()
		var out struct {
			Error    string `json:"error"`
			Findings []struct {
				Code string `json:"code"`
			} `json:"findings"`
			Verdict struct {
				Refused []struct {
					Code string `json:"code"`
				} `json:"refused"`
			} `json:"verdict"`
		}
		code := adminReq(t, "POST", route+"/v1/admin/apps/"+tc.name+"/objects/draft", bearer, nil, &out)
		if code != tc.code {
			t.Errorf("%s: draft = %d %+v, want %d", tc.name, code, out, tc.code)
		}
		for _, f := range out.Verdict.Refused {
			if f.Code == "draft.yaml" {
				t.Errorf("%s: the verdict refuses draft.yaml, want intake to refuse it before a draft opens", tc.name)
			}
		}
		if tc.code == http.StatusUnprocessableEntity && (!tooMany.MatchString(out.Error) || len(out.Findings) != 1 || out.Findings[0].Code != "draft.yaml") {
			t.Errorf("%s: refusal = %q %+v, want the draft.yaml sentence of a mapping of more than 1,000 keys alone", tc.name, out.Error, out.Findings)
		}
		if opened := countDrafts() - before; opened != tc.opened {
			t.Errorf("%s: %d drafts opened, want %d", tc.name, opened, tc.opened)
		}
	}
}

func objectsTestJSON(t *testing.T, m manager.Manifest) string {
	t.Helper()
	s, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	return s
}
