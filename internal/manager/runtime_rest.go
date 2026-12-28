package manager

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/filesend"
)

// restStatusKey is the _meta key under which the result of a rest call
// that got an answer carries the HTTP status of that answer, as an int.
const restStatusKey = "ai.straza/http-status"

// The sentences of an API's answer. %d %s is the status and its standard
// text, and the %s in front of them what answered (restPlan.answerer).
// restRan follows the status sentence of a 5xx, and the redirect sentence,
// for a tool that does not only read.
const (
	restEmpty      = "%s answered HTTP %d %s with an empty body."
	restStatus     = "%s answered HTTP %d %s."
	restRan        = " The call may have taken effect, and Straza does not send it again. Check whether it took effect before you try it once more."
	restRedirected = "The API answered HTTP %d %s, a redirect, and Straza follows no redirect on a REST API server, so that the credential reaches only the address a person reviewed. " +
		"Tell the user, so that an administrator puts the address the API answers at into the document of %s."
	restNotText    = "%s answered HTTP %d %s with %d bytes that are not text, and a tool of a REST API server returns text only, so Straza dropped the answer."
	restWentAnyway = " The call went through, so do not send it again to get the answer."
	restUnsafeKey  = "the credential of %s holds a line break or another character that an HTTP header cannot carry, so the call was not sent"
	restNoStatus   = "%s answered with the status %d, which is not an HTTP status"
	restNoAnswer   = "the API of %s took the call, but no answer Straza could read came back"
)

// ErrUnsafeCredential matches the error of a call that was not sent,
// because its rendered credential holds a byte an HTTP header cannot carry.
// The gateway tells the agent who sets the credential again.
var ErrUnsafeCredential = errors.New("the credential holds a character that an HTTP header cannot carry")

// unsafeCredential is the error of such a call to the server name, whose
// text is restUnsafeKey and which matches ErrUnsafeCredential.
type unsafeCredential struct{ name string }

func (e *unsafeCredential) Error() string { return fmt.Sprintf(restUnsafeKey, e.name) }

// Is matches ErrUnsafeCredential.
func (e *unsafeCredential) Is(target error) bool { return target == ErrUnsafeCredential }

// RestRuntime runs a rest server: an HTTP API that Straza calls itself,
// with one request for each tool call and no process and no MCP session.
// A call checks its arguments, builds the request, adds the credential,
// sends the request once and turns the answer into a result or an error.
// No redirect is followed, so the credential reaches only the base URL.
type RestRuntime struct {
	// dialGuard is the address check, with AllowLoopback, the server's name
	// and the transport with keep-alives.
	dialGuard

	spec   RestSpec
	inject *InjectSpec // nil when credential.kind is none
	ring   *Ring
	// tokens holds the server's own token, nil unless the credential kind
	// is service_token.
	tokens ownTokens
	// once is the transport without keep-alives.
	once *http.Transport
	// marks makes and checks the marks of the addresses that the API hands
	// out. The manager sets it before Start.
	marks addressMarks
	// state is what Start built, and nil before it.
	state atomic.Pointer[restState]
}

// restState is the compiled tools of a started rest runtime and its two
// clients, which follow no redirect.
type restState struct {
	plans      *restPlans
	keep, once *http.Client
}

// NewRestRuntime builds a rest runtime for the server name from its rest
// block. inject is the manifest's credential injection, or nil for kind
// none. The manager sets AllowLoopback before Start.
func NewRestRuntime(name string, spec RestSpec, inject *InjectSpec, ring *Ring) *RestRuntime {
	if ring == nil {
		ring = NewRing(256)
	}
	r := &RestRuntime{dialGuard: dialGuard{name: name, url: spec.BaseURL}, spec: spec, inject: inject, ring: ring}
	// Both transports speak HTTP/1.1 only, because net/http's HTTP/2
	// transport sends a request again after the API resets its stream, a
	// write that the API read whole included, and send relies on the rules
	// of HTTP/1.1 for what net/http sends again. The TLS settings are new
	// and offer http/1.1 alone: a clone of http.DefaultTransport carries
	// its settings, which offer h2, and an API that picks h2 closes a
	// client that then speaks HTTP/1.1.
	http1 := new(http.Protocols)
	http1.SetHTTP1(true)
	r.transport, r.once = r.newTransport(), r.newTransport()
	r.once.DisableKeepAlives = true
	r.once.DialContext = r.dialOnce
	for _, t := range []*http.Transport{r.transport, r.once} {
		t.Protocols = http1
		t.ForceAttemptHTTP2 = false
		t.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}
	}
	return r
}

// Start compiles the tools of the stored document and builds the clients,
// with no network. A document that does not compile answers the sentence
// the server's status carries.
func (r *RestRuntime) Start(context.Context) error {
	plans, err := compileRest(r.name, &r.spec)
	if err != nil {
		return err
	}
	plans.setMarks(r.marks)
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	r.state.Store(&restState{plans: plans,
		keep: &http.Client{Transport: r.transport, CheckRedirect: noRedirect},
		once: &http.Client{Transport: r.once, CheckRedirect: noRedirect}})
	return nil
}

// Stop closes the idle connections, the token transport's too. A call in
// flight ends by its context.
func (r *RestRuntime) Stop() {
	r.transport.CloseIdleConnections()
	r.once.CloseIdleConnections()
	if r.tokens != nil {
		r.tokens.close()
	}
}

// Ready is true after Start.
func (r *RestRuntime) Ready() bool { return r.state.Load() != nil }

// Tools answers the announced tools. The secret is ignored, and nothing
// is sent.
func (r *RestRuntime) Tools(context.Context, *Secret) ([]*mcp.Tool, error) {
	st := r.state.Load()
	if st == nil {
		return nil, notRunning(r.name)
	}
	return slices.Clone(st.plans.tools), nil
}

// Instructions answers none, since an API sends no instructions.
func (r *RestRuntime) Instructions(context.Context, *Secret) (string, error) { return "", nil }

// Resources answers none, since a rest server has no views.
func (r *RestRuntime) Resources(context.Context, *Secret) ([]*mcp.Resource, error) { return nil, nil }

// ReadResource answers an error, since a rest server has no views.
func (r *RestRuntime) ReadResource(context.Context, *Secret, string) (*mcp.ReadResourceResult, error) {
	return nil, fmt.Errorf("%s is a REST API server and serves no views", r.name)
}

// Ping answers nil and sends nothing: a request to an API could change
// data, and each call reports what the API answered.
func (r *RestRuntime) Ping(context.Context, *Secret) error { return nil }

// Logs returns recent lines of the runtime's ring.
func (r *RestRuntime) Logs(n int) []string { return r.ring.Last(n) }

// Call runs one tool. Arguments that do not fit the tool answer a result
// with IsError and the refusal's text, and nothing is sent. The credential
// is set last on the request, so nothing in it overrides the credential,
// and a credential a header cannot carry refuses the call. The host of the
// base URL is classed before the request is sent, once. A 401 to the
// server's own token is told to the token cache.
func (r *RestRuntime) Call(ctx context.Context, in CallInput) (*mcp.CallToolResult, error) {
	st := r.state.Load()
	if st == nil {
		return nil, notRunning(r.name)
	}
	p := st.plans.byName[in.Tool]
	if p == nil {
		return nil, fmt.Errorf("unknown tool %q", in.Tool)
	}
	if r.inject != nil && in.Secret == nil {
		return nil, errNoCredential
	}
	var sent []filesend.File
	if in.Files != nil {
		sent = in.Files.Files
	}
	built, err := p.build(r.spec.BaseURL, r.spec.Headers, in.Args, sent, in.User)
	if refusal := (*restRefusal)(nil); errors.As(err, &refusal) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: refusal.text}}}, nil
	}
	if err != nil {
		return nil, err
	}
	req, err := built.http(ctx)
	if err != nil {
		return nil, err
	}
	if p.upload != nil {
		return r.sendToAddress(ctx, p, req, built, in.Files)
	}
	if r.inject != nil {
		value := strings.ReplaceAll(r.inject.Template, SecretPlaceholder, in.Secret.Value)
		if !HeaderSafe(value) {
			return nil, &unsafeCredential{name: r.name}
		}
		req.Header.Set(r.inject.Name, value)
	}
	if err := r.refuseHost(); err != nil {
		return nil, err
	}
	var res *mcp.CallToolResult
	if built.Pieces != nil {
		res, err = r.sendFiles(ctx, r.toAPI(st.once, in.User), p, req, built, in.Files)
	} else {
		client := st.keep
		if p.tool.Access != "read" && resent(req) {
			client = st.once
		}
		res, err = r.send(ctx, r.toAPI(client, in.User), p, req)
	}
	if refused := (*RefusedError)(nil); r.tokens != nil && errors.As(err, &refused) && refused.Status == http.StatusUnauthorized {
		r.tokens.rejected(in.Secret.stored, in.Secret.Value)
		if signer, ok := r.tokens.(*restSigner); ok {
			refused.KeyID = signer.spec.KeyID
		}
	}
	return res, err
}

// HeaderSafe reports whether a rendered credential holds no byte below
// 0x20 other than a tab, and no 0x7F.
func HeaderSafe(v string) bool {
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 && c != '\t' || c == 0x7F {
			return false
		}
	}
	return true
}

// http answers the request as net/http sends it, with the body that is held
// in memory, if any. A body with files goes in when it is sent.
func (q *restRequest) http(ctx context.Context) (*http.Request, error) {
	var body io.Reader
	if q.Body != nil {
		body = bytes.NewReader(q.Body)
	}
	req, err := http.NewRequestWithContext(ctx, q.Method, q.URL, body)
	if err == nil && q.Header != nil {
		req.Header = q.Header
	}
	return req, err
}

// restWay is how a request leaves. do sends it, and its errors quote no
// address that the agent had a part in. carried says that the request carries
// the server's credential, and user is the ID of the user the call runs for.
type restWay struct {
	do      func(*http.Request) (*http.Response, error)
	carried bool
	user    string
}

// toAPI is the way of a call of user to the API over client.
func (r *RestRuntime) toAPI(client *http.Client, user string) restWay {
	return restWay{carried: r.inject != nil, user: user, do: func(req *http.Request) (*http.Response, error) {
		resp, err := client.Do(req)
		return resp, r.bounded(err)
	}}
}

// send sends req once and answers what came back. net/http sends a request
// again by itself when a reused connection fails after it was written, if
// it is a GET or carries Idempotency-Key or X-Idempotency-Key, so such a
// request of a tool that does not only read needs a way without keep-alives,
// where no connection is reused. net/http does not send any other request
// again once a byte of it was written.
func (r *RestRuntime) send(ctx context.Context, way restWay, p *restPlan, req *http.Request) (*mcp.CallToolResult, error) {
	var written atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(true)
			}
		},
	}))
	resp, err := way.do(req)
	if err != nil {
		// A request written to a connection the API had already closed as
		// idle never reached it, as markTrace reads it for a remote server.
		return nil, r.failed(ctx, p, written.Load() && !strings.Contains(err.Error(), serverClosedIdle), err)
	}
	defer func() { _ = resp.Body.Close() }()
	return r.answer(ctx, p, resp, way)
}

// bounded answers the error of client.Do with the server's base address,
// as shownURL writes it, in place of the URL Straza built, which holds the
// agent's arguments, so the text an agent and the log read stays short. It
// keeps the error's Op and Err, so refusalOf and errors.Is read it as
// they read the transport's error.
func (r *RestRuntime) bounded(err error) error {
	if ue := (*url.Error)(nil); errors.As(err, &ue) {
		return &url.Error{Op: ue.Op, URL: r.shownURL(), Err: ue.Err}
	}
	return err
}

// resent reports whether net/http sends req again by itself on a reused
// connection that fails after req was written: a GET, or a request that
// carries Idempotency-Key or X-Idempotency-Key, which net/http reads by
// their canonical names, as Header.Set writes them.
func resent(req *http.Request) bool {
	_, key := req.Header["Idempotency-Key"]
	_, xKey := req.Header["X-Idempotency-Key"]
	return req.Method == http.MethodGet || key || xKey
}

// failed answers the error of a request with no answer Straza could read:
// the refusal of an address the dial hook refused, the mayHaveRun error of
// a request that was written for a tool that does not only read while the
// call's context lasts, and else the error as the transport gave it.
func (r *RestRuntime) failed(ctx context.Context, p *restPlan, written bool, err error) error {
	if refusal := refusalOf(err); refusal != nil {
		return refusal
	}
	if written && p.tool.Access != "read" && ctx.Err() == nil {
		return mayHaveRunErr(p.noAnswer(r.name), err)
	}
	return err
}

// answer turns the API's answer to a request that went over way into what
// Call returns. The body is read through the tool's limit less the bytes of
// the passed-back headers, plus one byte, after net/http unpacked a gzip
// answer, so the limit counts what the agent would get, and restPlan.text
// holds the text of a UTF-16 body to it again. A redirect's body is not read.
// The read is booked ahead of its bytes on the charge ctx carries, and a
// refusal stops it with ErrAnswerNoMemory, the body left unread as over the
// limit.
func (r *RestRuntime) answer(ctx context.Context, p *restPlan, resp *http.Response, way restWay) (*mcp.CallToolResult, error) {
	code, text := resp.StatusCode, http.StatusText(resp.StatusCode)
	switch {
	case code < 200 || code > 599:
		// net/http reads any three digits as a status. One outside HTTP's
		// range is no answer Straza can read, to a request it wrote.
		return nil, r.failed(ctx, p, true, &serverEnd{fmt.Errorf(restNoStatus, p.answerer("the API of "+r.name, "the upload address"), code)})
	case code == http.StatusUnauthorized && way.carried:
		return nil, &RefusedError{Server: r.name, Status: code}
	case code == http.StatusTooManyRequests:
		return nil, &RefusedError{Server: r.name, Status: code, RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	read := p.tool.Access == "read"
	// A 304 answers a conditional request and names no other address.
	redirect := code >= 300 && code < 400 && code != http.StatusNotModified || p.moved(code)
	headers := passedBack(p.tool.ResponseHeaders, resp.Header, redirect)
	room := p.limit - int64(len(headers))
	if room < 0 {
		return nil, &AnswerTooLargeError{Limit: p.limit}
	}
	if redirect {
		if p.moved(code) {
			return restResult(code, true, headers, fmt.Sprintf(restAddressMoved, code, text)), nil
		}
		s := fmt.Sprintf(restRedirected, code, text, r.name)
		if !read {
			s += restRan
		}
		return restResult(code, true, headers, s), nil
	}
	in := &bookedReader{r: io.LimitReader(resp.Body, room+1), book: answerBook{ctx: ctx, most: room + 1}}
	body, err := io.ReadAll(in)
	if errors.Is(err, ErrAnswerNoMemory) {
		// No booking passes room plus one byte, so a refused read stopped
		// before its bytes passed the limit.
		return nil, ErrAnswerNoMemory
	}
	if err != nil {
		return nil, r.failed(ctx, p, true, err)
	}
	if int64(len(body)) > room {
		return nil, &AnswerTooLargeError{Limit: p.limit}
	}
	said, isText, err := p.text(body, room, &in.book)
	if err != nil {
		return nil, err
	}
	switch ok := code >= 200 && code < 300; {
	case ok && len(body) == 0:
		return restResult(code, false, headers, fmt.Sprintf(restEmpty, p.answerer("The API", "The upload address"), code, text)), nil
	case ok && isText:
		return restResult(code, false, headers, r.marks.by(way.user).put(p.places, said)), nil
	case ok:
		s := fmt.Sprintf(restNotText, p.answerer("The API", "The upload address"), code, text, len(body))
		if !read {
			s += restWentAnyway
		}
		return restResult(code, true, headers, s), nil
	}
	s := p.status(code)
	if code >= 500 && !read {
		s += restRan
	}
	if len(said) > 0 && isText {
		return restResult(code, true, headers, s, string(said)), nil
	}
	return restResult(code, true, headers, s), nil
}

// bookedReader reads r through book, which it books ahead of the bytes of
// the read, and fails with ErrAnswerNoMemory when the charge refused.
type bookedReader struct {
	r    io.Reader
	book answerBook
	n    int64
}

func (b *bookedReader) Read(p []byte) (int, error) {
	room, ok := b.book.ahead(b.n)
	if !ok {
		return 0, ErrAnswerNoMemory
	}
	if room > 0 && int64(len(p)) > room {
		p = p[:room]
	}
	n, err := b.r.Read(p)
	b.n += int64(n)
	return n, err
}

// restResult answers a result with the status code under restStatusKey,
// one text block for each of texts, and headers as one more block when
// the answer carried any.
func restResult(code int, isError bool, headers string, texts ...string) *mcp.CallToolResult {
	if headers != "" {
		texts = append(texts, headers)
	}
	content := make([]mcp.Content, len(texts))
	for i, t := range texts {
		content[i] = &mcp.TextContent{Text: t}
	}
	return &mcp.CallToolResult{Meta: mcp.Meta{restStatusKey: code}, Content: content, IsError: isError}
}

// passedBack answers the text block of the response headers names, the
// tool's responseHeaders: the line Response headers: and then one line
// Name: value for each value, in the order the tool names them, or ""
// when the answer carries none of them. A redirect's Location is left out.
func passedBack(names []string, h http.Header, redirect bool) string {
	var b strings.Builder
	for _, name := range names {
		if redirect && strings.EqualFold(name, "Location") {
			continue
		}
		for _, v := range h.Values(name) {
			if b.Len() == 0 {
				b.WriteString("Response headers:")
			}
			b.WriteString("\n" + name + ": " + v)
		}
	}
	return b.String()
}

// retryAfter reads the wait of a Retry-After value at now: whole seconds
// from 1 to 86,400, or an HTTP date in the future as the seconds from now,
// rounded up, within the same bounds. Anything else is 0.
func retryAfter(v string, now time.Time) time.Duration {
	secs := int64(-1)
	if v != "" && strings.Trim(v, "0123456789") == "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			secs = n
		}
	} else if t, err := http.ParseTime(v); err == nil {
		secs = int64(math.Ceil(t.Sub(now).Seconds()))
	}
	if secs < 1 || secs > 86400 {
		return 0
	}
	return time.Duration(secs) * time.Second
}

// echoValues answers what a reply of a call on secret must not hold: the
// credential as the header carried it, as echoValues answers it, the
// stored secret a server's own token was got with, and nothing when the
// runtime injects no header.
func (r *RestRuntime) echoValues(secret *Secret) []string {
	if r.inject == nil || secret == nil {
		return nil
	}
	out := echoValues(r.inject.Template, secret.Value)
	if secret.stored != "" {
		out = append(out, echoValues(SecretPlaceholder, secret.stored)...)
	}
	return out
}

// AnswerStatus answers the HTTP status of the answer to a call, for its
// outcome record: the status of a RefusedError in err, else the status a
// rest server's result carries under ai.straza/http-status, else 0.
func AnswerStatus(res *mcp.CallToolResult, err error) int {
	if refused := (*RefusedError)(nil); errors.As(err, &refused) {
		return refused.Status
	}
	if res != nil {
		if s, ok := res.Meta[restStatusKey].(int); ok {
			return s
		}
	}
	return 0
}

// onlyRestStatus answers res without restStatusKey in its _meta unless rt
// is a RestRuntime, so that only a rest server speaks under that key.
func onlyRestStatus(rt Runtime, res *mcp.CallToolResult) *mcp.CallToolResult {
	if _, rest := rt.(*RestRuntime); rest {
		return res
	}
	return WithoutAnswerStatus(res)
}

// WithoutAnswerStatus answers res without the status that AnswerStatus
// reads, on a copy. The gateway answers every result through it, so the
// key ai.straza/http-status never reaches an agent.
func WithoutAnswerStatus(res *mcp.CallToolResult) *mcp.CallToolResult {
	if res == nil {
		return nil
	}
	if _, ok := res.Meta[restStatusKey]; !ok {
		return res
	}
	out := *res
	out.Meta = maps.Clone(res.Meta)
	delete(out.Meta, restStatusKey)
	return &out
}
