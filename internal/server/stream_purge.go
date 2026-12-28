package server

import (
	"context"
	"errors"
	"time"

	"github.com/strazahq/straza/internal/spine"
)

// streamPurgeEvery is the pause between two passes over NATS.
const streamPurgeEvery = time.Hour

// The lines of a pass that could not delete a copy of the recorded text:
// the one on the audit stream and the one among the parked events.
const (
	streamPurgeFailedMsg = "The recorded prompts and replies older than governance.captureRetention could not be deleted from the message stream. " +
		"The next pass, one hour on, tries again. If this line repeats, check that NATS is reachable and that its user may delete messages of the stream STRAZA_AUDIT."
	parkedPurgeFailedMsg = "The recorded prompts and replies older than governance.captureRetention could not be deleted from the parked events of the sinks. " +
		"The next pass, one hour on, tries again. If this line repeats, check that NATS is reachable and that its user may delete messages of the stream STRAZA_DEADLETTER."
)

// runStreamPurge deletes old recorded text from NATS every hour on the
// one replica that holds the lease. Each delete makes the NATS server load
// the part of the stream around the message, so two passes at once cost it
// the memory twice and delete no message more.
func (a *App) runStreamPurge(ctx context.Context) {
	a.leasedLoop(ctx, leaseStreamPurge, streamPurgeEvery, func() bool {
		a.streamPurgeTurn(ctx, time.Now())
		return false
	})
}

// streamPurgeTurn runs one pass as of now when this replica has the
// lease, and answers whether it did.
func (a *App) streamPurgeTurn(ctx context.Context, now time.Time) bool {
	return leasedPass(ctx, a.store.Leases(), leaseStreamPurge, a.instance, now, streamPurgeEvery, func(ctx context.Context) {
		a.purgeStreams(ctx, now.Add(-a.cfg.EffectiveCaptureRetention()))
	})
}

// purgeStreams deletes the recorded text from before cutoff from the audit
// stream and from the parked events of the sinks, which hold copies of it,
// so they keep it no longer than the turns are kept.
func (a *App) purgeStreams(ctx context.Context, cutoff time.Time) {
	if n, err := a.bus.PurgeCaptured(ctx, cutoff); err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		a.log.Warn(streamPurgeFailedMsg, "err", err)
	} else if n > 0 {
		a.log.Info("audit stream retention purge", "messages", n)
	}
	if n, err := spine.PurgeCapturedDeadLetters(ctx, a.bus, cutoff); err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		a.log.Warn(parkedPurgeFailedMsg, "err", err)
	} else if n > 0 {
		a.log.Info("parked recordings retention purge", "events", n)
	}
}
