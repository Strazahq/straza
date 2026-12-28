package server

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/store"
)

// The call follower: a job that follows the audit log with a cursor of its
// own and stores which records are the tool calls of a session, so a
// recorded conversation is listed with its calls and opened with their
// records without a search of the log.
const (
	callFollowEvery = 5 * time.Second
	// callFollowBatch is how many sessions one step files and how many
	// conversations one step counts again.
	callFollowBatch = 500
	// callMatchWindow bounds how long after its request a decision still
	// answers an approval. It is MATCH_WINDOW_MS of the console, in
	// web/ui/src/lib/session-activity.ts, whatever the hold is set to, so a
	// list and an opened conversation count alike.
	callMatchWindow = 10 * time.Minute
)

// The lines a pass logs when the store refuses it, and the retention
// janitor when it cannot delete the calls or the turns.
const (
	callFollowFailedMsg = "The tool calls of recorded conversations stopped being read from the audit log at a store error. " +
		"The next pass, 5 seconds on, goes on from the last record it stored. If this line repeats, check that the database answers."
	callPruneFailedMsg = "The stored tool calls older than governance.captureRetention could not be deleted. " +
		"The next pass, one hour on, tries again. If this line repeats, check that the database answers."
	turnPurgeFailedMsg = "The recorded prompts and replies older than governance.captureRetention could not be deleted. " +
		"The next pass, one hour on, tries again. If this line repeats, check that the database answers."
)

// runCallFollow follows the audit log for the tool calls of the recorded
// conversations, with a first pass at once and one every callFollowEvery.
// Replicas take no lease for it: Apply moves the cursor only from the seq a
// pass read, so a page is counted once, and the replica that comes second
// ends its pass.
func (a *App) runCallFollow(ctx context.Context) {
	for {
		a.callFollowPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(callFollowEvery):
		}
	}
}

// callFollowPass runs one pass of the follower. A pass that another replica
// overtook and one that the end of ctx stopped log nothing. The next pass
// goes on from the stored cursor, so no call is lost and none counts twice.
func (a *App) callFollowPass(ctx context.Context) {
	err := a.followCalls(ctx)
	if err != nil && !errors.Is(err, store.ErrCallCursorMoved) && ctx.Err() == nil {
		a.log.Warn(callFollowFailedMsg, "err", err)
	}
}

// followCalls gives every recorded session a conversation, stores the calls
// chained after the cursor a page at a time, and counts the conversations
// again whose counts went wrong. While nothing is recorded it keeps no
// cursor and reads no record.
func (a *App) followCalls(ctx context.Context) error {
	if err := untilShort(func() (int, error) { return a.store.ConversationList().File(ctx, callFollowBatch) }); err != nil {
		return err
	}
	calls := a.store.SessionCalls()
	oldest, recorded, err := a.store.ConversationList().OldestTurn(ctx)
	if err != nil {
		return err
	}
	from, found, err := calls.Cursor(ctx)
	if err != nil {
		return err
	}
	if !recorded {
		if found {
			return calls.Stop(ctx)
		}
		return nil
	}
	if !found {
		if from, err = a.startCallCursor(ctx, oldest); err != nil {
			return err
		}
	}
	if err := a.followPages(ctx, from); err != nil {
		return err
	}
	return untilShort(func() (int, error) { return calls.Recount(ctx, callFollowBatch) })
}

// untilShort runs step until it answers fewer than callFollowBatch.
func untilShort(step func() (int, error)) error {
	for {
		if n, err := step(); err != nil || n < callFollowBatch {
			return err
		}
	}
}

// startCallCursor writes the first cursor and answers it: one below the
// first record chained since the oldest recorded turn, at the newest record
// when none was, and 0 on an empty audit log. So the first pass after an
// upgrade reads the calls of every conversation that is still stored. The
// time of that turn is a client's. Its clock can be fast, so the start is
// that much earlier, and it can be far behind, so the start is no earlier
// than the retention keeps a call. The newest record is read before the
// other, so a record chained between the two reads is not passed over.
// ErrCallCursorMoved says that another replica removed the cursor again.
func (a *App) startCallCursor(ctx context.Context, oldest time.Time) (int64, error) {
	if kept := time.Now().Add(-a.cfg.EffectiveCaptureRetention()); oldest.Before(kept) {
		oldest = kept
	}
	seq, _, err := a.store.Audit().LastHash(ctx)
	if errors.Is(err, store.ErrNotFound) {
		seq, err = 0, nil
	}
	if err != nil {
		return 0, err
	}
	first, err := a.store.Audit().FirstSeqSince(ctx, oldest.Add(-events.ClientAhead))
	if err != nil {
		return 0, err
	}
	if first != 0 {
		seq = first - 1
	}
	if err := a.store.SessionCalls().Start(ctx, seq); err != nil {
		return 0, err
	}
	seq, found, err := a.store.SessionCalls().Cursor(ctx)
	if err == nil && !found {
		err = store.ErrCallCursorMoved
	}
	return seq, err
}

// followPages stores the calls of the records after from, page by page, and
// moves the cursor with each page in the same write. It ends with a page
// that is shorter than the batch, unless the store ended that page at its
// byte bound and more records follow.
func (a *App) followPages(ctx context.Context, from int64) error {
	for {
		recs, err := a.store.Audit().ListSince(ctx, time.Time{}, from, decisionScanBatch)
		if err != nil || len(recs) == 0 {
			return err
		}
		to := recs[len(recs)-1].Seq
		// Records are read a second time when the cursor starts anew. What is
		// stored of them stays, and a request among them that still waits
		// comes back in waiting, so none of them is paired twice.
		stored, err := a.store.SessionCalls().Stored(ctx, from, to)
		if err != nil {
			return err
		}
		page := slices.DeleteFunc(readCalls(recs), func(r callRecord) bool {
			_, again := slices.BinarySearch(stored, r.seq)
			return again
		})
		var waiting []store.SessionCall
		if since, ok := waitingSince(page); ok {
			if waiting, err = a.store.SessionCalls().Waiting(ctx, since); err != nil {
				return err
			}
		}
		calls, answered := classifyCalls(page, waiting)
		// A page moves the cursor even when it holds no call.
		if err := a.store.SessionCalls().Apply(ctx, from, to, calls, answered); err != nil {
			return err
		}
		from = to
		text := 0
		for _, rec := range recs {
			text += len(rec.CE)
		}
		if len(recs) < decisionScanBatch && text < store.AuditPageBytes {
			return nil
		}
	}
}

// callsBehind reports whether the counts of tool calls can still grow
// without a new call: something is recorded, and the follower is behind the
// audit log by countBehind's rule. A follower with no cursor yet counts as
// behind.
func (a *App) callsBehind(ctx context.Context) (bool, error) {
	if _, recorded, err := a.store.ConversationList().OldestTurn(ctx); err != nil || !recorded {
		return false, err
	}
	seq, found, err := a.store.SessionCalls().Cursor(ctx)
	if err != nil {
		return false, err
	}
	cur := store.HourlyCursor{Seq: seq, Found: found}
	next, err := a.firstUncounted(ctx, cur)
	return countBehind(cur, next, time.Now()), err
}

// purgeTranscripts deletes the tool calls chained before cutoff and then
// the turns recorded before it. The calls go first, so the recount that
// follows the purge of the turns no longer sees them.
func (a *App) purgeTranscripts(ctx context.Context, cutoff time.Time) {
	if n, err := a.store.SessionCalls().Prune(ctx, cutoff); err != nil {
		if ctx.Err() == nil {
			a.log.Warn(callPruneFailedMsg, "err", err)
		}
	} else if n > 0 {
		a.log.Info("session calls retention purge", "calls", n)
	}
	if n, err := a.store.Conversations().PurgeBefore(ctx, cutoff); err != nil {
		if ctx.Err() == nil {
			a.log.Warn(turnPurgeFailedMsg, "err", err)
		}
	} else if n > 0 {
		a.log.Info("transcript retention purge", "turns", n)
	}
}
