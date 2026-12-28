package clientcredentials

// resolve answers the provider and the cache key of r, or the refusal of a
// request that no provider could be asked: one that does not say whose
// token is wanted, one for a provider without settings, and on an Entra
// provider one for an agent without an Entra agent identity.
func (t *Tokens) resolve(r Request) (Provider, key, error) {
	if r.Provider == "" || r.Server == "" || r.ServerID == "" || r.UserID == "" || r.ClientID == "" || r.Session == "" {
		return Provider{}, key{}, refuse(r, "Straza could not tell which agent, server or session the call belongs to, so the call is refused. Check in again, then call again.")
	}
	p, ok := t.providers[r.Provider]
	if !ok {
		return Provider{}, key{}, noSettings(r)
	}
	client := r.ClientID
	if p.Blueprint != "" {
		if r.EntraAgentID == "" {
			return Provider{}, key{}, unmapped(r)
		}
		client = r.EntraAgentID
	}
	return p, key{provider: r.Provider, server: r.ServerID, user: r.UserID, client: client}, nil
}

// sign signs the assertion that opens the fetch of r at p, and answers with
// it the id of the key that signed an Entra blueprint's.
func (t *Tokens) sign(p Provider, r Request) (assertion, kid string, err error) {
	if p.Blueprint != "" {
		if assertion, kid, err = t.signer.SignCertificateAssertion(t.now(), p.Blueprint, p.TokenURL); err != nil {
			return "", "", t.unsignedEntra(p, r, err)
		}
		return assertion, kid, nil
	}
	if assertion, err = t.signer.SignAssertion(t.now(), r.ClientID, p.Audience); err != nil {
		return "", "", t.unsigned(r, err)
	}
	return assertion, "", nil
}

// Ready answers the refusal that Token would give for r when this process
// knows it without a request to the provider, and nil when a token is in
// memory or only the provider can tell. A call that a person must approve
// asks it first, so that nobody approves a call that cannot run. It signs an
// assertion and drops it, because a key that signs is one of the things
// Token needs.
func (t *Tokens) Ready(r Request) error {
	p, k, err := t.resolve(r)
	if err != nil {
		return err
	}
	t.mu.Lock()
	now := t.now()
	if e := t.entries[k]; e != nil {
		if e.flight != nil || e.token != "" && now.Before(e.expiry) {
			t.mu.Unlock()
			return nil
		}
		if now.Before(e.retryAt) {
			err := paused(e.lastErr, r.Provider, e.retryAt.Sub(now))
			t.mu.Unlock()
			return err
		}
	}
	t.mu.Unlock()
	_, _, err = t.sign(p, r)
	return err
}
