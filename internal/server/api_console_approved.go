package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// decisionApprovedMax is how many tools the approved list of the decision
// block holds. The list has places of its own beside the
// decisionStoppedMax of the stopped calls, so an approved call never takes
// the place of a denied one.
const decisionApprovedMax = 5

// approvedToolPayload is one tool whose requests a person approved in the
// window: how many, and of the newest one who approved it, when, with which
// reason and in which record. By is the username, or the id of a user who
// is gone.
type approvedToolPayload struct {
	App    string    `json:"app"`
	Tool   string    `json:"tool"`
	Count  int       `json:"count"`
	By     string    `json:"by"`
	At     time.Time `json:"at,omitzero"`
	Reason string    `json:"reason"`
	Seq    int64     `json:"seq"`
}

// withoutReasons answers rows for a caller who may read neither approvals
// nor the audit log: without when the newest request was approved and what
// the approver wrote. rows are held for every caller, so they stay as they
// are.
func withoutReasons(rows []approvedToolPayload) []approvedToolPayload {
	out := slices.Clone(rows)
	for i := range out {
		out[i].At, out[i].Reason = time.Time{}, ""
	}
	return out
}

// foldApprovedTools lists the decisionApprovedMax tools of counts with the
// most approved requests, as the hourly count lists them.
func foldApprovedTools(counts map[foldKey]foldCount) []store.HourlyGroup {
	top := busiest(foldGroups(counts, func(k foldKey) bool { return k.Kind == foldApproved }), decisionApprovedMax)
	out := make([]store.HourlyGroup, 0, len(top))
	for _, g := range top {
		out = append(out, store.HourlyGroup{App: g.app, Tool: g.tool, Outcome: g.outcome, N: int64(g.count), LastSeq: g.seq})
	}
	return out
}

// approvedTools renders groups with the approval of the newest record of
// each, and answers how many of the approved requests of the window are in
// none of them, so both together are the number of approved requests. The
// caller reads groups before approved, because a count that moves on
// between the two reads only grows.
func (a *App) approvedTools(ctx context.Context, groups []store.HourlyGroup, approved int) ([]approvedToolPayload, int, error) {
	out := make([]approvedToolPayload, 0, len(groups))
	for _, g := range groups {
		text, err := a.recordText(ctx, g.LastSeq)
		if err != nil {
			return nil, 0, err
		}
		// A record that is gone or does not decode shows its count alone.
		var ce struct {
			Time time.Time `json:"time"`
			Data struct {
				DecidedBy     string `json:"decidedBy"`
				DecidedReason string `json:"decidedReason"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(text), &ce)
		by := ce.Data.DecidedBy
		if by != "" {
			u, err := a.store.Users().GetByID(ctx, by)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, 0, err
			}
			if err == nil {
				by = u.Username
			}
		}
		out = append(out, approvedToolPayload{App: g.App, Tool: g.Tool, Count: int(g.N), By: by, At: ce.Time, Reason: ce.Data.DecidedReason, Seq: g.LastSeq})
		approved -= int(g.N)
	}
	return out, max(approved, 0), nil
}
