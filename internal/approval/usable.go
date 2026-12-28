package approval

import (
	"context"
	"fmt"
	"time"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// A call that sends a file finds its approval before the file moves and uses
// it right before the end of its first file goes out, which can be hours
// later. The window of the approval is judged at the start of the upload
// (spec/policyset revision 31), and everything else as of the use: one
// approval still runs one call.

// UsableHold is ConsumeHold without the use: it answers the approval that
// one would use with the window judged at asOf, and leaves it as it is.
func (s *Service) UsableHold(ctx context.Context, userID, sessionID, setName, ruleID, argvHash string, spec policy.ApproveSpec, confirm bool, asOf time.Time) (Record, bool, error) {
	holds, err := s.st.Approvals().FindConsumableHolds(ctx, userID, sessionID, setName, ruleID, argvHash, asOf, useWalk)
	if err != nil {
		return Record{}, false, fmt.Errorf("approval hold-find: %w", err)
	}
	return s.firstCounting(ctx, holds, spec, confirm)
}

// UsableGrant is ConsumeGrant without the use, as UsableHold is ConsumeHold.
func (s *Service) UsableGrant(ctx context.Context, userID, setName, ruleID, argvHash string, spec policy.ApproveSpec, confirm bool, asOf time.Time) (Record, bool, error) {
	grants, err := s.st.Approvals().FindConsumableGrants(ctx, userID, setName, ruleID, argvHash, asOf, useWalk)
	if err != nil {
		return Record{}, false, fmt.Errorf("approval grant-find: %w", err)
	}
	return s.firstCounting(ctx, grants, spec, confirm)
}

// UseAsOf uses the approval rec, which UsableHold or UsableGrant answered,
// for one call of session, with its window judged at asOf. spec and confirm
// are the rule of the decision in hand, which must still accept the approval
// (Counts), and spec is nil when the rule asks nobody any more. It answers
// false when the approval was used, does not count, or a later denial of the
// same call ended it. A store error answers false and the error, so that the
// caller denies fail-closed.
func (s *Service) UseAsOf(ctx context.Context, rec Record, spec *policy.ApproveSpec, confirm bool, session string, asOf time.Time) (bool, error) {
	var rows []store.Approval
	var err error
	switch rec.Class {
	case policy.ClassHold:
		rows, err = s.st.Approvals().FindConsumableHolds(ctx, rec.UserID, rec.SessionID, rec.SetName, rec.RuleID, rec.ArgvHash, asOf, useWalk)
	case policy.ClassTicket:
		rows, err = s.st.Approvals().FindConsumableGrants(ctx, rec.UserID, rec.SetName, rec.RuleID, rec.ArgvHash, asOf, useWalk)
	}
	if err != nil {
		return false, fmt.Errorf("approval use-find: %w", err)
	}
	for _, row := range rows {
		if row.ID != rec.ID {
			continue
		}
		found := recordFromStore(row)
		if spec != nil {
			if counts, err := s.Counts(ctx, found, *spec, confirm); err != nil || !counts {
				return false, err
			}
		}
		_, won, err := s.use(ctx, found, session, s.now(), asOf)
		if err != nil {
			return false, fmt.Errorf("approval use: %w", err)
		}
		return won, nil
	}
	return false, nil
}

// firstCounting answers the first of rows that counts under spec and
// confirm, false when none does, and an error when the store cannot say
// whether one does.
func (s *Service) firstCounting(ctx context.Context, rows []store.Approval, spec policy.ApproveSpec, confirm bool) (Record, bool, error) {
	for _, row := range rows {
		rec := recordFromStore(row)
		counts, err := s.Counts(ctx, rec, spec, confirm)
		if err != nil {
			return Record{}, false, err
		}
		if counts {
			return rec, true, nil
		}
	}
	return Record{}, false, nil
}
