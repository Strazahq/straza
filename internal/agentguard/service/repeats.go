package service

import (
	"log/slog"
	"regexp"
	"sync"
	"time"
)

// repeatEvery is how often the service log says at most that the same caller
// got the same refusal on the same route, or that an upload failed the same
// way again.
const repeatEvery = time.Minute

// repeatsMax is the most lines repeats holds back at a time, and repeatKeyMax
// the most bytes of what tells one from another. A caller of the local API
// words a part of some refusals, so both are bounded.
const (
	repeatsMax   = 64
	repeatKeyMax = 4 << 10
)

// repeats keeps the service log readable while the same thing goes wrong again
// and again. It writes a line at once when it is new. The same line again
// within its time waits, and when the time is over the last of them is written
// with its own time as last, and as left_out how many others got no line. A
// line for which there is no room is written as it comes. A stop of the
// service loses what waits then. The zero value is ready to use.
type repeats struct {
	mu   sync.Mutex
	held map[string]*heldLine
}

// heldLine is a line that was written less than its time ago: how many more
// came since, and the last of them with its time.
type heldLine struct {
	came int
	last time.Time
	args []any
}

// localEnd is this machine's end of a connection in an error of package net.
// Its port is another one at each try, so it tells no two failures apart.
var localEnd = regexp.MustCompile(`\S+->`)

// warn writes msg with args to log as a warning, at most once in every for the
// same key.
func (r *repeats) warn(log *slog.Logger, every time.Duration, key, msg string, args ...any) {
	key = localEnd.ReplaceAllString(key, "")
	r.mu.Lock()
	if line := r.held[key]; line != nil {
		line.came++
		line.last, line.args = time.Now(), args
		r.mu.Unlock()
		return
	}
	if len(r.held) < repeatsMax && len(key) <= repeatKeyMax {
		if r.held == nil {
			r.held = map[string]*heldLine{}
		}
		r.held[key] = &heldLine{}
		r.after(log, every, key, msg)
	}
	r.mu.Unlock()
	log.Warn(msg, args...)
}

// after writes what is held for key once every has passed, and lets key go when
// nothing came again.
func (r *repeats) after(log *slog.Logger, every time.Duration, key, msg string) {
	time.AfterFunc(every, func() {
		r.mu.Lock()
		line := *r.held[key]
		if line.came == 0 {
			delete(r.held, key)
			r.mu.Unlock()
			return
		}
		r.held[key] = &heldLine{}
		r.after(log, every, key, msg)
		r.mu.Unlock()
		args := append(line.args, "last", line.last)
		if line.came > 1 {
			args = append(args, "left_out", line.came-1)
		}
		log.Warn(msg, args...)
	})
}
