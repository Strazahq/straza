package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"

	"github.com/strazahq/straza/internal/manager"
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
