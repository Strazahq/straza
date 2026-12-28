package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/jsonlimit"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/policy"
)

// The request that carries the files of a call (spec/file-send section 6). It
// is decided from the start, and then its bytes go to the API as they come.
// strazad never holds a file and keeps nothing of one: what differs from the
// file object, stalls or loses its access breaks the request to the API off
// before the end of that file, so the API never gets the whole request.

// The classes of an upload that was broken off, in errorClass of the call's
// outcome record (spec/events revision 95).
const (
	uploadMismatch = "file_mismatch"  // the type, the size, the SHA-256 or the form differs
	uploadCut      = "upload_cut"     // the client left or strazad stops
	uploadSlow     = "upload_slow"    // less than uploadMinBytes in a window
	uploadAccess   = "access_changed" // what the call ran on is gone, such as the session, the server or the approval
)

// What the agent reads of an upload that was broken off. Each takes the
// server last, uploadMismatchMsg the file's name before it, uploadPartsMsg
// the tool, for a body in the wrong form, and uploadAccessMsg what changed.
// Only that one begins with "Straza:". uploadNoApprovalMsg is for a call that
// needs an approval and has none that it can use, before a byte is sent.
const (
	uploadMismatchMsg = "The file %s changed after it was checked, so %s did not get the whole request. Call the tool again."
	uploadSlowMsg     = "The upload moved less than 1 MB in a minute and was stopped, so %s did not get the whole request. Check the network, then call the tool again."
	uploadApprovalMsg = "The approval for this file does not count any more, so %s did not get the whole request. Call the tool again to ask for a new one."
	uploadPartsMsg    = "This client sent the files for %s in a form that strazad does not know, so %s did not get the whole request." + fileClientFix
	uploadCutMsg      = "The connection broke during the upload, so %s did not get the whole request. Call the tool again."
	uploadAccessMsg   = "Straza: your access changed during the upload (%s), so %s did not get the whole request. Tell the user."

	uploadNoApprovalMsg = "This call needs an approval that it does not have any more, so nothing was sent. Call the tool again to ask for a new one."
)

// What changed, for uploadAccessMsg. uploadWhyDenied takes the reason of the
// policy.
const (
	uploadWhyRevoked = "the session, the device or the user was revoked"
	uploadWhyGone    = "the tool is not in your catalog any more"
	uploadWhyDenied  = "the policy now denies the call: %s"
	uploadWhyAsks    = "the policy now asks for another approval"
	uploadWhyGiver   = "the person who approved the call may not decide it any more"
	uploadWhyUnread  = "the Straza server could not check it again"

	uploadWhyServer     = "the server was stopped or changed"
	uploadWhySponsor    = "your sponsor is locked or disabled in Straza"
	uploadWhyCredential = "the credential that the call runs on was removed or replaced" // #nosec G101 -- a refusal sentence, not a credential
)

// uploadFormMsg refuses a request with files that is not in the form of the
// specification up to the end of its call. It takes what is wrong.
const uploadFormMsg = "invalid request: %s"

// uploadNoCallMsg is what is wrong with a request with files whose first part
// is a message of another kind.
const uploadNoCallMsg = "a request that carries files holds a tools/call with an id"

// carriesFiles reports whether r is a request with files behind its call, by
// its type. No other request of the gateway has that one.
func carriesFiles(r *http.Request) bool {
	kind, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(kind), "multipart/related")
}

// upload is one request with files, from its first byte to the end of the
// call. The handler's goroutine reads the call, and after that the transport
// to the API reads the files, one read at a time.
type upload struct {
	app     *App
	r       *http.Request
	conn    *http.ResponseController
	parts   *filesend.Parts
	start   time.Time // when the window of its approval is judged
	readErr error     // what broke a read of the client's connection
	watch   uploadWatch

	// ctx ends when the call does: with cancel, or when the client leaves.
	ctx    context.Context
	cancel context.CancelCauseFunc

	// What decideCall allowed: the call, how it was judged, and the approval
	// it will use, none when its ID is empty.
	call    gatewayCall
	judged  judgedCall
	used    approval.Record
	timeout time.Duration // of the tool

	// What the call runs on: the document that served the server when the
	// call was decided, and the credential.
	serving string
	backing manager.Resolved

	mu      sync.Mutex
	fault   *uploadFault // the first thing that broke the upload
	spent   bool         // the approval is used, because the first file passed its check
	passed  bool         // the last file passed its check, so nothing but the tool's timeout ends the call
	sent    bool         // the API has the whole request, or answered before it
	stopped bool         // the call needs no more bytes, so a waiting read was ended
	left    bool         // the client left before that
	timer   *time.Timer  // the tool's timeout, from passed and again from sent on
}

// uploadFault is what broke an upload off: its class, what the agent reads
// and the cause for the log, which never holds a byte of a file.
type uploadFault struct {
	class, msg string
	cause      error
}

func (f *uploadFault) Error() string {
	return fmt.Sprintf("the upload was broken off (%s): %v", f.class, f.cause)
}

// handleUpload answers the request that carries the files of a call. It
// refuses before it reads the body when strazad has no room for one more
// file, reads the call under the limits of any other request, and hands it to
// the call path with the files behind it. Whatever it answers, the connection
// ends with the answer, because the rest of the body may still be on its way.
func (a *App) handleUpload(w http.ResponseWriter, r *http.Request, claims authn.Claims, sub policy.Subject) {
	u := &upload{app: a, r: r, conn: http.NewResponseController(w)}
	if r.ProtoMajor == 1 {
		w.Header().Set("Connection", "close")
		w = &sizedAnswer{ResponseWriter: w}
		defer u.linger()
	}
	var err error
	if u.parts, err = filesend.NewParts(r.Header.Get("Content-Type"), u); err == nil && r.Header.Get(filesend.HeaderFiles) != "1" {
		err = errors.New("the header " + filesend.HeaderFiles + ": 1 is missing")
	}
	if err != nil {
		refuseUpload(w, http.StatusBadRequest, -32600, fmt.Sprintf(uploadFormMsg, err))
		return
	}
	release, refusal := a.uploads.take(claims.Subject)
	if refusal != "" {
		refuseUpload(w, http.StatusTooManyRequests, -32000, refusal)
		return
	}
	defer release()
	lease, ok := a.mem.charge(uploadCharge)
	if !ok {
		a.mem.refuse("gateway")
		refuseUpload(w, http.StatusTooManyRequests, -32000, uploadBusyMsg)
		return
	}
	defer lease.release()
	u.start = time.Now()
	body, ok := a.readUploadCall(w, r, u, claims, lease)
	if !ok {
		return
	}
	var req rpcRequest
	if json.Unmarshal(body, &req) != nil || req.Method != "tools/call" || allowedID(req.ID) == nil {
		refuseUpload(w, http.StatusBadRequest, -32600, fmt.Sprintf(uploadFormMsg, uploadNoCallMsg))
		return
	}
	if refuseVersion(w, r) {
		return
	}
	var srv *serverScope
	if name := r.PathValue("server"); name != "" {
		if srv = a.serverScopeFor(claims.Session, sub, name); srv == nil {
			a.refuseServer(w, r, req, claims, sub, name)
			return
		}
	}
	ctx := withHeldCharge(r.Context(), lease, uploadCharge+heldCost(int64(len(body))))
	a.runTool(w, withFileClient(r.WithContext(ctx)), req, claims, sub, srv, u)
}

// uploadLinger is how long a connection stays open at most after the answer
// to a request with files.
const uploadLinger = 2 * time.Second

// linger reads away what the client still sends after its answer, until it
// closes the connection or uploadLinger is over. A connection that closes
// with bytes nobody read is reset, and the reset can take the answer from a
// client that did not read it yet.
func (u *upload) linger() {
	if u.conn.Flush() == nil && u.conn.SetReadDeadline(time.Now().Add(uploadLinger)) == nil {
		_, _ = io.Copy(io.Discard, u.r.Body)
	}
}

// sizedAnswer writes an answer with its length in front, so that the client
// knows its end while the connection lingers. writeJSON, which writes every
// answer here, writes it in one piece.
type sizedAnswer struct {
	http.ResponseWriter
	status int
}

func (s *sizedAnswer) WriteHeader(status int) { s.status = status }

func (s *sizedAnswer) Write(p []byte) (int, error) {
	s.Header().Set("Content-Length", strconv.Itoa(len(p)))
	s.ResponseWriter.WriteHeader(s.status)
	return s.ResponseWriter.Write(p)
}

// Unwrap leads http.ResponseController to the connection.
func (s *sizedAnswer) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// refuseUpload answers a request with files whose call nobody read, with a
// JSON-RPC error under the HTTP status. A 429 says when to come back.
func refuseUpload(w http.ResponseWriter, status, code int, msg string) {
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "2")
	}
	writeJSON(w, status, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage("null"), "error": rpcError{Code: code, Message: msg}})
}

// readUploadCall reads the call in front of the files under the limits of an
// MCP request and answers one that is over a limit as handleMCPPost does. The
// memory of the call is charged on top of the file's, while it is read as
// twice its bytes and then as what deciding it holds.
func (a *App) readUploadCall(w http.ResponseWriter, r *http.Request, u *upload, claims authn.Claims, lease *memLease) ([]byte, bool) {
	limit := a.cfg.Server.MCPBodyLimit()
	extendBodyRead(w, r, bulkBodyReadTimeout)
	body, err := u.parts.Call(limit)
	var tooLarge *http.MaxBytesError
	var netErr net.Error
	switch {
	case errors.As(err, &tooLarge):
		a.refuseLargeBody(w, r, claims, nil, limit)
		return nil, false
	case errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		a.refuseSlowBody(w, r, claims, nil)
		return nil, false
	case err != nil:
		refuseUpload(w, http.StatusBadRequest, -32600, fmt.Sprintf(uploadFormMsg, err))
		return nil, false
	}
	over, values := jsonlimit.ScanCount(body, jsonlimit.MaxValues, jsonlimit.MaxDepth)
	if over != jsonlimit.None {
		a.refuseOverLimit(w, r, claims, body, over)
		return nil, false
	}
	if cost := uploadCharge + gatewayCost(int64(len(body)), int64(values), a.regoSets()); !lease.set(cost) {
		a.refuseMemoryFull(w, body, a.mem.refusalMsg(cost, uploadBusyMsg, memoryTooLargeMsg))
		return nil, false
	}
	return body, true
}

// Read reads the client's bytes, counts them for the watch and holds them to
// the pace of this strazad.
func (u *upload) Read(p []byte) (int, error) {
	n, err := u.r.Body.Read(p)
	if err != nil && err != io.EOF {
		u.readErr = err
	}
	if u.ctx != nil {
		u.watch.moved(n)
		u.app.uploads.pace.wait(u.ctx, n)
	}
	return n, err
}

// approve looks the approval of the gated call c up, judged as of the start
// of the upload, and keeps it for the check of the first file. It never asks anybody and
// never waits: a call without a usable approval is refused.
func (u *upload) approve(ctx context.Context, c gatewayCall, ev policy.Event, d policy.Decision, obj approval.Object) approveOutcome {
	a := u.app
	key, err := approval.EventKeyObject(ev, d.Approve.Binding, obj)
	if err != nil {
		a.failClosed(ctx, "gateway", d.RuleID, err)
		return approveOutcome{reason: "Straza: " + fingerprintUnavailableReason(err)}
	}
	var ok bool
	if d.Approve.Class == policy.ClassTicket {
		u.used, ok, err = a.approval.UsableGrant(ctx, c.claims.Subject, d.SetName, d.RuleID, key, *d.Approve, d.Confirm, u.start)
	} else {
		u.used, ok, err = a.approval.UsableHold(ctx, c.claims.Subject, c.claims.Session, d.SetName, d.RuleID, key, *d.Approve, d.Confirm, u.start)
	}
	switch {
	case err != nil:
		a.failClosed(ctx, "gateway", d.RuleID, err)
		return approveOutcome{reason: approvalStoreDownReason}
	case !ok:
		return approveOutcome{reason: uploadNoApprovalMsg}
	}
	return outcomeOf("", true, u.used.ID)
}

// send passes the files of the decided call on to the API and answers what
// the call answered, with a context whose error says how the call ended: the
// client's own, and one that is out of time when the tool's timeout, which
// starts when the API has the whole request, ran out. An upload that was
// broken off answers its uploadFault. No read of the request runs any more
// when send returns.
func (u *upload) send(ctx context.Context, target gwTarget, args json.RawMessage, backing manager.Resolved, timeout time.Duration) (context.Context, *mcp.CallToolResult, error) {
	over := context.WithoutCancel(ctx)
	u.timeout, u.backing = timeout, backing
	u.ctx, u.cancel = context.WithCancelCause(over)
	defer u.cancel(nil)
	defer context.AfterFunc(ctx, u.leave)()
	// From here on the watch bounds the reads, and not the time a call gets.
	_ = u.conn.SetReadDeadline(time.Time{})
	u.watch = uploadWatch{window: u.app.uploads.window, slow: func() {
		u.interrupt(&uploadFault{class: uploadSlow, msg: fmt.Sprintf(uploadSlowMsg, target.app), cause: errors.New("less than 1 MB came in a minute")})
	}}
	u.watch.begin()
	defer u.watch.end()
	defer u.app.uploads.run(u)()
	files := &manager.FileSend{Files: make([]filesend.File, len(u.call.files)), Open: u.open, Ended: u.ended, Sent: u.finish, Stop: u.stop}
	for i, f := range u.call.files {
		files.Files[i] = f.file
	}
	res, err := u.app.manager.Do(u.ctx, target.app, manager.CallInput{Tool: target.tool, Args: args, Secret: backing.Secret,
		Session: u.call.claims.Session, User: u.call.claims.Subject, Files: files})

	u.mu.Lock()
	fault, passed, sent := u.fault, u.passed, u.sent
	if u.timer != nil {
		u.timer.Stop()
	}
	if u.left {
		over = ctx
	}
	u.mu.Unlock()
	switch {
	case err == nil:
	case !passed && errors.Is(err, manager.ErrMayHaveRun):
		// The API answered as if it had run the call before it had the whole
		// request, so the approval counts as used.
		u.useLate()
	case fault != nil:
		return over, nil, fault
	case errors.Is(context.Cause(u.ctx), context.DeadlineExceeded):
		late, cancel := context.WithDeadline(ctx, u.start)
		defer cancel()
		return late, nil, err
	case !passed && !sent && over.Err() != nil:
		return over, nil, u.cutFault(over.Err())
	}
	return over, res, err
}

// stop ends a read that waits for the client, because the call needs no more
// bytes. That read fails, and net/http then ends the request's context as if
// the client had left, which leave tells apart.
func (u *upload) stop() {
	u.mu.Lock()
	u.stopped = true
	u.mu.Unlock()
	_ = u.conn.SetReadDeadline(time.Now())
}

// leave ends the call because the client left. A client that leaves after the
// last file passed leaves the call to end on its own, as interrupt does.
func (u *upload) leave() {
	u.mu.Lock()
	u.left = !u.stopped
	ends := u.left && (!u.passed || u.sent)
	u.mu.Unlock()
	if ends {
		u.cancel(context.Canceled)
	}
}

// open answers the bytes of the file i, whose type is checked on its first
// bytes and whose SHA-256 at its end. Its size is the part's own check.
func (u *upload) open(i int) (io.Reader, error) {
	f := u.call.files[i]
	part, err := u.parts.File(f.file)
	if err != nil {
		return nil, u.malformed(err)
	}
	return newCheckedFile(part, f, func(err error) error {
		return u.broken(fmt.Sprintf(uploadMismatchMsg, shownName(f.file), u.judged.target.app), err)
	}), nil
}

// malformed answers the fault of a body whose parts are not the ones of the
// call, whose files may well be right.
func (u *upload) malformed(err error) error {
	return u.broken(fmt.Sprintf(uploadPartsMsg, u.call.name, u.judged.target.app), err)
}

// broken answers the fault of a body that err ended: a broken connection when
// the client's own read failed, and otherwise the sentence msg for a body that
// is not the one the client described.
func (u *upload) broken(msg string, err error) error {
	if u.readErr != nil {
		return u.fail(u.cutFault(u.readErr))
	}
	return u.fail(&uploadFault{class: uploadMismatch, msg: msg, cause: err})
}

// cutFault is the fault of an upload whose connection broke.
func (u *upload) cutFault(cause error) *uploadFault {
	return &uploadFault{class: uploadCut, msg: fmt.Sprintf(uploadCutMsg, u.judged.target.app), cause: cause}
}

// cut breaks the upload off because strazad stops.
func (u *upload) cut() { u.interrupt(u.cutFault(errors.New("strazad stops"))) }

// fail keeps the first fault of an upload that is still on its way and
// answers it.
func (u *upload) fail(f *uploadFault) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.fault == nil && !u.sent {
		u.fault = f
	}
	if u.fault != nil {
		return u.fault
	}
	return f
}

// interrupt is fail from outside of the reads, which it ends. It does nothing
// once the last file passed: every byte is here then, so the API gets the
// rest.
func (u *upload) interrupt(f *uploadFault) {
	u.mu.Lock()
	over := u.passed || u.sent
	if u.fault == nil && !over {
		u.fault = f
	}
	u.mu.Unlock()
	if !over {
		u.cancel(f)
	}
}

// finish starts the tool's timeout, once the API has the whole request or
// answered before it.
func (u *upload) finish() {
	u.watch.end()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.sent = true
	u.startTimer()
}

// startTimer starts the tool's timeout anew. The caller holds mu.
func (u *upload) startTimer() {
	if u.timer != nil {
		u.timer.Stop()
	}
	u.timer = time.AfterFunc(u.timeout, func() { u.cancel(context.DeadlineExceeded) })
}

// ended is the check of the file i before its end goes to the API, after it
// was read to its end and found right: the call is allowed still and runs on
// the same server and credential. The first file uses the call's approval,
// with its window judged at the start of the upload, because from then on the
// API can hold a whole file. At a later one the person who approved is judged
// again, because the API does not have the whole request yet, and nothing is
// used a second time. At the last one nothing may follow in the body.
func (u *upload) ended(i int) error {
	a, app, final := u.app, u.judged.target.app, i == len(u.call.files)-1
	if final {
		if err := u.parts.End(); err != nil {
			return u.malformed(err)
		}
	}
	lost := func(msg string, cause error) error {
		u.mu.Lock()
		u.passed = false
		u.mu.Unlock()
		return u.fail(&uploadFault{class: uploadAccess, msg: msg, cause: cause})
	}
	now := a.recheckCall(u.ctx, u.call, u.judged, u.used)
	why := uploadWhy(now, u.used)
	if now.refusal == "" {
		why = u.unbacked(now.judged)
	}
	if why != "" {
		return lost(fmt.Sprintf(uploadAccessMsg, why, app), errors.New(why))
	}
	if err := u.pass(final); err != nil {
		return err
	}
	if i > 0 || u.used.ID == "" {
		return nil
	}
	// A client that leaves now must not leave the use half done.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(u.ctx), u.timeout)
	defer cancel()
	d := now.judged.decision
	won, err := a.approval.UseAsOf(ctx, u.used, d.Approve, d.Confirm, u.call.claims.Session, u.start)
	switch {
	case err != nil:
		a.failClosed(u.ctx, "gateway", d.RuleID, err)
		return lost(approvalStoreDownReason, err)
	case !won:
		return lost(fmt.Sprintf(uploadApprovalMsg, app), errors.New("the approval does not count any more"))
	}
	u.mu.Lock()
	u.spent = true
	u.mu.Unlock()
	return nil
}

// pass notes that a file passed its check, unless the upload was broken off by
// then. After the final one the call is bounded by the tool's timeout alone.
func (u *upload) pass(final bool) error {
	if err := u.ctx.Err(); err != nil {
		return u.fail(u.cutFault(err))
	}
	if final {
		u.watch.end()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.fault != nil {
		return u.fault
	}
	if final {
		u.passed = true
		u.startTimer()
	}
	return nil
}

// unbacked says in a few words why the call cannot end on what it began on:
// the document of the server, or the stored credential, for now, the call as
// it is judged again. It answers "" when both are as they were, and asks
// nobody. A credential that another person's sign-in carries counts only
// while that person may sign in.
func (u *upload) unbacked(now judgedCall) string {
	a, app := u.app, u.judged.target.app
	caller := manager.Caller{UserID: u.call.claims.Subject, GrantingRole: now.target.role, SponsorID: now.sub.SponsorID}
	switch {
	case a.manager.ServedDocument(app) != u.serving:
		return uploadWhyServer
	case a.sponsorBlocked(now.sub, app, u.backing) != nil:
		return uploadWhySponsor
	case !a.manager.SameCredential(app, caller, u.backing):
		return uploadWhyCredential
	}
	return ""
}

// useLate uses the approval of a call that the API may have run without the
// whole request. The use can fail, and the call has ended either way.
func (u *upload) useLate() {
	u.mu.Lock()
	spent := u.spent
	u.mu.Unlock()
	if u.used.ID == "" || spent {
		return
	}
	d := u.judged.decision
	won, err := u.app.approval.UseAsOf(context.WithoutCancel(u.ctx), u.used, nil, false, u.call.claims.Session, u.start)
	if err != nil || !won {
		u.app.log.Warn("an API answered a call before it had the whole request, and the call's approval could not be marked as used",
			"approval", u.used.ID, "rule", d.RuleID, "app", u.judged.target.app, "tool", u.judged.target.tool, "err", err)
	}
}

// uploadWhy says in a few words why the check of a call refused it, whose
// approval was rec, or an empty record when it needed none. It answers "" for
// a call that may go on.
func uploadWhy(now rechecked, rec approval.Record) string {
	switch {
	case now.refusal == "" || now.why != "":
		return now.why
	case now.blocked:
		return uploadWhyRevoked
	case strings.HasPrefix(now.refusal, fmt.Sprintf(accessUnreadHead, rec.ID)):
		return uploadWhyUnread
	case now.refusal == fmt.Sprintf(accessChangedMsg, rec.ID):
		return uploadWhyGone
	case now.refusal == fmt.Sprintf(accessOtherMsg, rec.ID):
		return uploadWhyAsks
	case now.refusal == fmt.Sprintf(accessGiverMsg, rec.ID):
		return uploadWhyGiver
	case now.judged.decision.Effect != policy.EffectAllow:
		return fmt.Sprintf(uploadWhyDenied, strings.TrimSuffix(deniedSentence(now.judged.decision.Reason), "."))
	}
	return strings.TrimSuffix(deniedSentence(now.refusal), ".")
}
