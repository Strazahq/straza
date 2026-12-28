package server

import (
	"bytes"
	"io"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// approverSessionHeader carries the person's session token beside the device
// token, which keeps the Authorization header.
const approverSessionHeader = "Straza-Session"

// codeSessionRequired is the 401 code of a browser without a signed-in
// session of its person, and codeSessionOtherUser the 403 code of one with
// the session of somebody else. A client keeps its key on both.
const (
	codeSessionRequired  = "session_required"
	codeSessionOtherUser = "session_other_user"
)

// The sentences of the two refusals, and the reasons of their
// straza.audit.authn records.
const (
	sessionRequiredMsg     = "Sign in to Straza in this browser to see and answer approvals."
	sessionOtherUserMsg    = "This browser is set up for another user. Remove it under Devices, then set it up again."
	sessionRequiredReason  = "browser without a signed-in session"
	sessionOtherUserReason = "browser with another person's session"
)

// sessionRefusalMark is how long the record of a browser without its person
// stands for the next refusals of that device for the same reason.
const sessionRefusalMark = time.Hour

// browserSignedIn reports whether a request of dev on a route that shows or
// answers a request comes with its person: a phone always does, because it
// asks for the person itself, and any other device, one of a platform this
// build does not know included, only with a live session of the device's own
// user u in the Straza-Session header. The session is judged by
// sessionStanding, as on every other route, and it must be one that a person
// opened with a browser sign-in, so an agent's session of the same user never
// counts. A session token bound to a key is refused, because this header
// carries no proof of the key. It is judged once the whole body is there, so
// that a session which ends while the body of a decision is on its way
// decides nothing. A refusal is recorded (auditSessionRefusal) and answered
// here. A store outage answers 503 and writes no record.
func (a *App) browserSignedIn(w http.ResponseWriter, r *http.Request, dev store.ApproverDevice, u store.User, c authn.ApproverClaims) bool {
	if approval.IsPhone(dev) {
		return true
	}
	bufferBody(r)
	refuse := func(status int, code, msg, reason string) bool {
		a.auditSessionRefusal(r, c, code, authnFields{Via: approverTokenVia, User: u.Username,
			UserID: c.Subject, Device: c.Device, Reason: reason})
		apiErrorCode(w, status, code, msg)
		return false
	}
	required := func() bool {
		return refuse(http.StatusUnauthorized, codeSessionRequired, sessionRequiredMsg, sessionRequiredReason)
	}
	// Verify is called without verifySessionToken, which answers and records
	// a missing proof itself.
	claims, err := a.tokens.Verify(r.Header.Get(approverSessionHeader))
	if err != nil || claims.Session == "" || claims.CNF != "" {
		return required()
	}
	person, ses, no := a.sessionStanding(r.Context(), claims, claims.Harness)
	if no.err != nil && a.answerOutageCode(w, r, "approver session", no.err) {
		return false
	}
	if no.code != 0 || !personUser(person) || codingHarnessSession(ses.ID, ses.HarnessName) {
		return required()
	}
	if person.ID != dev.UserID {
		return refuse(http.StatusForbidden, codeSessionOtherUser, sessionOtherUserMsg, sessionOtherUserReason)
	}
	return true
}

// auditSessionRefusal writes the straza.audit.authn login failure f of a
// browser without its person, one for each device and reason in an hour on
// this replica. Only time clears the mark, because the same device is
// accepted between two refusals, on a push route or in another tab. It is
// set before the write, so refusals that arrive together write one record,
// and a failed write leaves the next refusal to write it.
func (a *App) auditSessionRefusal(r *http.Request, c authn.ApproverClaims, code string, f authnFields) {
	key := "session " + c.Device + " " + f.Reason
	if a.waitRefused.first(key, time.Now().Add(sessionRefusalMark)) && !a.writeApproverRefusal(r, c, code, f) {
		a.waitRefused.forget(key)
	}
}

// bufferBody reads the whole body of r and puts it back, under the bound of
// bodyCap and bodyReadTimeout. The handler that reads it next meets the error
// that ended the read, if one did, where it stood.
func bufferBody(r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	rest := io.Reader(bytes.NewReader(raw))
	if err != nil {
		rest = io.MultiReader(rest, failedRead{err})
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{rest, r.Body}
}

// failedRead is a reader that answers its error.
type failedRead struct{ err error }

func (f failedRead) Read([]byte) (int, error) { return 0, f.err }
