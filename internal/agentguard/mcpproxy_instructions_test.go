package agentguard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The instructions of the gateway's initialize answer reach the harness
// through both bridge forms, and nothing else of the initialize answer moves.

// combinedGateway is a fake combined /mcp whose initialize answer comes from
// the server up returns when a session starts, so a test can change the
// instructions a later dial reads.
func combinedGateway(t *testing.T, up func() *mcp.Server) *fakeGateway {
	t.Helper()
	g := &fakeGateway{token: "ses-token-1", mcpSrv: up()}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkin", g.handleCheckin)
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up() }, nil))
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

// withInstructions is the upstream of the view tests whose initialize answer
// carries text as its instructions.
func withInstructions(text string) *mcp.Server {
	return viewsUpstream(&mcp.ServerOptions{Instructions: text})
}

// harnessInitialize runs the real bridge for server, connects a harness over
// pipes and answers the members of the initialize result the harness got, as
// the bytes on the wire.
func harnessInitialize(t *testing.T, server string) map[string]json.RawMessage {
	t.Helper()
	h2pR, h2pW := io.Pipe()
	p2hR, p2hW := io.Pipe()
	var wire lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runMCPProxy(ctx, "claude-code", server, &mcp.IOTransport{Reader: h2pR, Writer: &teeWriteCloser{w: p2hW, tee: &wire}})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: p2hR, Writer: h2pW}, nil)
	if err != nil {
		t.Fatalf("harness connect: %v", err)
	}
	_ = cs.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("runMCPProxy did not return after the harness hung up")
	}
	for _, line := range strings.Split(wire.String(), "\n") {
		var frame struct {
			Result map[string]json.RawMessage `json:"result"`
		}
		if json.Unmarshal([]byte(line), &frame) == nil && frame.Result["protocolVersion"] != nil {
			return frame.Result
		}
	}
	t.Fatalf("no initialize answer on the wire: %q", wire.String())
	return nil
}

func TestMCPProxyPassesInstructions(t *testing.T) {
	// The capabilities each bridge form advertised before it passed on
	// instructions, byte for byte.
	const (
		combinedCaps = `{"logging":{},"tools":{"listChanged":true}}`
		serverCaps   = `{"extensions":{"io.modelcontextprotocol/ui":{}},"logging":{},"resources":{"listChanged":true},"tools":{"listChanged":true}}`
	)
	lines := "The MCP server demo sends these instructions for its tools, whose names start with demo__:\n" +
		"Call skill_list first. Ünïcode \"quoted\" <b>stays</b>.\n\n"
	for _, tc := range []struct {
		name, server, text, caps string
	}{
		{"combined, a text", "", "Call skill_list first.", combinedCaps},
		{"combined, no text", "", "", combinedCaps},
		{"combined, a text of several lines as sent", "", lines, combinedCaps},
		{"one server, a text", "demo", "Call skill_list first.", serverCaps},
		{"one server, no text", "demo", "", serverCaps},
		{"one server, a text of several lines as sent", "demo", lines, serverCaps},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := withInstructions(tc.text)
			var g *fakeGateway
			if tc.server == "" {
				g = combinedGateway(t, func() *mcp.Server { return up })
			} else {
				g = newViewsGateway(t, tc.server, up, nil).fakeGateway
			}
			proxyTestStore(t, g)
			result := harnessInitialize(t, tc.server)

			raw, sent := result["instructions"]
			switch {
			case tc.text == "" && sent:
				t.Errorf("initialize carries instructions %s, want no member", raw)
			case tc.text != "":
				var got string
				if err := json.Unmarshal(raw, &got); err != nil || got != tc.text {
					t.Errorf("instructions = %q (%v), want %q", got, err, tc.text)
				}
			}
			if got := string(result["capabilities"]); got != tc.caps {
				t.Errorf("capabilities = %s, want %s", got, tc.caps)
			}
		})
	}
}

// instructionsChanged is the line a redial logs when the gateway's
// instructions differ from those the harness got at initialize.
const instructionsChanged = "the gateway's instructions changed since this chat app started. " +
	"The chat app keeps the old instructions, because MCP has no notice for changed instructions. " +
	"Restart the chat app to give it the new ones"

// TestMCPProxyRedialKeepsInstructions pins that the stdio server keeps the
// text the harness got at initialize across a redial, and that a redial
// whose session carries another text logs one line.
func TestMCPProxyRedialKeepsInstructions(t *testing.T) {
	const skill, repo = "Call skill_list first.", "Call repo_list first."
	for _, tc := range []struct {
		name, boot, redial string
		logged             bool
	}{
		{"the same text logs nothing", skill, skill, false},
		{"a changed text logs one line", skill, repo, true},
		{"a removed text logs one line", skill, "", true},
		{"a new text logs one line", "", repo, true},
		{"no text either time logs nothing", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cur atomic.Pointer[mcp.Server]
			cur.Store(withInstructions(tc.boot))
			g := combinedGateway(t, cur.Load)
			ctx, p, harness := buildProxy(t, g, proxyTestStore(t, g))
			p.jitterMax = 0 // revive arms a scheduled resync; fire it immediately
			var mu sync.Mutex
			var logged []string
			p.logf = func(event, msg string, _ bool) {
				mu.Lock()
				defer mu.Unlock()
				if event == "instructions" {
					logged = append(logged, msg)
				}
			}
			if got := harness.InitializeResult().Instructions; got != tc.boot {
				t.Fatalf("instructions at boot = %q, want %q", got, tc.boot)
			}

			cur.Store(withInstructions(tc.redial))
			dead := p.session()
			_ = dead.Close()
			p.resync(ctx)
			if fresh := p.session(); fresh == dead || fresh.InitializeResult().Instructions != tc.redial {
				t.Fatalf("precondition: the resync must redial a session carrying %q", tc.redial)
			}

			// A harness that initializes after the redial still gets the
			// text of the boot session.
			p.mu.Lock()
			srv := p.srv
			p.mu.Unlock()
			ct, st := mcp.NewInMemoryTransports()
			if _, err := srv.Connect(ctx, st, nil); err != nil {
				t.Fatal(err)
			}
			late, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = late.Close() }()
			if got := late.InitializeResult().Instructions; got != tc.boot {
				t.Errorf("instructions after the redial = %q, want the boot text %q", got, tc.boot)
			}

			mu.Lock()
			defer mu.Unlock()
			var want []string
			if tc.logged {
				want = []string{instructionsChanged}
			}
			if !slices.Equal(logged, want) {
				t.Errorf("logged %q, want %q", logged, want)
			}
		})
	}
}

// TestMCPProxyListChangedBeforeServer pins that a list_changed arriving
// between the boot dial and the stdio server's creation does no harm: it arms
// no resync while there is no server, a burst racing the creation is safe
// under -race, and the boot resync that follows mirrors the catalog.
func TestMCPProxyListChangedBeforeServer(t *testing.T) {
	g := newFakeGateway(t)
	proxyTestStore(t, g)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newMCPProxy(nil)
	p.ctx = ctx
	p.jitterMax = 0
	p.dial = newGatewayDialer(p, bridgeHTTPClient(NewServiceClient(), "claude-code"), gatewayEndpoint(""))
	cs, err := p.dial(ctx)
	if err != nil {
		t.Fatalf("connect gateway: %v", err)
	}
	defer func() { _ = cs.Close() }()

	p.scheduleResync() // what the client's list_changed handler calls
	p.mu.Lock()
	armed := p.resyncPending
	p.mu.Unlock()
	if armed {
		t.Fatal("a list_changed before the stdio server exists armed a resync")
	}

	burst := make(chan struct{})
	go func() {
		defer close(burst)
		for range 200 {
			p.scheduleResync()
		}
	}()
	srv := p.serve(cs)
	p.resync(ctx)
	<-burst
	p.stopResyncs()

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	harness, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = harness.Close() }()
	if tools, err := harness.ListTools(ctx, nil); err != nil || len(tools.Tools) != 1 {
		t.Errorf("tools after boot = %+v, %v, want the gateway's one tool", tools, err)
	}
}
