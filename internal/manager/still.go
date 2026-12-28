package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// A call that sends files can take hours, and what it runs on can change
// under it. The gateway looks at the server and at the stored credential
// again before the end of a file goes out, with ServedDocument and
// SameCredential, which both read memory alone and ask nobody.

// ServedDocument answers the SHA-256 of the document that serves appName now,
// and "" when nothing does. Publishing the same document again changes
// nothing. The objects block is left out, as in runs, because no runtime runs
// with it and each check of a call reads it anew.
func (m *Manager) ServedDocument(appName string) string {
	m.mu.RLock()
	inst, ok := m.byName[appName]
	m.mu.RUnlock()
	if !ok || inst.runtime == nil {
		return ""
	}
	mf, err := FromJSON(inst.app.Manifest)
	if err != nil {
		return ""
	}
	mf.Straza.Objects = nil
	doc, err := mf.JSON()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(doc))
	return hex.EncodeToString(sum[:])
}

// SameCredential reports whether the stored credential that was came from,
// which Credential resolved for a call of c to appName, still is the one of
// c's call: the same row with the same secret, and a sponsor's row still open
// to agents. A token that Straza got with that row does not count, because
// the call carries its own and nobody is asked for another. So a sign-in
// counts by its row, also one that ran out and is not renewed yet, and an
// agent's own client, of which nothing is stored, is always the same.
func (m *Manager) SameCredential(appName string, c Caller, was Resolved) bool {
	m.mu.RLock()
	inst, ok := m.byName[appName]
	m.mu.RUnlock()
	if !ok {
		return false
	}
	kind := inst.manifest.CredentialKind()
	if was.Secret == nil || m.opts.Secrets == nil {
		return was.Secret == nil && kind == CredentialNone
	}
	owner := c.UserID
	switch was.Source {
	case SourceClientCredentials:
		return true
	case SourceShared:
		rows, secret := CredentialStatic, was.Secret.Value
		if kind == CredentialServiceToken {
			rows, secret = kind, was.Secret.stored
		}
		now, _ := m.opts.Secrets.ForRole(inst.app.ID, inst.manifest.tokenRole(c.GrantingRole), rows)
		return now != nil && now.ID == was.Secret.ID && now.Value == secret
	case SourceSponsor:
		owner = was.Owner
	}
	now := m.opts.Secrets.ForUser(inst.app.ID, owner)
	switch {
	case !now.Present || was.Source == SourceSponsor && (c.SponsorID != owner || !now.AllowAgents):
		return false
	case now.Secret == nil:
		// The broker hands out no row that ran out, and none it cannot open.
		return now.ExpiresAt != nil && !time.Now().Before(*now.ExpiresAt)
	}
	return now.Secret.ID == was.Secret.ID && (kind == CredentialOAuth || now.Secret.Value == was.Secret.Value)
}
