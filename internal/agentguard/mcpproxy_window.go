package agentguard

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// The bridge names no window, because it does not know its own. It names its
// harness's process instead, and the service gives it the window that process
// runs. The service renews that window's session for the bridge's calls. What
// the bridge sends by itself is no call: the lists after a notice and every
// ten minutes, the notice stream that it opens again when it dropped, and the
// end of its gateway session. A window that nobody uses would start a session
// for each of them, all windows at once when strazad restarts, and also after
// a revoke that this machine did not hear of. So the bridge marks them, and
// the service uses the session for them as it is. While a call of the agent
// runs the window is in use, and the notice stream renews as the call would.

// processTransport names process, the bridge's harness, on every request to
// the service, and marks those that no call and no start asked for, which
// their context says (isPeriodic).
type processTransport struct {
	base    http.RoundTripper
	process string
}

func (t processTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set(localapi.HeaderHarnessProcess, t.process)
	if isPeriodic(req.Context()) {
		r.Header.Set(localapi.HeaderPeriodic, "1")
	}
	return t.base.RoundTrip(r)
}

// fromProcess returns c with process on every request, and c as it is when
// the system names none.
func fromProcess(c *http.Client, process string) *http.Client {
	if process != "" {
		c.Transport = processTransport{base: c.Transport, process: process}
	}
	return c
}

// periodicKey marks the context of a request that nobody asked for, with true.
type periodicKey struct{}

// periodically returns ctx as the context of a list that nobody asked for.
func periodically(ctx context.Context) context.Context {
	return context.WithValue(ctx, periodicKey{}, true)
}

// isPeriodic reports whether ctx is that of a request that nobody asked for.
func isPeriodic(ctx context.Context) bool {
	own, _ := ctx.Value(periodicKey{}).(bool)
	return own
}

// errWindowIdle is the error of a request nobody asked for when the bridge's
// window has no usable session (localapi.HeaderIdle). It is a refusal of the
// service, so a dial that gets it starts no reconnect backoff and logs
// nothing. No agent reads it, because no call of an agent carries the mark.
var errWindowIdle = &localapi.RefusalError{Status: http.StatusNoContent, Msg: "the window is idle"}

// idle reports whether a request failed with err because the window is idle.
// The mirror then stays as it is, and the bridge has a list to catch up on
// (missed), because a role may have changed meanwhile. Any other refusal of the
// service, as for a revoked window, ends the tries, because only the window's
// next start changes it. The next call that succeeds then lists the catalog.
func (p *mcpProxy) idle(err error) bool {
	if errors.Is(err, errWindowIdle) {
		p.missed.found()
		return true
	}
	if errors.As(err, new(*localapi.RefusalError)) && p.missed.giveUp() {
		p.relist.Store(true)
	}
	return false
}

// ownTransport marks what go-sdk sends for p beside its calls and lists: the end
// of a gateway session, and the notice stream while no call runs. go-sdk closes
// the whole gateway session when it cannot open a dropped stream again, because
// the window is idle or strazad refuses its token, and a call that ran would be
// cut with it. So beside a call the stream goes out unmarked and the service
// renews the session for it.
//
// It also tells p what the service answered (idle), because no caller of go-sdk
// sees the error of the stream. While the stream is down the bridge misses the
// notices that would say what changed.
type ownTransport struct {
	base http.RoundTripper
	p    *mcpProxy
}

func (t ownTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return t.send(req, req.Method != http.MethodPost || isPeriodic(req.Context()))
	}
	own := t.p.calls.Load() == 0
	resp, err := t.send(req, own)
	noSession := errors.Is(err, errWindowIdle) || err == nil && resp.StatusCode == http.StatusUnauthorized
	if !own || !noSession || t.p.calls.Load() == 0 {
		return resp, err
	}
	// A call started since, which the end of the gateway session would cut.
	if resp != nil {
		_ = resp.Body.Close()
	}
	return t.send(req, false)
}

// send sends req, marked as the bridge's own when own is set. The context of a
// stream is that of the dial, so what it says of a list does not hold here, and
// what it says of a call (dialingFor) holds for the initialize alone.
func (t ownTransport) send(req *http.Request, own bool) (*http.Response, error) {
	req = req.WithContext(context.WithValue(req.Context(), periodicKey{}, own))
	if call, ok := req.Context().Value(dialedKey{}).(string); ok && req.Method == http.MethodPost && req.Header.Get(protocolVersionHeader) == "" {
		req.Header = req.Header.Clone()
		req.Header.Set(localapi.HeaderCall, call)
	}
	resp, err := t.base.RoundTrip(req)
	t.p.idle(err)
	return resp, err
}

// dialedKey carries the value of localapi.HeaderCall for a dial.
type dialedKey struct{}

// dialedToolMax is the most bytes of a tool's name that a dial names. The
// record keeps fewer, and the service refuses a request whose headers are far
// larger.
const dialedToolMax = 1024

// dialingFor returns ctx as the context of a dial that the call of the tool
// name waits for. The service refuses the initialize of that dial when the
// window was revoked and never sees the call, so the dial names it for the
// service's record. A call that may have been sent is not named, and ctx
// returns as it is.
func dialingFor(ctx context.Context, name string, unsent bool) context.Context {
	if !unsent {
		return ctx
	}
	return context.WithValue(ctx, dialedKey{}, url.QueryEscape(name[:min(len(name), dialedToolMax)]))
}
