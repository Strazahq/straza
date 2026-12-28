package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// auditGapMarkKey is the settings key of the mark up to which events_outbox
// was compared with audit_log.
const auditGapMarkKey = "audit.outbox_checked"

const (
	// auditGapEvery is the pause between two passes.
	auditGapEvery = 5 * time.Minute
	// auditGapAge is how old a row is before a pass reads it. A row gets its
	// created_at before its transaction commits, so a younger one may still
	// appear behind the mark.
	auditGapAge = 2 * time.Minute
	// auditGapTries is how often a missing record is sent again.
	auditGapTries = 3
	// auditClockSlack is how far the clocks of two replicas may stand apart,
	// as the requirements page says. A mark within it of the newest row a
	// pass may read is the work of a replica whose clock runs a little ahead.
	auditClockSlack = time.Minute
	// auditClockBack is how far the clock may be set back between two passes
	// of a replica before the later one starts from the beginning.
	auditClockBack = 5 * time.Second
	// auditGapLate is how old the mark gets before a Warn line says that
	// events_outbox grows, and how long the next such line waits.
	auditGapLate = time.Hour
)

// The lines of a pass: what it sent again, a record it gave up, a fault that
// ended it, and a mark that stays behind, with its age.
const (
	auditResentMsg = "The event bus lost audit records that it had confirmed, so strazad sent them again from its database. " +
		"This happens after a power failure of the NATS node, when its volume was replaced, or when the audit stream was full (events.auditStreamMaxBytes). " +
		"The records land at the end of the audit log with their own time."
	auditGaveUpMsg = "An audit record does not reach the audit log. strazad sent it three times and gave up. " +
		"NATS lost it each time, so check the NATS server, its volume and events.auditStreamMaxBytes."
	auditCompareFailedMsg = "The audit log could not be compared with the records that strazad sent. " +
		"The next pass, five minutes on, tries again. If this line repeats, check that the database and NATS answer."
	auditCompareLateMsg = "strazad has not been able to compare the audit records it sent with the audit log for %s. " +
		"Either records still wait for NATS, or the audit log is behind. " +
		"Until then strazad keeps the copies in events_outbox, so that table grows. " +
		"If this line repeats, check that NATS answers and the load on Postgres."
)

// errAuditLeaseGone ends a pass whose replica no longer has the lease, for
// example because it was frozen for longer than the lease lasts.
var errAuditLeaseGone = errors.New("server: another replica has the lease of the audit comparison")

// auditGaps finds the audit records that the event bus confirmed and lost
// before the chain consumer took them, and has the relay send them again. A
// row of events_outbox counts as published once the bus confirmed it, but
// NATS writes its files to the disk only every two minutes, so a power
// failure or a new volume loses confirmed messages. One pass runs at a time,
// under the lease leaseAuditGaps.
type auditGaps struct {
	app    *App
	holder string        // the name under which this replica has the lease
	wait   time.Duration // how long a pass waits for the chain consumer to catch up
	batch  int           // the rows of one read
	// longest is how long a pass goes on to its next batch. A first pass over
	// a large outbox then ends with the mark it reached, before the deadline
	// of its lease would end it as a fault.
	longest time.Duration
	tries   map[string]gapTry
	// since is when this replica ran its first pass, from which the age counts
	// while nothing was compared yet, and warned is when the line about the
	// age was written last.
	since, warned time.Time
	// started carries a reading of the monotonic clock, which nobody sets,
	// and ahead is how far the clock had moved ahead of that one by the last
	// pass that came to read rows.
	started time.Time
	ahead   time.Duration
}

// gapTry is what is known of a row that was sent again: its created_at and
// how often it was sent. A row that was given up counts more than
// auditGapTries.
type gapTry struct {
	at   time.Time
	sent int
}

func (a *App) newAuditGaps() *auditGaps {
	return &auditGaps{app: a, holder: a.instance, wait: 30 * time.Second, batch: 1000, longest: auditGapEvery, tries: map[string]gapTry{}, started: time.Now()}
}

// runAuditGaps compares events_outbox with audit_log every five minutes on
// the one replica that holds the lease, because two would send a record
// twice and count it twice.
func (a *App) runAuditGaps(ctx context.Context) {
	gaps := a.newAuditGaps()
	a.leasedLoop(ctx, leaseAuditGaps, auditGapEvery, func() bool { return gaps.turn(ctx, time.Now()) })
}

// turn runs one pass as of now when this replica has the lease, and answers
// whether rows are left. A replica without the lease takes its age off the
// metrics, because the one that has it exports its own.
func (g *auditGaps) turn(ctx context.Context, now time.Time) bool {
	more := false
	if !leasedPass(ctx, g.app.store.Leases(), leaseAuditGaps, g.holder, now, auditGapEvery, func(ctx context.Context) { more = g.pass(ctx, now) }) {
		g.app.metrics.AuditCompared(time.Time{})
	}
	return more
}

// pass runs one comparison as of now, logs what it did, one line for all the
// records it sent again and one for a fault, and answers whether it ended at
// its time limit with rows left. A chain consumer that is behind is no fault,
// and /readyz does not report one either, because it fails only on a run of
// errors. Such a consumer holds the mark back, so the age of the mark is what
// tells an operator (sayAge).
func (g *auditGaps) pass(ctx context.Context, now time.Time) bool {
	started := time.Now()
	first := g.since.IsZero()
	if first {
		g.since = now
	}
	resent, more, err := g.compare(ctx, now)
	if resent > 0 {
		g.app.metrics.AuditResent(resent)
		g.app.log.Warn(auditResentMsg, "records", resent)
	}
	if errors.Is(err, errAuditLeaseGone) {
		g.app.metrics.AuditCompared(time.Time{})
		return false
	}
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		g.app.log.Warn(auditCompareFailedMsg, "err", err)
	}
	// At a start a record of long ago may still wait for the relay, which
	// sends it a moment after the first pass ended before it. So that pass
	// says nothing of the age, unless the comparison had auditGapLate already.
	early := first && now.Sub(g.started) < auditGapLate
	g.sayAge(ctx, now.Add(time.Since(started)), resent > 0 || early)
	return more
}

// sayAge exports how old the stored mark is at now, and logs it once it is
// older than auditGapLate, at most once in that time. quiet leaves the line
// out, for the first pass after a start and for a pass that just sent records
// again, whose mark stands before an old loss while nothing is behind. A mark
// that cannot be read leaves both as they are.
func (g *auditGaps) sayAge(ctx context.Context, now time.Time, quiet bool) {
	mark, err := storedOutboxMark(ctx, g.app.store.Settings())
	if err != nil {
		return
	}
	at := mark.At
	if at.IsZero() {
		at = g.since
	}
	g.app.metrics.AuditCompared(at)
	if age := now.Sub(at); !quiet && age > auditGapLate && now.Sub(g.warned).Abs() >= auditGapLate {
		g.warned = now
		g.app.log.Warn(fmt.Sprintf(auditCompareLateMsg, age.Round(time.Minute)))
	}
}

// compare reads the published audit rows from the stored mark up to
// auditGapAge before now, batch by batch, and makes those unpublished whose
// record the event bus lost. It stores the mark after each batch, never past
// the first row it made unpublished. It answers how many those are, and
// whether it ended at its time limit with rows left.
func (g *auditGaps) compare(ctx context.Context, now time.Time) (resent int, more bool, err error) {
	outbox := g.app.store.Outbox()
	at, err := storedOutboxMark(ctx, g.app.store.Settings())
	if err != nil {
		return 0, false, err
	}
	until := now.Add(-auditGapAge).UTC().Truncate(time.Microsecond)
	// A clock that ran ahead stored this mark, and the rows written since then
	// lie before it without having been compared. The mark lies in the future,
	// or it no longer does and the clock of this replica went back since its
	// last pass. The pass starts again from the beginning, since reading a row
	// twice is harmless, and it stores that at once, because the retention
	// deletes up to the stored mark.
	ahead := now.Round(0).Sub(g.started.Round(0)) - now.Sub(g.started)
	if at.At.After(until.Add(auditClockSlack)) || g.ahead-ahead > auditClockBack {
		at = store.OutboxMark{}
		if err := g.storeMark(ctx, at); err != nil {
			return 0, false, err
		}
	}
	g.ahead = ahead
	// A row keeps its created_at when the relay sends it late. The mark must
	// not pass one that still waits, whether the bus is down or this pass
	// sent it again, because no later pass would compare it.
	waiting, err := outbox.OldestWaitingAudit(ctx)
	if err != nil {
		return 0, false, err
	}
	if !waiting.IsZero() && !waiting.After(until) {
		until = waiting.Add(-time.Microsecond)
	}

	held := false
	for began := time.Now(); ; {
		page, err := outbox.UnchainedAfter(ctx, at, until, g.batch)
		if err != nil {
			return resent, false, err
		}
		lost, judged, err := g.judge(ctx, page.Rows)
		if err != nil || !judged {
			return resent, false, err
		}
		sent, first, err := g.sendAgain(ctx, lost)
		resent += sent
		if err != nil {
			return resent, false, err
		}
		if !held {
			mark := page.Last
			if !page.More && until.After(mark.At) {
				mark = store.OutboxMark{At: until}
			}
			if held = !first.IsZero(); held {
				mark = store.OutboxMark{At: first}
			}
			if err := g.storeMark(ctx, mark); err != nil {
				return resent, false, err
			}
			// A row before the mark is chained or was given up.
			maps.DeleteFunc(g.tries, func(_ string, t gapTry) bool { return t.at.Before(mark.At) })
		}
		if !page.More {
			return resent, false, nil
		}
		if time.Since(began) >= g.longest {
			return resent, true, nil
		}
		at = page.Last
	}
}

// judge answers which of the rows missing are lost, and false when that
// cannot be said yet. A record that is not in audit_log may still wait on
// the stream, so the rows are looked up again once the chain consumer has
// taken everything the stream held.
func (g *auditGaps) judge(ctx context.Context, missing []store.UnchainedRow) ([]store.UnchainedRow, bool, error) {
	if len(missing) == 0 {
		return nil, true, nil
	}
	caughtUp, err := g.app.bus.AuditChained(ctx, g.wait)
	if err != nil || !caughtUp {
		return nil, false, err
	}
	ids := make([]string, len(missing))
	for i, row := range missing {
		ids[i] = row.ID
	}
	lost, err := g.app.store.Outbox().Unchained(ctx, ids)
	return lost, err == nil, err
}

// sendAgain makes the rows lost unpublished, so that the relay takes them
// within a second. It answers how many it did and the created_at of the
// oldest of them, zero when it sent none. A row counts a try only here, so a
// pass that runs while the row still waits for the relay is none. A row that
// was sent again auditGapTries times is given up instead: it leaves one Error
// line, counts as a lost record and holds the mark no longer.
func (g *auditGaps) sendAgain(ctx context.Context, lost []store.UnchainedRow) (int, time.Time, error) {
	var ids []string
	var first time.Time
	for _, row := range lost {
		if g.tries[row.ID].sent >= auditGapTries {
			continue
		}
		ids = append(ids, row.ID)
		if first.IsZero() || row.CreatedAt.Before(first) {
			first = row.CreatedAt
		}
	}
	n, err := g.app.store.Outbox().MarkUnpublished(ctx, ids)
	if err != nil {
		return 0, first, err
	}
	for _, row := range lost {
		try := gapTry{at: row.CreatedAt, sent: g.tries[row.ID].sent + 1}
		g.tries[row.ID] = try
		if try.sent == auditGapTries+1 {
			g.app.audit.lost.Add(1)
			g.app.log.Error(auditGaveUpMsg, "outbox", row.ID, "type", row.Subject)
		}
	}
	return n, first, nil
}

// storedOutboxMark answers the mark up to which every published audit row
// of events_outbox is in audit_log or was given up, and the zero mark when
// nothing was compared yet.
func storedOutboxMark(ctx context.Context, settings store.SettingsRepo) (store.OutboxMark, error) {
	raw, err := settings.Get(ctx, auditGapMarkKey)
	if errors.Is(err, store.ErrNotFound) {
		return store.OutboxMark{}, nil
	}
	if err != nil {
		return store.OutboxMark{}, err
	}
	var mark store.OutboxMark
	if err := json.Unmarshal([]byte(raw), &mark); err != nil {
		return store.OutboxMark{}, fmt.Errorf("the setting %s does not read: %w", auditGapMarkKey, err)
	}
	return mark, nil
}

// storeMark stores the mark, and answers errAuditLeaseGone, having stored
// nothing, when another replica has taken the lease.
func (g *auditGaps) storeMark(ctx context.Context, mark store.OutboxMark) error {
	raw, err := json.Marshal(mark)
	if err != nil {
		return err
	}
	held, err := g.app.store.Leases().SetWhileHeld(ctx, leaseAuditGaps, g.holder, auditGapMarkKey, string(raw))
	if err == nil && !held {
		return errAuditLeaseGone
	}
	return err
}

// pruneOutbox deletes the published audit rows of events_outbox that are
// older than cutoff and answers how many. A row that no pass has compared
// yet stays at any age, because it is the last copy of its record when the
// event bus lost it, and nothing is deleted before the first pass.
func (a *App) pruneOutbox(ctx context.Context, cutoff time.Time) (int64, error) {
	mark, err := storedOutboxMark(ctx, a.store.Settings())
	if err != nil {
		return 0, err
	}
	if mark.At.Before(cutoff) { // the zero mark, before the first pass, too
		cutoff = mark.At
	}
	return a.store.Outbox().PruneBulkPublished(ctx, cutoff)
}
