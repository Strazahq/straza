package service

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// A 429 then a 401: the bounce renews, the ask after it carries the fresh
// token, and the 200 decides.
func TestDecideBusyThenBounce(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	ses, err := r.start(alice, "w1")
	if err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	r.srv.with(func() {
		r.srv.decideBusy, r.srv.busyMsg, r.srv.busyAfter, r.srv.busyExpires, r.srv.decideAt = 1, decideBusy, "1", true, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := r.s.Decide(ctx, ses, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec}, "", "", nil)
	if err != nil || out.Answer.Effect != policy.EffectAllow || !out.Bounced {
		t.Fatalf("decide = %+v, %v, bounced %v, want allow after a bounce", out.Answer, err, out.Bounced)
	}
	r.srv.with(func() {
		if len(r.srv.decideAt) != 2 {
			t.Errorf("bound asks = %d, want 2", len(r.srv.decideAt))
		}
	})
}

// A 401 then three 429s: four asks in all, and the deny is strazad's 429.
func TestDecideBounceThenThreeBusy(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	ses, err := r.start(alice, "w1")
	if err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	r.srv.expireSessions()
	r.srv.with(func() { r.srv.decideBusy, r.srv.busyMsg, r.srv.busyAfter, r.srv.decideAt = 3, decideBusy, "1", nil })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := r.s.Decide(ctx, ses, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec}, "", "", nil)
	var refuse *agentguard.StatusError
	if !errors.As(err, &refuse) || refuse.Status != http.StatusTooManyRequests || !out.Bounced {
		t.Fatalf("decide err = %v, bounced %v, want a 429 after one bounce", err, out.Bounced)
	}
	if got := onlineDenyReason(err, "a", "b"); got != decideBusy {
		t.Errorf("reason = %q", got)
	}
	r.srv.with(func() {
		if len(r.srv.decideAt) != 3 {
			t.Errorf("bound asks = %d, want 3 (plus the 401)", len(r.srv.decideAt))
		}
	})
}

// No Retry-After waits busyWaitMax.
func TestDecideBusyNoHeaderWaitsMax(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	ses, err := r.start(alice, "w1")
	if err != nil {
		t.Fatal(err)
	}
	r.srv.with(func() { r.srv.decideBusy, r.srv.busyMsg, r.srv.busyAfter, r.srv.decideAt = 1, decideBusy, "", nil })
	out, err := r.s.Decide(context.Background(), ses, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec}, "", "", nil)
	if err != nil || out.Answer.Effect != policy.EffectAllow {
		t.Fatalf("decide = %+v, %v", out.Answer, err)
	}
	r.srv.with(func() {
		if at := r.srv.decideAt; len(at) != 2 || at[1].Sub(at[0]) < busyWaitMax {
			t.Errorf("asks %v, want two, %v apart", at, busyWaitMax)
		}
	})
}

// roundTrip answers a request in memory.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestDecideBusyWaits pins when Decide asks again after a 429 and when it
// gives up, to the instant: after the Retry-After as it is up to 2 seconds,
// after 2 seconds for a longer one or none, and at the call's own deadline.
// strazad answers in memory and the clock moves only while Decide waits, so
// no row measures the machine.
func TestDecideBusyWaits(t *testing.T) {
	const s = time.Second
	rows := []struct {
		name     string
		busy     int // 429s strazad answers before it decides
		after    string
		deadline time.Duration
		asks     []time.Duration // when strazad got each ask
		took     time.Duration
	}{
		{"a Retry-After of 1", 1, "1", time.Minute, []time.Duration{0, s}, s},
		{"a Retry-After of 2", 1, "2", time.Minute, []time.Duration{0, 2 * s}, 2 * s},
		{"a Retry-After of 3", 1, "3", time.Minute, []time.Duration{0, 2 * s}, 2 * s},
		{"a Retry-After of 60", 1, "60", time.Minute, []time.Duration{0, 2 * s}, 2 * s},
		{"no Retry-After", 1, "", time.Minute, []time.Duration{0, 2 * s}, 2 * s},
		{"a Retry-After of 0", 1, "0", time.Minute, []time.Duration{0, 2 * s}, 2 * s},
		{"a 429 on every ask", 3, "1", time.Minute, []time.Duration{0, s, 2 * s}, 2 * s},
		{"a deadline inside the first wait", 3, "2", s / 2, []time.Duration{0}, s / 2},
		{"a deadline inside the second wait", 3, "2", 3 * s, []time.Duration{0, 2 * s}, 3 * s},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				var asks []time.Duration
				strazad := roundTrip(func(req *http.Request) (*http.Response, error) {
					asks = append(asks, time.Since(began))
					resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req, Body: io.NopCloser(strings.NewReader(`{"effect":"allow"}`))}
					if len(asks) <= row.busy {
						resp.StatusCode, resp.Body = http.StatusTooManyRequests, http.NoBody
						if row.after != "" {
							resp.Header.Set("Retry-After", row.after)
						}
					}
					return resp, nil
				})
				ses := Session{UID: "1000", Harness: localapi.Harness{Name: "claude-code", Session: "w1"}}
				store := &credStore{accounts: map[string]*account{ses.UID: {
					rec: &enrollment{Kind: localapi.KindPerson}, key: make(ed25519.PrivateKey, ed25519.PrivateKeySize),
					api:      &agentguard.Client{Base: "http://strazad.test", HTTP: &http.Client{Transport: strazad}},
					sessions: map[sessKey]*heldSession{{ses.Harness.Name, ses.Harness.Session}: {s: ses, token: "session-token"}},
				}}}
				ctx, cancel := context.WithTimeout(context.Background(), row.deadline)
				defer cancel()
				out, err := store.Decide(ctx, ses, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec}, "", "", nil)
				if took := time.Since(began); took != row.took || !slices.Equal(asks, row.asks) {
					t.Errorf("Decide took %v and asked at %v, want %v and %v", took, asks, row.took, row.asks)
				}
				var refuse *agentguard.StatusError
				if decided := len(row.asks) > row.busy; decided && (err != nil || out.Answer.Effect != policy.EffectAllow) {
					t.Errorf("decide = %+v, %v, want strazad's allow", out.Answer, err)
				} else if !decided && (!errors.As(err, &refuse) || refuse.Status != http.StatusTooManyRequests) {
					t.Errorf("decide error = %v, want strazad's 429", err)
				}
			})
		})
	}
}
