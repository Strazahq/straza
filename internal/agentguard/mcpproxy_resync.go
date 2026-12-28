package agentguard

import (
	"context"
	"math/rand/v2"
	"sync/atomic"
	"time"
)

// scheduleResync defers a resync to a random point within [0, jitterMax) and
// folds a burst of notifications into one run. A single binding edit or policy
// activation broadcasts list_changed to every live session at once; re-listing
// the instant it arrives would put the whole fleet on the gateway together, and
// the go-sdk server re-notifies per AddTool/RemoveTools, so one logical change
// often lands as several notifications. The pending flag coalesces the burst;
// the jitter spreads the herd. jitterMax == 0 still defers through AfterFunc(0)
// (asynchronous but immediate), so the handler never lists inline. A
// notification before the stdio server exists is dropped, because the boot
// resync after serve lists the catalog anyway.
//
// The list says that nobody asked for it (periodically), also the one after a
// call, whose session is live then. So a change for everybody starts no
// session for each window that nobody uses.
func (p *mcpProxy) scheduleResync() {
	p.mu.Lock()
	if p.resyncPending || p.resyncStopped || p.srv == nil {
		p.mu.Unlock()
		return
	}
	p.resyncPending = true
	ctx := p.ctx
	p.timers.Add(1)
	p.mu.Unlock()

	delay := time.Duration(0)
	if p.jitterMax > 0 {
		delay = rand.N(p.jitterMax) // #nosec G404 -- herd-spreading jitter, not a security boundary
	}
	time.AfterFunc(delay, func() {
		defer p.timers.Done()
		p.mu.Lock()
		p.resyncPending = false
		p.mu.Unlock()
		if ctx.Err() != nil {
			return // proxy shut down while the timer was armed
		}
		// Clear pending BEFORE listing so a notification arriving during the
		// walk schedules the next pass rather than being dropped.
		p.resync(periodically(ctx))
	})
}

// stopResyncs refuses every later scheduled resync and waits for the armed
// ones, so shutdown leaves no stray resync goroutine behind.
func (p *mcpProxy) stopResyncs() {
	p.mu.Lock()
	p.resyncStopped = true
	p.mu.Unlock()
	p.timers.Wait()
}

// defaultIdleEvery is how often a bridge that has a list to catch up on asks for
// it. The service answers from memory while the window is idle, so this costs
// strazad nothing, and the person who comes back has the new tools soon.
const defaultIdleEvery = 30 * time.Second

// missed says whether the bridge has a list to catch up on: its window was
// idle when it asked for something, and no list has succeeded since. While
// that is so the periodic loop asks every idleEvery. The first try after
// somebody worked in the window finds a live session.
type missed struct {
	idles  atomic.Uint64 // how often the window was found idle
	listed atomic.Uint64 // idles when the last list that succeeded began
	lists  atomic.Int64  // the lists that run now
	wake   chan struct{} // tells the periodic loop that the window turned out idle
}

// behind reports whether there is a list to catch up on.
func (m *missed) behind() bool { return m.idles.Load() != m.listed.Load() }

// found notes that the window is idle.
func (m *missed) found() {
	if m.idles.Add(1)-1 != m.listed.Load() {
		return // the loop knows
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// giveUp ends the tries and reports whether there was a list to catch up on.
func (m *missed) giveUp() bool {
	n := m.idles.Load()
	return m.listed.Swap(n) != n
}

// listing notes that a list begins. The function it returns notes how the list
// ended. What the bridge missed after the list began is not in it.
func (m *missed) listing() func(ok bool) {
	n := m.idles.Load()
	m.lists.Add(1)
	return func(ok bool) {
		m.lists.Add(-1)
		if ok {
			m.listed.Store(n)
		}
	}
}

// runPeriodicResync is the backstop for notifications that never arrived. The
// SSE hub drops on slow consumers by design and has no resumability, so a proxy
// can miss a list_changed outright; this loop re-lists on a jittered interval so
// the mirror converges regardless. While the bridge has a list to catch up on
// (missed) it asks every idleEvery instead, but not beside a call or another
// list. It has one timer and runs until ctx ends.
func (p *mcpProxy) runPeriodicResync(ctx context.Context) {
	for {
		every := p.periodicEvery
		if p.periodicJitter > 0 {
			every += rand.N(p.periodicJitter) // #nosec G404 -- herd-spreading jitter, not a security boundary
		}
		behind := p.missed.behind()
		if behind {
			every = p.idleEvery
		}
		timer := time.NewTimer(every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.missed.wake:
			timer.Stop()
		case <-timer.C:
			if !behind || p.calls.Load() == 0 && p.missed.lists.Load() == 0 {
				p.resync(periodically(ctx))
			}
		}
	}
}
