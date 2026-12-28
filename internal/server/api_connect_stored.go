package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// The answers of the routes that change a stored credential: a person's own
// sign-in or token, and the secret of a server or a role. A change has three
// ends. It did not land, or it landed and this process loaded it, or it
// landed and the load after it failed. The last one is a change like any
// other for the audit log and for the other replicas, so a route writes its
// record and its event before it answers.

const (
	// credentialNotLoaded is the answer to a change that landed and that
	// this process could not load. retryCredentialLoad keeps its promise.
	credentialNotLoaded = "The change was stored, but this Straza server could not load it, because its database did not answer. " +
		"Straza tries again on its own, and until then a call that needs the credential can be refused. Do not send it again."
	// codeStoredNotLoaded stands beside credentialNotLoaded. A client tells by
	// it a change that landed from any other 503 of the same route, such as a
	// sign-in that could not be checked, after which nothing was stored.
	codeStoredNotLoaded = "stored_not_loaded"
	// ownerNotActive refuses to store a person's own credential, formatted
	// with the person's username.
	ownerNotActive = "Straza did not store this, because the account of %s is not active any more."
	// secretLineBreak refuses a server's or a role's secret, or a listing
	// credential, that no request could carry.
	secretLineBreak = "the secret holds a line break or another character that an HTTP header cannot carry, so it was not stored. " +
		"Paste it again as one line, exactly as it was issued to you"
)

// connectionNotStored answers a change of owner's connection that did not
// land, and reports whether it did: 409 when owner's account is not active
// any more, else 500 with msg. A change that landed answers nothing here,
// whether or not this process loaded it.
func (a *App) connectionNotStored(w http.ResponseWriter, r *http.Request, err error, owner, msg string) bool {
	switch {
	case err == nil, errors.Is(err, secrets.ErrNotLoaded):
		return false
	case errors.Is(err, store.ErrOwnerNotActive):
		apiError(w, http.StatusConflict, fmt.Sprintf(ownerNotActive, owner))
	default:
		a.fail(w, r, http.StatusInternalServerError, msg, err)
	}
	return true
}

// answerStored answers a change of a stored credential that landed, after
// the route wrote its record and its event: code with body, or with no body
// for a 204, or 503 with codeStoredNotLoaded when err says that this process
// could not load it, which also arms the next load.
func (a *App) answerStored(w http.ResponseWriter, r *http.Request, err error, code int, body any) {
	if errors.Is(err, secrets.ErrNotLoaded) {
		a.retryCredentialLoad()
		a.failCode(w, r, http.StatusServiceUnavailable, codeStoredNotLoaded, credentialNotLoaded, err)
		return
	}
	if code == http.StatusNoContent {
		w.WriteHeader(code)
		return
	}
	writeJSON(w, code, body)
}

// grantChanged sends the other replicas the event that a person's row on the
// server named server changed, which makes them load the credentials again.
// The change has landed, and the load after it may have outlasted the
// request, so the event is written on afterCommit's context: a replica that
// misses it goes on answering the old row.
func (a *App) grantChanged(ctx context.Context, server string) {
	ctx, cancel := afterCommit(ctx)
	defer cancel()
	a.emitEventCtx(ctx, "straza.apps.updated", map[string]any{"change": "grant", "app": server})
}

// retryCredentialLoad arms the apply that loads the credentials into memory
// again, unless one is armed. The apply arms itself again while a load
// fails, with a growing delay, so one call is enough. It waits for
// a.configMu apart from the caller, because an apply can hold it for as
// long as the database takes to answer.
func (a *App) retryCredentialLoad() {
	go func() {
		a.configMu.Lock()
		defer a.configMu.Unlock()
		if a.applyRetry == nil {
			a.retryApply()
		}
	}()
}

// sentInRequest reports whether the secret of the server mf goes out in an
// HTTP request as it was stored: in a header, or as the client secret at the
// token address. A private key is only signed with, and a process reads its
// secret from an environment variable, and both may hold line breaks.
func sentInRequest(mf manager.Manifest) bool {
	c := mf.Straza.Credential
	switch {
	case c == nil:
		return false
	case c.Kind == manager.CredentialServiceToken:
		return !mf.ServiceToken().TakesKey()
	}
	return c.Inject != nil && c.Inject.As == manager.InjectHeader
}
