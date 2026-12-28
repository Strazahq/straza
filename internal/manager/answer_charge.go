package manager

import (
	"context"
	"errors"
)

// AnswerCharge books the memory that a call's answer costs against the
// caller's budget and reports whether it fits. answerBytes is the size of
// the answer so far. printedBytes is the true length JSON prints for the
// answer, or the answer's bytes as an estimate while it is still being
// read. valueBytes is what the values of the answer hold once they are
// decoded, beside their text, for the bytes read so far while it is still
// being read. scan says that the credential echo scan will run over it. It is
// called more than once for one call, with growing sizes and from more
// than one goroutine. After a false the answer must be dropped.
type AnswerCharge func(answerBytes, printedBytes, valueBytes int64, scan bool) bool

type answerChargeKey struct{}

// answerScanKey is the context key under which Manager.Do carries
// whether the echo scan will run over the call's answer, so that every
// booking of the call says so, the read's too.
type answerScanKey struct{}

// withAnswerScan answers a context that carries scan for chargeAnswer.
func withAnswerScan(ctx context.Context, scan bool) context.Context {
	return context.WithValue(ctx, answerScanKey{}, scan)
}

// WithAnswerCharge returns a context that carries charge to the runtimes and
// to Manager.Do. A call whose context carries none is not charged.
func WithAnswerCharge(ctx context.Context, charge AnswerCharge) context.Context {
	return context.WithValue(ctx, answerChargeKey{}, charge)
}

// ErrAnswerNoMemory is the error of a call whose answer, or the text of its
// error, was dropped because the caller's budget had no room for it. The
// call may have been sent and may have run.
var ErrAnswerNoMemory = errors.New("the answer was dropped for lack of memory")

// chargeAnswer books an answer on the charge that ctx carries, with the
// scan flag ctx carries, and reports true when ctx carries no charge.
func chargeAnswer(ctx context.Context, answerBytes, printedBytes, valueBytes int64) bool {
	charge, _ := ctx.Value(answerChargeKey{}).(AnswerCharge)
	scan, _ := ctx.Value(answerScanKey{}).(bool)
	return charge == nil || charge(answerBytes, printedBytes, valueBytes, scan)
}
