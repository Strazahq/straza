package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// TestRefusedStartIsTheReason pins what a call reads in a window whose session
// start the server refused: that refusal, and not the advice to restart, which
// brings the same refusal again. The status stays 409, after which a bridge
// starts a session of its own. A start that failed for another cause can
// succeed at the next one, so its window keeps the advice.
func TestRefusedStartIsTheReason(t *testing.T) {
	const (
		below   = `attestation level "advisory" is below the required level "managed". An administrator installs the Straza package for this system.`
		because = "no active Straza session, because the last start was refused: "
	)
	long := strings.Repeat("é", maxEventField)
	start := func(window string, status int, refusal string) func(*testing.T, *credRig) {
		return func(t *testing.T, r *credRig) {
			t.Helper()
			r.srv.with(func() { r.srv.checkinRefuse, r.srv.lanes.checkinFail = refusal, status })
			if _, err := r.start(alice, window); (err == nil) != (status == 0 && refusal == "") {
				t.Fatalf("the start of %q answered %v", window, err)
			}
		}
	}
	type steps = []func(*testing.T, *credRig)
	rows := []struct {
		name   string
		steps  steps
		window string // the window that asks, w1 when empty
		want   string
	}{
		{name: "no start", want: noSessionSentence},
		{name: "a refused start", steps: steps{start("w1", 0, below)}, want: because + below},
		{name: "a refusal that begins with the product's name", steps: steps{start("w1", 0, "Straza: this device or user has been revoked.")}, want: because + "this device or user has been revoked."},
		{name: "the last of two refused starts", steps: steps{start("w1", 0, "Another reason."), start("w1", 0, below)}, want: because + below},
		{name: "the refused start of another window", steps: steps{start("w1", 0, below)}, window: "w2", want: noSessionSentence},
		{name: "a refused start of no window", steps: steps{start("", 0, below)}, window: "-", want: because + below},
		{name: "a busy server after a refused start", steps: steps{start("w1", 0, below), start("w1", http.StatusTooManyRequests, "")}, want: noSessionSentence},
		{name: "a server error after a refused start", steps: steps{start("w1", 0, below), start("w1", http.StatusInternalServerError, "")}, want: noSessionSentence},
		{name: "a refused start after a server error", steps: steps{start("w1", http.StatusInternalServerError, ""), start("w1", 0, below)}, want: because + below},
		{name: "a session that is forgotten after a refused start and a good one", steps: steps{start("w1", 0, below), start("w1", 0, ""), func(_ *testing.T, r *credRig) {
			r.clock.Advance(forgetAfter + tokenLife + 1)
			r.s.forgetLapsed(r.s.account(alice.UID))
		}}, want: noSessionSentence},
		{name: "an enrollment after a refused start", steps: steps{start("w1", 0, below), func(_ *testing.T, r *credRig) { r.enroll(alice) }}, want: noSessionSentence},
		{name: "a sentence without an end", steps: steps{start("w1", 0, long)}, want: because + long[:maxEventField]},
		{name: "the refused starts of more windows than one user can have", steps: steps{start("w1", 0, below), func(t *testing.T, r *credRig) {
			t.Helper()
			a := r.s.account(alice.UID)
			for i := range maxWindows {
				a.noteStart(localapi.Harness{Name: "claude-code", Session: fmt.Sprintf("more%d", i)},
					&agentguard.StatusError{Status: http.StatusForbidden, Msg: below}, r.clock.Now())
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if len(a.refusedStarts) != maxWindows {
				t.Errorf("the service keeps %d refusals, want at most %d", len(a.refusedStarts), maxWindows)
			}
		}}, want: noSessionSentence},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			for _, step := range row.steps {
				step(t, r)
			}
			h := localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w1"}
			switch row.window {
			case "":
			case "-":
				h.Session = ""
			default:
				h.Session = row.window
			}
			var refused *Refused
			if ses, err := r.s.Session(context.Background(), alice, h, false); !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Sentence != row.want || ses.ID != "" {
				t.Fatalf("the window reads %+v, %v\nwant 409 %q", ses, err, row.want)
			}
			// The hook of the window's next tool call reads the same.
			w := serveAs(newAPI(r.s, Options{Log: slog.New(slog.DiscardHandler)}), alice.UID, http.MethodPost, localapi.RouteDecide,
				localapi.DecideRequest{Harness: h, Event: policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "ls"}})
			if w.Code != http.StatusConflict || refusalOf(t, w) != row.want {
				t.Errorf("the decide route answered %d %q", w.Code, w.Body.String())
			}
		})
	}
}

// TestBridgeStartsAfterARefusedStart pins that a refused start keeps no bridge
// from starting a session once the server lets it.
func TestBridgeStartsAfterARefusedStart(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	bridge := localapi.Harness{Name: "claude-code", Version: "mcp"}
	a := newAPI(r.s, Options{Log: slog.New(slog.DiscardHandler)})
	r.srv.with(func() { r.srv.checkinRefuse = "this user is disabled." })
	for range 2 {
		var refused *Refused
		if _, err := a.proxySession(context.Background(), alice, bridge); !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Sentence != "this user is disabled." {
			t.Fatalf("the bridge reads %v, want the server's refusal as it is", err)
		}
	}
	r.srv.with(func() { r.srv.checkinRefuse = "" })
	if ses, err := a.proxySession(context.Background(), alice, bridge); err != nil || ses.ID == "" {
		t.Errorf("the bridge got %+v, %v once the server let it", ses, err)
	}
}
