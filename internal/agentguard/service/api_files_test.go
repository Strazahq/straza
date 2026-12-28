package service

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
)

// fileReq is what `straza mcp` asks before it reads a file: the file's true
// path first, then the other names that led to it.
func fileReq(paths ...string) localapi.DecideRequest {
	return localapi.DecideRequest{
		Harness: bridgeLane, SendsFile: true, NativeTool: "play__bundle_upload",
		Event: policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolFileRead, Paths: paths, Workspace: "/home/kim/app"},
	}
}

const byRole = "No rule speaks of this file, so the role's access to the tool play__bundle_upload allows it."

// TestDecideSentFile pins how the read of a file that a tool call sends is
// decided. Every name of the file is held against every rule and the
// strictest answer counts. Only the default deny, where no rule and no module
// speaks of the file, gives way to the role's access, and the record says so.
// What needs a person or the server's look at the path is a refusal, and
// strazad is never asked.
func TestDecideSentFile(t *testing.T) {
	rule := func(id, effect, more, paths string) string {
		return "    - id: " + id + "\n      tools: [file.read]\n      paths: " + paths + "\n      effect: " + effect + "\n" + more
	}
	const (
		bundle = "/home/kim/app/build/app.aab"
		env    = "/home/kim/app/.env"
		link   = "/home/kim/app/settings"
		asks   = "Straza: the rule files/ask asks for an approval before this file is read, and a file that a tool sends cannot wait for one, so nothing was sent. " +
			"Tell the user that an administrator can change that rule to leave this file out and have the tool call itself wait for an approval."
		looks = "Straza: a rule with mode serverCheck asks the Straza server to check this read, and the path of a file that a tool sends stays on this machine, so nothing was sent. " +
			"Tell the user that an administrator can change that rule to leave this file out."
	)
	noEnv := rule("no-env", "deny", "      reason: \"Straza: secrets stay here\"\n", `{deny: ["**/.env"]}`)
	noLink := rule("no-link", "deny", "", `{deny: ["${workspace}/settings"]}`)
	work := rule("work", "allow", "", `{allow: ["${workspace}/**"]}`)
	for _, tc := range []struct {
		name, rules, rego string
		profile           string // the profile default, deny when empty
		paths             []string
		effect, rule      string
		reason            string
	}{
		{name: "no rule at all", rules: noEnv, paths: []string{bundle}, effect: "allow", reason: byRole},
		{name: "no rule, where local tools are allowed by default", rules: noEnv, profile: "allow", paths: []string{bundle}, effect: "allow"},
		{name: "a rule that allows it", rules: work, paths: []string{bundle}, effect: "allow", rule: "work"},
		{name: "a rule that denies it", rules: noEnv, paths: []string{env}, effect: "deny", rule: "no-env", reason: "Straza: secrets stay here"},
		{name: "a rule that denies it, over one that allows it", rules: work + noEnv, paths: []string{env}, effect: "deny", rule: "no-env", reason: "Straza: secrets stay here"},
		{name: "a rule for the true path behind a link", rules: work + noEnv, paths: []string{env, link}, effect: "deny", rule: "no-env", reason: "Straza: secrets stay here"},
		{name: "a rule for the name of the link", rules: work + noLink, paths: []string{bundle, link}, effect: "deny", rule: "no-link", reason: "Straza: blocked by policy rule files/no-link"},
		{name: "a rule that allows one name of two", rules: work, paths: []string{"/private/home/kim/app/build/app.aab", bundle}, effect: "allow", rule: "work"},
		{name: "a rule that asks for an approval", rules: rule("ask", "allow", "      mode: approve\n", `{allow: ["**/.env"]}`), paths: []string{env}, effect: "deny", rule: "ask",
			reason: asks},
		{name: "a question about one name of two", rules: work + rule("ask", "allow", "      mode: approve\n", `{allow: ["**/.env"]}`), paths: []string{env, link}, effect: "deny", rule: "ask",
			reason: asks},
		{name: "a rule that asks for an approval beside one that allows the file", rules: rule("ask", "allow", "      mode: approve\n", `{allow: ["**/.env"]}`) + work, paths: []string{env}, effect: "deny", rule: "ask", reason: asks},
		{name: "a rule that asks the server beside one that allows the file", rules: rule("look", "allow", "      mode: serverCheck\n", `{allow: ["**/.env"]}`) + rule("also", "allow", "", `{allow: ["**/.env"]}`), paths: []string{env}, effect: "deny", rule: "look", reason: looks},
		{name: "a rule that allows the file before one that asks the server", rules: rule("also", "allow", "", `{allow: ["**/.env"]}`) + rule("look", "allow", "      mode: serverCheck\n", `{allow: ["**/.env"]}`), paths: []string{env}, effect: "deny", rule: "also", reason: looks},
		{name: "a rule that asks for an approval and leaves the file out", rules: rule("ask", "allow", "      mode: approve\n", `{allow: ["**/*.pem"]}`), paths: []string{env}, effect: "allow", reason: byRole},
		{name: "a rule that asks the person", rules: rule("ask", "allow", "      mode: confirm\n", `{allow: ["**/.env"]}`), paths: []string{env}, effect: "deny", rule: "ask",
			reason: asks},
		{name: "a rule that asks the server", rules: rule("look", "allow", "      mode: serverCheck\n", `{allow: ["**/.env"]}`), paths: []string{env}, effect: "deny", rule: "look",
			reason: looks},
		{name: "a rule that asks the server about one name of two", rules: rule("look", "allow", "      mode: serverCheck\n", `{allow: ["**/.env"]}`) + work, paths: []string{link, env}, effect: "deny", rule: "look",
			reason: looks},
		{name: "a rule about the name of another tool", rules: "    - id: other\n      tools: [other]\n      toolNames: {allow: [Read]}\n      effect: allow\n", paths: []string{bundle}, effect: "allow", reason: byRole},
		{name: "a module that denies what no rule speaks of", rules: noLink, rego: `deny contains "no env files" if { endswith(input.event.paths[_], "/.env") }`,
			paths: []string{env}, effect: "deny", rule: "rego", reason: "Straza: no env files"},
		{name: "a module that denies one name of two", rules: noLink, rego: `deny contains "no env files" if { endswith(input.event.paths[_], "/.env") }`,
			paths: []string{bundle, env}, effect: "deny", rule: "rego", reason: "Straza: no env files"},
		{name: "a module that lets only a rule allow", rules: noLink, rego: `deny contains "only a rule may allow" if { input.decision.default }`,
			paths: []string{bundle}, effect: "deny", rule: "rego", reason: "Straza: only a rule may allow"},
		{name: "a module that fails", rules: noLink, rego: `v := 1 if { input.event.tool == "file.read" }
      v := 2 if { input.event.tool == "file.read" }
      deny contains "two values" if { v == 3 }`, paths: []string{bundle}, effect: "deny", rule: "rego"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := tc.profile
			if profile == "" {
				profile = policy.EffectDeny
			}
			f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, profile, nil, setDoc("files", tc.rules, tc.rego))}
			a, _ := testAPI(f, false)
			ans := decideVia(t, a, fileReq(tc.paths...))
			d := ans.Decision
			read := localapi.FileReadJudged
			if tc.reason == asks || tc.reason == looks {
				read = localapi.FileReadRefused
			}
			if ans.FileRead != read {
				t.Errorf("the service says %q of the read, want %q", ans.FileRead, read)
			}
			if d.Effect != tc.effect || d.RuleID != tc.rule || tc.reason != "" && d.Reason != tc.reason || ans.Journal.FailClosed ||
				d.Approve != nil || d.ServerCheck || d.Classify {
				t.Errorf("the read = %+v, want %s by %q for %q", d, tc.effect, tc.rule, tc.reason)
			}
			if len(f.decideCalls) != 0 {
				t.Errorf("strazad was asked about %+v", f.decideCalls)
			}
			rec := f.recorded()
			if len(rec) != 1 || rec[0].ceType != "straza.audit.tool" {
				t.Fatalf("the service wrote %d records, want one", len(rec))
			}
			data := rec[0].data
			if data["effect"] != tc.effect || data["ruleId"] != tc.rule || data["reason"] != d.Reason || data["tool"] != "file.read" || data["nativeTool"] != "play__bundle_upload" {
				t.Errorf("the record says %+v, want the decision", data)
			}
			raw, _ := json.Marshal(data)
			name := tc.paths[0][strings.LastIndex(tc.paths[0], "/")+1:]
			if paths, _ := data["paths"].([]string); !slices.Equal(paths, []string{name}) || strings.Contains(string(raw), "kim/") || strings.Contains(string(raw), "/app") {
				t.Errorf("the record keeps %s, want the name %q and no path", raw, name)
			}
		})
	}
}

// TestDecideSentFileSpellings pins that a rule holds for a file whose name
// macOS keeps in the other Unicode form than the rule is typed in: composed or
// decomposed, in a folder or in the name, and below the workspace. An allow
// typed in one form gives no deny of the other away.
func TestDecideSentFileSpellings(t *testing.T) {
	const composed, decomposed = "pr\u00edstupy", "pri\u0301stupy"
	rule := func(effect, paths string) string {
		return "    - id: keys\n      tools: [file.read]\n      paths: {" + effect + ": [\"" + paths + "\"]}\n      effect: " + effect + "\n"
	}
	for _, tc := range []struct {
		name, rules, path, workspace string
		effect                       string
	}{
		{"a composed rule, a decomposed folder", rule("deny", "**/"+composed+"/**"), "/Users/kim/app/" + decomposed + "/key.txt", "/Users/kim/app", "deny"},
		{"a decomposed rule, a composed folder", rule("deny", "**/"+decomposed+"/**"), "/Users/kim/app/" + composed + "/key.txt", "/Users/kim/app", "deny"},
		{"a composed rule, a decomposed name", rule("deny", "**/"+composed+".txt"), "/Users/kim/app/" + decomposed + ".txt", "/Users/kim/app", "deny"},
		{"the same form", rule("deny", "**/"+composed+"/**"), "/Users/kim/app/" + composed + "/key.txt", "/Users/kim/app", "deny"},
		{"both forms in one path", rule("deny", "/Users/"+composed+"/"+composed+"/*"), "/Users/" + composed + "/" + decomposed + "/key.txt", "/Users/" + composed, "deny"},
		{"below a workspace of the other form", rule("deny", "${workspace}/secret/**"), "/Users/" + decomposed + "/secret/key.txt", "/Users/" + composed, "deny"},
		{"below a workspace in the other form than the rule", rule("deny", "${workspace}/"+composed+"/**"), "/Users/" + decomposed + "/" + decomposed + "/key.txt", "/Users/" + decomposed, "deny"},
		{"an allow in the other form", rule("allow", "**/"+composed+"/**"), "/Users/kim/app/" + decomposed + "/key.txt", "/Users/kim/app", "allow"},
		{"another name", rule("deny", "**/pristupy/**"), "/Users/kim/app/" + decomposed + "/key.txt", "/Users/kim/app", "allow"},
	} {
		f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, nil, setDoc("files", tc.rules, ""))}
		a, _ := testAPI(f, false)
		req := fileReq(tc.path)
		req.Event.Workspace = tc.workspace
		if d := decideVia(t, a, req).Decision; d.Effect != tc.effect {
			t.Errorf("%s: the read = %s, %q, want %s", tc.name, d.Effect, d.Reason, tc.effect)
		}
	}
}

// TestDecideSentFileReason pins that the record of such a read says no place
// also where a Rego module quotes one: any path of the file in any spelling,
// as text, quoted or in a list, and the folder of the harness.
func TestDecideSentFileReason(t *testing.T) {
	const real, link = "/home/kim/app/pri\u0301stupy/.env", "/home/kim/app/settings"
	for _, tc := range []struct{ name, deny, said, kept string }{
		{"a path", `deny contains sprintf("%s holds secrets", [input.event.paths[0]]) if { endswith(input.event.paths[0], "/.env") }`,
			"Straza: " + real + " holds secrets", "Straza: .env holds secrets"},
		{"the path in its other form", `deny contains sprintf("%s holds secrets", [input.event.paths[0]]) if { contains(input.event.paths[0], "pr\u00edstupy") }`,
			"Straza: /home/kim/app/pr\u00edstupy/.env holds secrets", "Straza: .env holds secrets"},
		{"the path of the link", `deny contains sprintf("%s leads to secrets", [input.event.paths[0]]) if { endswith(input.event.paths[0], "/settings") }`,
			"Straza: " + link + " leads to secrets", "Straza: .env leads to secrets"},
		{"a quoted path twice", `deny contains sprintf("%q is %q", [input.event.paths[0], input.event.paths[0]]) if { endswith(input.event.paths[0], "/settings") }`,
			`Straza: "` + link + `" is "` + link + `"`, `Straza: ".env" is ".env"`},
		{"the folder", `deny contains sprintf("nothing leaves %s", [input.event.workspace]) if { true }`,
			"Straza: nothing leaves /home/kim/app", "Straza: nothing leaves app"},
	} {
		f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, nil, setDoc("files", "    - id: x\n      tools: [file.read]\n      paths: {deny: [\"**/none\"]}\n      effect: deny\n", tc.deny))}
		a, _ := testAPI(f, false)
		if d := decideVia(t, a, fileReq(real, link)).Decision; d.Effect != policy.EffectDeny || d.Reason != tc.said {
			t.Errorf("%s: the agent reads %s, %q, want %q", tc.name, d.Effect, d.Reason, tc.said)
		}
		data := f.recorded()[0].data
		if raw, _ := json.Marshal(data); data["reason"] != tc.kept || strings.Contains(string(raw), "/home/kim") {
			t.Errorf("%s: the record says %s, want the reason %q", tc.name, raw, tc.kept)
		}
	}
}

// TestPlaceless pins the forms of a Windows path that a module may write, and
// that the text never grows by the name.
func TestPlaceless(t *testing.T) {
	win := policy.Event{Paths: []string{`C:\Users\kim\app\.env`}, Workspace: `C:\Users\kim\app`}
	short := policy.Event{Paths: []string{"/a/" + strings.Repeat("n", 200) + ".env", "/a/l"}, Workspace: "/a"}
	for _, tc := range []struct {
		name         string
		ev           policy.Event
		reason, want string
	}{
		{"as it is", win, `no C:\Users\kim\app\.env`, "no .env"},
		{"quoted", win, `no "C:\\Users\\kim\\app\\.env"`, `no ".env"`},
		{"with slashes", win, "no C:/Users/kim/app/.env in C:/Users/kim/app", "no .env in app"},
		{"another file of the folder", win, `not beside C:\Users\kim\app\next`, `not beside app\next`},
		{"a link shorter than the name", short, "no /a/l", "no l"},
		{"no path in it", win, "no env files", "no env files"},
		{"no path at all", policy.Event{Paths: []string{""}}, "why", "why"},
	} {
		if got := placeless(tc.reason, tc.ev); got != tc.want {
			t.Errorf("%s: placeless = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestDecideSaysItJudgedTheFile pins the word without which the bridge sends no
// file, also on an answer that no policy gave, and that no other read gets it.
func TestDecideSaysItJudgedTheFile(t *testing.T) {
	hook := fileReq("/home/kim/app/app.aab")
	hook.SendsFile = false
	for name, tc := range map[string]struct {
		req    localapi.DecideRequest
		double *apiDouble
		want   string
	}{
		"a policy":      {fileReq("/home/kim/app/app.aab"), &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, nil)}, localapi.FileReadJudged},
		"no policy":     {fileReq("/home/kim/app/app.aab"), &apiDouble{session: liveSession(), policyErr: errors.New("no snapshot")}, localapi.FileReadJudged},
		"a hook's read": {hook, &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, nil)}, ""},
	} {
		a, _ := testAPI(tc.double, false)
		if got := decideVia(t, a, tc.req).FileRead; got != tc.want {
			t.Errorf("%s: the service says %q, want %q", name, got, tc.want)
		}
	}
}

// TestDecideSentFileOnly pins that the role's access allows nothing but the
// read of a named file for a call: not a read of the harness's own, not
// another kind of tool or event, and not a read that names no file.
func TestDecideSentFileOnly(t *testing.T) {
	for name, edit := range map[string]func(*localapi.DecideRequest){
		"a read of the harness": func(r *localapi.DecideRequest) { r.SendsFile = false },
		"a write":               func(r *localapi.DecideRequest) { r.Event.Tool = policy.ToolFileWrite },
		"a command":             func(r *localapi.DecideRequest) { r.Event.Tool = policy.ToolShellExec },
		"a permission request":  func(r *localapi.DecideRequest) { r.Event.Kind = policy.EventPermissionRequest },
		"no path":               func(r *localapi.DecideRequest) { r.Event.Paths = nil },
	} {
		f := &apiDouble{session: liveSession(), maxAge: 900, policy: openedPolicy(t, policy.EffectDeny, nil)}
		a, _ := testAPI(f, false)
		req := fileReq("/home/kim/app/app.aab")
		edit(&req)
		if d := decideVia(t, a, req).Decision; d.Effect != policy.EffectDeny || !d.Default {
			t.Errorf("%s = %+v, want the default deny", name, d)
		}
	}
}

// TestDecideSentFileSession pins whose session decides the read: the one that
// the call itself will get, that of the bridge's harness process, and a new
// one where the harness holds none. A hook's decide names no process and
// starts nothing.
func TestDecideSentFileSession(t *testing.T) {
	send := func(a *api, req localapi.DecideRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(req)
		r := httptest.NewRequest(http.MethodPost, localapi.BaseURL+decideRoute(req), strings.NewReader(string(raw)))
		r.Header.Set(localapi.HeaderHarnessProcess, p1)
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, asCaller(r, "1000"))
		return w
	}
	hook := fileReq("/home/kim/app/app.aab")
	hook.SendsFile = false
	for _, tc := range []struct {
		name    string
		req     localapi.DecideRequest
		process string
		calls   int
		status  int
	}{
		{"a file of a call", fileReq("/home/kim/app/app.aab"), p1, 2, http.StatusOK},
		{"a hook", hook, "", 1, http.StatusConflict},
	} {
		f := &apiDouble{session: liveSession(), maxAge: 900, engine: apiEngine(t, apiOfflineDoc, 900), liveErr: &Refused{Status: http.StatusConflict, Sentence: noSessionSentence}}
		a, _ := testAPI(f, false)
		if w := send(a, tc.req); w.Code != tc.status {
			t.Errorf("%s: decide = %d %s, want %d", tc.name, w.Code, w.Body.String(), tc.status)
		}
		if len(f.sessionCalls) != tc.calls || f.sessionCalls[0].caller.Process != tc.process || f.sessionCalls[0].start || f.sessionCalls[len(f.sessionCalls)-1].start != (tc.calls == 2) {
			t.Errorf("%s: the service looked up %+v", tc.name, f.sessionCalls)
		}
	}
	// A revoked window refuses, and the record of it keeps no path either.
	s := liveSession()
	f := &apiDouble{session: s, sessionErr: &Refused{Status: http.StatusForbidden, Sentence: "session revoked (by an admin)."}}
	a, _ := testAPI(f, false)
	if w := send(a, fileReq("/home/kim/app/app.aab")); w.Code != http.StatusForbidden || refusalOf(t, w) != "session revoked (by an admin)." {
		t.Errorf("a revoked window = %d %s", w.Code, w.Body.String())
	}
	if rec := f.recorded(); len(rec) != 1 || rec[0].data["ruleId"] != "revoked" || !slices.Equal(rec[0].data["paths"].([]string), []string{"app.aab"}) || rec[0].data["workspace"] != nil {
		t.Errorf("the service recorded %+v", rec)
	}
}

// TestSentFileName pins the one part of a path that a record keeps.
func TestSentFileName(t *testing.T) {
	for path, want := range map[string]string{"/home/kim/app/app.aab": "app.aab", `C:\Users\kim\app\a.png`: "a.png", `\\files\team\a.png`: "a.png", "a.png": "a.png"} {
		if got := sentFileName([]string{path, "/other/name"}); !slices.Equal(got, []string{want}) {
			t.Errorf("sentFileName(%q) = %q, want %q", path, got, want)
		}
	}
	if sentFileName(nil) != nil {
		t.Error("no path has a name")
	}
}

// TestProxyFiles pins the lane of a request with files: the session its header
// names while the service holds it, and the lookup of every other request when
// the service does not know it. The header never reaches strazad, and only
// such a request takes the transport for uploads.
func TestProxyFiles(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		lookups  int
		upload   bool
	}{
		{"a held session", "held", 0, true},
		{"a session it does not hold", "unknown", 1, true},
		{"a request without files", "", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var files []string
			f, _ := proxyDouble(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(filesend.HeaderSession) != "" {
					t.Error("strazad got the header that is for the service")
				}
				files = r.Header.Values(filesend.HeaderFiles)
				_, _ = io.WriteString(w, "ok")
			})
			uploads := 0
			f.uploads = roundTrip(func(r *http.Request) (*http.Response, error) { uploads++; return f.transport.RoundTrip(r) })
			f.fileID = "held"
			a, _ := testAPI(f, false)
			r := proxyReq(http.MethodPost, localapi.RouteMCP, "the call and the files")
			r.Header.Set(filesend.HeaderFiles, "1")
			if tc.id != "" {
				r.Header.Set(filesend.HeaderSession, tc.id)
			}
			w := httptest.NewRecorder()
			a.routes().ServeHTTP(w, asCaller(r, "1000"))
			if w.Code != http.StatusOK || len(f.sessionCalls) != tc.lookups || (uploads == 1) != tc.upload {
				t.Errorf("the request answered %d after %d lookups and %d uploads", w.Code, len(f.sessionCalls), uploads)
			}
			if !slices.Equal(files, []string{"1"}) {
				t.Errorf("strazad got %s: %q", filesend.HeaderFiles, files)
			}
		})
	}
}
