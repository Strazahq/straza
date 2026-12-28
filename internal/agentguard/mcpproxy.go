package agentguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/trace"
	"github.com/strazahq/straza/internal/mcphold"
)

// `straza mcp`: the stdio MCP server a harness registers ("command":
// "straza", "args": ["mcp"]) whose backend is the Straza gateway, reached
// through the Straza background service. The service puts the session token
// and its proof on every request, so this bridge holds no credential. The
// bridge is convenience and session coherence, not a security control: the
// PEP stays the gateway.

// RunMCPProxy serves MCP on stdio until ctx ends or stdin closes.
// harnessOverride names the harness this proxy fronts (the session it rides,
// NEVER an admin harness; those tokens are barred from /mcp). Empty =
// STRAZA_HARNESS env, then "claude-code". server names the one upstream
// server to front on its own gateway endpoint (mcpproxy_views.go); empty
// fronts the combined /mcp.
func RunMCPProxy(ctx context.Context, harnessOverride, server string) error {
	// The harness is the user's own program, so a line it sends has no limit.
	return runMCPProxy(ctx, harnessOverride, server, &mcp.StdioTransport{MaxLineLength: -1})
}

// runMCPProxy is RunMCPProxy over an injectable harness-side transport: the
// production entrypoint passes stdio; the protocol-purity test drives it over
// in-memory pipes so it can prove the trace never reaches the wire.
func runMCPProxy(ctx context.Context, harnessOverride, server string, transport mcp.Transport) error {
	if server != "" {
		if err := checkServerName(server); err != nil {
			return err
		}
	}
	store, err := OpenStore()
	if err != nil {
		return fmt.Errorf("state unavailable: %w", err)
	}
	harness := sessionHarness(harnessOverride)
	svc := NewServiceClient()
	// Start or reuse the harness's session before the first dial, so a
	// machine that is not enrolled, or a service that is not running, gets
	// its own sentence instead of a failed MCP handshake.
	cwd, _ := os.Getwd()
	process := parentProcess()
	req := localapi.SessionRequest{Harness: localapi.Harness{Name: harness, Version: proxyHarnessVersion}, Folder: sessionFolder(cwd), Process: process}
	start := func(ctx context.Context) (localapi.SessionAnswer, error) { return svc.StartSession(ctx, req) }

	p := newMCPProxy(nil)
	p.ctx = ctx // scheduled and periodic resyncs outlive the calls that arm them
	p.harness = harness
	p.server = server
	// The decision journal for this long-lived process: the level is re-read
	// every mcpJournalRecheck so `straza trace on` lands without a restart.
	p.tr = store.Trace()
	p.tr.SetRecheck(mcpJournalRecheck)
	// Boot and revival dial through the same factory so a revived session is
	// wired exactly like this first one (mcpproxy_redial.go).
	p.dial = newGatewayDialer(p, fromProcess(bridgeHTTPClient(svc, harness), process), gatewayEndpoint(server))
	p.files = newFileSender(svc, harness, server, process, ".", cwd)
	p.logf = store.bridgeLog(harness)
	return p.run(ctx, transport, start)
}

// Tunable defaults for the resync machinery. They are struct fields (not raw
// consts) so tests can collapse every timer to zero; production takes these.
const (
	// defaultResyncJitterMax bounds the random smear scheduleResync applies to
	// a notification-driven resync, spreading a fleet-wide list_changed herd.
	defaultResyncJitterMax = 5 * time.Second
	// defaultPeriodicEvery / defaultPeriodicJitter set the backstop cadence
	// that catches notifications the SSE hub never delivered.
	defaultPeriodicEvery  = 10 * time.Minute
	defaultPeriodicJitter = 1 * time.Minute
	// defaultResyncRetryPause paces the whole-listing retry after a mid-stream
	// page error; short, because a stale cursor resolves on the next attempt.
	defaultResyncRetryPause = 200 * time.Millisecond
)

// mcpProxy mirrors the gateway's tool catalog onto the stdio server.
type mcpProxy struct {
	srv *mcp.Server // the stdio server: nil until attach, then read under mu

	// dial establishes one fresh gateway client session (newGatewayDialer);
	// written once at wiring, before any concurrent use. Boot and revival
	// share it so every session is wired identically.
	dial func(ctx context.Context) (*mcp.ClientSession, error)
	// logf records one proxy lifecycle breadcrumb (event, message) to the
	// client error log, with note set for one that is no error; nil in tests
	// that don't observe it.
	logf func(event, msg string, note bool)
	// tr is the decision journal / debug trace (trace package): one "call"
	// record per proxied tool call, lifecycle records in a debug window. nil
	// (tests that don't wire it) writes nothing. harness names the dialect
	// this proxy fronts, carried on every record.
	tr      *trace.Logger
	harness string
	// server names the one upstream server this bridge fronts on the
	// gateway's per-server endpoint; empty for the combined /mcp. Written
	// once at wiring.
	server string

	// ctx is the proxy's run context, captured before the first resync so the
	// notification handler and the periodic backstop, both of which outlive
	// the call that armed them, have a context to list against.
	ctx context.Context

	// Redial tunables (see the default* consts in mcpproxy_redial.go).
	redialBase    time.Duration // backoff base between failed revivals
	redialCap     time.Duration // backoff ceiling
	redialTimeout time.Duration // bound on one dial attempt (black-hole guard)
	// startWait bounds the harness's wait for the connect step at start
	// (defaultStartWait in mcpproxy_start.go).
	startWait time.Duration

	// csMu guards the live session and the revival state below. The session
	// is read per use (never captured across a call) so a revival is visible
	// to every subsequent caller.
	csMu        sync.Mutex
	cs          *mcp.ClientSession
	redialFails int       // consecutive failed revival attempts (drives backoff)
	redialNext  time.Time // earliest next revival attempt; zero = no gate
	// instructions is the text the harness got at initialize (serve).
	// csMu guards it too.
	instructions string
	// waitReason is the sentence of the connect step's last failure that
	// heals, empty before one (mcpproxy_start.go). csMu guards it too.
	waitReason string
	// waited marks a harness answered in waiting mode, which got no
	// instructions at initialize (adopt). csMu guards it too.
	waited bool

	// Resync tunables (see the default* consts); fields so tests set them ~0.
	retryPause     time.Duration // pause between whole-listing retry attempts
	jitterMax      time.Duration // upper bound on the scheduleResync smear
	periodicEvery  time.Duration // base interval of the backstop resync
	periodicJitter time.Duration // random slack added per backstop tick
	idleEvery      time.Duration // interval of the tries to catch up (missed)

	mu sync.Mutex
	// registered maps a mirrored tool name to the digest of the contract the
	// stdio server currently carries for it, so resync can tell a genuine
	// schema change from an unchanged tool (see reconcile).
	registered map[string]string
	// files sends the files that the arguments of a call name.
	files *fileSender
	// skipped names the tools the last reconcile skipped for their input
	// schema, so a change of them is logged once.
	skipped string
	// views maps a mirrored view URI to the digest of the resource the stdio
	// server carries for it (see reconcileViews).
	views map[string]string
	// resyncPending folds a burst of list_changed notifications into a single
	// scheduled resync (see scheduleResync).
	resyncPending bool
	// resyncStopped refuses new scheduled resyncs once shutdown waits on
	// timers, because the first Add of a WaitGroup must happen before its Wait.
	resyncStopped bool

	// relist is set once the gateway refused a request with 401 or 403, until
	// the next call that succeeds schedules a resync (noteRefused).
	relist atomic.Bool
	// calls counts the calls and view reads that run now (ownTransport).
	calls atomic.Int64
	// missed is what an idle window has to catch up on.
	missed missed

	// timers tracks in-flight scheduled resyncs so shutdown (and test
	// teardown) can wait for them instead of leaving a stray goroutine
	// touching the store mid-teardown.
	timers sync.WaitGroup
}

// newMCPProxy wires a proxy with production tunables onto srv (attach). A nil
// srv leaves the stdio server to serve, after the boot dial. Tests that need
// faster timers override the fields of the proxy it returns.
func newMCPProxy(srv *mcp.Server) *mcpProxy {
	p := &mcpProxy{
		srv:            srv,
		files:          &fileSender{},
		retryPause:     defaultResyncRetryPause,
		jitterMax:      defaultResyncJitterMax,
		periodicEvery:  defaultPeriodicEvery,
		periodicJitter: defaultPeriodicJitter,
		idleEvery:      defaultIdleEvery,
		missed:         missed{wake: make(chan struct{}, 1)},
		redialBase:     defaultRedialBase,
		redialCap:      defaultRedialCap,
		redialTimeout:  defaultRedialTimeout,
		startWait:      defaultStartWait,
	}
	if srv != nil {
		p.attach(srv)
	}
	return p
}

// forwardUnmirrored is the stdio server's receiving middleware. It sends a
// tools/call whose name the mirror does not carry to the gateway like any
// other call, so strazad records the attempt and words the answer. Without
// it the go-sdk server answers such a call itself, quoting the whole name,
// and nothing reaches strazad. Every other request goes on to next.
func (p *mcpProxy) forwardUnmirrored(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil || p.mirrored(call.Params.Name) {
			return next(ctx, method, req)
		}
		out, err := p.callGateway(ctx, call.Params.Name, call.Params.Arguments)
		if err != nil {
			return nil, err
		}
		return out, nil
	}
}

// mirrored reports whether the stdio server carries a tool named name.
func (p *mcpProxy) mirrored(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.registered[name]
	return ok
}

// digestUnhashable marks a tool whose mirrored *mcp.Tool failed to marshal.
// It is neither the empty string nor a real 64-hex digest, so the removal path
// still tracks the tool while every resync re-adds it (the fail-safe: never
// skip a possible schema change on our account).
const digestUnhashable = "\x00unhashable"

// toolDigest is the sha256 of the canonical JSON for EXACTLY the fields the
// proxy mirrors onto the stdio server (mirrorTool: name, title, description,
// inputSchema, outputSchema, annotations, _meta). A field the mirror leaves
// empty is omitted, so a tool with only a name, a description and an input
// schema hashes exactly like those three fields alone. ok is false only when
// marshaling fails, which the caller treats as "re-add", never "skip".
func toolDigest(t *mcp.Tool) (digest string, ok bool) {
	b, err := json.Marshal(t)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), true
}

// mirrorTool is the tool the stdio server carries for a gateway tool: the
// name, title, description, input schema, annotations and _meta verbatim,
// where _meta links a tool to its MCP Apps view. The output schema is
// carried only when it is a JSON object whose type is "object", the only one
// that the MCP revision of the harness's session allows (mcphold.Revision).
// Any other schema is left out and the tool is mirrored without one.
func mirrorTool(t *mcp.Tool) *mcp.Tool {
	m := &mcp.Tool{Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: t.InputSchema,
		Annotations: t.Annotations, Meta: t.Meta}
	// The bridge's go-sdk client decodes a listed schema into a map[string]any
	// for a JSON object and into a string, []any, bool or float64 otherwise.
	if s, ok := t.OutputSchema.(map[string]any); ok && s["type"] == "object" {
		m.OutputSchema = s
	}
	return m
}

// resyncListAttempts bounds how many times listAllTools re-walks the catalog
// from the start when a page fetch fails mid-stream. A mid-listing error is
// almost always a stale cursor: the catalog changed between our page requests,
// so the offset the previous page's cursor encoded no longer lines up and the
// gateway answers -32602. A broken listing can't be resumed coherently, so we
// discard the partial and start over. Three tries is generous: a catalog that
// churns faster than we can walk it will be caught by the next notification or
// the periodic backstop anyway.
const resyncListAttempts = 3

// resync lists the gateway catalog and reconciles the stdio server's tool set.
// Schemas pass through verbatim: the proxy never reinterprets the contract.
func (p *mcpProxy) resync(ctx context.Context) {
	ended := p.missed.listing()
	tools, ok := p.listAllTools(ctx)
	ended(ok)
	if p.tr.DebugOn() {
		p.tr.Debug("mcp.resync", slog.Int("tools", len(tools)), slog.Bool("ok", ok))
	}
	if !ok {
		return // transient; the next list_changed or periodic pass retries
	}
	p.reconcile(tools)
	if p.server != "" {
		p.resyncViews(ctx)
	}
}

// listAllTools walks the gateway catalog to completion, following nextCursor
// across pages (listPages). A single ListTools would see only the first page
// once the gateway paginates. On a mid-stream error it retries the WHOLE
// listing (see resyncListAttempts); returning ok=false leaves the mirror
// untouched, because reconciling against a truncated catalog would strand
// every tool past the break.
func (p *mcpProxy) listAllTools(ctx context.Context) ([]*mcp.Tool, bool) {
	for attempt := 0; attempt < resyncListAttempts; attempt++ {
		cs := p.session()
		if cs == nil {
			return nil, false // not connected yet; the connect step resyncs
		}
		sendCtx, posted := markingPosted(ctx)
		// Each page that arrives ends its request, and the next one is its own.
		tools, marks, lastErr := listPages(sendCtx, cs, func() { posted.Store(false) })
		if lastErr == nil {
			p.files.learn(marks)
			return tools, true
		}
		if p.idle(lastErr) {
			return nil, false
		}
		// On a server endpoint, a catalog refusal of the first page means the
		// server left the caller's catalog: mirror an empty catalog. No cursor
		// is involved yet, so it cannot be a stale one.
		if p.server != "" && len(tools) == 0 && catalogRefused(lastErr) {
			return nil, true
		}
		// A dead session revives HERE too, so the periodic backstop
		// self-heals an idle lane without waiting for the next call (this
		// is what turns "a deploy bricks every idle session" into
		// "self-heal within one backstop interval"). Listing is read-only;
		// a fresh attempt is always safe.
		if sessionDeadErr(lastErr, posted) {
			if _, err := p.revive(ctx, cs); err != nil {
				return nil, false // backoff or gateway down; the next pass retries
			}
			continue
		}
		if attempt+1 >= resyncListAttempts {
			p.noteRefused(lastErr)
			break
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(p.retryPause):
		}
	}
	return nil, false
}

// The sentences the agent reads after the gateway session died under a call,
// or after the answer to a call was lost, when the call may have reached
// the gateway. The bridge never sends such a call again.
const (
	inFlightLost   = "The gateway session was lost while this call was in flight."
	answerLost     = "The gateway's answer to this call did not arrive."
	unknownOutcome = "The call may or may not have run. " +
		"Check whether its effect happened, or ask the user, before you send the call again"
)

// retryOnce is the next step of a call turned away before it ran.
const retryOnce = "Try the call once more in a minute. If it fails again, tell the user to run `straza doctor`."

// busyRetry is the next step of a call the gateway answered with a 429
// that the service did not mark as its own, which strazad sends when it is
// too busy to take the call, as with a full memory budget. The transport
// drops the answer's own sentence.
const busyRetry = "The Straza server was too busy to take this call, so nothing was done. " +
	"Try the call again in a few seconds, or send less data in one call. " +
	"If it keeps failing, tell the user that the Straza server refuses calls as too busy."

// nextStep is what the agent does after a call that failed with err and no
// answer from the gateway. status is the HTTP status the answer carried,
// and notSent reports the service's mark that it refused the call before
// sending it. Only a 429, a marked refusal and a service the bridge could
// not reach prove the call did not run. A 503 without the mark, a 502, a
// 504 or no answer at all can follow a call strazad already ran, behind an
// ingress or the service's proxy, so the outcome is unknown then.
func nextStep(err error, status int, notSent bool) string {
	if notSent || errors.Is(err, localapi.ErrUnreachable) {
		return retryOnce
	}
	if status == http.StatusTooManyRequests {
		return busyRetry
	}
	return answerLost + " " + unknownOutcome
}

// reconcile brings the stdio server's tool set in line with the freshly listed
// catalog (add new, drop vanished, re-add on schema drift). A tool whose
// input schema is not a JSON object whose type is "object" is skipped, and
// dropped when it was mirrored before, because go-sdk Server.AddTool panics
// on it, which would end the bridge for every other tool. A change of the
// skipped tools is logged once.
func (p *mcpProxy) reconcile(tools []*mcp.Tool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.registered == nil {
		p.registered = map[string]string{}
	}
	seen := map[string]bool{}
	added := 0 // debug-trace count of tools (re)registered this pass
	var skipped []string
	for _, t := range tools {
		if s, ok := t.InputSchema.(map[string]any); !ok || s["type"] != "object" {
			skipped = append(skipped, strconv.Quote(t.Name))
			continue
		}
		seen[t.Name] = true
		name := t.Name
		tool := mirrorTool(t)
		digest, ok := toolDigest(tool)
		// Reconcile by CONTENT, not by name. A tool's schema can change under a
		// stable name (the gateway injects _straza_justification when a
		// mode:approve policy activates, or an upstream server revises its
		// schema mid-session), and a name-only skip would strand the harness
		// (and thus the model, and the approver reading the justification) on
		// the stale contract. AddTool REPLACES and self-emits
		// list_changed, so re-adding on a real change is safe; the digest
		// guards against needless churn when nothing changed.
		if ok && p.registered[name] == digest {
			continue
		}
		p.srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return p.callTool(ctx, name, req)
		})
		added++
		if ok {
			p.registered[name] = digest
		} else {
			p.registered[name] = digestUnhashable
		}
	}
	var gone []string
	for name := range p.registered {
		if !seen[name] {
			gone = append(gone, name)
			delete(p.registered, name)
		}
	}
	if len(gone) > 0 {
		p.srv.RemoveTools(gone...)
	}
	if names := strings.Join(skipped, ", "); names != p.skipped {
		p.skipped = names
		if names != "" {
			p.note("tools", "skipped the tools "+names+" that the gateway listed, because the input schema of each is not a JSON object of type object, which MCP requires. "+
				"Every other tool works. The MCP server's author publishes an object schema for the tool's arguments")
		}
	}
	if p.tr.DebugOn() {
		p.tr.Debug("mcp.reconcile", slog.Int("added", added), slog.Int("removed", len(gone)))
	}
}

// callGateway sends one tools/call for name with args to the gateway and
// answers the agent with what came back: the gateway's result, the
// gateway's own JSON-RPC answer as it wrote it, or the bridge's sentence
// for a failure the gateway did not answer. A result that asks for input is
// answered with the refusal strazad gives it, because the stdio server would
// otherwise make the call again by itself. A call is sent once more only when
// it was not handed to the network or the gateway answered its 401 session
// state expired, and with its files when the gateway asks for them.
func (p *mcpProxy) callGateway(ctx context.Context, name string, args json.RawMessage) (*mcp.CallToolResult, error) {
	p.calls.Add(1)
	defer p.calls.Add(-1)
	// The journal's view of this call: the gateway's answer (status +
	// X-Request-Id) is observed by harnessTransport through this
	// Call, which the SDK threads into the HTTP request via ctx.
	start := time.Now()
	call := &trace.Call{}
	ctx = trace.WithCall(ctx, call)
	notSent := new(atomic.Bool)
	ctx = context.WithValue(ctx, notSentKey{}, notSent)
	sendCtx, kept := keepingRefusals(ctx) // the call's sends and its revival's dial
	sendCtx, posted := markingPosted(sendCtx)
	revived := false
	cs := p.session()
	if cs == nil {
		return nil, refusedUnsent(p.notConnected()) // never sent, so no revival
	}
	params := &mcp.CallToolParams{Name: name, Arguments: args}
	out, err := cs.CallTool(sendCtx, params)
	if err != nil && ctx.Err() == nil && stateExpired(err) {
		// The gateway answers this 401 before any upstream call runs, and the
		// session stays open, so the call goes once more on it. Only the
		// resend's own answer may word its outcome, which can be unknown,
		// never the first send's refusal.
		p.scheduleResync()
		kept.Store(nil)
		posted.Store(false)
		first := err
		out, err = cs.CallTool(sendCtx, params)
		keepStillRefused(kept, first, err)
	}
	// worded marks an error whose outcome the revival below already words.
	worded := false
	if sessionDeadErr(err, posted) {
		// The session is a corpse (idle eviction, pod restart, SSE
		// exhaustion). Revive so no failure is ever permanent, then
		// split on proof: only a request that provably did not run
		// may be replayed by plumbing.
		unsent := !posted.Load()
		fresh, rerr := p.revive(dialingFor(sendCtx, name, unsent), cs)
		switch {
		case rerr != nil && unsent && ctx.Err() == nil &&
			(errors.As(rerr, new(*localapi.RefusalError)) || keptRefusal(kept, new(*localapi.RefusalError))):
			// The service or the gateway refused the new gateway session, so
			// the call did not run and the refusal's sentence below says why.
			err = rerr
		case rerr != nil && unsent && ctx.Err() == nil:
			// A call whose context ended gets the unknown outcome below,
			// because its own end can have ended the reconnect.
			err = refusedUnsent(fmt.Sprintf("%v; gateway reconnect also failed: %v. "+
				"The call did not run, because the gateway could not be reached. "+
				"Send it again once the gateway answers, and run `straza doctor` if it stays out of reach", err, rerr))
			worded = true
		case rerr != nil:
			// The call may have reached the gateway before the
			// session died, so its outcome is as unknown as below.
			err = fmt.Errorf("%v; gateway reconnect also failed: %v. %s %s", err, rerr, inFlightLost, unknownOutcome)
			worded = true
		case unsent:
			revived = true
			out, err = fresh.CallTool(sendCtx, params)
		default:
			// Indeterminate original failure: the lane is healed but
			// the call may have executed and is NOT replayed. The
			// agent decides about a re-call with full context.
			revived, worded = true, true
			err = fmt.Errorf("%v. %s Straza reconnected the session but did not send the call again. %s",
				err, inFlightLost, unknownOutcome)
		}
	}
	if out, err = p.files.send(sendCtx, out, err); err == nil {
		upstream := p.server
		if upstream == "" {
			upstream, _ = splitGatewayTool(mcpServerName, name)
		}
		if out, err = mcphold.FinishedCall(upstream, out); err != nil {
			err = &jsonrpc.Error{Code: gatewayCodeFailed, Message: "Straza: " + err.Error() + "."}
		}
	}
	p.journalCall(name, out, err, call, start, revived)
	p.noteRefused(err)
	if err != nil {
		// A DENY arrives as an isError result from the gateway and
		// passes through above. A JSON-RPC error the gateway answered
		// is its own sentence, which reaches the agent as written.
		if said := gatewayAnswered(err); said != nil {
			return nil, said
		}
		if own := fileRefusal(""); errors.As(err, &own) {
			return nil, refusedUnsent(own.Error())
		}
		// A refusal the service made before the send is its own sentence,
		// as for a revoked session, which reaches the agent as written, and
		// so is the gateway's, as for a disabled user (keptRefusal).
		var refused *localapi.RefusalError
		if errors.As(err, &refused) || !worded && keptRefusal(kept, &refused) {
			return nil, refusedUnsent(denyLine(refused.Msg))
		}
		// What is left is infrastructure: fail closed with an
		// actionable reason. A replay's failure gets the same rule as
		// a first send's, by the replay's answer, because a send that
		// never left the bridge reaches neither the service nor the mark.
		if !worded {
			status, _ := call.Get()
			err = fmt.Errorf("%w. %s", err, nextStep(err, status, notSent.Load()))
			if notSent.Load() {
				err = refusedUnsent(err.Error()) // the service's refusal, so the call did not run
			}
		}
		err = fmt.Errorf("Straza: gateway call failed: %w", err) //nolint:staticcheck // ST1005: deliberate brand prefix; this text reaches the agent as the tool-failure reason
		if !errors.As(err, new(*jsonrpc.Error)) {
			// The harness gets an error without a code as code 0, where go-sdk
			// would write -32603.
			err = &jsonrpc.Error{Message: err.Error()}
		}
		return nil, err
	}
	if p.relist.Swap(false) || p.missed.behind() {
		p.scheduleResync() // the first call that succeeds after a refusal or an idle time
	}
	return out, nil
}
