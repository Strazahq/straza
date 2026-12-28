package service

import (
	"sync"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// snapshotPolicy is what one policy snapshot decides with: its engine, and
// its table of harness tool names, for the tools the table compiled into
// this client does not know.
type snapshotPolicy struct {
	*policy.Engine
	names policy.ToolNames
}

// newSnapshotPolicy answers the policy of the opened snapshot snap, whose
// engine is eng.
func newSnapshotPolicy(eng *policy.Engine, snap policy.Snapshot) *snapshotPolicy {
	return &snapshotPolicy{Engine: eng, names: snap.ToolNames}
}

// dialects are the harness dialects compiled into this client.
var dialects = sync.OnceValues(agentguard.LoadAdapters)

// served answers req read as the kind the snapshot's table has for its tool,
// and true, when the hook could not classify the tool and the table can. It
// answers req as it is, and false, for every other call.
func (p *snapshotPolicy) served(req localapi.DecideRequest) (localapi.DecideRequest, bool) {
	table, ok := p.names[req.Harness.Name]
	if !ok || req.Event.Tool != policy.ToolOther {
		return req, false
	}
	// A client that cannot read its own dialects reads no name a second way,
	// and the hook denies every call then.
	known, err := dialects()
	if err != nil || known[req.Harness.Name] == nil {
		return req, false
	}
	return known[req.Harness.Name].ReadServed(table, req)
}

// decide evaluates req for sub and answers the decision with the request as
// the reading that decided it has it, which the record, the question to
// strazad and the journal then carry. A tool the hook could not classify
// and the snapshot's table can is evaluated twice, as other and as the
// served kind, so a rule about unclassified tools or about this tool's name
// keeps its say after the table learned the name. An allow or a question
// carries the classify and serverCheck flags of both readings, as the engine
// collects them from every rule that fires on one event, so no check a rule
// asks for is skipped.
func (p *snapshotPolicy) decide(req localapi.DecideRequest, sub policy.Subject) (policy.Decision, localapi.DecideRequest) {
	asOther := p.Evaluate(req.Event, sub)
	served, ok := p.served(req)
	if !ok {
		return asOther, req
	}
	asServed := p.Evaluate(served.Event, sub)
	asOther = p.unmasked(asOther, asServed, req.Event, sub)
	asServed = p.unmasked(asServed, asOther, served.Event, sub)
	d, read := asOther, req
	if servedDecides(asOther, asServed) {
		d, read = asServed, served
	}
	if d.Effect == policy.EffectAllow {
		d.Classify = asOther.Classify || asServed.Classify
		d.ServerCheck = asOther.ServerCheck || asServed.ServerCheck
	}
	return d, read
}

// judged answers the event the classifier reads of req, a call as the
// reading that decided it has it: the one of the served kind when there is
// one. The classifier reads a command only in a shell event, and the rule
// that asks for it can be one about the served kind.
func (p *snapshotPolicy) judged(req localapi.DecideRequest) policy.Event {
	served, _ := p.served(req)
	return served.Event
}

// unmasked answers d, the engine's decision for ev, or the deny of a Rego
// module that d hides. beside is the decision of the call's other reading.
// The engine runs no module once the profile default denied, because the
// call is denied either way. When a rule allows the other reading or asks a
// person about it, it is not, and then the module's deny must hold. The
// module is asked about that rule's decision, the one the call would run on.
func (p *snapshotPolicy) unmasked(d, beside policy.Decision, ev policy.Event, sub policy.Subject) policy.Decision {
	// Under the default deny an allow or a question is a rule's.
	if !d.Default || d.Effect != policy.EffectDeny || beside.Effect != policy.EffectAllow {
		return d
	}
	if r := p.AskModules(ev, sub, beside); r.Effect == policy.EffectDeny {
		return r
	}
	return d
}

// servedDecides reports whether the reading as the served kind decides over
// the reading as other: the stronger of the two does. A rule's deny is
// stronger than a rule's approval or confirmation, that is stronger than a
// rule's allow, and that than a profile default. Between two equals the
// reading as other decides, because a rule names the tool there, with two
// exceptions. Two defaults go to the served kind, whose reason names it.
// Of two allows the one with the stronger check decides, so the record and
// the question to strazad carry the call as the rule that asks for the check
// reads it.
func servedDecides(asOther, asServed policy.Decision) bool {
	other, served := weight(asOther), weight(asServed)
	switch {
	case other != served:
		return served > other
	case served == byDefault:
		return true
	case served == byAllow:
		return checks(asServed) > checks(asOther)
	}
	return false
}

// The weights of a decision when two readings of one call are compared.
const (
	byDefault = iota
	byAllow
	byQuestion
	byDeny
)

// weight ranks d. A deny of a Rego module counts as a rule's, and the engine
// answers it with no Default.
func weight(d policy.Decision) int {
	switch {
	case d.Default:
		return byDefault
	case d.Effect != policy.EffectAllow:
		return byDeny
	case d.Approve != nil:
		return byQuestion
	}
	return byAllow
}

// checks ranks what the allow d still needs: strazad's answer over the
// classifier's, because strazad judges only the event it is asked about and
// the classifier gets the served kind's whichever reading decides, and that
// over nothing.
func checks(d policy.Decision) int {
	switch {
	case d.ServerCheck:
		return 2
	case d.Classify:
		return 1
	}
	return 0
}
