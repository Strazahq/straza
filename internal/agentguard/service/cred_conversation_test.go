package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestConversationID pins the conversation id a check-in carries: the
// harness's own session id as it is, or none when strazad would read it as
// absent.
func TestConversationID(t *testing.T) {
	long := strings.Repeat("c", conversationMax)
	for _, tc := range []struct{ name, session, want string }{
		{"a UUID", "5f0c2e7a-91b4-4d3e-8a6f-2c7d1b9e0f45", "5f0c2e7a-91b4-4d3e-8a6f-2c7d1b9e0f45"},
		{"none", "", ""},
		{"256 bytes", long, long},
		{"257 bytes", long + "c", ""},
		{"256 bytes, not ASCII", strings.Repeat("ž", conversationMax/2), strings.Repeat("ž", conversationMax/2)},
		{"256 characters of two bytes", strings.Repeat("ž", conversationMax), ""},
		{"spaces and slashes", "work item/7", "work item/7"},
		{"a NUL character", "c\x00d", ""},
		{"a line break", "c\nd", ""},
		{"an escape character", "c\x1b[31md", ""},
		{"a delete character", "c\x7fd", ""},
		{"a control character past ASCII", "c\u0085d", ""},
		{"bytes that are not UTF-8", "c\xffd", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := conversationID(tc.session); got != tc.want {
				t.Fatalf("conversationID = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCredCheckinConversation pins which check-ins carry the conversation:
// the start of a named window and its re-acquire, before and after a restart
// of the service, and neither a refresh nor a session that belongs to no
// window. An id that is left out never stops the start.
func TestCredCheckinConversation(t *testing.T) {
	ctx := context.Background()
	w := func(id string) localapi.Harness {
		return localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: id}
	}
	last := func(t *testing.T, r *credRig) any {
		t.Helper()
		starts := startsOf(r.checkinBodies(t))
		if len(starts) == 0 {
			t.Fatal("no check-in started a session")
		}
		return starts[len(starts)-1]["conversation"]
	}
	for _, tc := range []struct {
		name, session string
		want          any
	}{
		{"a named window", "w1", "w1"},
		{"no window", "", nil},
		{"an id of 256 bytes", strings.Repeat("c", conversationMax), strings.Repeat("c", conversationMax)},
		{"an id of 257 bytes", strings.Repeat("c", conversationMax+1), nil},
		{"an id with a control character", "w\x00one", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			ses, err := r.s.Start(ctx, alice, w(tc.session), "~/one")
			if err != nil || ses.ID == "" {
				t.Fatalf("the start: %+v, %v, want a session", ses, err)
			}
			if got := last(t, r); got != tc.want {
				t.Fatalf("conversation = %v, want %v", got, tc.want)
			}
		})
	}

	for _, restart := range []bool{false, true} {
		name := "a re-acquire after a refused refresh"
		if restart {
			name = "a re-acquire after a restart of the service"
		}
		t.Run(name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			first, err := r.s.Start(ctx, alice, w("w1"), "~/one")
			if err != nil {
				t.Fatal(err)
			}
			if restart {
				r.restart()
			}
			before := len(startsOf(r.checkinBodies(t)))
			r.srv.expireSessions()
			r.clock.Advance(tokenLife - renewBefore + 20*time.Second)
			got, err := r.s.Session(ctx, alice, w("w1"), false)
			if err != nil || got.ID == first.ID {
				t.Fatalf("after the refused refresh: %+v, %v, want a new session", got, err)
			}
			bodies := r.checkinBodies(t)
			starts := startsOf(bodies)
			if len(starts) != before+1 || starts[before]["conversation"] != "w1" {
				t.Fatalf("starts = %v, want one more with the conversation w1", starts)
			}
			if len(starts) == len(bodies) {
				t.Fatal("no refresh was sent before the re-acquire")
			}
			for _, b := range bodies {
				if _, refresh := b["session_token"]; refresh && b["conversation"] != nil {
					t.Errorf("a refresh carries the conversation: %v", b)
				}
			}
		})
	}

	t.Run("a session for a caller that names no window, beside a lapsed one", func(t *testing.T) {
		r := newCredRig(t)
		r.enroll(alice)
		if _, err := r.s.Start(ctx, alice, w("w1"), "~/one"); err != nil {
			t.Fatal(err)
		}
		before := len(startsOf(r.checkinBodies(t)))
		r.clock.Advance(tokenLife + time.Minute)
		if _, err := r.s.Session(ctx, alice, w(""), false); err != nil {
			t.Fatal(err)
		}
		if starts := startsOf(r.checkinBodies(t)); len(starts) == before || last(t, r) != nil {
			t.Fatalf("starts = %v, want one more, without a conversation", starts)
		}
	})
}
