package server

import (
	"cmp"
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
// for a session with no live entry of the token's roles, at most once in
// rebuildMemory for a token whose rebuild produced no hit, while every
// other token of the session rebuilds, and again at once after any drop of
// the session cleared the misses of its tokens, which a putIf keeps.
func TestSubjectCacheRebuildMemory(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	dev := cachedSubject{sub: policy.Subject{User: "kim", Roles: []string{"dev"}}, rolesHash: "h-dev"}
	held := func() bool { return true }
	claimsOf := func(token, hash string) authn.Claims {
		return authn.Claims{Session: "s", JTI: cmp.Or(token, "t1"), RolesHash: cmp.Or(hash, "h-dev")}
	}
	cases := []struct {
		name string
		// before shapes the cache, which holds a miss of "s" for "no row"
		// at t0 when miss is set, at the clock the row's later step reads.
		miss   bool
		before func(c *subjectCache)
		at     time.Duration // when the rebuild is asked for, after t0
		// missFor is the id of the token whose rebuild missed and token the
		// id of the token the rebuild is asked for, each t1 when empty, and
		// hash is the roles hash of both, h-dev when empty.
		missFor, token, hash string
		runs                 bool
		// forgets wants no miss memory left for the session after a rebuild
		// that hit.
		forgets bool
	}{
		{name: "a session with no entry rebuilds", runs: true},
		{name: "a live entry of the token's roles runs no rebuild",
			before: func(c *subjectCache) { c.putIf("s", dev, held) }},
		{name: "a live entry of other roles than the token's rebuilds", hash: "h-dev-night", runs: true,
			before: func(c *subjectCache) { c.putIf("s", dev, held) }},
		{name: "a miss holds the rebuild of its token for a live entry of other roles than the token's", miss: true,
			hash: "h-dev-night", at: rebuildMemory - time.Millisecond, before: func(c *subjectCache) {
				c.mu.Lock()
				c.m["s"] = dev
				c.mu.Unlock()
			}},
		{name: "a miss of one token does not hold the rebuild of another token of the same roles", miss: true, token: "t2",
			at: rebuildMemory - time.Millisecond, runs: true},
		{name: "two tokens that alternate each keep their own miss", miss: true, at: rebuildMemory - time.Millisecond,
			before: func(c *subjectCache) {
				c.rebuildOnce(context.Background(), claimsOf("t2", ""), func() string { return "no row" })
			}},
		{name: "an entry past its edge rebuilds", runs: true, at: time.Hour,
			before: func(c *subjectCache) { e := dev; e.until = t0.Add(time.Hour); c.putIf("s", e, held) }},
		{name: "a miss holds the next rebuild for just under 5 seconds", miss: true, at: rebuildMemory - time.Millisecond},
		{name: "a miss 5 seconds old lets the next rebuild run", miss: true, at: rebuildMemory, runs: true, forgets: true},
		{name: "a putIf keeps the miss of a token, as a rebuild of another token caches through it", miss: true,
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
				c.rebuildOnce(context.Background(), claimsOf(tc.missFor, tc.hash), func() string { return "no row" })
			}
			if tc.before != nil {
				tc.before(c)
			}
			clk.set(t0.Add(tc.at))
			ran := false
			c.rebuildOnce(context.Background(), claimsOf(tc.token, tc.hash), func() string { ran = true; return "" })
			if ran != tc.runs {
				t.Errorf("the rebuild ran = %v, want %v", ran, tc.runs)
			}
			c.mu.Lock()
			_, left := c.misses["s"]
			c.mu.Unlock()
			if tc.forgets && left {
				t.Error("the miss memory keeps the session after its last miss was forgotten")
			}
		})
	}
}

// TestSubjectCacheMissLogsOnce pins the log side of the memory: the first
// request of the token answered 401 after its miss gets the reason, every
// later one in rebuildMemory gets none, and a hit or another token of the
// session leaves nothing to log.
func TestSubjectCacheMissLogsOnce(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		reason  string // what the rebuild answers, "" for a hit
		at      time.Duration
		token   string // the token asked for, the one that missed when empty
		asks    int
		want    []string
		wantRes []bool
	}{
		{name: "a miss logs its reason once", reason: "store outage", asks: 3,
			want: []string{"store outage", "", ""}, wantRes: []bool{true, false, false}},
		{name: "a miss past 5 seconds logs nothing", reason: "store outage", at: rebuildMemory, asks: 1,
			want: []string{""}, wantRes: []bool{false}},
		{name: "a hit logs nothing", asks: 1, want: []string{""}, wantRes: []bool{false}},
		{name: "a miss logs nothing for another token of the session", reason: "store outage", token: "t2", asks: 1,
			want: []string{""}, wantRes: []bool{false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := &edgeClock{t: t0}
			c := newSubjectCache()
			c.now = clk.now
			c.rebuildOnce(context.Background(), authn.Claims{Session: "s", JTI: "t1", RolesHash: "h"}, func() string { return tc.reason })
			clk.set(t0.Add(tc.at))
			for i := range tc.asks {
				got, ok := c.missToLog("s", cmp.Or(tc.token, "t1"))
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
// more than rebuildMemoryCap misses, counted by token.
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
				c.rememberMissLocked(fmt.Sprintf("old-%d", i), "t", "no row")
			}
			clk.set(t0.Add(rebuildMemory))
			for i := range tc.fresh {
				c.rememberMissLocked(fmt.Sprintf("fresh-%d", i), "t", "no row")
			}
			c.rememberMissLocked("last", "t", "no row")
			got, walked := c.missCount, walkMisses(c)
			_, kept := c.misses["last"]["t"]
			c.mu.Unlock()
			if got != tc.want || walked != tc.want || !kept {
				t.Errorf("misses kept = %d by the counter and %d by a walk, the last one kept %v, want %d and true", got, walked, kept, tc.want)
			}
		})
	}
}

// walkMisses answers how many misses c holds, by a walk over every
// session. The caller holds c.mu.
func walkMisses(c *subjectCache) int {
	n := 0
	for _, byToken := range c.misses {
		n += len(byToken)
	}
	return n
}

// TestSubjectCacheMissesPerSession pins the bound of one session: of many
// tokens of one session whose rebuilds miss, rebuildMissesPerSession
// rebuild in a window and the rest run none, the misses of the window
// before do not count in the next, which lets as many rebuild again, and
// one session alone never brings the memory near rebuildMemoryCap.
func TestSubjectCacheMissesPerSession(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		tokens  int // tokens of the session asked for in each window
		windows int // windows, each rebuildMemory after the one before
	}{
		{name: "40 tokens of one session in one window", tokens: 40, windows: 1},
		{name: "40 tokens of one session again in the next window", tokens: 40, windows: 2},
		{name: "one session alone with as many tokens as the cap", tokens: rebuildMemoryCap, windows: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := &edgeClock{t: t0}
			c := newSubjectCache()
			c.now = clk.now
			for w := range tc.windows {
				clk.set(t0.Add(time.Duration(w) * rebuildMemory))
				runs := 0
				for i := range tc.tokens {
					c.rebuildOnce(context.Background(), authn.Claims{Session: "s", JTI: fmt.Sprintf("t%d", i), RolesHash: "h"},
						func() string { runs++; return reasonRolesDiffer })
				}
				c.mu.Lock()
				kept := c.missCount
				c.mu.Unlock()
				if runs != rebuildMissesPerSession || kept != rebuildMissesPerSession {
					t.Errorf("window %d: %d rebuilds ran and %d misses are kept, want %d of each",
						w+1, runs, kept, rebuildMissesPerSession)
				}
			}
		})
	}
}

// TestSubjectCacheMissCountKeepsUp pins that the count of the misses
// matches a walk of the memory after each step of a mixed sequence: misses
// of several sessions, a token held in its window, each kind of drop, a
// putIf, the expiry of a session's misses, both kinds of cap sweep, and
// dropAll.
func TestSubjectCacheMissCountKeepsUp(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	clk := &edgeClock{t: t0}
	c := newSubjectCache()
	c.now = clk.now
	miss := func(session, token string) {
		c.rebuildOnce(context.Background(), authn.Claims{Session: session, JTI: token, RolesHash: "h"},
			func() string { return reasonRolesDiffer })
	}
	fill := func(n int) {
		c.mu.Lock()
		for i := range n {
			c.rememberMissLocked(fmt.Sprintf("fill-%d", i), "t", reasonRolesDiffer)
		}
		c.mu.Unlock()
	}
	dev := cachedSubject{sub: policy.Subject{User: "kim", Roles: []string{"dev"}}, rolesHash: "h-dev"}
	for _, step := range []struct {
		name string
		run  func()
	}{
		{"misses of three sessions", func() { miss("s1", "t1"); miss("s1", "t2"); miss("s2", "t1"); miss("s3", "t1") }},
		{"a token held in its window", func() { miss("s1", "t1") }},
		{"a drop of a session", func() { c.drop("s2") }},
		{"a drop of the sessions that hold a role", func() {
			c.mu.Lock()
			c.m["s3"] = dev
			c.mu.Unlock()
			c.dropHolding(map[string]bool{"dev": true})
		}},
		{"a putIf", func() { c.putIf("s1", dev, func() bool { return true }) }},
		{"the expiry of a session's misses before its next rebuild", func() {
			clk.set(t0.Add(rebuildMemory))
			miss("s1", "t3")
		}},
		{"a cap sweep of the misses past rebuildMemory", func() {
			c.mu.Lock()
			n := c.missCount
			c.mu.Unlock()
			fill(rebuildMemoryCap - n)
			clk.set(t0.Add(2 * rebuildMemory))
			miss("s4", "t1")
		}},
		{"a cap sweep with no miss past rebuildMemory", func() {
			c.mu.Lock()
			n := c.missCount
			c.mu.Unlock()
			fill(rebuildMemoryCap - n)
			miss("s5", "t1")
		}},
		{"dropAll", func() { c.dropAll() }},
	} {
		step.run()
		c.mu.Lock()
		got, walked := c.missCount, walkMisses(c)
		c.mu.Unlock()
		if got != walked {
			t.Errorf("after %s the counter says %d misses and a walk finds %d", step.name, got, walked)
		}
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
	claims := authn.Claims{Session: "s", JTI: "t1", RolesHash: "h"}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); c.rebuildOnce(context.Background(), claims, rebuild) }()
	<-started
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); c.rebuildOnce(context.Background(), claims, rebuild) }()
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	c.rebuildOnce(gone, claims, rebuild)
	close(release)
	wg.Wait()
	if n := runs.Load(); n != 1 {
		t.Errorf("rebuilds run = %d, want 1", n)
	}
	if _, ok := c.forToken(authn.Claims{Session: "s", RolesHash: "h"}); !ok {
		t.Error("the waiters do not read the subject the one rebuild cached")
	}
}
