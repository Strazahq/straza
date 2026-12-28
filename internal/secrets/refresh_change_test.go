package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// renewalRig is a sign-in of user-ann on one server that is due for a
// renewal, a worker over it and what the worker logs. during runs in the
// provider's token endpoint before it answers.
type renewalRig struct {
	store  *afterWriteStore
	broker *Broker
	worker *Refresher
	app    store.App
	during func()
	mu     sync.Mutex // held over calls, which two calls at once would race on
	calls  int
	log    bytes.Buffer
}

func newRenewalRig(t *testing.T) *renewalRig {
	t.Helper()
	ctx := context.Background()
	r := &renewalRig{store: &afterWriteStore{Store: testStore(t)}}
	r.broker = NewBroker(r.store, testKEK(t))
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.mu.Lock()
		r.calls++
		r.mu.Unlock()
		if r.during != nil {
			r.during()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"renewed words","refresh_token":"next renewal words","expires_in":28800}`))
	}))
	t.Cleanup(provider.Close)
	var err error
	if r.app, err = r.store.Apps().Create(ctx, store.App{Name: "renew-api", RuntimeKind: "remote"}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	if _, err := r.broker.SetGrant(ctx, r.app.ID, "user-ann", Grant{AccessToken: "old words", RefreshToken: "renewal words"},
		GrantMeta{Provider: "p", ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	r.worker = NewRefresher(RefresherOpts{
		Store: r.store, Broker: r.broker,
		Providers: map[string]ProviderConfig{"p": {Name: "p", ClientID: "c", ClientSecret: "s", TokenURL: provider.URL}},
		Log:       slog.New(slog.NewTextHandler(&r.log, nil)),
	})
	return r
}

// TestRenewalOfARowWhoseSwitchKeepsMoving pins the bound of the worker's
// writes: an agents switch that moves ahead of each write is met with a new
// read, five times at most. A switch that settles before the fifth write
// keeps its last position beside the renewed token.
func TestRenewalOfARowWhoseSwitchKeepsMoving(t *testing.T) {
	cases := []struct {
		name  string
		moves int // the switch moves ahead of this many writes
		tries int
		done  bool
	}{
		{"it never moves", 0, 1, true},
		{"it moves ahead of the first write", 1, 2, true},
		{"it moves ahead of the first four writes", 4, 5, true},
		{"it moves ahead of every write", 100, 5, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			r := newRenewalRig(t)
			tries, allow := 0, false
			r.store.before = func() {
				tries++
				if tries > tc.moves {
					return
				}
				allow = !allow
				inner := NewBroker(r.store.Store, r.broker.provider)
				if _, err := inner.SetAllowAgents(ctx, r.app.ID, "user-ann", allow); err != nil {
					t.Errorf("the switch: %v", err)
				}
			}
			n, err := r.worker.RefreshDue(ctx)
			r.store.before = nil
			if err != nil || (n == 1) != tc.done || tries != tc.tries {
				t.Errorf("the pass renewed %d after %d writes, %v; want renewed %v after %d", n, tries, err, tc.done, tc.tries)
			}
			if err := r.broker.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			got := r.broker.ForUser(r.app.ID, "user-ann")
			want := ""
			if tc.done {
				want = "renewed words"
			}
			if value(got.Secret) != want || got.AllowAgents != allow {
				t.Errorf("the person's row answers %q with the opt-in %v, want %q with %v", value(got.Secret), got.AllowAgents, want, allow)
			}
			if warned := strings.Contains(r.log.String(), "level=WARN"); warned == tc.done {
				t.Errorf("the worker logged %q, want a Warn line exactly when it gave up", r.log.String())
			}
		})
	}
}

// TestRenewalThatIsNotLoaded pins that a renewal whose reload fails counts
// as renewed, keeps the new token in the store, and is loaded by the next
// pass of the worker with no further write and no further provider call.
// While that load fails, the pass says so and the row stays refused.
func TestRenewalThatIsNotLoaded(t *testing.T) {
	ctx := context.Background()
	r := newRenewalRig(t)
	r.store.after = func() { r.store.broken.Store(true) }
	n, err := r.worker.RefreshDue(ctx)
	r.store.after = nil
	if err != nil || n != 1 {
		t.Errorf("the pass whose reload fails renewed %d, %v; want 1", n, err)
	}
	refused := func(when string) {
		t.Helper()
		if got := r.broker.ForUser(r.app.ID, "user-ann"); !got.Present || got.Secret != nil {
			t.Errorf("%s the row answers present %v with %q, want present with no secret", when, got.Present, value(got.Secret))
		}
	}
	refused("after the renewal")
	if n, err := r.worker.RefreshDue(ctx); err == nil || n != 0 {
		t.Errorf("a pass on a store that still fails renewed %d, %v; want its error", n, err)
	}
	refused("after a pass that could not load")
	r.store.broken.Store(false)
	if n, err := r.worker.RefreshDue(ctx); err != nil || n != 0 {
		t.Errorf("the next pass renewed %d, %v; want none, because the row is renewed", n, err)
	}
	if got := r.broker.ForUser(r.app.ID, "user-ann"); value(got.Secret) != "renewed words" || r.calls != 1 {
		t.Errorf("after the next pass the row answers %q and the provider was called %d times, want the renewed token and one call", value(got.Secret), r.calls)
	}
}

// TestRenewalOfARemovedRowLogsOneLine pins the one Info line of a sign-in
// that was removed while the provider answered: it names the server and the
// credential, and nothing of the token.
func TestRenewalOfARemovedRowLogsOneLine(t *testing.T) {
	ctx := context.Background()
	r := newRenewalRig(t)
	rows, err := r.store.Credentials().ListByApp(ctx, r.app.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %d, %v", len(rows), err)
	}
	r.during = func() {
		if err := r.broker.DeleteGrant(ctx, r.app.ID, "user-ann"); err != nil {
			t.Errorf("DeleteGrant: %v", err)
		}
	}
	if n, err := r.worker.RefreshDue(ctx); err != nil || n != 0 {
		t.Errorf("the pass renewed %d, %v; want none", n, err)
	}
	want := fmt.Sprintf(`level=INFO msg="A sign-in was removed while Straza renewed it, so the renewed one was not stored." app=renew-api credential=%s`+"\n", rows[0].ID)
	if got := r.log.String(); strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, want) {
		t.Errorf("the worker logged %q, want one line that ends in %q", got, want)
	}
	if got := r.broker.ForUser(r.app.ID, "user-ann"); got.Present {
		t.Error("the removed sign-in is answered again")
	}
}

// flakyStore fails some of the statements a renewal sends. update runs in
// place of the nth write of a row when it is set, with the write itself as
// land, and read runs ahead of the nth read of one row.
type flakyStore struct {
	store.Store
	update func(ctx context.Context, n int, land func() (store.Credential, error)) (store.Credential, error)
	read   func(n int) error
	writes int
	reads  int
}

func (s *flakyStore) Credentials() store.CredentialRepo { return flakyCreds{s.Store.Credentials(), s} }

type flakyCreds struct {
	store.CredentialRepo
	s *flakyStore
}

func (r flakyCreds) Update(ctx context.Context, was, next store.Credential) (store.Credential, error) {
	r.s.writes++
	land := func() (store.Credential, error) { return r.CredentialRepo.Update(ctx, was, next) }
	if r.s.update == nil {
		return land()
	}
	return r.s.update(ctx, r.s.writes, land)
}

func (r flakyCreds) GetByID(ctx context.Context, id string) (store.Credential, error) {
	r.s.reads++
	if r.s.read != nil {
		if err := r.s.read(r.s.reads); err != nil {
			return store.Credential{}, err
		}
	}
	return r.CredentialRepo.GetByID(ctx, id)
}

// TestRenewalWhoseWriteFails pins that a renewal the provider has answered
// is not lost to one failed statement or to the end of the pass, because the
// provider may take the old refresh token only once. The worker tries again
// until five writes were sent, on a context that has a bound of its own. A
// write that landed and whose answer was lost counts as stored. A row that
// changed or went meanwhile is left as it is, also after a failed write.
func TestRenewalWhoseWriteFails(t *testing.T) {
	const gone = "level=INFO"
	down := errors.New("the database did not answer")
	type write = func() (store.Credential, error)
	refuse := func(until int) func(*renewalRig, context.CancelFunc, int, write) (store.Credential, error) {
		return func(_ *renewalRig, _ context.CancelFunc, n int, land write) (store.Credential, error) {
			if n <= until {
				return store.Credential{}, down
			}
			return land()
		}
	}
	cases := []struct {
		name   string
		update func(r *renewalRig, end context.CancelFunc, n int, land write) (store.Credential, error)
		read   func(n int) error
		writes int
		done   bool
		want   string // what the store holds afterwards
		log    string // what the log has, no line when empty
	}{
		{name: "the first write is refused", update: refuse(1), writes: 2, done: true, want: "renewed words"},
		{name: "the first four writes are refused", update: refuse(4), writes: 5, done: true, want: "renewed words"},
		{name: "every write is refused", update: refuse(100), writes: 5, want: "old words", log: "oauth refresh could not persist"},
		{name: "the first write lands and its answer is lost", update: func(_ *renewalRig, _ context.CancelFunc, n int, land write) (store.Credential, error) {
			row, err := land()
			if n == 1 && err == nil {
				return store.Credential{}, down
			}
			return row, err
		}, writes: 2, done: true, want: "renewed words"},
		{name: "the pass ends ahead of the write", update: func(_ *renewalRig, end context.CancelFunc, _ int, land write) (store.Credential, error) {
			end()
			return land()
		}, writes: 1, done: true, want: "renewed words"},
		{name: "the pass ends and the first write is refused", update: func(_ *renewalRig, end context.CancelFunc, n int, land write) (store.Credential, error) {
			end()
			if n == 1 {
				return store.Credential{}, down
			}
			return land()
		}, writes: 2, done: true, want: "renewed words"},
		{name: "the read of a row that moved fails once", update: func(r *renewalRig, _ context.CancelFunc, n int, land write) (store.Credential, error) {
			if n == 1 {
				if _, err := NewBroker(r.store.Store.(*flakyStore).Store, r.broker.provider).SetAllowAgents(context.Background(), r.app.ID, "user-ann", true); err != nil {
					return store.Credential{}, err
				}
			}
			return land()
		}, read: func(n int) error {
			if n == 1 {
				return down
			}
			return nil
		}, writes: 3, done: true, want: "renewed words"},
		{name: "the person disconnects after a refused write", update: func(r *renewalRig, _ context.CancelFunc, n int, land write) (store.Credential, error) {
			if n == 1 {
				if err := r.broker.DeleteGrant(context.Background(), r.app.ID, "user-ann"); err != nil {
					return store.Credential{}, err
				}
				return store.Credential{}, down
			}
			return land()
		}, writes: 2, want: "", log: gone},
		{name: "the person signs in again after a refused write", update: func(r *renewalRig, _ context.CancelFunc, n int, land write) (store.Credential, error) {
			if n == 1 {
				if _, err := r.broker.SetGrant(context.Background(), r.app.ID, "user-ann", Grant{AccessToken: "newer words"}, GrantMeta{Provider: "p"}); err != nil {
					return store.Credential{}, err
				}
				return store.Credential{}, down
			}
			return land()
		}, writes: 2, want: "newer words"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRenewalRig(t)
			flaky := &flakyStore{Store: r.store.Store, read: tc.read}
			r.store.Store = flaky
			ctx, end := context.WithCancel(context.Background())
			defer end()
			flaky.update = func(ctx context.Context, n int, land func() (store.Credential, error)) (store.Credential, error) {
				if at, ok := ctx.Deadline(); !ok || time.Until(at) > renewTimeout {
					t.Errorf("write %d has the deadline %v, want one within %v", n, at, renewTimeout)
				}
				return tc.update(r, end, n, land)
			}
			n, _ := r.worker.RefreshDue(ctx)
			if (n == 1) != tc.done || flaky.writes != tc.writes {
				t.Errorf("the pass renewed %d after %d writes; want renewed %v after %d", n, flaky.writes, tc.done, tc.writes)
			}
			if r.calls != 1 {
				t.Errorf("the provider was called %d times, want once", r.calls)
			}
			if held := storedAccess(t, r); held != tc.want {
				t.Errorf("the store holds %q, want %q", held, tc.want)
			}
			if tc.done {
				if got := r.broker.ForUser(r.app.ID, "user-ann"); value(got.Secret) != "renewed words" {
					t.Errorf("the process answers %q, want the renewed token", value(got.Secret))
				}
			}
			if got := r.log.String(); (tc.log == "") != (got == "") || !strings.Contains(got, tc.log) {
				t.Errorf("the worker logged %q, want %q in it", got, tc.log)
			}
		})
	}
}

// storedAccess opens the access token of user-ann's row as the store holds
// it, empty when it holds none.
func storedAccess(t *testing.T, r *renewalRig) string {
	t.Helper()
	rows, err := r.store.Credentials().ListByApp(context.Background(), r.app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		return ""
	}
	plain, err := r.broker.provider.Open(rows[0].EncPayload)
	if err != nil {
		t.Fatal(err)
	}
	var g Grant
	if err := json.Unmarshal(plain, &g); err != nil {
		t.Fatal(err)
	}
	return g.AccessToken
}

// TestRenewalThatMayHaveLanded pins the renewal that landed while the store
// answered nothing the worker could tell it by: the pass counts it as
// failed, and the next pass loads what the store holds with no further
// provider call.
func TestRenewalThatMayHaveLanded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRenewalRig(t)
	down := errors.New("the database did not answer")
	flaky := &flakyStore{Store: r.store.Store, read: func(int) error { return down }}
	r.store.Store = flaky
	flaky.update = func(_ context.Context, n int, land func() (store.Credential, error)) (store.Credential, error) {
		row, err := land()
		if n == 1 {
			return store.Credential{}, down
		}
		return row, err
	}
	if n, err := r.worker.RefreshDue(ctx); err != nil || n != 0 {
		t.Errorf("the pass renewed %d, %v; want none", n, err)
	}
	if n, err := r.worker.RefreshDue(ctx); err != nil || n != 0 {
		t.Errorf("the next pass renewed %d, %v; want none, because the row is renewed", n, err)
	}
	if got := r.broker.ForUser(r.app.ID, "user-ann"); value(got.Secret) != "renewed words" || r.calls != 1 {
		t.Errorf("after the next pass the row answers %q and the provider was called %d times, want the renewed token and one call", value(got.Secret), r.calls)
	}
}

// TestRenewalWhenThePassEnds pins what the end of a pass, by a stop or by
// the end of its lease, does to the renewal in it. Once the provider was
// asked, its answer is waited for and stored, because the provider may have
// taken the old refresh token, and call, write and load together get
// renewTimeout from the end of the pass on. A pass that has ended asks no
// provider again.
func TestRenewalWhenThePassEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before bool          // the pass has ended before it starts, else during the first call
		takes  time.Duration // how long the provider takes after the end, for ever below 0
		calls  int
		want   string // what the store holds for the first person
		load   string // what the process answers for the first person
	}{
		{name: "the provider answers at once", calls: 1, want: "renewed words", load: "renewed words"},
		{name: "the provider answers a second later", takes: time.Second, calls: 1, want: "renewed words", load: "renewed words"},
		{name: "the provider never answers", takes: -1, calls: 1, want: "old words"},
		{name: "the pass ended before it started", before: true, want: "old words"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRenewalRig(t)
			past := time.Now().Add(-time.Minute)
			if _, err := r.broker.SetGrant(context.Background(), r.app.ID, "user-bob", Grant{AccessToken: "bob's old words", RefreshToken: "bob's renewal words"},
				GrantMeta{Provider: "p", ExpiresAt: &past}); err != nil {
				t.Fatal(err)
			}
			ctx, end := context.WithCancel(context.Background())
			defer end()
			hang := make(chan struct{})
			t.Cleanup(func() { close(hang) })
			calls := make(chan struct{}, 10)
			r.during = func() {
				calls <- struct{}{}
				end()
				if tc.takes < 0 {
					<-hang
				}
				time.Sleep(tc.takes)
			}
			if tc.before {
				end()
			}
			started := time.Now()
			_, err := r.worker.RefreshDue(ctx)
			if took := time.Since(started); took > renewTimeout+2*time.Second || (tc.takes < 0 && took < renewTimeout-time.Second) {
				t.Errorf("the pass ended after %v, want %v from its end at most", took, renewTimeout)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("the pass answered %v, want that it was cancelled", err)
			}
			if len(calls) != tc.calls {
				t.Errorf("the provider was asked %d times, want %d", len(calls), tc.calls)
			}
			if held := storedAccess(t, r); held != tc.want {
				t.Errorf("the store holds %q, want %q", held, tc.want)
			}
			if got := value(r.broker.ForUser(r.app.ID, "user-ann").Secret); got != tc.load {
				t.Errorf("the process answers %q, want %q", got, tc.load)
			}
		})
	}
}

// TestRenewalKeepsTheLimitOfTheClient pins that a provider which does not
// answer is waited for as long as the worker's HTTP client allows while the
// pass runs, and that the pass then goes on to the next sign-in.
func TestRenewalKeepsTheLimitOfTheClient(t *testing.T) {
	t.Parallel()
	r := newRenewalRig(t)
	past := time.Now().Add(-time.Minute)
	if _, err := r.broker.SetGrant(context.Background(), r.app.ID, "user-bob", Grant{AccessToken: "bob's old words", RefreshToken: "bob's renewal words"},
		GrantMeta{Provider: "p", ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	calls := make(chan struct{}, 10)
	r.during = func() {
		calls <- struct{}{}
		if len(calls) == 1 {
			<-hang
		}
	}
	r.worker.opts.HTTP = &http.Client{Timeout: 300 * time.Millisecond}
	started := time.Now()
	n, err := r.worker.RefreshDue(context.Background())
	if took := time.Since(started); err != nil || n != 1 || len(calls) != 2 || took > 5*time.Second {
		t.Errorf("the pass renewed %d with %d calls in %v, %v; want one of two, with the client's limit on the first", n, len(calls), took, err)
	}
	if got := value(r.broker.ForUser(r.app.ID, "user-bob").Secret); got != "renewed words" {
		t.Errorf("the process answers %q for bob, want the renewed token", got)
	}
}
