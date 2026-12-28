package service

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
)

// proxyLane returns the session and the transport of the proxied request r.
// A request that carries the files of a call goes under the session that
// strazad decided the call under, while the service holds it. It is no access
// check, because any process of the person can name any of their sessions.
func (a *api) proxyLane(r *http.Request, c Caller, h localapi.Harness) (Session, http.RoundTripper, error) {
	id := r.Header.Get(filesend.HeaderSession)
	if id == "" {
		s, err := a.proxySession(r.Context(), c, h)
		return s, a.creds.Transport(s), err
	}
	s, held := a.creds.FileSession(c, h, id)
	var err error
	if !held {
		s, err = a.proxySession(r.Context(), c, h)
	}
	return s, a.creds.UploadTransport(s), err
}

// Reasons of the read of a file that `straza mcp` sends with a call.
// fileReadByRole takes the tool, and fileReadQuestion the policy set and the
// rule. An agent reads fileReadQuestion and fileReadServer as they are
// (localapi.FileReadRefused). fileReadServer names no rule, because the engine
// reports the first of all rules that allow a call and not the one that asks
// for the check. A second rule that allows the read lifts neither, because
// each question of the rules that allow a call counts.
const (
	fileReadByRole   = "No rule speaks of this file, so the role's access to the tool %s allows it."
	fileReadQuestion = "Straza: the rule %s/%s asks for an approval before this file is read, and a file that a tool sends cannot wait for one, so nothing was sent. " +
		"Tell the user that an administrator can change that rule to leave this file out and have the tool call itself wait for an approval."
	fileReadServer = "Straza: a rule with mode serverCheck asks the Straza server to check this read, and the path of a file that a tool sends stays on this machine, so nothing was sent. " +
		"Tell the user that an administrator can change that rule to leave this file out."
)

// decideSession returns the session that decides req. The read of a file goes
// under the session that the call with the file will get: that of the window
// of the caller's harness process, and a new one where the harness holds none.
func (a *api) decideSession(ctx context.Context, r *http.Request, c Caller, req localapi.DecideRequest) (Session, error) {
	if sendsFile(req) {
		c.Process = boundProcess(r.Header.Get(localapi.HeaderHarnessProcess))
		return a.proxySession(ctx, c, req.Harness)
	}
	ctx, cancel := context.WithTimeout(ctx, renewBudget)
	defer cancel()
	return a.creds.Session(ctx, c, req.Harness, false)
}

// sendsFile reports whether req asks about the read of a file that `straza
// mcp` sends with a call.
func sendsFile(req localapi.DecideRequest) bool {
	return req.SendsFile && req.Event.Kind == policy.EventToolPre && req.Event.Tool == policy.ToolFileRead && len(req.Event.Paths) > 0
}

// spellings are the forms of a path that a rule is held against: as it came,
// composed and decomposed. macOS opens a name in either form and keeps the one
// it was made in, and a rule is typed in the other as often as not.
var spellings = []func(string) string{func(s string) string { return s }, norm.NFC.String, norm.NFD.String}

// fileReads returns the reads that judge ev, the read of a file that has all
// of the event's paths as its names: one for each path in each of the
// spellings, with the workspace in the same one.
func fileReads(ev policy.Event) []policy.Event {
	var out []policy.Event
	for _, path := range ev.Paths {
		first := len(out)
		for _, spell := range spellings {
			one := ev
			one.Paths, one.Workspace = []string{spell(path)}, spell(ev.Workspace)
			if !slices.ContainsFunc(out[first:], func(e policy.Event) bool { return e.Paths[0] == one.Paths[0] && e.Workspace == one.Workspace }) {
				out = append(out, one)
			}
		}
	}
	return out
}

// decideFile evaluates the read of req, a file that has all of the event's
// paths as its names (fileReads), and answers the strongest decision that a
// rule reaches for one of them, and whether that is FileReadRefused. So a rule
// holds whichever name it is written for, and an allow of one name covers no
// deny of another. A read that no rule speaks of is allowed where the profile
// denies it by default, because the person's role has access to the tool. The
// Rego modules are then asked about that allow, since the engine asks them
// about no default deny. A rule that asks for an approval denies, because
// nothing here waits for a person, and so does one that asks for the server's
// check, because the server would need the path.
func (p *snapshotPolicy) decideFile(req localapi.DecideRequest, sub policy.Subject) (policy.Decision, string) {
	var out policy.Decision
	var server *policy.Decision
	classify := false
	for i, ev := range fileReads(req.Event) {
		d := p.Evaluate(ev, sub)
		if d.Default && d.Effect == policy.EffectDeny {
			d = p.AskModules(ev, sub, policy.Decision{Effect: policy.EffectAllow, Default: true, Reason: fmt.Sprintf(fileReadByRole, req.NativeTool)})
		}
		if classify = classify || d.Classify; d.ServerCheck {
			server = &d
		}
		if i == 0 || weight(d) > weight(out) {
			out = d
		}
	}
	refuse := func(d policy.Decision, why string) (policy.Decision, string) {
		return policy.Decision{Effect: policy.EffectDeny, RuleID: d.RuleID, SetName: d.SetName, Reason: why}, localapi.FileReadRefused
	}
	switch {
	case out.Effect != policy.EffectAllow:
	case out.Approve != nil:
		return refuse(out, fmt.Sprintf(fileReadQuestion, out.SetName, out.RuleID))
	case server != nil:
		return refuse(*server, fileReadServer)
	default:
		out.Classify = classify
	}
	return out, localapi.FileReadJudged
}

// sentFileName is all that the record of such a read keeps of its paths: the
// last part of the first one, the file's true path. strazad learns the name
// of a file that is sent, and never where it lies on this machine.
func sentFileName(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	return []string{lastPart(paths[0])}
}

// lastPart returns what follows the last slash or backslash of path.
func lastPart(path string) string { return path[strings.LastIndexAny(path, `/\`)+1:] }

// placeless returns reason, that of the decision on ev, as the record of such
// a read keeps it: with the file's name for each of its paths and the folder's
// name for the workspace. A Rego module can quote either, in any of the
// spellings it was asked about, with doubled backslashes when it quotes a
// Windows path, and with slashes when it wrote it that way. A path that is
// shorter than the file's name, as that of a link can be, gives its own last
// part, so the record never grows by it.
func placeless(reason string, ev policy.Event) string {
	type pair struct{ old, new string }
	var pairs []pair
	add := func(place, name string) {
		if len(name) > len(place) {
			name = lastPart(place)
		}
		if name == "" {
			return
		}
		pairs = append(pairs, pair{place, name})
		if strings.Contains(place, `\`) {
			pairs = append(pairs, pair{strings.ReplaceAll(place, `\`, `\\`), name}, pair{strings.ReplaceAll(place, `\`, "/"), name})
		}
	}
	name := strings.Join(sentFileName(ev.Paths), "")
	for _, read := range fileReads(ev) {
		add(read.Paths[0], name)
		add(read.Workspace, lastPart(read.Workspace))
	}
	// Of two that begin at one place the replacer takes the first, and the
	// path of the file begins with that of its folder.
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(len(b.old), len(a.old)) })
	var oldnew []string
	for _, p := range pairs {
		oldnew = append(oldnew, p.old, p.new)
	}
	return strings.NewReplacer(oldnew...).Replace(reason)
}
