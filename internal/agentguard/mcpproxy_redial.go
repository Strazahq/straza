package agentguard

// Gateway-session revival for the MCP stdio proxy. The go-sdk streamable
// client latches itself permanently closed once its standalone SSE stream
// exhausts reconnection (idle eviction, a
// strazad pod restart emptying the subject cache, a network cut), and a proxy
// holding that corpse turns one transient into a session-long outage of the
// whole governed tool lane. The gateway is deliberately stateless (it keeps
// no record of the MCP session id it gives out; there is nothing to resume),
// so the correct recovery is a fresh dial: cheap (initialize + tools/list), valid against
// any pod behind the balancer, and safe because revival by itself replays
// nothing.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/version"
)

// Revival tunables (struct fields on mcpProxy so tests collapse them).
const (
	// defaultRedialBase / defaultRedialCap bound the full-jitter backoff
	// between FAILED revival attempts, so a down gateway costs each call one
	// cheap refusal instead of a fleet-wide dial storm.
	defaultRedialBase = 500 * time.Millisecond
	defaultRedialCap  = 30 * time.Second
	// defaultRedialTimeout bounds one dial attempt end to end. A black-holed
	// gateway (dead VPN, wedged LB) accepts the TCP connect and then answers
	// nothing; without this bound the handshake would hang forever holding
	// the revival lock, and every future call would queue behind it.
	defaultRedialTimeout = 15 * time.Second
)

// newGatewayDialer builds the gateway transport and returns the dial factory
// that BOTH the boot path and revival use: one factory, so a revived session
// is wired exactly like the boot one (same HTTP client, same list_changed
// handler). httpClient reaches the Straza background service, which adds the
// session token and its proof and streams the gateway's answer back. It
// carries no Timeout, deliberately: a client-level deadline also
// guillotines the standalone SSE stream (forcing a silent stream cycle every
// period) and races the gateway's approval hold, which may legally take the
// full decision window before answering. Per-call ceilings ride the caller's
// context; dialBounded guards the handshake itself. endpoint is the service
// route to dial (gatewayEndpoint).
func newGatewayDialer(p *mcpProxy, httpClient *http.Client, endpoint string) func(context.Context) (*mcp.ClientSession, error) {
	transport := &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: httpClient,
	}
	return func(ctx context.Context) (*mcp.ClientSession, error) {
		return mcp.NewClient(&mcp.Implementation{Name: "straza-mcp", Version: version.Version},
			&mcp.ClientOptions{
				ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
					// Coalesced + jittered; see scheduleResync.
					p.scheduleResync()
				},
			}).Connect(ctx, transport, nil)
	}
}

// session returns the live gateway client session.
func (p *mcpProxy) session() *mcp.ClientSession {
	p.csMu.Lock()
	defer p.csMu.Unlock()
	return p.cs
}

type dialResult struct {
	cs  *mcp.ClientSession
	err error
}

// handshakeTimeout is dialBounded's error for a dial that outran its bound,
// a type so the start can tell it from other failures without its text.
type handshakeTimeout struct{ limit time.Duration }

func (e *handshakeTimeout) Error() string {
	return fmt.Sprintf("gateway handshake exceeded %s", e.limit)
}

// dialBounded runs one dial attempt bounded by redialTimeout WITHOUT tying
// the session's lifetime to the bound. A context deadline cannot express
// this: the session must live on the proxy's run context, and a
// deadline-wrapped ctx would kill the very session it dialed once the
// deadline lapsed. An attempt that outruns the bound is ended, and reaped if
// it completes all the same.
func (p *mcpProxy) dialBounded(ctx context.Context) (*mcp.ClientSession, error) {
	// The session must outlive the triggering call: dial on the proxy's run
	// context, never the caller's, because a caller whose ctx ends right after
	// revival would otherwise kill the session it just paid to establish.
	// The caller's ctx only bounds the WAIT below.
	dialCtx := p.ctx
	if dialCtx == nil {
		dialCtx = ctx
	}
	// A caller that keeps refusals (keepingRefusals) gets the dial's too.
	if kept := ctx.Value(keptKey{}); kept != nil {
		dialCtx = context.WithValue(dialCtx, keptKey{}, kept)
	}
	// Each dial runs on its own child of that context. A dial the wait gives
	// up on is ended with it, its request to the service included, and a
	// session that was dialed keeps it until the session itself has ended.
	dialCtx, end := context.WithCancel(dialCtx)
	ch := make(chan dialResult, 1)
	go func() {
		cs, err := p.dial(dialCtx)
		ch <- dialResult{cs, err}
	}()
	limit := p.redialTimeout
	if limit <= 0 {
		limit = defaultRedialTimeout
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			end()
			return nil, r.err
		}
		go func() { _ = r.cs.Wait(); end() }()
		return r.cs, nil
	case <-ctx.Done():
		end()
		go reapDial(ch)
		return nil, ctx.Err()
	case <-timer.C:
		end()
		go reapDial(ch)
		return nil, &handshakeTimeout{limit: limit}
	}
}

// defaultDeleteBound bounds go-sdk's session close, the DELETE it sends when
// a gateway session ends. go-sdk sends it on the session's own context with
// no bound, so a gateway that answers nothing would hold it, and a dial the
// bridge gave up on with it, for good. Only the DELETE is bounded: a call
// may wait for an approval and the notice stream lives as long as its
// session, so every other request keeps no timeout.
const defaultDeleteBound = 5 * time.Second

// closeSession sends go-sdk's session close, bounded by t.deleteBound. The
// bound ends when the answer's body is closed, so it never cuts a body that
// is still read, and else at its deadline. go-sdk discards the answer.
func (t notSentTransport) closeSession(req *http.Request) (*http.Response, error) {
	bound := t.deleteBound
	if bound <= 0 {
		bound = defaultDeleteBound
	}
	ctx, release := context.WithTimeout(req.Context(), bound)
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		release()
		return nil, err
	}
	resp.Body = releaseOnClose{ReadCloser: resp.Body, release: release}
	return resp, nil
}

// releaseOnClose ends a bounded request's context once its body is closed.
type releaseOnClose struct {
	io.ReadCloser
	release context.CancelFunc
}

func (b releaseOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

// reapDial drains an abandoned dial attempt and closes its session if the
// attempt won its race after we stopped waiting, since nobody owns it.
func reapDial(ch chan dialResult) {
	if r := <-ch; r.cs != nil {
		_ = r.cs.Close()
	}
}

// revive replaces a dead gateway session with a freshly dialed one,
// single-flight: the caller passes the session it OBSERVED failing, the first
// caller through the lock dials, and every concurrent observer of the same
// corpse waits on the lock and leaves with the winner's fresh session.
// Failed attempts arm a full-jitter backoff so a down gateway is refused
// fast, not hammered; the refusal is an error the caller surfaces, and a
// LATER call earns a fresh attempt: the whole point is that no failure is
// ever permanent.
func (p *mcpProxy) revive(ctx context.Context, dead *mcp.ClientSession) (*mcp.ClientSession, error) {
	p.csMu.Lock()
	defer p.csMu.Unlock()
	if p.cs != dead {
		return p.cs, nil // a concurrent caller already revived this corpse
	}
	if !p.redialNext.IsZero() && time.Now().Before(p.redialNext) {
		return nil, fmt.Errorf("gateway reconnect backing off after %d failed attempts", p.redialFails)
	}
	fresh, err := p.dialBounded(ctx)
	if errors.As(err, new(*localapi.RefusalError)) {
		// The service refused the new session before it sent anything, as
		// for a revoked session, so the gateway is not down and no backoff
		// starts: each call reads the service's sentence, and the first
		// call after the harness started a session dials through.
		return nil, err
	}
	if err != nil {
		p.redialFails++
		p.redialNext = time.Now().Add(p.redialDelay(p.redialFails))
		p.log("redial", fmt.Sprintf("gateway reconnect attempt %d failed: %v", p.redialFails, err))
		if p.tr.DebugOn() {
			p.tr.Debug("mcp.redial", slog.Int("attempt", p.redialFails), slog.Bool("ok", false),
				slog.String("err_class", errClass(err)))
		}
		return nil, err
	}
	p.cs = fresh
	failsBefore := p.redialFails
	p.redialFails, p.redialNext = 0, time.Time{}
	// Close the corpse detached: a latched client's Close can block on its
	// dead SSE stream, and revival must never wait on a corpse.
	go func() { _ = dead.Close() }()
	// The catalog may have drifted while the lane was dead. The mirror still
	// carries the pre-death tool set, so calls work immediately; the
	// coalesced, jittered resync trues it up. Boot stays the only
	// un-jittered sync, because there the harness has no catalog at all yet.
	p.scheduleResync()
	p.note("redial", fmt.Sprintf("gateway session revived (after %d failed attempts)", failsBefore))
	// MCP has no notice for changed instructions, so the harness keeps the
	// text it got at initialize and the person reads why. A harness answered
	// in waiting mode got none, and adopt already said so.
	if !p.waited && fresh.InitializeResult().Instructions != p.instructions {
		p.note("instructions", "the gateway's instructions changed since this chat app started. "+
			"The chat app keeps the old instructions, because MCP has no notice for changed instructions. "+
			"Restart the chat app to give it the new ones")
	}
	if p.tr.DebugOn() {
		p.tr.Debug("mcp.redial", slog.Int("attempt", failsBefore+1), slog.Bool("ok", true))
	}
	return fresh, nil
}

// redialDelay computes the full-jitter backoff after fails consecutive failed
// attempts, for revival and for the connect step at start alike.
func (p *mcpProxy) redialDelay(fails int) time.Duration {
	base, ceil := p.redialBase, p.redialCap
	if base <= 0 {
		base = defaultRedialBase
	}
	if ceil <= 0 {
		ceil = defaultRedialCap
	}
	d := base
	for i := 1; i < fails && d < ceil; i++ {
		d *= 2
	}
	if d > ceil {
		d = ceil
	}
	// Full jitter spreads a fleet whose sessions died together (one pod
	// restart kills them all); the 1ms floor keeps the gate armed even with
	// test-collapsed tunables.
	return time.Millisecond + rand.N(d) // #nosec G404 -- herd-spreading jitter, not a security boundary
}

// log records one proxy failure to the client error log (`straza logs`),
// where `straza doctor` counts it; nil-safe because tests wire no logger.
func (p *mcpProxy) log(event, msg string) {
	if p.logf != nil {
		p.logf(event, msg, false)
	}
}

// note records one proxy lifecycle line that is no error to the client
// error log, marked so that `straza doctor` does not count it; nil-safe
// like log.
func (p *mcpProxy) note(event, msg string) {
	if p.logf != nil {
		p.logf(event, msg, true)
	}
}

// sessionDeadErr reports whether err marks the gateway client session itself
// as a corpse: the go-sdk streamable client latches closed once its
// standalone SSE stream exhausts reconnection, and from then on every send is
// refused locally. This class triggers REVIVAL, which is always safe: a
// fresh dial replays nothing by itself. An error the gateway answered is
// never this class, whatever its text says.
func sessionDeadErr(err error) bool {
	// strazad passes an upstream server's failure through word for word, so
	// its answer can carry the sdk's spellings below while the session that
	// carried it is healthy and the call reached the gateway.
	if err == nil || gatewayAnswered(err) != nil {
		return false
	}
	if errors.Is(err, mcp.ErrConnectionClosed) {
		return true
	}
	// The sdk does not wrap the sentinel on every latched path (its own
	// tests hedge on the string), so match the latched spelling too. Pinned
	// against the real latched client in TestMCPProxyRevivesLatchedSession.
	return strings.Contains(err.Error(), "client is closing")
}

// neverSentErr reports whether err PROVES the failed request never left the
// process, the pre-send refusal of a latched client. ONLY this class may be
// replayed by the proxy: any error after a request hit the wire is
// indeterminate (the gateway may have executed the call), and plumbing must
// never replay a possibly-executed governed call. The indeterminate-but-dead
// case still revives the lane; the agent is told the session recovered and
// decides about a re-call itself, with full context. An error the gateway
// answered proves the call arrived, so it is never this class.
func neverSentErr(err error) bool {
	return err != nil && gatewayAnswered(err) == nil && strings.Contains(err.Error(), "client is closing")
}
