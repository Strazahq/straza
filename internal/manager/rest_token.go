package manager

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/tokengrant"
)

// The errors of a failed fetch of a server's own token and the lines the
// server's ring gets for them. An error is a clause, a period, a space and
// a tail, with the server for %s and the HTTP status for %d. It starts in
// lower case and ends with no period, because the gateway writes it inside
// its own sentence. A line names the token address as redact.URL writes it.
const (
	tokenCoded     = "the token address of %s refused the request for a token with HTTP %d and the code %s"
	tokenNoCode    = "the token address of %s answered HTTP %d and gave no token"
	tokenMoved     = "the token address of %s answered HTTP %d, a redirect, and Straza follows no redirect of a token address, so that the secret reaches only the address a person reviewed"
	tokenSlow      = "the token address of %s did not answer within 3 seconds"
	tokenUnreached = "Straza could not reach the token address of %s, or its answer broke off" // #nosec G101 -- a refusal sentence, not a credential
	tokenUntrusted = "Straza does not trust the certificate of the token address of %s"        // #nosec G101 -- a refusal sentence, not a credential
	tokenUnusable  = "the token address of %s answered with no token Straza can use: %s"

	tailAgain = "Try the call once more in a minute. If it fails again, tell the user"
	tailMoved = "Tell the user, so that an administrator puts the address it answers at into the document of %s"
	tailCert  = "Sending the call again will not help, so tell the user, who can ask an administrator to check that certificate"
	tailLogs  = "Tell the user, so that an administrator reads the cause with strazactl apps logs %s"

	lineCoded     = "The token address %s refused the request for a token with HTTP %d and the code %s. %s"
	lineNoCode    = "The token address %s answered HTTP %d and gave no token. %s"
	lineMoved     = "The token address %s answered HTTP %d, a redirect, which Straza does not follow. Put the address it answers at into tokenUrl of the server document."
	lineSlow      = "The token address %s did not answer within 3 seconds. Check that strazad can reach it."
	lineUnreached = "Straza could not reach the token address %s, or its answer broke off. Check that strazad can reach it."
	lineUntrusted = "Straza does not trust the certificate of the token address %s. Add the authority that signed it to the trust store strazad runs with."
	lineUnusable  = "The token address %s answered with no token Straza can use: %s. Check that tokenUrl in the server document is the provider's token endpoint."
)

// The error and the line of a stored private key that cannot be read or
// cannot sign, with the server for each %s, and the other errors of the
// credential step: a caller that left, a call in a key's pause, which takes
// the last error and the seconds left, and a runtime with no cache.
const (
	tokenKey     = `the private key stored for %s is not one Straza can read. Tell the user, so that an administrator stores an RSA private key in PEM form or Google's key file as it was downloaded: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s`
	lineKey      = `The private key stored for %s is not one Straza can read. Store an RSA private key in PEM form or Google's key file as it was downloaded: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s`
	tokenSign    = `Straza could not sign the token request of %s with the stored private key. Tell the user, so that an administrator stores the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s` // #nosec G101 -- a refusal sentence, not a credential
	lineSign     = `Straza could not sign the token request with the stored private key. Store the key again: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set %s`
	tokenLeft    = "the caller ended the call before the token address of %s answered"
	tokenPaused  = "%s. Straza asks the token address again in %s"                                                                                                                                    // #nosec G101 -- a refusal sentence, not a credential
	tokenNoCache = "%s gets its own token and its runtime holds no token cache, which is a fault in Straza. Tell the user, so that an administrator publishes the server again and reports the fault" // #nosec G101 -- a refusal sentence, not a credential
)

// The error and the line of a stored row that looks like a private key
// while the document asks for grant secret: the server's own row with the
// server for each %s, and a role's row with the server and the role, or the
// role, in the order the sentence names them.
const (
	tokenKeyAsSecret     = "Straza did not ask for the token of %s, because its stored secret is a private key and its document asks for a client secret. Tell the user, so that an administrator stores the client secret: strazactl apps secret set %s"                           // #nosec G101 -- a refusal sentence, not a credential
	lineKeyAsSecret      = "Straza did not ask for the token, because the stored secret is a private key and the document asks for a client secret. Store the client secret: strazactl apps secret set %s"                                                                          // #nosec G101 -- a log sentence, not a credential
	tokenRoleKeyAsSecret = "Straza did not ask for the token of %s, because the secret stored for the role %s is a private key and its document asks for a client secret. Tell the user, so that an administrator stores the client secret: strazactl apps secret set %s --role %s" // #nosec G101 -- a refusal sentence, not a credential
	lineRoleKeyAsSecret  = "Straza did not ask for the token, because the secret stored for the role %s is a private key and the document asks for a client secret. Store the client secret: strazactl apps secret set %s --role %s"                                                // #nosec G101 -- a log sentence, not a credential
)

// The advice of a line for an answer whose status says the provider failed
// or limits requests, and for an answer with no code.
const (
	adviceBusy   = "The provider failed or limits requests, so check whether it is up."
	adviceNoCode = "Check tokenUrl in the server document."
)

// tokenFaults says what is wrong with a token answer that holds no token
// Straza can use, for the error and the line.
var tokenFaults = map[tokengrant.Fault]string{
	tokengrant.TooLarge:   "the answer is larger than 64 KiB",
	tokengrant.NotJSON:    "the answer is not JSON",
	tokengrant.NoToken:    "the answer holds no access_token",
	tokengrant.NotBearer:  "the token_type is not Bearer",
	tokengrant.NoLifetime: "the answer holds no expires_in of 1 or more",
}

// faultUnsafe is the fault of a token a header cannot carry.
const faultUnsafe = "the token holds a character an HTTP header cannot carry"

// jwtBearer is the grant type of an RS256 assertion, RFC 7523.
const jwtBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer" // #nosec G101 -- the name of a grant type, not a credential

// restTokens is the token cache of a rest server whose credential kind is
// service_token: one token for each stored secret, keyed by the SHA-256 of
// the secret, got at the token address with the document's grant. A key
// fetches once for all its callers, renews in the background, pauses after
// a failed fetch and drops a token an API refused once it is PauseMax old.
// Each replica holds its own cache, and a new document starts an empty one.
type restTokens struct {
	// guard is the address check of the token address, under the server's
	// name, with the token transport.
	guard  dialGuard
	spec   ServiceTokenSpec
	client *http.Client
	ring   *Ring
	log    *slog.Logger
	now    func() time.Time

	mu        sync.Mutex
	entries   map[[32]byte]*tokenEntry
	lastSweep time.Time
	lastLine  string // the line the cache last wrote to the ring, "" after a good fetch
	// keyRows holds the rows whose refusal as a private key keyAsSecret has
	// written, by role and "" for the server's own row, until a good fetch.
	keyRows map[string]bool
}

// tokenEntry is the cache state of one stored secret. restTokens.mu guards
// it.
type tokenEntry struct {
	token    string
	got      time.Time // when the request of the token was sent
	expiry   time.Time
	flight   *tokenFlight // the one fetch in progress, or nil
	failures int          // consecutive failed fetches
	retryAt  time.Time    // no fetch before this time
	lastErr  error        // what a call in the pause reads
}

// tokenFlight is one fetch and its result, complete once done is closed.
type tokenFlight struct {
	done  chan struct{}
	token string
	err   error
}

// tokenRefusal is a failed fetch: text is the error the call reads, and
// line the line the server's ring gets. keyed marks the refusal of a row
// that looks like a private key, whose line keyAsSecret writes.
type tokenRefusal struct {
	text, line string
	keyed      bool
}

func (e *tokenRefusal) Error() string { return e.text }

// withServiceToken gives r what holds its own token under the grant st: a
// signer for self_signed and a token cache for the others, which log a
// stored key that cannot be read or sign, or that the grant secret would
// send as the password, to log at Error. The token transport dials through
// a second guard on the token address, with the HTTP/1.1 settings of the
// runtime's own transports, and its client follows no redirect. That guard
// takes the loopback allowance r holds now, so the manager sets it first,
// and Stop closes the guard's idle connections.
func (r *RestRuntime) withServiceToken(st ServiceTokenSpec, log *slog.Logger) {
	if st.SignsItself() {
		r.tokens = &restSigner{name: r.name, spec: st, ring: r.ring, log: log, now: time.Now}
		return
	}
	t := &restTokens{guard: dialGuard{AllowLoopback: r.AllowLoopback, name: r.name, url: st.TokenURL}, spec: st, ring: r.ring, log: log, now: time.Now, entries: map[[32]byte]*tokenEntry{}, keyRows: map[string]bool{}}
	tr := t.guard.newTransport()
	tr.Protocols, tr.ForceAttemptHTTP2 = r.transport.Protocols, false
	tr.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}
	t.guard.transport = tr
	t.client = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r.tokens = t
}

// token answers the token of the stored secret. A live token is served, and
// one renewal starts in the background when it has less than RenewWindow
// left and is PauseMax old. With no live token the call waits, on its own
// ctx, for the key's one fetch, which runs on a context of its own and
// serves every caller. A key in its pause answers the last error and the
// seconds left, and nothing is sent.
func (t *restTokens) token(ctx context.Context, stored string) (string, error) {
	k := sha256.Sum256([]byte(stored))
	t.mu.Lock()
	now := t.now()
	t.sweep(now)
	e := t.entries[k]
	if e == nil {
		e = &tokenEntry{}
		t.entries[k] = e
	}
	if e.token != "" && now.Before(e.expiry) {
		if e.expiry.Sub(now) < tokengrant.RenewWindow && now.Sub(e.got) >= tokengrant.PauseMax && e.flight == nil && !now.Before(e.retryAt) {
			t.start(e, stored)
		}
		token := e.token
		t.mu.Unlock()
		return token, nil
	}
	e.token = ""
	if e.flight == nil {
		if now.Before(e.retryAt) {
			err := pausedErr(e.lastErr, e.retryAt.Sub(now))
			t.mu.Unlock()
			return "", err
		}
		t.start(e, stored)
	}
	f := e.flight
	t.mu.Unlock()

	select {
	case <-f.done:
		return f.token, f.err
	case <-ctx.Done():
		return "", fmt.Errorf(tokenLeft, t.guard.name)
	}
}

// start begins the one fetch of e and returns at once. The caller holds
// t.mu. A failed fetch pauses the key and writes its line to the ring.
func (t *restTokens) start(e *tokenEntry, stored string) {
	f := &tokenFlight{done: make(chan struct{})}
	e.flight = f
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), tokengrant.FetchLimit)
		defer cancel()
		// The token's age and lifetime count from before the request.
		sent := t.now()
		token, lifetime, err := t.fetch(ctx, stored)

		t.mu.Lock()
		e.flight = nil
		if err == nil {
			e.token, e.got, e.expiry = token, sent, sent.Add(lifetime)
			e.failures, e.retryAt, e.lastErr = 0, time.Time{}, nil
			f.token = token
			t.lastLine = ""
			clear(t.keyRows)
		} else {
			e.failures++
			e.retryAt, e.lastErr = t.now().Add(tokengrant.Pause(e.failures)), err
			f.err = err
			t.note(err)
		}
		t.mu.Unlock()
		close(f.done)
	}()
}

// note writes the ring line of the failed fetch err, the dial guard's
// sentence as it stands, unless it is the line written last with no good
// fetch since. The refusal of a row that looks like a private key writes
// none here, since keyAsSecret wrote it. The caller holds t.mu.
func (t *restTokens) note(err error) {
	line := err.Error()
	if r := (*tokenRefusal)(nil); errors.As(err, &r) {
		if r.keyed {
			return
		}
		line = r.line
	}
	if line != t.lastLine {
		t.lastLine = line
		t.ring.Append(line)
	}
}

// keyAsSecret is the refusal of a stored row that looks like a private key
// while the grant is secret: the server's own row when role is empty, else
// the row of role. The ring gets the line and the log an Error line once
// for each row, also when calls through several rows come in turn, until a
// good fetch. It takes t.mu.
func (t *restTokens) keyAsSecret(role string) error {
	name := t.guard.name
	r := &tokenRefusal{text: fmt.Sprintf(tokenKeyAsSecret, name, name), line: fmt.Sprintf(lineKeyAsSecret, name), keyed: true}
	if role != "" {
		r = &tokenRefusal{text: fmt.Sprintf(tokenRoleKeyAsSecret, name, role, name, role), line: fmt.Sprintf(lineRoleKeyAsSecret, role, name, role), keyed: true}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.keyRows[role] {
		t.keyRows[role] = true
		t.lastLine = r.line
		t.ring.Append(r.line)
		t.log.Error("manager: the token request of a server's own token was not sent, because the stored secret is a private key", "app", name, "role", role)
	}
	return r
}

// rejected drops the token of the stored secret after the API answered 401
// to a request that carried token, when the cache still holds that token
// and it is PauseMax old or more. A younger token stays, so an API that
// always answers 401 makes the key fetch at most once in PauseMax.
func (t *restTokens) rejected(stored, token string) {
	k := sha256.Sum256([]byte(stored))
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[k]; e != nil && e.token == token && t.now().Sub(e.got) >= tokengrant.PauseMax {
		e.token, e.expiry = "", time.Time{}
	}
}

// close closes the idle connections to the token address.
func (t *restTokens) close() { t.guard.transport.CloseIdleConnections() }

// sweep removes the entries that serve nothing any more: no live token, no
// fetch in flight and no pause left to remember. The caller holds t.mu.
func (t *restTokens) sweep(now time.Time) {
	if now.Sub(t.lastSweep) < tokengrant.SweepEvery {
		return
	}
	t.lastSweep = now
	for k, e := range t.entries {
		live := e.token != "" && now.Before(e.expiry)
		if !live && e.flight == nil && !now.Before(e.retryAt.Add(tokengrant.PauseMax)) {
			delete(t.entries, k)
		}
	}
}

// fetch gets the token of the stored secret at the token address, whose
// host the guard classes first. The grant secret sends the client id and
// the secret as HTTP Basic, each form-encoded first as RFC 6749 section
// 2.3.1 says, and the grant assertion an RS256 assertion signed with the
// stored key. A token a header cannot carry is refused here. The errors
// name the server, the status and a code of the fixed list, and nothing
// else the token address wrote.
func (t *restTokens) fetch(ctx context.Context, stored string) (string, time.Duration, error) {
	if err := t.guard.refuseHost(); err != nil {
		return "", 0, err
	}
	name := t.guard.name
	form := url.Values{}
	if t.spec.TakesKey() {
		key, _, err := readSigningKey(stored)
		if err != nil {
			t.log.Error("manager: the private key stored for a server's own token cannot be read", "app", name, "err", err.Error())
			return "", 0, &tokenRefusal{text: fmt.Sprintf(tokenKey, name, name), line: fmt.Sprintf(lineKey, name, name)}
		}
		signed, err := signAssertion(key, t.spec, t.now())
		if err != nil {
			t.log.Error("manager: the token request of a server's own token was not signed", "app", name, "err", err.Error())
			return "", 0, &tokenRefusal{text: fmt.Sprintf(tokenSign, name, name), line: fmt.Sprintf(lineSign, name)}
		}
		form.Set("grant_type", jwtBearer)
		form.Set("assertion", signed)
	} else {
		// serviceCredential refuses such a row before it asks the cache.
		// This check stands behind it, so that the cache never sends a
		// private key as the password, whoever asks it.
		if looksLikeKey(stored) {
			return "", 0, t.keyAsSecret("")
		}
		form.Set("grant_type", "client_credentials")
		if len(t.spec.Scopes) > 0 {
			form.Set("scope", strings.Join(t.spec.Scopes, " "))
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.spec.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, t.unanswered(ctx, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !t.spec.TakesKey() {
		req.SetBasicAuth(url.QueryEscape(t.spec.ClientID), url.QueryEscape(stored))
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return "", 0, t.unanswered(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	ans := tokengrant.Read(resp)
	switch ans.Fault {
	case tokengrant.OK:
		if !HeaderSafe(ans.Token) {
			return "", 0, t.unusable(faultUnsafe)
		}
		return ans.Token, ans.Lifetime, nil
	case tokengrant.Unread:
		return "", 0, t.unanswered(ctx, ans.Err)
	case tokengrant.Redirect:
		return "", 0, t.moved(ans.Status)
	case tokengrant.Refused:
		return "", 0, t.refused(ans.Status, ans.Body)
	}
	// Read checks the size before the status, so an answer over the cap that
	// is no 200 is named by its status and reads no code.
	if ans.Fault == tokengrant.TooLarge && ans.Status != http.StatusOK {
		if ans.Status >= 300 && ans.Status < 400 {
			return "", 0, t.moved(ans.Status)
		}
		return "", 0, t.refused(ans.Status, nil)
	}
	return "", 0, t.unusable(tokenFaults[ans.Fault])
}

// moved is the failed fetch of an answer that is a redirect.
func (t *restTokens) moved(status int) error {
	name := t.guard.name
	return t.refusal(fmt.Sprintf(tokenMoved, name, status), fmt.Sprintf(tailMoved, name), fmt.Sprintf(lineMoved, t.guard.shownURL(), status))
}

// refusal is the failed fetch of clause and tail, with line for the ring.
func (t *restTokens) refusal(clause, tail, line string) error {
	return &tokenRefusal{text: clause + ". " + tail, line: line}
}

// unusable is the failed fetch of an answer with no token Straza can use,
// and what is wrong with it.
func (t *restTokens) unusable(fault string) error {
	name := t.guard.name
	return t.refusal(fmt.Sprintf(tokenUnusable, name, fault), fmt.Sprintf(tailLogs, name), fmt.Sprintf(lineUnusable, t.guard.shownURL(), fault))
}

// unanswered is the failed fetch of a request that got no answer Straza
// could read, under the fetch's ctx: the dial guard's refusal as it stands,
// a certificate strazad does not trust, the end of the fetch's time, or a
// connection that failed or broke off. The transport's own error, which
// may quote the address, goes nowhere.
func (t *restTokens) unanswered(ctx context.Context, err error) error {
	if refusal := refusalOf(err); refusal != nil {
		return refusal
	}
	name, at := t.guard.name, t.guard.shownURL()
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	switch {
	case errors.As(err, &verify) || errors.As(err, &unknown) || errors.As(err, &host):
		return t.refusal(fmt.Sprintf(tokenUntrusted, name), tailCert, fmt.Sprintf(lineUntrusted, at))
	case ctx.Err() != nil:
		return t.refusal(fmt.Sprintf(tokenSlow, name), tailAgain, fmt.Sprintf(lineSlow, at))
	}
	return t.refusal(fmt.Sprintf(tokenUnreached, name), tailAgain, fmt.Sprintf(lineUnreached, at))
}

// refused is the failed fetch of an answer whose status is neither 200 nor
// a redirect. Only the member error of the body is decoded, and only when
// it is a string, and only a code of the fixed list is kept: any other
// reads as other. A 429 or a status of 500 and above asks for one more try
// later, and its line says the provider failed. A 401 or 403 with no code
// gets the advice of invalid_client.
func (t *restTokens) refused(status int, body []byte) error {
	name, at := t.guard.name, t.guard.shownURL()
	busy := status == http.StatusTooManyRequests || status >= 500
	tail := fmt.Sprintf(tailLogs, name)
	if busy {
		tail = tailAgain
	}
	var answer struct {
		Error *string `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Error == nil {
		advice := adviceNoCode
		switch {
		case busy:
			advice = adviceBusy
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			advice = tokenAdvice("invalid_client", name)
		}
		return t.refusal(fmt.Sprintf(tokenNoCode, name, status), tail, fmt.Sprintf(lineNoCode, at, status, advice))
	}
	code := *answer.Error
	if tokenAdvice(code, name) == "" {
		code = "other"
	}
	advice := tokenAdvice(code, name)
	if busy {
		advice = adviceBusy
	}
	return t.refusal(fmt.Sprintf(tokenCoded, name, status, code), tail, fmt.Sprintf(lineCoded, at, status, code, advice))
}

// tokenAdvice is what an administrator of the server name checks for the
// OAuth error code, or "" for a code outside the fixed list.
func tokenAdvice(code, name string) string {
	const setAgain = "then set the secret again with strazactl apps secret set %s, with --role for a role that has its own."
	switch code {
	case "invalid_client":
		return fmt.Sprintf("Check clientId in the server document, "+setAgain, name)
	case "invalid_grant":
		return fmt.Sprintf("Check that the stored key belongs to the clientId in the server document and that strazad's clock is right, "+setAgain, name)
	case "invalid_scope":
		return "Check the scopes in the server document against what the provider allows this client."
	case "unauthorized_client", "unsupported_grant_type":
		return "Check at the provider that this client may get a token with the grant in the server document."
	case "invalid_request", "other":
		return "Check tokenUrl, clientId, grant and scopes in the server document."
	}
	return ""
}

// pausedErr is the refusal of a call while its key pauses: the last error
// and the seconds left, rounded up and never below 1.
func pausedErr(last error, left time.Duration) error {
	when := "1 second"
	if n := int64(math.Ceil(left.Seconds())); n > 1 {
		when = strconv.FormatInt(n, 10) + " seconds"
	}
	return fmt.Errorf(tokenPaused, strings.TrimSuffix(last.Error(), "."), when)
}

// serviceCredential answers what gets the token that a call to a
// service_token server runs on, with the stored row the broker answers for
// the granting role: that role's row, else the server's row, and never
// another role's. A server that signs its own token reads its own row alone
// (tokenRole). A row stored for kind static refuses the call, and so does
// a row that looks like a private key under grant secret, and nothing is
// fetched. The credential names that row and carries the token, the row's
// secret for the echo check and the cache that got it.
func (m *Manager) serviceCredential(inst *instance, c Caller) (*tokenFetch, error) {
	rt, _ := inst.runtime.(*RestRuntime)
	if rt == nil || rt.tokens == nil {
		return nil, &serverFault{fmt.Errorf(tokenNoCache, inst.app.Name)}
	}
	role := inst.manifest.tokenRole(c.GrantingRole)
	row, other := m.opts.Secrets.ForRole(inst.app.ID, role, CredentialServiceToken)
	if row == nil && other != "" {
		return nil, otherKind(inst, c, other)
	}
	if row == nil {
		return nil, m.missingCredential(inst, CredentialServiceToken, role)
	}
	// The grant secret sends the row as the password, so a row that looks
	// like a private key, such as one stored while the document asked for
	// grant assertion, is refused here, where the role is known, before the
	// cache is asked and could pause the row. The row is the role's unless
	// it is the server's own.
	if cache, ok := rt.tokens.(*restTokens); ok && !cache.spec.TakesKey() && looksLikeKey(row.Value) {
		if own, _ := m.opts.Secrets.ForRole(inst.app.ID, "", CredentialServiceToken); own != nil && own.ID == row.ID {
			role = ""
		}
		return nil, cache.keyAsSecret(role)
	}
	return &tokenFetch{get: func(ctx context.Context) (Resolved, error) {
		token, err := rt.tokens.token(ctx, row.Value)
		if err != nil {
			return Resolved{}, err
		}
		return Resolved{Secret: &Secret{ID: row.ID, Value: token, stored: row.Value, issuer: rt.tokens}, Source: SourceShared}, nil
	}}, nil
}

// republished refuses a call whose secret the cache of the runtime that
// serves it did not issue: the server was published again between the
// credential step and the call. It matches ErrNotReady, because the
// instance whose cache got the token stopped.
type republished struct{ name string }

func (e *republished) Error() string {
	return e.name + " was published again while this call waited for its token, so the call was not sent"
}

func (e *republished) Is(target error) bool { return target == ErrNotReady }

// tokensOf answers what holds the own token of rt, nil for a runtime with
// none.
func tokensOf(rt Runtime) ownTokens {
	if r, ok := rt.(*RestRuntime); ok {
		return r.tokens
	}
	return nil
}
