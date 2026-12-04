package approval

import (
	"context"
	"errors"
	"time"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// The trace of the push lanes: one announced line per decide request, one
// Debug line per person the request skips, and one line per send that names
// the approval, the push, the device and the person. No line carries a device
// token, an endpoint path or the relay token.

// The reasons of the Debug line for a person a decide push skips.
const (
	skipAgent     = "agent or service account"
	skipRequester = "requester, and the request is not self-approvable"
	skipConfirm   = "confirm request of another person"
	skipNotInPool = "not in the decide pool"
	skipDeleted   = "person deleted"
)

// announce fans a decide push to every eligible decider of rec and ends with
// one Info line that counts the fan-out. trigger is created or reminder. A
// person whose row or roles cannot be read gets no push, fail closed, and the
// request writes one Warn for all of them, because a store fault would
// otherwise write one Warn per person with a route.
func (p *pushDelivery) announce(rec Record, trigger string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	targets, err := p.st.Approvers().ListPushTargets(ctx)
	if err != nil {
		p.log.Warn("approval push decide: list targets failed", "id", rec.ID, "err", err)
		return
	}
	byUser := groupByUser(targets)
	eligible, routes, failed := 0, 0, 0
	var firstErr error
	for userID, regs := range byUser {
		reason, err := p.eligibleDecider(ctx, rec, userID)
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if reason != "" {
			p.log.Debug("approval push decide: user skipped", "id", rec.ID, "user", userID, "reason", reason)
			continue
		}
		eligible++
		for _, reg := range regs {
			routes++
			p.transport(reg, pushKindDecide, rec.ID, rec.ExpiresAt)
		}
	}
	if failed > 0 {
		p.log.Warn("approval push decide: strazad could not read some people, so they get no push for this request. Check that the database answers",
			"id", rec.ID, "failed", failed, "err", firstErr)
	}
	// Role membership in the IGA tool drifts after a rule is written. The
	// builder and validate warn only when the rule is written, so the
	// announce warns at run time when the real pool is wide.
	if eligible >= widePoolWarnRecipients {
		p.log.Warn("approval push decide: wide pool", "id", rec.ID, "rule", rec.RuleID, "recipients", eligible)
	}
	p.log.Info("approval push decide: announced", "id", rec.ID, "rule", rec.RuleID, "trigger", trigger,
		"users_with_route", len(byUser), "eligible", eligible, "routes", routes, "lookup_failed", failed)
}

// eligibleDecider applies the decide-push routing rule for one candidate user,
// evaluated once per user and reused for all their registrations. It answers
// "" when the user gets the push and the skip reason otherwise. err is set
// when the user's row or roles cannot be read, and the user is then skipped.
func (p *pushDelivery) eligibleDecider(ctx context.Context, rec Record, userID string) (string, error) {
	if userID == "" {
		return skipNotInPool, nil
	}
	nhi, err := p.svc.isNHI(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		// Deleting a person keeps their approver devices, and the user read
		// skips deleted rows, so this is a skip and not a store fault.
		return skipDeleted, nil
	}
	if err != nil {
		return "", err
	}
	if nhi {
		return skipAgent, nil
	}
	if rec.Mode == policy.ModeConfirm {
		// mode confirm: exactly one decider exists, so exactly one phone
		// rings. Role resolution never enters it.
		if userID == rec.UserID {
			return "", nil
		}
		return skipConfirm, nil
	}
	if userID == rec.UserID {
		// The requester is a target only on the self-approval lane; a non-self
		// record never pushes decide to its own requester (even if role-eligible).
		if rec.SelfApproval {
			return "", nil
		}
		return skipRequester, nil
	}
	// The user-scoped pool comes first, so a sponsor's phone rings without
	// any role resolution.
	if userEligible(rec, p.svc.deciderUsername(ctx, userID)) {
		return "", nil
	}
	roles, err := p.svc.resolver.ResolveRoles(ctx, userID, p.svc.now())
	if err != nil {
		p.log.Debug("approval push decide: resolve roles failed", "id", rec.ID, "user", userID, "err", err)
		return "", err
	}
	if roleEligible(rec, roleNameSet(roles)) {
		return "", nil
	}
	return skipNotInPool, nil
}

// pushAttrs are the fields of every send line, sent or failed: the approval
// id, the push (decide or status), the device, the person, the route kind and
// the lane the send took. apnsID joins them when the lane has one.
func pushAttrs(reg store.ApproverPushTarget, push, ref, via, apnsID string) []any {
	attrs := []any{"id", ref, "push", push, "device", reg.DeviceID, "user", reg.UserID, "kind", reg.Kind, "via", via}
	if apnsID != "" {
		attrs = append(attrs, "apns_id", apnsID)
	}
	return attrs
}

// logSent writes the one Info line of a send the lane accepted.
func (p *pushDelivery) logSent(reg store.ApproverPushTarget, push, ref, via, apnsID string) {
	p.log.Info("approval push: sent", pushAttrs(reg, push, ref, via, apnsID)...)
}
