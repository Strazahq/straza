package manager

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// waitingDetail is the reason of a command or oci server that has no secret
// to start with.
const waitingDetail = "waiting for a credential (strazactl apps secret set)"

// carried answers the value of TOKEN in the environment of the process that
// serves parkedManifest on m. It asks the runtime itself, because
// Manager.Call withholds a reply that holds the secret.
func carried(t *testing.T, m *Manager) string {
	t.Helper()
	res, err := instanceOf(m, "parked").runtime.Call(context.Background(), CallInput{Tool: "env", Args: mustJSON(t, map[string]string{"name": "TOKEN"})})
	if err != nil {
		t.Fatalf("the process does not answer: %v", err)
	}
	return textOf(res)
}

// secretServer is a manager that serves parkedManifest on the secrets rows,
// with what it logs, emits and tells its catalog subscribers.
type secretServer struct {
	*Manager
	secrets *roleSecrets
	app     store.App
	logs    *lockedBuffer
	sink    *eventSink
	changes atomic.Int64
}

// newSecretServer builds a manager over st with secrets for its credentials.
func newSecretServer(t *testing.T, st store.Store, secrets *roleSecrets) *secretServer {
	t.Helper()
	s := &secretServer{secrets: secrets, logs: &lockedBuffer{}, sink: &eventSink{}}
	s.Manager = New(Options{Store: st, Emit: s.sink.emit, Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true,
		Log: slog.New(slog.NewTextHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	s.OnChange(func() { s.changes.Add(1) })
	t.Cleanup(s.stopAll)
	return s
}

// install installs mf on s and waits for status.
func (s *secretServer) install(t *testing.T, mf Manifest, status string) {
	t.Helper()
	app, err := s.Install(context.Background(), mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	s.app = app
	waitStatus(t, s.Manager, "parked", status)
}

// set changes the stored secrets of s through change.
func (s *secretServer) set(change func(*roleSecrets)) {
	s.secrets.mu.Lock()
	defer s.secrets.mu.Unlock()
	change(s.secrets)
}

// noValueShown fails when the log, the reason or the log lines of the
// server on s hold one of values.
func (s *secretServer) noValueShown(t *testing.T, values ...string) {
	t.Helper()
	v, _ := s.View("parked")
	lines, _ := s.Logs("parked", 0)
	for _, value := range values {
		for where, text := range map[string]string{"log": s.logs.String(), "reason": v.Detail, "server's own log": strings.Join(lines, "\n")} {
			if strings.Contains(text, value) {
				t.Errorf("the %s holds the secret %q:\n%s", where, value, text)
			}
		}
	}
}

// TestSecretChangeReachesTheProcess: a command or oci process reads its
// secret at its start, so a change of the secret a start would use now
// starts the server again on it, or parks it when none is left. Each row
// runs twice. The first run is the replica that took the change, through
// SecretUpdated. The second is a replica that hears of it, or whose broker
// could not load the change at first, through the reconcile of an apply
// alone. A change of a row the process does not run on and the same value
// stored again in place leave the process as it is. A row stored anew under
// another id starts it again also for the same value, because every call
// names the row in its audit record. A second look at the same secret
// starts nothing.
func TestSecretChangeReachesTheProcess(t *testing.T) {
	fakeDocker(t)
	server := &Secret{ID: "row-server", Value: "not-a-real-secret-server"}
	again := &Secret{ID: "row-server", Value: "not-a-real-secret-again"}
	anew := &Secret{ID: "row-anew", Value: server.Value}
	ra := &Secret{ID: "row-r-a", Value: "not-a-real-secret-r-a"}
	raAgain := &Secret{ID: "row-r-a", Value: "not-a-real-secret-r-a-again"}
	rb := &Secret{ID: "row-r-b", Value: "not-a-real-secret-r-b"}
	values := []string{server.Value, again.Value, ra.Value, raAgain.Value, rb.Value}
	setServer := func(v *Secret) func(*roleSecrets) { return func(s *roleSecrets) { s.server = v } }
	setRole := func(role string, v *Secret) func(*roleSecrets) { return func(s *roleSecrets) { s.roles[role] = v } }
	dropRole := func(role string) func(*roleSecrets) { return func(s *roleSecrets) { delete(s.roles, role) } }
	cases := []struct {
		name    string
		runtime string // command when empty
		server  *Secret
		roles   map[string]*Secret
		change  func(*roleSecrets)
		restart bool    // another instance serves the name after the change
		want    *Secret // the secret in use after the change, nil for a parked server
	}{
		{name: "replaced in place", server: server, change: setServer(again), restart: true, want: again},
		{name: "replaced in place, in a container", runtime: RuntimeOCI, server: server, change: setServer(again), restart: true, want: again},
		{name: "the same value stored again in place", server: server, change: setServer(&Secret{ID: server.ID, Value: server.Value}), want: server},
		{name: "the same value stored again in place, in a container", runtime: RuntimeOCI, server: server, change: setServer(&Secret{ID: server.ID, Value: server.Value}), want: server},
		{name: "the same value stored anew under another row", server: server, change: setServer(anew), restart: true, want: anew},
		{name: "removed", server: server, change: setServer(nil), restart: true},
		{name: "removed, in a container", runtime: RuntimeOCI, server: server, change: setServer(nil), restart: true},
		{name: "saved for another credential type", server: server, restart: true,
			change: func(s *roleSecrets) { s.server, s.kinds = again, map[string]string{"": CredentialServiceToken} }},
		{name: "still missing", change: func(*roleSecrets) {}},
		{name: "a role's row set beside the server's", server: server, change: setRole("r-a", ra), want: server},
		{name: "a role's row replaced beside the server's", server: server, roles: map[string]*Secret{"r-a": ra}, change: setRole("r-a", raAgain), want: server},
		{name: "a role's row removed beside the server's", server: server, roles: map[string]*Secret{"r-a": ra}, change: dropRole("r-a"), want: server},
		{name: "the server's row removed while a role's remains", server: server, roles: map[string]*Secret{"r-a": ra}, change: setServer(nil), restart: true, want: ra},
		{name: "the role's row the process runs on replaced", roles: map[string]*Secret{"r-a": ra}, change: setRole("r-a", raAgain), restart: true, want: raAgain},
		{name: "the role's row the process runs on removed, a second role's next", roles: map[string]*Secret{"r-a": ra, "r-b": rb}, change: dropRole("r-a"), restart: true, want: rb},
		{name: "a role's row after the one the process runs on", roles: map[string]*Secret{"r-a": ra}, change: setRole("r-b", rb), want: ra},
		{name: "a role's row before the one the process runs on", roles: map[string]*Secret{"r-b": rb}, change: setRole("r-a", ra), restart: true, want: ra},
		{name: "the last role's row removed", roles: map[string]*Secret{"r-a": ra}, change: dropRole("r-a"), restart: true},
	}
	lanes := []struct {
		name string
		look func(t *testing.T, s *secretServer)
	}{
		{"SecretUpdated", func(_ *testing.T, s *secretServer) { s.SecretUpdated(context.Background(), s.app.ID) }},
		{"the reconcile", func(t *testing.T, s *secretServer) {
			if err := converge(context.Background(), s.Manager); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		for _, lane := range lanes {
			t.Run(lane.name+": "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				runtime := tc.runtime
				if runtime == "" {
					runtime = RuntimeCommand
				}
				roles := maps.Clone(tc.roles)
				if roles == nil {
					roles = map[string]*Secret{}
				}
				s := newSecretServer(t, testStore(t), &roleSecrets{server: tc.server, roles: roles})
				started := StatusRunning
				if tc.server == nil && len(roles) == 0 {
					started = StatusPending
				}
				s.install(t, parkedManifest(t, runtime), started)
				before, heard, deployed := instanceOf(s.Manager, "parked"), s.changes.Load(), s.sink.count("straza.apps.deployed")

				s.set(tc.change)
				lane.look(t, s)
				after := instanceOf(s.Manager, "parked")
				if tc.restart {
					if after == before {
						t.Fatal("the process still runs on the secret it started with")
					}
					if before.runtime.Ready() {
						t.Error("the process of the old secret still answers")
					}
					if s.changes.Load() == heard {
						t.Error("no catalog subscriber heard that the server's tools went")
					}
				} else if after != before && started == StatusRunning {
					t.Fatal("the server was started again on the secret it already runs on")
				}
				v := waitStatus(t, s.Manager, "parked", map[bool]string{true: StatusPending, false: StatusRunning}[tc.want == nil])
				got, err := s.Credential(ctx, "parked", Caller{UserID: "u-kim", User: "kim", GrantingRole: "r-c"})
				if tc.want == nil {
					if v.Detail != waitingDetail || after.runtime != nil {
						t.Errorf("the reason is %q with the runtime %v, want %q and no process", v.Detail, after.runtime, waitingDetail)
					}
					if !errors.Is(err, ErrNotReady) || got.Secret != nil {
						t.Errorf("Credential = %+v, %v, want the refusal of a server that does not run", got, err)
					}
				} else {
					if err != nil || got.Secret == nil || got.Secret.ID != tc.want.ID {
						t.Errorf("Credential = %+v, %v, want the row %s", got, err, tc.want.ID)
					}
					if value := carried(t, s.Manager); value != tc.want.Value {
						t.Errorf("the process carries %q, want the value of %s", value, tc.want.ID)
					}
				}
				if row, err := s.opts.Store.Apps().GetByName(ctx, "parked"); err != nil || row.Status != v.Status {
					t.Errorf("the stored status is %q, %v, want %q", row.Status, err, v.Status)
				}
				if n, gone := s.sink.count("straza.apps.deployed"), s.sink.count("straza.apps.removed"); n != deployed || gone != 0 {
					t.Errorf("the change emitted %d deployed and %d removed events, want none", n-deployed, gone)
				}

				if tc.want != nil || lane.name == "the reconcile" {
					lane.look(t, s)
					if instanceOf(s.Manager, "parked") != after {
						t.Error("a second look at the same secret started the server again")
					}
				}
				s.noValueShown(t, values...)
			})
		}
	}
}

// TestSecretSetAfterItsRemoval: a removal parks the server and the next
// secret starts it, on the replica that takes the changes and on one that
// only reconciles.
func TestSecretSetAfterItsRemoval(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	first, second := &Secret{ID: "row-1", Value: "not-a-real-secret-one"}, &Secret{ID: "row-2", Value: "not-a-real-secret-two"}
	a, b := newSecretServer(t, st, &roleSecrets{server: first}), newSecretServer(t, st, &roleSecrets{server: first})
	a.install(t, parkedManifest(t, RuntimeCommand), StatusRunning)
	steps := []struct {
		name   string
		secret *Secret
		status string
	}{
		{"the first secret", first, StatusRunning},
		{"the removal", nil, StatusPending},
		{"the secret set again", second, StatusRunning},
	}
	for _, step := range steps {
		for _, s := range []*secretServer{a, b} {
			s.set(func(r *roleSecrets) { r.server = step.secret })
		}
		a.SecretUpdated(ctx, a.app.ID)
		if err := converge(ctx, b.Manager); err != nil {
			t.Fatal(err)
		}
		for name, s := range map[string]*secretServer{"a": a, "b": b} {
			waitStatus(t, s.Manager, "parked", step.status)
			if step.secret != nil {
				if got := carried(t, s.Manager); got != step.secret.Value {
					t.Errorf("%s: the process on replica %s carries %q, want %q", step.name, name, got, step.secret.Value)
				}
			}
			s.noValueShown(t, first.Value, second.Value)
		}
	}
}

// TestCallInFlightWhenTheSecretChanges: a call the process holds when its
// secret changes ends as it ends when an administrator disables the server.
// The stop of a command process waits for the answer of the call, which the
// caller gets. The stop of a container kills it, so the caller reads that
// the call may have taken effect.
func TestCallInFlightWhenTheSecretChanges(t *testing.T) {
	const killed = "the MCP server parked gave no answer to the call that Straza could read, so the call may have taken effect, and Straza does not send it again. " +
		"Check whether it took effect before you try it once more"
	fakeDocker(t)
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	ends := []struct {
		name string
		end  func(t *testing.T, s *secretServer)
	}{
		{"the server is disabled", func(t *testing.T, s *secretServer) {
			if _, err := s.Disable(context.Background(), "parked"); err != nil {
				t.Error(err)
			}
		}},
		{"the secret is replaced", func(_ *testing.T, s *secretServer) {
			s.set(func(r *roleSecrets) { r.server = next })
			s.SecretUpdated(context.Background(), s.app.ID)
		}},
		{"the secret is removed", func(_ *testing.T, s *secretServer) {
			s.set(func(r *roleSecrets) { r.server = nil })
			s.SecretUpdated(context.Background(), s.app.ID)
		}},
		{"a reconcile finds the secret replaced", func(t *testing.T, s *secretServer) {
			s.set(func(r *roleSecrets) { r.server = next })
			if err := converge(context.Background(), s.Manager); err != nil {
				t.Error(err)
			}
		}},
	}
	runtimes := []struct {
		kind, args string
		answer     string
		err        string
	}{
		{kind: RuntimeCommand, args: `{"ms":2000}`, answer: "slow done"},
		{kind: RuntimeOCI, args: `{"ms":60000}`, err: killed},
	}
	for _, rt := range runtimes {
		for _, end := range ends {
			t.Run(rt.kind+": "+end.name, func(t *testing.T) {
				t.Setenv("DOCKER_FAKE_ENDED", filepath.Join(t.TempDir(), "ended"))
				s := newSecretServer(t, testStore(t), &roleSecrets{server: old})
				mf := parkedManifest(t, rt.kind)
				slow := EnvVar{Name: "STRAZA_HELPER_SLOW", Value: "1"}
				if rt.kind == RuntimeOCI {
					mf.Straza.Runtime.OCI.Env = append(mf.Straza.Runtime.OCI.Env, slow)
				} else {
					mf.Straza.Runtime.Command.Env = append(mf.Straza.Runtime.Command.Env, slow)
				}
				s.install(t, mf, StatusRunning)
				process := instanceOf(s.Manager, "parked")
				type answer struct {
					text string
					err  error
				}
				answered := make(chan answer, 1)
				go func() {
					res, err := s.Call(context.Background(), "ses-1", "", "parked", "slow", json.RawMessage(rt.args), &Secret{ID: old.ID}, nil)
					answered <- answer{strings.Join(restTexts(res), ""), err}
				}()
				waitFor(t, 10*time.Second, "the call to reach the process", func() bool {
					return slices.Contains(process.ring.Last(0), "slow call started")
				})
				end.end(t, s)
				select {
				case got := <-answered:
					if rt.err == "" && (got.err != nil || got.text != rt.answer) {
						t.Errorf("the call in flight = %q, %v, want its answer %q", got.text, got.err, rt.answer)
					}
					if rt.err != "" && (got.err == nil || got.err.Error() != rt.err || !errors.Is(got.err, ErrMayHaveRun)) {
						t.Errorf("the call in flight = %q, %v\nwant %s", got.text, got.err, rt.err)
					}
				case <-time.After(20 * time.Second):
					t.Fatal("the call in flight did not end")
				}
				if process.runtime.Ready() {
					t.Error("the process of the old secret still answers")
				}
				s.noValueShown(t, old.Value, next.Value)
			})
		}
	}
}

// TestTwoSecretChangesInARow: two changes of a secret start the server
// again at most twice, whether the second waits for the first or both come
// at once, and the process that is left runs on the last one.
func TestTwoSecretChangesInARow(t *testing.T) {
	first := &Secret{ID: "row-1", Value: "not-a-real-secret-one"}
	second, third := &Secret{ID: "row-1", Value: "not-a-real-secret-two"}, &Secret{ID: "row-1", Value: "not-a-real-secret-three"}
	for _, atOnce := range []bool{false, true} {
		t.Run(map[bool]string{false: "one after the other", true: "at once"}[atOnce], func(t *testing.T) {
			docker := fakeDocker(t)
			s := newSecretServer(t, testStore(t), &roleSecrets{server: first})
			s.install(t, parkedManifest(t, RuntimeOCI), StatusRunning)
			var wg sync.WaitGroup
			for _, next := range []*Secret{second, third} {
				s.set(func(r *roleSecrets) { r.server = next })
				wg.Add(1)
				go func() {
					defer wg.Done()
					s.SecretUpdated(context.Background(), s.app.ID)
				}()
				if !atOnce {
					wg.Wait()
				}
			}
			wg.Wait()
			waitStatus(t, s.Manager, "parked", StatusRunning)
			if got := carried(t, s.Manager); got != third.Value {
				t.Errorf("the process carries %q, want the last secret", got)
			}
			runs := 0
			for _, call := range dockerCalls(t, docker) {
				if call == "run" {
					runs++
				}
			}
			if runs < 2 || runs > 3 {
				t.Errorf("docker ran the server %d times, want its first start and one or two more", runs)
			}
			s.noValueShown(t, first.Value, second.Value, third.Value)
		})
	}
}

// TestRestartOnASecretThatFails: a server that does not start on its new
// secret stands as a server that failed its first start on that secret,
// with the same status and reason, and its old process is gone. A reconcile
// leaves it alone while the secret stays, and the next secret starts it.
func TestRestartOnASecretThatFails(t *testing.T) {
	fakeDocker(t)
	works := &Secret{ID: "row-1", Value: "not-a-real-secret"}
	// The helper process exits at its start when the variable it reads its
	// secret from is this value, as a server that refuses its key does.
	refused := &Secret{ID: "row-1", Value: "1"}
	crash := parkedManifest(t, RuntimeCommand)
	crash.Straza.Credential.Inject.Name = "STRAZA_HELPER_CRASH"
	rows := []struct {
		name   string
		mf     Manifest
		broken func(t *testing.T) // makes the next start fail
		next   *Secret
		status string
		reason string // how the reason starts
	}{
		{"a process that exits at its start", crash, func(*testing.T) {}, refused, StatusDegraded, "connect failed: "},
		{"a container that cannot be made", parkedManifest(t, RuntimeOCI), func(t *testing.T) { t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent")) },
			&Secret{ID: "row-1", Value: "not-a-real-secret-new"}, StatusFailed, "manager: oci runtime parked: create the cidfile directory: "},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			s := newSecretServer(t, testStore(t), &roleSecrets{server: works})
			s.install(t, row.mf, StatusRunning)
			fresh := newSecretServer(t, testStore(t), &roleSecrets{server: row.next})
			before := instanceOf(s.Manager, "parked")

			t.Run("broken", func(t *testing.T) {
				row.broken(t)
				s.set(func(r *roleSecrets) { r.server = row.next })
				s.SecretUpdated(ctx, s.app.ID)
				_, _ = fresh.Install(ctx, row.mf, store.AppSourceAPI)
				got, want := waitStatus(t, s.Manager, "parked", row.status), waitStatus(t, fresh.Manager, "parked", row.status)
				if !strings.HasPrefix(got.Detail, row.reason) || !strings.HasPrefix(want.Detail, row.reason) {
					t.Errorf("the reason is %q and %q after a first start, want both to start with %q", got.Detail, want.Detail, row.reason)
				}
				if before.runtime.Ready() {
					t.Error("the process of the replaced secret still answers")
				}
				failed := instanceOf(s.Manager, "parked")
				if err := converge(ctx, s.Manager); err != nil {
					t.Fatal(err)
				}
				if instanceOf(s.Manager, "parked") != failed {
					t.Error("a reconcile started the server again on the secret that failed")
				}
			})
			s.set(func(r *roleSecrets) { r.server = works })
			s.SecretUpdated(ctx, s.app.ID)
			waitStatus(t, s.Manager, "parked", StatusRunning)
			s.noValueShown(t, works.Value)
		})
	}
}
