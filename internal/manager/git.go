package manager

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/redact"
)

// Git ops a git block maps to tools.
const (
	GitOpFetch = "fetch"
	GitOpPush  = "push"
)

// GitSpec is the straza.git block: the resource server's public base URL, the git
// host it serves, and the tools its two ops map to.
type GitSpec struct {
	URL      string `yaml:"url" json:"url"`
	Upstream string `yaml:"upstream" json:"upstream"`
	Ops      GitOps `yaml:"ops" json:"ops"`
}

// GitOps maps the fetch and push ops to tool names.
type GitOps struct {
	Fetch string `yaml:"fetch,omitempty" json:"fetch,omitempty"`
	Push  string `yaml:"push,omitempty" json:"push,omitempty"`
}

// UnmarshalYAML reads the ops mapping and refuses a key other than fetch
// and push, a key given twice, and a value that is not a non-empty string,
// so a key that is present always names a tool, as the schema requires.
func (o *GitOps) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: git.ops must be a mapping of fetch and push to tool names, such as {fetch: git_fetch, push: git_push}", n.Line)
	}
	var out GitOps
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, v := n.Content[i], n.Content[i+1]
		var slot *string
		switch key.Value {
		case GitOpFetch:
			slot = &out.Fetch
		case GitOpPush:
			slot = &out.Push
		default:
			return fmt.Errorf("line %d: git.ops maps only fetch and push, so the key %q has no meaning. Remove it, or name the op fetch or push", key.Line, key.Value)
		}
		if seen[key.Value] {
			return fmt.Errorf("line %d: git.ops names %q twice. Keep one entry for it", key.Line, key.Value)
		}
		seen[key.Value] = true
		if v.Kind != yaml.ScalarNode || v.Tag != "!!str" || v.Value == "" {
			return fmt.Errorf("line %d: git.ops.%s does not name a tool. Write the tool's name as the server lists it, such as %[2]s: git_%[2]s, or leave %[2]s out of ops", v.Line, key.Value)
		}
		*slot = v.Value
	}
	*o = out
	return nil
}

// Tool answers the tool op maps to, or "" when the block does not map op.
// A nil block maps nothing.
func (g *GitSpec) Tool(op string) string {
	if g == nil {
		return ""
	}
	switch op {
	case GitOpFetch:
		return g.Ops.Fetch
	case GitOpPush:
		return g.Ops.Push
	}
	return ""
}

// validateGit checks the straza.git block against SPEC.md section 8 and
// stores the canonical form of both URLs, so the grant's aud is the URL
// byte for byte. The JSON Schema mirrors every rule but the reach of a
// mapped tool, since a schema cannot tie a value of ops to a key of
// objects.tools. A manifest without the block passes untouched.
func validateGit(m *Manifest, fail func(string, ...any)) {
	g := m.Straza.Git
	if g == nil {
		return
	}
	if u, err := canonicalGitURL("git.url", "the resource server's public base URL, such as https://ghapp.example.com", g.URL); err != nil {
		fail("%v", err)
	} else {
		g.URL = u
	}
	if u, err := canonicalGitURL("git.upstream", "the git host's base URL, such as https://github.com", g.Upstream); err != nil {
		fail("%v", err)
	} else {
		g.Upstream = u
	}
	if g.Ops.Fetch == "" && g.Ops.Push == "" {
		fail("git.ops maps neither fetch nor push, so Straza has no tool to decide a git grant with. Map fetch, push or both to the server's tools, such as fetch: git_fetch and push: git_push")
	}
	o := m.Straza.Objects
	if o == nil {
		fail("the git block needs an objects block beside it, because each git grant names one repo from the server's object list. Add objects with the object type, the listing tool and {argument: <name>} for each tool under git.ops")
	}
	for _, op := range []string{GitOpFetch, GitOpPush} {
		tool := g.Tool(op)
		switch {
		case tool == "":
		case !mcpToolNameRe.MatchString(tool):
			fail("git.ops.%s names %q, which is not a valid MCP tool name. Write the tool's name as the server lists it: 1 to 128 letters, digits, underscores, hyphens or dots", op, tool)
		case o == nil:
		default:
			gitToolPin(op, tool, o, fail)
		}
	}
}

// gitToolPin refuses a mapped tool whose pin is not an argument: a grant
// names exactly one object, and the object gate, the approval and its card
// read that object from the argument the pin names.
func gitToolPin(op, tool string, o *ObjectsSpec, fail func(string, ...any)) {
	r, pinned := o.Tools[tool]
	switch {
	case !pinned:
		fail("git.ops.%s names %s, which objects.tools does not pin, so it reaches every %s. A git grant names one %[3]s, so pin %[2]s under objects.tools to {argument: <name>} with the argument that carries the %[3]s", op, tool, o.Type)
	case r.Reach != ReachArgument:
		fail("git.ops.%s names %s, which objects.tools pins to the reach %s. A git grant names one %s, so pin %[2]s to {argument: <name>} with the argument that carries the %[4]s", op, tool, reachWords(r), o.Type)
	}
}

// canonicalGitURL answers the canonical form of a git block URL. field names
// the key and what says what the key holds.
func canonicalGitURL(field, what, raw string) (string, error) {
	return canonicalURL(urlWords{field: field, what: what, crosses: "git grants and repo data",
		userWhy: "Straza signs each git grant itself and a manifest must hold no secret",
		pathWhy: "Straza adds the paths git needs to this base URL"}, raw)
}

// urlWords are the words of the refusals of one URL key: the key, what it
// holds, what would cross the network over plain http, why a user name is
// refused, and why a query or a fragment is.
type urlWords struct{ field, what, crosses, userWhy, pathWhy string }

// canonicalURL answers the canonical form of a base URL: the scheme and
// host in lower case, no port when it is the scheme's default, and no
// trailing slash. It refuses a URL that is not absolute, a scheme other than
// https, http on a host that is not loopback, userinfo, a query and a
// fragment, in the words w. A refusal quotes the URL redacted or not at
// all, because a URL can carry a secret.
func canonicalURL(w urlWords, raw string) (string, error) {
	field, what := w.field, w.what
	if raw == "" {
		return "", fmt.Errorf("%s is empty. Write %s", field, what)
	}
	shown := redact.URL(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" {
		return "", fmt.Errorf("%s %q is not an absolute URL. Write %s", field, shown, what)
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	switch {
	case scheme == "https":
	case scheme == "http" && !loopbackHost(host):
		return "", fmt.Errorf("%s %q uses http on %s, which is not this machine, so %s would cross the network unencrypted. Write an https URL, or keep http for a loopback host such as localhost or 127.0.0.1", field, shown, host, w.crosses)
	case scheme != "http":
		return "", fmt.Errorf("%s %q uses the scheme %s. Write %s", field, shown, scheme, what)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s carries a user name or password before the host. Remove it, because %s. Write %s", field, w.userWhy, what)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("%s carries a query. Remove the part from the question mark on, because %s", field, w.pathWhy)
	}
	if strings.Contains(raw, "#") {
		return "", fmt.Errorf("%s carries a fragment. Remove the part from the # on, because %s", field, w.pathWhy)
	}
	port := u.Port()
	if scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// restURL answers the canonical form of a URL of a rest runtime of at most
// 2,048 characters whose host holds no %. With keepPath the path stays as
// written, a trailing slash included, and only the scheme, host and port
// take the canonical form.
func restURL(w urlWords, raw string, keepPath bool) (string, error) {
	if n := utf8.RuneCountInString(raw); n > maxRestURL {
		return "", fmt.Errorf("%s is %d characters long, and the limit is 2,048. Write %s", w.field, n, w.what)
	}
	u, err := canonicalURL(w, raw)
	if err != nil {
		return "", err
	}
	// canonicalURL took raw, so it is scheme://host and a path.
	host, path, slash := strings.Cut(raw[strings.Index(raw, "//")+2:], "/")
	if strings.Contains(host, "%") {
		return "", fmt.Errorf("%s %q has a %% in its host, which no host name holds. Write %s", w.field, redact.URL(raw), w.what)
	}
	if !keepPath || !slash {
		return u, nil
	}
	if ch := pathFault(path); ch != "" {
		return "", fmt.Errorf("%s %q holds %q in its path, which a URL path cannot carry as it is. Percent-encode it, such as %%20 for a space", w.field, redact.URL(raw), ch)
	}
	origin, err := canonicalURL(w, raw[:len(raw)-len(path)-1])
	return origin + "/" + path, err
}

// loopbackHost reports whether a lower-case host names this machine only:
// localhost, ::1 or a dotted IPv4 address in 127.0.0.0/8. Other IPv6 forms
// of a loopback address do not count, so the schema's pattern can say the
// same rule.
func loopbackHost(host string) bool {
	if host == "localhost" || host == "::1" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && !strings.Contains(host, ":") && ip.IsLoopback()
}
