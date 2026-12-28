package manager

import "errors"

// serverFault wraps a refusal that a failure of this strazad caused, and
// not the caller or the server, and keeps the refusal's text.
type serverFault struct{ err error }

func (f *serverFault) Error() string { return f.err.Error() }
func (f *serverFault) Unwrap() error { return f.err }

// ServerFault reports whether err holds a refusal that a failure of this
// strazad caused, such as a credential row it cannot open, and not one the
// caller or the server can fix.
func ServerFault(err error) bool {
	return errors.As(err, new(*serverFault))
}

// ServerLeftError is the error of a call with files whose server closed the
// connection before it had the whole request, and without an answer. Err is
// what the network said, which can be Go's word for a write of Straza's own
// after the server had left.
type ServerLeftError struct {
	Server string
	Err    error
}

func (e *ServerLeftError) Error() string {
	return "the server of " + e.Server + " closed the connection before it had the whole request: " + e.Err.Error()
}

func (e *ServerLeftError) Unwrap() error { return e.Err }

// serverEnd wraps the error of a call that the server or the network to it
// ended, where no error type in it says so, and keeps the error's text.
type serverEnd struct{ err error }

func (e *serverEnd) Error() string { return e.err.Error() }
func (e *serverEnd) Unwrap() error { return e.err }

// ServerEnded reports whether err holds the end of a call that the server
// or the network to it caused and that only the runtime can tell, such as
// an HTTP status at the start of a remote server's session, a 404 to the
// call on a new session, a connect handshake that was not answered in time
// or a status outside 200 to 599 from a REST API.
func ServerEnded(err error) bool {
	return errors.As(err, new(*serverEnd))
}
