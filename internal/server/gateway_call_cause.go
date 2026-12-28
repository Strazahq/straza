package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/mcphold"
)

// certRefusal answers the certificate error in err with which the TLS
// handshake refused a server's certificate, such as one that chains to no
// authority Straza trusts, that is out of its validity window or that names
// another host, and nil when err holds none. net/http wraps each in
// tls.CertificateVerificationError.
func certRefusal(err error) error {
	unknown, invalid, host := x509.UnknownAuthorityError{}, x509.CertificateInvalidError{}, x509.HostnameError{}
	switch verify := (*tls.CertificateVerificationError)(nil); {
	case errors.As(err, &verify) && verify.Err != nil:
		return verify.Err
	case errors.As(err, &unknown):
		return unknown
	case errors.As(err, &invalid):
		return invalid
	case errors.As(err, &host):
		return host
	}
	return nil
}

// serverEnded reports, by the type of err and never by its text, whether
// the server or the network to it ended the call: a connection refused or
// not made, unless Straza's own address check refused the dial, a name that
// does not resolve, an end of the connection, a stream the server reset, a
// JSON-RPC error the server answered, or an end the runtime marked.
func serverEnded(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial" && !errors.Is(err, manager.ErrDialRefused) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, new(*net.DNSError)) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) ||
		errors.As(err, new(streamReset)) || manager.ServerAnswered(err) || manager.ServerEnded(err)
}

// streamReset is an HTTP/2 stream error. net/http does not export its own
// type of it, whose As method fills any struct with these three fields.
type streamReset struct {
	StreamID uint32
	Code     uint32
	Cause    error
}

// Error makes streamReset an error, as errors.As needs of its target.
func (e streamReset) Error() string {
	return fmt.Sprintf("stream error: stream ID %d; code %d", e.StreamID, e.Code)
}

// sentenceOf answers the text of err without a final period, for a message
// that ends the sentence itself.
func sentenceOf(err error) string { return strings.TrimSuffix(err.Error(), ".") }

// callOutcome answers the outcome and the errorClass of the outcome record
// of a call that answered res and err under callCtx. It makes the tests of
// callFailedMsg in their order, after a withheld reply, and then tells a
// server that is not running and a JSON-RPC error the server sent apart
// from any other failure. The errorClass is one word of a fixed list, never
// text of the server, and empty unless the outcome is error or unknown.
func callOutcome(callCtx context.Context, res *mcp.CallToolResult, err error) (string, string) {
	switch {
	case err == nil && res != nil && res.IsError:
		return "tool_error", ""
	case err == nil:
		return "ok", ""
	}
	if fault := (*uploadFault)(nil); errors.As(err, &fault) {
		return "error", fault.class
	}
	switch {
	case errors.Is(err, manager.ErrCredentialEcho):
		return "error", "reply_withheld"
	case errors.As(err, new(*manager.AnswerTooLargeError)):
		return "error", "answer_too_large"
	case errors.Is(err, manager.ErrAnswerNoMemory):
		return "error", "memory_full"
	case errors.Is(err, manager.ErrMayHaveRun):
		return "unknown", "no_answer"
	case errors.As(err, new(*manager.BusyError)):
		return "error", "busy"
	case errors.As(err, new(*manager.SecretChangedError)):
		return "error", "not_running"
	case errors.As(err, new(*mcphold.InputRequiredError)):
		return "error", "upstream_failed"
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		return "timeout", ""
	case callCtx.Err() != nil:
		return "unknown", "cancelled"
	}
	if refused := (*manager.RefusedError)(nil); errors.As(err, &refused) {
		switch refused.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return "error", "credential_rejected"
		case http.StatusTooManyRequests:
			return "error", "rate_limited"
		}
		return "error", "refused"
	}
	switch {
	case errors.Is(err, manager.ErrNotReady):
		return "error", "not_running"
	case manager.ServerAnswered(err):
		return "error", "rpc_error"
	}
	return "error", "upstream_failed"
}
