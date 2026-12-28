package manager

import "context"

// tokenFetch is a token a call runs on that is still to be got. get gets it
// from the cache of this server or from a token address, within the limit of
// its lane under ctx. ready answers the refusal of get that this server
// knows without asking anybody, and is nil for a lane that tells none.
type tokenFetch struct {
	get   func(ctx context.Context) (Resolved, error)
	ready func() error
}

// Credential resolves the credential a call to appName runs on, as
// planCredential finds it, and gets the token under ctx when the credential
// is one. Every deny names the fix.
func (m *Manager) Credential(ctx context.Context, appName string, c Caller) (Resolved, error) {
	res, fetch, err := m.planCredential(appName, c)
	if err != nil || fetch == nil {
		return res, err
	}
	return fetch.get(ctx)
}

// CredentialReady answers the error Credential would give for the same call
// when this server's memory tells it: the server does not run, the row is
// missing or was stored for another kind, the caller has no connection the
// call could use, or no token of the agent's own can be asked for. It asks no
// token address and hands out no secret, so
// it can be asked before a person is. With no error it names where the
// credential comes from and whose it is, and nothing for a token that is
// still to be got. Credential can still refuse that one, when the token
// address does or when the stored private key cannot be read.
func (m *Manager) CredentialReady(appName string, c Caller) (Resolved, error) {
	res, fetch, err := m.planCredential(appName, c)
	if err == nil && fetch != nil && fetch.ready != nil {
		err = fetch.ready()
	}
	res.Secret = nil
	return res, err
}
