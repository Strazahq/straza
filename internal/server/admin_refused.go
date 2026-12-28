package server

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"

	"github.com/strazahq/straza/internal/objects"
)

// actionAdminRefused is the action of the straza.audit.admin record of an
// admin change the admin plane refused with 403, or with the 409 that asks
// for a second person.
const actionAdminRefused = "admin.refused"

// refusedTargetMax is the most bytes of a refusal's target that its record
// and its log line hold. The caller chooses the target, and only the size of
// the request bounds it.
const refusedTargetMax = 256

// refusalWatch is the writer an authenticated admin change runs on. It
// keeps the first status answered and, for a refusal that has a record, the
// body, so the wrapper that installed it can record the refusal once.
type refusalWatch struct {
	http.ResponseWriter
	status int
	body   []byte
	// recorded is set when the handler wrote its own record of the refusal,
	// which the watch then does not repeat.
	recorded bool
	// target is what a handler names as the refusal's target when its path
	// holds no id and no name (refusalTarget).
	target string
	// code is what a handler names as the code of a 409 that has a record
	// (refusalCode).
	code string
}

// refused reports whether the answer is a refusal that has a record: a 403,
// or a 409 whose handler named its code. Every other 409 is a conflict the
// caller settles, such as a draft that moved.
func (w *refusalWatch) refused() bool {
	return w.status == http.StatusForbidden || (w.status == http.StatusConflict && w.code != "")
}

// WriteHeader keeps the first status and always forwards.
func (w *refusalWatch) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write implies 200 when no status was written, as net/http does, and keeps
// the body of a refusal.
func (w *refusalWatch) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.refused() {
		w.body = append(w.body, p...)
	}
	return w.ResponseWriter.Write(p)
}

type refusalWatchKey struct{}

// watched reports whether the refusal watch logs and records a refusal of
// r: every method but GET and HEAD. A wrapper's own WARN line of a
// refusal is for the requests it does not watch, so a refused write logs
// one line.
func watched(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead
}

// watchRefusals runs right after an admin wrapper authenticated the caller
// act. For a watched request it answers a writer and a request that watch
// the answer, and a report the wrapper defers, which records a refusal with
// recordRefusal. A read passes through and its report does nothing. A late
// write that runBounded holds back reaches the watch as the bound's 503 and
// is not recorded.
func (a *App) watchRefusals(w http.ResponseWriter, r *http.Request, act auditActor) (http.ResponseWriter, *http.Request, func()) {
	if !watched(r) {
		return w, r, func() {}
	}
	rw := &refusalWatch{ResponseWriter: w}
	r = r.WithContext(context.WithValue(r.Context(), refusalWatchKey{}, rw))
	return rw, r, func() { a.recordRefusal(r, act, rw) }
}

// refusalRecorded tells the watch of the request behind ctx that the handler
// wrote its own record of the refusal it answers, so the refusal keeps that
// one record.
func refusalRecorded(ctx context.Context) {
	if rw, ok := ctx.Value(refusalWatchKey{}).(*refusalWatch); ok {
		rw.recorded = true
	}
}

// refusalTarget tells the watch of the request behind ctx the target of a
// refusal on a route whose path holds no id and no name, such as the name of
// the server that an install reads from the manifest.
func refusalTarget(ctx context.Context, target string) {
	if rw, ok := ctx.Value(refusalWatchKey{}).(*refusalWatch); ok {
		rw.target = target
	}
}

// refusalCode tells the watch of the request behind ctx that the 409 the
// handler is about to answer is a refusal, and its code. The handler calls it
// before it answers.
func refusalCode(ctx context.Context, code string) {
	if rw, ok := ctx.Value(refusalWatchKey{}).(*refusalWatch); ok {
		rw.code = code
	}
}

// recordRefusal writes one WARN line and one admin.refused record under act
// for a refusal the watch saw and no handler recorded: the route pattern,
// the status, the code of a 409, the error sentence the caller was answered
// as the reason, and as target the id or the name in the route's path, or
// else the target the handler set. A target over refusedTargetMax is cut on
// a character boundary and ends with "…". It never writes the request body
// or a credential.
func (a *App) recordRefusal(r *http.Request, act auditActor, rw *refusalWatch) {
	if !rw.refused() || rw.recorded {
		return
	}
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rw.body, &answer)
	ctx := withActor(r.Context(), act)
	route := routeLabel(r)
	data := map[string]any{"action": actionAdminRefused, "route": route, "httpStatus": rw.status, "reason": answer.Error}
	if rw.status == http.StatusConflict {
		data["code"] = rw.code
	}
	attrs := []any{"status", rw.status, "route", route, "actor", act.Name}
	if id := cmp.Or(r.PathValue("id"), r.PathValue("name"), rw.target); id != "" {
		if short, cut := objects.Cut(id, refusedTargetMax); cut {
			id = short + "…"
		}
		data["target"] = id
		attrs = append(attrs, "target", id)
	}
	a.reqlog(ctx).Warn("admin change refused", append(attrs, "reason", answer.Error)...)
	a.emitIdentityAudit(ctx, data)
}
