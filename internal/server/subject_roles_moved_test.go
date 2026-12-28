package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// whoamiRoles answers the status of the whoami tool called on the gateway
// at base with tok, and the roles it names or the error of a refusal.
func whoamiRoles(t *testing.T, base, tok string) string {
	t.Helper()
	code, body, _ := mcpCall(t, base, tok, "tools/call", map[string]any{"name": "straza__whoami", "arguments": map[string]any{}})
	if e, ok := body["error"]; ok {
		return fmt.Sprint(code, " ", e)
	}
	res, _ := body["result"].(map[string]any)
	sc, _ := res["structuredContent"].(map[string]any)
	return fmt.Sprint(code, " ", sc["roles"])
}

// refreshRoles refreshes the session of tok on base and answers the token
// it minted and the roles its answer names.
func refreshRoles(t *testing.T, base, tok string) (string, []string) {
	t.Helper()
	code, body := postJSON(t, base+"/v1/checkin", refreshBody(tok))
	if code != http.StatusOK {
		t.Fatalf("refresh on %s = %d %v", base, code, body)
	}
	var roles []string
	list, _ := body["roles"].([]any)
	for _, r := range list {
		roles = append(roles, fmt.Sprint(r))
	}
	next, _ := body["session_token"].(string)
	return next, roles
}

// roleMoveRow is one way a role change on replica a meets a running session
// while replica b has not heard the change: the change, whether b served
// the session before it, where the session refreshes, and where its next
// call lands with which token.
type roleMoveRow struct {
	name string
	// change is "grant" or "remove" of the role night on a, "" for none. A
	// grant starts the user with dev, a removal with dev and night.
	change string
	// bHolds makes b serve the session once before the change, so b holds
	// its entry and b's role resolution holds the user's roles.
	bHolds bool
	// refreshOn is the replica the session refreshes on after the change,
	// and roles are the roles its answer and minted token must carry.
	refreshOn string
	roles     []string
	// undo removes night again on a after the refresh.
	undo bool
	// missFirst grants day on a after the refresh, sends the refresh's token
	// to callOn, whose rebuild of it misses, then removes day and refreshes
	// on a again, so the call carries a token minted after that miss for the
	// roles the store holds.
	missFirst bool
	// alternate grants day on a after the refresh and refreshes on callOn,
	// so the token from before the change and the refresh's token are both
	// stale there, and the call alternates the two four times.
	alternate bool
	// many sends that many tokens of the roles from before the change to
	// callOn, after a refresh there, in one window and again in the next.
	many int
	// callOn is the replica of the call after the refresh, lane is "hook"
	// or "gateway", old sends the token from before the change, and want is
	// the call's answer.
	callOn, lane string
	old          bool
	want         string
}

// TestRoleChangeMeetsASessionOnTwoReplicas pins what a running session gets
// when a role change on one replica meets it on a replica that has not
// heard the change, whose converge path the test holds back by writing the
// change to the store with no event. A refresh mints the roles the store
// holds, whatever the replica's role resolution remembers, and a call with
// the token of that refresh is served with those roles on a replica that
// holds the session's entry from before the change. A token from before the
// change stays refused there, and a second call of it inside rebuildMemory
// reads no store, while a token minted after that miss for the roles the
// store holds is served. Two stale tokens that alternate there cost one
// rebuild each, and 40 stale tokens of one session cost
// rebuildMissesPerSession rebuilds in each window. On one replica a refresh
// with no change answers the same roles.
func TestRoleChangeMeetsASessionOnTwoReplicas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t)
	night, err := w.a.store.Roles().Create(ctx, store.Role{Name: "night"})
	if err != nil {
		t.Fatal(err)
	}
	day, err := w.a.store.Roles().Create(ctx, store.Role{Name: "day"})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{"dev": w.dev.ID, "night": night.ID}
	hashOf := func(names []string) string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = ids[n]
		}
		return authn.RolesHash(out)
	}
	clk := &edgeClock{t: time.Now()}
	b, baseB, cs, logs := coldReplica(t, w.a, w.baseA, func(b *App) { b.subjects.now = clk.now })
	type pod struct {
		app  *App
		base string
	}
	pods := map[string]pod{"a": {w.a, w.baseA}, "b": {b, baseB}}
	served := "200 deny no-rm-rf"
	expired := fmt.Sprint(http.StatusUnauthorized, " ", sessionStateExpiredMsg)
	call := func(t *testing.T, p pod, lane, tok string) string {
		t.Helper()
		if lane == "gateway" {
			return whoamiRoles(t, p.base, tok)
		}
		code, body := decide(t, p.base, tok, rebuildRm)
		return fmt.Sprint(code, " ", decideText(body))
	}
	// setRole writes the grant or the removal of role to the store and runs
	// on a what the assignment routes run there, short of the event and the
	// push: a grant bumps role resolution, and a removal also drops the
	// user's sessions.
	setRole := func(t *testing.T, u store.User, role store.Role, held bool) {
		t.Helper()
		if held {
			if _, err := w.a.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: u.ID, RoleID: role.ID}); err != nil {
				t.Fatal(err)
			}
			w.a.resolver.Bump()
			return
		}
		asg, err := w.a.store.Roles().ListAssignments(ctx, store.SubjectUser, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range asg {
			if x.RoleID == role.ID {
				if err := w.a.store.Roles().Unassign(ctx, x.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		w.a.resolver.Bump()
		w.a.holdingChanged(ctx, u.ID)
	}
	verify := func(t *testing.T, tok string) authn.Claims {
		t.Helper()
		c, err := w.a.tokens.Verify(tok)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	both, dev := []string{"dev", "night"}, []string{"dev"}
	for i, tc := range []roleMoveRow{
		{name: "a role removed on a, the refresh on b whose role resolution holds the user", change: "remove", bHolds: true,
			refreshOn: "b", roles: dev, callOn: "b", lane: "hook", want: served},
		{name: "a role granted on a, the refresh on a, a decision on b that holds the old entry", change: "grant", bHolds: true,
			refreshOn: "a", roles: both, callOn: "b", lane: "hook", want: served},
		{name: "a role granted on a, the refresh on a, a gateway call on b that holds the old entry", change: "grant", bHolds: true,
			refreshOn: "a", roles: both, callOn: "b", lane: "gateway", want: "200 [dev night]"},
		{name: "a role granted on a, the refresh on b, a decision on a that holds the old entry", change: "grant",
			refreshOn: "b", roles: both, callOn: "a", lane: "hook", want: served},
		{name: "a role granted on a, the refresh on b, a gateway call on a that holds the old entry", change: "grant",
			refreshOn: "b", roles: both, callOn: "a", lane: "gateway", want: "200 [dev night]"},
		{name: "a role removed on a, the refresh on a, a decision on b that holds the old entry", change: "remove", bHolds: true,
			refreshOn: "a", roles: dev, callOn: "b", lane: "hook", want: served},
		{name: "a token from before the grant on b whose entry is newer", change: "grant",
			refreshOn: "b", roles: both, callOn: "b", lane: "hook", old: true, want: expired},
		{name: "a grant undone before the decision on b that holds the old entry", change: "grant", bHolds: true,
			refreshOn: "a", roles: both, undo: true, callOn: "b", lane: "hook", want: expired},
		{name: "a token of the store's roles on b that remembers the miss of an older token", change: "grant", bHolds: true,
			refreshOn: "a", roles: both, missFirst: true, callOn: "b", lane: "hook", want: served},
		{name: "two stale tokens that alternate on b, each rebuilt once", change: "grant",
			refreshOn: "a", roles: both, alternate: true, callOn: "b", lane: "hook", want: expired},
		{name: "40 stale tokens of one session on b, a bounded number rebuilt in each window", change: "grant",
			refreshOn: "a", roles: both, many: 40, callOn: "b", lane: "hook", want: expired},
		{name: "one replica, a refresh with no change", refreshOn: "a", roles: dev, callOn: "a", lane: "hook", want: served},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := rebuildUser(t, w.a, fmt.Sprintf("move-%d", i), "", w.dev)
			if tc.change == "remove" {
				setRole(t, u, night, true)
			}
			tok0, _ := mintSession(t, w.a, store.Session{UserID: u.ID, HarnessName: "claude-code", HarnessVersion: "2.1.0"}, nil)
			tok1 := checkInAgain(t, w.baseA, tok0)
			claims1 := verify(t, tok1)
			if tc.bHolds {
				if got := call(t, pods["b"], "hook", tok1); got != served {
					t.Fatalf("the decision on b before the change = %s, want %s", got, served)
				}
			}
			quietReads(t, cs)
			epochB := b.resolver.Epoch()
			defer func() {
				if got := b.resolver.Epoch(); got != epochB {
					t.Errorf("b's role resolution moved from epoch %d to %d during the row, so b heard a change the row holds back", epochB, got)
				}
			}()
			switch tc.change {
			case "grant":
				setRole(t, u, night, true)
			case "remove":
				setRole(t, u, night, false)
			}

			tok2, roles := refreshRoles(t, pods[tc.refreshOn].base, tok1)
			claims2 := verify(t, tok2)
			if !slices.Equal(roles, tc.roles) || claims2.RolesHash != hashOf(tc.roles) {
				t.Errorf("the refresh on %s answered the roles %v, with a minted roles hash of them %v, want %v",
					tc.refreshOn, roles, claims2.RolesHash == hashOf(roles), tc.roles)
			}
			if tc.change == "" && claims2.RolesHash != claims1.RolesHash {
				t.Errorf("a refresh with no change minted another roles hash")
			}
			if tc.undo {
				setRole(t, u, night, false)
			}
			p := pods[tc.callOn]
			if tc.alternate {
				setRole(t, u, day, true)
				newest, _ := refreshRoles(t, p.base, tok2)
				reads := quietReads(t, cs)
				for n, stale := range []string{tok1, tok2, tok1, tok2} {
					if got := call(t, p, tc.lane, stale); got != tc.want {
						t.Errorf("call %d with a stale token on %s = %s, want %s", n+1, tc.callOn, got, tc.want)
					}
				}
				if n := readsOf(cs)["sessions"] - reads["sessions"]; n != 2 {
					t.Errorf("four calls that alternate two stale tokens read the sessions %d times, want one rebuild for each token", n)
				}
				if got := call(t, p, tc.lane, newest); got != served {
					t.Errorf("the token of the refresh on %s after the stale ones = %s, want %s", tc.callOn, got, served)
				}
				return
			}
			if tc.many > 0 {
				// Tokens of the session's roles from before the change, as as
				// many check-ins before it would have minted them.
				stale := make([]string, tc.many)
				for n := range stale {
					s, _, err := w.a.tokens.Mint(claims1)
					if err != nil {
						t.Fatal(err)
					}
					stale[n] = s
				}
				newest, _ := refreshRoles(t, p.base, tok2)
				for window := 1; window <= 2; window++ {
					reads := quietReads(t, cs)
					for n, s := range stale {
						if got := call(t, p, tc.lane, s); got != tc.want {
							t.Errorf("window %d: stale token %d on %s = %s, want %s", window, n+1, tc.callOn, got, tc.want)
						}
					}
					if n := readsOf(cs)["sessions"] - reads["sessions"]; n != rebuildMissesPerSession {
						t.Errorf("window %d: %d stale tokens of one session read the sessions %d times, want %d rebuilds",
							window, tc.many, n, rebuildMissesPerSession)
					}
					clk.set(clk.now().Add(rebuildMemory))
				}
				if got := call(t, p, tc.lane, newest); got != served {
					t.Errorf("the token of the refresh on %s after the stale ones = %s, want %s", tc.callOn, got, served)
				}
				return
			}
			tok := tok2
			if tc.old {
				tok = tok1
			} else if tc.callOn != tc.refreshOn {
				if e, ok := p.app.subjects.lookup(claims1.Session); !ok || e.rolesHash != claims1.RolesHash {
					t.Fatalf("premise: %s holds %v (cached %v), want the entry from before the change", tc.callOn, e.sub.Roles, ok)
				}
			}
			if tc.missFirst {
				setRole(t, u, day, true)
				if got := call(t, p, tc.lane, tok2); got != expired {
					t.Fatalf("premise: the token of the refresh after day was granted = %s on %s, want %s", got, tc.callOn, expired)
				}
				setRole(t, u, day, false)
				tok, roles = refreshRoles(t, w.baseA, tok2)
				if claims2 = verify(t, tok); !slices.Equal(roles, tc.roles) || claims2.RolesHash != hashOf(tc.roles) {
					t.Fatalf("premise: the refresh after day was removed answered %v, want %v", roles, tc.roles)
				}
			}
			reads := quietReads(t, cs)
			if got := call(t, p, tc.lane, tok); got != tc.want {
				t.Errorf("the call on %s = %s, want %s", tc.callOn, got, tc.want)
			}
			if tc.want != expired {
				if e, ok := p.app.subjects.lookup(claims1.Session); !ok || e.rolesHash != claims2.RolesHash || !slices.Equal(e.sub.Roles, tc.roles) {
					t.Errorf("after the call %s holds %v (cached %v), want %v", tc.callOn, e.sub.Roles, ok, tc.roles)
				}
			}
			if tc.old {
				if n := readsOf(cs)["sessions"] - reads["sessions"]; n > 1 {
					t.Errorf("the call with the old token read the sessions %d times, want at most one rebuild", n)
				}
				reads = quietReads(t, cs)
				if got := call(t, p, tc.lane, tok); got != expired {
					t.Errorf("the second call with the old token = %s, want %s", got, expired)
				}
				if after := readsOf(cs); fmt.Sprint(after) != fmt.Sprint(reads) {
					t.Errorf("the second call with the old token read the store: %v, was %v", after, reads)
				}
				if n := len(noSubjectLines(logs, claims1.Session)); n > 1 {
					t.Errorf("lines of the old token's refusals = %d, want at most one", n)
				}
				if got := call(t, p, tc.lane, tok2); got != served {
					t.Errorf("the token of the refresh on %s after the old one = %s, want %s", tc.callOn, got, served)
				}
			}
		})
	}
}
