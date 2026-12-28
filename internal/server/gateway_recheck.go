package server

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/policy"
)

// The refusals of a call that a person approved while it waited and whose
// access is gone by then. Each takes the approval's id first. The approval
// stays unused, because the check runs before the use. accessChangedMsg is
// for a caller whose session, roles, access rows or object cover no longer
// admit the call, accessDeniedMsg for a deny of a newer policy, whose reason
// it takes, accessOtherMsg for a call that needs another approval, because a
// newer policy holds it under another rule or asks other people,
// accessGiverMsg for an approval whose giver was disabled, locked or replaced
// as the sponsor, and the last two, which begin with accessUnreadHead, for a
// store that did not answer, with the time the approval can still be used and
// without any left.
const (
	accessChangedMsg = "Straza: approval %s was granted, but your access changed while the call waited, so the call did not run. " +
		"The approval was not used. Tell the user, and ask your Straza administrator if you still need this access."
	accessDeniedMsg = "Straza: approval %s was granted, but the policy changed while the call waited and now denies the call: %s " +
		"The call did not run, and the approval was not used."
	accessOtherMsg = "Straza: approval %s was granted, but the policy changed while the call waited and now asks for another approval. " +
		"The call did not run, and the approval was not used. Send the call again to ask for a new one."
	accessGiverMsg = "Straza: approval %s was granted, but the person who gave it may not decide this call any more. " +
		"The call did not run, and the approval was not used. Send the call again to ask for a new one."
	accessUnreadHead = "Straza: approval %s was granted, but the Straza server could not check your access again"
	accessUnreadMsg  = accessUnreadHead + ", so the call did not run. " +
		"Denied (fail-closed). The approval was not used: send the same call again within %s. " +
		"If this keeps happening, ask your Straza administrator to check the server's database connection."
	accessUnreadLateMsg = accessUnreadHead + ", so the call did not run. " +
		"Denied (fail-closed). The approval was not used. Send the call again to ask for a new approval."
)

// accessCheck checks the access of a held call again once a person approved
// its request rec, before the call uses the approval. It answers "" when
// the call may go on, or the sentence that refuses it.
type accessCheck func(rec approval.Record) string

// rechecked is what the check after an approval answered: the judgment the
// call goes on with, or the one the record of its refusal is built from,
// the session's entry the check read, which a tool of Straza's own goes on
// with, and the refusal's sentence, "" when the call may go on. blocked says
// that the refusal is a revoke's, which every door answers with HTTP 403.
// why is what an upload answers in place of a sentence that names a server
// (uploadWhy). A call that never waited has a judgment alone.
type rechecked struct {
	judged  judgedCall
	entry   *cachedSubject
	refusal string
	blocked bool
	why     string
}

// recheckCall decides the held call c again after a person approved its
// request rec, on what this server holds by now, because was, the decision
// that asked for the approval, is as old as the wait. The call goes on with
// the subject, the role, the object and the rule that allow it now. It
// repeats the steps of decideCall that read the caller, the access rows, the
// objects and the policy, and spends no rate, counts nothing and writes no
// record. It judges a call again with nothing changed too, because a set's
// Rego may read the clock. It reads the store only to rebuild a subject this
// server no longer holds for the session (subjectNow), and to hold the
// approval against its rule and the account of the person who gave it
// (approval.Counts). A call that sends files is checked again before the end
// of each of them, also one that needed no approval, whose rec is empty and
// never counts for a rule that asks by now.
func (a *App) recheckCall(ctx context.Context, c gatewayCall, was judgedCall, rec approval.Record) rechecked {
	refuse := func(j judgedCall, refusal string) rechecked { return rechecked{judged: j, refusal: refusal} }
	if a.denylist.blocked(c.claims) {
		return rechecked{judged: was, blocked: true, refusal: a.denylist.revokedMsg(c.claims, revokedSessionMsg, revokedIdentityMsg)}
	}
	changed := fmt.Sprintf(accessChangedMsg, rec.ID)
	e, ok := a.subjectNow(ctx, c.claims)
	if !ok {
		reason := a.subjects.missReason(c.claims.Session, c.claims.JTI)
		if !subjectUnread(reason) {
			return refuse(was, changed)
		}
		a.failClosed(ctx, "gateway", was.decision.RuleID, fmt.Errorf("the access of a held call could not be checked again after its approval, "+
			"because the subject of its session could not be read: %s", cmp.Or(reason, "no rebuild of it answered")))
		return refuse(was, accessUnreadReason(rec))
	}
	if e.facts.entraAgentID != c.claims.EntraAgentID {
		// The call would run as the Entra agent identity its token names,
		// which is no longer the caller's.
		return refuse(was, changed)
	}
	c.sub = e.sub
	// A server that was paused or stopped meanwhile has left the catalog,
	// which would read below as a change of the caller's access.
	if msg := a.unservedMsg(c.sub.Roles, c.serverOf(), false); msg != "" {
		return rechecked{judged: was, refusal: keptText(msg, rec.ID), why: uploadWhyServer}
	}
	if c.srv != nil {
		if c.srv = a.serverScopeFor(c.claims.Session, c.sub, c.srv.name); c.srv == nil {
			return refuse(was, changed)
		}
	}
	if c.grant != nil && !a.sameRepo(c.sub, c.grant) {
		return refuse(was, changed)
	}
	now, _, visible := a.findCall(c)
	if !visible {
		return refuse(was, changed)
	}
	now.object, now.pinned = a.objectCall(now.tier1, now.target, c.args)
	if hit := was.gate.Object; hit != nil && hit.Value != "" && now.object.Reach == was.object.Reach {
		// The gate reads one argument, whose value the first decision read.
		// It gets that one alone, because a waiting call is charged for its
		// body and not for a second parse of it (shrinkForWait).
		now.object.Args, _ = json.Marshal(map[string]string{now.object.Reach.Argument: hit.Value})
	}
	a.judgeCall(&now)
	if now.refusedObject() {
		return refuse(was, changed)
	}
	newer := now.cur.ID != was.cur.ID
	if now.decision.Effect == policy.EffectAllow && now.decision.Classify && !now.hidden && (!was.decision.Classify || newer) {
		// The classifier judges the event alone, so its verdict stands while
		// the same policy asks for it.
		now.decision = a.resolveClassify(ctx, "gateway", now.ev, now.decision)
	}
	// Under the policy of the first decision a deny or another rule comes
	// from the caller's changed access. A deny of a newer policy answers its
	// reason also when it hides the tool, because the caller saw the tool
	// before the wait. A tool hidden while the decision allows the call
	// reads as one the caller has no access to. A rule that still asks may
	// ask other people by now, or the person who approved may be locked, so
	// the approval must still count under it. One that does not is answered
	// with a sentence that asks for a new approval, because the caller's own
	// access is as it was. An approval that does not count under the rule of
	// the first decision either was lost by a change of the person who gave
	// it and not by the policy.
	switch d := now.decision; {
	case d.Effect != policy.EffectAllow && newer:
		return refuse(now, fmt.Sprintf(accessDeniedMsg, rec.ID, deniedSentence(d.Reason)))
	case d.Effect != policy.EffectAllow:
		return refuse(now, changed)
	case now.hidden:
		return refuse(was, changed)
	case d.Approve != nil:
		if rec.ID == "" || d.SetName != was.decision.SetName || d.RuleID != was.decision.RuleID {
			if !newer {
				return refuse(was, changed)
			}
			return refuse(now, fmt.Sprintf(accessOtherMsg, rec.ID))
		}
		counts, err := a.approval.Counts(ctx, rec, *d.Approve, d.Confirm)
		msg := accessGiverMsg
		if err == nil && !counts && newer {
			var before bool
			if before, err = a.approval.Counts(ctx, rec, *was.decision.Approve, was.decision.Confirm); before {
				msg = accessOtherMsg
			}
		}
		if err != nil {
			a.failClosed(ctx, "gateway", d.RuleID, err)
			return refuse(now, accessUnreadReason(rec))
		}
		if !counts {
			return refuse(now, fmt.Sprintf(msg, rec.ID))
		}
	}
	// A wait can last minutes, so the credential is looked for once more. An
	// upload has its credential already, holds it against the stored one
	// itself (unbacked), and goes on when a sign-in ran out on the way.
	if c.upload == nil {
		if err := a.credentialMissing(c, now); err != nil {
			return refuse(now, keptText(credentialText(err), rec.ID))
		}
	}
	return rechecked{judged: now, entry: &e}
}

// subjectUnread reports whether a rebuild that missed for reason failed to
// read the store, rather than reading there that the session has no access
// any more. A miss with no reason counts as one.
func subjectUnread(reason string) bool {
	switch reason {
	case "", reasonStoreOutage, reasonRolesFailed:
		return true
	}
	return false
}

// sameRepo reports whether the git URL of the grant request g still resolves
// for sub to what the grant names: the server, its address, the tool of the
// op, and the repo under its id.
func (a *App) sameRepo(sub policy.Subject, g *grantMode) bool {
	now, status, _ := a.resolveGit(sub, g.upstream)
	return status == http.StatusOK && now.app == g.repo.app && now.git.URL == g.repo.git.URL && now.git.Tool(g.op) == g.tool &&
		now.repo == g.repo.repo && now.typ == g.repo.typ && now.id == g.repo.id
}

// deniedSentence is the reason of a policy deny as policyRefusal words it,
// without its "Straza:" and as a whole sentence, for a refusal that quotes
// it.
func deniedSentence(reason string) string {
	text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(policyRefusal(reason)), "Straza:"))
	if strings.HasSuffix(text, ".") || strings.HasSuffix(text, "!") || strings.HasSuffix(text, "?") {
		return text
	}
	return text + "."
}

// accessUnreadReason is the fail-closed refusal of a held call whose subject
// this server could not read again. It gives the time a retry can still use
// the approval of rec when a second or more is left.
func accessUnreadReason(rec approval.Record) string {
	if rec.GrantExpiresAt != nil {
		if left := time.Until(*rec.GrantExpiresAt).Truncate(time.Second); left >= time.Second {
			return fmt.Sprintf(accessUnreadMsg, rec.ID, humanDuration(left))
		}
	}
	return fmt.Sprintf(accessUnreadLateMsg, rec.ID)
}
