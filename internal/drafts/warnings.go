package drafts

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
)

// The codes of the warnings: what will not work yet, what a change takes
// away, and what a heuristic suspects.
const (
	codeMatchUnknown    = "ready.match-unknown"
	codeRuleNothing     = "ready.rule-names-nothing"
	codePoolEmpty       = "ready.pool-empty"
	codeDeciderDevice   = "ready.decider-device"
	codeNoPush          = "ready.no-push"
	codeHoldShort       = "ready.hold-short"
	codeSecretMissing   = "ready.secret-missing"
	codeSecretOtherKind = "ready.secret-other-kind"
	codeNobodyConnected = "ready.nobody-connected"
	codeToolUnknown     = "ready.tool-unknown"
	codeApproveDeny     = "ready.approve-deny"
	codeTicketArgs      = "ready.ticket-args"
	codeWindowLow       = "ready.window-low"
	codeNoDocker        = "ready.no-docker"
	codeSetName         = "ready.set-name"
	codeUndescribed     = "ready.params-undescribed"
	codeRoleLoses       = "narrow.role-loses"
	codeSetOrphaned     = "narrow.set-orphaned"
	codeDestructive     = "heuristic.destructive"
	codeRegistryAddress = "heuristic.registry-address"
	codeRevertLossy     = "revert.lossy"
	codeFileLinked      = "server.file-linked"
)

// holdShortSeconds is the hold below which a person who is not watching
// the console rarely answers in time when no push lane tells them, and
// defaultHoldSeconds the hold a rule gets when it names none, as the
// policy engine fills it in.
const (
	holdShortSeconds   = 300
	defaultHoldSeconds = 90
)

// lowWindows are the approval windows ready.window-low reads, each with the
// value below which a window sits at the low end of its range.
var lowWindows = []struct {
	field string
	value func(*policy.ApproveSpec) int
	below int
}{
	{"approve.timeoutSeconds", func(a *policy.ApproveSpec) int { return a.TimeoutSeconds }, 30},
	{"approve.retryTTLSeconds", func(a *policy.ApproveSpec) int { return a.RetryTTLSeconds }, 10},
	{"approve.ticketTTLSeconds", func(a *policy.ApproveSpec) int { return a.TicketTTLSeconds }, 3600},
	{"approve.grantTTLSeconds", func(a *policy.ApproveSpec) int { return a.GrantTTLSeconds }, 300},
}

// destructiveVerbs are the words of a tool name that say the tool destroys
// something, each with the verb heuristic.destructive says it with.
var destructiveVerbs = map[string]string{"delete": "deletes", "remove": "removes", "drop": "drops", "destroy": "destroys",
	"purge": "purges", "wipe": "wipes", "revoke": "revokes"}

// volatileWords are the words of a tool name that suggest its arguments may
// carry new content on every call, which ready.ticket-args reads.
var volatileWords = map[string]bool{"append": true, "comment": true, "create": true, "execute": true, "post": true, "push": true,
	"query": true, "run": true, "search": true, "send": true, "upload": true, "write": true}

// warning is a warning finding, its texts spelled with visible.
func warning(code, object, sentence, fix string) Finding {
	return Finding{Code: code, Class: ClassWarning, Object: visible(object), Sentence: visible(sentence), Fix: visible(fix)}
}

// warnings answers the warnings of step 7: the readiness of the sets,
// servers and roles the draft writes, what its removals take away, the
// warnings of who gains, and scanned, the secret scan's warnings.
func (c *check) warnings(rows []gainRow, scanned []Finding) []Finding {
	var out []Finding
	changed := c.changedSets()
	for _, name := range sortedKeys(c.docsA) {
		out = append(out, c.setWarnings(name, changed[name])...)
	}
	for _, it := range c.d.Items {
		out = append(out, c.itemWarnings(it)...)
	}
	out = append(out, c.lossy()...)
	for _, f := range scanned {
		if f.Class == ClassWarning {
			out = append(out, f)
		}
	}
	return dedupe(append(out, c.gainWarnings(rows)...))
}

// setWarnings answers the warnings of the set name after the draft: a rule
// that names a server the draft removes, and when the draft writes the set,
// every readiness line of its match and rules and the server's advisories.
func (c *check) setWarnings(name string, written bool) []Finding {
	a, object := c.docsA[name], "PolicySet/"+name
	var out []Finding
	for _, rule := range a.Spec.Rules {
		for _, s := range rule.Apps {
			_, live := c.w.Apps[s]
			if _, ok := c.after.Apps[s]; !ok && s != nativeApp && (written || live) {
				f := ruleNamed(warning(codeRuleNothing, object, fmt.Sprintf(
					"Rule %s of %s names %s, which is not a registered server. It matches only an MCP server that a person's own harness runs under that name.",
					rule.ID, name, s), "If you meant a registered server, fix the name."), rule, s)
				if !written {
					// The tool names of a live set the draft does not write
					// are in no word of the line, so they stay out of it.
					f.Tools = nil
				}
				out = append(out, f)
			}
		}
	}
	if !written {
		return out
	}
	if roles := a.Spec.Match.Roles; len(roles) > 0 && !slices.ContainsFunc(roles, func(r string) bool { _, ok := c.after.Roles[r]; return ok }) {
		for _, r := range roles {
			out = append(out, warning(codeMatchUnknown, object, fmt.Sprintf("%s applies to %s, which is not a role in Straza, so it matches nobody.", name, r),
				"Fix the name, or create the role in this draft."))
		}
	}
	for _, rule := range a.Spec.Rules {
		out = append(out, c.ruleWarnings(name, a, rule)...)
	}
	if m := a.Spec.Match; len(m.Roles) == 1 && len(m.Users) == 0 && m.Identity == nil && c.after.Roles[m.Roles[0]].Kind == RoleKindApplication && name != m.Roles[0]+"-access" {
		out = append(out, warning(codeSetName, object, fmt.Sprintf("%s gates %s and is not named %s-access, so the console's role editor will not read it back.", name, m.Roles[0], m.Roles[0]),
			fmt.Sprintf("Rename it to %s-access.", m.Roles[0])))
	}
	advisories := c.in.Advisories
	if advisories == nil {
		advisories = policy.Advisories
	}
	for _, adv := range advisories(a) {
		out = append(out, warning("advisory."+adv.Code, object, adv.Text, ""))
	}
	return out
}

// ruleWarnings answers the readiness lines of one rule of a set the draft
// writes: names nothing offers, a pool nobody can decide, a hold nobody
// learns of in time, and a gate that never holds or never lets its
// approval be used.
func (c *check) ruleWarnings(name string, doc policy.Document, rule policy.Rule) []Finding {
	object := "PolicySet/" + name
	var out []Finding
	if len(rule.Apps) == 1 && rule.ToolNames != nil {
		s := rule.Apps[0]
		offered, known := c.after.Apps[s].Offered, c.after.Apps[s].Offered != nil
		if s == nativeApp {
			offered, known = nativeTools, true
		}
		for _, t := range append(slices.Clone(rule.ToolNames.Allow), rule.ToolNames.Deny...) {
			if known && !strings.Contains(t, "*") && !strings.HasPrefix(t, "re:") && !slices.Contains(offered, t) {
				out = append(out, ruleNamed(warning(codeRuleNothing, object, fmt.Sprintf("Rule %s of %s names %s on %s, which the server does not offer.", rule.ID, name, t, s), "Fix the name."), rule, s))
			}
		}
	}
	if rule.Mode != policy.ModeApprove && rule.Mode != policy.ModeConfirm {
		return out
	}
	a := rule.Approve
	if a == nil {
		a = &policy.ApproveSpec{}
	}
	if rule.Effect == policy.EffectDeny {
		out = append(out, warning(codeApproveDeny, object, fmt.Sprintf("Rule %s of %s sets mode %s with effect deny, so its calls are denied and never held.", rule.ID, name, rule.Mode),
			fmt.Sprintf("Drop effect: deny, or drop the %s mode.", rule.Mode)))
	}
	out = append(out, c.poolWarnings(name, doc, rule, a)...)
	if !c.w.Push && !c.w.Slack {
		out = append(out, warning(codeNoPush, object, fmt.Sprintf("Neither a push lane nor Slack is configured, so the requests of rule %s of %s show only on the console.", rule.ID, name),
			"Configure approval.push or approval.channels.slack, or keep someone watching Approvals."))
		if timeout := cmp.Or(a.TimeoutSeconds, defaultHoldSeconds); a.Class != policy.ClassTicket && timeout < holdShortSeconds {
			out = append(out, warning(codeHoldShort, object, fmt.Sprintf("Rule %s of %s holds a call for %s, which is short for a person who is not watching the console.", rule.ID, name, duration(timeout)),
				"Lengthen approve.timeoutSeconds, or configure a push lane or Slack."))
		}
	}
	if a.Class == policy.ClassTicket && a.Binding != policy.ApproveBindingTool && rule.ToolNames != nil {
		for _, t := range rule.ToolNames.Allow {
			if slices.ContainsFunc(nameWords(t), func(w string) bool { return volatileWords[w] }) {
				out = append(out, warning(codeTicketArgs, object, fmt.Sprintf(
					"Rule %s of %s binds a ticket to the exact arguments of %s, so an approval is used only by a later call with the same arguments.", rule.ID, name, t),
					fmt.Sprintf("If the arguments of %s change on every call, set approve.binding: tool, which lets one approval cover any arguments of %s.", t, t)))
			}
		}
	}
	for _, lw := range lowWindows {
		if v := lw.value(a); v > 0 && v < lw.below {
			out = append(out, warning(codeWindowLow, object, fmt.Sprintf("Rule %s of %s sets %s to %s, the low end of its range.", rule.ID, name, lw.field, strconv.Itoa(v)),
				"Raise it."))
		}
	}
	return out
}

// poolWarnings answers who cannot decide the requests of a gate: an
// approver pool no person holds, and people who decide their own requests
// with no enrolled phone or browser.
func (c *check) poolWarnings(name string, doc policy.Document, rule policy.Rule, a *policy.ApproveSpec) []Finding {
	object := "PolicySet/" + name
	var out []Finding
	sponsor := slices.Contains(a.Deciders, policy.DeciderSponsor) || (len(a.Roles) == 0 && len(a.Deciders) == 0 && !a.SelfApproval)
	if rule.Mode == policy.ModeApprove && len(a.Roles) > 0 && !sponsor && !a.SelfApproval {
		people := slices.ContainsFunc(a.Roles, func(r string) bool {
			return slices.ContainsFunc(c.hA.byRole[r], func(u string) bool { return !c.hA.users[u].Agent })
		})
		for _, r := range a.Roles {
			if !people {
				out = append(out, warning(codePoolEmpty, object, fmt.Sprintf("No person who could decide rule %s of %s holds %s yet, so every request of that rule waits until it expires.", rule.ID, name, r),
					fmt.Sprintf("Assign %s to a person in your identity manager, or with strazactl assign %s --user <name>.", r, r)))
			}
		}
	}
	confirm := rule.Mode == policy.ModeConfirm
	if (confirm || sponsor) && c.ownDecidersWithoutDevice(doc, confirm) {
		out = append(out, warning(codeDeciderDevice, object, fmt.Sprintf(
			"The requests of rule %s of %s go to people who have no enrolled phone or browser, and the console and strazactl cannot decide a person's own request.", rule.ID, name),
			"Assign them straza-enroll-browser or straza-enroll-mobile, which let them enroll on the self-service page."))
	}
	return out
}

// ownDecidersWithoutDevice reports whether doc selects a person who decides
// their own requests and has no enrolled device: under a confirmation every
// person, and under the sponsor route a person who has no sponsor.
func (c *check) ownDecidersWithoutDevice(doc policy.Document, confirm bool) bool {
	users := sortedKeys(c.hA.users)
	if m := doc.Spec.Match; len(m.Roles) > 0 {
		users = nil
		for _, r := range m.Roles {
			users = append(users, c.hA.byRole[r]...)
		}
	}
	return slices.ContainsFunc(users, func(name string) bool {
		u := c.hA.users[name]
		return !u.Agent && u.Devices == 0 && (confirm || u.Sponsor == "") && appliesTo(doc.Spec.Match, subjectOf(u, c.hA.roles[name]))
	})
}

// itemWarnings answers the warnings of one item: the readiness of a server
// or role it writes, and the file a removed server came from.
func (c *check) itemWarnings(it Item) []Finding {
	object := it.Object()
	switch {
	case it.Kind == KindApp && it.Op == OpPut:
		return c.appWarnings(it.Name)
	case it.Kind == KindApp && it.Op == OpRemove:
		if live := c.w.Apps[it.Name]; live.File != "" {
			return []Finding{warning(codeFileLinked, object, fmt.Sprintf(
				"%s came from the file %s. Removing it here leaves the file in place, and Straza proposes the server again only when the file changes.", it.Name, live.File), "")}
		}
	case it.Kind == KindRole && it.Op == OpPut:
		return c.roleWarnings(it.Name)
	}
	return nil
}

// lossy answers revert.lossy for each object an undo re-creates: a put
// with no base in a draft that reverts another re-creates what
// that draft removed, and a server comes back without its secrets, the
// connections and a pause, and a role without its memberships and, when it
// has an access row, without the secret stored for it.
func (c *check) lossy() []Finding {
	if c.d.Reverts == "" {
		return nil
	}
	var out []Finding
	for _, it := range c.d.Items {
		if it.Op != OpPut || it.Base != "" {
			continue
		}
		switch it.Kind {
		case KindApp:
			out = append(out, warning(codeRevertLossy, it.Object(), fmt.Sprintf(
				"Undoing draft %s re-creates %s, and does not bring back its stored secrets, each person's connection or a pause.", c.d.Reverts, it.Name),
				fmt.Sprintf("After publishing, store its secrets again with strazactl apps secret set %s, and each person runs straza connect %s.", it.Name, it.Name)))
		case KindRole:
			sentence := "Undoing draft %s re-creates %s, and does not bring back its memberships."
			if c.after.Access[it.Name].Server != "" {
				// The publish that removed the role deleted any secret stored for it.
				sentence = "Undoing draft %s re-creates %s, and does not bring back its memberships or a secret stored for it."
			}
			out = append(out, warning(codeRevertLossy, it.Object(), fmt.Sprintf(sentence, c.d.Reverts, it.Name),
				fmt.Sprintf("Assign %s again in your identity manager, or with strazactl assign %s --user <name>.", it.Name, it.Name)))
		}
	}
	return out
}

// appWarnings answers the readiness of the server name after the draft
// puts it.
func (c *check) appWarnings(name string) []Finding {
	next, object := c.after.Apps[name], "App/"+name
	var out []Finding
	if (next.Credential == credentialStatic || next.Credential == credentialServiceToken) && !next.SharedSecret {
		out = append(out, warning(codeSecretMissing, object, fmt.Sprintf("%s has no secret yet. Every call fails until one is stored.", name),
			fmt.Sprintf("After publishing, run strazactl apps secret set %s.", name)))
	}
	out = append(out, otherKindWarnings(name, next, c.after.Access)...)
	switch n := next.UndescribedParams; {
	case n == 1:
		out = append(out, warning(codeUndescribed, object, fmt.Sprintf("1 parameter of %s has no description, so an agent has to guess what it takes.", name),
			"Write one line for each, or publish as it is."))
	case n > 1:
		out = append(out, warning(codeUndescribed, object, fmt.Sprintf("%d parameters of %s have no description, so an agent has to guess what they take.", n, name),
			"Write one line for each, or publish as it is."))
	}
	out = append(out, c.unconnected(name)...)
	if next.Runtime == runtimeOCI && !c.w.DockerOnPath {
		out = append(out, warning(codeNoDocker, object, fmt.Sprintf("%s runs as a container and this host has no docker, so it will not start.", name),
			"Install docker on the Straza host, or run the server remotely."))
	}
	if next.Runtime == runtimeRemote && next.RegistryURL != "" && strings.TrimSuffix(next.RegistryURL, "/") != strings.TrimSuffix(next.URL, "/") {
		out = append(out, warning(codeRegistryAddress, object, fmt.Sprintf("The address of %s differs from its registry record.", name),
			"Check which address the server's publisher gives."))
	}
	return append(out, unoffered(object, "The exposure of "+name, name, next.Exposure, next.Offered)...)
}

// otherKindWarnings answers ready.secret-other-kind for each stored row of
// the server name, its own and then each role's by name, that was stored
// for the other credential kind than next reads, since no call reads it.
// A role's row counts only while the role's row in access names the
// server, because no call there reads the row of a role that reaches no
// tool of it, and the secret route refuses to store that row again. On a
// server that signs its own token no role's row counts, because its calls
// read the server's own alone. On a caller kind only an agent that falls
// back to the row is refused, because a person runs on their own credential.
func otherKindWarnings(name string, next App, access map[string]Access) []Finding {
	reads, object := readsKind(next), "App/"+name
	other := func(kind string) bool { return reads != "" && kind != "" && kind != reads }
	shared := "%[1]s's stored secret was saved for the other credential type. Every call fails until it is stored again."
	role := "The secret stored for the role %[2]s of %[1]s was saved for the other credential type. Calls that %[2]s lets through fail until it is stored again."
	if next.Credential == CredentialOAuth || next.Credential == CredentialToken {
		shared = "%[1]s's shared secret was saved for the other credential type. An agent that falls back to it is refused until it is stored again."
		role = "The secret stored for the role %[2]s of %[1]s was saved for the other credential type. An agent that falls back to it on a call that %[2]s lets through is refused until it is stored again."
	}
	var out []Finding
	if other(next.SharedSecretKind) {
		out = append(out, warning(codeSecretOtherKind, object, fmt.Sprintf(shared, name),
			fmt.Sprintf("After publishing, run strazactl apps secret set %s.", name)))
	}
	if next.signsItself() {
		return out
	}
	for _, r := range sortedKeys(next.RoleSecretKinds) {
		if other(next.RoleSecretKinds[r]) && access[r].Server == name {
			out = append(out, warning(codeSecretOtherKind, object, fmt.Sprintf(role, name, r),
				fmt.Sprintf("After publishing, run strazactl apps secret set %s --role %s.", name, r)))
		}
	}
	return out
}

// readsKind answers the kind of stored row the calls of app read:
// service_token for its own token, static where the secret itself is sent,
// and "" where no stored row is read.
func readsKind(app App) string {
	switch {
	case app.Credential == credentialServiceToken:
		return credentialServiceToken
	case sendsSecret(app):
		return credentialStatic
	}
	return ""
}

// roleWarnings answers the readiness of the role name after the draft puts
// it: tools its row names that its server does not offer, and a server of
// callers' own credentials nobody has connected to.
func (c *check) roleWarnings(name string) []Finding {
	acc, ok := c.after.Access[name]
	if !ok || acc.Server == "" {
		return nil
	}
	out := unoffered("Role/"+name, name, acc.Server, acc.Tools, c.after.Apps[acc.Server].Offered)
	return append(out, c.unconnected(acc.Server)...)
}

// unconnected is ready.nobody-connected for the server name when it runs
// on each caller's own credential and nobody has connected.
func (c *check) unconnected(name string) []Finding {
	app := c.after.Apps[name]
	what := map[string]string{CredentialToken: "token", CredentialOAuth: "sign-in"}[app.Credential]
	if what == "" || app.UserCredentials > 0 {
		return nil
	}
	return []Finding{warning(codeNobodyConnected, "App/"+name, fmt.Sprintf("%s runs on each caller's own %s, and nobody who holds its roles has connected yet.", name, what),
		fmt.Sprintf("Each person runs straza connect %s after publishing.", name))}
}

// unoffered answers ready.tool-unknown for each tool of names, written as
// a literal name, that the server does not offer, when its list was read.
// who begins the sentence, a role or the exposure of a server.
func unoffered(object, who, server string, names, offered []string) []Finding {
	var out []Finding
	for _, t := range names {
		if offered != nil && !strings.Contains(t, "*") && !slices.Contains(offered, t) {
			out = append(out, warning(codeToolUnknown, object, fmt.Sprintf("%s names %s, which %s does not offer.", who, t, server),
				fmt.Sprintf("Fix the name, or check the list with strazactl apps tools %s.", server)))
		}
	}
	return out
}

// gainWarnings answers the warnings of who gains: the tools holders of a
// role lose, a set a removed role leaves matching nothing, and a tool that
// comes to run with no approval and destroys something, as its server
// marks it or, where the server sets no hint, as its name says.
func (c *check) gainWarnings(rows []gainRow) []Finding {
	var out []Finding
	var keys []toolKey
	lost := map[toolKey][]string{}
	marked := map[string][]string{}
	for _, row := range rows {
		b, a := row.b, row.a
		if row.HolderCount > 0 && (b.outcome == OutcomeRuns || b.outcome == OutcomeApproval) && outcomeRank[a.outcome] == 0 {
			k := toolKey{role: row.Role, server: row.Server}
			if _, ok := lost[k]; !ok {
				keys = append(keys, k)
			}
			lost[k] = append(lost[k], row.Tool)
		}
		if row.Server == nativeApp || a.outcome != OutcomeRuns || outcomeRank[b.outcome] >= outcomeRank[OutcomeRuns] {
			continue
		}
		// An explicit destructiveHint, true or false, outranks the name, and
		// so does readOnlyHint.
		app := c.after.Apps[row.Server]
		hint, set := app.Destructive[row.Tool]
		switch verb := destructiveVerb(row.Tool); {
		case hint:
			if !slices.Contains(marked[row.Server], row.Tool) {
				marked[row.Server] = append(marked[row.Server], row.Tool)
			}
		case !set && verb != "" && !slices.Contains(app.ReadOnly, row.Tool):
			out = append(out, warning(codeDestructive, "App/"+row.Server,
				fmt.Sprintf("%s on %s does not say it is read-only, and its name says it %s.", row.Tool, row.Server, verb), "Gate it with an approval rule, or leave it out of the role."))
		}
	}
	for _, s := range sortedKeys(marked) {
		tools := sortedCopy(marked[s])
		sentence, fix := fmt.Sprintf("%s runs with no approval, and %s marks it as destructive.", tools[0], s), "Gate it with an approval rule, or leave it out of the role."
		if len(tools) > 1 {
			sentence, fix = fmt.Sprintf("%s run with no approval, and %s marks them as destructive.", listWords(tools, "and"), s), "Gate them with an approval rule, or leave them out of the role."
		}
		out = append(out, warning(codeDestructive, "App/"+s, sentence, fix))
	}
	for _, k := range keys {
		out = append(out, warning(codeRoleLoses, "Role/"+k.role, fmt.Sprintf("Holders of %s lose %s on %s.", k.role, listWords(slices.Compact(lost[k]), "and"), k.server), ""))
	}
	for _, r := range sortedKeys(c.w.Roles) {
		set := r + "-access"
		doc, ok := c.docsA[set]
		if _, kept := c.after.Roles[r]; kept || !ok || !slices.Contains(doc.Spec.Match.Roles, r) ||
			slices.ContainsFunc(doc.Spec.Match.Roles, func(x string) bool { _, ok := c.after.Roles[x]; return ok }) {
			continue
		}
		out = append(out, warning(codeSetOrphaned, "Role/"+r, fmt.Sprintf("Removing %s leaves %s matching nothing.", r, set),
			fmt.Sprintf("Remove %s in this draft, or turn it off with strazactl policy deactivate %s after publishing.", set, set)))
	}
	return out
}

// destructiveVerb answers the verb a tool name says it destroys with, or
// "" when no word of the name does.
func destructiveVerb(tool string) string {
	for _, w := range nameWords(tool) {
		if verb, ok := destructiveVerbs[w]; ok {
			return verb
		}
	}
	return ""
}

// nameWords splits a tool name into its words, lower case, at every
// character that is not a letter or a digit and where camelCase starts a
// new word.
func nameWords(name string) []string {
	return redact.NameWords(name)
}
