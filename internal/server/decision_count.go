package server

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// The hourly decision count: a job that follows the audit trail with the
// rule of decisionFold and keeps audit_hourly, which the counted views of
// the overview read.
const (
	decisionCountEvery = 5 * time.Second
	// decisionCountSpan is how far back the count reaches: a first pass
	// starts at the first record written in it, and a record dated before
	// it is skipped.
	decisionCountSpan = 62 * 24 * time.Hour
	// decisionCountAhead is how far after now a record may be dated and
	// still be counted.
	decisionCountAhead = time.Hour
	// decisionCountKeep is the age past which the retention janitor deletes
	// an hour of the count.
	decisionCountKeep = 63 * 24 * time.Hour
)

// The lines a pass logs when it cannot count as it should, and the line a
// prune logs when it cannot delete.
const (
	countHoldsDroppedMsg = "The hourly decision count dropped the open approval holds it had stored, because they do not decode. " +
		"Their calls stay counted as they were, and the count goes on with the next records."
	countFailedMsg = "The hourly decision count stopped this pass at a store error. " +
		"The next pass, 5 seconds on, starts again from the last record it stored. If this line repeats, check that the database answers."
	countPruneFailedMsg = "The hourly decision count could not delete its hours older than 63 days. " +
		"The table keeps them until a later pass deletes them. If this line repeats, check that the database answers."
)

// runDecisionCount keeps the hourly decision count, with a first pass at
// once and one every decisionCountEvery. Replicas take no lease for it:
// Apply moves the cursor only from the seq a pass read, so a page is
// counted once, and the replica that comes second ends its pass.
func (a *App) runDecisionCount(ctx context.Context) {
	for {
		a.decisionCountPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(decisionCountEvery):
		}
	}
}

// decisionCountPass counts the records chained after the cursor into
// audit_hourly, a page at a time, and moves the cursor and the open holds
// with each page in the same write. It ends on a short page, when ctx ends,
// when another replica moved the cursor first, or at a store error, which
// it logs. The next pass starts again from the stored cursor and holds, so
// an error loses no record and counts none twice.
func (a *App) decisionCountPass(ctx context.Context) {
	cur, err := a.decisionCursor(ctx)
	if err != nil {
		a.countFailed(ctx, err)
		return
	}
	fold := newDecisionFold(time.Hour, a.approvalMatchWindow())
	if cur.Holds != "" {
		if err := fold.restore([]byte(cur.Holds)); err != nil {
			a.log.Error(countHoldsDroppedMsg, "err", err, "seq", cur.Seq)
		}
	}
	for from := cur.Seq; ctx.Err() == nil; {
		now := time.Now().UTC()
		oldest, newest := now.Add(-decisionCountSpan), now.Add(decisionCountAhead)
		recs, err := a.store.Audit().ListSince(ctx, oldest, from, decisionScanBatch)
		if err != nil {
			a.countFailed(ctx, err)
			return
		}
		if len(recs) == 0 {
			return
		}
		text := 0
		// The holds age by the newest time the page's records carry, not by
		// the wall clock, so a pass that catches up on old records keeps a
		// hold open across a page end as a pass at the head does. The newest
		// time a record of the page was written bounds that clock, so a
		// client record dated ahead of its neighbours does not age them.
		var clock, written time.Time
		for _, rec := range recs {
			text += len(rec.CE)
			if rec.CreatedAt.After(written) {
				written = rec.CreatedAt.UTC()
			}
			ce, ok := decodeDecision(rec.CE)
			if !ok || ce.Time.Before(oldest) || ce.Time.After(newest) {
				continue
			}
			fold.add(rec.Seq, ce)
			if ce.Time.After(clock) {
				clock = ce.Time.UTC()
			}
		}
		if clock.After(written) {
			clock = written
		}
		if clock.After(now) {
			clock = now
		}
		fold.prune(clock)
		deltas := hourlyDeltas(fold.take())
		state, err := fold.state()
		if err == nil {
			// A page moves the cursor even when it counted nothing.
			to := recs[len(recs)-1].Seq
			err = a.store.AuditHourly().Apply(ctx, from, to, deltas, string(state))
			from = to
		}
		if errors.Is(err, store.ErrHourlyCursorMoved) {
			// Another replica counted these records.
			return
		}
		if err != nil {
			a.countFailed(ctx, err)
			return
		}
		// A page shorter than the batch ends the pass, unless the store
		// ended it at its byte bound and more records follow.
		if len(recs) < decisionScanBatch && text < store.AuditPageBytes {
			return
		}
	}
}

// decisionCursor answers the count's cursor. A first pass writes it first:
// one below the first record written in decisionCountSpan, at the newest
// record when none was, and at 0 on an empty trail. The newest record is
// read before the span, so a record chained between the two reads is in
// the span and counted.
func (a *App) decisionCursor(ctx context.Context) (store.HourlyCursor, error) {
	hourly := a.store.AuditHourly()
	cur, err := hourly.Cursor(ctx)
	if err != nil || cur.Found {
		return cur, err
	}
	start, _, err := a.store.Audit().LastHash(ctx)
	if errors.Is(err, store.ErrNotFound) {
		start, err = 0, nil
	}
	if err != nil {
		return cur, err
	}
	first, err := a.store.Audit().FirstSeqSince(ctx, time.Now().Add(-decisionCountSpan))
	if err != nil {
		return cur, err
	}
	if first != 0 {
		start = first - 1
	}
	if err := hourly.Start(ctx, start); err != nil {
		return cur, err
	}
	return hourly.Cursor(ctx)
}

// countFailed logs the store error that ended a pass, unless the end of
// ctx caused it.
func (a *App) countFailed(ctx context.Context, err error) {
	if ctx.Err() == nil {
		a.log.Warn(countFailedMsg, "err", err)
	}
}

// pruneDecisionCount deletes the hours of the count older than
// decisionCountKeep, and logs a warning when the store refuses.
func (a *App) pruneDecisionCount(ctx context.Context) {
	n, err := a.store.AuditHourly().Prune(ctx, time.Now().Add(-decisionCountKeep))
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn(countPruneFailedMsg, "err", err)
		}
	} else if n > 0 {
		a.log.Info("hourly decision count prune", "rows", n)
	}
}

// hourlyDeltas answers the changes of a fold's take as deltas of
// audit_hourly, in chain order, so the names an hour keeps rows for are the
// first that came.
func hourlyDeltas(changes map[foldKey]foldCount) []store.HourlyDelta {
	out := make([]store.HourlyDelta, 0, len(changes))
	for k, c := range changes {
		out = append(out, store.HourlyDelta{Kind: k.Kind, Hour: k.At, App: k.App, Tool: k.Tool, Outcome: k.Outcome, N: c.N, LastSeq: c.LastSeq})
	}
	slices.SortFunc(out, func(x, y store.HourlyDelta) int {
		return cmp.Or(cmp.Compare(x.LastSeq, y.LastSeq), x.Hour.Compare(y.Hour), cmp.Compare(x.Kind, y.Kind),
			cmp.Compare(x.App, y.App), cmp.Compare(x.Tool, y.Tool), cmp.Compare(x.Outcome, y.Outcome))
	})
	return out
}
