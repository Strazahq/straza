package agentguard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/mcphold"
	"github.com/strazahq/straza/internal/version"
)

// `straza mcp` at start. A harness marks a stdio server that exited at start
// as failed and never starts it again, so the bridge exits at start only for
// a failure that cannot heal. One connect step, the session start and then
// the gateway dial, runs in its own goroutine and tries again after a
// failure that heals. The harness's initialize waits for it up to a bound.
// Past the bound the bridge answers without tools, and the tools follow with
// list_changed once the step connects.

// defaultStartWait is how long the harness's initialize waits for the
// connect step before the bridge answers it without tools.
const defaultStartWait = 10 * time.Second

// The bridge's sentences while it waits for Straza. mcpWaitsTail follows
// the reason of the last failure that heals, and notConnectedYet answers a
// call that arrives before any failure.
const (
	mcpWaitsTail    = "`straza mcp` stays up and keeps trying, and its tools appear once it connects." // #nosec G101 -- a sentence, not a credential
	notConnectedYet = "Straza has not connected this session yet, so this call was not sent. Try it again in a minute."
	// mcpConnected ends the log of a start that printed a waiting line.
	mcpConnected = "`straza mcp` connected, and its tools are listed."
	// mcpHarnessLeft ends the log of a start whose harness closed the
	// bridge while it waited.
	mcpHarnessLeft = "straza mcp ended while it waited for the Straza server, because the harness closed it."
)

// connectResult is how the connect step ended: a gateway session, or the
// error the bridge exits with. printed reports a waiting line on the way.
type connectResult struct {
	cs      *mcp.ClientSession
	err     error
	printed bool
}

// listed logs, after the first listing of a start that printed a waiting
// line, that the bridge connected, so the client error log ends on the
// state that holds. Stderr gets nothing for it.
func (p *mcpProxy) listed(r connectResult) {
	if r.printed {
		p.note("start", mcpConnected)
	}
}

// run runs the connect step and serves the harness on transport until ctx
// ends or the harness leaves. start starts or reuses the harness's session.
// When the step connects inside the bound, the harness gets the gateway's
// instructions and tools in its first answer. Past the bound it is served in
// waiting mode (serveWaiting). A failure that does not heal ends run with
// its error at any time.
func (p *mcpProxy) run(ctx context.Context, transport mcp.Transport, start func(context.Context) (localapi.SessionAnswer, error)) error {
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	result := make(chan connectResult, 1)
	go func() { result <- p.connect(loopCtx, start) }()
	// Close the CURRENT session at exit (revival may have swapped it since
	// boot), if one ever existed, and wait out scheduled resync timers so
	// shutdown leaves no stray goroutine behind (their bodies fast-exit on
	// the dead ctx).
	defer func() {
		if cs := p.session(); cs != nil {
			_ = cs.Close()
		}
	}()
	defer p.stopResyncs()

	wait := p.startWait
	if wait <= 0 {
		wait = defaultStartWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case r := <-result:
		if r.err != nil {
			return r.err
		}
		srv := p.serve(r.cs)
		// Startup is direct and un-jittered: the harness must see the catalog before
		// it makes its first call. Only notification-driven resyncs get smeared.
		p.resync(ctx)
		p.listed(r)
		go p.runPeriodicResync(loopCtx)
		return srv.Run(ctx, transport)
	case <-timer.C:
	}
	return p.serveWaiting(ctx, transport, result, stopLoop)
}

// serveWaiting serves the harness while the connect step goes on: an
// initialize answer with no instructions and with the tools capability, so
// the harness takes the list_changed that brings the tools once the step
// connects. A failure that does not heal still ends the bridge. stopLoop
// ends the step when the harness leaves first.
func (p *mcpProxy) serveWaiting(ctx context.Context, transport mcp.Transport, result <-chan connectResult, stopLoop context.CancelFunc) error {
	srv := mcphold.NewServer(&mcp.Implementation{Name: "straza", Version: version.Version}, waitingOptions(p.server))
	p.attach(srv)
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	ran := make(chan error, 1)
	go func() { ran <- srv.Run(runCtx, transport) }()
	select {
	case r := <-result:
		if r.err != nil {
			stopRun()
			<-ran //nolint:errcheck // the stdio server ends on stopRun, and the step's error is the one returned
			return r.err
		}
		p.adopt(r.cs)
		p.resync(ctx)
		p.listed(r)
		go p.runPeriodicResync(runCtx)
		return <-ran
	case err := <-ran:
		// The harness left first. A session the step dials on its way out
		// belongs to nobody, so it is closed here.
		stopLoop()
		if r := <-result; r.cs != nil {
			_ = r.cs.Close()
		}
		if ctx.Err() == nil {
			p.note("start", mcpHarnessLeft) // else the bridge's own context ended it
		}
		return err
	}
}

// waitingOptions are the stdio server's options in waiting mode: no
// instructions, and the capabilities the bridge answers with when tools
// exist. The SDK adds the tools capability by itself only when tools exist
// at initialize, and a harness takes list_changed only with it.
func waitingOptions(server string) *mcp.ServerOptions {
	opts := proxyServerOptions(server, "")
	if opts.Capabilities == nil {
		opts.Capabilities = &mcp.ServerCapabilities{Logging: &mcp.LoggingCapabilities{}} //nolint:staticcheck // SA1019: logging is deprecated in the revision after mcphold.Revision
	}
	opts.Capabilities.Tools = &mcp.ToolCapabilities{ListChanged: true}
	return opts
}

// adopt takes cs as the gateway session after waiting mode, as serve does at
// start. p.instructions stays empty: it is the text the harness got at
// initialize, which in waiting mode was none, and MCP has no notice that
// would give the harness the gateway's text later. So p.waited stops revive
// from calling a later text a change, and the person reads once here that a
// restart brings the gateway's instructions, when it has any.
func (p *mcpProxy) adopt(cs *mcp.ClientSession) {
	p.csMu.Lock()
	p.cs, p.waited = cs, true
	p.csMu.Unlock()
	if cs.InitializeResult().Instructions != "" {
		p.note("start", "This chat app started before Straza answered, so it did not get the gateway's instructions. "+
			"Restart the chat app to give it them.")
	}
}

// connect runs the connect step until it connects or meets a failure that
// does not heal. It starts the session until a start first succeeds and
// never again after that, because a start after a revoke starts a new
// session. Then it dials the gateway. A failure that heals becomes the
// waiting reason, in the service's own sentence when the dial's answer
// carries one, and the next try follows after the revival's backoff. A server
// that is not ready can stay so for days. So the dials after strazad said it
// are the bridge's own, which bring no idle window a new session, and one that
// finds the window idle keeps the reason.
func (p *mcpProxy) connect(ctx context.Context, start func(context.Context) (localapi.SessionAnswer, error)) connectResult {
	started, printed, serverURL, notReady := false, "", "", ""
	for fails := 1; ; fails++ {
		var reason string
		if !started {
			ses, err := start(ctx)
			switch {
			case err == nil:
				started, serverURL = true, ses.ServerURL
				p.debugSession(ses)
				// The start's failure is over, so a call during the dial
				// reads that the session has not connected yet. Stderr and
				// the log get no line for that.
				p.csMu.Lock()
				p.waitReason = ""
				p.csMu.Unlock()
			case ctx.Err() != nil:
				return connectResult{err: ctx.Err()}
			case !startHeals(err):
				return p.ended(errors.New(denyLine(serviceSentence(err, outcomeNoMCP))))
			default:
				reason = denyLine(serviceSentence(err, outcomeMCPWaits))
			}
		}
		if started {
			dialCtx, kept := keepingRefusals(ctx)
			if notReady != "" {
				dialCtx = periodically(dialCtx)
			}
			cs, err := p.dialBounded(dialCtx)
			switch {
			case err == nil:
				return connectResult{cs: cs, printed: printed != ""}
			case ctx.Err() != nil:
				return connectResult{err: ctx.Err()}
			case notReady != "" && errors.Is(err, errWindowIdle):
				reason = notReady
			case !dialHeals(p.server, err):
				return p.ended(dialExit(p.server, err))
			case serverNotReady(err):
				notReady = denyLine(gatewayAnswered(err).Message)
				reason = notReady
			case kept.Load() != nil:
				// The service's sentence names the server and the next step,
				// where go-sdk's text names only the answer's status.
				reason = denyLine(kept.Load().Msg)
			default:
				reason = gatewayUnreachable(err, outcomeMCPWaits, serverURL).Error()
			}
		}
		printed = p.waitOn(reason, printed)
		select {
		case <-ctx.Done():
			return connectResult{err: ctx.Err()}
		case <-time.After(p.redialDelay(fails)):
		}
	}
}

// waitOn makes reason, the sentence of a failure that heals, the waiting
// reason. When it differs from printed, the line printed last, it goes as
// one line to stderr and to the client error log, where `straza logs` shows
// it, marked as no error. It returns the line printed last. Stdout carries
// protocol messages only.
func (p *mcpProxy) waitOn(reason, printed string) string {
	line := endSentence(reason) + " " + mcpWaitsTail
	p.csMu.Lock()
	p.waitReason = line
	p.csMu.Unlock()
	if line != printed {
		fmt.Fprintln(os.Stderr, line)
		p.note("start", line)
	}
	return line
}

// ended ends the connect step with err, a failure that does not heal. It
// logs err to the client error log as an error, so `straza logs` and
// `straza doctor` show why the bridge exited, as the command's stderr does.
func (p *mcpProxy) ended(err error) connectResult {
	p.log("start", err.Error())
	return connectResult{err: err}
}

// notConnected answers a request that needs the gateway session before the
// connect step brought one: the waiting reason, or notConnectedYet before
// any failure.
func (p *mcpProxy) notConnected() string {
	p.csMu.Lock()
	defer p.csMu.Unlock()
	if p.waitReason == "" {
		return notConnectedYet
	}
	return denyLine(p.waitReason)
}

// startHeals reports whether a failed session start can heal: the service
// could not be reached, did not answer in time, or answered 429 or 503. Any
// other failure ends the bridge. A 502 ends it too, because the service
// answers 502 after a start already ran, and another start would start
// another session.
func startHeals(err error) bool {
	var refused *localapi.RefusalError
	if errors.As(err, &refused) {
		switch refused.Status {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return true
		}
	}
	return errors.Is(err, localapi.ErrUnreachable) || errors.Is(err, localapi.ErrTimeout)
}

// dialHeals reports whether a failed gateway dial can heal, by the error's
// types alone. go-sdk words most HTTP answers to initialize as plain text
// with no status number, such as `sending "initialize": Forbidden`. That
// text says nothing about who answered or why, so it is not parsed and ends
// the bridge like every unknown failure. A catalog refusal, a missing server
// endpoint and the service's own refusal end it too, and so does the
// gateway's refusal of the notice after initialize (requestRefused). What
// heals: a server that is not ready, the service out of reach or slow, the
// handshake bound, a requestRefused whose status is a ProxyError, and go-sdk's
// transport rejection -32005, which carries 429, 500, 502, 503, 504 and a
// request that never reached the service.
func dialHeals(server string, err error) bool {
	if serverNotReady(err) {
		return true
	}
	if serverRefusal(server, err) != nil || errors.As(err, new(*localapi.RefusalError)) {
		return false
	}
	var refused *requestRefused
	if errors.As(err, &refused) {
		return ProxyError(refused.status)
	}
	var rejected *jsonrpc.Error
	return errors.Is(err, localapi.ErrUnreachable) || errors.Is(err, localapi.ErrTimeout) ||
		errors.As(err, new(*handshakeTimeout)) ||
		errors.As(err, &rejected) && rejected.Code == sdkCodeRejected
}

// dialExit is the error the bridge exits with after a dial failure that
// does not heal.
func dialExit(server string, err error) error {
	if server != "" {
		if refused := serverRefusal(server, err); refused != nil {
			return refused
		}
	}
	return gatewayUnreachable(err, outcomeNoMCP, "")
}

// gatewayUnreachable words a failed boot dial, with outcome saying what the
// failure means for the bridge: the service's sentence when the service
// itself is gone, else the dial error. A handshake that ran out also names
// serverURL, the Straza server's address from the session start when it is
// known, and the next step, as the service does for a server it cannot reach.
func gatewayUnreachable(err error, outcome, serverURL string) error {
	if errors.Is(err, localapi.ErrUnreachable) {
		return errors.New(denyLine(serviceSentence(err, outcome)))
	}
	if errors.As(err, new(*handshakeTimeout)) && serverURL != "" {
		return fmt.Errorf("Straza: the gateway did not answer through the Straza background service: %w with the Straza server at %s. "+ //nolint:staticcheck // ST1005: deliberate brand prefix, as below
			"Check that this machine reaches the server, then run `straza doctor`", err, serverURL)
	}
	return fmt.Errorf("Straza: the gateway did not answer through the Straza background service: %w", err) //nolint:staticcheck // ST1005: deliberate brand prefix; this text reaches the agent as the tool-failure reason
}
