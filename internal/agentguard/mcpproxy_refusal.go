package agentguard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// go-sdk gets no body of an answer outside 2xx (postedTransport), and so
// not the sentence of a refusal. The bridge keeps that sentence for a
// caller that asks for it: a tool call passes the gateway's refusal on with
// it, and the connect step words a dial that heals with the service's
// sentence. go-sdk also ends the whole gateway session on an answer of 400 to
// 499 other than 429, and drops the answer of every other call that waits on
// that session. The gateway's 401, 403, 408 and 413 refuse one request, so
// the bridge turns them into that request's own error and the session stays
// open (refusedAlone). go-sdk gets the status of every other answer as it came,
// except for a 404 or a ProxyError to initialize, which the start has to know.

// bridgeHTTPClient is the bridge's client of the service's MCP routes for
// harness: the service client, which also says that this client can send files
// (filesTransport), notes on the call in flight that it was sent
// (postedTransport) or that the service did not send it, and lets a refused
// request fail alone (notSentTransport).
func bridgeHTTPClient(svc *localapi.Client, harness string) *http.Client {
	c := serviceHTTPClient(svc, harness)
	c.Transport = postedTransport{base: notSentTransport{base: filesTransport{base: c.Transport}, deleteBound: defaultDeleteBound}}
	return c
}

// postedKey carries the *atomic.Bool of the request in flight that
// postedTransport sets.
type postedKey struct{}

// markingPosted returns ctx with a new mark for one request, and that mark.
// postedTransport sets it once the request is handed to the network.
func markingPosted(ctx context.Context) (context.Context, *atomic.Bool) {
	posted := new(atomic.Bool)
	return context.WithValue(ctx, postedKey{}, posted), posted
}

// postedTransport sets the request's mark (markingPosted) when it hands a POST
// on to the network. No error of go-sdk says whether a call left the bridge,
// and only a call without the mark may be sent again.
//
// It also gives go-sdk an answer outside 2xx without its body. go-sdk would
// take a JSON-RPC error in it for the gateway's answer to the call, although
// the call may have run, and keep a session open that the 400 or the 404 ended.
type postedTransport struct{ base http.RoundTripper }

func (t postedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if posted, ok := req.Context().Value(postedKey{}).(*atomic.Bool); ok && req.Method == http.MethodPost {
		posted.Store(true)
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		_ = resp.Body.Close()
		resp.Body = http.NoBody
	}
	return resp, err
}

// notSentKey carries the *atomic.Bool of the call in flight that
// notSentTransport sets.
type notSentKey struct{}

// notSentTransport sets the call's notSentKey flag when the service's
// answer carries localapi.HeaderNotSent, its own refusal made before it
// sent the call to strazad. A refused POST with a 4xx status other than
// 429, such as a revoked session's 403, comes back as a
// *localapi.RefusalError with the service's sentence, which the go-sdk
// would drop for the bare status text. A refusal of one request that carries
// no such mark comes back as a *requestRefused (refusedAlone). As transport
// errors both leave the gateway session open. Every other answer goes on to
// go-sdk, and keepRefusal keeps its sentence.
type notSentTransport struct {
	base        http.RoundTripper
	deleteBound time.Duration // bound of go-sdk's session close (defaultDeleteBound)
}

func (t notSentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodDelete {
		return t.closeSession(req) // the only bounded request (defaultDeleteBound)
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.Header.Get(localapi.HeaderIdle) != "" {
		_ = resp.Body.Close()
		return nil, errWindowIdle
	}
	if resp.Header.Get(localapi.HeaderNotSent) == "" {
		if refused := refusedAlone(req, resp); refused != nil {
			return nil, refused
		}
		return keepRefusal(req, resp), nil
	}
	if mark, ok := req.Context().Value(notSentKey{}).(*atomic.Bool); ok {
		mark.Store(true)
	}
	if req.Method != http.MethodPost || resp.StatusCode < 400 || resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return keepRefusal(req, resp), nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	var refusal localapi.Refusal
	if json.Unmarshal(raw, &refusal) != nil || refusal.Error == "" {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return resp, nil
	}
	return nil, &localapi.RefusalError{Status: resp.StatusCode, Msg: refusal.Error}
}

// keptKey carries the *atomic.Pointer[localapi.RefusalError] in which
// keepRefusal keeps the refusal of a request in flight.
type keptKey struct{}

// keepingRefusals returns ctx with a new place where keepRefusal keeps the
// refusal its requests get, and that place.
func keepingRefusals(ctx context.Context) (context.Context, *atomic.Pointer[localapi.RefusalError]) {
	kept := new(atomic.Pointer[localapi.RefusalError])
	return context.WithValue(ctx, keptKey{}, kept), kept
}

// forgetRefusal empties ctx's place for a refusal and takes back the mark of
// a request that was not sent, before a request whose own answer has to word
// the outcome.
func forgetRefusal(ctx context.Context) {
	if kept, ok := ctx.Value(keptKey{}).(*atomic.Pointer[localapi.RefusalError]); ok {
		kept.Store(nil)
	}
	if notSent, ok := ctx.Value(notSentKey{}).(*atomic.Bool); ok {
		notSent.Store(false)
	}
}

// keepRefusal keeps the status and the sentence of resp, the answer to req,
// when req is a POST whose context has a place for them (keepingRefusals)
// and resp is an answer of 400 or above whose body is a refusal. resp goes on
// with the bytes that were read.
func keepRefusal(req *http.Request, resp *http.Response) *http.Response {
	if req.Context().Value(keptKey{}) != nil && req.Method == http.MethodPost && resp.StatusCode >= 400 {
		keepSentence(req.Context(), resp.StatusCode, toldAgent(resp, refusalSentence(resp)))
	}
	return resp
}

// keepSentence keeps status and sentence in ctx's place for them, when it
// has one (keepingRefusals) and the sentence is not empty.
func keepSentence(ctx context.Context, status int, sentence string) {
	if kept, ok := ctx.Value(keptKey{}).(*atomic.Pointer[localapi.RefusalError]); ok && sentence != "" {
		kept.Store(&localapi.RefusalError{Status: status, Msg: sentence})
	}
}

// refusalSentence returns the sentence of resp's body, bounded
// (boundSentence), and an empty one when the body is no refusal. It reads the
// body up to 64 KiB, as notSentTransport does for the service's refusal, and
// closes it. resp keeps the bytes that were read.
func refusalSentence(resp *http.Response) string {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	var refusal localapi.Refusal
	if json.Unmarshal(raw, &refusal) != nil {
		return ""
	}
	return boundSentence(refusal.Error)
}

// protocolVersionHeader is on every request that go-sdk sends after the
// gateway answered initialize, and never on initialize itself.
const protocolVersionHeader = "Mcp-Protocol-Version"

// requestRefused is the transport error of one request that the gateway
// refused with status. sentence is the refusal's own, bounded, and empty when
// the answer carried none. It is no *localapi.RefusalError, because without a
// sentence nothing proves that a call did not run.
//
// renewed is set when the service renewed the session because of it
// (localapi.HeaderRenewed). said is the JSON-RPC error in the body, with which
// strazad refuses a request that it did not read to its end. An answer with
// neither a sentence nor said is not strazad's.
type requestRefused struct {
	status   int
	sentence string
	renewed  bool
	said     *jsonrpc.Error
}

// Error returns the status text alone, or the number of a status that has none
// (proxyStatus). The sentence reaches the agent through keptRefusal.
func (e *requestRefused) Error() string {
	return cmp.Or(http.StatusText(e.status), fmt.Sprintf("HTTP %d", e.status))
}

// Unwrap makes a 404 go-sdk's ErrSessionMissing, which go-sdk itself gives only
// for a session it knows and so not for initialize.
func (e *requestRefused) Unwrap() error {
	if e.status == http.StatusNotFound {
		return mcp.ErrSessionMissing
	}
	return nil
}

// proxyStatus reports whether status is one that no standard names, such as
// Traefik's 499 or Cloudflare's 524. strazad answers none of them, so it comes
// from something in front of it.
func proxyStatus(status int) bool { return status >= 400 && http.StatusText(status) == "" }

// ProxyError reports whether status is a server error above 504, such as
// Cloudflare's 521 to 524. strazad answers none of them, so it comes from
// something in front of it and says that strazad is away, as a 502 does.
func ProxyError(status int) bool { return status > http.StatusGatewayTimeout && status < 600 }

// refusedAlone returns the error with which req fails alone when resp
// refuses it: an answer of 401, 403, 408, 413 or a proxyStatus to a POST of an
// open gateway session. go-sdk would end the session for the last kind, with
// every call that runs in it, and its error would name no cause. It then keeps the sentence for a caller that asks for it and has
// closed the body. It returns nil for every other answer. A 404 is MCP's word
// for a session that is gone, and a 400 can mean that the gateway no longer
// takes this session's version or id, so both still end the session and the
// next call revives it. go-sdk fails one request alone on a 429 and on a 500,
// 502, 503 or 504 by itself. A 404 and a ProxyError to initialize are such
// errors too, because go-sdk's own error for them would say nothing of the
// status (Unwrap, dialHeals).
func refusedAlone(req *http.Request, resp *http.Response) error {
	if req.Method != http.MethodPost {
		return nil
	}
	open := req.Header.Get(protocolVersionHeader) != ""
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusRequestEntityTooLarge:
		if !open {
			return nil
		}
	case http.StatusNotFound:
		if open {
			return nil
		}
	default:
		if open && !proxyStatus(resp.StatusCode) || !open && !ProxyError(resp.StatusCode) {
			return nil
		}
	}
	sentence := refusalSentence(resp)
	keepSentence(req.Context(), resp.StatusCode, toldAgent(resp, sentence))
	return &requestRefused{status: resp.StatusCode, sentence: sentence, renewed: resp.Header.Get(localapi.HeaderRenewed) != "", said: errorSaid(resp)}
}

// errorSaid returns the JSON-RPC error that is resp's body, and nil when it is
// none. refusalSentence has bounded the body.
func errorSaid(resp *http.Response) *jsonrpc.Error {
	raw, _ := io.ReadAll(resp.Body)
	var msg struct {
		Version string         `json:"jsonrpc"`
		Error   *jsonrpc.Error `json:"error"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Version != "2.0" || msg.Error == nil || msg.Error.Message == "" {
		return nil
	}
	return msg.Error
}

// noteRefused arms one resync (relist) when err is the gateway's 401 or 403
// to a request. The caller's access may have changed, and the list_changed
// that said so can be lost with it, so the first call that succeeds after the
// refusal lists the catalog once more.
func (p *mcpProxy) noteRefused(err error) {
	var refused *requestRefused
	if errors.As(err, &refused) && (refused.status == http.StatusUnauthorized || refused.status == http.StatusForbidden) {
		p.relist.Store(true)
	}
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

// SessionStateExpired is the sentence of strazad's 401 that asks the client
// to check in again, sessionStateExpiredMsg in internal/server/pdp.go. The
// gateway answers it before any upstream call runs.
const SessionStateExpired = "Straza: session state expired. Check in again"

// stillRefused is what the agent reads instead of SessionStateExpired when
// the service renewed the session and the gateway refused the call once more
// after that, because an agent cannot check in. The service's mark
// (localapi.HeaderRenewed) proves the renewal, and the 401 proves that the
// call did not run. Without the mark the gateway's own sentence stays.
const stillRefused = "Straza: the server did not accept this session, although the client renewed it once. " +
	"The call did not run. Try again in a minute. If it keeps failing, ask your administrator to run straza doctor on this machine."

// toldAgent returns what an agent reads of sentence, the refusal in resp:
// stillRefused for a 401 to a token the service had renewed for the request,
// and else sentence.
func toldAgent(resp *http.Response, sentence string) string {
	if resp.StatusCode == http.StatusUnauthorized && sentence == SessionStateExpired && resp.Header.Get(localapi.HeaderRenewed) == localapi.RenewedRefused {
		return stillRefused
	}
	return sentence
}

// keepStillRefused keeps stillRefused in kept when the gateway refused a call
// that the bridge sent twice: first was its 401 to the first send, for which
// the service renewed the session, and again is its 401 to the second one.
func keepStillRefused(kept *atomic.Pointer[localapi.RefusalError], first, again error) {
	var refused *requestRefused
	if errors.As(first, &refused) && refused.renewed && stateExpired(again) {
		kept.Store(&localapi.RefusalError{Status: http.StatusUnauthorized, Msg: stillRefused})
	}
}

// stateExpired reports whether err carries the gateway's 401 with the
// sentence SessionStateExpired, which proves that the refused request did not
// run. The error of a cancelled call can carry the refusal of its cancel
// notice instead, so a caller checks that its context still holds.
func stateExpired(err error) bool {
	var refused *requestRefused
	return errors.As(err, &refused) && refused.status == http.StatusUnauthorized && refused.sentence == SessionStateExpired
}

// refusedUnsent is the answer to a tool call that did not run because the
// bridge, the service or the gateway refused it: msg as it is, with go-sdk's
// code -32005 for a request its transport rejected.
func refusedUnsent(msg string) error {
	return &jsonrpc.Error{Code: sdkCodeRejected, Message: msg}
}
