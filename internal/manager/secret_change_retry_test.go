package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// flakyStore fails the read of the pause set or of a server's row while it
// is told to, and counts both reads.
type flakyStore struct {
	store.Store
	failPauses, failRows bool
	reads                int
}

func (f *flakyStore) Settings() store.SettingsRepo { return flakySettings{f.Store.Settings(), f} }
func (f *flakyStore) Apps() store.AppRepo          { return flakyApps{f.Store.Apps(), f} }

type flakySettings struct {
	store.SettingsRepo
	f *flakyStore
}

func (r flakySettings) Get(ctx context.Context, key string) (string, error) {
	r.f.reads++
	if r.f.failPauses {
		return "", errors.New("the database did not answer")
	}
	return r.SettingsRepo.Get(ctx, key)
}

type flakyApps struct {
	store.AppRepo
	f *flakyStore
}

func (r flakyApps) GetByName(ctx context.Context, name string) (store.App, error) {
	r.f.reads++
	if r.f.failRows {
		return store.App{}, errors.New("the database did not answer")
	}
	return r.AppRepo.GetByName(ctx, name)
}

// TestSecretChangeWhoseReadFails: a start on a changed secret that cannot
// read the pause set or the server's row leaves the server as it stands and
// says so, through SecretUpdated and through StartMissing, so that the
// caller tries again. The log says whether a server still runs on its old
// secret or was not started. The next reconcile that can read both starts
// the server.
func TestSecretChangeWhoseReadFails(t *testing.T) {
	ctx := context.Background()
	const running = "manager: the secret of a running server changed, but its row or the pause set could not be read, so it still runs on the old secret. " +
		"Straza tries again on its own"
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	cases := []struct {
		name        string
		start, next *Secret
		pauses      bool
		line        string
	}{
		{"a replaced secret and the pause set", old, next, true, running},
		{"a replaced secret and the row", old, next, false, running},
		{"a removed secret and the row", old, nil, false, running},
		{"the first secret and the row", nil, next, false, rereadFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &flakyStore{Store: testStore(t)}
			s := newSecretServer(t, f, &roleSecrets{server: tc.start})
			s.install(t, parkedManifest(t, RuntimeCommand), map[bool]string{true: StatusPending, false: StatusRunning}[tc.start == nil])
			before := instanceOf(s.Manager, "parked")
			rows, err := f.Apps().List(ctx)
			if err != nil {
				t.Fatal(err)
			}
			s.set(func(r *roleSecrets) { r.server = tc.next })
			f.failPauses, f.failRows = tc.pauses, !tc.pauses
			if s.SecretUpdated(ctx, s.app.ID) {
				t.Error("SecretUpdated says it is done, although the server stands as it was")
			}
			errs := s.StartMissing(ctx, rows, nil)
			if err := errs["parked"]; len(errs) != 1 || !RestartDue(err) || !strings.HasPrefix(err.Error(), tc.line+": ") || !strings.HasSuffix(err.Error(), ": the database did not answer") {
				t.Errorf("StartMissing = %v, want the server's start still due with the line and the cause", errs)
			}
			if instanceOf(s.Manager, "parked") != before {
				t.Error("the server was replaced without a read of its row")
			}
			if n := strings.Count(s.logs.String(), tc.line); n != 2 {
				t.Errorf("the log holds the line %d times, want once for each try:\n%s", n, s.logs.String())
			}

			f.failPauses, f.failRows = false, false
			if err := converge(ctx, s.Manager); err != nil {
				t.Fatal(err)
			}
			if tc.next == nil {
				waitStatus(t, s.Manager, "parked", StatusPending)
			} else {
				waitStatus(t, s.Manager, "parked", StatusRunning)
				if got := carried(t, s.Manager); got != tc.next.Value {
					t.Errorf("the process carries %q, want the secret stored now", got)
				}
			}
			s.noValueShown(t, old.Value, next.Value)
		})
	}
	if RestartDue(errors.New("another failure")) || RestartDue(nil) {
		t.Error("RestartDue names an error that leaves no start due")
	}
}

// TestSecretThatIsNotLoaded: when a changed secret could not be loaded, the
// process of its server ends at once, with no read of the store, and the
// server waits as one with no secret does. A reconcile leaves it so while
// the secret is not there, and starts it once it is. A server that waits
// already, one that needs no secret and a remote one stay as they are.
func TestSecretThatIsNotLoaded(t *testing.T) {
	ctx := context.Background()
	fakeDocker(t)
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	noSecret := parkedManifest(t, RuntimeCommand)
	noSecret.Straza.Credential = nil
	cases := []struct {
		name  string
		mf    Manifest
		start *Secret
		ends  bool
		stays string // the status of a server that stays as it is
	}{
		{name: "a command server", mf: parkedManifest(t, RuntimeCommand), start: old, ends: true},
		{name: "a container server", mf: parkedManifest(t, RuntimeOCI), start: old, ends: true},
		{name: "a server that waits already", mf: parkedManifest(t, RuntimeCommand), stays: StatusPending},
		{name: "a command server that needs no secret", mf: noSecret, start: old, stays: StatusRunning},
		{name: "a remote server", mf: headerManifest(t, newHeaderUpstream(t).URL), start: old, stays: StatusRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &flakyStore{Store: testStore(t)}
			s := newSecretServer(t, f, &roleSecrets{server: tc.start})
			s.install(t, tc.mf, map[bool]string{true: StatusRunning, false: tc.stays}[tc.ends])
			before := instanceOf(s.Manager, "parked")
			heard := s.changes.Load()

			s.set(func(r *roleSecrets) { r.server = nil })
			f.failPauses, f.failRows, f.reads = true, true, 0
			s.SecretNotLoaded(ctx, s.app.ID)
			if f.reads != 0 {
				t.Errorf("the stop read the store %d times, want none", f.reads)
			}
			f.failPauses, f.failRows = false, false
			if !tc.ends {
				if v, _ := s.View("parked"); instanceOf(s.Manager, "parked") != before || v.Status != tc.stays {
					t.Errorf("the server is %s and was replaced or stopped, want it as it was", v.Status)
				}
				return
			}
			if before.runtime.Ready() {
				t.Error("the process still answers on a secret that changed")
			}
			if v, _ := s.View("parked"); v.Status != StatusPending || v.Detail != waitingDetail || len(v.Tools) != 0 {
				t.Errorf("the server is %s %q with %d tools, want pending, waiting for its secret, with none", v.Status, v.Detail, len(v.Tools))
			}
			if s.changes.Load() == heard {
				t.Error("no catalog subscriber heard that the server's tools went")
			}
			if row, err := f.Apps().GetByName(ctx, "parked"); err != nil || row.Status != StatusPending {
				t.Errorf("the stored status is %q, %v, want pending", row.Status, err)
			}

			waits := instanceOf(s.Manager, "parked")
			if err := converge(ctx, s.Manager); err != nil {
				t.Fatal(err)
			}
			if instanceOf(s.Manager, "parked") != waits {
				t.Error("a reconcile started the server without its secret")
			}
			s.set(func(r *roleSecrets) { r.server = next })
			if err := converge(ctx, s.Manager); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, s.Manager, "parked", StatusRunning)
			if got := carried(t, s.Manager); got != next.Value {
				t.Errorf("the process carries %q, want the secret loaded at last", got)
			}
			s.noValueShown(t, old.Value, next.Value)
		})
	}
}

// TestReconcileAfterAFailedRefresh: while the credential cache could not be
// refreshed, a reconcile judges no running server by its secret, because
// the cache may lack a secret that is stored. A server that waits for a
// secret the cache holds still starts. A refresh that works, and a change
// of a secret that was loaded, end that state.
func TestReconcileAfterAFailedRefresh(t *testing.T) {
	ctx := context.Background()
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	reconcile := func(t *testing.T, s *secretServer) {
		t.Helper()
		if err := converge(ctx, s.Manager); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name        string
		start, next *Secret
		judged      bool // the reconcile under the failed refresh acts
		ends        func(s *secretServer)
	}{
		{"a replaced secret, then a refresh that works", old, next, false, func(s *secretServer) { s.SecretsLoaded(true) }},
		{"a secret the cache lacks, then a refresh that works", old, nil, false, func(s *secretServer) { s.SecretsLoaded(true) }},
		{"a replaced secret, then a change that was loaded", old, next, false, func(s *secretServer) { s.SecretUpdated(ctx, s.app.ID) }},
		{"a secret that arrived for a server that waits", nil, next, true, func(*secretServer) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newSecretServer(t, testStore(t), &roleSecrets{server: tc.start})
			s.install(t, parkedManifest(t, RuntimeCommand), map[bool]string{true: StatusPending, false: StatusRunning}[tc.start == nil])
			before := instanceOf(s.Manager, "parked")
			s.set(func(r *roleSecrets) { r.server = tc.next })
			s.SecretsLoaded(false)
			reconcile(t, s)
			if acted := instanceOf(s.Manager, "parked") != before; acted != tc.judged {
				t.Fatalf("the reconcile under a failed refresh replaced the server: %v, want %v", acted, tc.judged)
			}
			tc.ends(s)
			reconcile(t, s)
			if tc.next == nil {
				waitStatus(t, s.Manager, "parked", StatusPending)
				return
			}
			waitStatus(t, s.Manager, "parked", StatusRunning)
			if got := carried(t, s.Manager); got != tc.next.Value {
				t.Errorf("the process carries %q, want the secret stored now", got)
			}
		})
	}
}

// TestCallResolvedBeforeTheSecretChanged: a call whose credential step
// resolved the row the old process ran on is not sent to a process that runs
// on another row, because its record names the first one. A process started
// again on the same row, with a new value, runs the call.
func TestCallResolvedBeforeTheSecretChanged(t *testing.T) {
	ctx := context.Background()
	fakeDocker(t)
	const refusal = "the secret of parked changed while this call was on its way, so the call was not sent. Send it again"
	server, again := &Secret{ID: "row-server", Value: "not-a-real-secret-server"}, &Secret{ID: "row-server", Value: "not-a-real-secret-again"}
	anew, ra := &Secret{ID: "row-anew", Value: "not-a-real-secret-anew"}, &Secret{ID: "row-r-a", Value: "not-a-real-secret-r-a"}
	cases := []struct {
		name, runtime string
		roles         map[string]*Secret
		next          *Secret
		refused       bool
	}{
		{"another row on a command server", RuntimeCommand, nil, anew, true},
		{"another row on a container server", RuntimeOCI, nil, anew, true},
		{"a role's row after the server's went", RuntimeCommand, map[string]*Secret{"r-a": ra}, nil, true},
		{"the same row with a new value", RuntimeCommand, nil, again, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newSecretServer(t, testStore(t), &roleSecrets{server: server, roles: tc.roles})
			s.install(t, parkedManifest(t, tc.runtime), StatusRunning)
			resolved, err := s.Credential(ctx, "parked", Caller{UserID: "u-kim", User: "kim", GrantingRole: "r-b"})
			if err != nil {
				t.Fatal(err)
			}
			s.set(func(r *roleSecrets) { r.server = tc.next })
			s.SecretUpdated(ctx, s.app.ID)
			waitStatus(t, s.Manager, "parked", StatusRunning)
			res, err := s.Call(ctx, "ses-1", "", "parked", "echo", json.RawMessage(`{"text":"hi"}`), resolved.Secret, nil)
			if !tc.refused {
				if text := strings.Join(restTexts(res), ""); err != nil || text != "echo: hi" {
					t.Errorf("the call = %q, %v, want its answer", text, err)
				}
				return
			}
			if res != nil || err == nil || err.Error() != refusal || !errors.As(err, new(*SecretChangedError)) || !errors.Is(err, ErrNotReady) {
				t.Errorf("the call = %v, %v\nwant %q, which matches ErrNotReady", restTexts(res), err, refusal)
			}
		})
	}
}

// TestDriftAcrossARestartOnAChangedSecret: the tools and the instructions a
// server serves after a start on a changed secret are held against those it
// served before, so a change is drift, as it is after a crash. A server
// that changed nothing drifts not, and its tools stay listed while its new
// process starts.
func TestDriftAcrossARestartOnAChangedSecret(t *testing.T) {
	ctx := context.Background()
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	change := func(s *secretServer) { s.set(func(r *roleSecrets) { r.server = next }) }
	restarts := []struct {
		name string
		do   func(t *testing.T, s *secretServer)
	}{
		{"a crash", func(t *testing.T, s *secretServer) {
			inst := instanceOf(s.Manager, "parked")
			if _, err := inst.runtime.Call(ctx, CallInput{Tool: "die"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"SecretUpdated", func(_ *testing.T, s *secretServer) { change(s); s.SecretUpdated(ctx, s.app.ID) }},
		{"the reconcile", func(t *testing.T, s *secretServer) {
			change(s)
			if err := converge(ctx, s.Manager); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, restart := range restarts {
		for _, what := range []string{"a new tool", "new instructions", "no change"} {
			t.Run(restart.name+", "+what, func(t *testing.T) {
				dir := t.TempDir()
				tool, text := filepath.Join(dir, "tool"), filepath.Join(dir, "text")
				s := newSecretServer(t, testStore(t), &roleSecrets{server: old})
				mf := parkedManifest(t, RuntimeCommand)
				mf.Straza.Runtime.Command.Env = append(mf.Straza.Runtime.Command.Env,
					EnvVar{Name: "STRAZA_HELPER_EXTRA_TOOL_FILE", Value: tool}, EnvVar{Name: "STRAZA_HELPER_INSTRUCTIONS_FILE", Value: text})
				s.install(t, mf, StatusRunning)
				first, _ := s.View("parked")
				switch what {
				case "a new tool":
					if err := os.WriteFile(tool, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				case "new instructions":
					if err := os.WriteFile(text, []byte("Call env first."), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				before := instanceOf(s.Manager, "parked")
				restart.do(t, s)
				if v, _ := s.View("parked"); what == "no change" && !slices.Equal(v.Offered, first.Offered) {
					t.Errorf("the server lists %q while its process starts, want %q", v.Offered, first.Offered)
				}
				waitFor(t, 15*time.Second, "the new process to be probed", func() bool {
					inst := instanceOf(s.Manager, "parked")
					rt := inst.runtime.(*CommandRuntime)
					inst.mu.Lock()
					defer inst.mu.Unlock()
					settled := inst.status == StatusRunning || strings.Contains(inst.detail, "inventory drift")
					return settled && rt.Ready() && (inst != before || rt.Restarts() > 0)
				})
				want := 0
				if what != "no change" {
					// The event goes out just after the status it explains.
					want = 1
					waitFor(t, 15*time.Second, "the drift event", func() bool { return s.sink.count("straza.apps.drift") > 0 })
				}
				if n := s.sink.count("straza.apps.drift"); n != want {
					t.Errorf("the restart emitted %d drift events, want %d", n, want)
				}
				if v, _ := s.View("parked"); (v.Status == StatusDegraded) != (want == 1) {
					t.Errorf("the server is %s %q after the restart", v.Status, v.Detail)
				}
			})
		}
	}
}
