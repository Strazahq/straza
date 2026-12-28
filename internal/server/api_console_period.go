package server

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// The refusals of the from and to parameters of the overview.
const (
	overviewPeriodWindowMsg = "window does not combine with from and to, and this request sent both. " +
		"Send window alone, or send from and to without it."
	overviewPeriodPairMsg = "from and to go together, and this request sent only one of them. " +
		"Send both, or leave both out to read the last 24 hours."
	overviewPeriodOldMsg = "from is more than 62 days ago, and Straza keeps these counts for 62 days. " +
		"Send a later from."
	overviewPeriodOrderMsg = "from must be an hour or more before to, and not in the future. " +
		"Send the start of the period as from and its end as to, such as from=2026-12-01T00:00:00Z and to=2026-12-08T00:00:00Z."
)

// ownPeriodMax bounds the periods of the readers' own that ownPeriods holds,
// because a reader chooses them.
const ownPeriodMax = 16

// overviewPeriod is what one read of the overview counts: the window of its
// parameter, or with since and until the hours of a period of the reader's
// own, which start at or after since and before until.
type overviewPeriod struct {
	window       string
	since, until time.Time
}

// own reports whether p is a period of the reader's own.
func (p overviewPeriod) own() bool { return !p.until.IsZero() }

// overviewPeriodOf reads the period the request asks for at now. An hour
// belongs to a period of the reader's own when it starts in it, so a day of
// a zone that is half an hour off UTC holds 24 of them, and the period ends
// with the current hour when to lies later. On a refusal the answer is
// written here and ok is false.
func overviewPeriodOf(w http.ResponseWriter, r *http.Request, now time.Time) (p overviewPeriod, ok bool) {
	q := r.URL.Query()
	p.window = q.Get("window")
	if _, counted := countedHours[p.window]; !counted && p.window != overviewWindowHour {
		apiError(w, http.StatusBadRequest, overviewWindowMsg)
		return p, false
	}
	hasFrom, hasTo := q.Get("from") != "", q.Get("to") != ""
	if !hasFrom && !hasTo {
		return p, true
	}
	from, ok := queryTime(w, r, "from")
	if !ok {
		return p, false
	}
	to, ok := queryTime(w, r, "to")
	if !ok {
		return p, false
	}
	hourUp := func(t time.Time) time.Time { return t.Add(time.Hour - 1).Truncate(time.Hour) }
	since, until := hourUp(from), hourUp(to)
	if end := now.UTC().Truncate(time.Hour).Add(time.Hour); until.After(end) {
		until = end
	}
	msg := ""
	switch {
	case p.window != "":
		msg = overviewPeriodWindowMsg
	case !hasFrom || !hasTo:
		msg = overviewPeriodPairMsg
	case !since.Before(until):
		msg = overviewPeriodOrderMsg
	case from.Before(now.Add(-decisionCountSpan)):
		msg = overviewPeriodOldMsg
	}
	if msg != "" {
		apiError(w, http.StatusBadRequest, msg)
		return p, false
	}
	p.since, p.until = since, until
	return p, true
}

// ownPeriods holds the counted blocks of the periods of the readers' own,
// each for decisionsCacheTTL and at most ownPeriodMax at once. Its mutex is
// held across the reads, so these periods cost the database one read at a
// time, however many a reader asks for.
type ownPeriods struct {
	mu   sync.Mutex
	held map[overviewPeriod]ownBlock
}

// ownBlock is the block of one period and when it was read.
type ownBlock struct {
	at    time.Time
	block decisionsPayload
}

// ownPeriodBlock answers countedRead of p from ownPeriods. The count of the
// period before is part of it when that period lies in the days the count
// covers as well.
func (a *App) ownPeriodBlock(ctx context.Context, p overviewPeriod) (decisionsPayload, error) {
	c := &a.decisions.own
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC()
	if b, ok := c.held[p]; ok && now.Sub(b.at) < decisionsCacheTTL {
		return b.block, nil
	}
	before := !p.since.Add(p.since.Sub(p.until)).Before(now.Add(-decisionCountSpan))
	out, err := a.countedRead(ctx, p.since, p.until, before)
	if err != nil {
		return decisionsPayload{}, err
	}
	var oldest overviewPeriod
	for k, b := range c.held {
		if now.Sub(b.at) >= decisionsCacheTTL {
			delete(c.held, k)
		} else if !oldest.own() || b.at.Before(c.held[oldest].at) {
			oldest = k
		}
	}
	if len(c.held) >= ownPeriodMax {
		delete(c.held, oldest)
	}
	if c.held == nil {
		c.held = map[overviewPeriod]ownBlock{}
	}
	c.held[p] = ownBlock{at: now, block: out}
	return out, nil
}
