package server

import (
	"context"

	"github.com/strazahq/straza/internal/store"
)

// canStartSession answers can_start_session of the agents and service
// accounts among users, by user id, and no entry for a person. It reads the
// store once for all of them, and not at all when users holds none. A
// check-in opens a new session for such a user in three ways: with the key
// registered for it, from a machine that was enrolled while the user was a
// person, and with an ID token of the external identity provider, where the
// agent signs in with a client of its own. Straza holds nothing of that
// client, so on a server with a provider a user linked to an account there
// reads true. One that is not linked reads false until its first sign-in
// there, which finds it by its user name and links it.
func (a *App) canStartSession(ctx context.Context, users []store.User) (map[string]*bool, error) {
	out := map[string]*bool{}
	var ids []string
	for _, u := range users {
		if personUser(u) {
			continue
		}
		linked := a.external != nil && u.ExternalID != ""
		out[u.ID] = &linked
		ids = append(ids, u.ID)
	}
	holders, err := a.store.Users().SessionStarters(ctx, ids, nhiKeyPrefix)
	if err != nil {
		return nil, err
	}
	for id := range holders {
		*out[id] = true
	}
	return out, nil
}

// canStart is canStartSession for the one user of a detail read, which
// leaves the field out for a person and after a failed read.
func (a *App) canStart(ctx context.Context, u store.User) *bool {
	can, err := a.canStartSession(ctx, []store.User{u})
	if err != nil {
		return nil
	}
	return can[u.ID]
}
