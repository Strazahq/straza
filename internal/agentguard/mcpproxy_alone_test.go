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
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// A request of an open gateway session that the gateway refuses fails alone:
// the calls that wait beside it get their answers, and the session stays
// open. These tests hold one call at the gateway while another request of
// the same session is refused.

const (
	// tokenRejected, userRevoked and overLimit are sentences of strazad.
	tokenRejected = "session token rejected"
	userRevoked   = "Straza: this device or user has been revoked. Contact your administrator"
	overLimit     = "Straza: this request is larger than the gateway takes"
	// secondTool is a tool outside the bridge's mirror, so a call to it still
	// reaches the gateway.
	secondTool = "everything__second"
	// aloneUnknown ends the text of a call whose outcome the bridge cannot
	// tell.
	aloneUnknown = ". The gateway's answer to this call did not arrive. The call may or may not have run. " +
		"Check whether its effect happened, or ask the user, before you send the call again"
)

// windowGateway is a newCallGateway that holds the first call of
// everything__echo before any header of its answer, until release, and then
// runs it. It answers the n-th call of secondTool with answers[n-1], and
// every later one with the result "second ran".
type windowGateway struct {
	*fakeGateway
	received func() []string
	held     chan struct{} // closed once the held call arrived
	free     chan struct{}
	once     sync.Once
}

func newWindowGateway(t *testing.T, answers []scriptedAnswer) *windowGateway {
	t.Helper()
	w := &windowGateway{held: make(chan struct{}), free: make(chan struct{})}
	var echoes, seconds atomic.Int64
	w.fakeGateway, w.received = newCallGateway(t, func(rw http.ResponseWriter, id json.RawMessage, name string) bool {
		if name != secondTool {
			if echoes.Add(1) == 1 {
				close(w.held)
				<-w.free
			}
			return false
		}
		if n := seconds.Add(1); n <= int64(len(answers)) {
			answers[n-1](rw, nil)
			return true
		}
		writeRPC(rw, id, map[string]any{"result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": "second ran"}}}})
		return true
	})
	t.Cleanup(w.release)
	return w
}

func (w *windowGateway) release() { w.once.Do(func() { close(w.free) }) }

// count returns how often the gateway received a call of tool.
func (w *windowGateway) count(tool string) int {
	n := 0
	for _, name := range w.received() {
		if name == tool {
			n++
		}
	}
	return n
}

// callOutcome is what the harness got for one call.
type callOutcome struct {
	text string
	err  error
}

// holdFirst sends the call that the gateway holds and returns once the
// gateway received it. The channel gets the call's outcome.
func (w *windowGateway) holdFirst(t *testing.T, ctx context.Context, harness *mcp.ClientSession) <-chan callOutcome {
	t.Helper()
	first := make(chan callOutcome, 1)
	go func() {
		text, err := echoCall(ctx, harness, "one")
		first <- callOutcome{text, err}
	}()
	select {
	case <-w.held:
	case <-time.After(10 * time.Second):
		t.Fatal("the gateway never received the first call")
	}
	return first
}

// outcome waits for the held call's outcome.
func outcome(t *testing.T, first <-chan callOutcome) callOutcome {
	t.Helper()
	select {
	case out := <-first:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("the first call got no answer")
		return callOutcome{}
	}
}

// secondCall calls secondTool.
func secondCall(ctx context.Context, harness *mcp.ClientSession) (string, error) {
	out, err := harness.CallTool(ctx, &mcp.CallToolParams{Name: secondTool, Arguments: map[string]any{"text": "two"}})
	if err != nil {
		return "", err
	}
	return out.Content[0].(*mcp.TextContent).Text, nil
}

// checkReads checks the error the agent reads: its code, and want as the
// whole message, or as the end of the bridge's own text when own is set.
func checkReads(t *testing.T, err error, code int64, want string, own bool) {
	t.Helper()
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("the bridge must answer with a JSON-RPC error, got: %v", err)
	}
	msg := rpcErr.Message
	matches := msg == want
	if own {
		matches = strings.HasPrefix(msg, "Straza: gateway call failed: ") && strings.HasSuffix(msg, want)
	}
	if rpcErr.Code != code || !matches {
		t.Errorf("the agent reads code %d:\n%s\nwant code %d and (the end of the bridge's own text: %v):\n%s", rpcErr.Code, msg, code, own, want)
	}
}

// methodScript answers chosen JSON-RPC methods in the service in place of
// the gateway and counts every request of each method.
type methodScript struct {
	mu      sync.Mutex
	answers map[string][]scriptedAnswer
	seen    map[string]int
}

// scriptMethods puts a methodScript in front of svc's MCP route. It passes
// every request on until set gives a method answers.
func scriptMethods(svc *fakeService) *methodScript {
	s := &methodScript{answers: map[string][]scriptedAnswer{}, seen: map[string]int{}}
	inner := svc.mcp
	svc.mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var req rpcRequest
			_ = json.Unmarshal(body, &req)
			if a := s.next(req.Method); a != nil {
				a(w, r)
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
	return s
}

// next counts one request of method and returns its answer, nil to pass it on.
func (s *methodScript) next(method string) scriptedAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[method]++
	if n := s.seen[method]; n <= len(s.answers[method]) {
		return s.answers[method][n-1]
	}
	return nil
}

// set restarts the count of method and answers its next requests with
// answers, one each.
func (s *methodScript) set(method string, answers ...scriptedAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[method], s.seen[method] = answers, 0
}

func (s *methodScript) count(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[method]
}

// TestMCPProxyRefusedCallFailsAlone pins that a call the gateway refuses
// with 401, 403, 408, 413 or a proxy's own status leaves the call beside it alone: that one gets
// its real result, is sent once, and the session stays open with no new
// dial. Only the 401 session state expired is sent again, once and on the
// same session. A 404 and a 400 still end the session, because the gateway
// may no longer know it, and the next call dials a new one.
func TestMCPProxyRefusedCallFailsAlone(t *testing.T) {
	refused := func(status int, sentence string) scriptedAnswer { return gatewayRefusal(status, sentence, false) }
	expired := refused(http.StatusUnauthorized, SessionStateExpired)
	page := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<html>403 Forbidden</html>")
	}
	for _, row := range []struct {
		name    string
		answers []scriptedAnswer // the gateway's answers to the second call, then it runs it
		want    string           // what the agent reads on the second call, empty when it succeeds
		own     bool             // want ends the bridge's own text
		code    int64            // the second call's error code, -32005 when 0
		sent    int              // how often the gateway received the second call
		// ends marks an answer that ends the session, so the first call's
		// answer is lost and the next call dials a new session.
		ends bool
	}{
		{name: "401 token rejected", answers: []scriptedAnswer{refused(http.StatusUnauthorized, tokenRejected)},
			want: "Straza: " + tokenRejected, sent: 1},
		{name: "401 without a sentence", answers: []scriptedAnswer{refused(http.StatusUnauthorized, "")},
			want: "Unauthorized" + aloneUnknown, own: true, sent: 1},
		{name: "401 state expired", answers: []scriptedAnswer{expired}, sent: 2},
		{name: "401 state expired twice", answers: []scriptedAnswer{expired, expired}, want: SessionStateExpired, sent: 2},
		{name: "401 state expired, then a 403", answers: []scriptedAnswer{expired, refused(http.StatusForbidden, userRevoked)},
			want: userRevoked, sent: 2},
		{name: "401 state expired, then a 403 without a sentence", answers: []scriptedAnswer{expired, refused(http.StatusForbidden, "")},
			want: "Forbidden" + aloneUnknown, own: true, sent: 2},
		{name: "403 with a sentence", answers: []scriptedAnswer{refused(http.StatusForbidden, userRevoked)}, want: userRevoked, sent: 1},
		{name: "403 without a sentence", answers: []scriptedAnswer{refused(http.StatusForbidden, "")},
			want: "Forbidden" + aloneUnknown, own: true, sent: 1},
		{name: "403 whose body is no refusal", answers: []scriptedAnswer{page},
			want: "Forbidden" + aloneUnknown, own: true, sent: 1},
		{name: "403 whose sentence is go-sdk's text for a closed session",
			answers: []scriptedAnswer{refused(http.StatusForbidden, "client is closing")}, want: "Straza: client is closing", sent: 1},
		{name: "413 with a sentence", answers: []scriptedAnswer{refused(http.StatusRequestEntityTooLarge, overLimit)}, want: overLimit, sent: 1},
		{name: "413 without a sentence", answers: []scriptedAnswer{refused(http.StatusRequestEntityTooLarge, "")},
			want: "Request Entity Too Large" + aloneUnknown, own: true, sent: 1},
		{name: "408", answers: []scriptedAnswer{refused(http.StatusRequestTimeout, "")},
			want: "Request Timeout" + aloneUnknown, own: true, sent: 1},
		{name: "499 of a proxy", answers: []scriptedAnswer{refused(499, "")}, want: "HTTP 499" + aloneUnknown, own: true, sent: 1},
		{name: "524 of a proxy", answers: []scriptedAnswer{refused(524, "")}, want: "HTTP 524" + aloneUnknown, own: true, sent: 1},
		{name: "404 ends the session", answers: []scriptedAnswer{refused(http.StatusNotFound, "")},
			want: "session not found" + aloneUnknown, own: true, sent: 1, ends: true},
		{name: "400 ends the session", answers: []scriptedAnswer{refused(http.StatusBadRequest, "")},
			want: "Bad Request" + aloneUnknown, own: true, sent: 1, ends: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			g := newWindowGateway(t, row.answers)
			ctx, p, harness := buildProxy(t, g.fakeGateway, proxyTestStore(t, g.fakeGateway))
			p.jitterMax = 0
			dials := countDials(p)
			open := p.session()
			first := g.holdFirst(t, ctx, harness)
			defer g.release()

			text, err := secondCall(ctx, harness)
			switch {
			case row.want == "" && (err != nil || text != "second ran"):
				t.Errorf("the second call = %q, %v, want the gateway's result", text, err)
			case row.want != "":
				code := row.code
				if code == 0 && !row.ends {
					code = sdkCodeRejected
				}
				checkReads(t, err, code, row.want, row.own)
			}

			g.release()
			out := outcome(t, first)
			switch {
			case row.ends:
				// The gateway ran the held call, and go-sdk dropped its answer.
				checkReads(t, out.err, 0, aloneUnknown, true)
			case out.err != nil || out.text != "gateway: one":
				t.Errorf("the first call = %q, %v, want its real result", out.text, out.err)
			}
			if n := g.count("everything__echo"); n != 1 {
				t.Errorf("the gateway received the first call %d times, want exactly once", n)
			}
			if n := g.count(secondTool); n != row.sent {
				t.Errorf("the gateway received the second call %d times, want %d", n, row.sent)
			}

			if text, err := echoCall(ctx, harness, "next"); err != nil || text != "gateway: next" {
				t.Errorf("the next call = %q, %v, want the gateway's result", text, err)
			}
			want := int64(0)
			if row.ends {
				want = 1
			}
			if n := dials.Load(); n != want {
				t.Errorf("new gateway sessions dialed = %d, want %d", n, want)
			}
			if same := p.session() == open; same == row.ends {
				t.Errorf("the bridge kept its gateway session: %v, want %v", same, !row.ends)
			}
		})
	}
}

// TestMCPProxyRefusedRequestBesideCall pins the same for the bridge's other
// requests on the session: a refused tools/list, and the refused cancel
// notice of another call, leave the held call and the session alone.
func TestMCPProxyRefusedRequestBesideCall(t *testing.T) {
	const cancelled = "notifications/cancelled"
	for _, row := range []struct {
		name, method string
		status       int
		sentence     string
		refused      int // how often the request is refused
	}{
		{name: "a list refused with 401", method: "tools/list", status: http.StatusUnauthorized, sentence: tokenRejected, refused: resyncListAttempts},
		{name: "a list refused with 401 state expired once", method: "tools/list", status: http.StatusUnauthorized, sentence: SessionStateExpired, refused: 1},
		{name: "a list refused with 403", method: "tools/list", status: http.StatusForbidden, sentence: userRevoked, refused: resyncListAttempts},
		{name: "a list refused with 403 and no sentence", method: "tools/list", status: http.StatusForbidden, refused: resyncListAttempts},
		{name: "a cancel notice refused with 401", method: cancelled, status: http.StatusUnauthorized, sentence: tokenRejected, refused: 1},
		{name: "a cancel notice refused with 401 state expired", method: cancelled, status: http.StatusUnauthorized, sentence: SessionStateExpired, refused: 1},
		{name: "a cancel notice refused with 403", method: cancelled, status: http.StatusForbidden, sentence: userRevoked, refused: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			arrived, end := make(chan struct{}), make(chan struct{})
			g := newWindowGateway(t, []scriptedAnswer{func(w http.ResponseWriter, _ *http.Request) {
				close(arrived)
				<-end // the call the test cancels gets no answer until the test ends
			}})
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(end) }) })
			svc := proxyService(t, g.fakeGateway)
			script := scriptMethods(svc)
			ctx, p, harness := buildProxy(t, g.fakeGateway, svc.store(t))
			p.jitterMax, p.retryPause = 0, 0
			dials := countDials(p)
			first := g.holdFirst(t, ctx, harness)
			defer g.release()

			answers := make([]scriptedAnswer, row.refused)
			for i := range answers {
				answers[i] = gatewayRefusal(row.status, row.sentence, false)
			}
			script.set(row.method, answers...)
			wantSeen := row.refused
			if row.method == "tools/list" {
				p.resync(ctx)
				wantSeen = min(row.refused+1, resyncListAttempts)
				if !p.mirrored("everything__echo") {
					t.Error("a refused listing must leave the mirror as it is")
				}
			} else {
				cctx, cancel := context.WithCancel(ctx)
				go func() { <-arrived; cancel() }()
				if _, err := secondCall(cctx, harness); !errors.Is(err, context.Canceled) {
					t.Fatalf("the cancelled call must end with its cancel, got: %v", err)
				}
				// The bridge tells the gateway of the cancel in its own time.
				for deadline := time.Now().Add(10 * time.Second); script.count(cancelled) == 0; time.Sleep(time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("the bridge sent no cancel notice")
					}
				}
			}

			g.release()
			if out := outcome(t, first); out.err != nil || out.text != "gateway: one" {
				t.Errorf("the first call = %q, %v, want its real result", out.text, out.err)
			}
			if text, err := echoCall(ctx, harness, "next"); err != nil || text != "gateway: next" {
				t.Errorf("the next call = %q, %v, want the gateway's result", text, err)
			}
			if n := g.count("everything__echo"); n != 2 {
				t.Errorf("the gateway received %d echo calls, want the first and the next once each", n)
			}
			if row.method == cancelled {
				if n := g.count(secondTool); n != 1 {
					t.Errorf("the gateway received the cancelled call %d times, want once", n)
				}
				if n := script.count(row.method); n != wantSeen {
					t.Errorf("%s requests = %d, want %d", row.method, n, wantSeen)
				}
			} else if n := script.count(row.method); n < wantSeen {
				// A refused walk also arms one more listing, which
				// TestMCPProxyRelistsAfterRefusal counts.
				t.Errorf("%s requests = %d, want at least %d", row.method, n, wantSeen)
			}
			if n := dials.Load(); n != 0 {
				t.Errorf("new gateway sessions dialed = %d, want none", n)
			}
		})
	}
}

// TestMCPProxyResendMeetsDeadSession pins the call that got the 401 session
// state expired and whose session closes before it is sent again. Neither
// send ran, so the call goes once to the new session, and when no new
// session can be dialed the agent reads that the call did not run.
func TestMCPProxyResendMeetsDeadSession(t *testing.T) {
	for _, row := range []struct {
		name      string
		dialFails bool
		want      string // the end of the error's text, empty when the call succeeds
		sent      int
	}{
		{name: "the new session takes the call", sent: 2},
		{name: "no new session can be dialed", dialFails: true, sent: 1,
			want: ". The call did not run, because the gateway could not be reached. " +
				"Send it again once the gateway answers, and run `straza doctor` if it stays out of reach"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var p *mcpProxy
			g := newWindowGateway(t, []scriptedAnswer{func(w http.ResponseWriter, r *http.Request) {
				// The bridge arms a resync between the two sends, which needs
				// this lock, so it waits there until the test closed the session.
				p.mu.Lock()
				gatewayRefusal(http.StatusUnauthorized, SessionStateExpired, false)(w, r)
			}})
			var ctx context.Context
			var harness *mcp.ClientSession
			ctx, p, harness = buildProxy(t, g.fakeGateway, proxyTestStore(t, g.fakeGateway))
			p.jitterMax = 0
			// The armed resync meets the dead session too and may dial before
			// the call does, so a refused dial holds its backoff for the test.
			p.redialBase, p.redialCap = 30*time.Second, 30*time.Second
			if row.dialFails {
				p.dial = func(context.Context) (*mcp.ClientSession, error) { return nil, errors.New("dial refused (test)") }
			}
			dials := countDials(p)
			open := p.session()
			second := make(chan callOutcome, 1)
			go func() {
				text, err := secondCall(ctx, harness)
				second <- callOutcome{text, err}
			}()
			armed := false
			for deadline := time.Now().Add(10 * time.Second); !armed && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				armed = goroutineIn("(*mcpProxy).scheduleResync")
			}
			_ = open.Close()
			p.mu.Unlock()
			if !armed {
				t.Fatal("the bridge armed no resync after the 401 session state expired")
			}

			out := outcome(t, second)
			if row.want != "" {
				checkReads(t, out.err, sdkCodeRejected, row.want, true)
			} else if out.err != nil || out.text != "second ran" {
				t.Errorf("the call = %q, %v, want the gateway's result", out.text, out.err)
			}
			if n := g.count(secondTool); n != row.sent {
				t.Errorf("the gateway received the call %d times, want %d", n, row.sent)
			}
			if n := dials.Load(); n != 1 {
				t.Errorf("new gateway sessions dialed = %d, want 1", n)
			}
		})
	}
}

// goroutineIn reports whether a goroutine is inside the function name.
func goroutineIn(name string) bool {
	buf := make([]byte, 1<<20)
	return strings.Contains(string(buf[:runtime.Stack(buf, true)]), name)
}

// TestMCPProxyRelistsAfterRefusal pins how often the bridge lists the
// catalog after a refusal. A 401 or a 403 can mean that the caller's access
// changed, so the first call that succeeds after one lists the catalog once
// more, also when it was a listing that the gateway refused. No other
// refusal does, and the service's own refusal never reached the gateway.
func TestMCPProxyRelistsAfterRefusal(t *testing.T) {
	alone := func(status int, sentence string) []scriptedAnswer {
		return []scriptedAnswer{gatewayRefusal(status, sentence, false)}
	}
	forbidden := gatewayRefusal(http.StatusForbidden, userRevoked, false)
	for _, row := range []struct {
		name    string
		method  string // what the gateway refuses, tools/call or tools/list
		answers []scriptedAnswer
		// afterRefusal, afterFirst and afterSecond count the listings that
		// the refused request, the next call and the one after it cause.
		afterRefusal, afterFirst, afterSecond int
	}{
		{name: "a call refused with 403", method: "tools/call", answers: alone(http.StatusForbidden, userRevoked), afterFirst: 1},
		{name: "a call refused with 403 and no sentence", method: "tools/call", answers: alone(http.StatusForbidden, ""), afterFirst: 1},
		{name: "a call refused with 401", method: "tools/call", answers: alone(http.StatusUnauthorized, tokenRejected), afterFirst: 1},
		{name: "a call sent again after a 401 state expired", method: "tools/call",
			answers: alone(http.StatusUnauthorized, SessionStateExpired), afterRefusal: 1},
		{name: "a call refused with 413", method: "tools/call", answers: alone(http.StatusRequestEntityTooLarge, "")},
		{name: "a call refused with 408", method: "tools/call", answers: alone(http.StatusRequestTimeout, "")},
		{name: "a call the service refused", method: "tools/call",
			answers: []scriptedAnswer{gatewayRefusal(http.StatusForbidden, userRevoked, true)}},
		{name: "a listing refused with 403", method: "tools/list",
			answers: []scriptedAnswer{forbidden, forbidden, forbidden}, afterRefusal: 3, afterFirst: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			g := newFakeGateway(t)
			svc := proxyService(t, g)
			script := scriptMethods(svc)
			ctx, p, harness := buildProxy(t, g, svc.store(t))
			p.jitterMax, p.retryPause = 0, 0
			dials := countDials(p)
			lists := func(step string, want int) {
				t.Helper()
				p.timers.Wait() // a listing the step armed
				if n := script.count("tools/list"); n != want {
					t.Errorf("listings after %s = %d, want %d", step, n, want)
				}
				script.set("tools/list")
			}
			script.set("tools/list")

			script.set(row.method, row.answers...)
			if row.method == "tools/list" {
				p.resync(ctx)
			} else {
				_, _ = echoCall(ctx, harness, "refused")
			}
			lists("the refused request", row.afterRefusal)
			for i, want := range []int{row.afterFirst, row.afterSecond} {
				if text, err := echoCall(ctx, harness, "next"); err != nil || text != "gateway: next" {
					t.Fatalf("call %d after the refusal = %q, %v", i+1, text, err)
				}
				lists([]string{"the first call that succeeds", "the call after it"}[i], want)
			}
			if n := dials.Load(); n != 0 {
				t.Errorf("new gateway sessions dialed = %d, want none", n)
			}
		})
	}
}

// TestMCPProxyRelistsAfterRefusedViewListing pins the same for the view
// listing of the one-server bridge.
func TestMCPProxyRelistsAfterRefusedViewListing(t *testing.T) {
	g := newViewsGateway(t, "demo", viewsUpstream(nil), nil)
	svc := proxyService(t, g.fakeGateway)
	script := scriptMethods(svc)
	ctx, p, harness := buildProxyFor(t, g.fakeGateway, svc.store(t), "demo")
	p.jitterMax, p.retryPause = 0, 0
	forbidden := gatewayRefusal(http.StatusForbidden, userRevoked, false)
	script.set("resources/list", forbidden, forbidden, forbidden)
	p.resync(ctx)
	if n := script.count("resources/list"); n != resyncListAttempts {
		t.Fatalf("resources/list requests = %d, want the %d refused ones", n, resyncListAttempts)
	}
	for _, step := range []string{"the first call after the refusal", "the call after it"} {
		if _, err := harness.CallTool(ctx, &mcp.CallToolParams{Name: "show"}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		p.timers.Wait()
		if n := script.count("resources/list"); n != resyncListAttempts+1 {
			t.Errorf("resources/list requests after %s = %d, want one more than the refused ones", step, n)
		}
	}
}

// TestMCPProxyListsAgainAfterStateExpired pins that a catalog walk whose
// request gets the 401 session state expired walks again on the same
// session, so the mirror takes what changed.
func TestMCPProxyListsAgainAfterStateExpired(t *testing.T) {
	expired := gatewayRefusal(http.StatusUnauthorized, SessionStateExpired, false)
	for _, method := range []string{"tools/list", "resources/list"} {
		t.Run(method, func(t *testing.T) {
			up := viewsUpstream(nil)
			g := newViewsGateway(t, "demo", up, nil)
			svc := proxyService(t, g.fakeGateway)
			script := scriptMethods(svc)
			ctx, p, harness := buildProxyFor(t, g.fakeGateway, svc.store(t), "demo")
			p.jitterMax, p.retryPause = 0, 0
			dials := countDials(p)
			addView(up, panelURI, "Panel")
			up.AddTool(&mcp.Tool{Name: "late", InputSchema: map[string]any{"type": "object"}},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{}, nil
				})
			p.timers.Wait() // the upstream's own list_changed

			script.set(method, expired)
			p.resync(ctx)
			if n := script.count(method); n < 2 {
				t.Errorf("%s requests = %d, want the refused one and one more", method, n)
			}
			res, err := harness.ListResources(ctx, nil)
			if err != nil || len(res.Resources) != 1 || !p.mirrored("late") {
				t.Errorf("mirror after the walk: late tool %v, views %+v, %v, want both", p.mirrored("late"), res, err)
			}
			if n := dials.Load(); n != 0 {
				t.Errorf("new gateway sessions dialed = %d, want none", n)
			}
		})
	}
}

// TestMCPProxyViewReadRefused pins a view read the gateway refuses with a
// 401. Only the 401 session state expired is read again, once and on the
// same session.
func TestMCPProxyViewReadRefused(t *testing.T) {
	expired := gatewayRefusal(http.StatusUnauthorized, SessionStateExpired, false)
	for _, row := range []struct {
		name    string
		answers []scriptedAnswer
		fails   bool
		reads   int
	}{
		{name: "state expired once", answers: []scriptedAnswer{expired}, reads: 2},
		{name: "state expired twice", answers: []scriptedAnswer{expired, expired}, fails: true, reads: 2},
		{name: "token rejected", answers: []scriptedAnswer{gatewayRefusal(http.StatusUnauthorized, tokenRejected, false)}, fails: true, reads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			up := viewsUpstream(nil)
			addView(up, panelURI, "Panel")
			g := newViewsGateway(t, "demo", up, nil)
			svc := proxyService(t, g.fakeGateway)
			script := scriptMethods(svc)
			ctx, p, harness := buildProxyFor(t, g.fakeGateway, svc.store(t), "demo")
			p.jitterMax = 0
			dials := countDials(p)
			script.set("resources/read", row.answers...)

			read, err := harness.ReadResource(ctx, &mcp.ReadResourceParams{URI: panelURI})
			if row.fails {
				var rpcErr *jsonrpc.Error
				if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInternalError ||
					!strings.HasPrefix(rpcErr.Message, "Straza: could not read the view ui://demo/panel through the gateway: ") ||
					!strings.HasSuffix(rpcErr.Message, "Unauthorized. Try again, and run `straza doctor` if it keeps failing") {
					t.Errorf("the read's error = %v, want the bridge's sentence with the status text", err)
				}
			} else if err != nil || len(read.Contents) != 1 || read.Contents[0].Text != panelHTML {
				t.Errorf("read = %+v, %v, want the view", read, err)
			}
			if n := script.count("resources/read"); n != row.reads {
				t.Errorf("the gateway received the read %d times, want %d", n, row.reads)
			}
			if n := dials.Load(); n != 0 {
				t.Errorf("new gateway sessions dialed = %d, want none", n)
			}
		})
	}
}

// TestMCPProxyStartExitsOnRefusedNotice pins the start whose initialize the
// gateway answered and whose notifications/initialized it refuses. The
// bridge exits after that one dial, as after a refused initialize.
func TestMCPProxyStartExitsOnRefusedNotice(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusRequestEntityTooLarge} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newStartService(t, gatewayFor(t, ""))
			script := scriptMethods(s.fakeService)
			refuse := gatewayRefusal(status, refusedStart, false)
			script.set("notifications/initialized", refuse, refuse, refuse)
			s.up(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, st := mcp.NewInMemoryTransports()
			err := runMCPProxy(ctx, "claude-code", "", st)
			if err == nil || !strings.HasPrefix(err.Error(), gatewayForm+`sending "notifications/initialized": `) ||
				!strings.HasSuffix(err.Error(), http.StatusText(status)) {
				t.Errorf("exit error = %v, want the refused notice with its status text", err)
			}
			if n := s.initTries.Load(); n != 1 {
				t.Errorf("dials = %d, want 1", n)
			}
		})
	}
}

// TestMCPProxyStartWaitsOnAProxysNotice pins the start whose initialize the
// gateway answered and whose notifications/initialized something in front of
// strazad answered with an error of its own. The bridge dials again and connects.
func TestMCPProxyStartWaitsOnAProxysNotice(t *testing.T) {
	s := newStartService(t, gatewayFor(t, ""))
	script := scriptMethods(s.fakeService)
	script.set("notifications/initialized", gatewayRefusal(524, "", false), gatewayRefusal(521, "", false))
	s.up(t)
	b := runBridge(t, "", defaultStartWait, nil)
	harness, _ := b.harnessSession(t)
	callShow(t, b.ctx, harness)
	if n := s.initTries.Load(); n != 3 {
		t.Errorf("dials = %d, want the two that failed and the one that connected", n)
	}
	if n := len(s.started()); n != 1 {
		t.Errorf("session starts the service answered = %d, want 1", n)
	}
}

// TestNotSentTransportRefusals pins which answers notSentTransport turns
// into an error of the one request, and which it hands to go-sdk. The error
// carries the status and the bounded sentence, its text is the status text
// alone, and the answer's body is closed.
func TestNotSentTransportRefusals(t *testing.T) {
	const passes = 0
	long := strings.Repeat("a", 5000)
	for _, row := range []struct {
		name     string
		method   string // POST when empty
		initial  bool   // the request is an initialize, without a protocol version
		status   int
		marked   bool
		body     string
		alone    int    // the status of the request's own error, passes for an answer go-sdk gets
		sentence string // the error's sentence
	}{
		{name: "401", status: 401, body: `{"error":"session token rejected"}`, alone: 401, sentence: tokenRejected},
		{name: "403", status: 403, body: `{"error":"no"}`, alone: 403, sentence: "no"},
		{name: "408", status: 408, alone: 408},
		{name: "413", status: 413, body: "<html></html>", alone: 413},
		{name: "499", status: 499, body: "Client Closed Request", alone: 499},
		{name: "524", status: 524, body: "<html></html>", alone: 524},
		{name: "a 524 to initialize", initial: true, status: 524, alone: 524},
		{name: "a 521 page to initialize", initial: true, status: 521, body: "<html></html>", alone: 521},
		{name: "a 521 to initialize with a sentence", initial: true, status: 521, body: `{"error":"down"}`, alone: 521, sentence: "down"},
		{name: "a 505 to initialize", initial: true, status: 505, alone: 505},
		{name: "a 499 to initialize", initial: true, status: 499, alone: passes},
		{name: "a 501 to initialize", initial: true, status: 501, alone: passes},
		{name: "a 502 to initialize", initial: true, status: 502, alone: passes},
		{name: "a 504 to initialize", initial: true, status: 504, alone: passes},
		{name: "a 521 to initialize with the service's mark", initial: true, status: 521, marked: true, alone: passes},
		{name: "505", status: 505, alone: passes},
		{name: "a sentence over the bound", status: 403, body: `{"error":"` + long + `"}`, alone: 403, sentence: boundSentence(long)},
		{name: "a body over 64 KiB", status: 403, body: `{"error":"` + strings.Repeat("a", 70<<10) + `"}`, alone: 403},
		{name: "400", status: 400, body: `{"error":"no"}`, alone: passes},
		{name: "404", status: 404, alone: passes},
		{name: "405", status: 405, alone: passes},
		{name: "409", status: 409, alone: passes},
		{name: "422", status: 422, alone: passes},
		{name: "429", status: 429, alone: passes},
		{name: "500", status: 500, alone: passes},
		{name: "503", status: 503, alone: passes},
		{name: "200", status: 200, alone: passes},
		{name: "a 401 to initialize", initial: true, status: 401, alone: passes},
		{name: "a 403 to initialize", initial: true, status: 403, body: `{"error":"no"}`, alone: passes},
		{name: "a 401 to the notice stream", method: http.MethodGet, status: 401, alone: passes},
		{name: "a 401 to the session close", method: http.MethodDelete, status: 401, alone: passes},
		{name: "the service's own 403 without a sentence", status: 403, marked: true, alone: passes},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := &closeCounter{Reader: strings.NewReader(row.body)}
			transport := notSentTransport{base: roundTrip(func(*http.Request) (*http.Response, error) {
				resp := &http.Response{StatusCode: row.status, Header: http.Header{}, Body: body}
				if row.marked {
					resp.Header.Set(localapi.HeaderNotSent, "1")
				}
				return resp, nil
			})}
			method := row.method
			if method == "" {
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, localapi.BaseURL+localapi.RouteMCP, nil)
			if !row.initial {
				req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
			}
			resp, err := transport.RoundTrip(req)
			if row.alone == passes {
				if err != nil || resp.StatusCode != row.status {
					t.Fatalf("answer = %+v, %v, want the %d as it came", resp, err, row.status)
				}
				if rest, _ := io.ReadAll(resp.Body); string(rest) != row.body {
					t.Errorf("go-sdk reads the body %q, want %q", rest, row.body)
				}
				return
			}
			var refused *requestRefused
			if resp != nil || !errors.As(err, &refused) {
				t.Fatalf("answer = %+v, %v, want an error of the one request", resp, err)
			}
			if refused.status != row.alone || refused.sentence != row.sentence || err.Error() != cmp.Or(http.StatusText(row.alone), fmt.Sprintf("HTTP %d", row.alone)) {
				t.Errorf("error = %d %q with the text %q, want %d %q with the status text or its number", refused.status, refused.sentence, err, row.alone, row.sentence)
			}
			if errors.As(err, new(*localapi.RefusalError)) {
				t.Error("the error is the service's refusal, which would say that the call did not run")
			}
			if body.closed.Load() == 0 {
				t.Error("the answer's body stays open")
			}
		})
	}
}

// roundTrip is an http.RoundTripper made of a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// closeCounter is a body that counts its closes.
type closeCounter struct {
	io.Reader
	closed atomic.Int64
}

func (c *closeCounter) Close() error { c.closed.Add(1); return nil }
