package manager

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// errNoCredential refuses a call or a dial for an app whose manifest takes a
// credential that did not resolve. An operator reads it as the app's health
// reason, printed straight after "Health: degraded," and in the REASON column
// of apps list, so it names neither this package nor the probe that hit it.
var errNoCredential = errors.New("requires a credential and none is stored")

// RemoteRuntime proxies to a remote streamable-HTTP MCP server. It has
// no process lifecycle, and health is an MCP ping. Credentials are
// injected as an HTTP header per upstream request and never appear in any
// client-visible payload. Sessions are pooled per Straza session, label of
// the caller's MCP connection and credential, so no caller shares an
// upstream session with another and distinct role-bound secrets never share
// an upstream identity.
type RemoteRuntime struct {
	// ConnectTimeout bounds each connect handshake, each health ping, each
	// tool listing and the DELETE that ends a session (default 15 s).
	ConnectTimeout time.Duration
	// OnState, when set, is called with readiness transitions (remote
	// runtimes report state through health pings, driven by the manager).
	OnState func(up bool, detail string)
	// PerUser marks oauth-kind apps: no app-level credential exists by
	// design, so inventory/health may run uncredentialed (upstreams that
	// refuse anonymous initialize surface as degraded). Tool calls still
	// always require the caller's grant; see Call.
	PerUser bool
	// Views makes the upstream initialize advertise the MCP Apps extension
	// (straza.exposure.views). Set it before the first call.
	Views bool
	// dialGuard is the address check, with AllowLoopback, the server's name
	// and the pooled transport.
	dialGuard

	spec   RemoteSpec
	inject *InjectSpec // nil when credential.kind is none or auth passthrough
	ring   *Ring

	// idleAfter is how long a caller's session may go without a call before
	// a health pass closes it (callerIdle).
	idleAfter time.Duration

	mu   sync.Mutex
	pool map[poolKey]*pooled
	// dials holds a channel for each pool key whose dial is in flight, closed
	// when that dial ends, so one key never dials twice at once and makeRoom
	// counts the dial.
	dials map[poolKey]chan struct{}
	// newest holds, for each credential row, the fingerprint of the dial
	// that started last on it. Only that dial's session is pooled (entry).
	newest  map[string]string
	stopped bool
}

// NewRemoteRuntime builds a remote runtime. inject is the manifest credential
// injection spec (header mode), or nil for uncredentialed apps.
func NewRemoteRuntime(name string, spec RemoteSpec, inject *InjectSpec, ring *Ring) *RemoteRuntime {
	if ring == nil {
		ring = NewRing(256)
	}
	if spec.Auth == AuthPassthrough {
		// Reserved for EMA/ID-JAG (v1.5); v1beta1 treats it as no injection
		// (spec/app-manifest SPEC.md §2).
		inject = nil
	}
	r := &RemoteRuntime{
		ConnectTimeout: 15 * time.Second,
		dialGuard:      dialGuard{name: name, url: spec.URL},
		spec:           spec,
		inject:         inject,
		ring:           ring,
		idleAfter:      callerIdle,
		pool:           map[poolKey]*pooled{},
		dials:          map[poolKey]chan struct{}{},
		newest:         map[string]string{},
	}
	r.transport = r.newTransport()
	return r
}

// Start is a no-op: remotes have no lifecycle to supervise.
func (r *RemoteRuntime) Start(context.Context) error { return nil }

// Stop closes every pooled session and returns once all are closed. It
// closes them at the same time and off the runtime lock, since each close
// waits for the calls on its session and then for its DELETE, and a server
// has one session for each Straza session that calls it. It does not wait
// for a dial in flight, which closes its own session when it ends (entry).
func (r *RemoteRuntime) Stop() { r.halt()() }

// Ready is true until stopped: reachability is asserted per call and by the
// manager's health pings, not by a supervised connection.
func (r *RemoteRuntime) Ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.stopped
}

// Tools lists the upstream inventory using the app-level credential. The
// listing ends by ConnectTimeout, or by the caller's own deadline when that
// is sooner, so a server that answers its handshake and its ping and then
// stops answering cannot hold the health loop or strazad's boot. A listing
// that ran out of time answers a sentence that names the wait. A caller that
// left gets its context's error, which the manager words.
func (r *RemoteRuntime) Tools(ctx context.Context, secret *Secret) ([]*mcp.Tool, error) {
	p, key, err := r.session(ctx, secret)
	if err != nil {
		return nil, err
	}
	defer p.done()
	s := p.s
	if err := ctx.Err(); err != nil {
		// The caller's time ran out while it waited for another dial of its
		// session, which says nothing about the pooled session.
		return nil, err
	}
	bound := r.ConnectTimeout
	if dl, ok := ctx.Deadline(); ok {
		bound = min(bound, time.Until(dl))
	}
	lctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	tools, err := listTools(lctx, s)
	if err == nil {
		return tools, nil
	}
	r.evict(key, s)
	if errors.Is(lctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("the MCP server %s did not answer its tool listing within %s, so Straza closed its session and lists its tools again at the next health check. "+
			"An administrator checks that the server runs and answers at the address in its manifest", r.name, bound.Round(10*time.Millisecond))
	}
	return nil, err
}

// Instructions answers the instructions the server sent in the initialize
// answer of the app-level session of secret, the session Tools lists on. A
// probe reads them right after Tools, so the session is pooled and nothing
// is dialed, unless an error evicted it meanwhile.
func (r *RemoteRuntime) Instructions(ctx context.Context, secret *Secret) (string, error) {
	p, _, err := r.session(ctx, secret)
	if err != nil {
		return "", err
	}
	defer p.done()
	return p.s.InitializeResult().Instructions, nil
}

// Resources lists the upstream's resources with the app-level credential,
// bounded as onSession bounds it.
func (r *RemoteRuntime) Resources(ctx context.Context, secret *Secret) ([]*mcp.Resource, error) {
	var out []*mcp.Resource
	err := r.onSession(ctx, secret, "its resource listing", func(ctx context.Context, s *mcp.ClientSession) (err error) {
		out, err = listResources(ctx, s)
		return err
	})
	return out, err
}

// ReadResource reads one upstream resource with the app-level credential,
// bounded as onSession bounds it.
func (r *RemoteRuntime) ReadResource(ctx context.Context, secret *Secret, uri string) (*mcp.ReadResourceResult, error) {
	var out *mcp.ReadResourceResult
	err := r.onSession(ctx, secret, "the read of "+uri, func(ctx context.Context, s *mcp.ClientSession) (err error) {
		out, err = s.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		return err
	})
	return out, err
}

// onSession runs f on the pooled session of secret within ConnectTimeout, or
// the caller's own deadline when that is sooner. A session that ran out of
// time is evicted, so the next use dials afresh, and the answer is a
// sentence that names what, the request that went unanswered. Any other
// error comes back as f answered it and keeps the session, because the
// server answered.
func (r *RemoteRuntime) onSession(ctx context.Context, secret *Secret, what string, f func(context.Context, *mcp.ClientSession) error) error {
	p, key, err := r.session(ctx, secret)
	if err != nil {
		return err
	}
	defer p.done()
	s := p.s
	if err := ctx.Err(); err != nil {
		// The caller's time ran out while it waited for another dial of its
		// session, which says nothing about the pooled session.
		return err
	}
	bound := r.ConnectTimeout
	if dl, ok := ctx.Deadline(); ok {
		bound = min(bound, time.Until(dl))
	}
	fctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	err = f(fctx, s)
	if err != nil && errors.Is(fctx.Err(), context.DeadlineExceeded) {
		r.evict(key, s)
		return fmt.Errorf("the MCP server %s did not answer %s within %s, so Straza closed its session. "+
			"An administrator checks that the server runs and answers at the address in its manifest", r.name, what, bound.Round(10*time.Millisecond))
	}
	return err
}

// Call invokes one upstream tool with the caller's resolved credential.
// When the upstream's session is gone and the call cannot have run, because
// its POST was never written or the upstream refused it for its session, it
// is sent once more on a new session. A 4xx answer in place of running the
// call, or to the connect handshake of its session, is a RefusedError. When
// the call may have run, because its POST was written and no answer of the
// server came back, the error matches ErrMayHaveRun and the call is never
// sent again. An answer that passed maxAnswerBytes is an
// AnswerTooLargeError, one that the call's charge refused is
// ErrAnswerNoMemory, and neither is sent again.
func (r *RemoteRuntime) Call(ctx context.Context, in CallInput) (*mcp.CallToolResult, error) {
	if r.inject != nil && in.Secret == nil {
		// Unlike inventory/health, a tool call may NEVER go upstream
		// uncredentialed, including on per-user apps, where the manager
		// resolves the caller's grant before reaching this runtime.
		return nil, errNoCredential
	}
	for resent := false; ; resent = true {
		// A server that checks its bearer token on every request refuses a
		// new or rotated credential at the connect handshake, before any
		// tool call, so that 4xx is a refusal of the call as well.
		var dial callTrace
		p, key, err := r.entry(context.WithValue(ctx, traceKey{}, &dial), in.Session, in.Conn, in.Secret)
		if status := dial.refusedWith(); err != nil && status != 0 {
			return nil, &RefusedError{Server: r.name, Status: status}
		}
		if err != nil && dial.status.Load() != 0 {
			// The server answered the start of the session with another
			// status, such as a proxy's 504.
			return nil, &serverEnd{err}
		}
		if err != nil {
			return nil, err
		}
		s := p.s
		cctx, cancel := context.WithCancelCause(ctx)
		tr := callTrace{cancel: cancel}
		res, err := p.call(context.WithValue(cctx, traceKey{}, &tr), in)
		cancel(nil)
		p.done()
		if err == nil {
			return res, nil
		}
		if tr.tooLarge.Load() {
			// The answer passed maxAnswerBytes, and the SDK read no more of
			// it. The session closes, so the next call dials a new one.
			r.evict(key, s)
			return nil, &AnswerTooLargeError{}
		}
		if tr.noMemory.Load() {
			// The call's charge refused the answer, and the SDK read no more
			// of it. The session closes as after the cap.
			r.evict(key, s)
			return nil, ErrAnswerNoMemory
		}
		limited := ctx.Err() == nil && tr.refusedWith() == http.StatusTooManyRequests
		if !errors.Is(ctx.Err(), context.Canceled) && !ServerAnswered(err) && !limited {
			// Every call of this session and credential shares s. A call that
			// left says nothing about s, and closing s would end its upstream
			// session for every other call on it. A JSON-RPC error and HTTP 429
			// leave s as it was, and the server may hold the caller's state in
			// it, such as a login. A call that reached its own deadline still
			// evicts s, so a session that stops answering is replaced on the
			// next call.
			r.evict(key, s)
		}
		// The trace counts only while ctx lasts, since the notice that
		// cancels a call that ran out of time is another POST under it.
		if ctx.Err() != nil {
			return nil, err
		}
		gone := tr.gone(err)
		switch {
		case !gone && tr.refusedWith() != 0:
			return nil, &RefusedError{Server: r.name, Status: tr.refusedWith()}
		case !gone && tr.ran() && !ServerAnswered(err):
			// The POST was written and no answer of the server came back
			// that Straza could read, such as a proxy's 504 or an answer
			// that broke off, so the server may have run the call. The
			// transport's words, which can quote the session id, stay out of
			// the agent's text, and Manager.Do logs them.
			return nil, mayHaveRunErr(fmt.Sprintf("the MCP server %s took the call, but no answer Straza could read came back", r.name), err)
		case !gone:
			return nil, err
		case !tr.ran() && !resent:
			// The session is gone, as after a restart of the upstream, and the
			// call cannot have run: its POST was never written, because another
			// call's answer had already ended the session, or the upstream
			// answered it with HTTP 404, which the MCP streamable HTTP transport
			// gives for a session the server does not know before it reads the
			// message, and on which a client opens a new session. Sending it
			// once more on a new session cannot run it twice.
			continue
		case !tr.ran():
			return nil, &serverEnd{fmt.Errorf("the MCP server %s did not take the call on a new session either, so the call did not run", r.name)}
		}
		return nil, mayHaveRunErr(fmt.Sprintf("the MCP server %s ended its session while the call ran", r.name), err)
	}
}

// Ping checks upstream liveness with the app-level credential and answers
// for that session, whose answer decides the app's health. It first closes
// every caller's session that ran no call for idleAfter. It pings every
// other pooled session, one per caller session and credential, at the same
// time, and evicts each that fails, so the next call on it dials afresh. A
// ping is not a use, so a pinged session still goes idle.
// The wait for another dial of the app-level session and its own dial share
// one ConnectTimeout, and every ping has its own.
func (r *RemoteRuntime) Ping(ctx context.Context, secret *Secret) error {
	pass, cancel := context.WithTimeout(ctx, r.ConnectTimeout)
	defer cancel()
	appKey := sessionKey("", secret)
	others := r.closeIdle()
	delete(others, appKey)
	var wg sync.WaitGroup
	defer wg.Wait()
	for key, s := range others {
		wg.Go(func() { _, _ = r.ping(pass, key, s) })
	}
	p, key, err := r.session(pass, secret)
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(pass.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		// Only the check before a dial answers the bare error, since a
		// timed-out dial answers its own sentence: the pass spent its time
		// waiting for another dial of the app-level session.
		return fmt.Errorf("the MCP server %s was not checked within %s, because Straza was still waiting on another connection attempt to it, "+
			"and it checks the server again at the next health check. An administrator checks that the server runs and answers at the address in its manifest",
			r.name, r.ConnectTimeout)
	}
	if err != nil {
		return err
	}
	gone, err := r.ping(ctx, key, p.s)
	p.done()
	if gone {
		// The upstream no longer knows the session, as after a restart, or a
		// call already found that out and closed it. The MCP streamable HTTP
		// transport asks a client to open a new session on that answer, and
		// ping evicted the old one, so the app-level session is dialed and
		// pinged once more. A ping changes nothing upstream, so a second one
		// is harmless.
		if p, key, err = r.session(pass, secret); err != nil {
			return err
		}
		_, err = r.ping(ctx, key, p.s)
		p.done()
	}
	return err
}

// ping pings one pooled session under a deadline of ConnectTimeout and
// evicts it when the ping failed, unless only because ctx was cancelled: a
// caller that left says nothing about the session, the rule Call follows. A
// ping that ran out of time answers a sentence an administrator acts on, and
// the text of a long error is cut, because the health reason keeps it. gone
// says that the ping failed because the server lost the session.
func (r *RemoteRuntime) ping(ctx context.Context, key poolKey, s *mcp.ClientSession) (gone bool, err error) {
	pctx, cancel := context.WithTimeout(ctx, r.ConnectTimeout)
	defer cancel()
	var tr callTrace
	err = s.Ping(context.WithValue(pctx, traceKey{}, &tr), nil)
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return false, err
	}
	r.evict(key, s)
	if errors.Is(pctx.Err(), context.DeadlineExceeded) {
		return false, fmt.Errorf("the MCP server %s did not answer a ping within %s, so Straza closed its session and opens a new one at the next health check. "+
			"An administrator checks that the server runs and answers at the address in its manifest", r.name, r.ConnectTimeout)
	}
	return tr.gone(err), shortErr(err)
}

// Logs returns recent connection log lines.
func (r *RemoteRuntime) Logs(n int) []string { return r.ring.Last(n) }

// session returns the app-level pool entry of the credential, which serves
// no Straza session, as entry answers it. The caller ends its use with done.
func (r *RemoteRuntime) session(ctx context.Context, secret *Secret) (*pooled, poolKey, error) {
	return r.entry(ctx, "", "", secret)
}

// dial opens one upstream session for secret within ConnectTimeout, or the
// caller's own deadline when that is sooner, and answers a failure as the
// sentence the health loop and the gateway show. The caller holds no lock.
func (r *RemoteRuntime) dial(ctx context.Context, secret *Secret) (*mcp.ClientSession, error) {
	bound := r.ConnectTimeout
	if dl, ok := ctx.Deadline(); ok {
		// A call's own timeout, or what is left of a health pass, may be
		// sooner, and the sentence below names the bound that applied.
		bound = min(bound, time.Until(dl))
	}
	cctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	s, err := r.connect(cctx, secret)
	if err != nil {
		r.ring.Append(fmt.Sprintf("connect %s failed: %v", r.shownURL(), err))
		if refusal := refusalOf(err); refusal != nil {
			return nil, refusal
		}
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return nil, &serverEnd{fmt.Errorf("the MCP server %s did not answer the connect handshake within %s, so Straza dials it again on the next call or health check. "+
				"An administrator checks that the server runs and answers at the address in its manifest", r.name, bound.Round(10*time.Millisecond))}
		}
		return nil, fmt.Errorf("the connection to MCP server %s failed: %w. An administrator checks that the server runs and answers at the address in its manifest", r.name, err)
	}
	r.ring.Append("connected " + r.shownURL())
	return s, nil
}

// connect opens one upstream session for secret. The host of the manifest's
// address is classed before the dial, and the dial hook classes every
// resolved address, so a refusal from either place comes back as its own
// sentence, the one the health loop reports. The text of a long error is
// cut once here, because the ring, the health reason and strazad's log each
// keep it.
func (r *RemoteRuntime) connect(ctx context.Context, secret *Secret) (*mcp.ClientSession, error) {
	if err := r.refuseHost(); err != nil {
		return nil, err
	}
	s, err := connectClient(ctx, r.Views, &mcp.StreamableClientTransport{
		Endpoint:             r.spec.URL,
		HTTPClient:           r.httpClient(secret),
		DisableStandaloneSSE: true, // request/response only: upstream notifications are unused
		MaxEventSize:         -1,   // capAnswers bounds an event, with an error the call can name
	})
	return s, shortErr(err)
}

// Probe dials the upstream once with the given credential, pings it and
// closes the session without pooling it: the paste-time check of a
// caller's token, whose row does not exist yet, so nothing may be kept
// under a key that never serves a call.
func (r *RemoteRuntime) Probe(ctx context.Context, secret *Secret) error {
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return notRunning(r.name)
	}
	cctx, cancel := context.WithTimeout(ctx, r.ConnectTimeout)
	defer cancel()
	s, err := r.connect(cctx, secret)
	if err != nil {
		if refusal := refusalOf(err); refusal != nil {
			return refusal
		}
		return fmt.Errorf("connect %s: %w", r.shownURL(), err)
	}
	defer func() { _ = s.Close() }()
	return shortErr(s.Ping(cctx, nil))
}

// evict drops a broken session so the next call re-dials, and writes one
// ring line. Only the eviction that removes the pool entry closes the
// session, and it closes it on its own goroutine: the SDK's Close first
// waits for every call still running on the session, each of which ends by
// its own deadline, and the DELETE that follows ends by ConnectTimeout.
func (r *RemoteRuntime) evict(key poolKey, s *mcp.ClientSession) {
	r.mu.Lock()
	p := r.pool[key]
	removed := p != nil && p.s == s
	if removed {
		delete(r.pool, key)
	}
	r.mu.Unlock()
	if !removed {
		return
	}
	go func() { _ = s.Close() }()
	r.ring.Append("session evicted after error")
}

// httpClient wraps the pooled transport with header injection when the
// manifest declares one, bounds the DELETE that ends the session, traces
// the POST of each tool call (markTrace) and caps each message of every
// answer (capAnswers). Both
// clients follow a redirect only on the manifest's host, since a hop also
// carries the call's arguments.
func (r *RemoteRuntime) httpClient(secret *Secret) *http.Client {
	if r.inject == nil || secret == nil {
		return &http.Client{Transport: capAnswers{markTrace{&deleteDeadline{base: r.transport, timeout: r.ConnectTimeout}}}, CheckRedirect: followRedirect}
	}
	value := strings.ReplaceAll(r.inject.Template, SecretPlaceholder, secret.Value)
	return &http.Client{CheckRedirect: followRedirect, Transport: capAnswers{markTrace{&deleteDeadline{timeout: r.ConnectTimeout, base: &headerInjector{
		base:  r.transport,
		name:  r.inject.Name,
		value: value,
	}}}}}
}

// deleteDeadline gives the DELETE that ends an upstream session a deadline.
// The SDK sends it from Close on the session's own context, which never
// ends, so a server that stopped answering would hold Close, and a failed
// dial while it closes its half-made session, until the server answered
// again.
type deleteDeadline struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (d *deleteDeadline) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodDelete {
		return d.base.RoundTrip(req)
	}
	// Close reads no body of the answer, so the deadline may end with the
	// round trip.
	ctx, cancel := context.WithTimeout(req.Context(), d.timeout)
	defer cancel()
	return d.base.RoundTrip(req.WithContext(ctx))
}

// maxRedirects is how many redirects the upstream client follows, the limit
// net/http applies to a client with no redirect policy of its own.
const maxRedirects = 10

// followRedirect is the upstream client's redirect policy. The header
// injector adds the credential to every request the client sends, the hops
// of a redirect included, so a hop may stay only on the host and port of the
// manifest's address, and may never go from https to http. A redirect on
// that host, such as /mcp to /mcp/, is followed, because the credential then
// never leaves the host the operator named. Each refusal says what the server
// did and what an administrator changes. The DELETE that ends a session is
// never followed, because net/http would send its hop as a GET that
// deleteDeadline does not bound, and Close reads no answer anyway.
func followRedirect(req *http.Request, via []*http.Request) error {
	switch {
	case via[0].Method == http.MethodDelete:
		return http.ErrUseLastResponse
	case !strings.EqualFold(req.URL.Host, via[0].URL.Host):
		return fmt.Errorf("the MCP server redirected to %s, and Straza follows a redirect only on the host and port of the address in the manifest, "+
			"so that no call and no credential reaches another host. If %s is the right address, an administrator puts it in the manifest", req.URL.Host, req.URL.Host)
	case via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http":
		return errors.New("the MCP server redirected from https to http, and Straza does not follow that, so that no call and no credential crosses the network unencrypted. " +
			"An administrator puts the https address the server answers at in the manifest")
	case len(via) >= maxRedirects:
		return fmt.Errorf("the MCP server redirected %d times, and Straza stops there. An administrator puts the address the server answers at in the manifest", maxRedirects)
	}
	return nil
}

// echoValues answers what a reply of a call on secret must not hold: the
// credential as the header carried it, as echoValues answers it, and
// nothing when the runtime injects no header.
func (r *RemoteRuntime) echoValues(secret *Secret) []string {
	if r.inject == nil || secret == nil {
		return nil
	}
	return echoValues(r.inject.Template, secret.Value)
}

// headerInjector adds the rendered credential header to every upstream
// request, the hops of a redirect included, which is why the client refuses
// a hop that leaves the manifest's host. It also strips any client-originated
// value for the same header: injection is authoritative (SPEC §2: client
// Authorization never forwards).
type headerInjector struct {
	base        http.RoundTripper
	name, value string
}

func (h *headerInjector) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set(h.name, h.value)
	return h.base.RoundTrip(clone)
}

func orEmptyArgs(args []byte) []byte {
	if len(args) == 0 {
		return []byte(`{}`)
	}
	return args
}
