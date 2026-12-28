package drafts

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
)

// destination is where Straza takes a stored secret of a server: the host it
// sends it to in a header, or the runtime kind of the process that gets it,
// and neither for nowhere. calls is true when calls run on it, and false
// when only a health check sends it.
type destination struct {
	host, process string
	calls         bool
}

// where names the place in one word, the host or the runtime kind.
func (p destination) where() string { return cmp.Or(p.host, p.process) }

// secretDestinations answers where Straza takes each secret stored for app:
// the server's own under the empty name, and each role's under the role's.
// One it takes nowhere has no entry. It is the one reading of that for the
// live and the next state alike, since a put keeps the stored rows, and it
// reads their kinds and never a value. Only a row stored for kind static
// goes anywhere itself, because a service token's is only used at the token
// address, which tokenRisks reads, or to sign with.
func secretDestinations(app App) map[string]destination {
	kinds := map[string]string{}
	maps.Copy(kinds, app.RoleSecretKinds)
	if app.SharedSecret {
		kinds[""] = app.SharedSecretKind
	}
	out := map[string]destination{}
	for i, role := range sortedKeys(kinds) {
		if p := destinationOf(app, i == 0); kinds[role] == credentialStatic && p.where() != "" {
			out[role] = p
		}
	}
	return out
}

// destinationOf answers where Straza takes a secret stored for app to be sent
// itself. first marks the one that a process starts with and that a health
// check sends, the broker's AppSecret: the server's own, or with none stored
// that of the role whose name sorts first. A command or container server
// gets that one alone. A remote or rest server is sent the secret of each
// call in a header (sendsSecret). A health check of a remote server sends
// the first one whatever its agents use, since only the calls of a caller
// kind run on each caller's credential, and one of a rest server sends
// nothing. A server on auth passthrough is sent no stored secret.
func destinationOf(app App, first bool) destination {
	switch {
	case app.Runtime == runtimeCommand || app.Runtime == runtimeOCI:
		if first && app.Credential == credentialStatic {
			return destination{process: app.Runtime, calls: true}
		}
	case !hasAddress(app) || app.Auth == authPassthrough:
	case sendsSecret(app):
		return destination{host: normHost(app.URL), calls: true}
	case first && app.Runtime == runtimeRemote && (app.Credential == CredentialToken || app.Credential == CredentialOAuth):
		return destination{host: normHost(app.URL)}
	}
	return destination{}
}

// secretSentRisks answers server.secret-sent when the draft makes Straza
// take a stored secret where it does not take it today
// (secretDestinations): one for the server's own and one for each role's, by
// name. A secret that only the health check sends there today and that calls
// come to use counts too, in a sentence of its own. The server's own gets
// none where hostRisks already says that Straza will send it to a host the
// server has not used. A service_token server whose grant turns from a
// private key to the secret sends it to the token address. The typed text is
// the host the secret goes to, or the server's name for a process.
func secretSentRisks(name string, live, next App) []Finding {
	object := "App/" + name
	if live.takesKey() && next.Credential == credentialServiceToken && next.TokenGrant == grantSecret {
		host, today, before := normHost(next.TokenURL), "where it sent only an assertion signed with a private key", grantAssertion+" "+normHost(live.TokenURL)
		if live.signsItself() {
			today, before = "where it only signed tokens with a private key", grantSelfSigned+" "+normHost(live.URL)
		}
		return []Finding{risk(codeSecretSent, object, host,
			fmt.Sprintf("Straza will send the client secret of %s itself to %s, the token address, %s. A stored private key is not sent, and calls fail until the client secret is stored.", name, host, today),
			before, grantSecret+" "+host)}
	}
	was, is := secretDestinations(live), secretDestinations(next)
	newHost := !hasAddress(live) || normHost(live.URL) != normHost(next.URL)
	var out []Finding
	for _, role := range sortedKeys(is) {
		old, now := was[role], is[role]
		if old.where() == now.where() && (old.calls || !now.calls) {
			continue
		}
		if role == "" && now.host != "" && newHost && next.Credential == credentialStatic {
			continue
		}
		secret, typed := name+"'s stored secret", name
		if role != "" {
			secret = fmt.Sprintf("the secret stored for the role %s of %s", role, name)
		}
		var sentence string
		switch {
		case now.process == runtimeCommand:
			sentence = fmt.Sprintf("Straza will give %s to the program it starts, which does not get it today.", secret)
		case now.process == runtimeOCI:
			sentence = fmt.Sprintf("Straza will give %s to the container it runs, which does not get it today.", secret)
		case old.where() == now.where():
			typed = now.host
			sentence = fmt.Sprintf("Straza will send %s to %s in a header with calls. Today only its health check sends it there.", secret, now.host)
		default:
			typed = now.host
			sentence = fmt.Sprintf("Straza will send %s to %s in a header, which it does not send there today.", secret, now.host)
		}
		before := live.Credential
		if old.calls {
			before += " " + old.where()
		}
		out = append(out, risk(codeSecretSent, object, typed, sentence, before, next.Credential+" "+now.where()))
	}
	return out
}

// sendsSecret reports whether calls to app carry its stored secret itself
// in a header: a static credential, or a caller kind whose agents use the
// shared account.
func sendsSecret(app App) bool {
	caller := app.Credential == CredentialOAuth || app.Credential == CredentialToken
	return app.Credential == credentialStatic || (caller && app.Agents == AgentsShared)
}

// movedRisk answers server.new-host, a tick, for a server whose address
// keeps its host and changes its port, its path or its query, with the
// credentials Straza sends there. The paths are compared as they stand and
// shown masked, so a capability that changes behind its mask still shows. A
// query is compared and never shown, not even the names in it, because an
// address may carry a bare token there.
func movedRisk(name string, live, next App) []Finding {
	host, was, is := normHost(next.URL), plainPathWords(live.URL), plainPathWords(next.URL)
	sentence := fmt.Sprintf("The address of %s moves to %s on the same host", name, maskPath(is))
	if was == is {
		if rawQuery(live.URL) == rawQuery(next.URL) {
			return nil
		}
		sentence = fmt.Sprintf("The query of the address of %s changes", name)
	}
	if sent := sentWords(name, next); sent != "" {
		sentence += ", and Straza sends " + sent + " there"
	}
	return []Finding{risk(codeNewHost, "App/"+name, "", sentence+".", host+maskPath(was), host+maskPath(is))}
}

// rawQuery answers the query of the address raw as written, or "" when raw
// does not parse, in which case strazad does not dial it.
func rawQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.RawQuery
}

// sentWords names what Straza sends to the address of the server name: the
// credential of its calls, and beside a caller's own the stored secrets
// that go there as well, the server's by name and those of two roles or
// more by their count. It answers "" when nothing is sent.
func sentWords(name string, next App) string {
	kind := credentialSent(next)
	if kind == "" {
		return ""
	}
	words := []string{credentialWords(name, kind)}
	if kind == credentialStatic {
		return words[0]
	}
	places := secretDestinations(next)
	if _, own := places[""]; own {
		words = append(words, name+"'s stored secret")
		delete(places, "")
	}
	switch roles := sortedKeys(places); {
	case len(roles) == 1:
		words = append(words, fmt.Sprintf("the secret stored for the role %s of %s", roles[0], name))
	case len(roles) > 1:
		words = append(words, fmt.Sprintf("the secrets stored for %d roles of %s", len(roles), name))
	}
	return listWords(words, "and")
}
