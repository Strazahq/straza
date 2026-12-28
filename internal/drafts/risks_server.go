package drafts

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/strazahq/straza/internal/redact"
)

// serverRisks answers the risks of the servers the draft puts or removes.
func (c *check) serverRisks() []Finding {
	var out []Finding
	for _, it := range c.d.Items {
		live, had := c.w.Apps[it.Name]
		next, put := c.after.Apps[it.Name]
		object := it.Object()
		switch {
		case it.Kind != KindApp:
		case it.Op == OpRemove && had:
			out = append(out, risk(codeRemoval, object, it.Name, fmt.Sprintf(
				"Publishing removes %s: its access rows, its stored secrets and every person's connection go, with the roles it owns and its admin role.", it.Name),
				string(c.w.Fingerprints[object]), "removed"))
		case it.Op == OpPut && put:
			out = append(out, runsCode(it.Name, live, had, next)...)
			out = append(out, c.hostRisks(it.Name, live, had, next)...)
			out = append(out, c.tokenRisks(it.Name, live, had, next)...)
			out = append(out, tokenSignedRisk(it.Name, live, had, next)...)
			out = append(out, tokenIdentityRisk(it.Name, live, next)...)
			out = append(out, toolRisks(it.Name, live, had, next)...)
			out = append(out, fileRisks(it.Name, live, next)...)
			out = append(out, agentsRisk(it.Name, live, had, next)...)
			out = append(out, gitRisks(it.Name, live, next)...)
			if had {
				out = append(out, sharedRisks(it.Name, live, next)...)
				out = append(out, scopesRisk(it.Name, live, next)...)
				out = append(out, secretSentRisks(it.Name, live, next)...)
				out = append(out, restRisks(it.Name, live, next)...)
			}
		}
	}
	return out
}

// runsCode answers server.runs-code for a command or container server the
// draft adds, or whose runtime it changes, an env value or an argument
// included. The env values and the arguments are compared here, in memory,
// and the words name an entry whose value changed as "{name} (value
// changed)" and count the arguments, so neither the words, the sentence nor
// key over them carry a value, an argument or a digest of one. A
// publish acknowledges the revision the publisher read, so the key
// needs no value.
func runsCode(name string, live App, had bool, next App) []Finding {
	if next.Runtime != runtimeCommand && next.Runtime != runtimeOCI {
		return nil
	}
	before, after := "", runtimeWords(next, nil, false)
	if had {
		before, after = runtimeWords(live, nil, false), runtimeWords(next, changedEnv(live, next), !slices.Equal(live.Args, next.Args))
		if before == after {
			return nil
		}
	}
	sentence := fmt.Sprintf("Publishing starts %s on the Straza host as Straza's own user, now and after every restart.", next.Exec)
	if next.Runtime == runtimeOCI {
		sandbox := ""
		if next.Sandbox == "none" {
			sandbox = ", with no sandbox"
		}
		sentence = fmt.Sprintf("Publishing runs the container image %s on the Straza host%s, now and after every restart.", next.Image, sandbox)
	}
	return []Finding{risk(codeRunsCode, "App/"+name, name, sentence, before, after)}
}

// runtimeWords spells what a server runs: `command {exec} {n} args`, `oci
// {image} sandbox {sandbox}`, each with the names of its env entries and a
// command's workdir, or `remote {url}` with its user information and query
// values masked. An argument's text never shows, because a manifest stored
// before drafts may keep a secret there: argsChanged marks the count
// "(args changed)". An entry that changed names reads "{name} (value
// changed)", because a value such as PATH or NODE_OPTIONS changes the code
// that runs.
func runtimeWords(a App, changed map[string]bool, argsChanged bool) string {
	env := ""
	if values, _ := envOf(a); len(values) > 0 {
		names := make([]string, 0, len(values))
		for n := range values {
			if changed[n] {
				n += " (value changed)"
			}
			names = append(names, n)
		}
		sort.Strings(names)
		env = " env " + strings.Join(names, ",")
	}
	switch a.Runtime {
	case runtimeCommand:
		w := fmt.Sprintf("command %s %d args", a.Exec, len(a.Args))
		if len(a.Args) == 1 {
			w = "command " + a.Exec + " 1 arg"
		}
		if argsChanged {
			w += " (args changed)"
		}
		w += env
		if a.Workdir != "" {
			w += " workdir " + a.Workdir
		}
		return w
	case runtimeOCI:
		return "oci " + a.Image + " sandbox " + cmp.Or(a.Sandbox, "default") + env
	case runtimeRemote:
		return "remote " + maskURL(a.URL)
	}
	return ""
}

// changedEnv answers the names of the env entries that live and next both
// hold and whose values differ. A manifest that does not read counts as
// changed, as runtimeChanged reads it.
func changedEnv(live, next App) map[string]bool {
	was, okWas := envOf(live)
	is, okIs := envOf(next)
	out := map[string]bool{}
	for n, v := range is {
		if old, ok := was[n]; ok && (!okWas || !okIs || old != v) {
			out[n] = true
		}
	}
	return out
}

// envOf answers the env of a's manifest, each name with its values in
// order, or a's env names with no values and false when the manifest does
// not read.
func envOf(a App) (map[string]string, bool) {
	var m struct {
		Straza struct {
			Runtime struct {
				Command, OCI struct {
					Env []struct{ Name, Value string }
				}
			}
		}
	}
	out := map[string]string{}
	if err := json.Unmarshal([]byte(a.Manifest), &m); err != nil || a.Manifest == "" {
		for _, n := range a.EnvNames {
			out[n] = ""
		}
		return out, false
	}
	for _, e := range append(m.Straza.Runtime.Command.Env, m.Straza.Runtime.OCI.Env...) {
		out[e.Name] += e.Value + "\x00"
	}
	return out, true
}

// hostRisks answers the risks of a remote or rest address the draft sets: a
// credential sent to a host the server has not used, calls sent over plain
// http where the server used https, a host of a class strazad should not
// reach, and a host no server uses or a port, path or query changed on the
// same host. A server had an address when its live kind is remote or rest.
func (c *check) hostRisks(name string, live App, had bool, next App) []Finding {
	wasRemote := had && hasAddress(live)
	if !hasAddress(next) || (wasRemote && live.URL == next.URL) {
		return nil
	}
	object, host, oldHost, oldAddr := "App/"+name, normHost(next.URL), "", ""
	if wasRemote {
		oldHost, oldAddr = normHost(live.URL), normHost(live.URL)+pathWords(live.URL)
	}
	var out []Finding
	if kind := credentialSent(next); host != oldHost && kind != "" {
		out = append(out, risk(codeCredentialHost, object, host, fmt.Sprintf("Straza will send %s to %s, a host %s has not used before.", credentialWords(name, kind), host, name),
			oldHost, kind+" "+host))
	}
	// A fixed header the routes mask counts as a credential sent, however
	// its value got there, and folds into the line above when both apply.
	if headers := next.MaskedHeaders; host != oldHost && len(headers) > 0 {
		sentence := fmt.Sprintf("Straza will send the fixed header %s of %s to %s, a host %s has not used before.", headers[0], name, host, name)
		if len(headers) > 1 {
			sentence = fmt.Sprintf("Straza will send the fixed headers %s of %s to %s, a host %s has not used before.", listWords(headers, "and"), name, host, name)
		}
		out = append(out, risk(codeCredentialHost, object, host, sentence, oldHost, "headers "+strings.Join(headers, ", ")+" "+host))
	}
	// A tool's fixed value the routes mask counts the same way.
	if params := next.MaskedParams; host != oldHost && len(params) > 0 {
		words := make([]string, len(params))
		for i, p := range params {
			words[i] = p.Param + " of the tool " + p.Tool
		}
		sentence := fmt.Sprintf("Straza will send the fixed parameter %s of the tool %s of %s to %s, a host %s has not used before.", params[0].Param, params[0].Tool, name, host, name)
		if len(params) > 1 {
			sentence = fmt.Sprintf("Straza will send the fixed parameters %s of %s to %s, a host %s has not used before.", listWords(words, "and"), name, host, name)
		}
		out = append(out, risk(codeCredentialHost, object, host, sentence, oldHost, "parameters "+strings.Join(words, ", ")+" "+host))
	}
	if wasRemote && host == oldHost && schemeOf(live.URL) == "https" && schemeOf(next.URL) == "http" {
		what := "Every call travels"
		if kind := credentialSent(next); kind != "" {
			what = "Every call and " + credentialWords(name, kind) + " travel"
		}
		out = append(out, risk(codePlainHTTP, object, host, fmt.Sprintf("%s will be reached over plain http at %s, not https. %s unencrypted.", name, host, what),
			"https://"+host+pathWords(live.URL), "http://"+host+pathWords(next.URL)))
	}
	if phrase, class := unusualHost(host); host != oldHost && class != "" {
		sentence := fmt.Sprintf("%s is reached at %s, %s that Straza's own requests should not reach.", name, host, phrase)
		if class == "punycode" {
			sentence = fmt.Sprintf("%s is reached at %s, %s.", name, host, phrase)
		}
		out = append(out, risk(codeUnusualHost, object, host, sentence+dialNote(class, c.w.AllowLoopbackUpstreams), "", host+" "+class))
	}
	switch {
	case host != oldHost && !c.hostInUse(host, false):
		out = append(out, risk(codeNewHost, object, "", fmt.Sprintf("%s will be reached at %s, a host no server uses today.", name, host), oldAddr, host+pathWords(next.URL)))
	case host == oldHost:
		out = append(out, movedRisk(name, live, next)...)
	}
	return out
}

// tokenRisks answers the risks of the token address a service_token server
// sets or moves, each under a code of its own, so one acknowledgment never
// covers both of the server's addresses: the secret, or an assertion signed
// with it, sent to a host the old token address did not name, a host of a
// class strazad should not reach, https turned into plain http on the same
// host, and a host no server uses or a path moved on the same host.
func (c *check) tokenRisks(name string, live App, had bool, next App) []Finding {
	was := ""
	if had {
		was = live.TokenURL
	}
	if next.TokenURL == "" || next.TokenURL == was {
		return nil
	}
	object, host, oldHost, oldAddr := "App/"+name, normHost(next.TokenURL), "", ""
	if was != "" {
		oldHost, oldAddr = normHost(was), normHost(was)+plainPathWords(was)
	}
	var out []Finding
	if host != oldHost {
		sentence := fmt.Sprintf("Straza will send %s's secret to %s, the token address, a host %s has not used before.", name, host, name)
		if next.takesKey() {
			sentence = fmt.Sprintf("Straza will send an assertion signed with %s's secret to %s, the token address, a host %s has not used before.", name, host, name)
		}
		out = append(out, risk(codeTokenCredentialHost, object, host, sentence, oldHost, next.TokenGrant+" "+host))
	}
	if host == oldHost && schemeOf(was) == "https" && schemeOf(next.TokenURL) == "http" {
		sentence := fmt.Sprintf("The token address of %s will be reached over plain http at %s, not https. %s's secret travels unencrypted.", name, host, name)
		if next.takesKey() {
			sentence = fmt.Sprintf("The token address of %s will be reached over plain http at %s, not https. An assertion signed with %s's secret travels unencrypted.", name, host, name)
		}
		out = append(out, risk(codeTokenPlainHTTP, object, host, sentence, "https://"+host+plainPathWords(was), "http://"+host+plainPathWords(next.TokenURL)))
	}
	if phrase, class := unusualHost(host); host != oldHost && class != "" {
		sentence := fmt.Sprintf("The token address of %s is at %s, %s that Straza's own requests should not reach.", name, host, phrase)
		if class == "punycode" {
			sentence = fmt.Sprintf("The token address of %s is at %s, %s.", name, host, phrase)
		}
		out = append(out, risk(codeTokenUnusualHost, object, host, sentence+tokenDialNote(class, c.w.AllowLoopbackUpstreams), "", host+" "+class))
	}
	switch {
	case host != oldHost && !c.hostInUse(host, true):
		out = append(out, risk(codeTokenNewHost, object, "", fmt.Sprintf("The token address of %s is at %s, a host no server uses today.", name, host), oldAddr, host+plainPathWords(next.TokenURL)))
	case host == oldHost && plainPathWords(was) != plainPathWords(next.TokenURL):
		out = append(out, risk(codeTokenNewHost, object, "", fmt.Sprintf("The token address of %s moves to %s on the same host.", name, plainPathWords(next.TokenURL)), oldAddr, host+plainPathWords(next.TokenURL)))
	}
	return out
}

// maxToolLines is how many tools server.tool-changed names one by one
// before one more line counts the rest.
const maxToolLines = 10

// toolRisks answers server.tool-changed for each tool of a live rest server
// that keeps its name and changes its request key or its access, one line
// for each of the first maxToolLines by the first case that fits: the
// method or the path, then the access, then anything else in the key. A tool
// that takes its upload address from another tool or another place than today
// has a line for that as well. One more line counts the rest. A tool added or
// removed shows in who gains.
func toolRisks(name string, live App, had bool, next App) []Finding {
	if !had || len(live.Tools) == 0 {
		return nil
	}
	was := make(map[string]RestTool, len(live.Tools))
	for _, t := range live.Tools {
		was[t.Name] = t
	}
	object := "App/" + name
	var out []Finding
	changed := 0
	for _, t := range next.Tools {
		old, kept := was[t.Name]
		same := old.Key == t.Key && old.Access == t.Access
		if !kept || (same && slices.Equal(old.From, t.From)) {
			continue
		}
		if changed++; changed > maxToolLines {
			continue
		}
		sentence := fmt.Sprintf("The tool %s of %s keeps its name and changes what its arguments may hold.", t.Name, name)
		before, after := t.Name+" "+old.Request, t.Name+" "+t.Request
		// A tool that sends to an address since this draft has its line in
		// server.sends-files, which names the sources too.
		if len(old.From) > 0 && slices.ContainsFunc(t.From, func(s RestSource) bool { return !slices.Contains(old.From, s) }) {
			from := sourceWords(t.From, func(s RestSource) string { return s.Tool + ", at " + fieldWord(s.Place) })
			out = append(out, risk(codeToolChanged, object, "", fmt.Sprintf("The tool %s of %s now takes its upload address from the answer of %s.", t.Name, name, from), sendWords(old), sendWords(t)))
			if same {
				continue
			}
		}
		switch {
		case old.Request != t.Request:
			sentence = fmt.Sprintf("The tool %s of %s keeps its name and changes its request from %s to %s.", t.Name, name, old.Request, t.Request)
		case old.Access != t.Access:
			sentence = fmt.Sprintf("The tool %s of %s keeps its name and changes from %s to %s.", t.Name, name, old.Access, t.Access)
			before, after = t.Name+" "+old.Access, t.Name+" "+t.Access
		case same: // a source less
			before, after = sendWords(old), sendWords(t)
		}
		out = append(out, risk(codeToolChanged, object, "", sentence, before, after))
	}
	switch rest := changed - maxToolLines; {
	case rest == 1:
		out = append(out, risk(codeToolChanged, object, "", fmt.Sprintf("1 more tool of %s keeps its name and changes its request.", name), "", ""))
	case rest > 1:
		out = append(out, risk(codeToolChanged, object, "", fmt.Sprintf("%d more tools of %s keep their names and change their requests.", rest, name), "", ""))
	}
	for i := range out {
		out[i].Lines = []string{out[i].Sentence}
	}
	return out
}

// hostInUse reports whether a live remote or rest server is reached at
// host, and with tokens, also whether a live server's token address is.
func (c *check) hostInUse(host string, tokens bool) bool {
	for _, app := range c.w.Apps {
		if (hasAddress(app) && normHost(app.URL) == host) || (tokens && app.TokenURL != "" && normHost(app.TokenURL) == host) {
			return true
		}
	}
	return false
}

// hasAddress reports whether app is reached at an address, as a remote and
// a rest server are.
func hasAddress(app App) bool {
	return app.Runtime == runtimeRemote || app.Runtime == runtimeRest
}

// The runtime, credential and grant words of a manifest that the risks read
// beside the kinds world.go names.
const (
	runtimeCommand   = "command"
	runtimeOCI       = "oci"
	runtimeRemote    = "remote"
	runtimeRest      = "rest"
	credentialStatic = "static"
	authPassthrough  = "passthrough"
	// The credential kind that gets the server's own token, its grant that
	// signs an assertion with the secret, its grant that sends the secret, and
	// its grant whose token Straza signs itself.
	credentialServiceToken = "service_token" // #nosec G101 -- a credential kind, not a credential
	grantAssertion         = "assertion"
	grantSecret            = "secret" // #nosec G101 -- a grant's name, not a credential
	grantSelfSigned        = "self_signed"
)

// credentialSent names the credential calls to app carry: passthrough for
// the caller's identity through auth passthrough, else the credential kind
// when it is static, token, oauth or service_token, and "" when they carry
// none.
func credentialSent(app App) string {
	switch {
	case app.Auth == authPassthrough:
		return authPassthrough
	case app.Credential == credentialStatic, app.Credential == CredentialToken, app.Credential == CredentialOAuth, app.Credential == credentialServiceToken:
		return app.Credential
	}
	return ""
}

// credentialWords names what calls to the server name send, for the
// credential kind as credentialSent names it.
func credentialWords(name, kind string) string {
	switch kind {
	case authPassthrough, CredentialOAuth:
		return "every caller's sign-in"
	case CredentialToken:
		return "every caller's own token"
	case credentialServiceToken:
		return name + "'s own token"
	}
	return name + "'s secret"
}

// normHost answers the host of the address raw in the form strazad dials,
// lower case with every label in its ASCII form.
func normHost(raw string) string {
	h, _ := asciiHost(hostOf(raw))
	return h
}

// schemeOf answers the scheme of the address raw in lower case, or "" when
// it does not parse.
func schemeOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Scheme)
}

// pathWords is plainPathWords masked by maskPath. A port is too short to
// read as a capability, so only the path can change.
func pathWords(raw string) string {
	return maskPath(plainPathWords(raw))
}

// plainPathWords spells the part of the address raw after its host as it
// stands: the port when it names one, and the path, "/" for none. The query
// is left out, because it may carry a secret. A token address is spelled so,
// because it authenticates nothing by itself.
func plainPathWords(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	p := cmp.Or(u.EscapedPath(), "/")
	if port := u.Port(); port != "" {
		p = ":" + port + p
	}
	return p
}

// maskPath answers the path p with each segment that the secret.path rule
// reads as a capability replaced by redact.Mark. A manifest stored before
// the secret scan may keep one in its address, and the words of a risk
// travel to every reader and into an agent's stored verdict.
func maskPath(p string) string {
	segments := strings.Split(p, "/")
	for i, seg := range segments {
		if secretCapability(seg) {
			segments[i] = redact.Mark
		}
	}
	return strings.Join(segments, "/")
}

// maskURL spells the address raw with its user information, each query
// value and each capability in its path masked, and answers only its host
// when it does not parse.
func maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return hostOf(raw)
	}
	var b strings.Builder
	b.WriteString(u.Scheme + "://")
	if u.User != nil {
		b.WriteString("***@")
	}
	b.WriteString(u.Host + maskPath(u.EscapedPath()))
	if u.RawQuery != "" {
		keys := sortedKeys(u.Query())
		for i, k := range keys {
			keys[i] = k + "=***"
		}
		b.WriteString("?" + strings.Join(keys, "&"))
	}
	return b.String()
}

// sha256Hex is the hex sha256 of s.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// unusualHost answers how a sentence names the class of host strazad
// should not reach, and the class in one word, or two empty strings.
func unusualHost(host string) (phrase, class string) {
	switch cls := hostClass(host); cls {
	case "":
	case hostUnspecified:
		return "an unspecified address", cls
	default:
		return "a " + cls + " address", cls
	}
	if u, ok := unicodeHost(host); ok {
		return "a name with a punycode label that reads " + u, "punycode"
	}
	return "", ""
}

// agentsRisk answers server.agents-credential when the draft lets agents
// without a sign-in of their own use the shared account, their sponsor's
// connection, or a token of their own client, or moves that client to
// another provider.
func agentsRisk(name string, live App, had bool, next App) []Finding {
	what, typed := "", name
	switch next.Agents {
	case AgentsShared:
		what = "the shared account of"
	case agentsSponsor:
		what = "their sponsor's connection to"
	case credentialClientCredentials:
		what, typed = "a token of their own client at the provider "+next.Provider+" for", next.Provider
	default:
		return nil
	}
	if had && live.Agents == next.Agents && live.Provider == next.Provider {
		return nil
	}
	before := ""
	if had {
		before = strings.TrimSpace(live.Agents + " " + live.Provider)
	}
	return []Finding{risk(codeAgentsCred, "App/"+name, typed, fmt.Sprintf("Agents with no sign-in of their own will use %s %s.", what, name),
		before, strings.TrimSpace(next.Agents+" "+next.Provider))}
}

// sharedRisks answers the risks of a live server the draft changes in
// place: tools its exposure newly offers, and a caller's own credential
// swapped for one shared account. The exposure is compared on every put:
// by the tools the server offers when a list is known for what it will
// run, and by the globs alone when none is, as after a new address.
func sharedRisks(name string, live, next App) []Finding {
	var out []Finding
	object := "App/" + name
	was, will := exposureOf(live), exposureOf(next)
	var more []string
	for _, t := range next.Offered {
		if matchAnyGlob(will, t) && !matchAnyGlob(was, t) {
			more = append(more, t)
		}
	}
	sort.Strings(more)
	switch {
	case len(more) > 0:
		out = append(out, risk(codeExposureWider, object, "", fmt.Sprintf("%s will offer more of its tools, among them %s.", name, listWords(more[:min(3, len(more))], "and")),
			strings.Join(sortedCopy(was), ", "), strings.Join(sortedCopy(will), ", ")))
	case next.Offered == nil && admitsMore(was, will):
		out = append(out, risk(codeExposureWider, object, "", fmt.Sprintf("%s will offer more of its tools, because its exposure widens from %s to %s.", name,
			listWords(sortedCopy(was), "and"), listWords(sortedCopy(will), "and")), strings.Join(sortedCopy(was), ", "), strings.Join(sortedCopy(will), ", ")))
	}
	if (live.Credential == CredentialToken || live.Credential == CredentialOAuth) && next.Credential == credentialStatic {
		out = append(out, risk(codeSharedAccount, object, "", fmt.Sprintf(
			"Calls to %s will use one shared account instead of each person's own sign-in.", name), live.Credential, "shared"))
	}
	return out
}

// scopesRisk answers server.scopes-wider when a live server comes to ask,
// in every person's sign-in at its OAuth provider, for a scope it does not
// ask for there today. A scope at another provider counts as new.
func scopesRisk(name string, live, next App) []Finding {
	if next.Credential != CredentialOAuth {
		return nil
	}
	var today []string
	if live.Credential == CredentialOAuth && live.Provider == next.Provider {
		today = live.Scopes
	}
	var added []string
	for _, s := range sortedCopy(next.Scopes) {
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
		"%s will ask for %s in every person's sign-in at %s, beyond what it asks for today, so the tokens Straza holds for %s can do more.", name, what, next.Provider, name),
		strings.Join(sortedCopy(live.Scopes), ", "), strings.Join(sortedCopy(next.Scopes), ", "))}
}

// exposureOf answers the exposure globs of app, every tool when it names
// none.
func exposureOf(app App) []string {
	if len(app.Exposure) == 0 {
		return []string{"*"}
	}
	return app.Exposure
}
