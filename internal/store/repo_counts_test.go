package store

import (
	"context"
	"testing"
)

// TestUserAndSessionCounts pins on both stores that Counts answers what a
// count over List answers: every session and those of them that are active,
// in each of the three statuses, and every live user and those of them that
// are active, without the deleted ones.
func TestUserAndSessionCounts(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		check := func(when string, users, activeUsers, sessions, activeSessions int) {
			t.Helper()
			total, active, err := s.Users().Counts(ctx)
			if err != nil || total != users || active != activeUsers {
				t.Errorf("%s: %d users, %d active, %v, want %d and %d", when, total, active, err, users, activeUsers)
			}
			if total, active, err = s.Sessions().Counts(ctx); err != nil || total != sessions || active != activeSessions {
				t.Errorf("%s: %d sessions, %d active, %v, want %d and %d", when, total, active, err, sessions, activeSessions)
			}
			us, err := s.Users().List(ctx)
			if err != nil || len(us) != users {
				t.Errorf("%s: List answers %d users, %v, want %d", when, len(us), err, users)
			}
			ses, err := s.Sessions().List(ctx, "")
			if err != nil || len(ses) != sessions {
				t.Errorf("%s: List answers %d sessions, %v, want %d", when, len(ses), err, sessions)
			}
		}
		check("empty", 0, 0, 0, 0)

		ids := map[string]string{}
		for name, status := range map[string]string{"amy": UserActive, "bob": UserActive, "kim": UserDisabled, "gone": UserActive, "gone-off": UserDisabled} {
			u, err := s.Users().Create(ctx, User{Username: name, Status: status})
			if err != nil {
				t.Fatal(err)
			}
			ids[name] = u.ID
		}
		for i, status := range []string{SessionActive, SessionActive, SessionActive, SessionRevoked, SessionClosed, SessionClosed} {
			// The sessions of a deleted user stay and stay counted.
			row, err := s.Sessions().Create(ctx, Session{UserID: ids[[]string{"amy", "gone"}[i%2]], HarnessName: "h", HarnessVersion: "1"})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Sessions().SetStatus(ctx, row.ID, status); err != nil {
				t.Fatal(err)
			}
		}
		check("before the deletes", 5, 3, 6, 3)
		for _, name := range []string{"gone", "gone-off"} {
			if _, err := s.Users().SoftDelete(ctx, ids[name], nil); err != nil {
				t.Fatal(err)
			}
		}
		check("after the deletes", 3, 2, 6, 3)
	})
}
