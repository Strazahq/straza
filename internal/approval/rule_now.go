package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// An approval counts only while its rule still accepts who gave it. The key
// of an approval holds the person, the rule, the set and the call, and not
// the approvers, so a rule whose approvers changed would run a call on the
// word of a person it no longer asks. Every use therefore holds the record
// against the rule of the decision in hand, and so does a request that would
// join an open one. A use also reads the account of the person who decided,
// because an administrator who locks a person expects that nothing more
// runs on their word.

// Counts reports whether the approval rec still counts under spec and
// confirm, the approve spec and the confirm marker of a decision its rule
// just made: the person who decided still has an active account, and the
// rule accepts that they decided. It answers an error when the store cannot
// say, and a caller then denies fail-closed.
func (s *Service) Counts(ctx context.Context, rec Record, spec policy.ApproveSpec, confirm bool) (bool, error) {
	decider, err := s.st.Users().GetByID(ctx, rec.DecidedBy)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("approval rule check: read the decider: %w", err)
	}
	if decider.Status != store.UserActive || s.userBlocked(decider.ID) {
		return false, nil
	}
	if asksSponsor(RequestInput{Spec: spec}) && decidedByRole(rec) {
		rec.ApproverUsers = nil
	}
	return s.accepts(ctx, rec, spec, confirm)
}

// decidedByRole reports whether rec was decided through one of its roles,
// and not by the sponsor it names beside them, so that under a rule that
// still asks both the approval does not depend on who the sponsor is now. It
// holds the names of the time of the decision against each other, because a
// person can be renamed since. A record keeps the decider's id for a name
// that could not be read, which says nothing.
func decidedByRole(rec Record) bool {
	return len(rec.ApproverRoles) > 0 && rec.DecidedByName != "" && rec.DecidedByName != rec.DecidedBy &&
		!slices.Contains(rec.ApproverUsers, rec.DecidedByName)
}

// accepts reports whether the rule of spec and confirm accepts that
// rec.DecidedBy decided rec. Who decided was allowed by the pool the record
// holds, so a rule that still holds that whole pool accepts the approval,
// and a role the decider lost since changes nothing, because roles can be
// given for an hour. Under a narrowed rule the decider must be someone it
// lets decide now, and an approval by its own requester needs a rule that
// lets them.
func (s *Service) accepts(ctx context.Context, rec Record, spec policy.ApproveSpec, confirm bool) (bool, error) {
	if confirm {
		// The rule asks the requester alone, and a second person is more.
		return true, nil
	}
	in := RequestInput{UserID: rec.UserID, Username: rec.Username, Spec: spec}
	own := rec.DecidedBy == rec.UserID
	sponsorAlone := asksSponsor(in) && len(spec.Roles) == 0
	switch {
	case own && !spec.SelfApproval && !sponsorAlone:
		return false, nil
	case rec.Mode == policy.ModeConfirm:
		// A confirm record has no pool, so its empty lists are not the admin
		// role's.
	case own && sponsorAlone && len(rec.ApproverUsers) > 0:
		// The requester decided as their own sponsor, who may be another
		// person by now.
	default:
		if holds, err := s.holdsPool(ctx, rec, in); holds || err != nil {
			return holds, err
		}
	}
	ok, err := s.mayDecide(ctx, rec.DecidedBy, own, in)
	if err != nil {
		return false, fmt.Errorf("approval rule check: %w", err)
	}
	return ok, nil
}

// joins reports whether the open request rec asks the people that spec and
// confirm ask now, so that a call which needs an approval may wait on it. A
// confirm request can be decided by its requester alone. Any other one is
// open to its whole pool, which the rule must still hold, and to its
// requester when it says so, which the rule must then still allow. A rule
// that asks the requester alone joins none of those, because the requester
// could wait for days on people the rule does not ask. A request that the
// sponsor alone can decide is not joined while that sponsor cannot decide
// one, for the same reason, and the call then reads what a new request would
// answer. It answers an error when the store cannot say.
func (s *Service) joins(ctx context.Context, rec Record, spec policy.ApproveSpec, confirm bool) (bool, error) {
	switch {
	case rec.Mode == policy.ModeConfirm:
		rec.DecidedBy = rec.UserID
		return s.accepts(ctx, rec, spec, confirm)
	case confirm, rec.SelfApproval && !spec.SelfApproval:
		return false, nil
	}
	in := RequestInput{UserID: rec.UserID, Username: rec.Username, Spec: spec}
	holds, err := s.holdsPool(ctx, rec, in)
	if !holds || err != nil || len(rec.ApproverUsers) == 0 || len(rec.ApproverRoles) > 0 {
		return holds, err
	}
	users, _, _, fault := s.resolveDeciders(ctx, in)
	return len(users) > 0, fault
}

// holdsPool reports whether the rule of in still asks everyone the pool of
// rec asked. An empty pool is the admin role's, on the record and on the
// rule alike. A stored username is a sponsor's, because nothing else writes
// one, so a rule that asks the sponsor holds it while the requester has that
// sponsor. The store is read for that, and for the admin role's pool under a
// rule that asks a sponsor and names no role, which leaves the admin role
// while no sponsor can decide.
func (s *Service) holdsPool(ctx context.Context, rec Record, in RequestInput) (bool, error) {
	had, now, sponsor := rec.ApproverRoles, in.Spec.Roles, asksSponsor(in)
	if len(rec.ApproverUsers) > 0 {
		if !sponsor || !within(had, now) {
			return false, nil
		}
		return s.sponsored(ctx, rec)
	}
	admins := []string{AdminFallbackRole}
	if len(had) == 0 {
		had = admins
	}
	if len(now) == 0 && !sponsor {
		now = admins
	}
	if within(had, now) {
		return true, nil
	}
	if len(now) > 0 || !in.Spec.SelfApproval || !within(had, admins) {
		return false, nil
	}
	users, alone, _, fault := s.resolveDeciders(ctx, in)
	return len(users) == 0 && !alone && fault == nil, fault
}

// sponsored reports whether the sponsor rec names is its requester's
// sponsor now.
func (s *Service) sponsored(ctx context.Context, rec Record) (bool, error) {
	requester, err := s.st.Users().GetByID(ctx, rec.UserID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the requester: %w", err)
	}
	return slices.Contains(rec.ApproverUsers, requester.Sponsor), nil
}

// within reports whether every name of had is one of now.
func within(had, now []string) bool {
	for _, name := range had {
		if !slices.Contains(now, name) {
			return false
		}
	}
	return true
}

// mayDecide reports whether the rule of in lets deciderID decide a request
// of its requester now: through a role it names, as the requester's sponsor,
// or, when own says that the decider is the requester, because a person with
// no sponsor decides alone under a rule that asks the sponsor alone. The
// admin role stands in for a rule that names no role and lets the requester
// decide, when it asks no sponsor or no sponsor can decide, as deciders
// leaves such a request. Any other rule whose sponsor cannot decide lets
// nobody decide.
func (s *Service) mayDecide(ctx context.Context, deciderID string, own bool, in RequestInput) (bool, error) {
	sponsor := asksSponsor(in)
	if len(in.Spec.Roles) > 0 || !sponsor {
		if _, ok, err := s.approver(ctx, deciderID, in.Spec.Roles, nil); ok || err != nil {
			return ok, err
		}
	}
	if !sponsor {
		return false, nil
	}
	users, alone, _, fault := s.resolveDeciders(ctx, in)
	switch {
	case fault != nil:
		return false, fault
	case alone:
		return own && len(in.Spec.Roles) == 0, nil
	case len(users) == 0 && len(in.Spec.Roles) == 0 && in.Spec.SelfApproval:
		_, ok, err := s.approver(ctx, deciderID, nil, nil)
		return ok, err
	case len(users) == 0:
		return false, nil
	}
	// approver reads an unreadable user as nobody, so the name is read here.
	decider, err := s.st.Users().GetByID(ctx, deciderID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the decider: %w", err)
	}
	return slices.Contains(users, decider.Username), nil
}
