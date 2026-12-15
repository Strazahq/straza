package manager

import "fmt"

// The degraded details of a rest server whose own stored secret was saved
// for the other credential kind than the server reads, each for the
// server's name: the server's row on a server that sends it or trades it
// for its own token, and the shared secret on a caller kind whose agents
// fall back to it. The first two sentences of each are the draft check's
// warning, word for word.
const (
	restOtherKind   = "%[1]s's stored secret was saved for the other credential type. Every call fails until it is stored again. Store it on the server's page or with strazactl apps secret set %[1]s."
	restSharedOther = "%[1]s's shared secret was saved for the other credential type. An agent that falls back to it is refused until it is stored again. Store it on the server's page or with strazactl apps secret set %[1]s."
)

// restSecretFault answers the degraded detail of inst when it is a rest
// server whose own stored row was saved for the other kind than it reads,
// and "" otherwise. A rest runtime sends nothing at a probe, so its status
// reads the server's row the way a call does. A server with no row of its
// own runs, and with no broker there is no row to read.
func (m *Manager) restSecretFault(inst *instance) string {
	if _, rest := inst.runtime.(*RestRuntime); !rest || m.opts.Secrets == nil {
		return ""
	}
	mf := inst.manifest
	switch kind := mf.CredentialKind(); {
	case kind == CredentialStatic || kind == CredentialServiceToken:
		if _, other := m.opts.Secrets.ForRole(inst.app.ID, "", kind); other != "" {
			return fmt.Sprintf(restOtherKind, inst.app.Name)
		}
	case mf.AgentsSource() == AgentsShared:
		if _, other := m.opts.Secrets.ForRole(inst.app.ID, "", CredentialStatic); other != "" {
			return fmt.Sprintf(restSharedOther, inst.app.Name)
		}
	}
	return ""
}
