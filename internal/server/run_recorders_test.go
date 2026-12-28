package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// TestRunWaitsForARecorderInFlight pins the stop order for a worker that
// changes the store and then writes the record of the change: a stop that
// arrives between the two steps waits for the pass, so the record is in the
// database after Run returns.
func TestRunWaitsForARecorderInFlight(t *testing.T) {
	t.Parallel()
	app, cfg, _, buf, ctx, cancel := spoolApp(t)
	inPass := make(chan struct{})
	release := make(chan struct{})
	app.goRecorder(ctx, func(ctx context.Context) {
		close(inPass)
		<-ctx.Done()
		// The change is in the store and the stop has arrived. The record
		// follows only after the store answers again.
		<-release
		app.emitEventCtx(ctx, "straza.audit.admin", map[string]any{"action": "signing-keys.promote", "kid": "stop-test"})
	})
	done := runUntilStopped(t, app, ctx)
	<-inPass
	cancel()
	time.Sleep(200 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("Run returned while a recorder was between its store write and its record")
	default:
	}
	close(release)
	waitStopped(t, done)
	if strings.Contains(buf.String(), "background worker") {
		t.Errorf("the log reports a worker that was still writing: %s", buf.String())
	}

	found := recorderRows(t, cfg, "stop-test")
	if found != 1 {
		t.Fatalf("outbox rows of the recorder's change = %d, want 1", found)
	}
}

// TestRunStopsWhenARecorderHangs pins the bound of that wait: a worker that
// never returns holds the stop for recorderDrainTimeout and no longer, and
// the stop leaves an Error line that says a record may be missing.
func TestRunStopsWhenARecorderHangs(t *testing.T) {
	t.Parallel()
	app, _, _, buf, ctx, cancel := spoolApp(t)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	app.goRecorder(ctx, func(context.Context) { <-hang })
	done := runUntilStopped(t, app, ctx)
	time.Sleep(100 * time.Millisecond)
	stopped := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(recorderDrainTimeout + 8*time.Second):
		t.Fatal("Run did not return after the bound of the recorder wait")
	}
	if waited := time.Since(stopped); waited < recorderDrainTimeout {
		t.Errorf("Run returned after %s, before the bound of %s", waited, recorderDrainTimeout)
	}
	if !strings.Contains(buf.String(), "the audit record of its last change may be missing") {
		t.Errorf("the stop left no Error line about the worker: %s", buf.String())
	}
}

// TestRunListenerFailureWaitsForARecorder pins the other stop path: when a
// listener dies, Run waits for the pass a recorder is in before it closes
// the store. It also ends the recorders it started itself, or the stop
// would last the whole bound of the wait.
func TestRunListenerFailureWaitsForARecorder(t *testing.T) {
	t.Parallel()
	app, cfg, _, _, ctx, _ := spoolApp(t)
	inPass := make(chan struct{})
	release := make(chan struct{})
	app.goRecorder(ctx, func(ctx context.Context) {
		close(inPass)
		<-release
		app.emitEventCtx(ctx, "straza.audit.admin", map[string]any{"action": "signing-keys.retire", "kid": "listener-test"})
	})
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	<-inPass
	time.Sleep(50 * time.Millisecond)
	if err := app.ln.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("Run returned while a recorder was between its store write and its record")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(recorderDrainTimeout / 2):
		t.Fatal("Run did not return soon after the recorder's pass ended, so it left its own recorders running")
	}
	if n := recorderRows(t, cfg, "listener-test"); n != 1 {
		t.Fatalf("outbox rows of the recorder's change = %d, want 1", n)
	}
}

// recorderRows counts the outbox rows whose record names kid, read from a
// store opened after Run closed its own.
func recorderRows(t *testing.T, cfg config.Config, kid string) int {
	t.Helper()
	reopened, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	rows, err := reopened.Outbox().ListRecent(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, row := range rows {
		var ce struct {
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal([]byte(row.CE), &ce) == nil && ce.Data["kid"] == kid {
			found++
		}
	}
	return found
}

// heldRenewal holds every write of a renewed sign-in until release is
// closed or the write's context ends, and closes sent at the first.
type heldRenewal struct {
	store.Store
	sent, release chan struct{}
	once          sync.Once
}

func (s *heldRenewal) Credentials() store.CredentialRepo {
	return heldRenewalCreds{s.Store.Credentials(), s}
}

type heldRenewalCreds struct {
	store.CredentialRepo
	s *heldRenewal
}

func (r heldRenewalCreds) Update(ctx context.Context, was, next store.Credential) (store.Credential, error) {
	r.s.once.Do(func() { close(r.s.sent) })
	select {
	case <-ctx.Done():
		return store.Credential{}, ctx.Err()
	case <-r.s.release:
	}
	return r.CredentialRepo.Update(ctx, was, next)
}

// TestRunWaitsForARenewalUnderWay pins what a stop does to a sign-in that is
// being renewed. Run waits for the provider's answer and for the write, so
// the store holds the renewed value after it returned, because the provider
// may take the old refresh token only once. While the provider or the store
// does not answer, Run waits no longer than for any other recorder.
func TestRunWaitsForARenewalUnderWay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider bool // the stop arrives during the provider's call, else during the write
		answers  bool // the one that is waited for answers after the stop arrived
		want     string
	}{
		{"the store answers", false, true, "renewed words"},
		{"the store does not answer", false, false, "old words"},
		{"the provider answers", true, true, "renewed words"},
		{"the provider does not answer", true, false, "old words"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, cfg, _, buf, ctx, cancel := spoolApp(t)
			user, err := app.store.Users().Create(context.Background(), store.User{Username: "ann"})
			if err != nil {
				t.Fatal(err)
			}
			server, err := app.store.Apps().Create(context.Background(), store.App{Name: "srv", RuntimeKind: "remote", Manifest: "{}"})
			if err != nil {
				t.Fatal(err)
			}
			dueGrant(t, app, server.ID, user.ID, false)
			held := &heldRenewal{Store: app.store, sent: make(chan struct{}), release: make(chan struct{})}
			var renewing store.Store = held
			var during func()
			if tc.provider {
				renewing = app.store
				during = func() { close(held.sent); <-held.release }
			}
			var once sync.Once
			release := func() { once.Do(func() { close(held.release) }) }
			app.refresher, _ = renewalWorker(t, app, secrets.NewBroker(renewing, app.kek), "renewed words", during)
			t.Cleanup(release)
			done := runUntilStopped(t, app, ctx)
			select {
			case <-held.sent:
			case <-time.After(10 * time.Second):
				t.Fatal("the renewal did not start")
			}
			stopped := time.Now()
			cancel()
			if tc.answers {
				time.Sleep(200 * time.Millisecond)
				select {
				case <-done:
					t.Fatal("Run returned while the renewal was under way")
				default:
				}
				release()
			}
			waitStopped(t, done)
			if waited := time.Since(stopped); waited > recorderDrainTimeout+3*time.Second {
				t.Errorf("Run returned after %s, want the bound of %s", waited, recorderDrainTimeout)
			}
			if strings.Contains(buf.String(), "background worker") {
				t.Errorf("the log reports a worker that was still writing: %s", buf.String())
			}
			reopened, err := store.Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			fresh := secrets.NewBroker(reopened, app.kek)
			if err := fresh.Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := ""
			if row := fresh.ForUser(server.ID, user.ID); row.Secret != nil {
				got = row.Secret.Value
			}
			if got != tc.want {
				t.Errorf("the store holds %q after the stop, want %q", got, tc.want)
			}
		})
	}
}
