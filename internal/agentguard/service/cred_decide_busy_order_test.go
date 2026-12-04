package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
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
	r.srv.with(func() { r.srv.decideBusy, r.srv.busyMsg, r.srv.busyAfter, r.srv.decideAt = 1, decideBusy, "1", nil })
	go func() {
		for {
			var n int
			r.srv.with(func() { n = len(r.srv.decideAt) })
			if n >= 1 {
				r.srv.expireSessions()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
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
