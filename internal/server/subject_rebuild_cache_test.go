package server

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/policy"
)

// TestSubjectCacheRebuildMemory pins when rebuildOnce runs a rebuild: only
// for a session with no live entry, at most once per session in
// rebuildMemory after one that produced no hit, and again at once after a
// check-in's putIf or any drop of the session cleared that memory.
func TestSubjectCacheRebuildMemory(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	dev := cachedSubject{sub: policy.Subject{User: "kim", Roles: []string{"dev"}}, rolesHash: "h-dev"}
	held := func() bool { return true }
	cases := []struct {
		name string
		// before shapes the cache, which holds a miss of "s" for "no row"
		// at t0 when miss is set, at the clock the row's later step reads.
		miss   bool
		before func(c *subjectCache)
		at     time.Duration // when the rebuild is asked for, after t0
		runs   bool
	}{
		{name: "a session with no entry rebuilds", runs: true},
		{name: "a live entry that does not match the token runs no rebuild",
			before: func(c *subjectCache) { c.putIf("s", dev, held) }},
		{name: "an entry past its edge rebuilds", runs: true, at: time.Hour,
			before: func(c *subjectCache) { e := dev; e.until = t0.Add(time.Hour); c.putIf("s", e, held) }},
		{name: "a miss holds the next rebuild for just under 5 seconds", miss: true, at: rebuildMemory - time.Millisecond},
		{name: "a miss 5 seconds old lets the next rebuild run", miss: true, at: rebuildMemory, runs: true},
		{name: "a check-in's putIf clears the miss", miss: true, runs: true,
			before: func(c *subjectCache) { e := dev; e.until = t0; c.putIf("s", e, held) }},
		{name: "a drop of the session clears the miss", miss: true, runs: true,
			before: func(c *subjectCache) { c.drop("s") }},
		{name: "dropAll clears the miss", miss: true, runs: true,
			before: func(c *subjectCache) { c.dropAll() }},
		{name: "dropHolding clears the miss of a session it drops", miss: true, runs: true,
			before: func(c *subjectCache) {
				c.mu.Lock()
				c.m["s"] = dev
				c.mu.Unlock()
				c.dropHolding(map[string]bool{"dev": true})
			}},
		{name: "a drop of another session keeps the miss", miss: true,
			before: func(c *subjectCache) { c.drop("other") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := &edgeClock{t: t0}
			c := newSubjectCache()
			c.now = clk.now
			if tc.miss {
				c.rebuildOnce(context.Background(), "s", func() string { return "no row" })
			}
			if tc.before != nil {
				tc.before(c)
			}
			clk.set(t0.Add(tc.at))
			ran := false
			c.rebuildOnce(context.Background(), "s", func() string { ran = true; return "" })
			if ran != tc.runs {
				t.Errorf("the rebuild ran = %v, want %v", ran, tc.runs)
			}
		})
	}
}

// TestSubjectCacheMissLogsOnce pins the log side of the memory: the first
// request answered 401 after a miss gets its reason, every later one in
// rebuildMemory gets none, and a hit leaves nothing to log.
func TestSubjectCacheMissLogsOnce(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		reason  string // what the rebuild answers, "" for a hit
		at      time.Duration
		asks    int
		want    []string
		wantRes []bool
	}{
		{name: "a miss logs its reason once", reason: "store outage", asks: 3,
			want: []string{"store outage", "", ""}, wantRes: []bool{true, false, false}},
		{name: "a miss past 5 seconds logs nothing", reason: "store outage", at: rebuildMemory, asks: 1,
			want: []string{""}, wantRes: []bool{false}},
		{name: "a hit logs nothing", asks: 1, want: []string{""}, wantRes: []bool{false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := &edgeClock{t: t0}
			c := newSubjectCache()
			c.now = clk.now
			c.rebuildOnce(context.Background(), "s", func() string { return tc.reason })
			clk.set(t0.Add(tc.at))
			for i := range tc.asks {
				got, ok := c.missToLog("s")
				if got != tc.want[i] || ok != tc.wantRes[i] {
					t.Errorf("ask %d = %q %v, want %q %v", i+1, got, ok, tc.want[i], tc.wantRes[i])
				}
			}
		})
	}
}

// TestSubjectCacheMissCap pins the bound of the memory: below the cap
// every miss is kept, at the cap the misses past rebuildMemory go first,
// and when none is that old every miss goes, so the memory never holds
// more than rebuildMemoryCap sessions.
func TestSubjectCacheMissCap(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		old   int // misses remembered at t0
		fresh int // misses remembered at t0 + rebuildMemory
		want  int // misses kept once one more is remembered at t0 + rebuildMemory
	}{
		{name: "one under the cap keeps every miss", fresh: rebuildMemoryCap - 1, want: rebuildMemoryCap},
		{name: "at the cap the old misses go first", old: 10, fresh: rebuildMemoryCap - 10, want: rebuildMemoryCap - 10 + 1},
		{name: "at the cap with no old miss every miss goes", fresh: rebuildMemoryCap, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := &edgeClock{t: t0}
			c := newSubjectCache()
			c.now = clk.now
			c.mu.Lock()
			for i := range tc.old {
				c.rememberMissLocked(fmt.Sprintf("old-%d", i), "no row")
			}
			clk.set(t0.Add(rebuildMemory))
			for i := range tc.fresh {
				c.rememberMissLocked(fmt.Sprintf("fresh-%d", i), "no row")
			}
			c.rememberMissLocked("last", "no row")
			got := len(c.misses)
			_, kept := c.misses["last"]
			c.mu.Unlock()
			if got != tc.want || !kept {
				t.Errorf("misses kept = %d, the last one kept %v, want %d and true", got, kept, tc.want)
			}
		})
	}
}

// TestSubjectCacheRebuildInFlightIsShared pins that requests of one session
// that miss while its rebuild runs wait for it and run none of their own,
// and that a waiter whose request ends stops waiting.
func TestSubjectCacheRebuildInFlightIsShared(t *testing.T) {
	c := newSubjectCache()
	release := make(chan struct{})
	started := make(chan struct{})
	var runs atomic.Int32
	rebuild := func() string {
		if runs.Add(1) == 1 {
			close(started)
			<-release
			c.putIf("s", cachedSubject{rolesHash: "h"}, func() bool { return true })
		}
		return ""
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); c.rebuildOnce(context.Background(), "s", rebuild) }()
	<-started
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); c.rebuildOnce(context.Background(), "s", rebuild) }()
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	c.rebuildOnce(gone, "s", rebuild)
	close(release)
	wg.Wait()
	if n := runs.Load(); n != 1 {
		t.Errorf("rebuilds run = %d, want 1", n)
	}
	if _, ok := c.forToken(authn.Claims{Session: "s", RolesHash: "h"}); !ok {
		t.Error("the waiters do not read the subject the one rebuild cached")
	}
}
