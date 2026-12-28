package drafts

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/strazahq/straza/internal/policy"
)

// The codes of the risks, and of the two agent findings that read who
// gains and the sets that bind the agent, which are risks on a draft and
// refusals on a direct route.
const (
	codeRunsCode       = "server.runs-code"
	codeCredentialHost = "server.credential-host" // #nosec G101 -- a finding code, not a credential
	codeUnusualHost    = "server.unusual-host"
	codeAgentsCred     = "server.agents-credential"
	codeRemoval        = "server.removal"
	codeNewHost        = "server.new-host"
	codePlainHTTP      = "server.plain-http"
	codeExposureWider  = "server.exposure-wider"
	codeScopesWider    = "server.scopes-wider"
	codeSharedAccount  = "server.shared-account"
	codeToolChanged    = "server.tool-changed"
	codeHeadersChanged = "server.headers-changed"
	codeSendsFiles     = "server.sends-files"
	codeFilesWider     = "server.files-wider"
	codeSecretSent     = "server.secret-sent" // #nosec G101 -- a finding code, not a credential
	codeStrazaReach    = "role.straza-reach"
	codeUngated        = "access.ungated"
	codeSelfApproval   = "access.self-approval"
	codeToolsLater     = "access.tools-later"
	codeGated          = "access.gated"
	codeDenyRemoved    = "access.deny-removed"
	codeGateLooser     = "access.gate-looser"
	codeImplication    = "access.implication"
	codeRecordingOn    = "policy.recording-on"
	codeRecordingOff   = "policy.recording-off"
	codeRego           = "policy.rego"
	codeGuardrail      = "policy.guardrail-changed"
	codeRequireLooser  = "policy.require-looser"
	codeNativeOpened   = "policy.native-opened"
	codeLocalAllow     = "policy.local-allow"
	codeIdentityScoped = "policy.identity-scoped-change"
	codeAgentGuardrail = "agent.guardrail"
	codeAgentOwnReach  = "agent.own-reach"
	// The risks of a service_token server's token address, apart from those
	// of its base address, and of a token that a private key signs.
	codeTokenCredentialHost = "server.token-credential-host" // #nosec G101 -- a finding code, not a credential
	codeTokenUnusualHost    = "server.token-unusual-host"    // #nosec G101 -- a finding code, not a credential
	codeTokenPlainHTTP      = "server.token-plain-http"      // #nosec G101 -- a finding code, not a credential
	codeTokenNewHost        = "server.token-new-host"        // #nosec G101 -- a finding code, not a credential
	codeTokenSigned         = "server.token-signed"          // #nosec G101 -- a finding code, not a credential
	codeTokenIdentity       = "server.token-identity"        // #nosec G101 -- a finding code, not a credential
)

// typedRisks are the risks a publisher acknowledges by typing the risk's
// Typed text, because republishing the old state cannot undo them: code
// on the Straza host, a credential sent to a host the server has not
// used, calls sent over plain http where the server used https, a host
// strazad should not reach, the last three also for a token address, where
// agent machines send their git requests and pushes, a
// stored secret that goes to a host or a process it does not go to today, a
// credential shared with agents, wider OAuth or service token
// scopes, whose tokens stay valid when the scopes narrow again, reach into
// a Straza role, a held role gaining a tool that runs with no gate or that
// its requester may approve, recording turned on, a Rego module, a server
// removal, an agent's change of a set that binds it and an agent's
// widening of its own reach. Every other risk is a tick, and
// policy.guardrail-changed and policy.require-looser are typed where their
// set applies to the proposer.
var typedRisks = map[string]bool{
	codeRunsCode: true, codeCredentialHost: true, codePlainHTTP: true, codeUnusualHost: true, codeAgentsCred: true, codeScopesWider: true,
	codeStrazaReach: true, codeUngated: true, codeSelfApproval: true, codeRecordingOn: true, codeRego: true, codeRemoval: true, codeAgentGuardrail: true,
	codeAgentOwnReach: true, codeTokenCredentialHost: true, codeTokenPlainHTTP: true, codeTokenUnusualHost: true, codeSecretSent: true, codeGitAddress: true,
}

// agentsSponsor is the agents value that lets an agent without a
// credential of its own use its sponsor's connection.
const agentsSponsor = "sponsor"

// risk is a risk of code about object, acknowledged by typing typed when
// the code is typed and by a tick otherwise. Every text it carries is
// spelled with visible, because names, tools and addresses come from
// documents and from servers.
func risk(code, object, typed, sentence, before, after string) Finding {
	f := Finding{Code: code, Class: ClassRisk, Ack: AckTick, Object: visible(object), Sentence: visible(sentence), Before: visible(before), After: visible(after)}
	if typedRisks[code] {
		f.Ack, f.Typed = AckTyped, visible(typed)
	}
	return f
}

// risks answers step 6: the risks of who gains, of the objects the roles
// cover, of the roles, servers and sets the draft changes, and of an
// agent's draft that widens the agent's own reach, folded by code and
// object, each with its group.
func (c *check) risks(rows []gainRow) []Finding {
	out := gainRisks(rows)
	if agentDraft(c.d, c.in.Proposer) && !c.unreviewed() {
		out = append(out, c.ownReach()...)
	}
	out = append(out, c.coversRisks()...)
	out = append(out, c.roleRisks()...)
	out = append(out, c.serverRisks()...)
	out = append(out, c.policyRisks()...)
	return c.grouped(foldRisks(out))
}

// maxFoldedSentences is how many sentences a folded risk lists before one
// more sentence counts the rest.
const maxFoldedSentences = 20

// foldRisks folds the risks of one code and object into one finding, in
// the order each pair first comes: its sentences, each once, the first
// maxFoldedSentences of them joined by a space and then one sentence that
// counts the rest, and its Before and After words, each sorted and
// de-duplicated and joined with "; ". A typed part makes the whole typed.
// Its rows are the rows of every part, sorted by server and tool as the
// verdict's gains of one role are, each once, and its rule, server and
// tools are those of its parts where every part names the same, and none
// otherwise. Where the parts of a group sentence name two rules or more,
// its sentence and its rules are those collapse answers.
func foldRisks(parts []Finding) []Finding {
	var out []Finding
	at := map[string]int{}
	var before, after, sentences [][]string
	// A set beside each list of sentences finds a repeated sentence without
	// reading the list, so the fold grows in step with its parts.
	var seen []map[string]bool
	var groups []collapse
	for _, p := range parts {
		key := p.Code + "\n" + p.Object
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			p.Rows, p.Lines = slices.Clone(p.Rows), slices.Clone(p.Lines)
			out, before, after = append(out, p), append(before, nil), append(after, nil)
			sentences, seen, groups = append(sentences, nil), append(seen, map[string]bool{}), append(groups, collapse{})
		} else {
			out[i].Rows, out[i].Lines = append(out[i].Rows, p.Rows...), append(out[i].Lines, p.Lines...)
			if out[i].Rule != p.Rule || out[i].Server != p.Server || !slices.Equal(out[i].Tools, p.Tools) {
				out[i].Rule, out[i].Server, out[i].Tools = "", "", nil
			}
		}
		if !seen[i][p.Sentence] {
			seen[i][p.Sentence] = true
			sentences[i] = append(sentences[i], p.Sentence)
		}
		groups[i].add(p)
		before[i], after[i] = append(before[i], p.Before), append(after[i], p.After)
		if p.Ack == AckTyped {
			out[i].Ack, out[i].Typed = AckTyped, p.Typed
		}
	}
	for i := range out {
		if sentence, rules, ok := groups[i].line(); ok {
			out[i].Sentence, out[i].Rules = sentence, rules
		} else {
			out[i].Sentence = foldedSentence(sentences[i])
		}
		out[i].groupSentence, out[i].ruleID = "", ""
		out[i].Before, out[i].After = joinParts(before[i]), joinParts(after[i])
		slices.SortFunc(out[i].Rows, func(x, y ToolRow) int {
			return cmp.Or(strings.Compare(x.Server, y.Server), strings.Compare(x.Tool, y.Tool))
		})
		out[i].Rows = slices.Compact(out[i].Rows)
	}
	return out
}

// foldedSentence joins the first maxFoldedSentences of sentences with a
// space, and when there are more, adds one sentence that counts the rest.
func foldedSentence(sentences []string) string {
	if len(sentences) <= maxFoldedSentences {
		return strings.Join(sentences, " ")
	}
	return strings.Join(sentences[:maxFoldedSentences], " ") + " " + fmt.Sprintf("And %s more like these.", thousands(len(sentences)-maxFoldedSentences))
}

// joinParts joins the non-empty words of parts, sorted and each once, with
// "; ". A part that already joins several words counts as each of them.
func joinParts(parts []string) string {
	var words []string
	for _, p := range parts {
		if p != "" {
			words = append(words, strings.Split(p, "; ")...)
		}
	}
	sort.Strings(words)
	return strings.Join(slices.Compact(words), "; ")
}

// toolKey collects the tools of one risk sentence: its code, role and
// server, and the gate words the sentence names.
type toolKey struct{ code, role, server, words string }

// gainRisks answers the risks who gains shows, for each row whose role
// somebody holds, now or from a later start: a tool that will run with no gate, a newly gated tool, a
// looser gate, a deny gone, a tool its requester may approve, and a tool
// of the built-in straza app opened, each with the server and tool of every
// row it covers.
func gainRisks(rows []gainRow) []Finding {
	var keys []toolKey
	tools := map[toolKey][]string{}
	add := func(k toolKey, tool string) {
		if _, ok := tools[k]; !ok {
			keys = append(keys, k)
		}
		if !slices.Contains(tools[k], tool) {
			tools[k] = append(tools[k], tool)
		}
	}
	for _, row := range rows {
		b, a := row.b, row.a
		reached := a.outcome == OutcomeRuns || a.outcome == OutcomeApproval
		switch {
		case !row.held:
		case row.Server == nativeApp:
			if outcomeRank[b.outcome] == 0 && reached {
				add(toolKey{code: codeNativeOpened, role: row.Role, server: nativeApp}, row.Tool)
			}
		default:
			switch {
			case a.outcome == OutcomeRuns && b.outcome != OutcomeRuns:
				add(toolKey{codeUngated, row.Role, row.Server, b.words}, row.Tool)
			case a.outcome == OutcomeApproval && (b.outcome == OutcomeNotReachable || b.outcome == OutcomeUnknown):
				add(toolKey{codeGated, row.Role, row.Server, a.words}, row.Tool)
			case a.outcome == OutcomeApproval && b.outcome == OutcomeApproval && looser(b, a):
				add(toolKey{codeGateLooser, row.Role, row.Server, b.words + "\x00" + a.words}, row.Tool)
			}
			if b.outcome == OutcomeDenied && reached {
				add(toolKey{codeDenyRemoved, row.Role, row.Server, b.words + "\x00" + string(a.outcome) + "\x00" + a.words}, row.Tool)
			}
			if a.outcome == OutcomeApproval && selfApproves(a) && !selfApproves(b) {
				add(toolKey{codeSelfApproval, row.Role, row.Server, ""}, row.Tool)
			}
		}
	}
	var out []Finding
	for _, k := range keys {
		ts := tools[k]
		object, names := "Role/"+k.role, listWords(ts, "and")
		switch k.code {
		case codeUngated:
			today := ""
			if k.words != "" {
				today = ", where today each call is " + k.words
			}
			out = append(out, risk(k.code, object, k.role, fmt.Sprintf("%s on %s will run with no approval for holders of %s%s.", names, k.server, k.role, today),
				toolList(k.server, ts, k.words), toolList(k.server, ts, "")))
		case codeGated:
			out = append(out, risk(k.code, object, "", fmt.Sprintf("%s will reach %s on %s, and each call needs approval.", k.role, names, k.server), "", toolList(k.server, ts, k.words)))
		case codeGateLooser:
			bw, aw, _ := strings.Cut(k.words, "\x00")
			out = append(out, risk(k.code, object, "", fmt.Sprintf("%s on %s will be gated by %s instead of %s.", names, k.server, aw, bw), toolList(k.server, ts, bw), toolList(k.server, ts, aw)))
		case codeDenyRemoved:
			parts := strings.SplitN(k.words, "\x00", 3)
			will := "needs approval"
			if Outcome(parts[1]) == OutcomeRuns {
				will = "runs"
			}
			out = append(out, risk(k.code, object, "", fmt.Sprintf("No rule will deny %s on %s for %s. After publishing, each call %s.", names, k.server, k.role, will),
				toolList(k.server, ts, parts[0]), toolList(k.server, ts, parts[2])))
		case codeSelfApproval:
			out = append(out, risk(k.code, object, k.role, fmt.Sprintf("A person who asks to run %s on %s may approve it themself.", listWords(ts, "or"), k.server), "", toolList(k.server, ts, "")))
		case codeNativeOpened:
			out = append(out, risk(k.code, object, "", fmt.Sprintf("Holders of %s will see %s of the built-in straza MCP server.", k.role, names), "", toolList(nativeApp, ts, "")))
		}
		for _, t := range ts {
			out[len(out)-1].Rows = append(out[len(out)-1].Rows, ToolRow{Server: visible(k.server), Tool: visible(t)})
		}
	}
	return out
}

// toolList spells tools of server as `server/tool` pairs, sorted and
// joined by ", ", each followed by =words when words is set.
func toolList(server string, tools []string, words string) string {
	out := make([]string, len(tools))
	for i, t := range tools {
		out[i] = server + "/" + t
		if words != "" {
			out[i] += "=" + words
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// looser reports whether the approval of a is looser than that of b: the
// requester decides where someone else did, a ticket where there was a
// hold, a longer window, an approval that covers any arguments, or a pool
// that gains a decider.
func looser(b, a probe) bool {
	if b.approve == nil || a.approve == nil {
		return false
	}
	x, y := b.approve, a.approve
	ticket := func(s *policy.ApproveSpec) bool { return s.Class == policy.ClassTicket }
	switch {
	case a.confirm && !b.confirm, !ticket(x) && ticket(y):
		return true
	case ticket(x) && ticket(y) && (y.TicketTTLSeconds > x.TicketTTLSeconds || y.GrantTTLSeconds > x.GrantTTLSeconds):
		return true
	case !ticket(x) && !ticket(y) && (y.TimeoutSeconds > x.TimeoutSeconds || y.RetryTTLSeconds > x.RetryTTLSeconds):
		return true
	case x.Binding != policy.ApproveBindingTool && y.Binding == policy.ApproveBindingTool:
		return true
	}
	before := pool(gateOf(b))
	return slices.ContainsFunc(pool(gateOf(a)), func(d string) bool { return !slices.Contains(before, d) })
}

// selfApproves reports whether the approval behind p lets the requester
// approve their own call.
func selfApproves(p probe) bool {
	return p.approve != nil && p.approve.SelfApproval && !p.confirm
}

// wider reports whether a reaches more than b (agent.own-reach), weighing
// the whole gate and not the outcome alone: a higher outcome, a classifier
// or server check dropped, or an approval that is looser or that its
// requester may give.
func wider(b, a probe) bool {
	if rb, ra := outcomeRank[b.outcome], outcomeRank[a.outcome]; rb != ra {
		return ra > rb
	}
	return checkDropped(b, a) || (a.outcome == OutcomeApproval && b.outcome == OutcomeApproval && (looser(b, a) || (selfApproves(a) && !selfApproves(b))))
}

// checkDropped reports whether b's call waits for a classifier or the
// server and a's does not.
func checkDropped(b, a probe) bool {
	return (b.classify && !a.classify) || (b.serverCheck && !a.serverCheck)
}

// ownReach answers ownReachOf for each subject of the proposer, so an
// agent's draft that widens its reach at any instant its roles change is
// read, each finding once.
func (c *check) ownReach() []Finding {
	var out []Finding
	for _, sub := range c.proposerSubjects() {
		out = append(out, c.ownReachOf(sub)...)
	}
	return dedupe(out)
}

// ownReachOf answers agent.own-reach for an agent's draft that widens what
// the agent itself reaches, read over its whole subject sub in each
// world: the roles it holds directly in one set, each closed over that
// world's implications, its username and its typology. It answers one
// finding for each server and way the reach widens: a risk the publisher
// accepts by typing the server's name, whose after words say what widens,
// or a refusal on a check nobody reviews. A server nobody has
// listed on either side widens when the agent's rows on it come to admit
// more names. On a server that pins an object type in either world, a
// tool the probes leave alone widens when the agent comes to reach every
// object through it, or an object id its roles do not cover today, as
// objectReach reads them.
func (c *check) ownReachOf(sub [2]policy.Subject) []Finding {
	var keys []toolKey
	tools := map[toolKey][]string{}
	add := func(server, how, tool string) {
		k := toolKey{server: server, words: how}
		if _, ok := tools[k]; !ok {
			keys = append(keys, k)
		}
		tools[k] = append(tools[k], tool)
	}
	for _, rc := range c.prober().reach(sub) {
		if !wider(rc.p[0], rc.p[1]) {
			continue
		}
		how := "looser"
		switch {
		case rc.p[1].outcome == OutcomeUnknown:
			how = string(rc.p[1].outcome)
		case outcomeRank[rc.p[0].outcome] == outcomeRank[rc.p[1].outcome] && checkDropped(rc.p[0], rc.p[1]):
			how = "check"
		case rc.p[1].outcome == OutcomeRuns:
			how = string(rc.p[1].outcome)
		case outcomeRank[rc.p[0].outcome] == 0:
			how = "approval"
		}
		add(rc.server, how, rc.tool)
	}
	mw, ma := matchersOf(c.w, sub[0].Roles), matchersOf(c.after, sub[1].Roles)
	for _, s := range sortedKeys(ma) {
		_, bKnown := toolsOf(c.w.Apps[s])
		_, aKnown := toolsOf(c.after.Apps[s])
		if !bKnown && !aKnown && len(mw[s]) > 0 && slices.ContainsFunc(ma[s], func(m string) bool { return !slices.Contains(mw[s], m) }) {
			add(s, string(OutcomeUnknown), "*")
		}
	}
	for _, s := range sortedKeys(mw, ma) {
		live := c.w.Apps[s].Pinned
		if live == nil && c.after.Apps[s].Pinned == nil {
			continue
		}
		for _, t := range unionSorted(pinnedTools(c.w.Apps[s], mw[s]), pinnedTools(c.after.Apps[s], ma[s])) {
			if slices.ContainsFunc(keys, func(k toolKey) bool { return k.server == s && slices.Contains(tools[k], t) }) {
				continue
			}
			bEvery, bIDs := objectReach(c.w, live, sub[0].Roles, s, t)
			aEvery, aIDs := objectReach(c.after, live, sub[1].Roles, s, t)
			switch {
			case bEvery:
			case aEvery:
				add(s, "every", t)
			case slices.ContainsFunc(aIDs, func(id string) bool { return !slices.Contains(bIDs, id) }):
				add(s, "objects", t)
			}
		}
	}
	var out []Finding
	whose := "its"
	if c.unreviewed() {
		whose = "your"
	}
	for _, k := range keys {
		names, where, object := listWords(tools[k], "and"), "on "+k.server, "App/"+k.server
		if k.server == nativeApp {
			where, object = "of the built-in straza MCP server", ""
		}
		words := fmt.Sprintf("reach %s %s under a looser approval", names, where)
		switch k.words {
		case string(OutcomeUnknown):
			words = "reach tools of " + k.server + " that nobody has listed yet"
		case string(OutcomeRuns):
			words = fmt.Sprintf("run %s %s with no approval", names, where)
		case "approval":
			words = fmt.Sprintf("reach %s %s with an approval", names, where)
		case "check":
			words = fmt.Sprintf("reach %s %s without a check a classifier or the server makes today", names, where)
		case "every":
			// An unpin leaves the type to the live pin.
			words = fmt.Sprintf("reach %s on every %s of %s", globWords(tools[k]), cmp.Or(c.after.Apps[k.server].Pinned, c.w.Apps[k.server].Pinned).Type, k.server)
		case "objects":
			words = fmt.Sprintf("reach %s on %s of %s that %s roles do not cover today", globWords(tools[k]), c.after.Apps[k.server].Pinned.Plural, k.server, whose)
		}
		if c.unreviewed() {
			out = append(out, refusal(codeAgentOwnReach, visible(object), visible("This draft would let you "+words+", which widens your own reach. An agent's draft may not."),
				"Leave that change out. A person can make it."))
			continue
		}
		out = append(out, risk(codeAgentOwnReach, object, k.server, "This draft lets the agent that wrote it "+words+".", "", words))
	}
	return out
}

// pinnedTools answers the tools matchers bind on app as boundTools reads
// them, and each tool that app's pinned block names and the matchers
// admit, so a glob meets a pinned tool the server does not offer yet.
func pinnedTools(app App, matchers []string) []string {
	out := boundTools(app, matchers)
	if app.Pinned != nil {
		for tool := range app.Pinned.Reach {
			if matchAnyGlob(matchers, tool) {
				out = append(out, tool)
			}
		}
	}
	return out
}

// globWords names tools for an agent.own-reach sentence, joined by "and": a
// glob as the tools matching it, and a name that a glob of tools matches
// through that glob alone.
func globWords(tools []string) string {
	var words []string
	for _, t := range tools {
		switch {
		case strings.Contains(t, "*"):
			words = append(words, "tools matching "+t)
		case !slices.ContainsFunc(tools, func(g string) bool { return strings.Contains(g, "*") && matchGlob(g, t) }):
			words = append(words, t)
		}
	}
	return listWords(words, "and")
}

// roleRisks answers the risks of the roles after the draft: a Straza role
// newly reached, whether or not anyone holds the role yet, because the
// identity manager can assign it at any time, and for a role someone holds,
// now or from a later start, an implication added, a row that newly reaches every tool of a server,
// and a row on a server nobody has listed that is new there or whose
// matchers come to admit more names, where who gains cannot name the tools.
func (c *check) roleRisks() []Finding {
	var out []Finding
	for _, r := range sortedKeys(c.after.Roles) {
		object, cw := "Role/"+r, c.closureW(r)
		for _, x := range c.closureA(r) {
			if ro := c.after.Roles[x]; x != r && ro.Plane == PlaneControl && !slices.Contains(cw, x) {
				out = append(out, risk(codeStrazaReach, object, r, strazaReachSentence(r, ro), "", x))
			}
		}
		if !c.heldEver(r) {
			continue
		}
		for _, x := range c.after.Implies[r] {
			if !slices.Contains(c.w.Implies[r], x) && c.after.Roles[x].Plane != PlaneControl {
				out = append(out, risk(codeImplication, object, "", fmt.Sprintf("Holders of %s will also hold %s and reach what it reaches.", r, x), "", x))
			}
		}
		acc, ok := c.after.Access[r]
		old, had := c.w.Access[r]
		switch {
		case ok && acc.Server != "" && everyTool(acc.Tools) && (!had || old.Server != acc.Server || !everyTool(old.Tools)):
			out = append(out, risk(codeToolsLater, object, "", fmt.Sprintf("%s will reach every tool on %s, including tools the server adds later.", r, acc.Server),
				strings.Join(sortedCopy(old.Tools), ", "), strings.Join(sortedCopy(acc.Tools), ", ")))
		case ok && had && acc.Server != "" && old.Server == acc.Server && c.unlisted(acc.Server) && admitsMore(old.Tools, acc.Tools):
			out = append(out, risk(codeToolsLater, object, "", fmt.Sprintf("%s will reach more tools on %s that nobody has listed yet.", r, acc.Server),
				strings.Join(sortedCopy(old.Tools), ", "), strings.Join(sortedCopy(acc.Tools), ", ")))
		case ok && acc.Server != "" && (!had || old.Server != acc.Server) && c.unlisted(acc.Server):
			out = append(out, risk(codeToolsLater, object, "", fmt.Sprintf("%s will reach tools on %s that nobody has listed yet.", r, acc.Server),
				strings.Join(sortedCopy(old.Tools), ", "), strings.Join(sortedCopy(acc.Tools), ", ")))
		}
	}
	return append(out, c.todaysToolsRisks()...)
}

// unlisted reports whether nobody has listed the tools of server, before
// the draft or after it.
func (c *check) unlisted(server string) bool {
	_, before := toolsOf(c.w.Apps[server])
	_, after := toolsOf(c.after.Apps[server])
	return !before && !after
}

// strazaReachSentence says that holders of role will also hold the Straza
// role ro.
func strazaReachSentence(role string, ro Role) string {
	switch {
	case ro.Name == AdminRole:
		return fmt.Sprintf("Holders of %s will also hold %s, which is full control of Straza.", role, ro.Name)
	case ro.Description == "":
		return fmt.Sprintf("Holders of %s will also hold %s, a Straza role, which governs Straza itself.", role, ro.Name)
	}
	desc := ro.Description
	if !strings.HasSuffix(desc, ".") {
		return fmt.Sprintf("Holders of %s will also hold %s, a Straza role described as \"%s\".", role, ro.Name, desc)
	}
	return fmt.Sprintf("Holders of %s will also hold %s, a Straza role described as \"%s\"", role, ro.Name, desc)
}

// todaysToolsRisks answers access.tools-later for a held role whose row
// reaches every tool of a server while a gate the draft writes lists that
// server's tools of today by name, so a tool the server adds later runs
// without the gate.
func (c *check) todaysToolsRisks() []Finding {
	var out []Finding
	for _, name := range sortedKeys(c.changedSets()) {
		a, ok := c.docsA[name]
		if !ok {
			continue
		}
		for _, rule := range a.Spec.Rules {
			if !gateMode(rule) || len(rule.Apps) != 1 || rule.ToolNames == nil {
				continue
			}
			s := rule.Apps[0]
			tools, known := toolsOf(c.after.Apps[s])
			if !known || len(tools) == 0 || !namesEvery(rule.ToolNames.Allow, tools) {
				continue
			}
			if b, had := c.docsW[name]; had {
				if i := ruleIndex(b, rule.ID); i >= 0 && sameRule(b.Spec.Rules[i], rule) {
					continue
				}
			}
			for _, r := range sortedKeys(c.after.Access) {
				acc := c.after.Access[r]
				if acc.Server != s || !everyTool(acc.Tools) || !c.heldEver(r) || !appliesTo(a.Spec.Match, policy.Subject{Roles: c.closureA(r)}) {
					continue
				}
				words := strings.Join(sortedCopy(acc.Tools), ", ")
				out = append(out, risk(codeToolsLater, "Role/"+r, "", fmt.Sprintf("%s will reach every tool on %s, including tools the server adds later.", r, s), words, words))
			}
		}
	}
	return out
}

// namesEvery reports whether patterns name tools by literal name only and
// name every one of tools.
func namesEvery(patterns, tools []string) bool {
	for _, p := range patterns {
		if strings.Contains(p, "*") || strings.HasPrefix(p, "re:") {
			return false
		}
	}
	return !slices.ContainsFunc(tools, func(t string) bool { return !slices.Contains(patterns, t) })
}
