package manager

import "github.com/strazahq/straza/internal/redact"

// shown is s as the manager lets a client, a log reader or an audit record
// read it: every credential shape redact knows replaced by redact.Mark, and
// every address without its user information and with "?…" in place of its
// query (redact.URLs). A server's address may carry a password, a user name
// or a token in its query, and an upstream error quotes the address.
func shown(s string) string {
	return redact.URLs(redact.Redact(s))
}

// shownError is an error whose text is shown's form of the text of err,
// which it wraps, so errors.Is and errors.As still read err.
type shownError struct{ err error }

func (e *shownError) Error() string { return shown(e.err.Error()) }

func (e *shownError) Unwrap() error { return e.err }

// connectErrorMax is the most bytes of the error of a failed connect, ping or
// tool listing that Straza keeps. It is half a ring line, so a line that
// quotes the error keeps its own words.
const connectErrorMax = ringLineMax / 2

// shortError is an error whose text is that of err, which it wraps, as shown
// writes it and cut in the middle.
type shortError struct {
	text string
	err  error
}

func (e *shortError) Error() string { return e.text }

func (e *shortError) Unwrap() error { return e.err }

// shortErr answers err, wrapped as a shortError when its text is longer than
// connectErrorMax, as a server that sends a long JSON-RPC error makes it.
func shortErr(err error) error {
	if err == nil || len(err.Error()) <= connectErrorMax {
		return err
	}
	text, _ := redact.Middle(shown(err.Error()), connectErrorMax)
	return &shortError{text: text, err: err}
}

// shownErr answers err wrapped as a shownError, and nil for nil.
func shownErr(err error) error {
	if err == nil {
		return nil
	}
	return &shownError{err: err}
}
