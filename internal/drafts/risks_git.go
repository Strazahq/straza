package drafts

import "fmt"

// codeGitAddress is the risk of a server whose git block comes to send the
// git requests and pushes of agent machines somewhere else.
const codeGitAddress = "server.git-address"

// gitRisks answers server.git-address for the server name when the draft
// moves its git address, which names the host that gets the git requests
// and pushes of every agent machine, or its git upstream, which names the
// git host whose repositories go there, or adds the git block. A change of
// both folds into one line, typed by the host that gets the requests.
func gitRisks(name string, live, next App) []Finding {
	if next.GitURL == "" {
		return nil
	}
	object, host, upstream := "App/"+name, normHost(next.GitURL), normHost(next.GitUpstream)
	if live.GitURL == "" {
		return []Finding{risk(codeGitAddress, object, host, fmt.Sprintf(
			"Agent machines will send their git requests and pushes for repositories on %s to %s.", upstream, host),
			"", "upstream "+maskURL(next.GitUpstream)+"; url "+maskURL(next.GitURL))}
	}
	var out []Finding
	if next.GitUpstream != live.GitUpstream {
		to, from := gitPlaces(next.GitUpstream, live.GitUpstream)
		out = append(out, risk(codeGitAddress, object, upstream, fmt.Sprintf(
			"Agent machines will send their git requests and pushes for repositories on %s to the server %s, where today they send those for repositories on %s.", to, name, from),
			"upstream "+maskURL(live.GitUpstream), "upstream "+maskURL(next.GitUpstream)))
	}
	if next.GitURL != live.GitURL {
		to, from := gitPlaces(next.GitURL, live.GitURL)
		out = append(out, risk(codeGitAddress, object, host, fmt.Sprintf(
			"Agent machines will send their git requests and pushes for the server %s to %s, where today they go to %s.", name, to, from),
			"url "+maskURL(live.GitURL), "url "+maskURL(next.GitURL)))
	}
	return out
}

// gitPlaces answers how a sentence names the addresses to and from: by
// their hosts, or in full when both are on one host.
func gitPlaces(to, from string) (toWords, fromWords string) {
	if a, b := normHost(to), normHost(from); a != b {
		return a, b
	}
	return maskURL(to), maskURL(from)
}
