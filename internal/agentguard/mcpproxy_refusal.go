package agentguard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// go-sdk drops the body of every answer of 400 or above that reaches it, and
// with it the sentence of a refusal. The bridge keeps that sentence for a
// caller that asks for it: a tool call passes the gateway's refusal on with
// it, and the connect step words a dial that heals with the service's
// sentence. go-sdk still gets each answer as it came, so which answers close
// the gateway session, end the bridge or keep it waiting does not change.

// keptKey carries the *atomic.Pointer[localapi.RefusalError] in which
// keepRefusal keeps the refusal of a request in flight.
type keptKey struct{}

// keepingRefusals returns ctx with a new place where keepRefusal keeps the
// refusal its requests get, and that place.
func keepingRefusals(ctx context.Context) (context.Context, *atomic.Pointer[localapi.RefusalError]) {
	kept := new(atomic.Pointer[localapi.RefusalError])
	return context.WithValue(ctx, keptKey{}, kept), kept
}

// keepRefusal keeps the status and the sentence of resp, the answer to req,
// when req is a POST whose context has a place for them (keepingRefusals)
// and resp is an answer of 400 or above whose body is a refusal. It reads the
// body up to 64 KiB, as notSentTransport does for the service's refusal, and
// resp goes on with the bytes it read. The sentence is kept bounded
// (boundSentence). A nil resp, for a request that failed, passes as it is.
func keepRefusal(req *http.Request, resp *http.Response) *http.Response {
	kept, ok := req.Context().Value(keptKey{}).(*atomic.Pointer[localapi.RefusalError])
	if !ok || resp == nil || req.Method != http.MethodPost || resp.StatusCode < 400 {
		return resp
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	var refusal localapi.Refusal
	if json.Unmarshal(raw, &refusal) != nil {
		return resp
	}
	if msg := boundSentence(refusal.Error); msg != "" {
		kept.Store(&localapi.RefusalError{Status: resp.StatusCode, Msg: msg})
	}
	return resp
}

// keptSentenceMax is the most bytes of a sentence that keepRefusal keeps,
// the cut mark included. The body may come from a proxy between the service
// and strazad, and the sentence reaches the agent and the waiting line as it
// is.
const keptSentenceMax = 1024

// keptCutMark ends a sentence that boundSentence cut.
const keptCutMark = " ..."

// boundSentence returns s without its control characters, format characters
// such as a bidi override or a zero-width space, and line and paragraph
// separators. An ordinary space stays. A result over keptSentenceMax bytes is
// cut at a character boundary so that it ends with keptCutMark within them.
func boundSentence(s string) string {
	var b strings.Builder
	cut := 0 // the end of the last character that leaves room for the mark
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > keptSentenceMax {
			return b.String()[:cut] + keptCutMark
		}
		b.WriteRune(r)
		if b.Len() <= keptSentenceMax-len(keptCutMark) {
			cut = b.Len()
		}
	}
	return b.String()
}

// keptRefusal reports whether kept holds the gateway's refusal of a tool
// call, an answer of 400 to 499 other than 429, and then sets *refused to it.
// A 429 and an answer of 500 or above keep the bridge's own next step
// (nextStep).
func keptRefusal(kept *atomic.Pointer[localapi.RefusalError], refused **localapi.RefusalError) bool {
	r := kept.Load()
	if r == nil || r.Status >= http.StatusInternalServerError || r.Status == http.StatusTooManyRequests {
		return false
	}
	*refused = r
	return true
}

// refusedUnsent is the answer to a tool call that did not run because the
// bridge, the service or the gateway refused it: msg as it is, with go-sdk's
// code -32005 for a request its transport rejected.
func refusedUnsent(msg string) error {
	return &jsonrpc.Error{Code: sdkCodeRejected, Message: msg}
}
