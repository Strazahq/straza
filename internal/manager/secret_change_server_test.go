package manager

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestSecretChangeWhileAnApplyRuns: Stale names no server for its secret,
// so an apply never holds the config lock for an old process, and
// StartMissing judges the secret under the manager's lock. It judges an
// instance made after the apply read its rows too, because the start of
// such an instance may have taken the old secret from the broker.
func TestSecretChangeWhileAnApplyRuns(t *testing.T) {
	ctx := context.Background()
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	cases := []struct {
		name         string
		start, after *Secret
		status       string
		replaced     bool
	}{
		{"the secret was replaced", old, next, StatusRunning, true},
		{"the secret was removed", old, nil, StatusPending, true},
		{"the secret arrived", nil, next, StatusRunning, true},
		{"the secret is the same", old, old, StatusRunning, false},
		{"the secret is still missing", nil, nil, StatusPending, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newSecretServer(t, testStore(t), &roleSecrets{server: tc.start})
			since := time.Now()
			s.install(t, parkedManifest(t, RuntimeCommand), map[bool]string{true: StatusPending, false: StatusRunning}[tc.start == nil])
			started := instanceOf(s.Manager, "parked")
			rows, err := s.opts.Store.Apps().List(ctx)
			if err != nil {
				t.Fatal(err)
			}
			s.set(func(r *roleSecrets) { r.server = tc.after })
			if stale, err := s.Stale(ctx, rows, since); err != nil || len(stale) != 0 {
				t.Fatalf("Stale = %v, %v, want no server named for its secret", stale, err)
			}
			if errs := s.StartMissing(ctx, rows, nil); len(errs) != 0 {
				t.Fatalf("StartMissing = %v", errs)
			}
			waitStatus(t, s.Manager, "parked", tc.status)
			if got := instanceOf(s.Manager, "parked") != started; got != tc.replaced {
				t.Errorf("StartMissing started the server again: %v, want %v", got, tc.replaced)
			}
			if tc.after != nil {
				if got := carried(t, s.Manager); got != tc.after.Value {
					t.Errorf("the process carries %q, want %q", got, tc.after.Value)
				}
			}
			s.noValueShown(t, old.Value, next.Value)
		})
	}
}

// TestSecretChangeStartsNoServerThatIsOff: a secret that is set, replaced or
// removed starts no server an administrator disabled, through SecretUpdated
// and through a reconcile. The server starts on the secret stored last once
// it is enabled.
func TestSecretChangeStartsNoServerThatIsOff(t *testing.T) {
	ctx := context.Background()
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	s := newSecretServer(t, testStore(t), &roleSecrets{server: old})
	s.install(t, parkedManifest(t, RuntimeCommand), StatusRunning)
	if _, err := s.Disable(ctx, "parked"); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []*Secret{nil, old, next} {
		s.set(func(r *roleSecrets) { r.server = secret })
		s.SecretUpdated(ctx, s.app.ID)
		if err := converge(ctx, s.Manager); err != nil {
			t.Fatal(err)
		}
		if instanceOf(s.Manager, "parked") != nil {
			t.Fatal("a changed secret started a disabled server")
		}
		if row, err := s.opts.Store.Apps().GetByName(ctx, "parked"); err != nil || row.Status != StatusStopped {
			t.Fatalf("the stored status is %q, %v, want stopped", row.Status, err)
		}
	}
	if _, err := s.Enable(ctx, "parked"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s.Manager, "parked", StatusRunning)
	if got := carried(t, s.Manager); got != next.Value {
		t.Errorf("the enabled process carries %q, want the secret stored last", got)
	}
}

// TestSecretChangeLeavesOtherServersAlone: a remote and a REST server send
// their secret with each call and hold no process, so a changed secret
// keeps their instance. A process that takes no secret, and a server that
// never came to read one, keep theirs through every reconcile too.
func TestSecretChangeLeavesOtherServersAlone(t *testing.T) {
	ctx := context.Background()
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	api := newRestAPI(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	noSecret := parkedManifest(t, RuntimeCommand)
	noSecret.Straza.Credential = nil
	noBlock := parkedManifest(t, RuntimeCommand)
	noBlock.Straza.Runtime.Command = nil
	cases := []struct {
		name, app string
		mf        Manifest
		refuse    bool // the manager refuses command servers
		status    string
		// probed says that SecretUpdated keeps the instance as well. A server
		// with no runtime is set up again there, as before.
		probed bool
	}{
		{name: "a remote server", app: "parked", mf: headerManifest(t, newHeaderUpstream(t).URL), status: StatusRunning, probed: true},
		{name: "a REST server", app: "api", mf: restManifest(t, api.URL, restBearer, restOKTool), status: StatusRunning, probed: true},
		{name: "a command server with no credential", app: "parked", mf: noSecret, status: StatusRunning, probed: true},
		{name: "a command server the profile refuses", app: "parked", mf: parkedManifest(t, RuntimeCommand), refuse: true, status: StatusDegraded},
		{name: "a command server whose document holds no command block", app: "parked", mf: noBlock, status: StatusDegraded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			secrets := &roleSecrets{server: old}
			m := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true, RefuseCommand: tc.refuse})
			t.Cleanup(m.stopAll)
			row, err := m.Install(ctx, tc.mf, store.AppSourceAPI)
			if err != nil {
				t.Fatal(err)
			}
			waitStatus(t, m, tc.app, tc.status)
			inst := instanceOf(m, tc.app)
			for _, secret := range []*Secret{next, nil, old} {
				secrets.mu.Lock()
				secrets.server = secret
				secrets.mu.Unlock()
				if err := converge(ctx, m); err != nil {
					t.Fatal(err)
				}
				if instanceOf(m, tc.app) != inst {
					t.Fatal("a reconcile replaced the instance for a secret it does not run on")
				}
				if !tc.probed {
					continue
				}
				if m.SecretUpdated(ctx, row.ID); instanceOf(m, tc.app) != inst {
					t.Fatal("SecretUpdated replaced the instance for a secret it does not run on")
				}
			}
		})
	}
}

// TestSecretChangeOutlivesItsRequest: a client that leaves while its request
// stores or removes a secret does not keep the old process running, because
// the change is stored whatever becomes of the request.
func TestSecretChangeOutlivesItsRequest(t *testing.T) {
	old, next := &Secret{ID: "row-1", Value: "not-a-real-secret-old"}, &Secret{ID: "row-1", Value: "not-a-real-secret-new"}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	s := newSecretServer(t, testStore(t), &roleSecrets{server: old})
	s.install(t, parkedManifest(t, RuntimeCommand), StatusRunning)

	s.set(func(r *roleSecrets) { r.server = next })
	s.SecretUpdated(gone, s.app.ID)
	waitStatus(t, s.Manager, "parked", StatusRunning)
	if got := carried(t, s.Manager); got != next.Value {
		t.Errorf("the process carries %q, want the secret the request stored", got)
	}

	s.set(func(r *roleSecrets) { r.server = nil })
	s.SecretUpdated(gone, s.app.ID)
	if v := waitStatus(t, s.Manager, "parked", StatusPending); v.Detail != waitingDetail {
		t.Errorf("the reason is %q, want %q", v.Detail, waitingDetail)
	}
	if row, err := s.opts.Store.Apps().GetByName(context.Background(), "parked"); err != nil || row.Status != StatusPending {
		t.Errorf("the stored status is %q, %v, want pending", row.Status, err)
	}
}
