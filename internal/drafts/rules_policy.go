package drafts

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/policy"
)

// ApprovePoolViolations lists every approve.roles entry of doc that the
// approve-pool rule refuses, one line per rule and role, each naming the
// fix. It reads w.Roles. A pool may name approver roles, and straza-admin by
// name as the small shop's escape hatch. An access role must never double as
// decide authority by a coincidence of names, a Straza role other than the
// root has no business deciding agent actions, and a role that does not
// exist would be a doomed pool: nobody holds it, so every record expires.
func ApprovePoolViolations(w World, doc policy.Document) []string {
	return approvePoolViolations(w, doc, false)
}

// approvePoolViolations is ApprovePoolViolations, and for a set in a draft
// it names a third way for a pool that names no role: the draft may create
// the approver role beside the set.
func approvePoolViolations(w World, doc policy.Document, draft bool) []string {
	var out []string
	for _, r := range doc.Spec.Rules {
		if r.Mode != policy.ModeApprove || r.Approve == nil {
			continue
		}
		for _, name := range r.Approve.Roles {
			ro, ok := w.Roles[name]
			switch {
			case !ok && draft:
				out = append(out, fmt.Sprintf(
					"rule %q: approve.roles names %q, which is not a role in Straza: create it first (strazactl roles create %s --kind approver), "+
						"add a Role named %s of kind approver to this draft, or fix the name", r.ID, name, name, name))
			case !ok:
				out = append(out, fmt.Sprintf(
					"rule %q: approve.roles names %q, which is not a role in Straza: create it first (strazactl roles create %s --kind approver) or fix the name",
					r.ID, name, name))
			case name == AdminRole:
				// The root role may always be named as a decider.
			case ro.Plane == PlaneControl:
				out = append(out, fmt.Sprintf(
					"rule %q: approve.roles names %q (straza role): only approver roles or straza-admin may decide. Create one (strazactl roles create <name> --kind approver), assign it in your identity manager, then name it here",
					r.ID, name))
			case ro.Kind != RoleKindApprover:
				out = append(out, fmt.Sprintf(
					"rule %q: approve.roles names %q (%s role): only approver roles or straza-admin may decide. Create one (strazactl roles create <name> --kind approver), assign it in your identity manager, then name it here",
					r.ID, name, ro.Kind))
			}
		}
	}
	return out
}

// MatchRoleViolations lists every match.roles entry of doc that the
// match.roles rule refuses, one line per role, each naming the fix. It reads
// w.Roles. A selector may name only application roles, because they carry
// the tools and a session holds the closure of its roles, so naming the
// application role covers every path to its tools. A set naming a business
// role governs one grant path, approver roles grant no tools, and Straza
// roles never match sessions. A name no role has stays legal, unlike in
// approve.roles: a selector matches nobody until the role exists.
func MatchRoleViolations(w World, doc policy.Document) []string {
	var out []string
	for _, name := range doc.Spec.Match.Roles {
		ro, ok := w.Roles[name]
		if !ok {
			continue
		}
		switch {
		case ro.Plane == PlaneControl:
			out = append(out, fmt.Sprintf(
				"match.roles names %q (straza role): a Straza role governs Straza itself and never matches sessions",
				name))
		case ro.Kind == RoleKindApprover:
			out = append(out, fmt.Sprintf(
				"match.roles names %q (approver role): approver roles carry no tools and never match sessions; name them in approve.roles",
				name))
		case ro.Kind == RoleKindBusiness:
			out = append(out, fmt.Sprintf(
				"match.roles names %q (business role): policies match the application roles that carry the tools (a session holds every role its roles compose, so those cover every holder). Name the application roles it composes instead",
				name))
		}
	}
	return out
}

// NamesRoles reports whether doc names a role that ApprovePoolViolations or
// MatchRoleViolations looks up: an approve.roles entry of an approve rule,
// or a match.roles entry. When it does not, neither rule reads w.Roles.
func NamesRoles(doc policy.Document) bool {
	if len(doc.Spec.Match.Roles) > 0 {
		return true
	}
	for _, r := range doc.Spec.Rules {
		if r.Mode == policy.ModeApprove && r.Approve != nil && len(r.Approve.Roles) > 0 {
			return true
		}
	}
	return false
}

// ObligationViolations lists every rule of doc that carries an obligations
// list, one line per rule, each naming the fix. The redact and notify
// obligations never ran in any lane, so a set that carries them is refused
// with the two replacements: capture.mode redact on the set, and
// approve.notify on the rule.
func ObligationViolations(doc policy.Document) []string {
	var out []string
	for i, r := range doc.Spec.Rules {
		if len(r.Obligations) == 0 {
			continue
		}
		out = append(out, fmt.Sprintf(
			"rules[%d] (%s): obligations are not supported and never ran. Remove the obligations list. To keep recorded content out of the transcript, set capture.mode: redact on the set. To tell people about a call waiting on a hold, set approve.notify on the rule.",
			i, r.ID))
	}
	return out
}

// setKeys is what KeyViolations reads of a PolicySet: the node of each key
// it judges, zero for a key the text leaves out, with the names beside them.
type setKeys struct {
	Metadata struct {
		Name string
	}
	Spec struct {
		Priority yaml.Node
		Match    struct {
			Roles    yaml.Node
			Users    yaml.Node
			Identity yaml.Node
		}
		Rules []struct {
			ID      string
			Tools   yaml.Node
			Apps    yaml.Node
			Approve struct {
				TimeoutSeconds   yaml.Node `yaml:"timeoutSeconds"`
				RetryTTLSeconds  yaml.Node `yaml:"retryTTLSeconds"`
				TicketTTLSeconds yaml.Node `yaml:"ticketTTLSeconds"`
				GrantTTLSeconds  yaml.Node `yaml:"grantTTLSeconds"`
			}
		}
	}
}

// KeyViolations lists every key of the PolicySets in text that the policy
// parser reads as something else than the text says, one line per key, each
// naming the set, the rule and the fix. A tools or apps key that is there
// and names nothing, as [], as null or with every entry commented out, reads
// as no key at all, so the rule reaches every tool or every server. A
// match.roles or match.users key that names nobody does too, so a set whose
// match has no other limit applies to everyone. A spec.priority and a number
// of seconds under approve lose a fraction. It reads the YAML, because the
// parsed Document no longer shows either. It is a gate of new text and not
// of policy.Parse, because a live set that holds such a key must keep
// parsing, or every publish would fail. A text that does not parse is
// answered with what it does show.
func KeyViolations(text string) []string {
	return keyViolations(nil, text)
}

// keyViolations is KeyViolations over the tree r holds of text.
func keyViolations(r *Read, text string) []string {
	docs, _ := r.documents(text)
	var out []string
	for _, doc := range docs {
		var set setKeys
		// The parser has judged the text, so an error here is its own.
		_ = doc.Decode(&set)
		if got, cut, lost := fractionOf(&set.Spec.Priority); lost {
			out = append(out, fmt.Sprintf(
				"PolicySet %q: spec.priority is %s, and a priority is a whole number, so Straza would cut it to %d. Write a whole number from 0 to 1000000, for example priority: %d.",
				set.Metadata.Name, got, cut, cut))
		}
		// A match that another list still limits passes, because it does not
		// apply to everyone.
		if m := &set.Spec.Match; !names(&m.Roles) && !names(&m.Users) && !names(&m.Identity) {
			if namesNothing(&m.Roles) {
				out = append(out, fmt.Sprintf(
					"PolicySet %q: match.roles is empty, so this policy would apply to everyone. If you want that, remove match.roles. If not, name the roles, for example roles: [dev].",
					set.Metadata.Name))
			}
			if namesNothing(&m.Users) {
				out = append(out, fmt.Sprintf(
					"PolicySet %q: match.users is empty, so this policy would apply to everyone. If you want that, remove match.users. If not, name the users, for example users: [alice].",
					set.Metadata.Name))
			}
		}
		for _, r := range set.Spec.Rules {
			if namesNothing(&r.Tools) {
				out = append(out, fmt.Sprintf(
					"rule %q of PolicySet %q: the tools key names no tool, and such a rule is read as one without a tools key, which covers every tool. Name the tools in it, for example tools: [shell.exec], or remove the key if the rule is meant for every tool.",
					r.ID, set.Metadata.Name))
			}
			if namesNothing(&r.Apps) {
				out = append(out, fmt.Sprintf(
					"rule %q of PolicySet %q: the apps key names no MCP server, and such a rule is read as one without an apps key, which is not limited to any server. Name the servers in it, for example apps: [github], or remove the key if the rule is meant for every server and for local tools.",
					r.ID, set.Metadata.Name))
			}
			for _, k := range []struct {
				name string
				node *yaml.Node
			}{
				{"timeoutSeconds", &r.Approve.TimeoutSeconds}, {"retryTTLSeconds", &r.Approve.RetryTTLSeconds},
				{"ticketTTLSeconds", &r.Approve.TicketTTLSeconds}, {"grantTTLSeconds", &r.Approve.GrantTTLSeconds},
			} {
				if got, cut, lost := fractionOf(k.node); lost {
					// A window of 0 reads as the default, so it is no example.
					out = append(out, fmt.Sprintf(
						"rule %q of PolicySet %q: approve.%s is %s, and it is a whole number of seconds, so Straza would cut it to %d. Write a whole number, for example %s: %d.",
						r.ID, set.Metadata.Name, k.name, got, cut, k.name, max(cut, 1)))
				}
			}
		}
	}
	return out
}

// names reports whether n is a key that is there and names something.
func names(n *yaml.Node) bool { return !n.IsZero() && !namesNothing(n) }

// namesNothing reports whether n is a list key that is there and holds no
// entry: an empty list or a null. The zero node is a key left out.
func namesNothing(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n.Kind == yaml.SequenceNode && len(n.Content) == 0 || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// fractionOf answers the number n holds and the whole number yaml.v3 cuts
// it to, and whether that cut loses a fraction.
func fractionOf(n *yaml.Node) (got string, cut int64, lost bool) {
	var f float64
	if n.IsZero() || n.Decode(&f) != nil || f == math.Trunc(f) || math.IsNaN(f) {
		return "", 0, false
	}
	return strconv.FormatFloat(f, 'g', -1, 64), int64(f), true
}

// ByNameViolations lists every rule of doc that names harness tools in a
// way spec/policyset revision 26 refuses, one line per finding, each naming
// the fix. Such a rule lists other in tools and sets toolNames, and it
// governs exactly the tools it names, so it lists only other, carries no
// other matcher and takes whole names. An allow of a name that tools
// classifies is refused, because it would skip the rules of that kind, unless
// live, the published version of the set or the zero Document, already
// allowed that name by name: a set keeps its rules after a release classifies
// one of their tools. tools is read only for a set with a by-name rule, and a
// table it cannot answer refuses the set, so the gate fails closed.
func ByNameViolations(doc policy.Document, live policy.Document, tools func() (map[string]string, error)) []string {
	if !slices.ContainsFunc(doc.Spec.Rules, policy.Rule.NamesHarnessTools) {
		return nil
	}
	classified, err := map[string]string(nil), errors.New("no table was handed in")
	if tools != nil {
		classified, err = tools()
	}
	if err != nil {
		return []string{fmt.Sprintf("the set names harness tools, and Straza could not read its built-in tool mappings to check them (%v). "+
			"Nothing was published. Read the strazad log, because the mappings are built into strazad.", err)}
	}
	kept := map[string]bool{}
	for _, r := range live.Spec.Rules {
		if r.NamesHarnessTools() {
			for _, n := range r.ToolNames.Allow {
				kept[n] = true
			}
		}
	}
	var out []string
	for _, r := range doc.Spec.Rules {
		if !r.NamesHarnessTools() {
			continue
		}
		if len(r.Tools) > 1 {
			out = append(out, fmt.Sprintf(
				"rule %q: a rule that names harness tools in toolNames lists only other in tools, because the names pick the tools. Move the other tool kinds to a rule of their own.",
				r.ID))
		}
		if blocks := otherMatchers(r); len(blocks) > 0 {
			out = append(out, fmt.Sprintf(
				"rule %q: a rule that names harness tools takes no %s block, because it governs exactly the tools it names. Move that block to a rule of its own.",
				r.ID, strings.Join(blocks, " or ")))
		}
		var patterns []string
		for _, n := range append(slices.Clone(r.ToolNames.Allow), r.ToolNames.Deny...) {
			if strings.HasPrefix(n, "re:") || strings.ContainsAny(n, "*?") {
				patterns = append(patterns, strconv.Quote(n))
			}
		}
		if len(patterns) > 0 {
			verb := "is a pattern"
			if len(patterns) > 1 {
				verb = "are patterns"
			}
			out = append(out, fmt.Sprintf(
				"rule %q: toolNames on the other tool takes exact tool names only, and %s %s. Straza compares these names whole, so a pattern matches no tool. Write each name in full, for example SubagentHandback.",
				r.ID, strings.Join(patterns, ", "), verb))
		}
		for _, n := range r.ToolNames.Allow {
			if kind, ok := classified[n]; ok && !kept[n] {
				out = append(out, fmt.Sprintf(
					"rule %q: toolNames.allow names %s, which Straza already classifies as %s. Allow it with a %s rule, so the rules for that kind keep governing it. A straza client that still reports the tool as unclassified is too old to know it, so upgrade that client.",
					r.ID, n, kind, kind))
			}
		}
	}
	return out
}

// otherMatchers names the matcher blocks of r beside toolNames.
func otherMatchers(r policy.Rule) []string {
	var out []string
	if len(r.Apps) > 0 {
		out = append(out, "apps")
	}
	if r.Command != nil {
		out = append(out, "command")
	}
	if r.Paths != nil {
		out = append(out, "paths")
	}
	if r.Interpreters != nil {
		out = append(out, "interpreters")
	}
	return out
}
