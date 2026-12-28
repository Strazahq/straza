package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestHeldCallOfABlockedCaller pins that a held call whose caller was
// revoked while it waited answers HTTP 403 with the revoke's own sentence
// on every door, whether this server still holds the subject or not, with
// one deny record under the rule that held it and its approval left unused.
func TestHeldCallOfABlockedCaller(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{})
	for i, tc := range []struct {
		name  string
		block func(h *heldCall)
		want  string
	}{
		{"the session revoked here, which drops the subject", func(h *heldCall) {
			r.app.refuseLocally([]string{h.s.claims.Session})
		}, revokedSessionMsg},
		{"the user revoked as another server's event says, which keeps the subject", func(h *heldCall) {
			r.app.denylist.RevokeUser(h.user.ID)
		}, revokedIdentityMsg},
		{"the user locked here", func(h *heldCall) {
			r.app.userRevokedCtx(context.Background(), h.user.ID, "locked by admin", store.RevocationOriginAdmin)
		}, revokedIdentityMsg},
		{"the user revoked and the role removed", func(h *heldCall) {
			h.unassign(t, h.role)
			r.app.denylist.RevokeUser(h.user.ID)
		}, revokedIdentityMsg},
	} {
		for j, door := range recheckDoors {
			t.Run(tc.name+" on "+door.name, func(t *testing.T) {
				h := newHeldCall(t, r, fmt.Sprintf("blk-%d-%d", i, j), "ghapp", "https://github.com")
				sent := r.up.calls()
				id, answer := h.sendHeld(t, door)
				tc.block(h)
				r.decide(t, id, "approved")
				if got := <-answer; got.ran || got.status != 403 || got.text != tc.want {
					t.Errorf("answer = %+v\nwant 403 %q", got, tc.want)
				}
				if n := r.up.calls() - sent; n != 0 {
					t.Errorf("the refused push sent %d calls to the server", n)
				}
				recs := h.pushRecords(t)
				if len(recs) != 1 {
					t.Fatalf("%d records, want one: %v", len(recs), recs)
				}
				if d := recs[0]; d["effect"] != "deny" || d["reason"] != tc.want || d["ruleId"] != "hold-push" || d["user"] != h.user.ID || d["event"] != door.event {
					t.Errorf("record = %s, want the deny under hold-push with %q", recordText(d), tc.want)
				}
				if used := r.approvalRow(t, id); used.State != "approved" || used.ConsumedAt != nil {
					t.Errorf("approval = %s used at %v, want an approved one that is unused", used.State, used.ConsumedAt)
				}
			})
		}
	}
}

// TestHeldCallMeetsAClockInThePolicy pins that a held call is judged again
// when nothing changed but the time, because a set's Rego may read the
// clock. The push is refused once the freeze of its rule began, as the same
// push sent then is.
func TestHeldCallMeetsAClockInThePolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		publish bool // an unrelated policy is published during the wait
		want    string
	}{
		{"under the same policy", false, recheckChangedText},
		{"under a newer policy", true, fmt.Sprintf(recheckDeniedText, "%s", "git pushes are frozen.")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGrantRig(t, grantRigOpts{})
			h := newHeldCall(t, r, "clock", "ghapp", "https://github.com")
			freeze := time.Now().Add(6 * time.Second)
			h.publish(t, recheckRules("hold-push", "ghapp", "git-approvers")+fmt.Sprintf(`  escape:
    rego: |
      package straza.ext

      deny contains msg if {
        input.event.toolName == "git_push"
        time.now_ns() >= %d
        msg := "git pushes are frozen"
      }
`, freeze.UnixNano()))
			id, answer := h.sendHeld(t, recheckDoors[0])
			time.Sleep(time.Until(freeze) + 100*time.Millisecond)
			if tc.publish {
				catActivate(t, r.app, h.name+"-more", recheckSet(h.name+"-more", "somebody-else", recheckRules("hold", "elsewhere", "git-approvers")))
			}
			r.decide(t, id, "approved")
			want := fmt.Sprintf(tc.want, id)
			if got := <-answer; got.ran || got.text != want {
				t.Errorf("answer = %+v\nwant %q", got, want)
			}
			if r.approvalRow(t, id).ConsumedAt != nil {
				t.Error("the refused push used its approval")
			}
			if d := h.pushRecords(t)[0]; d["effect"] != "deny" || d["setName"] != h.name || d["snapshot"] != r.app.snapshots.Current().ID {
				t.Errorf("record = %s, want the deny of %s under the policy of now", recordText(d), h.name)
			}
		})
	}
}

// nativeRule holds the tool of the built-in straza app for an approver.
func nativeRule(tool string) string {
	return strings.Replace(recheckRules("hold-native", "straza", "git-approvers"), "git_push", tool, 1)
}

// TestHeldBuiltInToolKeepsItsSubject pins that a held call of one of
// Straza's own tools goes on for the subject the check after its approval
// read: a change of another role does not turn it into a refusal that
// misses a role the session holds, not even one that lands while the
// approval is used, and the loss of the drafting role refuses it with the
// approval unused and nothing stored.
func TestHeldBuiltInToolKeepsItsSubject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var onUse func()
	var mu sync.Mutex
	hooks := &useHookStore{}
	r := newGrantRig(t, grantRigOpts{wrap: func(st store.Store) store.Store { hooks.Store = st; return hooks }})
	hooks.arm(func() {
		mu.Lock()
		f := onUse
		onUse = nil
		mu.Unlock()
		if f != nil {
			f()
		}
	})
	role := func(name string) store.Role {
		ro, err := r.app.store.Roles().GetByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return ro
	}
	draft, other := role(DraftConfigRole), role("other")
	submit := `{"documents":[` + jsonString(draftApp("weather", weatherURL, "The weather.")) + `]}`
	for i, tc := range []struct {
		name, tool, args string
		// waiting runs while the call waits, and using while it uses its
		// approval.
		waiting, using func(t *testing.T, h *heldCall)
		want           string // what the answer holds, or the refusal
	}{
		{name: "draft_submit with nothing changed", tool: "draft_submit", args: submit, want: `"draft"`},
		{name: "draft_submit with another role removed", tool: "draft_submit", args: submit, want: `"draft"`,
			waiting: func(t *testing.T, h *heldCall) { h.unassign(t, other) }},
		{name: "draft_submit with another role removed as the approval is used", tool: "draft_submit", args: submit, want: `"draft"`,
			using: func(t *testing.T, h *heldCall) { h.unassign(t, other) }},
		{name: "draft_submit with the drafting role removed", tool: "draft_submit", args: submit, want: recheckChangedText,
			waiting: func(t *testing.T, h *heldCall) { h.unassign(t, draft) }},
		{name: "draft_status with another role removed", tool: "draft_status", args: `{"draft":"99999"}`, want: "no such draft",
			waiting: func(t *testing.T, h *heldCall) { h.unassign(t, other) }},
		{name: "whoami with another role removed", tool: "whoami", args: `{}`, want: DraftConfigRole,
			waiting: func(t *testing.T, h *heldCall) { h.unassign(t, other) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHeldCall(t, r, fmt.Sprintf("nat-%d", i), "ghapp", "https://github.com")
			h.assign(t, draft, nil)
			h.assign(t, other, nil)
			h.publish(t, nativeRule(tc.tool))
			h.checkIn(t)
			ch := make(chan string, 1)
			go func() {
				_, out := r.post(t, h.s, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"straza__`+tc.tool+`","arguments":`+tc.args+`}}`)
				raw, _ := json.Marshal(out)
				ch <- string(raw)
			}()
			id := r.pendingOf(t, h.s)
			if tc.waiting != nil {
				tc.waiting(t, h)
			}
			if tc.using != nil {
				mu.Lock()
				onUse = func() { tc.using(t, h) }
				mu.Unlock()
			}
			r.decide(t, id, "approved")
			raw, refused := <-ch, tc.want == recheckChangedText
			want := tc.want
			if refused {
				want = fmt.Sprintf(tc.want, id)
			}
			if !strings.Contains(raw, want) || strings.Contains(raw, "does not hold it") {
				t.Errorf("the call answered %s\nwant %q", raw, want)
			}
			if used := r.approvalRow(t, id).ConsumedAt != nil; used == refused {
				t.Errorf("the approval is used = %v, want %v", used, !refused)
			}
			if tc.tool == "whoami" && (!strings.Contains(raw, h.role.Name) || strings.Contains(raw, `"other"`)) {
				t.Errorf("whoami answered %s, want the roles of now", raw)
			}
			rows, err := r.app.store.Drafts().List(ctx, store.DraftFilter{ProposerID: h.user.ID}, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if stored := len(rows); (stored == 1) != (tc.tool == "draft_submit" && !refused) {
				t.Errorf("%d drafts of the caller are stored", stored)
			}
			if recs := h.pushRecords(t); len(recs) != 1 || recs[0]["toolName"] != tc.tool {
				t.Errorf("records = %v, want one of %s", recs, tc.tool)
			}
		})
	}
}
