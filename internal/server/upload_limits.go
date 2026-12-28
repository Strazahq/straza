package server

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// The limits of the files a strazad passes on at once, all fixed. Each one is
// small beside what a processor and a pod of the default size can do, so that
// files never keep the decisions waiting.
const (
	uploadsPerProc  = 16      // files on their way for each processor
	uploadsPerUser  = 2       // of one person or agent
	uploadBytesProc = 50e6    // bytes a second for each processor, all files together
	uploadMinBytes  = 1e6     // bytes that must arrive in each uploadWindow
	uploadCharge    = 2 << 20 // what one file holds of the memory budget, whatever its size
)

// uploadWindow is the time in which uploadMinBytes must arrive.
const uploadWindow = time.Minute

// The refusals of a request with files that this strazad has no room for,
// before its body is read, and uploadsFullLog the operator's Warn line, at most
// once a minute, which takes the slots.
const (
	uploadBusyMsg  = "The Straza server is busy with other files, so nothing was sent. Call the tool again in a few seconds."
	uploadTwoMsg   = "Two of your files are being sent already, so this one was not. Call the tool again when one of them is done."
	uploadsFullLog = "strazad refused a file, because all %d upload slots are taken. If this line repeats, give strazad more processors or add replicas."
)

// uploads are the requests with files that this strazad passes on.
type uploads struct {
	max    int
	pace   pacer
	window time.Duration
	log    *slog.Logger

	mu       sync.Mutex
	users    map[string]int
	running  map[*upload]struct{}
	n        int
	closed   bool
	warnedAt time.Time // when uploadsFullLog was last written
}

// newUploads answers the limits for a strazad on procs processors.
func newUploads(procs int, log *slog.Logger) *uploads {
	return &uploads{max: max(procs, 1) * uploadsPerProc, pace: pacer{rate: float64(max(procs, 1)) * uploadBytesProc},
		window: uploadWindow, log: log, users: map[string]int{}, running: map[*upload]struct{}{}}
}

// take takes a slot for a request of the user userID and answers how it is
// given back, or the refusal when the server or the person has none left. A
// strazad that stops takes no more.
func (s *uploads) take(userID string) (release func(), refusal string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.users[userID] >= uploadsPerUser:
		return nil, uploadTwoMsg
	case s.closed:
		return nil, uploadBusyMsg
	case s.n >= s.max:
		if now := time.Now(); now.Sub(s.warnedAt) >= time.Minute {
			s.warnedAt = now
			s.log.Warn(fmt.Sprintf(uploadsFullLog, s.max))
		}
		return nil, uploadBusyMsg
	}
	s.n++
	s.users[userID]++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.n--
		if s.users[userID]--; s.users[userID] == 0 {
			delete(s.users, userID)
		}
	}), ""
}

// run counts u as moving bytes until the func it answers is called, so that
// close reaches it. An upload that starts while strazad stops is cut at once.
func (s *uploads) run(u *upload) (done func()) {
	s.mu.Lock()
	s.running[u] = struct{}{}
	closed := s.closed
	s.mu.Unlock()
	if closed {
		u.cut()
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.running, u)
	}
}

// close cuts every upload when strazad stops, because one can take hours and
// the stop waits for its requests a few seconds only.
func (s *uploads) close() {
	s.mu.Lock()
	s.closed = true
	all := make([]*upload, 0, len(s.running))
	for u := range s.running {
		all = append(all, u)
	}
	s.mu.Unlock()
	for _, u := range all {
		u.cut()
	}
}

// pacer spreads the bytes of all files over time, rate bytes a second.
type pacer struct {
	rate float64

	mu   sync.Mutex
	next time.Time // when the bytes given out so far are due
}

// paceSlack is how far the bytes may run ahead of the clock before a reader
// sleeps, because a sleep of microseconds takes far longer than it says.
const paceSlack = 5 * time.Millisecond

// wait counts n bytes and sleeps until they are due or ctx ends.
func (p *pacer) wait(ctx context.Context, n int) {
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	p.next = p.next.Add(time.Duration(float64(n) / p.rate * float64(time.Second)))
	ahead := p.next.Sub(now)
	p.mu.Unlock()
	if ahead <= paceSlack {
		return
	}
	t := time.NewTimer(ahead)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// uploadWatch ends an upload that moves less than uploadMinBytes in a window.
// A new window begins with each uploadMinBytes that arrived.
type uploadWatch struct {
	window time.Duration
	slow   func()

	mu    sync.Mutex
	timer *time.Timer // nil before begin and after end
	since time.Time
	got   int64
}

// begin starts the first window.
func (w *uploadWatch) begin() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.since = time.Now()
	w.timer = time.AfterFunc(w.window, w.fire)
}

// moved counts n bytes that arrived.
func (w *uploadWatch) moved(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer == nil {
		return
	}
	if w.got += int64(n); w.got >= uploadMinBytes {
		w.got, w.since = 0, time.Now()
		w.timer.Reset(w.window)
	}
}

// end stops the watch.
func (w *uploadWatch) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
}

// fire calls slow when the window is over. A timer that ran out while moved
// began a new window starts again for the rest of it.
func (w *uploadWatch) fire() {
	w.mu.Lock()
	if w.timer == nil {
		w.mu.Unlock()
		return
	}
	if left := w.window - time.Since(w.since); left > 0 {
		w.timer.Reset(left)
		w.mu.Unlock()
		return
	}
	w.timer = nil
	w.mu.Unlock()
	w.slow()
}
