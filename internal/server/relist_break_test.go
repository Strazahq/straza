package server

import (
	"net/http"
	"sync"
	"testing"
	"time"
)

// TestRoleChangeReachesTheStreamOfAnEarlierSession pins that a client whose
// notice stream was opened by an earlier session of its user still hears of
// a role change. Straza closes a session after ten idle minutes and the next
// message starts a new one, while the client keeps the stream it has.
func TestRoleChangeReachesTheStreamOfAnEarlierSession(t *testing.T) {
	t.Parallel()
	a, b, baseA, baseB := replicaPair(t)
	carryRelists(t, a, b)
	kim := seedGatewayUser(t, a, "kim", "dev")
	seedGatewayUser(t, a, "lee", "dev")
	streams := map[string]<-chan string{}
	for name, at := range map[string][2]string{"kim on a": {baseA, "kim"}, "kim on b": {baseB, "kim"}, "lee on b": {baseB, "lee"}} {
		ch, resp := catOpenStream(t, at[0], sessionToken(t, baseA, at[1]))
		defer func() { _ = resp.Body.Close() }()
		streams[name] = ch
	}
	var wg sync.WaitGroup
	for _, ch := range streams {
		wg.Go(func() { quiet(ch, 2*time.Second) })
	}
	wg.Wait()

	tok := ""
	renew := func(on string) {
		code, body := catRefreshCheckin(t, on, tok)
		if code != http.StatusOK {
			t.Fatalf("renewal = %d: %v", code, body)
		}
		if next, _ := body["session_token"].(string); next != "" {
			tok = next
		}
	}
	give := func(role string) {
		catAssignRole(t, a, kim.ID, role)
		b.resolver.Bump()
	}
	for _, step := range []struct {
		name string
		do   func()
		kim  int
	}{
		{"a new session with the same roles", func() { tok = sessionToken(t, baseA, "kim") }, 0},
		{"a role given in the break, then a new session on a", func() { give("one"); tok = sessionToken(t, baseA, "kim") }, 1},
		{"another new session with those roles, on b", func() { tok = sessionToken(t, baseB, "kim") }, 0},
		{"a role given while that session runs, renewed on b", func() { give("two"); renew(baseB) }, 1},
		{"the next renewal", func() { renew(baseB) }, 0},
		{"a role given in the break, then a new session on b", func() { give("three"); tok = sessionToken(t, baseB, "kim") }, 1},
	} {
		step.do()
		for name, ch := range streams {
			want := step.kim
			if name == "lee on b" {
				want = 0
			}
			wg.Go(func() {
				if got := notices(ch, 1500*time.Millisecond); got != want {
					t.Errorf("%s: the stream of %s got %d notices, want %d", step.name, name, got, want)
				}
			})
		}
		wg.Wait()
	}
}

// TestOtherWindowsReportFirst pins that a window which works on a later
// session than the one of its stream hears of a role change after its own
// renewal, also when another window of the user reported the change first and
// the first notice was therefore too early. The live window's own stream and
// a session that only starts bring no repeat.
func TestOtherWindowsReportFirst(t *testing.T) {
	t.Parallel()
	a, b, baseA, baseB := replicaPair(t)
	carryRelists(t, a, b)
	const fold = 3 * time.Second
	a.gateway.streams.tellAgain, b.gateway.streams.tellAgain = fold, fold
	kim := seedGatewayUser(t, a, "kim", "dev")
	streams := map[string]<-chan string{}
	live := sessionToken(t, baseA, "kim")
	for name, at := range map[string][2]string{
		"after a break, on a": {baseA, sessionToken(t, baseA, "kim")}, "after a break, on b": {baseB, sessionToken(t, baseA, "kim")}, "live": {baseB, live},
	} {
		ch, resp := catOpenStream(t, at[0], at[1])
		defer func() { _ = resp.Body.Close() }()
		streams[name] = ch
	}
	later := sessionToken(t, baseA, "kim")
	var wg sync.WaitGroup
	for _, ch := range streams {
		wg.Go(func() { quiet(ch, 2*time.Second) })
	}
	wg.Wait()
	catAssignRole(t, a, kim.ID, "one")
	b.resolver.Bump()
	for _, step := range []struct {
		name       string
		do         func() int
		gone, live int
	}{
		{"the live window renews first", func() int { code, _ := catRefreshCheckin(t, baseA, live); return code }, 1, 1},
		{"a new window starts", func() int { sessionToken(t, baseB, "kim"); return http.StatusOK }, 0, 0},
		{"the later session of a window after its break renews", func() int { code, _ := catRefreshCheckin(t, baseB, later); return code }, 1, 0},
	} {
		if code := step.do(); code != http.StatusOK {
			t.Fatalf("%s: HTTP %d", step.name, code)
		}
		for name, ch := range streams {
			want := step.gone
			if name == "live" {
				want = step.live
			}
			wg.Go(func() {
				if got := notices(ch, fold+time.Second); got != want {
					t.Errorf("%s: the stream %s got %d notices, want %d", step.name, name, got, want)
				}
			})
		}
		wg.Wait()
	}
}
