package manager

import (
	"bytes"
	"context"
	"io"
	"mime"
	"net/http"
	"strconv"
)

// maxAnswerBytes is the most one message of an MCP server's answer may hold.
// strazad holds a message whole while it decodes it, so with no bound one
// large answer could take all its memory and stop every agent's calls.
const maxAnswerBytes = 16 << 20

// AnswerTooLargeError is the error of a read of an MCP server's answer that
// passed maxAnswerBytes in one message, or of a rest server's answer that
// passed the limit of its tool. Its text ends the health reason of a
// command server, or of a remote one that answers in JSON, whose listing
// passed the cap. The gateway answers a tool call that passed it with a
// sentence of its own.
type AnswerTooLargeError struct {
	// Limit is the limit of the rest server's tool, and 0 for the cap of
	// an MCP server.
	Limit int64
}

func (e *AnswerTooLargeError) Error() string {
	if e.Limit > 0 {
		return "the API sent an answer larger than " + SizeWords(e.Limit) + ", the limit of the tool, which Straza does not accept"
	}
	return "the server sent an answer larger than 16 MiB, which Straza does not accept. Make the server answer in smaller pages."
}

// SizeWords writes n bytes as N MiB when it is a whole number of MiB, else
// as N KiB when it is a whole number of KiB, else as N bytes.
func SizeWords(n int64) string {
	switch {
	case n%(1<<20) == 0:
		return strconv.FormatInt(n>>20, 10) + " MiB"
	case n%(1<<10) == 0:
		return strconv.FormatInt(n>>10, 10) + " KiB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}

// answerSplit says where one message of an answer ends.
type answerSplit int

const (
	splitNone  answerSplit = iota // the whole stream is one message, as a JSON body
	splitEvent                    // a blank line ends one, as in an event stream
	splitLine                     // a newline ends one, as on a stdio stream
)

// answerFree is how much of a message a read takes before it books any of
// it, so that a small message books nothing and no booking comes before
// bytes arrived.
const answerFree = 4 << 10

// answerBook books the memory of one answer, or of one message of a remote
// server's answer, on the charge its context carries, ahead of the bytes
// read and at the price of plain text, with the size as the printed length
// too. The first answerFree bytes, and one more that shows whether the
// message ends there, are read with no booking. Then the booked size
// doubles up to 256 KiB, and each later step adds 256 KiB, never more than
// most, the most bytes the read may take. So a booking is never more than
// 256 KiB above the bytes read. booked is 0 until the first booking.
type answerBook struct {
	ctx          context.Context
	most, booked int64
}

// ahead books past n, the bytes read so far, once n reached what may be
// read, and answers how many more bytes the read may take before it books
// again, 0 once most is booked. It answers false when the charge refused.
func (b *answerBook) ahead(n int64) (int64, bool) {
	limit := b.booked
	if limit == 0 {
		limit = min(answerFree+1, b.most)
	}
	for n >= limit && limit < b.most {
		base := max(b.booked, answerFree)
		next := base + min(base, 256<<10)
		next = min(next, b.most)
		if !chargeAnswer(b.ctx, next, next) {
			return 0, false
		}
		b.booked, limit = next, next
	}
	return max(limit-n, 0), true
}

// answerReader reads what an MCP server sends through r and fails with
// AnswerTooLargeError once one message holds more than maxAnswerBytes. The
// byte that ends a message is not counted. The error stays for every later
// read, so a drain after it reads nothing more, and tripped, when set, runs
// once when it first occurs. book, when set, books each message ahead of
// its bytes, each from its free bytes again, and a refusal fails the read
// with ErrAnswerNoMemory, which stays as well and runs starved, when set,
// once.
type answerReader struct {
	r       io.Reader
	split   answerSplit
	tripped func()
	book    *answerBook
	starved func()
	n       int64 // bytes of the current message so far
	text    bool  // the current line of an event stream holds a byte other than \r
	err     error
}

func (a *answerReader) Read(p []byte) (int, error) {
	if a.err != nil {
		return 0, a.err
	}
	if a.book != nil {
		room, ok := a.book.ahead(a.n)
		if !ok {
			a.err = ErrAnswerNoMemory
			if a.starved != nil {
				a.starved()
			}
			return 0, a.err
		}
		if room > 0 && int64(len(p)) > room {
			p = p[:room]
		}
	}
	n, err := a.r.Read(p)
	if a.over(p[:n]) {
		a.err = &AnswerTooLargeError{}
		if a.tripped != nil {
			a.tripped()
		}
		return 0, a.err
	}
	return n, err
}

// over counts b into the current message and reports whether a message
// passed maxAnswerBytes. An event ends at a line that holds nothing but \r,
// which is where the SDK's event scanner ends one too.
func (a *answerReader) over(b []byte) bool {
	for a.split != splitNone {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break
		}
		if a.n += int64(i); a.n > maxAnswerBytes {
			return true
		}
		ends := a.split == splitLine || !a.text && len(bytes.TrimLeft(b[:i], "\r")) == 0
		a.n, a.text, b = a.n+1, false, b[i+1:]
		if ends {
			a.n = 0
			if a.book != nil {
				// The bytes of the next message in this read came under the
				// booking of this one. The next read books the next message
				// past them, from its free bytes again.
				a.book.booked = 0
			}
		}
	}
	a.n += int64(len(b))
	a.text = a.text || a.split == splitEvent && len(bytes.TrimLeft(b, "\r")) > 0
	return a.n > maxAnswerBytes
}

// answerBody is a response body read through an answerReader.
type answerBody struct {
	answerReader
	io.Closer
}

// capAnswers reads every answer of a remote MCP server through an
// answerReader: an event stream event by event, because it may live for
// hours, and any other body whole. When the answer to a request whose
// context carries a callTrace passes the cap, the reader marks the trace and
// cancels the request's context (callTrace.answerTooLarge). When the
// request's context carries an AnswerCharge, each message is booked on it,
// and a refusal marks the trace and cancels the context in the same way
// (callTrace.answerNoMemory).
type capAnswers struct{ base http.RoundTripper }

func (c capAnswers) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	body := &answerBody{answerReader: answerReader{r: resp.Body}, Closer: resp.Body}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == "text/event-stream" {
		body.split = splitEvent
	}
	ctx := req.Context()
	if tr, _ := ctx.Value(traceKey{}).(*callTrace); tr != nil {
		body.tripped = tr.answerTooLarge
		body.starved = tr.answerNoMemory
	}
	if _, charged := ctx.Value(answerChargeKey{}).(AnswerCharge); charged {
		body.book = &answerBook{ctx: ctx, most: maxAnswerBytes + 1}
	}
	resp.Body = body
	return resp, nil
}
