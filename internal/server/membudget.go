package server

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/strazahq/straza/internal/server/metrics"
)

// noLimitBudget is the memory budget when Go has no memory limit: half of
// four fifths of 512 MiB, the budget of a 512 MiB pod, whose Go limit
// strazad sets to four fifths of the pod's.
const noLimitBudget = (512 << 20) * 4 / 5 / 2

// The operator's lines of the memory budget. budgetLine and
// budgetNoLimitLine are the Info line at start, with and without a Go
// memory limit. budgetFullLog and budgetFullNoLimitLog are the Warn line of
// refusals, at most once a minute.
const (
	budgetLine           = "strazad admits requests up to a memory budget of %d MiB in flight, half of its Go memory limit of %d MiB."
	budgetNoLimitLine    = "strazad found no memory limit, so its memory budget for requests in flight is 204 MiB, the budget of a 512 MiB pod. Set GOMEMLIMIT to raise it."
	budgetFullLog        = "strazad refused requests, because its memory budget for requests in flight was full: %d MiB, half of its memory limit of %d MiB. Refusals since this line was last written: %d at the gateway, %d at the decision route, %d for drafts, %d for imports and %d for answers of servers. The callers were told to retry. Raise strazad's memory limit if this line repeats for the gateway or the decision route. A draft that is refused again is better split into smaller drafts. An answer that is dropped again needs a smaller page or a filter in the call, or a higher memory limit."
	budgetFullNoLimitLog = "strazad refused requests, because its memory budget for requests in flight was full: 204 MiB, the budget of a 512 MiB pod. Refusals since this line was last written: %d at the gateway, %d at the decision route, %d for drafts, %d for imports and %d for answers of servers. The callers were told to retry. Raise strazad's memory limit if this line repeats. A draft that is refused again is better split into smaller drafts. An answer that is dropped again needs a smaller page or a filter in the call, or a higher memory limit."
)

// memBudget counts the memory that requests at the gateway, the decision
// route, the drafts routes and the OpenAPI import route, the drafts
// checker's passes and the answers of servers to gateway calls hold while
// they run, against size, half of Go's memory limit. A request whose charge
// would pass size is refused and its caller told to retry, so the process
// lives. charge and the methods of a lease are lock-free and safe from any
// goroutine.
type memBudget struct {
	size     int64
	goLimit  int64 // math.MaxInt64 when Go has no memory limit
	inFlight atomic.Int64
	log      *slog.Logger
	metrics  *metrics.Set
	now      func() time.Time
	after    func(time.Duration, func()) // time.AfterFunc, which a test replaces

	// mu guards the refusals since the last Warn line, its time and
	// whether a flush of the refusals is armed.
	mu       sync.Mutex
	refusals doorRefusals
	warnedAt time.Time
	armed    bool
}

// doorRefusals counts the refusals of the memory budget at each of its
// doors, as the Warn line names them.
type doorRefusals struct{ gateway, decide, drafts, imports, answer int }

// newMemBudget builds the budget for Go's memory limit goLimit, as
// debug.SetMemoryLimit(-1) answers it, sets the budget gauge and logs the
// one Info line of its size.
func newMemBudget(goLimit int64, log *slog.Logger, m *metrics.Set) *memBudget {
	b := &memBudget{size: memBudgetSize(goLimit), goLimit: goLimit, log: log, metrics: m, now: time.Now,
		after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
	m.SetMemoryBudget(float64(b.size))
	if goLimit == math.MaxInt64 {
		log.Info(budgetNoLimitLine)
	} else {
		log.Info(fmt.Sprintf(budgetLine, b.size>>20, goLimit>>20))
	}
	return b
}

// memBudgetSize answers half of goLimit, and noLimitBudget when Go has no
// memory limit.
func memBudgetSize(goLimit int64) int64 {
	if goLimit == math.MaxInt64 {
		return noLimitBudget
	}
	return goLimit / 2
}

// charge charges cost bytes and answers the lease the caller defers
// release of, or false when the charge would pass the size. A cost above
// the size is charged as the size, so such a request runs only when nothing
// else is charged.
func (b *memBudget) charge(cost int64) (*memLease, bool) {
	cost = min(max(cost, 0), b.size)
	if !b.reserve(cost) {
		return nil, false
	}
	b.metrics.AddMemoryInFlight(float64(cost))
	l := &memLease{budget: b}
	l.cost.Store(cost)
	return l, true
}

// reserve adds cost to what is in flight and answers true, or answers false
// and adds nothing when the sum would pass the size.
func (b *memBudget) reserve(cost int64) bool {
	for {
		held := b.inFlight.Load()
		if held+cost > b.size {
			return false
		}
		if b.inFlight.CompareAndSwap(held, held+cost) {
			return true
		}
	}
}

// refuse counts one request at door, gateway, decide, drafts, import or
// answer, that did not fit, and logs the Warn line with the refusals at
// each door since the last line when that line is a minute old or there
// was none. A refusal inside the minute arms one flush for the rest of it,
// so no refusal goes unwritten when no other follows.
func (b *memBudget) refuse(door string) {
	b.metrics.MemoryRefused(door)
	b.mu.Lock()
	switch door {
	case "gateway":
		b.refusals.gateway++
	case "decide":
		b.refusals.decide++
	case "drafts":
		b.refusals.drafts++
	case "import":
		b.refusals.imports++
	case "answer":
		b.refusals.answer++
	}
	n := b.takeRefusals()
	b.mu.Unlock()
	b.warnRefusals(n)
}

// flush writes the Warn line of the refusals counted since the last line,
// once the minute of that line is over, and is what refuse arms.
func (b *memBudget) flush() {
	b.mu.Lock()
	b.armed = false
	n := b.takeRefusals()
	b.mu.Unlock()
	b.warnRefusals(n)
}

// takeRefusals answers the refusals to write and starts a new minute when
// the last line is a minute old or there was none. Inside the minute it
// answers none and arms a flush for the rest of it, unless one is armed.
// The caller holds mu.
func (b *memBudget) takeRefusals() doorRefusals {
	if b.refusals == (doorRefusals{}) {
		return doorRefusals{}
	}
	now := b.now()
	if !b.warnedAt.IsZero() && now.Sub(b.warnedAt) < time.Minute {
		if !b.armed {
			b.armed = true
			b.after(b.warnedAt.Add(time.Minute).Sub(now), b.flush)
		}
		return doorRefusals{}
	}
	n := b.refusals
	b.refusals, b.warnedAt = doorRefusals{}, now
	return n
}

// warnRefusals logs the Warn line of the refusals n, and nothing for none.
func (b *memBudget) warnRefusals(n doorRefusals) {
	switch {
	case n == (doorRefusals{}):
	case b.goLimit == math.MaxInt64:
		b.log.Warn(fmt.Sprintf(budgetFullNoLimitLog, n.gateway, n.decide, n.drafts, n.imports, n.answer))
	default:
		b.log.Warn(fmt.Sprintf(budgetFullLog, b.size>>20, b.goLimit>>20, n.gateway, n.decide, n.drafts, n.imports, n.answer))
	}
}

// refusalMsg answers tooLarge for a request whose cost is above the whole
// size, which only an empty budget serves, and full for any other request
// that does not fit.
func (b *memBudget) refusalMsg(cost int64, full, tooLarge string) string {
	if cost > b.size {
		return tooLarge
	}
	return full
}

// memLease is one request's charge against a memBudget.
type memLease struct {
	budget *memBudget
	cost   atomic.Int64 // -1 once released
	shrunk atomic.Bool
}

// release frees what the lease holds. A second release, and a release of a
// nil lease, does nothing.
func (l *memLease) release() {
	if l == nil {
		return
	}
	if c := l.cost.Swap(-1); c > 0 {
		l.budget.inFlight.Add(-c)
		l.budget.metrics.AddMemoryInFlight(-float64(c))
	}
}

// set moves the lease to cost, capped at the budget's size: down always,
// and up only when the raise fits as a charge of it would. It answers
// false, and moves nothing, when the raise does not fit or the lease is
// released.
func (l *memLease) set(cost int64) bool {
	b := l.budget
	cost = min(max(cost, 0), b.size)
	for {
		c := l.cost.Load()
		if c < 0 {
			return false
		}
		if cost > c && !b.reserve(cost-c) {
			return false
		}
		if l.cost.CompareAndSwap(c, cost) {
			if cost < c {
				b.inFlight.Add(cost - c)
			}
			b.metrics.AddMemoryInFlight(float64(cost - c))
			return true
		}
		if cost > c {
			b.inFlight.Add(c - cost) // the lease moved meanwhile: give the raise back
		}
	}
}

// shrink lowers the lease to cost, once. A later shrink, one to a cost not
// lower than the lease holds and one after release do nothing.
func (l *memLease) shrink(cost int64) {
	if l == nil || !l.shrunk.CompareAndSwap(false, true) {
		return
	}
	cost = max(cost, 0)
	for {
		c := l.cost.Load()
		if cost >= c {
			return
		}
		if l.cost.CompareAndSwap(c, cost) {
			l.budget.inFlight.Add(cost - c)
			l.budget.metrics.AddMemoryInFlight(float64(cost - c))
			return
		}
	}
}

// requestFloor is the least a request is charged at either door, while it
// is read, decided or held. A 2 KiB call that waits on a slow tool holds
// 80 to 128 KB.
const requestFloor = 128 << 10

// readCost answers the charge of a request at a door before its body is
// read: twice n, its Content-Length, when that is known and not above the
// door's byte limit, otherwise twice the limit, and at least requestFloor.
// A limit of 0 is none, so a body of unknown length is then charged as the
// whole budget.
func readCost(n, limit int64) int64 {
	switch {
	case limit > 0 && (n < 0 || n > limit):
		n = limit
	case n < 0:
		return math.MaxInt64
	}
	if n > math.MaxInt64/2 {
		return math.MaxInt64
	}
	return max(2*n, requestFloor)
}

// gatewayCost and decideCost answer the bytes a request holds while it runs
// at the gateway and at the decision route, from its body's bytes b, its
// values v as jsonlimit counts them, and n, the sets of the live snapshot
// that carry Rego, and at least requestFloor. The factors cover the peak of
// one request of 0.9 MB and more. A smaller request can hold 1 to 5 MiB
// above its cost on a server that has just started, and the half of the
// limit outside the budget carries that.
func gatewayCost(b, v, n int64) int64 {
	return max(b*24+v*350+regoCost(b, v, n), requestFloor)
}

func decideCost(b, v, n int64) int64 { return max(b*12+regoCost(b, v, n), requestFloor) }

// regoCost is what n sets with Rego add to a request at either door.
func regoCost(b, v, n int64) int64 {
	if n < 1 {
		return 0
	}
	return b*(3+2*n) + v*(700+200*n)
}

// heldCost is the charge of a gateway call while its tool runs or it waits
// for a person, and at least requestFloor.
func heldCost(b int64) int64 { return max(b*3, requestFloor) }

// draftCost is the charge of a draft request while it runs, and of one
// pass of the drafts checker, from textBytes, the draft's text as
// drafts.DraftSize measures it, and at least requestFloor. The factor
// covers the peak of one checker pass of a 650 KB draft, about 120 MiB.
func draftCost(textBytes int64) int64 { return max(textBytes*200, requestFloor) }

// The factors of answerCost. An answer's bytes cost answerReadTimes over
// answerReadPer while it is read, and the length JSON prints for its text
// costs answerPrintedScan when the credential echo scan runs over it and
// answerPrintedNoScan when it does not. Beside its decoded values an answer
// holds answerHeldScan or answerHeldNoScan times that length.
const (
	answerReadTimes     = 12
	answerReadPer       = 5
	answerPrintedScan   = 18
	answerPrintedNoScan = 9
	answerHeldScan      = 8
	answerHeldNoScan    = 5
)

// answerCost is what a server's answer to a gateway call holds while it is
// read, scanned and written to the agent, from answerBytes, its bytes so
// far, and printedBytes, the length JSON prints for its text, which a read
// still running gives as its bytes, the length of plain text, and
// valueBytes, what its decoded values hold beside their text. scan says
// that the echo scan runs. It is the larger of two prices. That of its text
// covers the measured peak of every REST answer of 1 MiB and more in a
// strazad that had just started, of plain and of escaped text alike. That of
// its values covers the measured live peak of a remote server's answer of
// many small values, which hold many times their text.
func answerCost(answerBytes, printedBytes, valueBytes int64, scan bool) int64 {
	printed, held := int64(answerPrintedNoScan), int64(answerHeldNoScan)
	if scan {
		printed, held = answerPrintedScan, answerHeldScan
	}
	return max(answerBytes*answerReadTimes/answerReadPer+printedBytes*printed, printedBytes*held+valueBytes)
}

// heldChargeKey is the context key of a gateway request's heldCharge.
type heldChargeKey struct{}

// heldCharge is the lease of a gateway request and the cost it shrinks to
// when the request waits for a person.
type heldCharge struct {
	lease *memLease
	cost  int64
}

// withHeldCharge answers ctx carrying the lease l of a gateway request and
// its held cost.
func withHeldCharge(ctx context.Context, l *memLease, cost int64) context.Context {
	return context.WithValue(ctx, heldChargeKey{}, heldCharge{lease: l, cost: cost})
}

// shrinkForWait shrinks the charge of the gateway request ctx belongs to
// its held cost. A context without one, such as the grant route's, is left
// as it is.
func shrinkForWait(ctx context.Context) {
	if h, ok := ctx.Value(heldChargeKey{}).(heldCharge); ok {
		h.lease.shrink(h.cost)
	}
}

// regoSets answers the sets of the live snapshot that carry Rego.
func (a *App) regoSets() int64 {
	if cur := a.snapshots.Current(); cur != nil {
		return int64(cur.RegoSets)
	}
	return 0
}
