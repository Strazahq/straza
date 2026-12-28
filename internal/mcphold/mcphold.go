// Package mcphold holds every MCP connection of Straza at one protocol
// revision. Connect makes each client of an MCP server and NewServer each
// server that answers a harness, and no other package makes one itself.
// The MCP SDK would otherwise speak the newest revision it knows, and send a
// tool call again on its own when an answer asks for more input, so that one
// approval could run a call several times.
package mcphold

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Revision is the newest MCP revision Straza speaks. The next one, 2026-07-28,
// drops the opening handshake, the session and the ping, on which the pooled
// sessions, the health check and the single resend of a call rest.
const Revision = "2025-11-25"

// RevisionError is the error of a connection whose server answered with a
// newer revision than Revision. Answered is that revision, one the SDK knows.
type RevisionError struct{ Answered string }

func (e *RevisionError) Error() string {
	return fmt.Sprintf("the server answered with the MCP revision %s, which Straza does not speak yet. "+
		"An administrator sets the server to speak %s as well, or installs a version of it that does", e.Answered, Revision)
}

// Connect makes an MCP client with the options opts, nil for none, and
// connects it over t at Revision. The client sends each request once: an
// answer that asks for input comes back as the result, which FinishedCall and
// FinishedRead tell apart. A server may answer with an older revision, which
// is then spoken. One that answers with a newer one gets its session closed,
// and the error is a RevisionError.
func Connect(ctx context.Context, impl *mcp.Implementation, opts *mcp.ClientOptions, t mcp.Transport) (*mcp.ClientSession, error) {
	var held mcp.ClientOptions
	if opts != nil {
		held = *opts
	}
	held.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}
	s, err := mcp.NewClient(impl, &held).Connect(ctx, t, &mcp.ClientSessionOptions{ProtocolVersion: Revision})
	if err != nil {
		return nil, err
	}
	// The SDK takes any revision it knows for an answer, newer ones too.
	// Revisions are dates, so they order as text.
	if answered := s.InitializeResult().ProtocolVersion; answered > Revision {
		_ = s.Close()
		return nil, &RevisionError{Answered: answered}
	}
	return s, nil
}

// NewServer makes an MCP server with the options opts, nil for none, that
// speaks no newer revision than Revision, so a harness that offers one is
// answered with Revision. Every list and every read it answers says that it is
// for this one person and stale at once.
func NewServer(impl *mcp.Implementation, opts *mcp.ServerOptions) *mcp.Server {
	var held mcp.ServerOptions
	if opts != nil {
		held = *opts
	}
	held.SupportedProtocolVersions = slices.DeleteFunc(mcp.SupportedProtocolVersions(), func(v string) bool { return v > Revision })
	// The SDK writes these members at every revision, and public by default.
	held.SetCacheable = func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
		c.CacheScope, c.TTLMs = "private", 0
	}
	return mcp.NewServer(impl, &held)
}

// InputRequiredError is the error of a call that the MCP server Server
// answered with a request for more input instead of a result. The call is
// never sent again.
type InputRequiredError struct{ Server string }

func (e *InputRequiredError) Error() string {
	return fmt.Sprintf("the MCP server %s asked for more input instead of finishing the call. Straza does not pass such a request on, so the call is not finished. "+
		"The same call gets the same answer, so tell the user", e.Server)
}

// FinishedCall answers the result res of a call to the MCP server named server
// as Revision writes it, and an InputRequiredError when res asks for input
// instead of finishing the call. The members of a later revision, resultType
// and requestState, are left out, and a structured content of null is none.
// res stays as it is.
func FinishedCall(server string, res *mcp.CallToolResult) (*mcp.CallToolResult, error) {
	if res == nil {
		return nil, nil
	}
	if asksInput(res.NeedsInput(), res.InputRequests, res.RequestState, len(res.Content) > 0 || res.StructuredContent != nil) {
		return nil, &InputRequiredError{Server: server}
	}
	out := &mcp.CallToolResult{Meta: res.Meta, Content: res.Content, StructuredContent: res.StructuredContent, IsError: res.IsError}
	if raw, ok := out.StructuredContent.(json.RawMessage); ok && bytes.Equal(raw, []byte("null")) {
		out.StructuredContent = nil
	}
	return out, nil
}

// FinishedRead reports whether res is the result of a resource read, and not
// an answer that asks for input instead.
func FinishedRead(res *mcp.ReadResourceResult) bool {
	return !asksInput(res.NeedsInput(), res.InputRequests, res.RequestState, len(res.Contents) > 0)
}

// asksInput reports whether an answer asks for input: its result type says
// so, it lists requests, or it holds a state to come back with and nothing
// else. A state beside content is a member that Revision does not know.
func asksInput(says bool, requests mcp.InputRequestMap, state string, content bool) bool {
	return says || len(requests) > 0 || state != "" && !content
}
