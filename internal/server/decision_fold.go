package server

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/objects"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The kinds of record a decision fold counts. A call is a decision record
// of a tool call, a catalog an allowed catalog read, a result the outcome
// record of a call the gateway handed to an MCP server, and an approval the
// resolution of a hold. An approved is the resolution of a hold a person
// approved, counted a second time under the tool of its request.
const (
	foldCall     = "call"
	foldCatalog  = "catalog"
	foldResult   = "result"
	foldApproval = "approval"
	foldApproved = "approved"
)

// foldHoldMax and foldHoldAge bound the holds a fold keeps open, so a prune
// lets go of the oldest past either. foldNameBytes bounds the app and the
// tool a hold keeps, the bound audit_hourly keeps a name to, since a client
// uploads the names of the record that answers a hold.
const (
	foldHoldMax   = 10000
	foldHoldAge   = 62 * 24 * time.Hour
	foldNameBytes = 256
)

// foldCountersMax bounds the counters a fold holds between two takes. A
// walk of a window takes once, at its end, and a caller chooses the names
// its records carry. Past the bound a name the fold does not hold yet is
// counted in the rest counter of its kind, time and outcome, so the totals
// stay right and the lists of servers and stopped calls miss that name. A
// pass of the hourly count takes after every page of decisionScanBatch
// records and never reaches the bound. foldRest ends the kind of a rest
// counter.
const (
	foldCountersMax = 100000
	foldRest        = ".rest"
)

// resultOutcomes are the outcome words the gateway writes on the outcome
// record of a call, the words callOutcome answers. Any other word is counted
// nowhere.
var resultOutcomes = map[string]bool{"ok": true, "tool_error": true, "error": true, "timeout": true, "unknown": true}

// foldKey is one counter of a decision fold. At is the record's time
// truncated to the fold's step, in UTC. App is the MCP server, empty on the
// hook lane and on an approval. Tool is the tool a stopped call or an
// approved request named, and empty on an allowed call, a catalog read, a
// result and an approval.
type foldKey struct {
	At                       time.Time
	Kind, App, Tool, Outcome string
}

// foldCount is how one counter changed: by N records, which is negative
// when holds moved away, and LastSeq, the newest record counted into it.
type foldCount struct {
	N, LastSeq int64
}

// foldHold is one approval request the fold keeps open: the request, the
// session and rule it pairs on, how its hold ended once a resolution says
// so, and the call it is counted as. Until a decision record answers it,
// that call is the request itself, named by its summary. Session and rule
// stay two fields, so the state carries no NUL byte, which a jsonb column
// refuses.
type foldHold struct {
	ID      string    `json:"id"`
	Session string    `json:"session"`
	Rule    string    `json:"rule"`
	At      time.Time `json:"at"`
	Seq     int64     `json:"seq"`
	State   string    `json:"state,omitempty"`
	Paired  bool      `json:"paired,omitempty"`
	Ran     bool      `json:"ran,omitempty"`
	CallAt  time.Time `json:"callAt"`
	App     string    `json:"app,omitempty"`
	Tool    string    `json:"tool,omitempty"`
	Catalog bool      `json:"catalog,omitempty"`
	CallSeq int64     `json:"callSeq"`
}

// counter answers the counter h counts in now, and false when its outcome
// counts nowhere.
func (h *foldHold) counter() (foldKey, bool) {
	return callKey(h.CallAt, h.App, h.Tool, h.Catalog, heldOutcome(h.State, h.Ran))
}

// decisionFold counts decision records into counters by step, record by
// record, and knows nothing of windows or stores. A held call is counted
// as it stands and moved when its hold is answered or ends, so the counters
// a take answers can be added to stored ones. It is not safe for concurrent
// use.
type decisionFold struct {
	step, window time.Duration
	// pending holds the requests no decision record answered yet, by session
	// and rule, in chain order. byID holds every open hold by approval id.
	pending map[string][]*foldHold
	byID    map[string][]*foldHold
	changes map[foldKey]foldCount
}

// newDecisionFold answers an empty fold that counts by step and pairs a
// decision record with a request at most matchWindow older.
func newDecisionFold(step, matchWindow time.Duration) *decisionFold {
	return &decisionFold{step: step, window: matchWindow,
		pending: map[string][]*foldHold{}, byID: map[string][]*foldHold{}, changes: map[foldKey]foldCount{}}
}

// callKey answers the counter of a call by its outcome, and false for an
// outcome that counts nowhere. An allowed call is counted per server alone,
// an allowed catalog read apart from the calls.
func callKey(at time.Time, app, tool string, catalog bool, outcome string) (foldKey, bool) {
	switch {
	case outcome == "":
		return foldKey{}, false
	case outcome == outcomeAllowed && catalog:
		return foldKey{At: at, Kind: foldCatalog, App: app, Outcome: outcome}, true
	case outcome == outcomeAllowed:
		tool = ""
	}
	return foldKey{At: at, Kind: foldCall, App: app, Tool: tool, Outcome: outcome}, true
}

// add counts the record seq, whose decoded slice is ce. A record that is
// none of these kinds, or carries a word strazad does not write, is
// counted nowhere.
func (f *decisionFold) add(seq int64, ce decisionCE) {
	at, d := ce.Time.UTC(), ce.Data
	step := at.Truncate(f.step)
	switch {
	case ce.Type == "straza.audit.approval" && d.Phase == "request":
		h := &foldHold{ID: d.ApprovalID, Session: d.Session, Rule: d.Rule, At: at, Seq: seq, CallAt: step, Tool: holdName(d.Summary), CallSeq: seq}
		f.open(h)
		if k, ok := h.counter(); ok {
			f.count(k, seq)
		}
	case ce.Type == "straza.audit.approval" && d.Phase == "resolution":
		switch approval.State(d.State) {
		case approval.StateApproved, approval.StateDenied, approval.StateExpired:
		default:
			return
		}
		f.count(foldKey{At: step, Kind: foldApproval, Outcome: d.State}, seq)
		// strazad writes the summary of the request on its resolution too, so
		// the tool is known here although the request may be older than the
		// records this fold was given.
		if app, tool := summaryTool(d.Summary); d.State == string(approval.StateApproved) && app+tool != "" {
			f.count(foldKey{At: step, Kind: foldApproved, App: app, Tool: tool, Outcome: d.State}, seq)
		}
		for _, h := range slices.Clone(f.byID[d.ApprovalID]) {
			f.move(h, func() { h.State = d.State })
		}
	case ce.Type == "straza.audit.mcp" && d.Event == policy.EventToolPost && d.Effect == "":
		if resultOutcomes[d.Outcome] {
			f.count(foldKey{At: step, Kind: foldResult, App: d.App, Outcome: d.Outcome}, seq)
		}
	case ce.Type == "straza.audit.tool" || ce.Type == "straza.audit.mcp":
		f.decide(seq, ce, step)
	}
}

// decide counts a decision record. An allow or a deny that answers a
// waiting request of its session and rule takes over that hold's count.
func (f *decisionFold) decide(seq int64, ce decisionCE, step time.Time) {
	d := ce.Data
	tool := d.Tool
	if d.ToolName != "" {
		tool = d.ToolName
	}
	outcome := decisionOutcome(d.Effect)
	if outcome == outcomeAllowed || outcome == outcomeDenied {
		if h := takePending(f.pending, d.Session+"\x00"+d.RuleID, ce.Time.UTC(), f.window); h != nil {
			f.move(h, func() {
				h.Paired, h.Ran = true, outcome == outcomeAllowed
				h.CallAt, h.App, h.Tool, h.Catalog, h.CallSeq = step, holdName(d.App), holdName(tool), catalogRead(ce), seq
			})
			return
		}
	}
	if k, ok := callKey(step, d.App, tool, catalogRead(ce), outcome); ok {
		f.count(k, seq)
	}
}

// move applies change to h and moves its count from the counter it was in
// to the counter it is in after, as a -1 and a +1. A hold that is answered
// and has ended leaves the fold.
func (f *decisionFold) move(h *foldHold, change func()) {
	from, counted := h.counter()
	fromSeq := h.CallSeq
	change()
	to, counts := h.counter()
	if counted != counts || from != to || fromSeq != h.CallSeq {
		if counted {
			from = f.slot(from)
			c := f.changes[from]
			c.N--
			f.changes[from] = c
		}
		if counts {
			f.count(to, h.CallSeq)
		}
	}
	if h.Paired && h.State != "" {
		f.close(h)
	}
}

// slot answers the counter k is counted in: k, or the rest counter of its
// kind, time and outcome when k carries a name, the fold does not hold it
// and it holds foldCountersMax counters.
func (f *decisionFold) slot(k foldKey) foldKey {
	if _, held := f.changes[k]; held || len(f.changes) < foldCountersMax || (k.App == "" && k.Tool == "") {
		return k
	}
	return foldKey{At: k.At, Kind: k.Kind + foldRest, Outcome: k.Outcome}
}

// count adds one record seq to the counter k, or to its rest counter.
func (f *decisionFold) count(k foldKey, seq int64) {
	k = f.slot(k)
	c := f.changes[k]
	c.N++
	c.LastSeq = max(c.LastSeq, seq)
	f.changes[k] = c
}

// holdName answers name cut to foldNameBytes on a rune boundary, as a hold
// keeps it and counts it.
func holdName(name string) string {
	cut, _ := objects.Cut(name, foldNameBytes)
	return cut
}

// summaryTool answers the server and the tool that the summary of an
// approval names, each as audit_hourly keeps a name.
func summaryTool(summary string) (app, tool string) {
	app, tool = approval.SummaryTool(summary)
	return store.HourlyName(app), store.HourlyName(tool)
}

// takePending pops the oldest request of key that precedes at within the
// window, or nil when the decision was not held.
func takePending(pending map[string][]*foldHold, key string, at time.Time, window time.Duration) *foldHold {
	reqs := pending[key]
	for i, r := range reqs {
		if !r.At.After(at) && at.Sub(r.At) <= window {
			if len(reqs) == 1 {
				delete(pending, key)
			} else {
				pending[key] = slices.Delete(reqs, i, i+1)
			}
			return r
		}
	}
	return nil
}

// open adds h to the holds the fold keeps.
func (f *decisionFold) open(h *foldHold) {
	if !h.Paired {
		key := h.Session + "\x00" + h.Rule
		f.pending[key] = append(f.pending[key], h)
	}
	f.byID[h.ID] = append(f.byID[h.ID], h)
}

// close lets go of h, which no request list holds any more.
func (f *decisionFold) close(h *foldHold) {
	ids := slices.DeleteFunc(f.byID[h.ID], func(o *foldHold) bool { return o == h })
	if len(ids) == 0 {
		delete(f.byID, h.ID)
	} else {
		f.byID[h.ID] = ids
	}
}

// take answers how the counters changed since the last take. A counter
// whose changes add up to none is answered too, because its LastSeq can
// name a newer record than the one a store holds for it.
func (f *decisionFold) take() map[foldKey]foldCount {
	out := f.changes
	f.changes = map[foldKey]foldCount{}
	return out
}

// holds answers the open holds in chain order.
func (f *decisionFold) holds() []*foldHold {
	out := []*foldHold{}
	for _, hs := range f.byID {
		out = append(out, hs...)
	}
	slices.SortFunc(out, func(a, b *foldHold) int { return cmp.Compare(a.Seq, b.Seq) })
	return out
}

// state answers the open holds as JSON, which restore reads back. The
// changes take has not answered are not part of it.
func (f *decisionFold) state() ([]byte, error) {
	return json.Marshal(f.holds())
}

// restore replaces the open holds with those of a state. A state that does
// not decode is answered as an error and leaves the fold as it was.
func (f *decisionFold) restore(state []byte) error {
	var holds []*foldHold
	if err := json.Unmarshal(state, &holds); err != nil {
		return err
	}
	f.reopen(slices.DeleteFunc(holds, func(h *foldHold) bool { return h == nil }))
	return nil
}

// reopen makes holds, in chain order, the fold's open holds.
func (f *decisionFold) reopen(holds []*foldHold) {
	slices.SortFunc(holds, func(a, b *foldHold) int { return cmp.Compare(a.Seq, b.Seq) })
	f.pending, f.byID = map[string][]*foldHold{}, map[string][]*foldHold{}
	for _, h := range holds {
		f.open(h)
	}
}

// prune lets go of the holds that can no longer change a count it should
// keep: a request no decision answered once it ended and the match window
// after it passed by now, any hold older than foldHoldAge, and the oldest
// beyond foldHoldMax. A hold let go keeps its count where it is.
func (f *decisionFold) prune(now time.Time) {
	keep := slices.DeleteFunc(f.holds(), func(h *foldHold) bool {
		age := now.Sub(h.At)
		return age > foldHoldAge || (!h.Paired && h.State != "" && age > f.window)
	})
	if len(keep) > foldHoldMax {
		slices.SortFunc(keep, func(a, b *foldHold) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.Seq, a.Seq)) })
		keep = keep[:foldHoldMax]
	}
	f.reopen(keep)
}
