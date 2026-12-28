package server

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/server/metrics"
)

// The operator's lines of the memory budget, as they read without a Go
// memory limit and with the limit of a 4 GiB pod, of which strazad sets
// four fifths.
const (
	wantBudgetNoLimitLine = "strazad found no memory limit, so its memory budget for requests in flight is 204 MiB, the budget of a 512 MiB pod. Set GOMEMLIMIT to raise it."
	wantBudgetLine4GiB    = "strazad admits requests up to a memory budget of 1638 MiB in flight, half of its Go memory limit of 3276 MiB."
	wantFullNoLimitLog    = "strazad refused requests, because its memory budget for requests in flight was full: 204 MiB, the budget of a 512 MiB pod. Refusals since this line was last written: %d at the gateway, %d at the decision route, %d for drafts, %d for imports and %d for answers of servers. The callers were told to retry. Raise strazad's memory limit if this line repeats. A draft that is refused again is better split into smaller drafts. An answer that is dropped again needs a smaller page or a filter in the call, or a higher memory limit."
	wantFullLog4GiB       = "strazad refused requests, because its memory budget for requests in flight was full: 1638 MiB, half of its memory limit of 3276 MiB. Refusals since this line was last written: %d at the gateway, %d at the decision route, %d for drafts, %d for imports and %d for answers of servers. The callers were told to retry. Raise strazad's memory limit if this line repeats for the gateway or the decision route. A draft that is refused again is better split into smaller drafts. An answer that is dropped again needs a smaller page or a filter in the call, or a higher memory limit."
)

// goLimit4GiB is the Go memory limit strazad sets in a pod of 4 GiB.
const goLimit4GiB = int64(4<<30) / 5 * 4

// testBudget answers a budget of size bytes over its own metrics, and the
// capture of its log.
func testBudget(t *testing.T, size int64) (*memBudget, *metrics.Set, *syncBuffer) {
	t.Helper()
	log, buf := captureLogger()
	m := metrics.New(func() float64 { return 0 }, func() float64 { return 0 })
	return newMemBudget(2*size, log, m), m, buf
}

// memSeries answers the value of the series name of m, a gauge or a
// counter, whose labels hold every pair of labels.
func memSeries(t *testing.T, m *metrics.Set, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
	series:
		for _, s := range f.GetMetric() {
			for _, l := range s.GetLabel() {
				if want, ok := labels[l.GetName()]; ok && want != l.GetValue() {
					continue series
				}
			}
			if s.GetGauge() != nil {
				return s.GetGauge().GetValue()
			}
			return s.GetCounter().GetValue()
		}
		return 0
	}
	t.Fatalf("series %s not registered", name)
	return 0
}

// TestMemBudgetCharges pins what one charge does against what the budget
// already holds: it fits up to the size and exactly at it, it is refused
// one byte past it, and a cost above the whole size is charged as the size,
// so it runs only on an empty budget and then fills it.
func TestMemBudgetCharges(t *testing.T) {
	t.Parallel()
	const size = 1000
	rows := []struct {
		name       string
		held, cost int64
		fits       bool
		inFlight   int64
	}{
		{"fits", 0, 400, true, 400},
		{"fits beside another charge", 300, 400, true, 700},
		{"exactly at the size", 600, 400, true, size},
		{"one byte past the size", 601, 400, false, 601},
		{"does not fit", 700, 400, false, 700},
		{"a full budget refuses one byte", size, 1, false, size},
		{"the whole size on an empty budget", 0, size, true, size},
		{"a cost above the size is charged as the size", 0, 5 * size, true, size},
		{"a cost above the size waits for an empty budget", 1, 5 * size, false, 1},
		{"a cost of zero fits a full budget", size, 0, true, size},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b, m, _ := testBudget(t, size)
			held, ok := b.charge(row.held)
			if !ok {
				t.Fatalf("the first charge of %d was refused", row.held)
			}
			l, fits := b.charge(row.cost)
			if fits != row.fits || b.inFlight.Load() != row.inFlight {
				t.Fatalf("charge(%d) on %d held = %v with %d in flight, want %v with %d",
					row.cost, row.held, fits, b.inFlight.Load(), row.fits, row.inFlight)
			}
			if got := memSeries(t, m, "straza_memory_in_flight_bytes", nil); got != float64(row.inFlight) {
				t.Errorf("straza_memory_in_flight_bytes = %v, want %d", got, row.inFlight)
			}
			if fits != (l != nil) {
				t.Errorf("charge answered the lease %v with fits %v", l, fits)
			}
			l.release()
			held.release()
			if b.inFlight.Load() != 0 || memSeries(t, m, "straza_memory_in_flight_bytes", nil) != 0 {
				t.Errorf("after both releases %d in flight, want 0", b.inFlight.Load())
			}
		})
	}
}

// TestMemLease pins the lease a charge hands back: release is safe to call
// twice and frees the cost once, a lease shrinks once and only to a lower
// cost, a shrink after a release does nothing, and a release after a shrink
// frees what is left.
func TestMemLease(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		steps func(l *memLease)
		after int64 // in flight after the steps, from a charge of 400
	}{
		{"no step", func(*memLease) {}, 400},
		{"release", func(l *memLease) { l.release() }, 0},
		{"release twice", func(l *memLease) { l.release(); l.release() }, 0},
		{"shrink", func(l *memLease) { l.shrink(100) }, 100},
		{"shrink to zero", func(l *memLease) { l.shrink(0) }, 0},
		{"a second shrink does nothing", func(l *memLease) { l.shrink(100); l.shrink(50) }, 100},
		{"a shrink to a higher cost does nothing", func(l *memLease) { l.shrink(500) }, 400},
		{"a shrink to the same cost does nothing", func(l *memLease) { l.shrink(400) }, 400},
		{"a shrink after a release does nothing", func(l *memLease) { l.release(); l.shrink(100) }, 0},
		{"a release after a shrink frees the rest", func(l *memLease) { l.shrink(100); l.release() }, 0},
		{"a nil lease does nothing", func(*memLease) { (*memLease)(nil).release(); (*memLease)(nil).shrink(0) }, 400},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b, m, _ := testBudget(t, 1000)
			l, ok := b.charge(400)
			if !ok {
				t.Fatal("a charge of 400 was refused on an empty budget")
			}
			row.steps(l)
			if got := b.inFlight.Load(); got != row.after {
				t.Fatalf("in flight = %d, want %d", got, row.after)
			}
			if got := memSeries(t, m, "straza_memory_in_flight_bytes", nil); got != float64(row.after) {
				t.Errorf("straza_memory_in_flight_bytes = %v, want %d", got, row.after)
			}
			l.release()
			if got := b.inFlight.Load(); got != 0 {
				t.Errorf("after the last release %d in flight, want 0", got)
			}
		})
	}
}

// TestMemBudgetSize pins the size of the budget: half of Go's memory
// limit, and without one 214748364 bytes, half of four fifths of 512 MiB.
// The one Info line at start says which, and the budget gauge holds it.
func TestMemBudgetSize(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		goLimit int64
		size    int64
		line    string
	}{
		{"no Go memory limit", math.MaxInt64, 214748364, wantBudgetNoLimitLine},
		{"the Go memory limit of a 4 GiB pod", goLimit4GiB, goLimit4GiB / 2, wantBudgetLine4GiB},
		{"the Go memory limit of a 512 MiB pod", int64(512<<20) / 5 * 4, 214748364,
			"strazad admits requests up to a memory budget of 204 MiB in flight, half of its Go memory limit of 409 MiB."},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			log, buf := captureLogger()
			m := metrics.New(func() float64 { return 0 }, func() float64 { return 0 })
			b := newMemBudget(row.goLimit, log, m)
			if b.size != row.size || memBudgetSize(row.goLimit) != row.size {
				t.Errorf("size = %d, want %d", b.size, row.size)
			}
			if got := memSeries(t, m, "straza_memory_budget_bytes", nil); got != float64(row.size) {
				t.Errorf("straza_memory_budget_bytes = %v, want %d", got, row.size)
			}
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], "level=INFO") || !strings.Contains(lines[0], fmt.Sprintf("msg=%q", row.line)) {
				t.Errorf("log = %q, want one Info line %q", buf.String(), row.line)
			}
		})
	}
}

// TestMemBudgetConcurrentCharges pins the lock-free counter under many
// goroutines that charge, shrink and release at once: what is in flight
// never passes the size, and it is zero when every lease is released.
func TestMemBudgetConcurrentCharges(t *testing.T) {
	t.Parallel()
	const size, workers, rounds = 10_000, 32, 2000
	b, m, _ := testBudget(t, size)
	// Half the size stays charged while the workers run, so a whole-size
	// charge is always refused and a small one still fits, however few
	// cores run the workers at once.
	base, ok := b.charge(size / 2)
	if !ok {
		t.Fatal("the base lease was refused on an empty budget")
	}
	var wg sync.WaitGroup
	var over sync.Once
	var fitted, refused [workers]int
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range rounds {
				cost := int64((w*7919+i*104729)%(size/3) + 1)
				if i%97 == 0 {
					cost = 3 * size // charged as the whole size
				}
				l, ok := b.charge(cost)
				if got := b.inFlight.Load(); got > size || got < 0 {
					over.Do(func() { t.Errorf("in flight = %d, outside 0 to %d", got, size) })
				}
				if !ok {
					refused[w]++
					continue
				}
				fitted[w]++
				if i%3 == 0 {
					l.shrink(cost / 2)
				}
				l.release()
				if i%5 == 0 {
					l.release()
				}
			}
		}()
	}
	wg.Wait()
	base.release()
	if got := b.inFlight.Load(); got != 0 {
		t.Errorf("in flight after every release = %d, want 0", got)
	}
	if got := memSeries(t, m, "straza_memory_in_flight_bytes", nil); got != 0 {
		t.Errorf("straza_memory_in_flight_bytes = %v, want 0", got)
	}
	var f, r int
	for w := range workers {
		f, r = f+fitted[w], r+refused[w]
	}
	if f == 0 || r == 0 {
		t.Errorf("%d charges fitted and %d were refused, want some of each", f, r)
	}
}

// TestMemBudgetRefusalLine pins the operator's Warn line of refusals: the
// first refusal logs it at once, later ones within the minute are counted
// and not logged, and the first refusal a minute or more after the last line
// logs it again with every refusal since that line, counted for each door.
// Every refusal counts in straza_memory_refused_total under its door.
func TestMemBudgetRefusalLine(t *testing.T) {
	t.Parallel()
	steps := []struct {
		at     time.Duration
		door   string
		counts [5]int // the counts the line names at the gateway, the decision route, for drafts, for imports and for answers, all 0 for no line
	}{
		{0, "gateway", [5]int{1, 0, 0, 0, 0}},
		{10 * time.Second, "decide", [5]int{}},
		{30 * time.Second, "answer", [5]int{}},
		{59 * time.Second, "gateway", [5]int{}},
		{61 * time.Second, "gateway", [5]int{2, 1, 0, 0, 1}},
		{62 * time.Second, "decide", [5]int{}},
		{90 * time.Second, "drafts", [5]int{}},
		{95 * time.Second, "import", [5]int{}},
		{100 * time.Second, "answer", [5]int{}},
		{5 * time.Minute, "gateway", [5]int{1, 1, 1, 1, 1}},
		{6 * time.Minute, "import", [5]int{0, 0, 0, 1, 0}},
		{7 * time.Minute, "answer", [5]int{0, 0, 0, 0, 1}},
	}
	rows := []struct {
		name    string
		goLimit int64
		line    string
	}{
		{"no Go memory limit", math.MaxInt64, wantFullNoLimitLog},
		{"the Go memory limit of a 4 GiB pod", goLimit4GiB, wantFullLog4GiB},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			log, buf := captureLogger()
			m := metrics.New(func() float64 { return 0 }, func() float64 { return 0 })
			b := newMemBudget(row.goLimit, log, m)
			start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
			for _, s := range steps {
				buf.Reset()
				b.now = func() time.Time { return start.Add(s.at) }
				b.refuse(s.door)
				var warns []string
				for _, line := range strings.Split(buf.String(), "\n") {
					if strings.Contains(line, "level=WARN") {
						warns = append(warns, line)
					}
				}
				switch want := fmt.Sprintf(row.line, s.counts[0], s.counts[1], s.counts[2], s.counts[3], s.counts[4]); {
				case s.counts == [5]int{} && len(warns) != 0:
					t.Errorf("at %v: Warn lines %q, want none", s.at, warns)
				case s.counts != [5]int{} && (len(warns) != 1 || !strings.Contains(warns[0], fmt.Sprintf("msg=%q", want))):
					t.Errorf("at %v: Warn lines %q, want one %q", s.at, warns, want)
				}
			}
			for door, want := range map[string]float64{"gateway": 4, "decide": 2, "drafts": 1, "import": 2, "answer": 3} {
				if got := memSeries(t, m, "straza_memory_refused_total", map[string]string{"door": door}); got != want {
					t.Errorf("straza_memory_refused_total{door=%q} = %v, want %v", door, got, want)
				}
			}
		})
	}
}

// TestRequestCost holds the cost of a request at each door against
// measured peaks, the cgroup peak above idle and the largest of three
// repeats: every row of 1 MiB and more and every decision row of 0.9 MB is charged at least its peak. b is
// the body's bytes, v its values as jsonlimit counts them, and n the sets
// with Rego that were active. The /mcp servers had none.
func TestRequestCost(t *testing.T) {
	t.Parallel()
	rows := []struct {
		door, row string
		b, v, n   int64
		peakMiB   float64
	}{
		{"gateway", "allowed string 1 MiB", 1048576, 9, 0, 9.1},
		{"gateway", "allowed string 4 MiB", 4190208, 9, 0, 26.3},
		{"gateway", "allowed keys 1 MiB", 1048576, 99989, 0, 10.4},
		{"gateway", "allowed keys 4 MiB", 4190208, 99989, 0, 25.3},
		{"gateway", "allowed nested 1 MiB", 1048576, 99976, 0, 9.8},
		{"gateway", "allowed nested 4 MiB", 4190208, 99976, 0, 25.4},
		{"gateway", "allowed mix 1 MiB", 1048576, 83255, 0, 8.4},
		{"gateway", "allowed mix 4 MiB", 4190208, 99985, 0, 29.3},
		{"gateway", "allowed empties 4 MiB", 4190208, 99986, 0, 12.5},
		{"gateway", "held keys 1 MiB", 1048576, 99990, 0, 38.3},
		{"gateway", "held keys 4 MiB", 4190208, 99990, 0, 56.7},
		{"gateway", "held empties 4 MiB", 4190208, 99987, 0, 15.4},
		{"gateway", "held objs1 4 MiB", 4190208, 99987, 0, 39.4},
		{"gateway", "held mix 1 MiB", 1048604, 83256, 0, 37.3},
		{"gateway", "held mix 4 MiB", 4190236, 99986, 0, 71.0},
		{"gateway", "held nested 1 MiB", 1048576, 99977, 0, 43.0},
		{"gateway", "held nested 4 MiB", 4190208, 99977, 0, 69.0},
		{"gateway", "held string 1 MiB", 1048604, 10, 0, 22.0},
		{"gateway", "held string 4 MiB", 4190236, 10, 0, 58.5},
		{"decide", "no Rego string 0.9 MB", 900000, 8, 0, 9.2},
		{"decide", "no Rego keys 0.9 MB", 900000, 99989, 0, 6.8},
		{"decide", "no Rego nested 0.9 MB", 900000, 99975, 0, 6.4},
		{"decide", "no Rego mix 0.9 MB", 900000, 78612, 0, 7.3},
		{"decide", "no Rego empties 0.9 MB", 900000, 99987, 0, 4.3},
		{"decide", "no Rego objs1 0.9 MB", 900000, 99987, 0, 4.9},
		{"decide", "one Rego set string 0.9 MB", 900000, 8, 1, 13.2},
		{"decide", "one Rego set keys 0.9 MB", 900000, 99989, 1, 28.1},
		{"decide", "one Rego set nested 0.9 MB", 900000, 99975, 1, 71.2},
		{"decide", "one Rego set mix 0.9 MB", 900000, 78612, 1, 45.0},
		{"decide", "one Rego set empties 0.9 MB", 900000, 99987, 1, 15.5},
		{"decide", "one Rego set objs1 0.9 MB", 900000, 99987, 1, 60.2},
		{"decide", "four Rego sets string 0.9 MB", 900000, 8, 4, 18.8},
		{"decide", "four Rego sets keys 0.9 MB", 900000, 99989, 4, 54.5},
		{"decide", "four Rego sets nested 0.9 MB", 900000, 99975, 4, 131.8},
		{"decide", "four Rego sets mix 0.9 MB", 900000, 78612, 4, 84.8},
		{"decide", "four Rego sets empties 0.9 MB", 900000, 99987, 4, 33.6},
		{"decide", "four Rego sets objs1 0.9 MB", 900000, 99987, 4, 109.0},
	}
	for _, row := range rows {
		t.Run(row.door+" "+row.row, func(t *testing.T) {
			t.Parallel()
			cost := decideCost(row.b, row.v, row.n)
			if row.door == "gateway" {
				cost = gatewayCost(row.b, row.v, row.n)
			}
			if peak := row.peakMiB * (1 << 20); float64(cost) < peak {
				t.Errorf("cost = %.2f MiB, under the measured peak of %.1f MiB by %.2f MiB",
					float64(cost)/(1<<20), row.peakMiB, (peak-float64(cost))/(1<<20))
			}
		})
	}
}

// TestRequestCostFormula pins the formula of each door on round numbers:
// b*24 + v*350 at the gateway and b*12 at the decision route, both adding
// b*(3+2n) + v*(700+200n) when n sets carry Rego, and b*3 for a held call.
// Each answers at least the floor of 128 KiB.
func TestRequestCostFormula(t *testing.T) {
	t.Parallel()
	const floor = 128 << 10
	rows := []struct {
		name                  string
		b, v, n               int64
		gateway, decide, held int64
	}{
		{"an empty body", 0, 0, 0, floor, floor, floor},
		{"a body of 2 KiB", 2048, 10, 0, floor, floor, floor},
		{"one byte under the floor at the gateway", 5461, 0, 0, floor, floor, floor},
		{"just over the floor at the gateway", 5462, 0, 0, 131_088, floor, floor},
		{"bytes only", 100_000, 0, 0, 2_400_000, 1_200_000, 300_000},
		{"values only", 0, 1000, 0, 350_000, floor, floor},
		{"no Rego", 100_000, 1000, 0, 2_750_000, 1_200_000, 300_000},
		{"one Rego set", 100_000, 1000, 1, 2_750_000 + 500_000 + 900_000, 1_200_000 + 500_000 + 900_000, 300_000},
		{"four Rego sets", 100_000, 1000, 4, 2_750_000 + 1_100_000 + 1_500_000, 1_200_000 + 1_100_000 + 1_500_000, 300_000},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := gatewayCost(row.b, row.v, row.n); got != row.gateway {
				t.Errorf("gatewayCost = %d, want %d", got, row.gateway)
			}
			if got := decideCost(row.b, row.v, row.n); got != row.decide {
				t.Errorf("decideCost = %d, want %d", got, row.decide)
			}
			if got := heldCost(row.b); got != row.held {
				t.Errorf("heldCost = %d, want %d", got, row.held)
			}
		})
	}
}

// TestAnswerCost holds the cost of a server's answer against the peaks
// measured for a REST answer of 16 MiB of each body, with the credential
// echo scan and without it: the live peak at GOGC=5 and the mapped peak of
// one call in a fresh process at GOGC=100. No row is charged less than
// either. Zero bytes cost nothing, and round numbers pin the
// formula: 12/5 of the answer's bytes plus 18 times its printed length with
// the scan and 9 times without, or what its decoded values hold plus 8 times
// its printed length with the scan and 5 times without, whichever is more.
func TestAnswerCost(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	peaks := []struct {
		body            string
		answer, printed int64
		scan            bool
		liveMiB, mapMiB float64
	}{
		{"ASCII words", 16777216, 16777218, true, 96.0, 194.3},
		{"ASCII words", 16777216, 16777218, false, 64.0, 82.0},
		{`{"pad":"xxx"}`, 16777216, 16777222, true, 108.0, 205.0},
		{`{"pad":"xxx"}`, 16777216, 16777222, false, 64.0, 66.5},
		{"only <", 16777216, 100663298, true, 421.5, 982.8},
		{"only <", 16777216, 100663298, false, 325.5, 470.5},
		{"only 0x01", 16777216, 100663298, true, 421.5, 974.2},
		{"only 0x01", 16777216, 100663298, false, 325.5, 409.3},
		{"only 0xff", 16777216, 150, true, 34.6, 34.9},
		{"only 0xff", 16777216, 150, false, 34.6, 34.8},
		{`only \`, 16777216, 33554434, true, 176.0, 314.4},
		{`only \`, 16777216, 33554434, false, 150.5, 150.7},
		{`only "`, 16777216, 33554434, true, 176.0, 381.6},
		{`only "`, 16777216, 33554434, false, 150.5, 189.4},
		{"%41 runs", 16777216, 16777218, true, 116.0, 211.6},
		{"%41 runs", 16777216, 16777218, false, 64.0, 80.5},
		{"12-byte base64 runs", 16777216, 16777218, true, 117.5, 230.2},
		{"12-byte base64 runs", 16777216, 16777218, false, 80.0, 82.6},
		{"GitHub issues", 16676619, 18308773, true, 135.3, 230.7},
		{"GitHub issues", 16676619, 18308773, false, 70.5, 112.0},
		{"a+ repeated", 16777216, 16777218, true, 124.0, 221.2},
		{"a+ repeated", 16777216, 16777218, false, 80.0, 79.7},
		{"base64 four levels deep", 16777216, 16777218, true, 128.8, 231.8},
		{"base64 four levels deep", 16777216, 16777218, false, 64.0, 82.8},
	}
	for _, row := range peaks {
		t.Run(fmt.Sprintf("%s scan %v", row.body, row.scan), func(t *testing.T) {
			t.Parallel()
			cost := float64(answerCost(row.answer, row.printed, 0, row.scan))
			for _, peak := range []float64{row.liveMiB, row.mapMiB} {
				if cost < peak*mib {
					t.Errorf("answerCost = %.2f MiB, under the measured peak of %.1f MiB", cost/mib, peak)
				}
			}
		})
	}
	formula := []struct {
		name                    string
		answer, printed, values int64
		scan                    bool
		want                    int64
	}{
		{"nothing read, with the scan", 0, 0, 0, true, 0},
		{"nothing read, without the scan", 0, 0, 0, false, 0},
		{"answer bytes only, while it is read", 5_000, 0, 0, false, 12_000},
		{"answer bytes only, with the scan", 5_000, 0, 0, true, 12_000},
		{"one printed byte with the scan", 0, 1, 0, true, 18},
		{"one printed byte without the scan", 0, 1, 0, false, 9},
		{"both with the scan", 100_000, 120_000, 0, true, 240_000 + 2_160_000},
		{"both without the scan", 100_000, 120_000, 0, false, 240_000 + 1_080_000},
		{"values that hold less than the price of the text", 100_000, 120_000, 720_000, false, 240_000 + 1_080_000},
		{"values that hold more, without the scan", 100_000, 120_000, 720_001, false, 720_001 + 600_000},
		{"values that hold more, with the scan", 100_000, 120_000, 2_000_000, true, 2_000_000 + 960_000},
	}
	for _, row := range formula {
		if got := answerCost(row.answer, row.printed, row.values, row.scan); got != row.want {
			t.Errorf("%s: answerCost(%d, %d, %d, %v) = %d, want %d", row.name, row.answer, row.printed, row.values, row.scan, got, row.want)
		}
	}
}

// TestReadCost pins the first charge of a request before its body is read:
// twice its Content-Length when that is known and not above the door's byte
// limit, otherwise twice the limit, and never less than the floor of 128
// KiB. With no byte limit, a body of unknown length is charged as the whole
// budget.
func TestReadCost(t *testing.T) {
	t.Parallel()
	const floor, limit = 128 << 10, 4 << 20
	rows := []struct {
		name          string
		length, limit int64
		want          int64
	}{
		{"a known length under the limit", 1 << 20, limit, 2 << 20},
		{"a known length at the limit", limit, limit, 2 * limit},
		{"a known length over the limit", limit + 1, limit, 2 * limit},
		{"an unknown length", -1, limit, 2 * limit},
		{"a small body", 2048, limit, floor},
		{"an empty body", 0, limit, floor},
		{"a small limit and an unknown length", -1, 1000, floor},
		{"a known length and no limit", 3 << 20, 0, 6 << 20},
		{"an unknown length and no limit", -1, 0, math.MaxInt64},
		{"the largest length and no limit", math.MaxInt64, 0, math.MaxInt64},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := readCost(row.length, row.limit); got != row.want {
				t.Errorf("readCost(%d, %d) = %d, want %d", row.length, row.limit, got, row.want)
			}
		})
	}
}

// TestMemLeaseSet pins the move of a lease to a request's computed cost: a
// lower cost always, a higher one only when the raise fits as a charge
// would, a cost above the size capped at the size, and nothing after the
// lease is released. Each row starts from a lease of 400 beside other
// charges of other, on a budget of 1000.
func TestMemLeaseSet(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name   string
		other  int64
		before func(l *memLease)
		cost   int64
		ok     bool
		after  int64 // in flight after the set, other included
	}{
		{"lower", 0, nil, 100, true, 100},
		{"lower to zero", 0, nil, 0, true, 0},
		{"a negative cost is zero", 0, nil, -5, true, 0},
		{"the same cost", 300, nil, 400, true, 700},
		{"lower on a full budget", 600, nil, 100, true, 700},
		{"raise that fits", 100, nil, 700, true, 800},
		{"raise to exactly the room", 300, nil, 700, true, 1000},
		{"raise one byte past the room", 301, nil, 700, false, 701},
		{"raise above the size alone is capped", 0, nil, 5000, true, 1000},
		{"raise above the size beside another charge", 1, nil, 5000, false, 401},
		{"raise after a shrink", 0, func(l *memLease) { l.shrink(100) }, 600, true, 600},
		{"raise after release does nothing", 200, func(l *memLease) { l.release() }, 700, false, 200},
		{"lower after release does nothing", 200, func(l *memLease) { l.release() }, 100, false, 200},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b, m, _ := testBudget(t, 1000)
			other, ok := b.charge(row.other)
			l, ok2 := b.charge(400)
			if !ok || !ok2 {
				t.Fatalf("the charges of %d and 400 were refused", row.other)
			}
			if row.before != nil {
				row.before(l)
			}
			if got := l.set(row.cost); got != row.ok {
				t.Errorf("set(%d) = %v, want %v", row.cost, got, row.ok)
			}
			if got := b.inFlight.Load(); got != row.after {
				t.Errorf("in flight = %d, want %d", got, row.after)
			}
			if got := memSeries(t, m, "straza_memory_in_flight_bytes", nil); got != float64(row.after) {
				t.Errorf("straza_memory_in_flight_bytes = %v, want %d", got, row.after)
			}
			l.release()
			other.release()
			if got := b.inFlight.Load(); got != 0 {
				t.Errorf("after both releases %d in flight, want 0", got)
			}
		})
	}
}

// TestMemLeaseSetConcurrent pins set under many goroutines: leases that
// charge, set, shrink and release at once never take what is in flight past
// the size or below zero, and leave zero. Goroutines that set one shared
// lease while it is released leave zero too.
func TestMemLeaseSetConcurrent(t *testing.T) {
	t.Parallel()
	const size, workers, rounds = 10_000, 32, 2000
	b, m, _ := testBudget(t, size)
	// Half the size stays charged while the workers run, so a set to the
	// whole size is always refused and a small one still fits, however few
	// cores run the workers at once.
	base, ok := b.charge(size / 2)
	if !ok {
		t.Fatal("the base lease was refused on an empty budget")
	}
	var wg sync.WaitGroup
	var outside sync.Once
	var raised, refused atomic.Int64
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range rounds {
				l, ok := b.charge(int64((w*7919+i*104729)%(size/4) + 1))
				if !ok {
					continue
				}
				cost := int64((w*31+i*17)%(size/2) + 1)
				if i%89 == 0 {
					cost = 3 * size
				}
				if l.set(cost) {
					raised.Add(1)
				} else {
					refused.Add(1)
				}
				if got := b.inFlight.Load(); got > size || got < 0 {
					outside.Do(func() { t.Errorf("in flight = %d, outside 0 to %d", got, size) })
				}
				if i%3 == 0 {
					l.shrink(cost / 3)
				}
				l.release()
			}
		}()
	}
	wg.Wait()
	base.release()
	if raised.Load() == 0 || refused.Load() == 0 {
		t.Errorf("%d sets fitted and %d were refused, want some of each", raised.Load(), refused.Load())
	}
	shared, ok := b.charge(100)
	if !ok {
		t.Fatal("the shared lease was refused on an empty budget")
	}
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range rounds / 10 {
				shared.set(int64((i*13 + j*7) % size))
				if i == workers/2 && j == rounds/20 {
					shared.release()
				}
			}
		}()
	}
	wg.Wait()
	shared.release()
	if got := b.inFlight.Load(); got != 0 {
		t.Errorf("in flight after every release = %d, want 0", got)
	}
	if got := memSeries(t, m, "straza_memory_in_flight_bytes", nil); got != 0 {
		t.Errorf("straza_memory_in_flight_bytes = %v, want 0", got)
	}
}

// TestMemBudgetRefusalFlush pins that the Warn lines count every refusal: a
// refusal inside the minute after a line arms one flush for the rest of
// that minute, which writes the line with the refusals it holds then, and
// no line follows another within a minute. Once the server has been idle
// for a minute the counts of the lines add up to the counter.
func TestMemBudgetRefusalFlush(t *testing.T) {
	t.Parallel()
	steps := []struct {
		at    time.Duration
		fire  bool          // the armed flush fires instead of a refusal
		count int           // the count the line names, 0 for no line
		arms  time.Duration // the flush the step arms, 0 for none
	}{
		{0, false, 1, 0},
		{10 * time.Second, false, 0, 50 * time.Second},
		{20 * time.Second, false, 0, 0},
		{60 * time.Second, true, 2, 0},
		{70 * time.Second, false, 0, 50 * time.Second},
		{120 * time.Second, true, 1, 0},
		{200 * time.Second, false, 1, 0},
		{230 * time.Second, false, 0, 30 * time.Second},
		{261 * time.Second, false, 2, 0},
		{262 * time.Second, false, 0, 0},
		{263 * time.Second, true, 0, 58 * time.Second},
		{321 * time.Second, true, 1, 0},
		{400 * time.Second, false, 1, 0},
		{410 * time.Second, false, 0, 50 * time.Second},
		{461 * time.Second, false, 2, 0},
		{462 * time.Second, true, 0, 0},
	}
	log, buf := captureLogger()
	m := metrics.New(func() float64 { return 0 }, func() float64 { return 0 })
	b := newMemBudget(math.MaxInt64, log, m)
	type flush struct {
		d time.Duration
		f func()
	}
	var armed []flush
	b.after = func(d time.Duration, f func()) { armed = append(armed, flush{d, f}) }
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	written := 0
	for _, s := range steps {
		buf.Reset()
		b.now = func() time.Time { return start.Add(s.at) }
		before := len(armed)
		if s.fire {
			if len(armed) == 0 {
				t.Fatalf("at %v: no flush is armed", s.at)
			}
			f := armed[0].f
			armed, before = armed[1:], before-1
			f()
		} else {
			b.refuse("gateway")
		}
		var warns []string
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, "level=WARN") {
				warns = append(warns, line)
			}
		}
		switch want := fmt.Sprintf(wantFullNoLimitLog, s.count, 0, 0, 0, 0); {
		case s.count == 0 && len(warns) != 0:
			t.Errorf("at %v: Warn lines %q, want none", s.at, warns)
		case s.count > 0 && (len(warns) != 1 || !strings.Contains(warns[0], fmt.Sprintf("msg=%q", want))):
			t.Errorf("at %v: Warn lines %q, want one %q", s.at, warns, want)
		}
		written += s.count
		switch newly := armed[before:]; {
		case s.arms == 0 && len(newly) != 0:
			t.Errorf("at %v: armed %d flushes, want none", s.at, len(newly))
		case s.arms > 0 && (len(newly) != 1 || newly[0].d != s.arms):
			t.Errorf("at %v: armed %v, want one flush in %v", s.at, newly, s.arms)
		}
	}
	if len(armed) != 0 {
		t.Errorf("%d flushes still armed after the server went idle, want none", len(armed))
	}
	if got := memSeries(t, m, "straza_memory_refused_total", map[string]string{"door": "gateway"}); got != float64(written) {
		t.Errorf("the Warn lines counted %d refusals, the counter %v", written, got)
	}
}
