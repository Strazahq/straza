package manager

// Unserved is why an MCP server serves no tools, for the answer to a caller
// who has access to it. The empty value is a server that does.
type Unserved string

const (
	// UnservedPaused is a server that an administrator paused.
	UnservedPaused Unserved = "paused"
	// UnservedNoSecret is a server whose own secret is not stored, so
	// strazad neither starts it nor connects to it.
	UnservedNoSecret Unserved = "no secret"
	// UnservedUnread is a server at an address that has never given strazad
	// its tools, because it does not answer or refuses strazad.
	UnservedUnread Unserved = "tools not read"
	// UnservedNotRunning is every other server without tools: one that
	// strazad starts itself, one that is stopped, and one Straza does not
	// know.
	UnservedNotRunning Unserved = "not running"
)

// Unserved answers why the MCP server name serves no tools now. A server
// whose tools strazad never read serves none whatever its status says,
// because a degraded server is served with the tools of its last good
// answer. In memory only.
func (m *Manager) Unserved(name string) Unserved {
	m.mu.RLock()
	inst, live := m.byName[name]
	paused := m.paused[name]
	m.mu.RUnlock()
	var status string
	var listed bool
	if live {
		inst.mu.Lock()
		status, listed = inst.status, inst.invFilled
		inst.mu.Unlock()
	}
	switch {
	case Served(status) && listed:
		return ""
	case paused:
		return UnservedPaused
	case status == StatusPending:
		return UnservedNoSecret
	case !Served(status) || inst.runtime == nil:
		return UnservedNotRunning
	case inst.manifest.CredentialKind() != CredentialNone && !inst.manifest.CallerKind() && m.appSecret(inst) == nil:
		return UnservedNoSecret
	case inst.manifest.Straza.Runtime.Kind == RuntimeRemote || inst.manifest.Straza.Runtime.Kind == RuntimeRest:
		return UnservedUnread
	}
	return UnservedNotRunning
}
