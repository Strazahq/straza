package server

import (
	"context"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// The counted views of the overview read audit_hourly, which the hourly
// decision count keeps, instead of walking the trail.
const (
	// countBehindAge says when the count is behind the trail: the first
	// record after its cursor was written longer ago than that. A pass every
	// decisionCountEvery keeps that record younger at the head.
	countBehindAge = 30 * time.Second
	// hourlyTotal is the kind of the rows that total an hour's calls by
	// outcome, and its catalog reads under the outcome catalog.
	hourlyTotal = "total"
)

// countedHours are the hours a counted view reads by the value of the
// window parameter: no value for the last 24 hours, 7d and 30d for the last
// 7 and 30 days.
var countedHours = map[string]int{"": decisionHours, "7d": 7 * decisionHours, "30d": 30 * decisionHours}

// beforePayload counts the calls of the period of the same length before
// the window, by outcome.
type beforePayload struct {
	Allowed  int `json:"allowed"`
	Approval int `json:"approval"`
	Denied   int `json:"denied"`
}

// countingPayload says the hourly count is behind the trail. Through is the
// time the last record it counted was written, left out when it counted
// none.
type countingPayload struct {
	Through *time.Time `json:"through,omitempty"`
}

// countedCache holds one counted view for decisionsCacheTTL. Its mutex is
// held across the reads, so the viewers of one window share one read per
// TTL and never wait for another window's.
type countedCache struct {
	mu    sync.Mutex
	at    time.Time
	block decisionsPayload
}

// countBehind reports whether the hourly count at cur is behind the trail
// at now: it has no cursor, or next, the time the first record after its
// cursor was written, lies more than countBehindAge before now. A zero next
// says no record follows the cursor.
func countBehind(cur store.HourlyCursor, next, now time.Time) bool {
	return !cur.Found || (!next.IsZero() && now.Sub(next) > countBehindAge)
}

// overviewDecisions answers the decisions block p asks for. While the
// hourly count keeps up with the trail, every period reads it. While it is
// behind, the last 24 hours are the walk, and 7d, 30d and a period of the
// reader's own read the count as far as it got, with counting and no period
// before. window=hour adds the last hour's minutes and makes the stopped
// and approved calls, approvals and servers the hour's.
func (a *App) overviewDecisions(ctx context.Context, p overviewPeriod) (decisionsPayload, error) {
	hours, ok := countedHours[p.window]
	if !ok {
		hours = decisionHours
	}
	day := !p.own() && hours == decisionHours
	cur, err := a.store.AuditHourly().Position(ctx)
	if err != nil {
		return decisionsPayload{}, err
	}
	next, err := a.firstUncounted(ctx, cur)
	if err != nil {
		return decisionsPayload{}, err
	}
	behind := countBehind(cur, next, time.Now())
	var out decisionsPayload
	switch {
	case behind && day:
		out, err = a.decisionsBlock(ctx)
	case behind:
		// A view read while the count is behind is read afresh after cur and
		// never cached, so the through it names never runs ahead of its
		// counts.
		since, until := p.since, p.until
		if !p.own() {
			since, until = lastHours(hours, time.Now().UTC())
		}
		out, err = a.countedRead(ctx, since, until, false)
	case p.own():
		out, err = a.ownPeriodBlock(ctx, p)
	default:
		out, err = a.countedBlock(ctx, hours)
	}
	if err != nil {
		return decisionsPayload{}, err
	}
	if behind && !day {
		if out.Counting, err = a.countedThrough(ctx, cur); err != nil {
			return decisionsPayload{}, err
		}
	}
	if p.window == overviewWindowHour {
		hour, err := a.minutesBlock(ctx)
		if err != nil {
			return decisionsPayload{}, err
		}
		out.Minutes, out.Stopped = hour.Minutes, hour.Stopped
		out.Approved, out.ApprovedOther = hour.Approved, hour.ApprovedOther
		out.Approvals, out.Servers = hour.Approvals, hour.Servers
		// The period before and the cut names describe the day's lists,
		// which the hour's replace.
		out.Before, out.ApprovalsBefore, out.NamesCut = nil, nil, false
	}
	return out, nil
}

// firstUncounted answers the time the first record after the cursor cur
// was written, and zero when there is no cursor or no record after it.
func (a *App) firstUncounted(ctx context.Context, cur store.HourlyCursor) (time.Time, error) {
	if !cur.Found {
		return time.Time{}, nil
	}
	recs, err := a.store.Audit().ListFiltered(ctx, store.AuditFilter{}, cur.Seq, 1)
	if err != nil || len(recs) == 0 {
		return time.Time{}, err
	}
	return recs[0].CreatedAt, nil
}

// countedThrough answers the counting state of a view the count is behind
// on: the time the record at the cursor was written, left out when there is
// no cursor or no record at it.
func (a *App) countedThrough(ctx context.Context, cur store.HourlyCursor) (*countingPayload, error) {
	out := &countingPayload{}
	if !cur.Found || cur.Seq <= 0 {
		return out, nil
	}
	recs, err := a.store.Audit().ListFiltered(ctx, store.AuditFilter{}, cur.Seq-1, 1)
	if err != nil {
		return nil, err
	}
	if len(recs) == 1 && recs[0].Seq == cur.Seq {
		at := recs[0].CreatedAt.UTC()
		out.Through = &at
	}
	return out, nil
}

// lastHours answers the last hours hour-aligned hours, ending with the hour
// of now, as the start of the first and the end of the last.
func lastHours(hours int, now time.Time) (since, until time.Time) {
	until = now.Truncate(time.Hour).Add(time.Hour)
	return until.Add(-time.Duration(hours) * time.Hour), until
}

// countedBlock answers countedRead of the last hours, cached per length for
// decisionsCacheTTL.
func (a *App) countedBlock(ctx context.Context, hours int) (decisionsPayload, error) {
	v, _ := a.decisions.counted.LoadOrStore(hours, &countedCache{})
	c := v.(*countedCache)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC()
	if !c.at.IsZero() && now.Sub(c.at) < decisionsCacheTTL {
		return c.block, nil
	}
	since, until := lastHours(hours, now)
	out, err := a.countedRead(ctx, since, until, true)
	if err != nil {
		return decisionsPayload{}, err
	}
	c.block, c.at = out, now
	return out, nil
}

// countedRead reads the hours from since to until, both hour-aligned, from
// the hourly count: the buckets, the calls stopped most often with the
// reason of the newest record of each, the tools with the most approved
// requests, the holds that ended, the busiest servers, whether an hour had
// more names than it keeps apart, and with before the calls and the holds
// that ended in the period of the same length before. A row dated at or
// after until counts nowhere, as in the walk.
func (a *App) countedRead(ctx context.Context, since, until time.Time, before bool) (decisionsPayload, error) {
	h := a.store.AuditHourly()
	totals, err := h.Totals(ctx, since)
	if err != nil {
		return decisionsPayload{}, err
	}
	out := decisionsPayload{Since: since, Buckets: hourlyBuckets(totals, since, int(until.Sub(since)/time.Hour))}
	groups, err := h.Stopped(ctx, since, until, decisionStoppedMax)
	if err != nil {
		return decisionsPayload{}, err
	}
	out.Stopped = make([]stoppedCallPayload, 0, len(groups))
	for _, g := range groups {
		reason, err := a.recordReason(ctx, g.LastSeq)
		if err != nil {
			return decisionsPayload{}, err
		}
		out.Stopped = append(out.Stopped, stoppedCallPayload{App: g.App, Tool: g.Tool, Outcome: g.Outcome, Count: int(g.N), Reason: reason, Seq: g.LastSeq})
	}
	approved, err := h.Approved(ctx, since, until, decisionApprovedMax)
	if err != nil {
		return decisionsPayload{}, err
	}
	servers, err := h.Servers(ctx, since, until, decisionServersMax)
	if err != nil {
		return decisionsPayload{}, err
	}
	out.Servers = make([]serverCallsPayload, 0, len(servers))
	for _, s := range servers {
		out.Servers = append(out.Servers, serverCallsPayload{App: s.App, Calls: int(s.Calls), Denied: int(s.Denied), Failed: int(s.Failed)})
	}
	if out.NamesCut, err = h.NamesCut(ctx, since, until); err != nil {
		return decisionsPayload{}, err
	}
	ended, err := h.Sums(ctx, foldApproval, since, until)
	if err != nil {
		return decisionsPayload{}, err
	}
	out.Approvals = approvalsOf(ended)
	if out.Approved, out.ApprovedOther, err = a.approvedTools(ctx, approved, out.Approvals.Approved); err != nil {
		return decisionsPayload{}, err
	}
	if !before {
		return out, nil
	}
	then := since.Add(since.Sub(until))
	calls, err := h.Sums(ctx, hourlyTotal, then, since)
	if err != nil {
		return decisionsPayload{}, err
	}
	out.Before = &beforePayload{Allowed: int(calls[outcomeAllowed]), Approval: int(calls[outcomeApproval]), Denied: int(calls[outcomeDenied])}
	if ended, err = h.Sums(ctx, foldApproval, then, since); err != nil {
		return decisionsPayload{}, err
	}
	endedBefore := approvalsOf(ended)
	out.ApprovalsBefore = &endedBefore
	return out, nil
}

// hourlyBuckets renders the total rows of the hourly count into n buckets
// of an hour from since, oldest first, empty ones included. A row outside
// them or of another outcome counts nowhere.
func hourlyBuckets(rows []store.HourlyRow, since time.Time, n int) []decisionBucketPayload {
	buckets := make([]decisionBucketPayload, n)
	for i := range buckets {
		buckets[i].Start = since.Add(time.Duration(i) * time.Hour)
	}
	for _, r := range rows {
		i := int(r.Hour.Sub(since) / time.Hour)
		if r.Hour.Before(since) || i >= n {
			continue
		}
		b, v := &buckets[i], int(r.N)
		switch r.Outcome {
		case outcomeAllowed:
			b.Allowed += v
		case outcomeApproval:
			b.Approval += v
		case outcomeDenied:
			b.Denied += v
		case foldCatalog:
			b.Catalog += v
		}
	}
	return buckets
}

// approvalsOf answers the holds that ended by how they ended, from the sums
// of the approval rows of the hourly count.
func approvalsOf(sums map[string]int64) approvalsPayload {
	return approvalsPayload{
		Approved: int(sums[string(approval.StateApproved)]),
		Denied:   int(sums[string(approval.StateDenied)]),
		Expired:  int(sums[string(approval.StateExpired)]),
	}
}
