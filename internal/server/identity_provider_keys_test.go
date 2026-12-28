package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// wantKeysLine is the Warn line about a read of the signing keys that
// failed, word for word.
func wantKeysLine(issuer, cause string) string {
	return "strazad could not read the signing keys of the identity provider " + issuer + " again (" + cause + "). " +
		"Sign-ins go on with the keys it has, and a key removed at the provider stays valid until a read works."
}

// TestRereadProviderKeys pins the times of the reads of the provider's
// signing keys and their log lines. A read comes every ten minutes, counted
// from the end of the one before. One that fails logs the Warn line with its
// cause, so the lines are ten minutes apart or more, and one that works logs
// nothing. While strazad holds no key nobody can sign in, and the line says
// that instead. A stop ends the worker without a line, while it waits and
// while it reads.
func TestRereadProviderKeys(t *testing.T) {
	const issuer = "https://idp.example"
	down := func(n int) error { return fmt.Errorf("down %d", n) }
	for _, tc := range []struct {
		name string
		// read answers the nth read, counted from 1.
		read  func(ctx context.Context, n int) (bool, error)
		stop  time.Duration
		reads []string
		lines []string
	}{
		{name: "every read works", read: func(context.Context, int) (bool, error) { return true, nil }, stop: 35 * time.Minute,
			reads: []string{"10m0s", "20m0s", "30m0s"}},
		{name: "the provider is away", read: func(_ context.Context, n int) (bool, error) { return true, down(n) }, stop: 25 * time.Minute,
			reads: []string{"10m0s", "20m0s"},
			lines: []string{"10m0s WARN " + wantKeysLine(issuer, "down 1"), "20m0s WARN " + wantKeysLine(issuer, "down 2")}},
		{name: "one read fails", stop: 35 * time.Minute, reads: []string{"10m0s", "20m0s", "30m0s"},
			read: func(_ context.Context, n int) (bool, error) {
				if n == 2 {
					return true, down(n)
				}
				return true, nil
			},
			lines: []string{"20m0s WARN " + wantKeysLine(issuer, "down 2")}},
		{name: "a slow failure and a quick one", stop: 25 * time.Minute, reads: []string{"10m0s", "20m8s"},
			read: func(_ context.Context, n int) (bool, error) {
				if n == 1 {
					time.Sleep(8 * time.Second)
				}
				return true, down(n)
			},
			lines: []string{"10m8s WARN " + wantKeysLine(issuer, "down 1"), "20m8s WARN " + wantKeysLine(issuer, "down 2")}},
		{name: "strazad holds no key yet", read: func(_ context.Context, n int) (bool, error) { return n > 1, down(n) }, stop: 25 * time.Minute,
			reads: []string{"10m0s", "20m0s"},
			lines: []string{"10m0s WARN " + wantAwayLine(issuer, "down 1"), "20m0s WARN " + wantKeysLine(issuer, "down 2")}},
		{name: "a stop while it waits", read: func(context.Context, int) (bool, error) { return true, down(1) }, stop: 9 * time.Minute},
		{name: "a stop while it reads", stop: 10*time.Minute + 3*time.Second, reads: []string{"10m0s"},
			read: func(ctx context.Context, _ int) (bool, error) { <-ctx.Done(); return true, ctx.Err() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				at := func() string { return time.Since(began).String() }
				ctx, cancel := context.WithTimeout(context.Background(), tc.stop)
				defer cancel()
				log := &timedLines{at: at}
				var reads []string
				rereadProviderKeys(ctx, slog.New(log), issuer, func(ctx context.Context) (bool, error) {
					reads = append(reads, at())
					return tc.read(ctx, len(reads))
				})
				if at() != tc.stop.String() {
					t.Errorf("the worker returned after %s, want the stop at %s", at(), tc.stop)
				}
				if !slices.Equal(reads, tc.reads) {
					t.Errorf("reads at %v, want %v", reads, tc.reads)
				}
				if !slices.Equal(log.lines, tc.lines) {
					t.Errorf("log lines:\n%s\nwant:\n%s", strings.Join(log.lines, "\n"), strings.Join(tc.lines, "\n"))
				}
			})
		})
	}
}

// oneUser is a UserRepo that knows the one person who signs in.
type oneUser struct{ store.UserRepo }

// GetByExternalID implements store.UserRepo.
func (oneUser) GetByExternalID(context.Context, string) (store.User, error) {
	return store.User{ID: "u-ada", Username: "ext-ada", Status: store.UserActive}, nil
}

// TestProviderKeysWorker pins the worker with the real verifier and a
// provider over HTTP, on a clock of its own. The reads begin when the
// provider's document was read, at the start or later. A key that was removed
// at the provider signs people in until the next read and is refused from
// then on, while the key beside it works all the time.
func TestProviderKeysWorker(t *testing.T) {
	for _, away := range []bool{false, true} {
		t.Run(fmt.Sprintf("the provider was away at the start %v", away), func(t *testing.T) {
			p := newSwitchIDP(t)
			// A connection that is kept open would hold the test's clock.
			p.srv.Config.SetKeepAlivesEnabled(false)
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(context.Background())
				defer stop()
				issuer := p.srv.URL
				v := authn.NewExternalVerifier(issuer, "", "straza", oneUser{}, false)
				if !away {
					p.up(issuer, "first", "second")
				}
				if err := v.Discover(ctx); (err != nil) != away {
					t.Fatalf("Discover = %v, want an error %v", err, away)
				}
				app := &App{cfg: config.Config{OIDC: config.OIDC{Issuer: issuer}}, log: slog.New(slog.DiscardHandler), external: v}
				ended := false
				go func() { app.runIdentityProvider(ctx); ended = true }()
				signIn := func(name, kid string, want bool) {
					t.Helper()
					_, err := v.VerifyLogin(ctx, p.token(kid, kid))
					if (err == nil) != want || errors.As(err, new(*authn.ProviderUnavailableError)) {
						t.Errorf("%s, a sign-in under the %s key = %v, want it taken %v", name, kid, err, want)
					}
				}

				if away {
					// Tries fail until the provider is there after a minute,
					// and the one at 1m15s works.
					time.Sleep(time.Minute)
					p.up(issuer, "first", "second")
					time.Sleep(15 * time.Second)
					synctest.Wait()
				}
				signIn("before", "first", true)
				p.up(issuer, "second")
				time.Sleep(10*time.Minute - time.Nanosecond)
				synctest.Wait()
				signIn("just before the read", "first", true)
				signIn("just before the read", "second", true)
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				signIn("after the read", "first", false)
				signIn("after the read", "second", true)

				p.up(issuer, "first")
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				signIn("after the next read", "second", false)
				signIn("after the next read", "first", true)

				stop()
				synctest.Wait()
				if !ended {
					t.Error("the worker goes on after the stop")
				}
			})
		})
	}
}

// TestProviderKeysWorkerRuns pins that strazad starts the worker also for a
// provider that answered at the start, where nothing is left to discover.
// The test runs beside no other, so the one worker it sees is its own.
func TestProviderKeysWorkerRuns(t *testing.T) {
	workers := func() int {
		buf := make([]byte, 4<<20)
		return strings.Count(string(buf[:runtime.Stack(buf, true)]), "server.rereadProviderKeys(")
	}
	eventually(t, "the end of the workers of earlier tests", func() bool { return workers() == 0 })
	p := newSwitchIDP(t)
	p.up(p.srv.URL, "first")
	testApp(t, signInThrough(p))
	eventually(t, "the start of the worker", func() bool { return workers() == 1 })
}

// TestRemovedProviderKeyIsRefusedWithARecord pins what a person and the
// audit trail get for a key that was removed at the provider: 200 while
// strazad holds the key, and the 401 with one login failure record once it
// read the keys again. strazad reads nothing within ten seconds of a read
// that worked, so the test asks until the key is gone.
func TestRemovedProviderKeyIsRefusedWithARecord(t *testing.T) {
	t.Parallel()
	p := newSwitchIDP(t)
	p.up(p.srv.URL, "first", "second")
	app, base := testApp(t, signInThrough(p))
	checkin := func(kid string) (int, map[string]any) {
		return postJSON(t, base+"/v1/checkin", map[string]any{"id_token": p.token(kid, kid), "harness": map[string]string{"name": "console", "version": "1"},
			"attestation": map[string]any{"managed": false, "hashes": map[string]string{}}})
	}
	if code, out := checkin("first"); code != http.StatusOK {
		t.Fatalf("a sign-in under the first key = %d %v, want 200", code, out)
	}
	p.up(p.srv.URL, "second")
	if code, out := checkin("first"); code != http.StatusOK {
		t.Fatalf("a sign-in under the removed key before the read = %d %v, want 200", code, out)
	}
	since := outboxSince(t, app)
	var out map[string]any
	eventually(t, "the refusal of the removed key", func() bool {
		if held, err := app.external.RefreshKeys(context.Background()); !held || err != nil {
			t.Fatalf("RefreshKeys = %v, %v, want true and no error", held, err)
		}
		var code int
		code, out = checkin("first")
		return code == http.StatusUnauthorized
	})
	if out["error"] != "login not accepted" {
		t.Errorf("the refusal says %v, want login not accepted", out["error"])
	}
	if recs := since("straza.audit.authn", loginFailed); len(recs) != 1 || recs[0]["reason"] != "login not accepted" {
		t.Errorf("login failure records = %v, want one", recs)
	}
	if code, out := checkin("second"); code != http.StatusOK {
		t.Errorf("a sign-in under the key that is left = %d %v, want 200", code, out)
	}
}
