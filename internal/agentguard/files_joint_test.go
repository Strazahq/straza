package agentguard_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/service"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/logging"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/server"
	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// fileAPI is a REST API that takes files. hold, when set, runs with each
// request before its body is read to the end.
type fileAPI struct {
	*httptest.Server
	mu   sync.Mutex
	hold func(r *http.Request)
	got  []apiFile
}

// apiFile is one request as the API saw it.
type apiFile struct {
	path  string
	bytes int64
	sum   [32]byte
	whole bool
}

func newFileAPI(t *testing.T) *fileAPI {
	a := &fileAPI{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		hold := a.hold
		a.mu.Unlock()
		if hold != nil {
			hold(r)
		}
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		got := apiFile{path: r.URL.Path, bytes: n, whole: err == nil}
		copy(got.sum[:], h.Sum(nil))
		a.mu.Lock()
		a.got = append(a.got, got)
		a.mu.Unlock()
		_, _ = io.WriteString(w, "stored")
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *fileAPI) holds(hold func(r *http.Request)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hold = hold
}

func (a *fileAPI) take() []apiFile {
	a.mu.Lock()
	defer a.mu.Unlock()
	got := a.got
	a.got = nil
	return got
}

// jointRig is a real strazad behind a reverse proxy written in Go, a real
// `straza service` with kim enrolled, and a real `straza mcp` in a project
// folder with a harness in front of it.
type jointRig struct {
	t       *testing.T
	base    string // of the proxy, which every client uses
	front   *httptest.Server
	project string
	st      store.Store
	api     *fileAPI
	harness *mcp.ClientSession
	admin   string // the login token of an administrator who may approve

	mu      sync.Mutex
	limit   int64 // the most bytes of a body that the proxy takes, 0 for no limit
	uploads int   // the requests with files that the proxy saw
}

// jointApp is the server document of the REST server files.
func jointApp(base string) string {
	doc := `apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: files}
server: {name: straza.test/files, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: ` + fmt.Sprintf("%q", base) + `
      tools:
`
	for _, name := range []string{"raw_up", "hold_up", "deny_up"} {
		doc += `        - name: ` + name + `
          access: write
          description: Sends a file.
          request: {method: POST, path: /` + name + `, encoding: raw}
          body:
            type: string
            x-straza-file: {types: [application/zip, text/plain], maxBytes: 400000000}
`
	}
	return doc + `        - name: json_up
          access: write
          description: Sends pictures in a list.
          request: {method: POST, path: /json_up}
          body:
            type: object
            properties:
              note: {type: string}
              pics:
                type: array
                items:
                  type: object
                  properties:
                    data:
                      type: string
                      x-straza-file: {types: [text/plain], maxBytes: 1000000, as: dataUrl}
                  required: [data]
`
}

// jointPolicy has rules for the server's tools and for the files on the
// machine.
const jointPolicy = `apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: {name: files-rules}
spec:
  match: {roles: [files-users]}
  rules:
    - id: files-allow
      tools: [mcp.call]
      apps: [files]
      toolNames: {allow: [raw_up, json_up]}
      effect: allow
    - id: files-hold
      tools: [mcp.call]
      apps: [files]
      toolNames: {allow: [hold_up]}
      effect: allow
      mode: approve
      approve: {roles: [files-approvers], timeoutSeconds: 60, retryTTLSeconds: 60}
    - id: files-deny
      tools: [mcp.call]
      apps: [files]
      toolNames: {deny: [deny_up]}
      effect: deny
      reason: "No file leaves this week"
    - id: no-keys
      tools: [file.read]
      paths: {deny: ["**/pr\u00edstupy/**", "**/*.pem"]}
      effect: deny
      reason: "Straza: secrets stay here"
    - id: ask-first
      tools: [file.read]
      paths: {allow: ["**/ask/**"]}
      effect: allow
      mode: approve
      approve: {roles: [files-approvers]}
`

func newJointRig(t *testing.T) *jointRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a service in user mode runs on Linux and macOS alone")
	}
	r := &jointRig{t: t, api: newFileAPI(t)}
	// The socket's path has to stay short, and t.TempDir names the test.
	home, err := os.MkdirTemp("", "straza-joint-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("STRAZA_HOME", home)
	t.Setenv("STRAZA_SYSTEM", filepath.Join(home, "system"))
	socket, state, _ := localapi.Paths(home)
	if agentguard.NewServiceClient().Socket() != socket || agentguard.ManagedInstalled() {
		t.Fatal("the clients of this test would reach the machine's own Straza")
	}
	r.startStrazad()
	r.startService(home, socket, state)

	r.project = filepath.Join(t.TempDir(), "project")
	person := filepath.Join(home, "person")
	for _, dir := range []string{r.project, person} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", person)
	t.Chdir(r.project)
	ctx, cancel := context.WithCancel(context.Background())
	ct, st := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- agentguard.RunMCPProxyOver(ctx, "claude-code", "", st) }()
	t.Cleanup(func() { cancel(); <-done })
	if r.harness, err = mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).Connect(ctx, ct, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *jointRig) startStrazad() {
	t := r.t
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()
	to, _ := url.Parse("http://" + addr)
	proxy := httputil.NewSingleHostReverseProxy(to)
	proxy.FlushInterval = -1
	proxy.Transport = &http.Transport{ExpectContinueTimeout: 10 * time.Second}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		if strings.HasPrefix(req.Header.Get("Content-Type"), "multipart/related") {
			r.uploads++
		}
		over := r.limit > 0 && req.ContentLength > r.limit
		r.mu.Unlock()
		if over {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = io.WriteString(w, "<html><h1>413 Request Entity Too Large</h1></html>")
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	r.base, r.front = front.URL, front
	dir := eventstest.Dir(t)
	cfg := config.Config{
		Profile: config.ProfileStandalone, DataDir: dir,
		Server: config.Server{Listen: addr, PublicURL: r.base},
		Log:    config.Log{Level: "error", Format: "json"},
		Store:  config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(dir, "straza.db")},
		Events: config.Events{Embedded: true},
		Governance: config.Governance{OfflineGraceTTL: 15 * time.Minute, LocalToolDefault: config.EffectDeny,
			AuditBackpressure: config.BackpressureDrop},
		Apps: config.Apps{HealthInterval: time.Hour, AllowLoopbackUpstreams: true},
	}
	storetest.SeedSQLite(t, cfg.SQLitePath())
	ctx, cancel := context.WithCancel(context.Background())
	app, err := server.New(ctx, cfg, logging.New(cfg.Log, io.Discard))
	if err != nil {
		cancel()
		t.Fatalf("server.New: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("strazad did not stop")
		}
		front.CloseClientConnections()
		front.Close()
	})
	r.wait("strazad to answer", func() bool {
		resp, err := http.Get(r.base + "/healthz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	if r.st, err = store.Open(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.st.Close() })
	kek, err := secrets.LoadOrCreateKEK(cfg.KEKFile())
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := authn.NewTokenService(ctx, r.st.SigningKeys(), kek, r.base, 0)
	if err != nil {
		t.Fatal(err)
	}
	bg := context.Background()
	ann, err := r.st.Users().Create(bg, store.User{Username: "ann", Email: "ann@x.io"})
	if err != nil {
		t.Fatal(err)
	}
	approvers, err := r.st.Roles().Create(bg, store.Role{Name: "files-approvers", Kind: store.RoleKindApprover})
	if err != nil {
		t.Fatal(err)
	}
	r.assign(ann, server.AdminRole)
	r.assign(ann, approvers.Name)
	if r.admin, err = tokens.MintIDToken(ann.ID, "strazactl", time.Hour, ann.Username, ann.Email); err != nil {
		t.Fatal(err)
	}
	r.do("POST", "/v1/admin/apps", "application/yaml", jointApp(r.api.URL), http.StatusCreated)
	r.do("POST", "/v1/admin/roles", "application/json", `{"name":"files-users","server":"files","tools":["*"]}`, http.StatusCreated)
	r.do("PUT", "/v1/admin/policies", "application/yaml", jointPolicy, http.StatusCreated)
	r.do("POST", "/v1/admin/policies/files-rules/activate", "application/json", `{"status":"active"}`, http.StatusOK)
	hash, err := storetest.PasswordHash("hunter2!")
	if err != nil {
		t.Fatal(err)
	}
	kim, err := r.st.Users().Create(bg, store.User{Username: "kim", Email: "kim@x.io", PasswordHash: hash})
	if err != nil {
		t.Fatal(err)
	}
	r.assign(kim, "files-users")
}

func (r *jointRig) assign(u store.User, role string) {
	r.t.Helper()
	row, err := r.st.Roles().GetByName(context.Background(), role)
	if err == nil {
		_, err = r.st.Roles().Assign(context.Background(), store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: u.ID, RoleID: row.ID})
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// do makes one admin request and returns the answer, which must have status.
func (r *jointRig) do(method, path, kind, body string, status int) []byte {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.base+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+r.admin)
	req.Header.Set("Content-Type", kind)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != status {
		r.t.Fatalf("%s %s = %d %s", method, path, resp.StatusCode, raw)
	}
	return raw
}

func (r *jointRig) wait(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("waited 20 s for %s", what)
		}
	}
}

func (r *jointRig) startService(home, socket, state string) {
	t := r.t
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- service.Run(ctx, service.Options{Socket: socket, StateDir: state, UserMode: true,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Ready: func() { close(ready) }})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("the service did not stop")
		}
	})
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("the service stopped before it listened: %v", err)
	}
	ectx, ecancel := context.WithTimeout(context.Background(), time.Minute)
	defer ecancel()
	res, err := localapi.NewClient(home).Enroll(ectx, localapi.EnrollRequest{ServerURL: r.base}, func(ev localapi.EnrollEvent) {
		if ev.Event == localapi.EnrollCode {
			resp, err := http.PostForm(r.base+"/oidc/device", url.Values{"user_code": {ev.UserCode}, "username": {"kim"}, "password": {"hunter2!"}})
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	})
	if err != nil || res.Username != "kim" {
		t.Fatalf("enroll: %+v, %v", res, err)
	}
}

// file writes a file of n bytes that shows a zip file, and returns its
// SHA-256.
func (r *jointRig) file(name string, n int) [32]byte {
	r.t.Helper()
	b := bytes.Repeat([]byte("0123456789abcde\n"), n/16+1)[:n]
	copy(b, "PK\x03\x04")
	path := filepath.Join(r.project, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, b, 0o600)); err != nil {
		r.t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// call makes one tool call as the agent and returns what it reads.
func (r *jointRig) call(name string, args any) (string, bool) {
	res, err := r.harness.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	var rpc *jsonrpc.Error
	switch {
	case errors.As(err, &rpc):
		return rpc.Message, false
	case err != nil:
		return err.Error(), false
	}
	var out strings.Builder
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			out.WriteString(text.Text)
		}
	}
	return out.String(), !res.IsError
}

// TestFilesWithRealStrazad runs `straza mcp`, `straza service` and strazad
// with one another, over a reverse proxy written in Go: a file goes from the
// project to the API, and each side's refusals reach the agent whole.
func TestFilesWithRealStrazad(t *testing.T) {
	r := newJointRig(t)
	body := func(name string) map[string]any { return map[string]any{"body": name} }
	var listed *mcp.ListToolsResult
	r.wait("the tools", func() bool {
		var err error
		listed, err = r.harness.ListTools(context.Background(), nil)
		return err == nil && len(listed.Tools) > 3
	})
	for _, tool := range listed.Tools {
		if raw, _ := json.Marshal(tool); bytes.Contains(raw, []byte("x-straza-file")) {
			t.Errorf("the harness sees the mark of %s", tool.Name)
		}
	}

	t.Run("a file", func(t *testing.T) {
		sum := r.file("build/app.zip", 50_000_000)
		said, ok := r.call("files__raw_up", body("build/app.zip"))
		got := r.api.take()
		if !ok || !strings.Contains(said, "stored") || len(got) != 1 || !got[0].whole || got[0].sum != sum || got[0].bytes != 50_000_000 {
			t.Errorf("the agent reads %q, %v, and the API got %+v", said, ok, got)
		}
	})
	t.Run("an empty file and a file beside other arguments", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(r.project, "note.txt"), []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.project, "empty.txt"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		said, ok := r.call("files__json_up", map[string]any{"body": map[string]any{"note": "two", "pics": []any{map[string]any{"data": "note.txt"}, map[string]any{"data": "empty.txt"}}}})
		if got := r.api.take(); !ok || !strings.Contains(said, "stored") || len(got) != 1 || !got[0].whole {
			t.Errorf("the agent reads %q, %v, and the API got %+v", said, ok, got)
		}
	})
	t.Run("a file that waits for an approval", func(t *testing.T) {
		sum := r.file("held.zip", 300_000)
		done := make(chan string, 1)
		go func() {
			said, ok := r.call("files__hold_up", body("held.zip"))
			done <- fmt.Sprint(ok, " ", said)
		}()
		var id string
		r.wait("the approval", func() bool {
			rows, err := r.st.Approvals().PageByState(context.Background(), "", "", "", 10)
			if err != nil || len(rows) == 0 {
				return false
			}
			id = rows[0].ID
			return true
		})
		r.do("POST", "/v1/admin/approvals/"+id+"/approve", "application/json", `{}`, http.StatusOK)
		said := <-done
		if got := r.api.take(); !strings.HasPrefix(said, "true") || len(got) != 1 || got[0].sum != sum {
			t.Errorf("the agent reads %q, and the API got %+v", said, got)
		}
	})

	r.file("app.zip", 50_000_000)
	r.file("pri\u0301stupy/key.zip", 1000)
	r.file("ask/plan.zip", 1000)
	for _, tc := range []struct{ name, tool, file, want string }{
		{"the server's rule", "files__deny_up", "app.zip", "Straza: No file leaves this week"},
		{"the machine's rule, typed in the other Unicode form", "files__raw_up", "pri\u0301stupy/key.zip",
			"Straza: this machine's policy forbids reading pri\u0301stupy/key.zip (secrets stay here), so nothing was sent. Tell the user."},
		{"the machine's rule that asks a person", "files__raw_up", "ask/plan.zip",
			"Straza: the rule files-rules/ask-first asks for an approval before this file is read, and a file that a tool sends cannot wait for one, so nothing was sent. " +
				"Tell the user that an administrator can change that rule to leave this file out and have the tool call itself wait for an approval."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if said, ok := r.call(tc.tool, body(tc.file)); ok || said != tc.want {
				t.Errorf("the agent reads %q, %v\nwant %q", said, ok, tc.want)
			}
			if got := r.api.take(); len(got) != 0 {
				t.Errorf("the API got %+v", got)
			}
		})
	}
	t.Run("the size limit of a proxy", func(t *testing.T) {
		r.mu.Lock()
		r.limit = 1_000_000
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.limit = 0
			r.mu.Unlock()
		}()
		want := "A proxy in front of the Straza server refused the file because of its size (HTTP 413), so the tool did not run. " +
			"Tell the user that an administrator raises that proxy's limit for request bodies."
		if said, ok := r.call("files__raw_up", body("app.zip")); ok || said != want {
			t.Errorf("the agent reads %q, %v\nwant %q", said, ok, want)
		}
	})
	t.Run("a third file at once", func(t *testing.T) {
		arrived, free := make(chan struct{}, 2), make(chan struct{})
		r.api.holds(func(*http.Request) { arrived <- struct{}{}; <-free })
		done := make(chan string, 2)
		for range 2 {
			go func() {
				said, ok := r.call("files__raw_up", body("app.zip"))
				done <- fmt.Sprint(ok, " ", said)
			}()
		}
		<-arrived
		<-arrived
		const want = "Two of your files are being sent already, so this one was not. Call the tool again when one of them is done."
		for range 5 {
			if said, ok := r.call("files__raw_up", body("app.zip")); ok || said != want {
				t.Errorf("the agent reads %q, %v\nwant %q", said, ok, want)
			}
		}
		close(free)
		r.api.holds(nil)
		for range 2 {
			if said := <-done; !strings.HasPrefix(said, "true") {
				t.Errorf("an upload before it ended with %q", said)
			}
		}
		r.api.take()
	})
	t.Run("a revoke during the upload", func(t *testing.T) {
		arrived, free := make(chan struct{}, 1), make(chan struct{})
		r.api.holds(func(*http.Request) { arrived <- struct{}{}; <-free })
		done := make(chan string, 1)
		go func() {
			said, ok := r.call("files__raw_up", body("app.zip"))
			done <- fmt.Sprint(ok, " ", said)
		}()
		<-arrived
		var sessions []struct {
			ID string `json:"id"`
		}
		raw := r.do("GET", "/v1/admin/sessions", "application/json", "", http.StatusOK)
		if err := json.Unmarshal(raw, &sessions); err != nil || len(sessions) == 0 {
			t.Errorf("the sessions read %s, %v", raw, err)
		}
		for _, s := range sessions {
			r.do("POST", "/v1/admin/sessions/"+s.ID+"/revoke", "application/json", `{"reason":"test"}`, http.StatusOK)
		}
		close(free)
		said := <-done
		if !strings.HasPrefix(said, "false Straza: ") || !strings.Contains(said, "revoked") {
			t.Errorf("the agent reads %q", said)
		}
		t.Logf("the agent reads %q", said)
		for _, got := range r.api.take() {
			if got.whole {
				t.Errorf("the API got a whole file after the revoke: %+v", got)
			}
		}
	})

	// Nothing that strazad keeps says where a file lies on the machine.
	var kept strings.Builder
	r.wait("the records of the reads", func() bool {
		rows, err := r.st.Outbox().ListRecent(context.Background(), 1000)
		if err != nil {
			t.Fatal(err)
		}
		kept.Reset()
		for _, row := range rows {
			kept.WriteString(row.CE + "\n")
		}
		return strings.Count(kept.String(), `"file.read"`) >= 5
	})
	for _, place := range []string{filepath.Dir(r.project), "build/app.zip", "stupy/key.zip", "ask/plan.zip"} {
		if strings.Contains(kept.String(), place) {
			i := strings.Index(kept.String(), place)
			t.Errorf("a record says %q: %s", place, kept.String()[max(0, i-600):min(kept.Len(), i+200)])
		}
	}
	if r.uploads < 9 {
		t.Errorf("the proxy saw %d uploads", r.uploads)
	}
}
