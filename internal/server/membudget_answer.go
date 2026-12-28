package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/manager"
)

// answerCharge books the answer of one gateway call's server on the lease
// of the call's request, on top of held, the cost the lease holds while the
// call waits. book is the manager.AnswerCharge of the call, and every method
// is safe from more than one goroutine.
type answerCharge struct {
	lease *memLease
	held  int64

	mu       sync.Mutex
	booked   int64 // the lease this charge raised to, 0 while it holds no raise
	printed  int64 // the printed length of the booking that raised the lease last
	done     bool  // book answered false or the call ended, so book answers false
	tooLarge bool  // the answer needs more than the whole budget
}

// withAnswerCharge answers ctx carrying the answer charge of a call on the
// held charge of the gateway request ctx belongs to, and that charge. A
// context without a held charge is answered as it is, with no charge.
func withAnswerCharge(ctx context.Context) (context.Context, *answerCharge) {
	h, ok := ctx.Value(heldChargeKey{}).(heldCharge)
	if !ok {
		return ctx, nil
	}
	c := &answerCharge{lease: h.lease, held: h.cost}
	return manager.WithAnswerCharge(ctx, c.book), c
}

// book charges an answer of answerBytes, printed as printedBytes, with or
// without the echo scan, and reports whether it fits. The held cost covers
// the first requestFloor of its cost, so a cost at or under it books
// nothing, and a higher one raises the lease to the held cost plus the rest.
// A lease this charge already raised that far stays as it is, so a smaller
// later size changes nothing. A raise past the whole budget marks the answer
// as too large. That raise, and one the budget has no room for, counts one
// refusal at the door answer and lowers the lease to the held cost at once,
// so that a dropped answer does not keep its booking while its request
// ends. From then on, and once the charge is closed, book answers false and
// counts nothing.
func (c *answerCharge) book(answerBytes, printedBytes, valueBytes int64, scan bool) bool {
	cost := answerCost(answerBytes, printedBytes, valueBytes, scan)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.done:
		return false
	case cost <= requestFloor:
		return true
	}
	want := c.held + cost - requestFloor
	switch {
	case want <= c.booked:
		return true
	case want > c.lease.budget.size:
		c.tooLarge = true
	case c.lease.set(want):
		c.booked, c.printed = want, printedBytes
		return true
	}
	c.lease.set(c.held)
	c.booked, c.done = 0, true
	c.lease.budget.refuse("answer")
	return false
}

// close ends the charge when its call ended, so that a reader that still
// runs books nothing more. The lease keeps what was booked until the
// request releases it. A nil charge, and a second close, does nothing.
func (c *answerCharge) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done = true
}

// answerWriteBase and answerWritePer64KiB bound the write to the agent of
// an answer that raised its call's lease: the base, and one more step for
// each 64 KiB that JSON prints of it. Tests shorten them.
var (
	answerWriteBase     = 30 * time.Second
	answerWritePer64KiB = time.Second
)

// writeBound answers how long the write of the answer may take, from the
// printed length of the booking that raised the lease last, and false when
// the charge holds no raise, as a nil charge and a refused one hold none.
// A closed charge keeps its bound, since the write follows the close.
func (c *answerCharge) writeBound() (time.Duration, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.booked == 0 {
		return 0, false
	}
	return answerWriteBase + time.Duration(c.printed/(64<<10))*answerWritePer64KiB, true
}

// boundAnswerWrite sets a write deadline on the connection of w when the
// answer charge c holds a raise, so that an agent that stops reading cannot
// keep the charge: the write fails, the handler returns and the lease is
// released. net/http clears the deadline after each request, so the last
// flush of this answer keeps it and a later request on a kept-alive
// connection gets none.
func boundAnswerWrite(w http.ResponseWriter, c *answerCharge) {
	if bound, ok := c.writeBound(); ok {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(bound))
	}
}

// markedTooLarge reports whether book dropped the answer because it needs
// more than the whole budget, which no wait makes room for. A nil charge is
// not marked.
func (c *answerCharge) markedTooLarge() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tooLarge
}
