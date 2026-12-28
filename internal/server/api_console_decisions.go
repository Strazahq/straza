package server

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The decision block of the overview: what policy did over the last day and
// what it stopped most often, and on request the last hour by the minute.
const (
	decisionHours      = 24
	decisionMinutes    = 60
	decisionScanBatch  = 1000
	decisionStoppedMax = 5
	decisionServersMax = 6
	decisionsCacheTTL  = 60 * time.Second
	minutesCacheTTL    = 5 * time.Second
)

// overviewWindowHour is the value of the overview's window parameter that
// adds the last hour's minutes to the decisions block.
const overviewWindowHour = "hour"

// overviewWindowMsg refuses a value of the window parameter that is not
// hour and names no counted view.
const overviewWindowMsg = "window takes hour, 7d or 30d, and this request sent another. " +
	"Send window=hour to add the last hour counted by the minute, window=7d or window=30d to read the last 7 or 30 days, " +
	"or leave window out to read the last 24 hours."

// Outcome words of the decision block. They are the console's reading of a
// record, not the wire: the wire word is data.effect, mapped by
// decisionOutcome.
const (
	outcomeAllowed  = "allowed"
	outcomeApproval = "approval"
	outcomeDenied   = "denied"
)

// decisionOutcome maps the effect a decision record carries to the outcome
// the block counts. allow and deny are what the engine writes today
// (policy.Decision.Effect). A held call carries no effect word of its own:
// the gateway records allow when the call ran and deny when it did not, a
// hold a person denied included, and the hook lane records the hold itself
// as deny. The hold is its own straza.audit.approval request record, so
// decisionFold counts a decision it pairs with one by how the hold ended,
// and the mode words here only cover a future emitter that writes them. An
// effect the server does not know is counted nowhere, never guessed.
func decisionOutcome(effect string) string {
	switch effect {
	case policy.EffectAllow:
		return outcomeAllowed
	case policy.EffectDeny:
		return outcomeDenied
	case policy.ModeApprove, policy.ModeConfirm:
		return outcomeApproval
	}
	return ""
}

type decisionBucketPayload struct {
	Start    time.Time `json:"start"`
	Allowed  int       `json:"allowed"`
	Approval int       `json:"approval"`
	Denied   int       `json:"denied"`
	// Catalog counts the bucket's allowed catalog reads, which Allowed
	// leaves out.
	Catalog int `json:"catalog"`
}

type stoppedCallPayload struct {
	App     string `json:"app"`
	Tool    string `json:"tool"`
	Outcome string `json:"outcome"`
	Count   int    `json:"count"`
	Reason  string `json:"reason"`
	// Seq is the newest record of the group, the one that carries Reason,
	// so the console opens a call the operator can see the reason on.
	Seq int64 `json:"seq"`
}

// approvalsPayload counts the holds that ended in the window by how they
// ended.
type approvalsPayload struct {
	Approved int `json:"approved"`
	Denied   int `json:"denied"`
	Expired  int `json:"expired"`
}

// serverCallsPayload is one MCP server's calls in the window: all it was
// asked, those denied, and those that failed once they ran. App is empty
// for the hook lane.
type serverCallsPayload struct {
	App    string `json:"app"`
	Calls  int    `json:"calls"`
	Denied int    `json:"denied"`
	Failed int    `json:"failed"`
}

// decisionsPayload is the decisions of a window: an hour-aligned histogram
// that always carries one entry per hour of the window, empty hours
// included, and the calls policy stopped most often, the holds that ended
// and the busiest servers over the same window.
type decisionsPayload struct {
	Since   time.Time               `json:"since"`
	Buckets []decisionBucketPayload `json:"buckets"`
	Stopped []stoppedCallPayload    `json:"stopped"`
	// Approved lists the tools with the most approved requests, and
	// ApprovedOther counts the approved requests of every other tool, so
	// both add up to Approvals.Approved.
	Approved      []approvedToolPayload `json:"approved"`
	ApprovedOther int                   `json:"approvedOther,omitempty"`
	Approvals     approvalsPayload      `json:"approvals"`
	Servers       []serverCallsPayload  `json:"servers"`
	// Minutes is the last hour by the minute: decisionMinutes entries ending
	// with the current minute. Only a read that asks for the hour window
	// carries it.
	Minutes []decisionBucketPayload `json:"minutes,omitempty"`
	// Before and ApprovalsBefore count the calls and the holds that ended in
	// the period of the same length before the window. Only a counted view
	// read while the count keeps up carries them.
	Before          *beforePayload    `json:"before,omitempty"`
	ApprovalsBefore *approvalsPayload `json:"approvalsBefore,omitempty"`
	// Counting says a 7 or 30 day view was read while the count is behind.
	Counting *countingPayload `json:"counting,omitempty"`
	// NamesCut says an hour of a counted view had more names than the count
	// keeps apart, so its stopped calls and servers can miss some.
	NamesCut bool `json:"namesCut,omitempty"`
}

// decisionCE is the slice of a chained CloudEvent the block reads: the
// decision keys of a tool or mcp record, and the request keys of an
// approval record. Every other field, the arguments included, stays
// undecoded.
type decisionCE struct {
	Type string    `json:"type"`
	Time time.Time `json:"time"`
	Data struct {
		Session string `json:"session"`
		Tool    string `json:"tool"`
		// ToolName is the tool the gateway resolved on an MCP record, where
		// Tool is the tool word mcp.call; a hook record names its tool in
		// Tool and carries no ToolName.
		ToolName string `json:"toolName"`
		App      string `json:"app"`
		Harness  string `json:"harness"`
		Effect   string `json:"effect"`
		Reason   string `json:"reason"`
		RuleID   string `json:"ruleId"`
		Phase    string `json:"phase"`
		Rule     string `json:"rule"`
		Summary  string `json:"summary"`
		// ApprovalID names the hold on its request and its resolution
		// record, and State on the resolution says how the hold ended.
		ApprovalID string `json:"approvalId"`
		State      string `json:"state"`
		// Event is tool.pre on a call. A gateway list or view record names
		// its kind here (tools.list, resources.list or resources.read) and
		// no tool.
		Event string `json:"event"`
		// Outcome says how a call the gateway ran ended, on its outcome
		// record.
		Outcome string `json:"outcome"`
	} `json:"data"`
}

// decodeDecision decodes the slice of an audit record that the counts read,
// and false when the record does not decode. A caller chooses the app, the
// tool and the harness its record names, so each is kept as audit_hourly
// keeps a name, and a count holds no more of a record than that.
func decodeDecision(text string) (decisionCE, bool) {
	var ce decisionCE
	if json.Unmarshal([]byte(text), &ce) != nil {
		return decisionCE{}, false
	}
	d := &ce.Data
	d.App, d.Tool, d.ToolName, d.Harness = store.HourlyName(d.App), store.HourlyName(d.Tool), store.HourlyName(d.ToolName), store.HourlyName(d.Harness)
	return ce, true
}

// catalogRead reports whether ce is the gateway's record of a tools/list or
// a resources/list answer. Such an answer lists what the caller may use and
// runs no tool, so decisionFold counts an allowed one apart from the
// allowed calls. A resources.read record is not a catalog read: it serves
// one view and can be refused, so it counts as allowed or denied. The type
// is part of the test because a client can upload a straza.audit.tool
// record with any event word.
func catalogRead(ce decisionCE) bool {
	return ce.Type == "straza.audit.mcp" && (ce.Data.Event == "tools.list" || ce.Data.Event == eventResourcesList)
}

// heldOutcome is the outcome of a held call by the state its resolution
// record carries: allowed when a person approved it and it ran, nothing
// when it did not run, because the retry or the later call that ran on the
// approval writes its own allow, denied when a person denied it or it
// expired, and approval while no resolution was found.
func heldOutcome(state string, ran bool) string {
	switch approval.State(state) {
	case approval.StateApproved:
		if ran {
			return outcomeAllowed
		}
		return ""
	case approval.StateDenied, approval.StateExpired:
		return outcomeDenied
	}
	return outcomeApproval
}

// approvalMatchWindow bounds how long after its request record a decision
// record still counts as that held call: twice the gateway hold, and at
// least ten minutes so a raised hold or a slow outbox never splits a pair.
func (a *App) approvalMatchWindow() time.Duration {
	w := 10 * time.Minute
	if h := 2 * time.Duration(a.cfg.Approval.GatewayHoldSeconds) * time.Second; h > w {
		w = h
	}
	return w
}

// decisionsCache holds the finished block for decisionsCacheTTL. The window
// read is a scan, so a dashboard polling every 30 seconds costs one scan a
// minute; the mutex is held across the scan so concurrent pollers wait for
// that one scan instead of starting their own.
type decisionsCache struct {
	mu    sync.Mutex
	at    time.Time
	block decisionsPayload
	// denials are the tools the same scan found denied by default, and
	// denialsCut says it left some untracked.
	denials    []defaultDenial
	denialsCut bool
	minutes    minutesCache
	// counted holds a *countedCache for each length of counted view, by
	// its hours, and own the periods of the readers' own.
	counted sync.Map
	own     ownPeriods
}

// minutesCache holds the last hour for minutesCacheTTL: its buckets, its
// stopped calls, its holds that ended and its busiest servers. It has its
// own mutex, held across the scan like the day's, so a viewer of the last
// hour never waits for the day's scan and all of them share one scan per
// TTL.
type minutesCache struct {
	mu    sync.Mutex
	at    time.Time
	block decisionsPayload
}

// stoppedGroup accumulates one (app, tool, outcome) group of stopped calls
// or of approved requests: how many, the newest record of the group, and
// that record's reason once it was read.
type stoppedGroup struct {
	app, tool, outcome string
	count              int
	seq                int64
	reason             string
}

// decisionTotals is what a window's count found beside its buckets and its
// stopped groups: the holds that ended, the tools with the most approved
// requests and how many the other tools had, the busiest servers, and the
// tools denied by default.
type decisionTotals struct {
	approvals     approvalsPayload
	approved      []approvedToolPayload
	approvedOther int
	servers       []serverCallsPayload
	denied        denialTally
}

// decisionsBlock counts the last decisionHours hour-aligned hours, ending
// with the current hour, and lists the calls policy stopped most often, the
// holds that ended and the busiest servers in them.
func (a *App) decisionsBlock(ctx context.Context) (decisionsPayload, error) {
	a.decisions.mu.Lock()
	defer a.decisions.mu.Unlock()
	now := time.Now().UTC()
	if !a.decisions.at.IsZero() && now.Sub(a.decisions.at) < decisionsCacheTTL {
		return a.decisions.block, nil
	}
	since := now.Truncate(time.Hour).Add(-time.Duration(decisionHours-1) * time.Hour)
	buckets, groups, totals, err := a.countDecisions(ctx, since, time.Hour, decisionHours)
	if err != nil {
		return decisionsPayload{}, err
	}
	out := decisionsPayload{Since: since, Buckets: buckets, Stopped: topStopped(groups), Approved: totals.approved,
		ApprovedOther: totals.approvedOther, Approvals: totals.approvals, Servers: totals.servers}
	denied := totals.denied
	denials := make([]defaultDenial, 0, len(denied.groups))
	for _, d := range denied.groups {
		denials = append(denials, *d)
	}
	a.decisions.block, a.decisions.denials, a.decisions.denialsCut, a.decisions.at = out, denials, denied.cut, now
	return out, nil
}

// minutesBlock counts the last decisionMinutes minute-aligned minutes,
// ending with the current minute, by the rules of the day block. It answers
// them in Minutes, with the stopped calls, the holds that ended and the
// busiest servers of the same hour, and no Since or Buckets. It scans the
// last hour only.
func (a *App) minutesBlock(ctx context.Context) (decisionsPayload, error) {
	c := &a.decisions.minutes
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC()
	if !c.at.IsZero() && now.Sub(c.at) < minutesCacheTTL {
		return c.block, nil
	}
	since := now.Truncate(time.Minute).Add(-time.Duration(decisionMinutes-1) * time.Minute)
	buckets, groups, totals, err := a.countDecisions(ctx, since, time.Minute, decisionMinutes)
	if err != nil {
		return decisionsPayload{}, err
	}
	c.block = decisionsPayload{Minutes: buckets, Stopped: topStopped(groups), Approved: totals.approved,
		ApprovedOther: totals.approvedOther, Approvals: totals.approvals, Servers: totals.servers}
	c.at = now
	return c.block, nil
}

// countDecisions counts the records from since, which is aligned to step,
// into n buckets of length step, oldest first, by the rule of decisionFold.
// It groups the calls policy stopped, reads the reason of the newest record
// of each group the stopped list shows, counts the holds that ended and the
// busiest servers, and lists the tools that were denied by default. It
// pages the window in batches and decodes each record's type, time and
// decision keys; a record that does not decode or falls outside the window
// is skipped, because a dashboard must render what it can read rather than
// go dark on one bad row.
func (a *App) countDecisions(ctx context.Context, since time.Time, step time.Duration, n int) ([]decisionBucketPayload, map[string]*stoppedGroup, decisionTotals, error) {
	denied := denialTally{groups: map[string]*defaultDenial{}}
	fold := newDecisionFold(step, a.approvalMatchWindow())
	// The walk starts just below the first record written in the window, so
	// it never reads the records before it, and a window with none is empty.
	first, err := a.store.Audit().FirstSeqSince(ctx, since)
	if err != nil {
		return nil, nil, decisionTotals{}, err
	}
	for afterSeq := first - 1; first != 0; {
		recs, err := a.store.Audit().ListSince(ctx, since, afterSeq, decisionScanBatch)
		if err != nil {
			return nil, nil, decisionTotals{}, err
		}
		text := 0
		for _, rec := range recs {
			afterSeq = rec.Seq
			text += len(rec.CE)
			ce, ok := decodeDecision(rec.CE)
			if !ok {
				continue
			}
			// The division rounds toward zero, so a time less than one step
			// before the window would land in the first bucket.
			i := int(ce.Time.UTC().Sub(since) / step)
			if ce.Time.Before(since) || i >= n {
				continue
			}
			if ce.Type == "straza.audit.tool" || ce.Type == "straza.audit.mcp" {
				denied.tally(ce, rec.Seq)
			}
			fold.add(rec.Seq, ce)
		}
		// A page shorter than the batch ends the walk, unless the store
		// ended it at its byte bound and more records follow.
		if len(recs) < decisionScanBatch && text < store.AuditPageBytes {
			break
		}
	}
	counts := fold.take()
	groups := foldStopped(counts)
	for _, g := range busiest(groups, decisionStoppedMax) {
		if g.reason, err = a.recordReason(ctx, g.seq); err != nil {
			return nil, nil, decisionTotals{}, err
		}
	}
	totals := decisionTotals{approvals: foldApprovals(counts), servers: foldServers(counts), denied: denied}
	if totals.approved, totals.approvedOther, err = a.approvedTools(ctx, foldApprovedTools(counts), totals.approvals.Approved); err != nil {
		return nil, nil, decisionTotals{}, err
	}
	return foldBuckets(counts, since, step, n), groups, totals, nil
}

// recordText answers the text of the record seq, read as the Audit page
// opens one record, and none for a record that is gone.
func (a *App) recordText(ctx context.Context, seq int64) (string, error) {
	recs, err := a.store.Audit().ListFiltered(ctx, store.AuditFilter{}, seq-1, 1)
	if err != nil || len(recs) == 0 || recs[0].Seq != seq {
		return "", err
	}
	return recs[0].CE, nil
}

// recordReason answers the reason sentence the record seq carries. A record
// that is gone or does not decode answers no reason.
func (a *App) recordReason(ctx context.Context, seq int64) (string, error) {
	text, err := a.recordText(ctx, seq)
	var ce decisionCE
	if err != nil || json.Unmarshal([]byte(text), &ce) != nil {
		return "", err
	}
	return ce.Data.Reason, nil
}

// foldBuckets renders the calls and catalog reads of counts into n buckets
// of length step from since, oldest first, empty ones included.
func foldBuckets(counts map[foldKey]foldCount, since time.Time, step time.Duration, n int) []decisionBucketPayload {
	buckets := make([]decisionBucketPayload, n)
	for i := range buckets {
		buckets[i].Start = since.Add(time.Duration(i) * step)
	}
	for k, c := range counts {
		i := int(k.At.Sub(since) / step)
		if k.At.Before(since) || i >= n {
			continue
		}
		b, v := &buckets[i], int(c.N)
		// A rest counter holds calls or catalog reads like the kind it ends.
		kind := strings.TrimSuffix(k.Kind, foldRest)
		switch {
		case kind == foldCatalog:
			b.Catalog += v
		case kind != foldCall:
		case k.Outcome == outcomeAllowed:
			b.Allowed += v
		case k.Outcome == outcomeApproval:
			b.Approval += v
		case k.Outcome == outcomeDenied:
			b.Denied += v
		}
	}
	return buckets
}

// foldStopped groups the stopped calls of counts.
func foldStopped(counts map[foldKey]foldCount) map[string]*stoppedGroup {
	return foldGroups(counts, func(k foldKey) bool {
		return k.Kind == foldCall && (k.Outcome == outcomeApproval || k.Outcome == outcomeDenied)
	})
}

// foldGroups groups the counters of counts that match by app, tool and
// outcome, with the newest record of each group. A counter that holds no
// call names no record of the group. A hook-lane call has no app, so the
// empty name is a group of its own rather than a dropped row.
func foldGroups(counts map[foldKey]foldCount, match func(foldKey) bool) map[string]*stoppedGroup {
	groups := map[string]*stoppedGroup{}
	for k, c := range counts {
		if c.N <= 0 || !match(k) {
			continue
		}
		key := k.App + "\x00" + k.Tool + "\x00" + k.Outcome
		g := groups[key]
		if g == nil {
			g = &stoppedGroup{app: k.App, tool: k.Tool, outcome: k.Outcome}
			groups[key] = g
		}
		g.count += int(c.N)
		g.seq = max(g.seq, c.LastSeq)
	}
	return groups
}

// busiest answers the limit groups with the highest counts, count first and
// then app, tool and outcome, so the list is stable between two reads of
// the same window.
func busiest(groups map[string]*stoppedGroup, limit int) []*stoppedGroup {
	out := make([]*stoppedGroup, 0, len(groups))
	for _, g := range groups {
		if g.count > 0 {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(x, y *stoppedGroup) int {
		return cmp.Or(cmp.Compare(y.count, x.count), cmp.Compare(x.app, y.app), cmp.Compare(x.tool, y.tool), cmp.Compare(x.outcome, y.outcome))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// topStopped renders the busiest decisionStoppedMax groups. Each entry
// quotes the reason of its group's newest record, verbatim, because the
// operator acts on the words the record stored.
func topStopped(groups map[string]*stoppedGroup) []stoppedCallPayload {
	top := busiest(groups, decisionStoppedMax)
	out := make([]stoppedCallPayload, 0, len(top))
	for _, g := range top {
		out = append(out, stoppedCallPayload{App: g.app, Tool: g.tool, Outcome: g.outcome, Count: g.count, Reason: g.reason, Seq: g.seq})
	}
	return out
}

// foldApprovals counts the holds of counts that ended, by how they ended.
func foldApprovals(counts map[foldKey]foldCount) approvalsPayload {
	var out approvalsPayload
	for k, c := range counts {
		if k.Kind != foldApproval {
			continue
		}
		switch approval.State(k.Outcome) {
		case approval.StateApproved:
			out.Approved += int(c.N)
		case approval.StateDenied:
			out.Denied += int(c.N)
		case approval.StateExpired:
			out.Expired += int(c.N)
		}
	}
	return out
}

// foldServers lists the decisionServersMax servers of counts with the most
// calls, then by name, and only those whose calls are above zero, as the
// hourly count lists them. A call is allowed, held or denied, and a catalog
// read is none. A failed call is one whose outcome record says error,
// timeout or tool_error. The hook lane is the row with no app. The list is
// never nil.
func foldServers(counts map[foldKey]foldCount) []serverCallsPayload {
	rows := map[string]*serverCallsPayload{}
	row := func(app string) *serverCallsPayload {
		r := rows[app]
		if r == nil {
			r = &serverCallsPayload{App: app}
			rows[app] = r
		}
		return r
	}
	for k, c := range counts {
		v := int(c.N)
		switch {
		case k.Kind == foldCall:
			r := row(k.App)
			r.Calls += v
			if k.Outcome == outcomeDenied {
				r.Denied += v
			}
		case k.Kind == foldResult && (k.Outcome == "error" || k.Outcome == "timeout" || k.Outcome == "tool_error"):
			row(k.App).Failed += v
		}
	}
	out := make([]serverCallsPayload, 0, len(rows))
	for _, r := range rows {
		if r.Calls > 0 {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(x, y serverCallsPayload) int {
		return cmp.Or(cmp.Compare(y.Calls, x.Calls), cmp.Compare(x.App, y.App))
	})
	if len(out) > decisionServersMax {
		out = out[:decisionServersMax]
	}
	return out
}
