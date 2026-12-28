package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// republish replaces the rules of the rig's policy set.
func (r *fileRig) republish(t *testing.T, yaml string) {
	t.Helper()
	r.set = catRepublish(t, r.app, r.set, yaml)
}

// swapped is filePolicy with one text in it replaced.
func swapped(t *testing.T, from, to string) string {
	t.Helper()
	if strings.Count(filePolicy, from) != 1 {
		t.Fatalf("filePolicy does not hold %q once", from)
	}
	return strings.Replace(filePolicy, from, to, 1)
}

// TestFileUploadLosesItsAccess pins the check before the end of a file goes to
// the API: when the session, the role or the rule goes while the file is on
// its way, a call that needed no approval now asks for one, or the server
// cannot check, then the API gets no whole request, the agent reads what
// changed, the outcome is access_changed, and the approval stays unused. An
// approval that another call used, or that a person took back, ends the call
// the same way.
func TestFileUploadLosesItsAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tool string
		change     func(t *testing.T, r *fileRig, faults *faultStore, id string)
		want       string
		used       bool
	}{
		{name: "the session is revoked", tool: "raw_up", change: func(_ *testing.T, r *fileRig, _ *faultStore, _ string) { r.app.denylist.revokeSession(r.session) },
			want: fmt.Sprintf(accessText, "the session, the device or the user was revoked")},
		{name: "the person is disabled", tool: "hold_up", change: func(_ *testing.T, r *fileRig, _ *faultStore, _ string) { r.app.denylist.revokeUser(r.user.ID) },
			want: fmt.Sprintf(accessText, "the session, the device or the user was revoked")},
		{name: "the role goes", tool: "raw_up", change: func(t *testing.T, r *fileRig, _ *faultStore, _ string) {
			held, err := r.app.store.Roles().ListAssignments(t.Context(), store.SubjectUser, r.user.ID)
			if err != nil || len(held) == 0 {
				t.Fatalf("the person has %d roles: %v", len(held), err)
			}
			for _, as := range held {
				if err := r.app.store.Roles().Unassign(t.Context(), as.ID); err != nil {
					t.Fatal(err)
				}
			}
			r.app.resolver.Bump()
			r.app.holdingChanged(t.Context(), r.user.ID)
		}, want: fmt.Sprintf(accessText, "the tool is not in your catalog any more")},
		{name: "a newer rule denies", tool: "raw_up", change: func(t *testing.T, r *fileRig, _ *faultStore, _ string) {
			r.republish(t, strings.Replace(swapped(t, "[raw_up, json_up, form_up]", "[json_up, form_up]"), "{deny: [deny_up]}", "{deny: [deny_up, raw_up]}", 1))
		}, want: fmt.Sprintf(accessText, "the policy now denies the call: No file leaves this week")},
		{name: "a call that ran freely now asks", tool: "raw_up", change: func(t *testing.T, r *fileRig, _ *faultStore, _ string) {
			r.republish(t, strings.Replace(swapped(t, "[raw_up, json_up, form_up]", "[json_up, form_up]"), "{allow: [hold_up]}", "{allow: [hold_up, raw_up]}", 1))
		}, want: fmt.Sprintf(accessText, "the policy now asks for another approval")},
		{name: "the rule now asks other people", tool: "hold_up", change: func(t *testing.T, r *fileRig, _ *faultStore, _ string) {
			if _, err := r.app.store.Roles().Create(t.Context(), store.Role{Name: "others"}); err != nil {
				t.Fatal(err)
			}
			r.republish(t, swapped(t, "{roles: [file-approvers], timeoutSeconds: 60", "{roles: [others], timeoutSeconds: 60"))
		}, want: fmt.Sprintf(accessText, "the policy now asks for another approval")},
		{name: "the approval is used by another call", tool: "hold_up", change: func(t *testing.T, r *fileRig, _ *faultStore, id string) {
			if won, err := r.app.store.Approvals().MarkConsumed(t.Context(), id, "another", time.Now(), time.Now()); err != nil || !won {
				t.Fatal(won, err)
			}
		}, want: goneText, used: true},
		{name: "the subject cannot be read", tool: "raw_up", change: func(_ *testing.T, r *fileRig, faults *faultStore, _ string) {
			r.app.subjects.drop(r.session)
			faults.arm("sessions", pgDown)
		}, want: fmt.Sprintf(accessText, "the Straza server could not check it again")},
		{name: "the approval cannot be read", tool: "hold_up", change: func(_ *testing.T, _ *fileRig, faults *faultStore, _ string) {
			faults.arm("approval-lookup", pgDown)
		}, want: approvalStoreDownReason},
		{name: "the approval cannot be used", tool: "hold_up", change: func(_ *testing.T, _ *fileRig, faults *faultStore, _ string) {
			faults.arm("approval-use", pgDown)
		}, want: approvalStoreDownReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			faults := &faultStore{}
			r := &fileRig{api: newFileVendor(t), log: &syncBuffer{}}
			r.app, r.base = bootFaultyApp(t, faults)
			r.seed(t, "")
			f := zipFile(300_000)
			obj := f.object(1)
			msg := message("files__"+tc.tool, `{"body":%f1}`, obj)
			id := ""
			if tc.tool == "hold_up" {
				id = r.approved(t, msg)
			}
			g, open := gated(f.content, 1000)
			go func() {
				<-g.reached
				defer close(g.resume)
				r.moving(t, 1)
				tc.change(t, r, faults, id)
			}()
			ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t)
			faults.disarm()
			if err != nil || ans.status != http.StatusOK || ans.code != -32000 || ans.message != tc.want {
				t.Errorf("the upload answered %d %s %v, want %q", ans.status, ans.raw, err, tc.want)
			}
			if n := r.api.wholes(t); n != 0 {
				t.Errorf("the API got %d whole requests", n)
			}
			if id != "" && r.used(t, id) != tc.used {
				t.Errorf("the approval is used = %v, want %v", !tc.used, tc.used)
			}
			r.idle(t)
			checkEnd(t, r.records(t, ofTool(tc.tool)), []map[string]any{recordOf("body", obj)}, "error", "access_changed", 0)
		})
	}
}

// TestFileUploadRunsOnceItsApprovalIsUsed pins the moment after the last
// check: once the approval is used, a client that leaves and a strazad that
// stops cut the call no more, so the API gets the whole file and no approval
// is spent on a part of one. When the API breaks the connection then, the
// record does not call that an upload that was cut, because the approval is
// used.
func TestFileUploadRunsOnceItsApprovalIsUsed(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"the client leaves", "strazad stops", "the client leaves and the API breaks off"} {
		t.Run(what, func(t *testing.T) {
			hooked := &useHookStore{}
			r := &fileRig{api: newFileVendor(t), log: &syncBuffer{}}
			r.app, r.base, _ = bootGrantApp(t, &ghClock{}, grantRigOpts{wrap: func(st store.Store) store.Store { hooked.Store = st; return hooked }})
			r.seed(t, "")
			f := zipFile(300_000)
			obj := f.object(1)
			msg := message("files__hold_up", `{"body":%f1}`, obj)
			id := r.approved(t, msg)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			used, breaks := make(chan struct{}), strings.HasSuffix(what, "breaks off")
			hooked.arm(func() {
				defer close(used)
				if what == "strazad stops" {
					r.app.uploads.close()
					return
				}
				cancel()
				time.Sleep(200 * time.Millisecond) // until strazad has noticed
			})
			if breaks {
				r.api.does(func(w http.ResponseWriter, req *http.Request, _ func() arrival) {
					_, _ = io.ReadFull(req.Body, make([]byte, 1000))
					<-used
					if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
						_ = conn.(*net.TCPConn).SetLinger(0)
						_ = conn.Close()
					}
				})
			}
			ans, err := r.carry(msg, []filesend.File{obj}, contents(f)).do(ctx, t)
			if left := ctx.Err() != nil; left != (err != nil) || !left && ans.text != "stored" {
				t.Errorf("the upload answered %s %v", ans.raw, err)
			}
			r.idle(t)
			if n := r.api.wholes(t); (n != 1) != breaks || !r.used(t, id) {
				t.Errorf("the API got %d whole requests, and the approval is used = %v", n, r.used(t, id))
			}
			if breaks {
				if recs := r.records(t, ofTool("hold_up")); len(recs) != 2 || recs[1]["errorClass"] == "upload_cut" {
					t.Errorf("the call left the records %v", recs)
				}
				return
			}
			checkEnd(t, r.records(t, ofTool("hold_up")), []map[string]any{recordOf("body", obj)}, "ok", "", 200)
		})
	}
}

// bootFaultyApp boots strazad over a store whose reads and writes faults can
// fail.
func bootFaultyApp(t *testing.T, faults *faultStore) (*App, string) {
	t.Helper()
	app, base, _ := bootGrantApp(t, &ghClock{}, grantRigOpts{wrap: faultWrap(faults)})
	return app, base
}

// TestFileUploadKeepsItsWindow pins that an approval whose window ends while
// the file is on its way still lets the call run, because the window counts
// from the start of the upload, and that an upload which starts after the
// window is refused before its file is read.
func TestFileUploadKeepsItsWindow(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	r.republish(t, swapped(t, "retryTTLSeconds: 60", "retryTTLSeconds: 1"))
	f := zipFile(300_000)
	obj := f.object(1)
	msg := message("files__hold_up", `{"body":%f1}`, obj)
	id := r.approved(t, msg)
	g, open := gated(f.content, 1000)
	time.AfterFunc(1300*time.Millisecond, func() { close(g.resume) })
	if ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t); err != nil || ans.text != "stored" || !r.used(t, id) {
		t.Errorf("an upload that outlasts the window answered %s %v", ans.raw, err)
	}
	late := r.approved(t, msg)
	time.Sleep(1300 * time.Millisecond)
	r.api.take(t)
	if ans := r.upload(t, "files__hold_up", f); !ans.isError || ans.text != unusedText || r.used(t, late) || len(r.api.take(t)) != 0 {
		t.Errorf("an upload after the window answered %s", ans.raw)
	}
}

// TestFileUploadOutlivesItsToken pins that an upload which takes longer than
// the life of the session token still ends well, because the session goes on.
func TestFileUploadOutlivesItsToken(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	f := zipFile(300_000)
	obj := f.object(1)
	msg := message("files__hold_up", `{"body":%f1}`, obj)
	id := r.approved(t, msg)
	g, open := gated(f.content, 1000)
	go func() {
		<-g.reached
		defer close(g.resume)
		r.moving(t, 1)
		r.app.subjects.mu.Lock()
		defer r.app.subjects.mu.Unlock()
		r.app.subjects.now = func() time.Time { return time.Now().Add(3 * time.Hour) }
	}()
	if ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t); err != nil || ans.text != "stored" || !r.used(t, id) {
		t.Errorf("the upload answered %s %v", ans.raw, err)
	}
}

// TestFileUploadNeedsItsApproval pins a rule that begins to ask between the
// two requests of a call: nobody is asked, no byte goes to the API, and the
// agent reads that the call needs an approval now and what to do.
func TestFileUploadNeedsItsApproval(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	f := zipFile(1000)
	if ans := r.describe(t, message("files__raw_up", `{"body":%f1}`, f.object(1))); ans.code != -31413 {
		t.Fatalf("the first request answered %s", ans.raw)
	}
	r.republish(t, strings.Replace(swapped(t, "[raw_up, json_up, form_up]", "[json_up, form_up]"), "{allow: [hold_up]}", "{allow: [hold_up, raw_up]}", 1))
	ans := r.upload(t, "files__raw_up", f)
	if !ans.isError || ans.text != unusedText || len(r.approvals(t)) != 0 || len(r.api.take(t)) != 0 {
		t.Errorf("the file answered %s, want %q", ans.raw, unusedText)
	}
	if recs := r.records(t, ofTool("raw_up")); len(recs) != 1 || recs[0]["effect"] != "deny" || recs[0]["reason"] != unusedText {
		t.Errorf("the file left the records %v, want one deny", recs)
	}
}

// TestFileUploadRace pins that one approval runs one call when two uploads
// of it arrive at once: the API gets one whole request, and the other agent
// call reads that the approval was used. It holds on one strazad with SQLite
// and on two that share a Postgres database, where the first request and the
// approval are the business of either one, also when a long text follows the
// file.
func TestFileUploadRace(t *testing.T) {
	t.Parallel()
	alone := func(t *testing.T) []*fileRig {
		r := newFileRig(t, lateTool, nil)
		return []*fileRig{r, r}
	}
	for _, tc := range []struct {
		name, tool, args string
		open             func(t *testing.T) []*fileRig
	}{
		{"one server on sqlite", "hold_up", `{"body":%f1}`, alone},
		{"two servers on postgres", "hold_up", `{"body":%f1}`, newFileReplicas},
		{"one server on sqlite, text behind the file", "late_up", lateArgs, alone},
		{"two servers on postgres, text behind the file", "late_up", lateArgs, newFileReplicas},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rigs := tc.open(t)
			a, b := rigs[0], rigs[1]
			a.holdLate(t)
			if b != a {
				catRecompile(t, b.app)
			}
			f := zipFile(300_000)
			obj := f.object(1)
			msg := message("files__"+tc.tool, tc.args, obj)
			id := a.approved(t, msg)
			if ans := b.describe(t, msg); ans.code != -31413 || ans.data["approval"] != id {
				t.Fatalf("the other server answered %s, want the approval %s", ans.raw, id)
			}
			var reached, done sync.WaitGroup
			resume := make(chan struct{})
			answers := make([]fileAnswer, 2)
			for i, r := range rigs {
				g, open := gated(f.content, 1000)
				s := r.carry(msg, []filesend.File{obj}, open)
				reached.Add(1)
				done.Add(1)
				go func() {
					defer done.Done()
					var err error
					if answers[i], err = s.do(t.Context(), t); err != nil {
						t.Error(err)
					}
				}()
				go func() {
					<-g.reached
					r.moving(t, len(rigs)/len(slices.Compact([]*App{a.app, b.app})))
					reached.Done()
					<-resume
					close(g.resume)
				}()
			}
			reached.Wait()
			close(resume)
			done.Wait()
			ran, lost := answers[0], answers[1]
			if ran.text != "stored" {
				ran, lost = lost, ran
			}
			if ran.text != "stored" || lost.message != goneText {
				t.Errorf("the two uploads answered %s and %s", ran.raw, lost.raw)
			}
			wholes, files := 0, 0
			for _, got := range a.api.take(t) {
				if got.whole {
					wholes++
				}
				if bytes.Contains(got.body, []byte(f.content[len(f.content)-100:])) {
					files++
				}
			}
			if wholes != 1 || files != 1 || !a.used(t, id) {
				t.Errorf("the API got %d whole requests and %d whole files, and the approval is used = %v", wholes, files, a.used(t, id))
			}
			ends := map[any]int{}
			for _, rec := range a.records(t, ofTool(tc.tool)) {
				ends[rec["outcome"]]++
			}
			if len(ends) != 3 || ends[nil] != 2 || ends["ok"] != 1 || ends["error"] != 1 {
				t.Errorf("the outcomes are %v, want two allow records, one ok and one error", ends)
			}
		})
	}
}

// newFileReplicas boots two strazad that share a Postgres database, a NATS,
// a key file and an issuer, as two replicas behind one address do. The
// person's session was opened on the first one, and both send to one API.
func newFileReplicas(t *testing.T) []*fileRig {
	t.Helper()
	dsn := freshPostgresDSN(t)
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: eventstest.Dir(t), NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	kek := filepath.Join(t.TempDir(), "secret.key")
	shared := func(cfg *config.Config) {
		cfg.Store = config.Store{Driver: config.DriverPostgres, DSN: dsn}
		cfg.Events = config.Events{URL: ns.ClientURL()}
		cfg.Apps.HealthInterval = time.Hour
		cfg.Secrets.KEKFile = kek
	}
	const issuer = "http://straza-files.local"
	rebind := func(a *App) {
		tokens, err := authn.NewTokenService(context.Background(), a.store.SigningKeys(), a.kek, issuer, 0)
		if err != nil {
			t.Fatal(err)
		}
		a.tokens, a.cfg.Server.PublicURL = tokens, issuer
		a.http.Handler = a.routes()
	}
	first := newFileRig(t, lateTool+manyTool, rebind, shared)
	second := *first
	second.app, second.base = testAppPreRun(t, []func(*App){rebind}, shared)
	catWaitRunning(t, second.app, "files")
	return []*fileRig{first, &second}
}

// TestFileUploadOnAnotherReplica pins that the second request runs on a
// strazad that never saw the first one, in both directions.
func TestFileUploadOnAnotherReplica(t *testing.T) {
	t.Parallel()
	rigs := newFileReplicas(t)
	for i, r := range rigs {
		other := rigs[1-i]
		f := zipFile(200_000 + i)
		obj := f.object(1)
		msg := message("files__hold_up", `{"body":%f1}`, obj)
		id := r.approved(t, msg)
		ans, err := other.carry(msg, []filesend.File{obj}, contents(f)).do(t.Context(), t)
		if err != nil || ans.text != "stored" || !r.used(t, id) || r.api.wholes(t) != 1 {
			t.Errorf("the other server answered %s %v, and the approval is used = %v", ans.raw, err, r.used(t, id))
		}
	}
}
