package manager

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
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
// 256 KiB above the bytes read. booked is 0 until the first booking. values
// counts what the values read so far hold once they are decoded, for an
// answer that is decoded.
type answerBook struct {
	ctx          context.Context
	most, booked int64
	values       valueCount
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
		if !chargeAnswer(b.ctx, next, next, b.values.held) {
			return 0, false
		}
		b.booked, limit = next, next
	}
	return max(limit-n, 0), true
}

// end books the message that ended after n bytes with all its values, before
// it is decoded, and starts over for the next message, whose first bytes may
// have come in the same read. A message with no booking so far, and one with
// no values, books nothing. It answers false when the charge refused.
func (b *answerBook) end(n int64) bool {
	ok := b.booked == 0 || b.values.held == 0 || chargeAnswer(b.ctx, n, n, b.values.held)
	b.booked, b.values = 0, valueCount{}
	return ok
}

// copied books a copy of an answer of read bytes that turns it into text
// bytes of UTF-8, before the copy is made. Both are held at once, so both
// count as the answer's size, and the text alone is printed. A copy that fits
// the free bytes with what it was made of books nothing. It answers false
// when the charge refused.
func (b *answerBook) copied(read, text int64) bool {
	return read+text <= answerFree || chargeAnswer(b.ctx, read+text, text, 0)
}

// answerReader reads what an MCP server sends through r and fails with
// AnswerTooLargeError once one message holds more than maxAnswerBytes. The
// byte that ends a message is not counted. The error stays for every later
// read, so a drain after it reads nothing more, and tripped, when set, runs
// once when it first occurs. book, when set, books each message ahead of
// its bytes, each from its free bytes again, and once more with all its
// values before its end is handed on. A refusal fails the read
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
			return 0, a.starve()
		}
		if room > 0 && int64(len(p)) > room {
			p = p[:room]
		}
	}
	n, err := a.r.Read(p)
	over, booked := a.take(p[:n])
	if over {
		a.err = &AnswerTooLargeError{}
		if a.tripped != nil {
			a.tripped()
		}
		return 0, a.err
	}
	// The end of the stream ends its last message as well.
	if booked && a.book != nil && errors.Is(err, io.EOF) {
		booked = a.book.end(a.n)
	}
	if !booked {
		return 0, a.starve()
	}
	return n, err
}

// starve fails the read for good, because the charge refused a booking.
func (a *answerReader) starve() error {
	a.err = ErrAnswerNoMemory
	if a.starved != nil {
		a.starved()
	}
	return a.err
}

// take counts b into the current message. over reports that a message passed
// maxAnswerBytes, and booked is false when the charge refused a message that
// ended in b. An event ends at a line that holds nothing but \r, which is
// where the SDK's event scanner ends one too.
func (a *answerReader) take(b []byte) (over, booked bool) {
	for a.split != splitNone {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break
		}
		if a.n += int64(i); a.n > maxAnswerBytes {
			return true, true
		}
		if a.book != nil {
			a.book.values.read(b[:i+1])
		}
		ends := a.split == splitLine || !a.text && len(bytes.TrimLeft(b[:i], "\r")) == 0
		a.n, a.text, b = a.n+1, false, b[i+1:]
		if ends {
			// The bytes of the next message in this read came under the booking
			// of this one. The next read books the next message past them, from
			// its free bytes again.
			if a.book != nil && !a.book.end(a.n) {
				return false, false
			}
			a.n = 0
		}
	}
	a.n += int64(len(b))
	a.text = a.text || a.split == splitEvent && len(bytes.TrimLeft(b, "\r")) > 0
	if a.book != nil {
		a.book.values.read(b)
	}
	return a.n > maxAnswerBytes, true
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
// (callTrace.answerNoMemory). The JSON answer of a tool call goes on as one
// event (asEvent). The body of an answer with a status outside 2xx is
// dropped unread.
type capAnswers struct{ base http.RoundTripper }

func (c capAnswers) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The SDK would read a JSON-RPC error in the body and hand it on in
		// place of the status. A 502 that a proxy wraps that way would read as
		// the server's own answer to a call that may have run, and a 404 to
		// the session as anything but a lost session.
		_ = resp.Body.Close()
		resp.Body = http.NoBody
		return resp, nil
	}
	body := &answerBody{answerReader: answerReader{r: resp.Body}, Closer: resp.Body}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt == "text/event-stream" {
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
	if tr, _ := ctx.Value(traceKey{}).(*callTrace); tr != nil && tr.cancel != nil && mt == "application/json" {
		// Only a tool call can be cancelled by its trace. A listing and the
		// handshake keep their JSON body, because the health reason quotes
		// the error of its read.
		asEvent(resp)
	}
	return resp, nil
}

// asEvent hands the JSON body of resp to the SDK as an event stream of one
// event. The SDK ends the whole session, with every call in flight on it,
// when the read of a JSON body fails, as past the cap, and a read of an event
// stream that fails ends its own call alone.
func asEvent(resp *http.Response) {
	resp.Body = &eventBody{
		Reader: io.MultiReader(strings.NewReader("data: "), oneLine{resp.Body}, strings.NewReader("\n\n")),
		Closer: resp.Body,
	}
	resp.Header.Set("Content-Type", "text/event-stream")
	resp.ContentLength = -1
}

// eventBody is a response body whose bytes come from a reader over it.
type eventBody struct {
	io.Reader
	io.Closer
}

// oneLine reads JSON with a tab in place of every line break, so that it
// stands on one line of an event. JSON reads both alike: as white space
// between its values, and as an error inside a text.
type oneLine struct{ r io.Reader }

func (l oneLine) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	for i, c := range p[:n] {
		if c == '\n' || c == '\r' {
			p[i] = '\t'
		}
	}
	return n, err
}
