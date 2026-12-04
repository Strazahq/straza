package manager

import (
	"bytes"
	"io"
	"mime"
	"net/http"
)

// maxAnswerBytes is the most one message of an MCP server's answer may hold.
// strazad holds a message whole while it decodes it, so with no bound one
// large answer could take all its memory and stop every agent's calls.
const maxAnswerBytes = 16 << 20

// AnswerTooLargeError is the error of a read of an MCP server's answer that
// passed maxAnswerBytes in one message. Its text ends the health reason of a
// command server, or of a remote one that answers in JSON, whose listing
// passed the cap. The gateway answers a tool call that passed it with a
// sentence of its own.
type AnswerTooLargeError struct{}

func (*AnswerTooLargeError) Error() string {
	return "the server sent an answer larger than 16 MiB, which Straza does not accept. Make the server answer in smaller pages."
}

// answerSplit says where one message of an answer ends.
type answerSplit int

const (
	splitNone  answerSplit = iota // the whole stream is one message, as a JSON body
	splitEvent                    // a blank line ends one, as in an event stream
	splitLine                     // a newline ends one, as on a stdio stream
)

// answerReader reads what an MCP server sends through r and fails with
// AnswerTooLargeError once one message holds more than maxAnswerBytes. The
// byte that ends a message is not counted. The error stays for every later
// read, so a drain after it reads nothing more, and tripped, when set, runs
// once when it first occurs.
type answerReader struct {
	r       io.Reader
	split   answerSplit
	tripped func()
	n       int64 // bytes of the current message so far
	text    bool  // the current line of an event stream holds a byte other than \r
	err     error
}

func (a *answerReader) Read(p []byte) (int, error) {
	if a.err != nil {
		return 0, a.err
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
// cancels the request's context (callTrace.answerTooLarge).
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
	if tr, _ := req.Context().Value(traceKey{}).(*callTrace); tr != nil {
		body.tripped = tr.answerTooLarge
	}
	resp.Body = body
	return resp, nil
}
