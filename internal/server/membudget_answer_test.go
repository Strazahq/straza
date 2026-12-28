package server

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/server/metrics"
)

// answerSize is one book of a call's answer: its bytes so far, the length
// JSON prints for it, whether the echo scan runs, and what book answers.
type answerSize struct {
	answer, printed int64
	scan            bool
	fits            bool
}

// answerRefused answers straza_memory_refused_total of the door answer of
// m, and 0 before any door refused.
func answerRefused(t *testing.T, m *metrics.Set) float64 {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != "straza_memory_refused_total" {
			continue
		}
		for _, s := range f.GetMetric() {
			for _, l := range s.GetLabel() {
				if l.GetName() == "door" && l.GetValue() == "answer" {
					return s.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

// TestAnswerCharge pins the charge of one call's answer on the lease of its
// request, on a budget of 48,000,000 bytes. A cost at or under the floor
// books nothing, since the held cost covers it. A higher cost raises the
// lease to the held cost plus the cost less the floor, and a smaller later
// size changes nothing. A raise the budget has no room for is one refusal
// at the door answer, and an answer that needs more than the whole budget
// is marked too large as well. After a false every later book answers
// false and counts nothing, even once room is freed. A refusal lowers the
// lease to the held cost at once, and once the lease is released nothing is
// in flight.
func TestAnswerCharge(t *testing.T) {
	t.Parallel()
	const size = 48_000_000
	excess := func(answer, printed int64, scan bool) int64 {
		return answerCost(answer, printed, 0, scan) - requestFloor
	}
	if got := answerCost(54_606, 1, 0, true); got != requestFloor {
		t.Fatalf("answerCost(54606, 1, 0, true) = %d, want the floor %d for the row at the floor", got, requestFloor)
	}
	rows := []struct {
		name      string
		other     int64 // charged beside the call's lease
		held      int64 // the call's held cost, which its lease holds
		sizes     []answerSize
		freeAfter int // the other charge is released after this many books, 0 for never
		inFlight  int64
		refused   float64
		tooLarge  bool
	}{
		{"under the floor books nothing", 0, requestFloor,
			[]answerSize{{1000, 0, false, true}, {1000, 1002, true, true}}, 0, requestFloor, 0, false},
		{"at the floor books nothing", 0, requestFloor,
			[]answerSize{{54_606, 1, true, true}}, 0, requestFloor, 0, false},
		{"one byte over the floor", 0, requestFloor,
			[]answerSize{{54_606, 1, true, true}, {54_607, 1, true, true}}, 0, requestFloor + excess(54_607, 1, true), 0, false},
		{"a raise", 0, requestFloor,
			[]answerSize{{1 << 20, 0, false, true}}, 0, requestFloor + excess(1<<20, 0, false), 0, false},
		{"a raise on a larger held cost", 0, 300_000,
			[]answerSize{{1 << 20, 0, false, true}}, 0, 300_000 + excess(1<<20, 0, false), 0, false},
		{"the read, then the printed length with the scan", 0, requestFloor,
			[]answerSize{{1 << 20, 0, false, true}, {1 << 20, 1 << 20, true, true}}, 0, requestFloor + excess(1<<20, 1<<20, true), 0, false},
		{"a smaller later size changes nothing", 0, requestFloor,
			[]answerSize{{1 << 20, 1 << 20, true, true}, {1 << 20, 0, false, true}, {1000, 0, false, true}}, 0, requestFloor + excess(1<<20, 1<<20, true), 0, false},
		{"the whole budget fits on an empty budget", 0, requestFloor,
			[]answerSize{{20_000_000, 0, false, true}}, 0, size, 0, false},
		{"refused when full", size - requestFloor - 1_000_000, requestFloor,
			[]answerSize{{1 << 20, 0, false, false}}, 0, size - 1_000_000, 1, false},
		{"the whole budget beside another charge is full, not too large", 1, requestFloor,
			[]answerSize{{20_000_000, 0, false, false}}, 0, requestFloor + 1, 1, false},
		{"a cost over the whole budget", 0, requestFloor,
			[]answerSize{{20_000_001, 0, false, false}}, 0, requestFloor, 1, true},
		{"a 16 MiB answer of < with the scan", 0, requestFloor,
			[]answerSize{{16 << 20, 0, false, true}, {16 << 20, 100_663_298, true, false}}, 0, requestFloor, 1, true},
		{"a refusal when full lowers the lease to the held cost", size - 300_000 - 3_000_000, 300_000,
			[]answerSize{{1 << 20, 0, false, true}, {1 << 20, 1 << 20, true, false}}, 0, size - 3_000_000, 1, false},
		{"a refusal as too large lowers the lease to the held cost", 0, 300_000,
			[]answerSize{{1 << 20, 0, false, true}, {20_000_001, 0, false, false}}, 0, 300_000, 1, true},
		{"after a false every book is false and counts nothing", size - requestFloor - 1_000_000, requestFloor,
			[]answerSize{{1 << 20, 0, false, false}, {1000, 0, false, false}, {1 << 20, 0, false, false}}, 0, size - 1_000_000, 1, false},
		{"after a false, freed room changes nothing", size - requestFloor - 1_000_000, requestFloor,
			[]answerSize{{1 << 20, 0, false, false}, {1 << 20, 0, false, false}, {1000, 0, false, false}}, 1, requestFloor, 1, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b, m, _ := testBudget(t, size)
			other, ok := b.charge(row.other)
			lease, ok2 := b.charge(row.held)
			if !ok || !ok2 {
				t.Fatalf("the charges of %d and %d were refused", row.other, row.held)
			}
			ctx, c := withAnswerCharge(withHeldCharge(context.Background(), lease, row.held))
			if c == nil || ctx == nil {
				t.Fatal("withAnswerCharge made no charge from a context with a held charge")
			}
			for i, s := range row.sizes {
				if got := c.book(s.answer, s.printed, 0, s.scan); got != s.fits {
					t.Errorf("book %d (%d, %d, %v) = %v, want %v", i, s.answer, s.printed, s.scan, got, s.fits)
				}
				if i+1 == row.freeAfter {
					other.release()
				}
			}
			if got := b.inFlight.Load(); got != row.inFlight {
				t.Errorf("in flight = %d, want %d", got, row.inFlight)
			}
			if got := memSeries(t, m, "straza_memory_in_flight_bytes", nil); got != float64(row.inFlight) {
				t.Errorf("straza_memory_in_flight_bytes = %v, want %d", got, row.inFlight)
			}
			if got := answerRefused(t, m); got != row.refused {
				t.Errorf("straza_memory_refused_total{door=\"answer\"} = %v, want %v", got, row.refused)
			}
			if got := c.markedTooLarge(); got != row.tooLarge {
				t.Errorf("markedTooLarge = %v, want %v", got, row.tooLarge)
			}
			lease.release()
			other.release()
			if got := b.inFlight.Load(); got != 0 || memSeries(t, m, "straza_memory_in_flight_bytes", nil) != 0 {
				t.Errorf("after both releases %d in flight, want 0", got)
			}
		})
	}
}

// TestAnswerChargeClosed pins the close of a call's answer charge when the
// call ended: every later book answers false and counts nothing, also one
// under the floor and one from a reader that still runs, while the lease
// keeps what was booked until it is released and a mark of too large stays.
// A second close and the close of a nil charge do nothing.
func TestAnswerChargeClosed(t *testing.T) {
	t.Parallel()
	const size = 48_000_000
	excess := answerCost(1<<20, 0, 0, false) - requestFloor
	rows := []struct {
		name     string
		steps    func(t *testing.T, c *answerCharge)
		inFlight int64
		refused  float64
		tooLarge bool
	}{
		{"a book after the close", func(t *testing.T, c *answerCharge) {
			if !c.book(1<<20, 0, 0, false) {
				t.Error("the book before the close was refused")
			}
			c.close()
			if c.book(2<<20, 0, 0, false) || c.book(1000, 0, 0, false) {
				t.Error("a book after the close answered true")
			}
		}, requestFloor + excess, 0, false},
		{"a close before any book", func(t *testing.T, c *answerCharge) {
			c.close()
			if c.book(1000, 0, 0, false) || c.book(1<<20, 1<<20, 0, true) {
				t.Error("a book after the close answered true")
			}
		}, requestFloor, 0, false},
		{"a close after a drop keeps its mark and its one count", func(t *testing.T, c *answerCharge) {
			if c.book(20_000_001, 0, 0, false) {
				t.Error("an answer over the whole budget was booked")
			}
			c.close()
			c.close()
			if c.book(1000, 0, 0, false) {
				t.Error("a book after the close answered true")
			}
		}, requestFloor, 1, true},
		{"readers that run on past the close", func(t *testing.T, c *answerCharge) {
			var wg sync.WaitGroup
			for r := range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for step := int64(1); step <= 200; step++ {
						c.book(step*int64(1000+r), 0, 0, false)
					}
				}()
			}
			c.close()
			if c.book(1000, 0, 0, false) {
				t.Error("a book after the close answered true")
			}
			wg.Wait()
		}, -1, 0, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b, m, _ := testBudget(t, size)
			lease, ok := b.charge(requestFloor)
			if !ok {
				t.Fatal("the held charge was refused")
			}
			_, c := withAnswerCharge(withHeldCharge(context.Background(), lease, requestFloor))
			row.steps(t, c)
			if got := b.inFlight.Load(); row.inFlight >= 0 && got != row.inFlight {
				t.Errorf("in flight = %d, want %d", got, row.inFlight)
			}
			if got := answerRefused(t, m); got != row.refused {
				t.Errorf("straza_memory_refused_total{door=\"answer\"} = %v, want %v", got, row.refused)
			}
			if got := c.markedTooLarge(); got != row.tooLarge {
				t.Errorf("markedTooLarge = %v, want %v", got, row.tooLarge)
			}
			lease.release()
			if got := b.inFlight.Load(); got != 0 {
				t.Errorf("after the release %d in flight, want 0", got)
			}
		})
	}
	(*answerCharge)(nil).close()
}

// TestAnswerChargeWithoutHeldCharge pins that a context without the held
// charge of a gateway request gets no answer charge: it is answered as it
// is, and the nil charge is not marked too large.
func TestAnswerChargeWithoutHeldCharge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	got, c := withAnswerCharge(ctx)
	if got != ctx || c != nil {
		t.Errorf("withAnswerCharge = %v, %v, want the context as it was and no charge", got, c)
	}
	if c.markedTooLarge() {
		t.Error("a nil charge is marked too large")
	}
}

// TestAnswerChargeConcurrent pins many calls that book growing answers at
// once, each from two goroutines, on a budget that holds a few of them:
// what is in flight never passes the budget, some calls are served and some
// dropped, each dropped call counts exactly one refusal, and nothing is in
// flight once every lease is released.
func TestAnswerChargeConcurrent(t *testing.T) {
	t.Parallel()
	const size, calls = 40_000_000, 64
	b, m, _ := testBudget(t, size)
	leases := make([]*memLease, calls)
	for i := range leases {
		l, ok := b.charge(requestFloor)
		if !ok {
			t.Fatalf("held charge %d was refused", i)
		}
		leases[i] = l
	}
	var wg sync.WaitGroup
	var outside sync.Once
	var served, dropped atomic.Int64
	for i, lease := range leases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer lease.release()
			_, c := withAnswerCharge(withHeldCharge(context.Background(), lease, requestFloor))
			var readers sync.WaitGroup
			var fell atomic.Bool
			for r := range 2 {
				readers.Add(1)
				go func() {
					defer readers.Done()
					for step := int64(1); step <= 8; step++ {
						n := step * int64(20_000+(i*7919+r*104729)%40_000)
						if !c.book(n, n*(step%2), 0, step%2 == 1) {
							fell.Store(true)
						}
						if got := b.inFlight.Load(); got > size || got < 0 {
							outside.Do(func() { t.Errorf("in flight = %d, outside 0 to %d", got, size) })
						}
					}
				}()
			}
			readers.Wait()
			if fell.Load() {
				dropped.Add(1)
			} else {
				served.Add(1)
			}
		}()
	}
	wg.Wait()
	if served.Load() == 0 || dropped.Load() == 0 {
		t.Errorf("%d calls were served and %d dropped, want some of each", served.Load(), dropped.Load())
	}
	if got := answerRefused(t, m); got != float64(dropped.Load()) {
		t.Errorf("straza_memory_refused_total{door=\"answer\"} = %v, want one for each of the %d dropped calls", got, dropped.Load())
	}
	if got := b.inFlight.Load(); got != 0 {
		t.Errorf("in flight after every release = %d, want 0", got)
	}
	if got := memSeries(t, m, "straza_memory_in_flight_bytes", nil); got != 0 {
		t.Errorf("straza_memory_in_flight_bytes = %v, want 0", got)
	}
}

// TestAnswerChargesThatEachFitAlone pins answers of 16 MiB plain text that
// each fit the budget of a 512 MiB pod alone, read at the same time by 1, 2
// and 10 calls: each read books before any call books its whole result,
// and a read that is refused ends its request. A refusal lowers its lease
// at once, so at least one call is served, whether a read books its bytes
// alone or at the likely full price, and nothing stays in flight.
func TestAnswerChargesThatEachFitAlone(t *testing.T) {
	t.Parallel()
	const s = 16 << 20
	for _, full := range []bool{false, true} {
		for _, n := range []int{1, 2, 10} {
			t.Run(fmt.Sprintf("%d calls, the read at the full price %v", n, full), func(t *testing.T) {
				t.Parallel()
				b, _, _ := testBudget(t, noLimitBudget)
				charges := make([]*answerCharge, n)
				leases := make([]*memLease, n)
				for i := range n {
					l, ok := b.charge(requestFloor)
					if !ok {
						t.Fatalf("held charge %d was refused", i)
					}
					leases[i] = l
					_, charges[i] = withAnswerCharge(withHeldCharge(context.Background(), l, requestFloor))
				}
				read := int64(0)
				if full {
					read = s + 1
				}
				alive := make([]bool, n)
				for i, c := range charges {
					if alive[i] = c.book(s+1, read, 0, false); !alive[i] {
						leases[i].release()
					}
				}
				served := 0
				for i, c := range charges {
					if alive[i] && c.book(s, s+2, 0, false) {
						served++
					}
				}
				for _, l := range leases {
					l.release()
				}
				if served == 0 {
					t.Errorf("none of %d answers was served, though each fits alone", n)
				}
				if got := b.inFlight.Load(); got != 0 {
					t.Errorf("in flight after every release = %d, want 0", got)
				}
			})
		}
	}
}

// TestAnswerChargeWriteBound pins how long the write of an answer may take:
// 30 seconds and one more for each 64 KiB of the printed length of the
// charge's last booking, also once the charge is closed, as the write
// follows the close. An answer that raised no lease, one whose refusal
// lowered it again and a nil charge get no bound.
func TestAnswerChargeWriteBound(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		sizes []answerSize
		close bool
		bound time.Duration // 0 for none
	}{
		{"no book", nil, false, 0},
		{"a book under the floor", []answerSize{{1000, 1000, false, true}}, false, 0},
		{"a raise while the answer is read", []answerSize{{1 << 20, 1 << 20, false, true}}, false, 46 * time.Second},
		{"the last booking counts", []answerSize{{1 << 20, 1 << 20, false, true}, {2 << 20, 3 << 20, false, true}}, false, 78 * time.Second},
		{"a printed length under 64 KiB", []answerSize{{60_000, 60_000, false, true}}, false, 30 * time.Second},
		{"a closed charge", []answerSize{{1 << 20, 1 << 20, false, true}}, true, 46 * time.Second},
		{"a refusal lowered the lease", []answerSize{{1 << 20, 1 << 20, false, true}, {20 << 20, 20 << 20, false, false}}, false, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b, _, _ := testBudget(t, 48_000_000)
			lease, ok := b.charge(requestFloor)
			if !ok {
				t.Fatal("the held charge was refused")
			}
			defer lease.release()
			_, c := withAnswerCharge(withHeldCharge(context.Background(), lease, requestFloor))
			for i, s := range row.sizes {
				if got := c.book(s.answer, s.printed, 0, s.scan); got != s.fits {
					t.Fatalf("book %d = %v, want %v", i, got, s.fits)
				}
			}
			if row.close {
				c.close()
			}
			bound, ok := c.writeBound()
			if ok != (row.bound > 0) || bound != row.bound {
				t.Errorf("writeBound = %v, %v, want %v", bound, ok, row.bound)
			}
		})
	}
	if _, ok := (*answerCharge)(nil).writeBound(); ok {
		t.Error("a nil charge has a write bound")
	}
}
