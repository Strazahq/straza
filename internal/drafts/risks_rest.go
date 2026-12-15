package drafts

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// maxHeaderLines is how many headers server.headers-changed names before it
// counts the rest.
const maxHeaderLines = 10

// restRisks answers the risks of a live server the draft changes that read
// a rest server's fixed headers and its credential: the headers it sends on
// every request, a stored secret sent itself where it did not go before,
// and wider scopes of the service token.
func restRisks(name string, live, next App) []Finding {
	out := headerRisks(name, live, next)
	out = append(out, secretSentRisks(name, live, next)...)
	return append(out, tokenScopesRisk(name, live, next)...)
}

// headerRisks answers server.headers-changed when the fixed headers of the
// server change: one line that names each header added, removed or changed,
// by name without regard to case, sorted the same way, the first
// maxHeaderLines of them and then how many more. A value is compared by its
// digest and never shown.
func headerRisks(name string, live, next App) []Finding {
	type header struct{ name, digest string }
	fold := func(hs map[string]string) map[string]header {
		out := make(map[string]header, len(hs))
		for n, d := range hs {
			out[strings.ToLower(n)] = header{n, d}
		}
		return out
	}
	was, is := fold(live.Headers), fold(next.Headers)
	var changes [][2]string
	for low, h := range is {
		switch old, ok := was[low]; {
		case !ok:
			changes = append(changes, [2]string{low, h.name + " added"})
		case old.digest != h.digest:
			changes = append(changes, [2]string{low, h.name + " changed"})
		}
	}
	for low, h := range was {
		if _, ok := is[low]; !ok {
			changes = append(changes, [2]string{low, h.name + " removed"})
		}
	}
	if len(changes) == 0 {
		return nil
	}
	slices.SortFunc(changes, func(a, b [2]string) int { return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1])) })
	words := make([]string, 0, maxHeaderLines+1)
	for _, c := range changes[:min(len(changes), maxHeaderLines)] {
		words = append(words, c[1])
	}
	if n := len(changes) - maxHeaderLines; n > 0 {
		words = append(words, fmt.Sprintf("%d more", n))
	}
	return []Finding{risk(codeHeadersChanged, "App/"+name, "", fmt.Sprintf("%s changes the headers it sends on every request: %s.", name, listWords(words, "and")),
		headerNames(live.Headers), headerNames(next.Headers))}
}

// headerNames joins the names of the headers hs by ", ", sorted without
// regard to case.
func headerNames(hs map[string]string) string {
	names := make([]string, 0, len(hs))
	for n := range hs {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
	})
	return strings.Join(names, ", ")
}

// secretSentRisks answers server.secret-sent when the draft makes Straza
// send a stored secret itself where it did not go before. On a live rest
// server it is sent in a header to the server's address when the new state
// sends it there and the live state does not (sendsSecret): one for the
// server's own row and one for each role's row, by name, stored for kind
// static, since a call that role lets through carries its row. A row
// stored for kind service_token is never sent, since a call refuses it. A
// service_token server whose grant turns from an assertion to the secret
// sends it to the token address. Its typed text is the host the secret
// goes to.
func secretSentRisks(name string, live, next App) []Finding {
	object := "App/" + name
	if live.Credential == credentialServiceToken && next.Credential == credentialServiceToken && live.TokenGrant == grantAssertion && next.TokenGrant == grantSecret {
		host := normHost(next.TokenURL)
		return []Finding{risk(codeSecretSent, object, host,
			fmt.Sprintf("Straza will send the client secret of %s itself to %s, the token address, where it sent only an assertion signed with a private key. A stored private key is not sent, and calls fail until the client secret is stored.", name, host),
			grantAssertion+" "+normHost(live.TokenURL), grantSecret+" "+host)}
	}
	if live.Runtime != runtimeRest || !hasAddress(next) || !sendsSecret(next) || sendsSecret(live) {
		return nil
	}
	host := normHost(next.URL)
	var out []Finding
	if live.SharedSecret && live.SharedSecretKind == credentialStatic {
		out = append(out, risk(codeSecretSent, object, host,
			fmt.Sprintf("Straza will send %s's stored secret to %s in a header, which it does not send there today.", name, host),
			live.Credential, next.Credential+" "+host))
	}
	for _, role := range sortedKeys(live.RoleSecretKinds) {
		if live.RoleSecretKinds[role] == credentialStatic {
			out = append(out, risk(codeSecretSent, object, host,
				fmt.Sprintf("Straza will send the secret stored for the role %s of %s to %s in a header, which it does not send there today.", role, name, host),
				live.Credential, next.Credential+" "+host))
		}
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

// tokenScopesRisk answers server.scopes-wider when a service_token server
// comes to ask, when it gets its own token, for a scope it does not ask for
// today, a server that had no service token asking for none, worded as
// scopesRisk words the scopes of a person's sign-in. The token it gets
// stays valid when the scopes narrow again.
func tokenScopesRisk(name string, live, next App) []Finding {
	if next.Credential != credentialServiceToken {
		return nil
	}
	var today []string
	if live.Credential == credentialServiceToken {
		today = live.TokenScopes
	}
	var added []string
	for _, s := range sortedCopy(next.TokenScopes) {
		if !slices.Contains(today, s) && !slices.Contains(added, s) {
			added = append(added, s)
		}
	}
	if len(added) == 0 {
		return nil
	}
	what := "the scope " + added[0]
	if len(added) > 1 {
		what = "the scopes " + listWords(added, "and")
	}
	return []Finding{risk(codeScopesWider, "App/"+name, name, fmt.Sprintf(
		"%s will ask for %s when it gets its own token at %s, beyond what it asks for today, so the token Straza gets for %s can do more.", name, what, normHost(next.TokenURL), name),
		strings.Join(sortedCopy(today), ", "), strings.Join(sortedCopy(next.TokenScopes), ", "))}
}
