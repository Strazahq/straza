package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// serverAdminRuntimeRefusal answers the sentence that refuses a server
// admin's change when it touches the runtime. A command or oci runtime is a
// process on the gateway host, and a remote server's address is where the
// server's credentials and every caller's token are sent, so only an area
// grant may choose either. Every path under straza.runtime is refused: a
// place of hidden, the paths hiddenWrites answers, with the hidden value
// sentence whether the value written there matches the stored one or not,
// the address block of a remote server with the address sentence, the
// block of a rest server with the rest sentence, and anything else, the kind
// first of all, with the runtime sentence. A change of straza.exposure.views
// is refused with the views sentence, because it decides whether the
// server's own HTML is shown to people. A change of
// straza.git.url or straza.git.upstream, a git block that appears or goes
// included, is refused with the git sentence, because agents' git requests
// and pushes go there. straza.git.ops stays the server admin's.
func serverAdminRuntimeRefusal(prev store.App, mf manager.Manifest, hidden []string) (string, error) {
	if len(hidden) > 0 {
		return "writing a value at " + hidden[0] + " needs the scope apps:write or the role " + MCPAdminRole +
			", because Straza hides the value stored there, and whether a value written there matches it must not show. " +
			"Leave the mask that strazactl apps export prints at that place to keep the stored value, or ask a holder of " + MCPAdminRole + " to make that change.", nil
	}
	next, err := mf.JSON()
	if err != nil {
		return "", err
	}
	changed, err := manager.ChangedPaths([]byte(prev.Manifest), []byte(next))
	if err != nil {
		return "", err
	}
	address, rest, git, views := false, false, false, false
	for _, path := range changed {
		if path == "straza.exposure.views" {
			views = true
			continue
		}
		if path == "straza.git.url" || path == "straza.git.upstream" {
			git = true
			continue
		}
		if !strings.HasPrefix(path, "straza.runtime") {
			continue
		}
		if prev.RuntimeKind == manager.RuntimeRemote && strings.HasPrefix(path, "straza.runtime.remote.") {
			address = true
			continue
		}
		if prev.RuntimeKind == manager.RuntimeRest && strings.HasPrefix(path, "straza.runtime.rest.") {
			rest = true
			continue
		}
		return "changing a server's runtime needs the scope apps:write or the role " + MCPAdminRole +
			", because a command or oci runtime is a process on the gateway host. Ask a holder of " + MCPAdminRole + " to make that change.", nil
	}
	if address {
		return "changing a server's address needs the scope apps:write or the role " + MCPAdminRole +
			", because the server's credentials and every caller's token are sent to that address. Ask a holder of " + MCPAdminRole + " to make that change.", nil
	}
	if rest {
		return "changing the address or the tools of a REST API server needs the scope apps:write or the role " + MCPAdminRole +
			", because the server's credential and every caller's token are sent to that address, and every tool is a request Straza makes with one of them. Ask a holder of " + MCPAdminRole + " to make that change.", nil
	}
	if git {
		return "changing straza.git.url or straza.git.upstream of a server needs the scope apps:write or the role " + MCPAdminRole +
			", because these two fields decide where every agent machine sends its git requests and pushes. Ask a holder of " + MCPAdminRole + " to make that change.", nil
	}
	if views {
		return "changing straza.exposure.views of a server needs the scope apps:write or the role " + MCPAdminRole +
			", because with views on, chat apps show the server's own HTML pages to the people who use it. Ask a holder of " + MCPAdminRole + " to make that change.", nil
	}
	return "", nil
}

// serverAdminAgentTokensRefusal answers the sentence that refuses a server
// admin's change when it switches the server to credential.agents
// client_credentials, or changes the provider of a server that uses it. From
// then on every agent that calls the server gets a token of its own at the
// provider with no step of consent, and the token goes to the server's
// address, so only an area grant may opt a server in.
func serverAdminAgentTokensRefusal(prev store.App, mf manager.Manifest) (string, error) {
	if mf.AgentsSource() != manager.AgentsClientCredentials {
		return "", nil
	}
	was, err := manager.FromJSON(prev.Manifest)
	if err != nil {
		return "", err
	}
	if was.AgentsSource() == manager.AgentsClientCredentials && was.Straza.Credential.OAuth != nil && mf.Straza.Credential.OAuth != nil &&
		was.Straza.Credential.OAuth.Provider == mf.Straza.Credential.OAuth.Provider {
		return "", nil
	}
	return "setting credential.agents to client_credentials, or changing the provider of a server that uses it, needs the scope apps:write or the role " + MCPAdminRole +
		", because every agent that calls the server then gets a token of its own at the provider and the token is sent to the server's address. Ask a holder of " + MCPAdminRole + " to make that change.", nil
}

// serverAdminServiceTokenRefusal answers the sentence that refuses a server
// admin's change when the stored or the new credential kind is
// service_token and the kind or anything under credential.serviceToken
// differs, both blocks compared in the form the store keeps, so a document
// that writes the stored block in another way, such as scopes: [] for no
// scopes, changes nothing on either route. Straza sends the server's
// secret, or an assertion signed with it, to the token address, so only an
// area grant may choose where and for which client.
func serverAdminServiceTokenRefusal(prev store.App, mf manager.Manifest) (string, error) {
	was, err := manager.FromJSON(prev.Manifest)
	if err != nil {
		return "", err
	}
	if was.CredentialKind() != manager.CredentialServiceToken && mf.CredentialKind() != manager.CredentialServiceToken {
		return "", nil
	}
	if was.CredentialKind() == mf.CredentialKind() {
		a, errA := json.Marshal(was.Straza.Credential.ServiceToken)
		b, errB := json.Marshal(mf.Straza.Credential.ServiceToken)
		if errA == nil && errB == nil && bytes.Equal(a, b) {
			return "", nil
		}
	}
	return "changing credential.kind to or from service_token, or a field under credential.serviceToken, needs the scope apps:write or the role " + MCPAdminRole +
		", because Straza sends the server's secret, or an assertion signed with it, to the token address. Ask a holder of " + MCPAdminRole + " to make that change.", nil
}

// hiddenWrites answers the paths under straza.runtime of doc, an App
// document, that hold a value in clear, no mask, at a place where live,
// the stored manifest, holds a value every route masks. A server admin may
// change nothing there, and comparing such a value with the stored one
// would tell a caller whether a guess of the hidden value was right, so
// the check counts every such place as a change, equal or not. The manifest
// the parser reads from doc is read as livePlaces reads live, each place
// as the routes would answer it and each value as written, so a guess the
// scan masks as it masks the stored value lands on the stored place, right
// or wrong. keptMasks reads a draft's tool by its path as written instead,
// because a mask may come back only into the same request. A document the
// parser refuses is read as it is written, and there an explicit tag, an
// anchor, an alias or a merge key under straza.runtime counts as well. A
// path under straza.runtime that the masked rendering does not hold counts
// too, whatever stands there.
func hiddenWrites(doc, live string) []string {
	kept := livePlaces(live)
	var out []string
	add := func(s scalarAt, value string) {
		if lp := kept[s.place]; !s.key && lp != nil && lp.masked != lp.plain && !maskedValue(value) && strings.HasPrefix(s.path, "straza.runtime.") {
			out = append(out, s.path)
		}
	}
	mf, err := manager.Parse([]byte(doc))
	var stored string
	var plain []byte
	if err == nil {
		if stored, err = mf.JSON(); err == nil {
			plain, err = mf.YAML()
		}
	}
	if err != nil {
		root := parsed(doc)
		for _, s := range scalarsOf(root, "", "", "") {
			add(s, s.node.Value)
		}
		if at := markedRuntime(root, ""); at != "" {
			out = append(out, at)
		}
		return out
	}
	values := map[string]string{}
	for _, s := range scalarsOf(parsed(string(plain)), "", "", "") {
		if !s.key {
			values[s.path] = s.node.Value
		}
	}
	for _, s := range scalarsOf(parsed(maskedManifest(stored)), "", "", "") {
		// A key shares its entry's path, so only a value's own scalar
		// reads the path.
		if value, ok := values[s.path]; ok && !s.key {
			add(s, value)
			delete(values, s.path)
		}
	}
	// The masked rendering holds every path of the plain one, and only
	// adds defaults. When the scan cannot place a text it answers the mark
	// alone, the renderings stop lining up, and a path under straza.runtime
	// that was not read above could hold a guess, so it counts.
	var unread []string
	for path := range values {
		if strings.HasPrefix(path, "straza.runtime.") {
			unread = append(unread, path)
		}
	}
	slices.Sort(unread)
	return append(out, unread...)
}

// markedRuntime answers the path of the first node of the document under
// n, found at path, that stands under straza.runtime and carries an
// explicit tag, an anchor, an alias or a merge key, or "". A key is read
// as the parser reads it, so a key spelled through a tag names its place.
func markedRuntime(n *yaml.Node, path string) string {
	under := path == "straza.runtime" || strings.HasPrefix(path, "straza.runtime.") || strings.HasPrefix(path, "straza.runtime[")
	if under && (n.Style&yaml.TaggedStyle != 0 || n.Anchor != "" || n.Kind == yaml.AliasNode || n.Tag == "!!merge") {
		return path
	}
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for i, c := range n.Content {
			at := path
			if n.Kind == yaml.SequenceNode {
				at = fmt.Sprintf("%s[%d]", path, i)
			}
			if p := markedRuntime(c, at); p != "" {
				return p
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			_ = n.Content[i].Decode(&key)
			if path != "" {
				key = path + "." + key
			}
			if p := markedRuntime(n.Content[i], key); p != "" {
				return p
			}
			if p := markedRuntime(n.Content[i+1], key); p != "" {
				return p
			}
		}
	}
	return ""
}
