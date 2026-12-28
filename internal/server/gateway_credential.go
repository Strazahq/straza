package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// unusedMsg refuses a call that a person approved while it waited and whose
// server or credential is gone by then. keptText fills in the words of
// that refusal and the approval's id. The approval stays unused.
const unusedMsg = "%s. The call did not run, and approval %s was not used."

func keptText(refusal, approvalID string) string {
	return fmt.Sprintf(unusedMsg, strings.TrimSuffix(refusal, "."), approvalID)
}

// credentialCaller is the caller that the credential of a call through role
// is resolved for. Every field comes from the verified session and none from
// the request. The Entra agent id is the token's eai claim, which
// gatewayAuth matched with the cached subject that sub came from, so the
// call runs as the identity it was decided for even if that subject is
// dropped now.
func credentialCaller(claims authn.Claims, sub policy.Subject, role string) manager.Caller {
	return manager.Caller{
		UserID: claims.Subject, User: sub.User, GrantingRole: role,
		Agent: sub.UserType == store.UserTypeAgent, Sponsor: sub.Sponsor, SponsorID: sub.SponsorID,
		Session: claims.Session, EntraAgentID: claims.EntraAgentID,
	}
}

// credentialMissing answers the refusal of the credential step (callTool)
// for the judged call j of c, when this server's memory tells it, so that no
// person is asked to approve a call that cannot run. It fetches no token, so
// a token address can still refuse the call after the approval. A tool of
// Straza's own and a git grant carry no credential.
func (a *App) credentialMissing(c gatewayCall, j judgedCall) error {
	if c.grant != nil || j.target.app == nativeAppName {
		return nil
	}
	res, err := a.manager.CredentialReady(j.target.app, credentialCaller(c.claims, j.sub, j.target.role))
	if err != nil {
		return err
	}
	return a.sponsorBlocked(j.sub, j.target.app, res)
}

// sponsorBlocked is the refusal of an agent's call to server whose
// credential res is its sponsor's row while the denylist blocks that
// sponsor, nil for any other. A lock leaves the sponsor's status active, and
// the cached subject names the sponsor until the agent checks in again, so a
// lock or a disable must bite here, on every call.
func (a *App) sponsorBlocked(sub policy.Subject, server string, res manager.Resolved) error {
	if res.Source == manager.SourceSponsor && a.denylist.userBlocked(res.Owner) {
		return blockedSponsorRefusal(sub, server)
	}
	return nil
}

// credentialText is the refusal err of a credential as a tool result says
// it, with the prefix of Straza's refusals.
func credentialText(err error) string {
	if text := err.Error(); strings.HasPrefix(text, "Straza:") {
		return text
	}
	return "Straza: " + err.Error()
}

// refuseCredential answers the call id of the server app whose credential
// err refused, and whose one record entered the queue when audited is set.
func (a *App) refuseCredential(w http.ResponseWriter, r *http.Request, id json.RawMessage, srv *serverScope, app string, err error, audited bool) {
	if srv != nil {
		// On a server endpoint the refusal is a tool result, so a person
		// in a view reads the sentence that says how to connect.
		text := credentialText(err)
		writeRPCResult(w, id, toolRefusal(text, srv, deniedSlot(text, audited, "")))
		return
	}
	a.rpcFail(w, r, id, -32000, fmt.Sprintf(credentialRefusedMsg, app, sentenceOf(err)), err, credentialRefusedLevel(err))
}
