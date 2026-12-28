package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
	"github.com/strazahq/straza/internal/store"
)

// resolveApproveHook resolves a `mode: approve` allow on the HOOK lane
// (request-then-retry; the gateway lane's blocking gateApprove lives in
// gateway_approve.go). It first uses the approval a prior human decision left
// for the SAME call (person, session, rule, event key) inside its use window,
// once, on any replica; on a hit the retry allows with the approved-by
// reason. While a person's denial of the same call stands inside the hold's
// decision window, it denies with who denied it and opens nothing.
// Otherwise it creates (or dedupes onto) a pending record and answers
// deny-with-reference so the model retries after a human approves. in is
// the tool input the client sent beside a classified tool's event, nil when
// it sent none. Any approval-service error denies with the fail-closed
// reason. It never blocks.
func (a *App) resolveApproveHook(ctx context.Context, claims authn.Claims, sub policy.Subject, ev policy.Event, in *ToolInput, decision policy.Decision) (policy.Decision, string) {
	input, refusal, err := a.hookInput(ctx, claims, ev, in)
	if err != nil {
		a.failClosed(ctx, "hook", decision.RuleID, err)
		return storeDownApproveDeny(decision.RuleID, decision.SetName), ""
	}
	if refusal != "" {
		return policy.Decision{Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName, Reason: refusal}, ""
	}
	// Fingerprint: the v2 key (per-rule binding; canonicalized mcp args when
	// the client forwarded them, the tool alone when it did not;
	// a classified tool's paths, harness tool and input digest).
	// Ambiguous args have no fingerprint: deny fail-closed.
	key, err := approval.EventKeyV2(ev, decision.Approve.Binding, input)
	if err != nil {
		a.failClosed(ctx, "hook", decision.RuleID, err)
		return policy.Decision{
			Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName,
			Reason: "Straza: " + fingerprintUnavailableReason(err),
		}, ""
	}
	// Preview the concrete call now (the one moment the hook payload is in
	// hand): shell commands preview via the redacted command path, forwarded
	// mcp args via the same bounded preview the gateway lane uses, a
	// draft_submit as its digest, and an unclassified tool's forwarded args
	// the same way, since the key binds them; a call of the five kinds, and a
	// shell call whose key binds its input, shows what its key binds; the
	// knob-off case returns empties.
	prev := a.commandArgsPreview(ev.Command)
	switch {
	case (ev.Tool == policy.ToolMCPCall || ev.Tool == policy.ToolOther) && ev.Args != nil:
		prev = a.callPreview(ev.App, ev.ToolName, ev.Args)
	case bindsCall(ev), input.Shown != "":
		prev = a.localToolPreview(ev, in, input.Shown != "")
	}
	// Ticket class takes a different lane: never block, cash a grant that
	// follows the person rather than the session, or open/attach the one
	// pending ticket and deny-with-ticket.
	if decision.Approve.Class == policy.ClassTicket {
		return a.resolveTicketHook(ctx, claims, sub, ev, decision, key, prev)
	}

	if rec, ok, err := a.approval.ConsumeHold(ctx, claims.Subject, claims.Session, decision.SetName, decision.RuleID, key, *decision.Approve, decision.Confirm); err != nil {
		a.failClosed(ctx, "hook", decision.RuleID, err)
		return storeDownApproveDeny(decision.RuleID, decision.SetName), ""
	} else if ok {
		if reason, run := a.afterUse(ctx, "hook", decision.RuleID, rec.ID); !run {
			return policy.Decision{Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName, Reason: reason}, rec.ID
		}
		verb := "approved"
		if rec.Mode == policy.ModeConfirm {
			verb = "confirmed"
		}
		return policy.Decision{
			Effect: policy.EffectAllow, RuleID: decision.RuleID, SetName: decision.SetName,
			Reason:      fmt.Sprintf("Straza: %s by %s (ref %s)", verb, rec.DecidedByName, rec.ID),
			Obligations: decision.Obligations,
		}, rec.ID
	}
	// The gateway lane tells a held call that a person denied it. This lane
	// cannot hold the call, so while that denial stands inside the hold's
	// decision window it refuses the retry rather than ask the person again.
	if rec, ok, err := a.approval.DeniedHoldWithinWindow(ctx, claims.Subject, claims.Session, decision.SetName, decision.RuleID, key); err != nil {
		a.failClosed(ctx, "hook", decision.RuleID, err)
		return storeDownApproveDeny(decision.RuleID, decision.SetName), ""
	} else if ok {
		return policy.Decision{
			Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName,
			Reason: holdDeniedFinalReason(rec),
		}, rec.ID
	}

	username := claims.Subject
	if sub.User != "" {
		username = sub.User
	}
	rec, err := a.approval.Request(ctx, approval.RequestInput{
		SessionID: claims.Session, UserID: claims.Subject, Username: username,
		RuleID: decision.RuleID, SetName: decision.SetName,
		ArgvHash: key, Lane: "hook",
		Summary:     approveSummary(ev),
		ArgsPreview: prev.preview, ArgsTruncated: prev.truncated, ArgsBytes: prev.bytes,
		Spec:    *decision.Approve,
		Confirm: decision.Confirm,
	})
	if err != nil {
		return a.approveRequestDeny(ctx, err, decision.RuleID, decision.SetName), ""
	}
	if rec.State == approval.StateDenied {
		// A person denied it while Request was closing it for a changed rule.
		return policy.Decision{
			Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName,
			Reason: holdDeniedFinalReason(rec),
		}, rec.ID
	}
	if rec.Mode == policy.ModeConfirm {
		// The record, not the rule, says who decides: a sponsor-routed rule
		// lands on a person with no sponsor as a confirm record.
		wait := fmt.Sprintf("retry after it is confirmed (ref %s)", rec.ID)
		if a.awaitToolVisible(sub) {
			wait = fmt.Sprintf("wait for it with the straza__approval_await tool, then retry (ref %s)", rec.ID)
		}
		return policy.Decision{
			Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName,
			Reason: fmt.Sprintf("Straza: this call needs the requester's confirmation, on %s; %s", a.confirmSurfacesHint(), wait),
		}, rec.ID
	}
	wait := fmt.Sprintf("Retry this exact call after approval (ref %s)", rec.ID)
	if a.awaitToolVisible(sub) {
		wait = fmt.Sprintf("Wait for the decision with the straza__approval_await tool, then retry (ref %s)", rec.ID)
	}
	return policy.Decision{
		Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName,
		Reason: fmt.Sprintf("Straza: approval requested (%s); a person decides on %s. %s", approvalNotifiedClause(rec), a.approvalSurfacesHint(), wait),
	}, rec.ID
}

// approvalNotifiedClause words WHO the fresh record announced to, matching
// its real persisted routing (revision 14): the user-scoped pool
// person-first, roles after, and the straza-admin fallback named only on the
// one lane that still reaches it (a selfApproval rule with no pool, where
// admins keep decide rights and the announce).
func approvalNotifiedClause(rec approval.Record) string {
	users := strings.Join(rec.ApproverUsers, ", ")
	roles := strings.Join(rec.ApproverRoles, ",")
	switch {
	case users != "" && roles != "":
		return fmt.Sprintf("notified %s and roles [%s]", users, roles)
	case users != "":
		return "notified " + users
	case roles != "":
		return fmt.Sprintf("notified roles [%s]", roles)
	default:
		return fmt.Sprintf("notified roles [%s]", approval.AdminFallbackRole)
	}
}

// resolveTicketHook is the hook-lane ticket resolver (class: ticket). It never
// blocks: it consumes a live grant bound to the requester, the deciding rule
// and the fingerprint (any session, plan-gate) for an allow-once; else, if a
// human already denied the latest ticket for this exact call and its decision
// window is still open, it denies FINAL without opening a new row, otherwise
// opens/dedupes the one pending ticket and returns a deny-with-ticket the
// model can act on. A store
// error denies fail-closed. An expired or past-window prior ticket is neither
// consumable nor deny-final, so a fresh call simply opens a new ticket.
func (a *App) resolveTicketHook(ctx context.Context, claims authn.Claims, sub policy.Subject, ev policy.Event, decision policy.Decision, key string, prev argsPreview) (policy.Decision, string) {
	// An error on the lookup denies: uncertainty never opens a ticket.
	if rec, ok, err := a.approval.ConsumeGrant(ctx, claims.Subject, decision.SetName, decision.RuleID, key, claims.Session, *decision.Approve, decision.Confirm); err != nil {
		a.failClosed(ctx, "hook", decision.RuleID, err)
		return storeDownApproveDeny(decision.RuleID, decision.SetName), ""
	} else if ok {
		if reason, run := a.afterUse(ctx, "hook", decision.RuleID, rec.ID); !run {
			return policy.Decision{Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName, Reason: reason}, rec.ID
		}
		return policy.Decision{
			Effect: policy.EffectAllow, RuleID: decision.RuleID, SetName: decision.SetName,
			Reason:      ticketApprovedReason(rec),
			Obligations: decision.Obligations,
		}, rec.ID
	}

	// Terminal deny-final: the latest ticket for this call was denied and its
	// window is still open. Stay blocked rather than re-ask the approvers.
	if rec, ok, err := a.approval.DeniedTicketWithinWindow(ctx, claims.Subject, decision.SetName, decision.RuleID, key); err != nil {
		a.failClosed(ctx, "hook", decision.RuleID, err)
		return failClosedApproveDeny(decision.RuleID, decision.SetName), ""
	} else if ok {
		return policy.Decision{
			Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName,
			Reason: ticketDeniedFinalReason(rec),
		}, rec.ID
	}

	username := claims.Subject
	if sub.User != "" {
		username = sub.User
	}
	rec, err := a.approval.Request(ctx, approval.RequestInput{
		SessionID: claims.Session, UserID: claims.Subject, Username: username,
		RuleID: decision.RuleID, SetName: decision.SetName,
		ArgvHash: key, Lane: "hook",
		Summary:     approveSummary(ev),
		ArgsPreview: prev.preview, ArgsTruncated: prev.truncated, ArgsBytes: prev.bytes,
		Spec:    *decision.Approve,
		Confirm: decision.Confirm,
	})
	if err != nil {
		return a.approveRequestDeny(ctx, err, decision.RuleID, decision.SetName), ""
	}
	reason := a.ticketPendingReason(rec, decision.Approve.TicketTTLSeconds, a.awaitToolVisible(sub))
	if rec.State == approval.StateDenied {
		// A person denied it while Request was closing it for a changed rule.
		reason = ticketDeniedFinalReason(rec)
	}
	return policy.Decision{Effect: policy.EffectDeny, RuleID: decision.RuleID, SetName: decision.SetName, Reason: reason}, rec.ID
}

// failClosedApproveDeny is the hook lane's fail-closed deny for an
// approval-service error on the ticket's deny-final lookup, byte-identical to
// the gateway lane's.
func failClosedApproveDeny(ruleID, setName string) policy.Decision {
	return policy.Decision{
		Effect: policy.EffectDeny, RuleID: ruleID, SetName: setName,
		Reason: "Straza: approval service error. Denied (fail-closed)",
	}
}

// approvalStoreDownReason is the fail-closed deny on either lane, for a hold
// and a ticket alike, when the server cannot reach its database to look up or
// use an approval before any request opens.
const approvalStoreDownReason = "Straza: this call needs an approval, and the Straza server could not reach its database to check for one, so the call did not run. Denied (fail-closed). Try the call once more in a minute. If it is denied again, tell the user to ask the Straza administrator to check the server's database connection."

// storeDownApproveDeny is approvalStoreDownReason in policy.Decision shape
// (the hook lane).
func storeDownApproveDeny(ruleID, setName string) policy.Decision {
	return policy.Decision{
		Effect: policy.EffectDeny, RuleID: ruleID, SetName: setName,
		Reason: approvalStoreDownReason,
	}
}

// approvalDeciderUnreadReason is the fail-closed deny on every lane when the
// store failed to read the user record of the requester or the sponsor,
// which says who decides a new approval (approval.ErrDeciderUnreadable).
const approvalDeciderUnreadReason = "Straza: this call needs an approval, and Straza could not read the user record that says who decides it, so the call did not run. Denied (fail-closed). Try the call once more in a minute. If it is denied again, tell the user to ask the Straza administrator to check the strazad log."

// approvalRateReason is the deny on every lane when a call needs a new
// approval and its session or its person is over the approval service's
// request rate (approval.ErrTooManyRequests). It is a decision, not a
// failure, so it writes no fail-closed record.
const approvalRateReason = "Straza: this call needs a new approval request, and too many were opened for this session or this user in the last minute, so none was opened and no person was asked. Wait a minute, then try again. If it is refused again, tell the user."

// approveRequestDenyReason maps a Request() error onto the PEP deny words,
// shared by all three surfaces (hook, gateway, native) so the lanes cannot
// drift. An UnroutableError (revision 14: no roles, no usable sponsor)
// carries its cause and fix to the calling agent and bumps the unroutable
// counter. A failed read of who decides answers approvalDeciderUnreadReason,
// the request rate answers approvalRateReason, and anything else stays the
// generic fail-closed service error.
func (a *App) approveRequestDenyReason(err error) string {
	var un *approval.UnroutableError
	if errors.As(err, &un) {
		a.metrics.UnroutableInc()
		return "Straza: approval cannot be routed: " + un.Cause + ". Denied (fail-closed)"
	}
	if errors.Is(err, approval.ErrDeciderUnreadable) {
		return approvalDeciderUnreadReason
	}
	if errors.Is(err, approval.ErrTooManyRequests) {
		return approvalRateReason
	}
	return "Straza: approval service error. Denied (fail-closed)"
}

// approveRequestRefused answers the deny words for err from Request or
// Routable on lane, after writing the fail-closed record a failure owes. A
// refusal for the request rate is a decision and writes none.
func (a *App) approveRequestRefused(ctx context.Context, lane, ruleID string, err error) string {
	if !errors.Is(err, approval.ErrTooManyRequests) {
		a.failClosed(ctx, lane, ruleID, err)
	}
	return a.approveRequestDenyReason(err)
}

// approveRequestDeny is approveRequestDenyReason in policy.Decision shape
// (the hook lanes); it also writes the one fail-closed Error record for the
// service-error case (an UnroutableError or the request rate is a decision:
// no record).
func (a *App) approveRequestDeny(ctx context.Context, err error, ruleID, setName string) policy.Decision {
	return policy.Decision{
		Effect: policy.EffectDeny, RuleID: ruleID, SetName: setName,
		Reason: a.approveRequestRefused(ctx, "hook", ruleID, err),
	}
}

// awaitToolVisible mirrors the catalog overlay's visibility probe for the
// native await tool (buildOverlay: policy authorization is the native tools'
// only visibility gate; there is no binding row). Pending reasons name
// straza__approval_await only when this holds: for a session whose policy
// hides the straza app the instruction is a dead affordance. In-memory
// snapshot probe, request-path safe.
func (a *App) awaitToolVisible(sub policy.Subject) bool {
	if a.snapshots == nil {
		return false
	}
	eng := a.snapshots.Current().Engine
	if eng == nil {
		return false
	}
	d := eng.Evaluate(policy.Event{
		Kind: policy.EventToolPre, Tool: policy.ToolMCPCall,
		App: nativeAppName, ToolName: nativeToolApprovalAwait,
	}, sub)
	return d.Effect == policy.EffectAllow
}

// approvalSurfacesHint names where a human can decide, the self-service
// page first: it is the only self-serve surface (the console is admin-scoped
// and often VPN-bound; a phone may not be enrolled). The page rides the main
// listener, so publicUrl is its base; an unset publicUrl degrades to the bare
// path.
func (a *App) approvalSurfacesHint() string {
	return "the self-service page (" + a.approvalsPage() + "), the console, or an enrolled phone"
}

// confirmSurfacesHint names where a requester can confirm their own call.
// With approval.unsignedOwnDecisions off only a device that signs decides
// it, so the console is left out.
func (a *App) confirmSurfacesHint() string {
	if a.cfg.Approval.UnsignedOwnDecisions {
		return a.approvalSurfacesHint()
	}
	return "the requester's enrolled phone, or Approvals on the self-service page (" + a.approvalsPage() + ") in a browser set up to approve"
}

// surfacesHintFor names where rec can be decided: a confirm record is its
// requester's own, so it takes confirmSurfacesHint, and every other record
// takes approvalSurfacesHint.
func (a *App) surfacesHintFor(rec approval.Record) string {
	if rec.Mode == policy.ModeConfirm {
		return a.confirmSurfacesHint()
	}
	return a.approvalSurfacesHint()
}

// selfServicePage is the self-service page's address as a person can open
// it: under publicUrl when that is set, else the bare path.
func (a *App) selfServicePage() string {
	if u := strings.TrimRight(a.cfg.Server.PublicURL, "/"); u != "" {
		return u + "/self-service/"
	}
	return "/self-service/"
}

// ticketPendingReason is the deny-with-ticket reason for a ticket-class rule
// with no live grant: it names the ref, the day-scale decision window, and
// where a human decides (surfacesHintFor), and tells the model how to
// wait with the native straza__approval_await tool only when nameAwait says
// the caller can see it: this session's policy exposes it
// (awaitToolVisible), and on the gateway the endpoint lists it.
// Harness-agnostic plain instruction, shared by both PEP lanes so they
// never drift.
func (a *App) ticketPendingReason(rec approval.Record, ticketTTLSeconds int, nameAwait bool) string {
	ref := rec.ID
	window := humanDuration(time.Duration(ticketTTLSeconds) * time.Second)
	if nameAwait {
		return fmt.Sprintf(
			"Straza: approval ticket %s is pending. A person decides within %s, on %s. Wait for the decision with the straza__approval_await tool (ref %s), or retry this exact call after approval; it fails if denied or expired.",
			ref, window, a.surfacesHintFor(rec), ref)
	}
	return fmt.Sprintf(
		"Straza: approval ticket %s is pending. A person decides within %s, on %s. Retry this exact call after approval; it fails if denied or expired.",
		ref, window, a.surfacesHintFor(rec))
}

// humanDuration renders a decision window in words for a reason a person
// reads: "90 seconds", "2 minutes", "1 hour 30 minutes", "24 hours". Windows
// under two minutes stay in seconds so a short window keeps its exact count.
// Fractions of a second are dropped, since windows are configured in seconds.
func humanDuration(d time.Duration) string {
	unit := func(n int, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return fmt.Sprintf("%d %ss", n, name)
	}
	total := int(d / time.Second)
	if total < 120 {
		return unit(total, "second")
	}
	hours, rest := total/3600, total%3600
	minutes, seconds := rest/60, rest%60
	var parts []string
	if hours > 0 {
		parts = append(parts, unit(hours, "hour"))
	}
	if minutes > 0 {
		parts = append(parts, unit(minutes, "minute"))
	}
	if seconds > 0 {
		parts = append(parts, unit(seconds, "second"))
	}
	return strings.Join(parts, " ")
}

// ticketApprovedReason is the allow-once reason when a ticket grant is cashed.
func ticketApprovedReason(rec approval.Record) string {
	who := rec.DecidedByName
	if who == "" {
		who = "an approver"
	}
	return fmt.Sprintf("Straza: approved by %s. Ticket %s consumed (allow once)", who, rec.ID)
}

// ticketDeniedFinalReason is the terminal deny-final reason: a human denied the
// latest ticket for this exact call and its decision window is still open, so
// the call stays blocked (no fresh ticket) until that window closes. Shared by
// both PEP lanes so they never drift.
func ticketDeniedFinalReason(rec approval.Record) string {
	who := rec.DecidedByName
	if who == "" {
		who = "an approver"
	}
	return deniedWith(fmt.Sprintf(
		ticketDeniedHead+"%s was denied by %s; this call stays denied until %s",
		rec.ID, who, rec.ExpiresAt.UTC().Format(time.RFC3339)), rec)
}

// ticketDeniedHead begins the refusal of a call whose ticket a person denied.
const ticketDeniedHead = "Straza: ticket "

// holdDeniedFinalReason is the hook lane's refusal of a retry while a
// person's denial of the same hold stands: who denied it, the approval, and
// until when the same call stays denied. It opens like the gateway lane's
// answer to a held call that was denied, and it names the next step,
// because a model that retries the same call only meets the same denial.
func holdDeniedFinalReason(rec approval.Record) string {
	who := rec.DecidedByName
	if who == "" {
		who = "an approver"
	}
	return deniedWith(fmt.Sprintf("Straza: approval denied by %s (ref %s). A person denied this exact call, so it did not run, "+
		"and the same call stays denied until %s. Change the call, or tell the user that it was denied.",
		who, rec.ID, rec.ExpiresAt.UTC().Format(time.RFC3339)), rec)
}

// approveSummary is the human-facing label for an approval card: it names the
// action WITHOUT leaking argument/transcript detail beyond the tool identity
// (privacy rule). The hook lane has no schema for a justification, so the
// summary carries the command context: bounded, redacted, and display-safe
// (the fuller redacted view rides args_preview).
func approveSummary(ev policy.Event) string {
	switch ev.Tool {
	case policy.ToolMCPCall:
		return "mcp.call " + ev.App + ":" + ev.ToolName
	case policy.ToolShellExec:
		return "shell.exec: " + clampShellSummary(ev.Command)
	case policy.ToolOther:
		if ev.ToolName != "" {
			return "other: " + ev.ToolName
		}
		return ev.Tool
	default:
		s, paths := ev.Tool, ev.Paths
		switch ev.Tool {
		case policy.ToolFileRead, policy.ToolFileWrite, policy.ToolFileEdit:
			paths = approval.ShownPaths(ev)
		}
		// A web fetch names its address. Its password and a token in it are
		// masked as the preview masks them, each path alone, so that no mask
		// takes out the paths between two halves of a key block.
		shown := make([]string, len(paths))
		for i, p := range paths {
			shown[i] = redact.Shown(redact.URLPasswords(p))
		}
		if len(shown) > 0 {
			s += ": " + strings.Join(shown, ", ")
		}
		return s
	}
}

// kitHarness is the harness name of a Python kit session. The kit sends its
// own summary of a framework call and not the call's input, so no approval
// key of such a session binds an input.
const kitHarness = "python-sdk"

// inputRelease is the first release whose hook client sends a classified
// tool's input beside its event.
var inputRelease = [3]int{2, 2, 0}

// approvalOldClientReason is the hook lane's deny of a held call of the five
// kinds from a hook client before 2.2.0, which sends no input, so no
// approval could be tied to the call. It is a decision about the client, so
// it writes no fail-closed record.
const approvalOldClientReason = "Straza: this call needs an approval, but the Straza client on this machine is older than 2.2.0 and does not send the call's input, so an approval could not be tied to this exact call and the call did not run. Denied (fail-closed). Tell the user to update Straza on this machine to version 2.2.0 or later."

// approvalBadHashReason is the hook lane's deny of a held call whose client
// sent a shortened input under a hash that is not "sha256:" and 64 lowercase
// hex digits. The model cannot fix it, and it writes no fail-closed record.
const approvalBadHashReason = "Straza: this call needs an approval, but the Straza client sent a malformed hash of the call's input, so no approval could be tied to this exact call and the call did not run. Denied (fail-closed). Tell the user to reinstall or update the Straza client on this machine."

// approvalSessionGoneReason is the hook lane's deny of a held call whose
// session has no row any more, so its client version cannot be read. The
// database answered, so it writes no fail-closed record.
const approvalSessionGoneReason = "Straza: this call needs an approval, but its session is not known to the server any more, so the call did not run. Denied (fail-closed). Start a new session and make the call again."

// bindsCall reports whether ev is of the five kinds whose approval key binds
// the paths or folder of the call and its whole input.
func bindsCall(ev policy.Event) bool {
	return approval.LocalCallKind(ev.Tool)
}

// hookInput answers the input digest the approval key of ev binds, from the
// tool input in that the client sent beside the event, or the sentence that
// refuses the call. Only an event whose key binds an input reads in, and
// never one of a Python kit session. A call of the five kinds with no input
// from a hook client before 2.2.0 is refused, after a read of the session's
// client version, and so is one whose session has no row any more. err
// reports that the read failed.
func (a *App) hookInput(ctx context.Context, claims authn.Claims, ev policy.Event, in *ToolInput) (digest approval.Input, refusal string, err error) {
	if harness, _, _ := strings.Cut(claims.Harness, "/"); !approval.BindsInput(ev) || harness == kitHarness {
		return approval.Input{}, "", nil
	}
	if in != nil {
		if d, ok := inputDigest(in); ok {
			return d, "", nil
		}
		return approval.Input{}, approvalBadHashReason, nil
	}
	if !bindsCall(ev) {
		return approval.Input{}, "", nil
	}
	ses, err := a.store.Sessions().GetByID(ctx, claims.Session)
	if errors.Is(err, store.ErrNotFound) {
		return approval.Input{}, approvalSessionGoneReason, nil
	}
	if err != nil {
		return approval.Input{}, "", err
	}
	if releaseBefore(ses.ClientVersion, inputRelease) {
		return approval.Input{}, approvalOldClientReason, nil
	}
	return approval.Input{}, "", nil
}

// inputDigest answers what the approval key binds of in: "sha256:" and the
// hex SHA-256 of the text the server received and its preview shows, and
// beside it the client's hash of the whole input when the client sent the
// text shortened. The server cannot check that hash against a text it never
// received, so it never binds the hash alone. ok is false for a hash that is
// not "sha256:" and 64 lowercase hex digits.
func inputDigest(in *ToolInput) (digest approval.Input, ok bool) {
	sum := sha256.Sum256([]byte(in.Text))
	digest.Shown = "sha256:" + hex.EncodeToString(sum[:])
	if in.Hash == "" {
		return digest, true
	}
	h, tagged := strings.CutPrefix(in.Hash, "sha256:")
	if !tagged || len(h) != 2*sha256.Size || strings.Trim(h, "0123456789abcdef") != "" {
		return approval.Input{}, false
	}
	digest.Hash = in.Hash
	return digest, true
}

// releaseBefore reports whether v names a release older than r, such as
// 2.1.0 or v2.1.0. A version that is not a release, a build between
// releases or no version at all, is not.
func releaseBefore(v string, r [3]int) bool {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	var got [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || strings.Trim(p, "0123456789") != "" {
			return false
		}
		got[i] = n
	}
	return slices.Compare(got[:], r[:]) < 0
}
