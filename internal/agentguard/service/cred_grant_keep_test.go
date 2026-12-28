package service

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// pushMain is a push that updates one ref, the request an approver decides.
var pushMain = localapi.GitGrantRequest{Op: "push", Refs: []localapi.GitRef{
	{Ref: "refs/heads/main", Old: strings.Repeat("1", 40), New: strings.Repeat("2", 40)}}}

// TestGitGrantKeepsItsSession pins which session a git command waits on while
// an approval is open for nine requests and nine minutes, longer than a session
// token lives. strazad keys the approval by session, so the command stays on
// the session it asked on. For a command that names no window the window it
// went by is left as it is, so it lapses for everyone else. A revoke ends the
// wait, and a session strazad does not know any more gives way to another.
func TestGitGrantKeepsItsSession(t *testing.T) {
	ctx := context.Background()
	use := func(t *testing.T, g *gitRig, window, want string) {
		t.Helper()
		ses, err := g.s.Session(ctx, alice, localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: window}, false)
		if errors.As(err, new(*Refused)) {
			_, err = g.s.Session(ctx, alice, localapi.Harness{Name: "claude-code", Version: "2.1.0"}, true)
		}
		if err != nil || ses.Harness.Session != want {
			t.Errorf("a call that names window %q got window %q and %v, want %q", window, ses.Harness.Session, err, want)
		}
	}
	idOf := func(g *gitRig, window string) string {
		id, _, _ := strings.Cut(g.windows(alice)[window], " ")
		return id
	}
	type steps map[int]func(*testing.T, *gitRig)
	rows := []struct {
		name    string
		windows []string // the windows started before the command, one a second
		window  string   // the window the command names
		// at runs steps while strazad answers the request of that number. Each
		// request takes a minute, so request 5 ends as the window lapses.
		at       steps
		refused  string // the command ends with this sentence
		sessions int    // sessions that asked strazad for the grant
		checkins int
		moved    []string // windows whose session or expiry changed
		next     string   // the window the next nameless call gets
		again    string   // the next nameless call and the push are refused with this
	}{
		{name: "the approval comes after the window lapsed", windows: []string{"w1"}, sessions: 1},
		{name: "calls beside the wait", windows: []string{"w1"}, at: steps{
			4: func(t *testing.T, g *gitRig) { use(t, g, "", "w1") },
			6: func(t *testing.T, g *gitRig) { use(t, g, "", "") },
			8: func(t *testing.T, g *gitRig) { use(t, g, "", "") },
		}, sessions: 1, checkins: 1},
		{name: "the window is revoked", windows: []string{"w1"}, at: steps{
			3: func(t *testing.T, g *gitRig) { g.revokeWindow(t, alice, "w1") },
		}, refused: namelessRefusal, sessions: 1, again: namelessRefusal},
		{name: "the window is revoked after it lapsed", windows: []string{"w1"}, at: steps{
			7: func(_ *testing.T, g *gitRig) {
				id := idOf(g, "w1")
				g.srv.with(func() { g.srv.git.revoked = map[string]bool{id: true} })
			},
		}, refused: fakeRevoked, sessions: 1},
		{name: "the window is revoked as a refresh falls due", windows: []string{"w1"}, at: steps{
			6: func(_ *testing.T, g *gitRig) {
				id := idOf(g, "w1")
				g.srv.with(func() { g.srv.git.revoked = map[string]bool{id: true} })
			},
		}, refused: fakeRevoked, sessions: 1},
		{name: "the window is revoked and started again between two requests", windows: []string{"w1"}, at: steps{
			3: func(t *testing.T, g *gitRig) {
				g.revokeWindow(t, alice, "w1")
				if _, err := g.start(alice, "w1"); err != nil {
					t.Error(err)
				}
			},
		}, sessions: 2, checkins: 1, moved: []string{"w1"}},
		{name: "another window is revoked while the window is live", windows: []string{"w0", "w1"}, at: steps{
			2: func(t *testing.T, g *gitRig) { g.revokeWindow(t, alice, "w0") },
		}, sessions: 1, again: namelessRefusal},
		{name: "another window is revoked after the window lapsed", windows: []string{"w0", "w1"}, at: steps{
			7: func(t *testing.T, g *gitRig) { g.revokeWindow(t, alice, "w0") },
		}, sessions: 1, again: namelessRefusal},
		{name: "another window works on", windows: []string{"w0", "w1"}, at: steps{
			4: func(t *testing.T, g *gitRig) { use(t, g, "w0", "w0") },
			7: func(t *testing.T, g *gitRig) { use(t, g, "w0", "w0"); use(t, g, "", "w0") },
			9: func(t *testing.T, g *gitRig) { use(t, g, "w0", "w0") },
		}, sessions: 1, moved: []string{"w0"}, next: "w0"},
		{name: "the window works on", windows: []string{"w1"}, at: steps{
			4: func(t *testing.T, g *gitRig) { use(t, g, "w1", "w1") },
			7: func(t *testing.T, g *gitRig) { use(t, g, "w1", "w1") },
			9: func(t *testing.T, g *gitRig) { use(t, g, "w1", "w1") },
		}, sessions: 1, moved: []string{"w1"}, next: "w1"},
		{name: "the window works again after it lapsed", windows: []string{"w1"}, at: steps{
			8: func(t *testing.T, g *gitRig) { use(t, g, "w1", "w1") },
		}, sessions: 1, checkins: 1, moved: []string{"w1"}, next: "w1"},
		{name: "the user's roles change", windows: []string{"w1"}, at: steps{
			2: func(_ *testing.T, g *gitRig) { g.srv.changeRoles() },
			7: func(_ *testing.T, g *gitRig) { g.srv.changeRoles() },
		}, sessions: 1},
		{name: "strazad refreshes nothing for a minute", windows: []string{"w1"}, at: steps{
			3: func(_ *testing.T, g *gitRig) { g.srv.with(func() { g.srv.refreshRefuse = "refused by the test" }) },
			4: func(_ *testing.T, g *gitRig) { g.srv.with(func() { g.srv.refreshRefuse = "" }) },
		}, sessions: 1},
		{name: "strazad forgets the live window", windows: []string{"w1"}, at: steps{
			2: func(_ *testing.T, g *gitRig) { g.srv.expireSessions() },
		}, sessions: 2, checkins: 1},
		{name: "strazad forgets the lapsed window", windows: []string{"w1"}, at: steps{
			7: func(_ *testing.T, g *gitRig) { g.srv.expireSessions() },
		}, sessions: 2, checkins: 1},
		{name: "strazad forgets the window while another is live", windows: []string{"w0", "w1"}, at: steps{
			2: func(t *testing.T, g *gitRig) {
				g.srv.expireSessions()
				ses, err := g.s.Session(ctx, alice, localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w0"}, false)
				if err != nil {
					t.Error(err)
					return
				}
				g.renewNow(t, ses)
			},
		}, sessions: 2, checkins: 1, moved: []string{"w0"}},
		{name: "strazad forgets the window after another was revoked", windows: []string{"w0", "w1"}, at: steps{
			7: func(t *testing.T, g *gitRig) {
				g.revokeWindow(t, alice, "w0")
				g.srv.expireSessions()
			},
		}, refused: namelessRefusal, sessions: 1, again: namelessRefusal},
		{name: "the machine sleeps past the token's life", windows: []string{"w1"}, at: steps{
			4: func(_ *testing.T, g *gitRig) { g.clock.Advance(10 * time.Minute) },
		}, sessions: 2, checkins: 1},
		{name: "a command on a session of its own", sessions: 1},
		{name: "a command that names its window", windows: []string{"w1"}, window: "w1", sessions: 1, moved: []string{"w1"}, next: "w1"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			g := newGitRig(t)
			for _, id := range row.windows {
				if _, err := g.start(alice, id); err != nil {
					t.Fatal(err)
				}
				g.waitStream(t, alice, id)
				g.clock.Advance(time.Second)
			}
			if len(row.windows) == 0 {
				if _, err := g.s.Session(ctx, alice, bridgeLane, true); err != nil {
					t.Fatal(err)
				}
			}
			g.s.gitState().waitEvery = time.Millisecond
			g.srv.with(func() {
				g.srv.git.pending, g.srv.git.expires = 9, g.clock.Now().Add(time.Hour)
				g.srv.git.onAsk = func(n int) {
					if step := row.at[n]; step != nil {
						step(t, g)
					}
					g.clock.Advance(time.Minute)
				}
			})
			windows := g.windows(alice)
			before, _ := g.checkins()
			op := newOpID()
			lines := g.grant(t, alice, row.window, op, pushMain)
			if last := lines[len(lines)-1]; last.Error != row.refused || last.OK != (row.refused == "") {
				t.Errorf("the command ended with %+v, want the refusal %q", last, row.refused)
			}
			after, _ := g.checkins()
			if after-before != row.checkins {
				t.Errorf("the wait sent %d check-ins, want %d", after-before, row.checkins)
			}
			var asked []string
			g.srv.with(func() {
				g.srv.git.onAsk, asked = nil, slices.Clone(g.srv.git.askedBy)
				if g.srv.git.late != 0 {
					t.Errorf("the wait sent %d refreshes that strazad records as failed sign-ins", g.srv.git.late)
				}
			})
			if got := slices.Compact(asked); len(got) != row.sessions {
				t.Errorf("the sessions %v asked for the grant, want %d of them", got, row.sessions)
			}
			now := g.windows(alice)
			for id := range windows {
				if (now[id] != windows[id]) != slices.Contains(row.moved, id) {
					t.Errorf("window %s went from %q to %q, want it changed %v", id, windows[id], now[id], slices.Contains(row.moved, id))
				}
			}
			next, err := g.s.Session(ctx, alice, bridgeLane, false)
			var refused *Refused
			switch {
			case row.again != "" && (!errors.As(err, &refused) || refused.Sentence != row.again):
				t.Errorf("the next call got window %q and %v, want the refusal %q", next.Harness.Session, err, row.again)
			case row.again == "" && (err != nil || next.Harness.Session != row.next || !next.ExpiresAt.After(g.clock.Now())):
				t.Errorf("the next call got window %q until %v and %v, want a live session of window %q", next.Harness.Session, next.ExpiresAt, err, row.next)
			}
			w := g.relay(alice, row.window, op, http.MethodPost, localapi.RouteGit+"git-receive-pack", "0000PACK")
			switch {
			case row.again != "" && (w.Code != http.StatusForbidden || refusalOf(t, w) != row.again):
				t.Errorf("the push answered %d %q, want the refusal %q", w.Code, w.Body.String(), row.again)
			case row.again == "" && row.refused == "" && w.Code != http.StatusOK:
				t.Errorf("the approved push answered %d %q (ghapp refused %v)", w.Code, w.Body.String(), g.ghapp.refusals())
			}
			if !maps.Equal(g.windows(alice), now) {
				t.Errorf("the calls after the wait left the windows as %v, want %v", g.windows(alice), now)
			}
			g.srv.assertCounters(t)
		})
	}
}
