package server

import (
	"maps"
	"slices"
	"sync"
	"time"
)

// recordOnce remembers which records are on the chain already, each for a
// time, so that a client that asks again and again writes one record. It is
// in memory on this replica.
type recordOnce struct {
	mu    sync.Mutex
	until map[string]time.Time
	// max is the most marks it holds, and 0 sets no limit. Past it the marks
	// that run out first go, so a flood of keys makes more records and never
	// fewer.
	max int
}

// first reports whether key has no record yet and marks it until until.
func (o *recordOnce) first(key string, until time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stands(key) {
		return false
	}
	o.add([]string{key}, until)
	return true
}

// forget drops the mark of key, for a caller of first whose record could not
// be written.
func (o *recordOnce) forget(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.until, key)
}

// holds reports whether every one of keys has its record. It marks nothing,
// for a caller that must not count on a record before it is written, and
// that marks the keys with mark once it is.
func (o *recordOnce) holds(keys []string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !slices.ContainsFunc(keys, func(key string) bool { return !o.stands(key) })
}

// mark marks keys until until.
func (o *recordOnce) mark(keys []string, until time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.add(keys, until)
}

// stands reports whether the mark of key has not run out. The caller holds
// the lock, as for add.
func (o *recordOnce) stands(key string) bool {
	return time.Now().Before(o.until[key])
}

// add marks keys until until, and drops the marks that ran out and those
// past the limit.
func (o *recordOnce) add(keys []string, until time.Time) {
	now := time.Now()
	maps.DeleteFunc(o.until, func(_ string, at time.Time) bool { return !now.Before(at) })
	if o.until == nil {
		o.until = map[string]time.Time{}
	}
	for _, key := range keys {
		o.until[key] = until
	}
	if o.max == 0 || len(o.until) <= o.max {
		return
	}
	oldest := slices.SortedFunc(maps.Keys(o.until), func(a, b string) int { return o.until[a].Compare(o.until[b]) })
	for _, key := range oldest[:len(oldest)-o.max] {
		delete(o.until, key)
	}
}
