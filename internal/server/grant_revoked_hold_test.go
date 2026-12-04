package server

import (
	"context"
	"encoding/json"
	"testing"
)

// TestGrantRefusedAfterRevokeDuringHold pins the denylist check of a held
// git grant after its decision, the check callTool makes after its own. A
// push grant held for a person and approved is refused, with 403 and the
// sentence gatewayAuth answers, when its session was revoked or its user
// locked while it waited, and its one record is the deny with that
// sentence under the allowing rule. The resource server cannot see
// Straza's denylist, so a grant issued here would push for its 120
// seconds. With neither, the approved push gets its grant and one allow
// record.
func TestGrantRefusedAfterRevokeDuringHold(t *testing.T) {
	t.Parallel()
	r := newGrantRig(t, grantRigOpts{})
	cases := []struct {
		name  string
		block func(s *grantSessionT) (lift func())
		want  string // the refusal sentence, "" for the grant
	}{
		{"session revoked", func(s *grantSessionT) func() {
			// What revokeSession does on this server once the row ends.
			r.app.refuseLocally([]string{s.claims.Session})
			return func() {}
		}, revokedSessionMsg},
		{"user locked", func(s *grantSessionT) func() {
			// What the lock's kill switch does on this server.
			r.app.denylist.revokeUser(s.claims.Subject)
			return func() { r.app.denylist.allowUser(s.claims.Subject) }
		}, revokedIdentityMsg},
		{"neither", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := r.session(t, "hol")
			ch := asyncGrant(t, r, s, payAPI, "push", mainRef)
			id := r.pendingOf(t, s)
			if tc.block != nil {
				lift := tc.block(s)
				defer lift()
			}
			if blocked := r.app.denylist.blocked(s.claims); blocked != (tc.want != "") {
				t.Fatalf("control: the session is blocked = %v before the approval", blocked)
			}
			r.decide(t, id, "approved")
			ans := <-ch
			if tc.want == "" {
				if ans.status != 200 || ans.out["grant"] == nil {
					t.Fatalf("answer = %d %v, want the grant", ans.status, ans.out)
				}
			} else if ans.status != 403 || ans.out["error"] != tc.want || ans.out["grant"] != nil {
				t.Fatalf("answer = %d %v, want 403 %q and no grant", ans.status, ans.out, tc.want)
			}
			recs := r.recordsBehindFence(t, s)
			if len(recs) != 1 {
				t.Fatalf("%d records, want one: %v", len(recs), recs)
			}
			d := recs[0].data
			if d["event"] != "grant" || d["ruleId"] != "hold-git-push" || d["user"] != s.claims.Subject {
				t.Errorf("record = %v, want the grant's record under hold-git-push", d)
			}
			switch {
			case tc.want == "" && (d["effect"] != "allow" || d["grant"] == nil):
				t.Errorf("record = %v, want the allow of the issued grant", d)
			case tc.want != "" && (d["effect"] != "deny" || d["reason"] != tc.want || d["grant"] != nil):
				t.Errorf("record = %v, want the deny with %q and no grant", d, tc.want)
			}
		})
	}
}

// recordsBehindFence answers the straza.audit.mcp records of s's session
// behind the fence of another session of the rig, because a session the
// denylist refuses cannot send its own. The queue writes records in the
// order it takes them, so the fence follows every record s wrote first.
func (r *grantRig) recordsBehindFence(t *testing.T, s *grantSessionT) []mcpRecord {
	t.Helper()
	_ = r.records(t, r.session(t, "eve"))
	rows, err := r.app.store.Outbox().ListAfter(context.Background(), "", []string{"straza.audit.mcp"}, 100000)
	if err != nil {
		t.Fatal(err)
	}
	var out []mcpRecord
	for _, row := range rows {
		var ce struct {
			ID   string         `json:"id"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(row.CE), &ce); err != nil {
			t.Fatal(err)
		}
		if ce.Data["session"] == s.claims.Session {
			out = append(out, mcpRecord{id: ce.ID, data: ce.Data})
		}
	}
	return out
}
