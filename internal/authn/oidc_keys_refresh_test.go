package authn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestRefreshDropsARemovedKey pins that a key which the provider lists no
// more stops working with the next RefreshKeys, although strazad holds every
// key the sign-ins need and none of them makes it ask. Within keyFetchPause
// of a read that worked RefreshKeys asks nothing.
func TestRefreshDropsARemovedKey(t *testing.T) {
	ctx := context.Background()
	p := newStageIDP(t)
	v, err := newDiscovered(ctx, p.issuer(), "", "straza", platformUsers(t), true)
	if err != nil {
		t.Fatal(err)
	}
	first, second := p.token("first", p.listed["first"], nil), p.token("second", p.listed["second"], nil)
	step := func(name, raw, want string) {
		t.Helper()
		if got, err := outcome(v, raw); got != want {
			t.Errorf("%s: %s, %v; want it %s", name, got, err, want)
		}
	}
	refresh := func(name string) {
		t.Helper()
		if held, err := v.RefreshKeys(ctx); !held || err != nil {
			t.Errorf("%s: RefreshKeys = %v, %v, want true and no error", name, held, err)
		}
	}
	step("the first key", first, taken)
	p.answerKeys(p.keyDocument("second"))
	asked := p.countKeys()
	refresh("a moment after a read")
	step("the removed key before the read", first, taken)
	step("the key beside it", second, taken)
	if n := asked.Load(); n != 0 {
		t.Errorf("strazad asked for the keys %d times within the pause, want none", n)
	}
	fetchedLongAgo(v)
	step("the removed key, which strazad still holds", first, taken)
	refresh("later")
	step("the removed key after the read", first, refused)
	step("the key beside it after the read", second, taken)
	if n := asked.Load(); n != 1 {
		t.Errorf("strazad asked for the keys %d times, want once, by RefreshKeys", n)
	}
}

// TestRefreshThatBringsNoKeys pins that a RefreshKeys whose read fails, or
// brings no usable key, leaves the held keys, says so, and names the address
// and the cause. A verifier that holds none says that too. The next read
// that works replaces the keys at once, without a pause.
func TestRefreshThatBringsNoKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys http.HandlerFunc // nil stops the provider
		want string
	}{
		{name: "the provider is away", want: "reach the identity provider's keys at "},
		{name: "the connection ends without an answer", keys: drops, want: "reach the identity provider's keys at "},
		{name: "no answer within the limit", keys: hangs, want: "reach the identity provider's keys at "},
		{name: "a maintenance page", keys: answers(503, maintenancePage), want: "answered HTTP 503"},
		{name: "a maintenance page under HTTP 200", keys: answers(200, maintenancePage), want: "are not a JSON key set"},
		{name: "an empty list of keys", keys: answers(200, `{"keys":[]}`), want: "hold no key for signatures"},
		{name: "a status in JSON", keys: answers(200, `{"status":"maintenance"}`), want: "hold no key for signatures"},
		{name: "keys for encryption only", keys: answers(200, encryptionKeys(t)), want: "hold no key for signatures"},
		{name: "a page of 1 MiB and one byte", keys: answers(200, strings.Repeat(" ", 1<<20+1)), want: tooLong},
	} {
		for _, holds := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, a key held %v", tc.name, holds), func(t *testing.T) {
				ctx := context.Background()
				p := newStageIDP(t)
				v, err := newDiscovered(ctx, p.issuer(), "", "straza", platformUsers(t), true)
				if err != nil {
					t.Fatal(err)
				}
				first := p.token("first", p.listed["first"], nil)
				if holds {
					if got, err := outcome(v, first); got != taken {
						t.Fatalf("setup, a sign-in that reads the keys: %s, %v", got, err)
					}
				}
				if tc.keys == nil {
					p.srv.Close()
				} else {
					p.answerKeys(tc.keys)
				}
				v.client.Timeout = 300 * time.Millisecond
				fetchedLongAgo(v)
				held, err := v.RefreshKeys(ctx)
				if held != holds || err == nil {
					t.Fatalf("RefreshKeys = %v, %v, want %v and an error", held, err, holds)
				}
				for _, want := range []string{p.srv.URL + stageKeysPath, tc.want} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not say %q", err, want)
					}
				}
				want := unsaid
				if holds {
					want = taken
				}
				if got, err := outcome(v, first); got != want {
					t.Errorf("a sign-in after it: %s, %v; want it %s", got, err, want)
				}
				if tc.keys == nil {
					return
				}
				v.client.Timeout = providerTimeout
				p.answerKeys(p.keyDocument("second"))
				if held, err := v.RefreshKeys(ctx); !held || err != nil {
					t.Fatalf("RefreshKeys once the provider answers = %v, %v, want true and no error", held, err)
				}
				if got, err := outcome(v, first); got != refused {
					t.Errorf("the key the provider dropped: %s, %v; want it refused", got, err)
				}
			})
		}
	}
}

// TestRefreshBeforeDiscover pins that a RefreshKeys of a verifier that never
// read the provider's document asks nothing and gives the cause of that.
func TestRefreshBeforeDiscover(t *testing.T) {
	p := newStageIDP(t)
	asked := p.countKeys()
	p.answerDoc(answers(503, maintenancePage))
	v := NewExternalVerifier(p.issuer(), "", "straza", platformUsers(t), true)
	_ = v.Discover(context.Background())
	held, err := v.RefreshKeys(context.Background())
	if held || kindOf(err) != kindUnavailable || !strings.Contains(err.Error(), "answered HTTP 503") {
		t.Errorf("RefreshKeys = %v, %v, want no key and the cause of the failed Discover", held, err)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("strazad asked for the keys %d times, want none before it knows their address", n)
	}
}

// heldAnswer is a RoundTripper that answers with answer once release is
// closed. It counts the requests and those that the client gave up. A test
// runs it under synctest, whose Wait returns when every caller waits.
type heldAnswer struct {
	answer         http.HandlerFunc
	release        chan struct{}
	asked, givenUp atomic.Int64
}

// RoundTrip implements http.RoundTripper.
func (h *heldAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	h.asked.Add(1)
	select {
	case <-h.release:
	case <-req.Context().Done():
		h.givenUp.Add(1)
		return nil, req.Context().Err()
	}
	rec := httptest.NewRecorder()
	h.answer(rec, req)
	return rec.Result(), nil
}

// TestRefreshSharesTheRequest pins that a RefreshKeys and a sign-in that
// needs the keys make one request together, whichever of them is first, and
// that the end of the refresh's context, which is the stop of strazad, ends
// the refresh at once. A request that the refresh started ends with it, and
// the sign-in that waits for it is not judged. One that the sign-in started
// goes on, and the sign-in is taken.
func TestRefreshSharesTheRequest(t *testing.T) {
	p := newStageIDP(t)
	users := platformUsers(t)
	for _, tc := range []struct {
		name         string
		refreshFirst bool
		stops        bool
		signIn       string
		refreshFails bool
		givenUp      int64
	}{
		{name: "the sign-in is first", signIn: taken},
		{name: "the refresh is first", refreshFirst: true, signIn: taken},
		{name: "the sign-in is first and strazad stops", stops: true, signIn: taken, refreshFails: true},
		{name: "the refresh is first and strazad stops", refreshFirst: true, stops: true, signIn: unsaid, refreshFails: true, givenUp: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				idp := &heldAnswer{answer: p.keyDocument("first"), release: make(chan struct{})}
				v := NewExternalVerifier(p.issuer(), "", "straza", users, true)
				v.keys.Store(&providerKeys{client: &http.Client{Timeout: providerTimeout, Transport: idp}, uri: p.srv.URL + stageKeysPath})
				raw := p.token("first", p.listed["first"], nil)
				ctx, stop := context.WithCancel(context.Background())
				defer stop()

				var signIn string
				var refreshed bool
				var refreshErr error
				calls := []func(){
					func() {
						_, err := v.verifyToken(context.Background(), raw)
						switch {
						case err == nil:
							signIn = taken
						case errors.As(err, new(*ProviderUnavailableError)):
							signIn = unsaid
						default:
							signIn = refused
						}
					},
					func() { _, refreshErr = v.RefreshKeys(ctx); refreshed = true },
				}
				if tc.refreshFirst {
					slices.Reverse(calls)
				}
				for _, call := range calls {
					go call()
					synctest.Wait()
				}
				if n := idp.asked.Load(); n != 1 {
					t.Errorf("the provider was asked %d times, want the one request shared", n)
				}
				if tc.stops {
					stop()
					synctest.Wait()
					if !refreshed || idp.givenUp.Load() != tc.givenUp {
						t.Errorf("after the stop the refresh returned %v, with %d requests given up; want true and %d", refreshed, idp.givenUp.Load(), tc.givenUp)
					}
				}
				close(idp.release)
				synctest.Wait()
				if signIn != tc.signIn {
					t.Errorf("the sign-in was %q, want it %s", signIn, tc.signIn)
				}
				if !refreshed || (refreshErr != nil) != tc.refreshFails {
					t.Errorf("the refresh returned %v with %v, want an error %v", refreshed, refreshErr, tc.refreshFails)
				}
				if n := idp.asked.Load(); n != 1 {
					t.Errorf("the provider was asked %d times in all, want once", n)
				}
				if took := time.Since(began); took != 0 {
					t.Errorf("it took %v, so a time limit ended a wait", took)
				}
			})
		})
	}
}
