package server

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// quiet reads a stream until it has said nothing for a while. A server that
// starts tells every stream once, which a test of one session's notice must
// not count.
func quiet(ch <-chan string, d time.Duration) {
	for {
		select {
		case <-ch:
		case <-time.After(d):
			return
		}
	}
}

// notices counts the list_changed lines a stream gets within d.
func notices(ch <-chan string, d time.Duration) (n int) {
	for end := time.After(d); ; {
		select {
		case line := <-ch:
			if strings.Contains(line, "notifications/tools/list_changed") {
				n++
			}
		case <-end:
			return n
		}
	}
}

// carryRelists carries the relist messages between two replicas of a test,
// as the shared NATS of a real deployment does.
func carryRelists(t *testing.T, a, b *App) {
	t.Helper()
	for _, way := range [][2]*App{{a, b}, {b, a}} {
		stop, err := way[0].bus.SubscribeCore(relistSubject, func(subject string, data []byte) {
			// Each message crosses once, or the two would send it round for ever.
			if strings.Contains(string(data), way[0].gateway.id) {
				_ = way[1].bus.PublishCore(subject, data)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
	}
}

// TestRoleChangeReachesTheStreamOnAnotherReplica pins that a session whose
// roles changed is told once to list its tools again, on whichever replica
// its notice stream is, and that no other user is. Each replica of the pair
// has an event bus of its own, so the test carries the one subject between
// them.
func TestRoleChangeReachesTheStreamOnAnotherReplica(t *testing.T) {
	t.Parallel()
	a, b, baseA, baseB := replicaPair(t)
	carryRelists(t, a, b)
	kim := seedGatewayUser(t, a, "kim", "dev")
	seedGatewayUser(t, a, "lee", "dev")
	kimTok, leeTok := sessionToken(t, baseA, "kim"), sessionToken(t, baseA, "lee")
	streams := map[string]<-chan string{}
	for name, at := range map[string][2]string{"kim on a": {baseA, kimTok}, "kim on b": {baseB, kimTok}, "lee on b": {baseB, leeTok}} {
		ch, resp := catOpenStream(t, at[0], at[1])
		defer func() { _ = resp.Body.Close() }()
		streams[name] = ch
	}
	var wg sync.WaitGroup
	for _, ch := range streams {
		wg.Go(func() { quiet(ch, 2*time.Second) })
	}
	wg.Wait()
	tok := kimTok
	for _, step := range []struct {
		name string
		role string // given to kim before the renewal, "" for no change
		on   string // the replica that serves the renewal
		told []string
	}{
		{"the first renewal changes nothing", "", baseA, nil},
		{"a role given, renewed on a", "extra", baseA, []string{"kim on a", "kim on b"}},
		{"the next renewal changes nothing", "", baseA, nil},
		{"a role given, renewed on b", "more", baseB, []string{"kim on a", "kim on b"}},
		// a last settled the session before that, so the roles after this
		// change are the ones a still knows, and only the token tells.
		{"that role taken, renewed on a", "-more", baseA, []string{"kim on a", "kim on b"}},
	} {
		if role, taken := strings.CutPrefix(step.role, "-"); taken {
			held, err := a.store.Roles().ListAssignments(t.Context(), store.SubjectUser, kim.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, as := range held {
				if r, err := a.store.Roles().GetByID(t.Context(), as.RoleID); err != nil || r.Name != role {
					continue
				}
				if err := a.store.Roles().Unassign(t.Context(), as.ID); err != nil {
					t.Fatal(err)
				}
			}
			a.resolver.Bump()
		} else if step.role != "" {
			catAssignRole(t, a, kim.ID, step.role)
			b.resolver.Bump()
		}
		code, body := catRefreshCheckin(t, step.on, tok)
		if code != http.StatusOK {
			t.Fatalf("%s: renewal = %d: %v", step.name, code, body)
		}
		if next, _ := body["session_token"].(string); next != "" {
			tok = next
		}
		for name, ch := range streams {
			want := 0
			if slices.Contains(step.told, name) {
				want = 1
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

// TestRelistIgnoresWhatItCannotRead pins that a message this server sent
// itself, one that names no session and one that is no JSON tell no stream.
func TestRelistIgnoresWhatItCannotRead(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	tok := sessionToken(t, base, "kim")
	ch, resp := catOpenStream(t, base, tok)
	defer func() { _ = resp.Body.Close() }()
	claims, err := app.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	quiet(ch, 2*time.Second)
	for _, row := range []struct {
		name, data string
		want       int
	}{
		{"its own message", `{"session":"` + claims.Session + `","from":"` + app.gateway.id + `"}`, 0},
		{"no session", `{"from":"other"}`, 0},
		{"another session", `{"session":"nobody","from":"other"}`, 0},
		{"no JSON", `relist`, 0},
		{"another server's message", `{"session":"` + claims.Session + `","from":"other"}`, 1},
		{"a later session of the user, without its view", `{"session":"later","from":"other","user":"` + claims.Subject + `"}`, 0},
		{"another user with another view", `{"session":"later","from":"other","user":"lee","view":"v2"}`, 0},
		{"a later session of the user with another view", `{"session":"later","from":"other","user":"` + claims.Subject + `","view":"v2"}`, 1},
		{"a second session of the user with that view", `{"session":"third","from":"other","user":"` + claims.Subject + `","view":"v2"}`, 0},
	} {
		app.gateway.hearRelist(relistSubject, []byte(row.data))
		if got := notices(ch, 300*time.Millisecond); got != row.want {
			t.Errorf("%s: %d notices, want %d", row.name, got, row.want)
		}
	}
}
