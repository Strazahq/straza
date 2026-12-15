package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/store"
)

// draftBusyMsg refuses a draft request that does not fit the memory budget
// of requests in flight, and draftTooLargeMsg one whose cost alone is above
// the whole budget while other requests run. A drafts route answers either
// with HTTP 429 and Retry-After 2, and straza__draft_submit as its answer.
const (
	draftBusyMsg     = "Straza: this draft request was not run, because this Straza server is handling as many large requests as its memory allows right now. Nothing was stored. Try again in a few seconds, or split the draft into smaller drafts."
	draftTooLargeMsg = "Straza: this draft request was not run, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was stored. Split the draft into smaller drafts, or ask an admin to raise the server's memory limit."
)

// readDraftTexts refuses a draft before any parse when its text, as a door
// holds it, holds more than a draft may (drafts.DraftSize). Otherwise it
// charges the cost of the merged draft against the memory budget
// (chargeDraft) and refuses it when its YAML passes a limit of a draft's
// YAML (drafts.ReadYAML): the documents, the items sent as items, and held,
// the items of the draft they join. It answers the Read of the texts, from
// which ParseBundle and Intake take them, the lease the caller releases
// when the request ends, and the budget's refusal, "" when the charge fit.
func (a *App) readDraftTexts(ctx context.Context, documents []string, items []drafts.Item, note string, held []store.DraftItemRow) (*drafts.Read, []drafts.Finding, *memLease, string) {
	size, fs := drafts.DraftSize(documents, items, note)
	if len(fs) > 0 {
		return nil, fs, nil, ""
	}
	heldSize, _ := drafts.DraftSize(nil, itemsOf(held), "")
	lease, busy := a.chargeDraft(ctx, size+heldSize)
	if busy != "" {
		return nil, nil, nil, busy
	}
	texts := slices.Clone(documents)
	for _, it := range items {
		texts = append(texts, it.Doc)
	}
	for _, row := range held {
		texts = append(texts, row.Doc)
	}
	rd, fs := drafts.ReadYAML(texts...)
	return rd, fs, lease, ""
}

// chargeDraft charges a draft request of textBytes, as drafts.DraftSize
// measures its text, against the memory budget. A gateway call raises the
// lease its context carries (withHeldCharge), which the gateway releases,
// and answers no lease. Any other request answers a lease of its own. When
// the charge does not fit, the budget counts the refusal at the door
// drafts, and chargeDraft answers its sentence.
func (a *App) chargeDraft(ctx context.Context, textBytes int) (*memLease, string) {
	cost := draftCost(int64(textBytes))
	if h, ok := ctx.Value(heldChargeKey{}).(heldCharge); ok {
		if h.lease.set(max(cost, h.cost)) {
			return nil, ""
		}
	} else if lease, ok := a.mem.charge(cost); ok {
		return lease, ""
	}
	a.mem.refuse("drafts")
	return nil, a.mem.refusalMsg(cost, draftBusyMsg, draftTooLargeMsg)
}

// readBody is readDraftTexts for the body b of a drafts route, with held
// the items of the working draft b joins. When the charge does not fit, it
// answers the request itself with HTTP 429 and Retry-After 2, and reports
// false. Otherwise the caller releases the lease when the request ends.
func (a *App) readBody(w http.ResponseWriter, r *http.Request, b draftBody, held []store.DraftItemRow) (*drafts.Read, []drafts.Finding, *memLease, bool) {
	rd, fs, lease, busy := a.readDraftTexts(r.Context(), b.Documents, formItems(b), noteOf(b.Note, ""), held)
	if busy != "" {
		refuseDraftBusy(w, busy)
		return nil, nil, nil, false
	}
	return rd, fs, lease, true
}

// chargeCheck charges the check of the draft d, its items and its note as
// drafts.DraftSize measures them, against the memory budget (chargeDraft),
// for a route that checks a stored draft or one it makes itself. When the
// charge does not fit, it answers the request itself as readBody does and
// reports false. Otherwise the caller releases the lease when the check
// ends.
func (a *App) chargeCheck(w http.ResponseWriter, r *http.Request, d drafts.Draft) (*memLease, bool) {
	size, _ := drafts.DraftSize(nil, d.Items, d.Note)
	lease, busy := a.chargeDraft(r.Context(), size)
	if busy != "" {
		refuseDraftBusy(w, busy)
		return nil, false
	}
	return lease, true
}

// refuseDraftBusy answers a draft request the memory budget refused with
// HTTP 429, Retry-After 2 and msg, the budget's sentence.
func refuseDraftBusy(w http.ResponseWriter, msg string) {
	w.Header().Set("Retry-After", "2")
	apiError(w, http.StatusTooManyRequests, msg)
}

// policyTooLarge is the 413 of a policy set over maxPolicyBody.
const policyTooLarge = "The policy set is larger than 1 MiB, the most this route reads. Split it into smaller policy sets."

// readPolicyBody reads the body of a route that saves or validates a policy
// set, whole, and answers the request itself when it cannot: 413 for a
// body over maxPolicyBody, which it never cuts and reads in part, and 400
// when the read fails. A body over a lower server.maxBodyBytes is a failed
// read, since the policy set may be smaller than 1 MiB.
func readPolicyBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPolicyBody+1))
	var capped *http.MaxBytesError
	switch {
	case len(raw) > maxPolicyBody || (errors.As(err, &capped) && capped.Limit >= maxPolicyBody):
		apiError(w, http.StatusRequestEntityTooLarge, policyTooLarge)
		return nil, false
	case err != nil:
		apiError(w, http.StatusBadRequest, "could not read body")
		return nil, false
	}
	return raw, true
}

// yamlRefused answers the request with status when text, the YAML a route
// reads, passes a limit of a draft's YAML (drafts.ReadYAML), with the
// refusal's sentence and its fix, and reports whether it did. A route asks
// before anything decodes the text.
func yamlRefused(w http.ResponseWriter, status int, text string) bool {
	_, fs := drafts.ReadYAML(text)
	if len(fs) == 0 {
		return false
	}
	apiError(w, status, fs[0].Sentence+" "+fs[0].Fix)
	return true
}
