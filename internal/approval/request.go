package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
	"github.com/strazahq/straza/internal/store"
)

// Request intake: mint a pending record, or attach to the live one that already
// covers this call. The class picks both the row shape (hold = bounded blocking
// wait, ticket = day-scale decision window + post-approval grant) and the dedupe
// scope (session vs user).

// UnroutableError reports a request whose decider pool resolved entirely
// empty (revision 14): no roles, no usable sponsor, no requester lane. Such
// an approval would hold a record nobody is notified of and nobody but a
// console-watching admin could ever find, so the PEP denies it at request
// time instead, and Cause carries the words the calling agent sees: what
// failed to resolve, then the concrete fix.
type UnroutableError struct{ Cause string }

func (e *UnroutableError) Error() string { return "approval unroutable: " + e.Cause }

// ErrDeciderUnreadable reports that the store failed to read the requester
// or the sponsor, whose user records say who decides a new approval, for a
// reason other than a missing record. Request and Routable answer it wrapped
// with the store's error when no approver role carries the record. The PEP
// then fails closed as a service error and never as an *UnroutableError,
// because the fault leaves who decides unknown.
var ErrDeciderUnreadable = errors.New("approval deciders: a user record that says who decides could not be read")

// modeFor maps the PEP's decision marker onto the record's mode column. A
// sponsor-routed record that fell on its requester is a confirm record too:
// the same person decides alone, so every lane treats the two alike.
func modeFor(in RequestInput, requesterDecides bool) string {
	if in.Confirm || requesterDecides {
		return policy.ModeConfirm
	}
	return policy.ModeApprove
}

// bareApprove reports whether the rule carries NO decider signal at all: no
// roles, no decider kinds, not confirm, no selfApproval. Revision 14 gives
// such a rule the sponsor default: approval falls on the requester's
// accountable human unless the author said otherwise.
func bareApprove(in RequestInput) bool {
	return len(in.Spec.Roles) == 0 && len(in.Spec.Deciders) == 0 &&
		!in.Confirm && !in.Spec.SelfApproval
}

// asksSponsor reports whether the rule asks the requester's sponsor: it
// names the sponsor as a decider, or it is a bare approve.
func asksSponsor(in RequestInput) bool {
	return bareApprove(in) || slices.Contains(in.Spec.Deciders, policy.DeciderSponsor)
}

// resolveDeciders materializes the record's user-scoped decide pool at
// request time: the explicit decider KINDS (revision 13 approve.deciders,
// today only sponsor) plus the revision 14 sponsor DEFAULT for a bare
// approve. The sponsor decider means the person behind the agent. For a
// requester who has a sponsor that is the sponsor, who must exist, be active
// and not locked, not be an NHI (an agent sponsoring an agent is not
// accountability), and not be the requester (unless selfApproval declared
// exactly that intent). For a person with no sponsor it is the person:
// requesterDecides reports it, and the caller turns the record into a confirm
// record unless roles carry it. An agent with no sponsor has no person behind
// it. A resolution failure returns the empty pool plus a cause string; the
// caller decides whether roles still carry the record (warn-only) or nothing
// does (UnroutableError, revision 14: deny now, never hold a doomed record).
// A store fault on either read also returns ErrDeciderUnreadable wrapped in
// fault, while a missing requester or sponsor is a resolution failure.
func (s *Service) resolveDeciders(ctx context.Context, in RequestInput) (users []string, requesterDecides bool, cause string, fault error) {
	if !asksSponsor(in) {
		return nil, false, "", nil
	}
	requester, err := s.st.Users().GetByID(ctx, in.UserID)
	if err != nil {
		cause = fmt.Sprintf("requester %q could not be read (%v)", in.Username, err)
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, cause, nil
		}
		return nil, false, cause, fmt.Errorf("%w: requester %q: %w", ErrDeciderUnreadable, in.Username, err)
	}
	if requester.Sponsor == "" {
		if userIsNHI(requester) {
			return nil, false, fmt.Sprintf("agent %q has no sponsor", in.Username), nil
		}
		return nil, true, "", nil
	}
	su, err := s.st.Users().GetByUsername(ctx, requester.Sponsor)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, fmt.Sprintf("sponsor %q is not known to Straza (identity manager sync missing or stale)", requester.Sponsor), nil
	}
	if err != nil {
		return nil, false, fmt.Sprintf("sponsor %q could not be read (%v)", requester.Sponsor, err),
			fmt.Errorf("%w: sponsor %q: %w", ErrDeciderUnreadable, requester.Sponsor, err)
	}
	if su.Status != store.UserActive {
		return nil, false, fmt.Sprintf("sponsor %q is not an active user", requester.Sponsor), nil
	}
	if s.userBlocked(su.ID) {
		return nil, false, fmt.Sprintf("sponsor %q is locked", requester.Sponsor), nil
	}
	if userIsNHI(su) {
		return nil, false, fmt.Sprintf("sponsor %q is an AI agent or a service account, not a person", requester.Sponsor), nil
	}
	if su.ID == requester.ID && !in.Spec.SelfApproval {
		return nil, false, fmt.Sprintf("sponsor %q is the requester", su.Username), nil
	}
	return []string{su.Username}, false, "", nil
}

// deciders resolves the decide pool of a new record for in through
// resolveDeciders, and approver roles on the rule carry the record instead
// of the requester. A pool that comes out entirely empty answers an
// *UnroutableError and logs one warn line, or, when a store fault kept the
// requester or the sponsor from being read, the wrapped ErrDeciderUnreadable
// and no line, because the PEP logs its fail-closed deny once. cause is the
// failed sponsor half of a pool that roles still carry, which the caller
// logs.
func (s *Service) deciders(ctx context.Context, in RequestInput) (users []string, requesterDecides bool, cause string, err error) {
	users, requesterDecides, cause, fault := s.resolveDeciders(ctx, in)
	// A rule that also names approver roles asked for a second pair of eyes,
	// so the roles carry the record and it never becomes a self-confirmation.
	requesterDecides = requesterDecides && len(in.Spec.Roles) == 0
	if len(users) == 0 && len(in.Spec.Roles) == 0 && !in.Confirm && !in.Spec.SelfApproval && !requesterDecides {
		if fault != nil {
			// The fault leaves who decides unknown. The PEP fails closed on
			// it and counts it as a failure, apart from the routing errors.
			return nil, false, "", fault
		}
		// Revision 14: an entirely empty pool means nobody would ever be
		// notified and nobody but a console-watching admin could ever decide,
		// so the call is denied NOW with the cause instead of minting a record
		// that can only expire (a fleet must never wait on an approval nobody
		// will see). The PEP's decision audit carries the deny + reason; this
		// warn line and the server-side unroutable counter are the ops trail.
		if cause == "" {
			cause = "the rule names no approver"
		}
		s.log.Warn("approval unroutable; denied at request",
			"lane", in.Lane, "rule", in.RuleID, "user", in.Username, "cause", cause)
		return nil, false, cause, &UnroutableError{Cause: fmt.Sprintf(
			"%s, and rule %q names no approver roles. Fix: set the requester's sponsor to a person in your identity manager, or add approve.roles / approve.deciders to the rule",
			cause, in.RuleID)}
	}
	return users, requesterDecides, cause, nil
}

// Routable answers what Request would answer for in before it writes
// anything, and writes nothing itself: nil when the call would join a
// pending record or someone could decide a new one, an *UnroutableError
// with Request's cause when nobody could, and a store error otherwise: the
// lookup's, or ErrDeciderUnreadable wrapping the read of the requester or
// the sponsor. A new record over the request rate answers
// ErrTooManyRequests, and Routable spends nothing from that rate. It runs
// the same lookup first, as Request does. A nil answer does not promise the
// later Request, because the store, the sponsor or the rate can change in
// between.
func (s *Service) Routable(ctx context.Context, in RequestInput) error {
	if _, joins, err := s.openRequest(ctx, in); joins || err != nil {
		return err
	}
	if _, _, _, err := s.deciders(ctx, in); err != nil {
		return err
	}
	if !s.requestReady(in) {
		return ErrTooManyRequests
	}
	return nil
}

// Request creates (or dedupes onto) a pending record, then notifies + audits.
// The dedupe key is (rule, argvHash) among pending rows, scoped per class by
// findPendingDedupe: session for a hold, USER for a ticket. A hit returns the
// existing record WITHOUT re-notifying (no channel spam on retry), while it
// asks the people in's rule asks (joins). Any other pending record is closed
// as expired instead, and a new one asks the people the rule asks now. A new
// record over the request rate (rate.go) answers ErrTooManyRequests and
// writes nothing.
func (s *Service) Request(ctx context.Context, in RequestInput) (Record, error) {
	// Intake sanitation for the client/model-typed display strings. Postgres
	// rejects a raw NUL in any text value (SQLSTATE 22021: a justification
	// carrying one would turn this whole call into an unexplained fail-closed
	// deny, while sqlite stores the same bytes silently), and
	// these strings render on approver surfaces, where C0/bidi tricks can
	// make the displayed request differ from the real one. Neutralize escapes
	// all of that to inert visible ASCII and is a no-op on clean text; the
	// preview lane already arrives escaped, this pins the invariant at the
	// one place every caller shares. Username is deliberately untouched: it
	// is a server-verified identity field joined against users, not display
	// text, and escaping it would break those joins. The summary is one line,
	// so its line breaks and tabs are escaped too.
	in.Summary = clampDisplay(redact.NeutralizeLine(in.Summary))
	in.Justification = clampDisplay(redact.Neutralize(in.Justification))
	in.ArgsPreview = redact.Neutralize(in.ArgsPreview)
	open, joins, err := s.openRequest(ctx, in)
	if err != nil {
		return Record{}, err // the PEP logs once with the correlation id
	}
	if joins {
		s.log.Debug("approval request attached to pending", "component", "approval", "id", open.ID, "rule", in.RuleID)
		return *open, nil
	}

	users, requesterDecides, cause, err := s.deciders(ctx, in)
	if err != nil {
		return Record{}, err
	}
	if cause != "" {
		// Roles still carry the record; the failed sponsor half is warn-only.
		s.log.Warn("approval deciders: sponsor unresolved, roles carry the record",
			"rule", in.RuleID, "user", in.Username, "cause", cause)
	}
	// Past the dedupe, so a request that joins a pending record spends
	// nothing, and past the routing, so a request nobody could decide
	// spends nothing either. Both come before an outdated record is closed,
	// so it is closed only for a new one.
	if !s.allowRequest(in) {
		return Record{}, ErrTooManyRequests
	}

	now := s.now()
	row := store.Approval{
		ID:        uuid.Must(uuid.NewV7()).String(),
		SessionID: in.SessionID, UserID: in.UserID, Username: in.Username,
		RuleID: in.RuleID, SetName: in.SetName, ArgvHash: in.ArgvHash, Lane: in.Lane,
		Summary: in.Summary, Justification: in.Justification,
		ApproverRoles: in.Spec.Roles, ApproverUsers: users,
		SelfApproval: in.Spec.SelfApproval,
		Mode:         modeFor(in, requesterDecides),
		State:        string(StatePending), CreatedAt: now,
		ArgsPreview: in.ArgsPreview, ArgsTruncated: in.ArgsTruncated, ArgsBytes: in.ArgsBytes,
		Notify: in.Spec.Notify,
	}
	if in.Spec.Class == policy.ClassTicket {
		// Ticket: ExpiresAt is the day-scale DECISION window (createdAt +
		// ticketTTL) that sweepExpired/ClaimExpired flip past. The blocking-wait
		// knobs are inert, and there is NO grant window yet: a pending ticket is
		// never consumable; the grant materializes only on approval.
		ticketTTL := in.Spec.TicketTTLSeconds
		if ticketTTL <= 0 {
			ticketTTL = defaultTicketTTLSeconds
		}
		// Persist the configured post-approval consume window so Decide can
		// materialize grant_expires_at = decidedAt + grantTTL at approval time.
		// Without it, an approved ticket has no grant deadline
		// and is never consumable.
		grantTTL := in.Spec.GrantTTLSeconds
		if grantTTL <= 0 {
			grantTTL = defaultGrantTTLSeconds
		}
		row.Class = policy.ClassTicket
		row.ExpiresAt = now.Add(time.Duration(ticketTTL) * time.Second)
		row.GrantTTLSeconds = grantTTL
	} else {
		// Hold (default): unchanged (bounded blocking wait + retry-exemption TTL).
		timeout := in.Spec.TimeoutSeconds
		if timeout <= 0 {
			timeout = 90
		}
		ttl := in.Spec.RetryTTLSeconds
		if ttl <= 0 {
			ttl = 60
		}
		row.TimeoutSeconds = timeout
		row.RetryTTLSeconds = ttl
		row.ExpiresAt = now.Add(time.Duration(timeout) * time.Second)
	}
	// The insert and its request record run on a context the caller cannot
	// cancel, as the use of an approval does. A client that leaves while the
	// insert is in flight could otherwise commit a pending approval that no
	// record names and no approver hears of, while a retry can still use it.
	ctx = context.WithoutCancel(ctx)
	rec, joins, err := s.insertRequest(ctx, in, row, open)
	if err != nil || joins {
		// Nothing opened for this call, so it spends nothing.
		s.refundRequest(in)
		// The PEP maps any error here to a generic client-facing deny and
		// writes the ONE server-side record for it (a.failClosed: correlation
		// id, lane, rule, this op-wrapped cause). Logging here too would record
		// every fail-closed deny twice.
		return rec, err
	}
	// Debug, not Info, like every state-transition line: per-request volume, ids
	// only, never the justification or summary text.
	s.log.Debug("approval requested", "component", "approval", "id", rec.ID, "lane", in.Lane,
		"rule", in.RuleID, "user", in.Username, "mode", row.Mode, "class", row.Class)
	// Announce on every registered channel. Only on a genuinely NEW record;
	// the dedupe and conflict-adopt returns above never reach here, so a retry
	// never re-notifies (the no-spam-on-retry contract, channel-agnostic).
	s.notifyCreated(rec)
	return rec, nil
}

// insertTries is how often insertRequest tries. A try is lost only to a
// pending record that another caller opened first, and the next one joins or
// closes that record. A call that loses every try, because two replicas hold
// different policies at that moment, is denied fail-closed.
const insertTries = 3

// insertRequest inserts row, the new record of in, after closing outdated,
// the pending record in cannot join, nil when there is none. The row and its
// request record go in one transaction, so no pending row stands without its
// record. joins says that the answer is a record of another caller instead,
// which covers the call.
func (s *Service) insertRequest(ctx context.Context, in RequestInput, row store.Approval, outdated *Record) (rec Record, joins bool, err error) {
	ev, err := s.phaseEvent("request", recordFromStore(row), nil)
	if err != nil {
		return Record{}, false, fmt.Errorf("approval request-insert: %w", err)
	}
	for try := 1; ; try++ {
		if outdated != nil {
			decided, err := s.closeOutdated(ctx, *outdated, in)
			if err != nil {
				return Record{}, false, err
			}
			if decided != nil {
				return *decided, true, nil
			}
		}
		created, err := s.st.Approvals().Insert(ctx, row, ev)
		if err == nil {
			return recordFromStore(created), false, nil
		}
		if !errors.Is(err, store.ErrConflict) {
			// The insert may have committed although its answer was lost, and
			// a row that landed is this call's own record, which the approvers
			// have yet to hear of.
			rctx, cancel := afterCommit(ctx)
			defer cancel()
			if stored, readErr := s.st.Approvals().GetByID(rctx, row.ID); readErr == nil {
				return recordFromStore(stored), false, nil
			}
		}
		if !errors.Is(err, store.ErrConflict) || try == insertTries {
			return Record{}, false, fmt.Errorf("approval request-insert: %w", err)
		}
		// Lost a race on a partial unique index: idx_approvals_pending_key
		// between two pods of one session, or idx_approvals_pending_ticket_user
		// between two fresh sessions of one user. Either way the winner's
		// row is the one decision that covers this call: adopt it and return it
		// like any other dedupe hit. The loser surfaces no error and, because
		// Request returns then, never pushes or audits a second request. A
		// winner of a replica that still holds the old rule is outdated too.
		var open *Record
		if open, joins, err = s.openRequest(ctx, in); err != nil {
			return Record{}, false, err
		}
		if joins {
			s.log.Debug("approval request attached to pending", "component", "approval", "id", open.ID, "rule", in.RuleID)
			return *open, true, nil
		}
		outdated = open
	}
}

// closeOutdated closes the pending record rec, which the rule of in moved on
// from, as the expiry sweep closes one, and tells every other replica,
// because a call may wait on it there and its own timer runs until the
// record would have expired. Whoever resolved the record first keeps their
// answer, and it comes back when it answers the call of in: a denial, which
// blocks the call whoever the approvers are now, or an unused approval that
// counts under the rule, so nobody is asked twice. A record of the other
// class answers neither, because every lookup of a decision is by class.
func (s *Service) closeOutdated(ctx context.Context, rec Record, in RequestInput) (decided *Record, err error) {
	at := s.now()
	won, err := s.st.Approvals().ClosePending(ctx, rec.ID, at)
	if err != nil {
		return nil, fmt.Errorf("approval request-close: %w", err)
	}
	if won {
		s.log.Debug("approval request closed, its rule changed", "component", "approval", "id", rec.ID, "rule", rec.RuleID)
		s.broadcast(s.expired(ctx, rec, at), string(StateExpired), at)
		return nil, nil
	}
	row, err := s.st.Approvals().GetByID(ctx, rec.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approval request-close: %w", err)
	}
	after := recordFromStore(row)
	answers := after.State == StateDenied
	if after.State == StateApproved && after.ConsumedAt == nil {
		if answers, err = s.Counts(ctx, after, in.Spec, in.Confirm); err != nil {
			return nil, fmt.Errorf("approval request-close: %w", err)
		}
	}
	if !answers || after.Class != classOf(in.Spec) {
		return nil, nil
	}
	return &after, nil
}

// openRequest answers the pending record that covers the call of in, nil
// when there is none, and whether the call joins it: it has the class of
// in's rule, and it asks the people that rule asks.
func (s *Service) openRequest(ctx context.Context, in RequestInput) (open *Record, joins bool, err error) {
	row, err := s.findPendingDedupe(ctx, in, in.ArgvHash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("approval request-dedupe: %w", err)
	}
	rec := recordFromStore(row)
	if rec.Class != classOf(in.Spec) {
		return &rec, false, nil
	}
	if joins, err = s.joins(ctx, rec, in.Spec, in.Confirm); err != nil {
		return nil, false, fmt.Errorf("approval request-dedupe: %w", err)
	}
	return &rec, joins, nil
}

// classOf is the class of the records spec asks for, a hold unless it names
// a ticket.
func classOf(spec policy.ApproveSpec) string {
	if spec.Class == policy.ClassTicket {
		return policy.ClassTicket
	}
	return policy.ClassHold
}

// findPendingDedupe resolves the live pending record a repeat request must
// attach to, scoped the way that class is scoped:
//
//   - hold: session, rule, key (FindPendingByKey). A hold is a bounded
//     blocking wait belonging to one session; two sessions each get their own.
//   - ticket: user, rule, key (FindOpenTicketByUser). A ticket outlives its
//     session and the grant it produces is user-scoped, so a
//     fresh session re-raising the same call attaches to the ticket already in
//     front of a human instead of minting a duplicate and pushing again.
//
// The rule is the rule in its policy set, because a rule id is unique only
// inside one set, so a request under another set's rule of the same id
// raises its own record before that set's approvers. ErrNotFound (nothing
// to attach to) is the caller's signal to mint. Whether the call may join
// what this finds is openRequest's to say.
func (s *Service) findPendingDedupe(ctx context.Context, in RequestInput, key string) (store.Approval, error) {
	ofSession := func() (store.Approval, error) {
		return s.st.Approvals().FindPendingByKey(ctx, in.SessionID, in.SetName, in.RuleID, key)
	}
	ofPerson := func() (store.Approval, error) {
		return s.st.Approvals().FindOpenTicketByUser(ctx, in.UserID, in.SetName, in.RuleID, key)
	}
	// A rule that went from a hold to a ticket or back left the open record
	// in the other scope, so with nothing in its own the lookup looks there
	// too. FindPendingByKey finds a session's row of either class, and one of
	// the other class would refuse the new row by idx_approvals_pending_key.
	first, second := ofSession, ofPerson
	if classOf(in.Spec) == policy.ClassTicket {
		first, second = ofPerson, ofSession
	}
	row, err := first()
	if errors.Is(err, store.ErrNotFound) {
		return second()
	}
	return row, err
}
