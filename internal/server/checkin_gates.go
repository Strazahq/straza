package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// gateRefusal is what a gate of a session's standing refused: the status
// and the sentence of the answer, and the login failure record the
// refusal writes. err is the store error the gate failed on, which the
// caller answers as an outage first when it is one. A zero code means the
// gate passed. The gates only judge, so a check-in answers a refusal with
// answerGate, and a rebuild of a cached subject reads only its reason.
type gateRefusal struct {
	code     int
	sentence string
	rec      authnFields
	err      error
}

// gateRefused answers a refusal with status code, sentence and the record
// rec, which carries reason.
func gateRefused(code int, sentence string, rec authnFields, reason string) gateRefusal {
	rec.Reason = reason
	return gateRefusal{code: code, sentence: sentence, rec: rec}
}

// answerGate answers the refusal no of a check-in on lane: a store outage
// as answerOutage answers it, with no record, and any other refusal with
// its one login failure record and its sentence. A user record that could
// not be read is logged at Warn first, because the refusal fails closed.
func (a *App) answerGate(w http.ResponseWriter, r *http.Request, lane string, no gateRefusal) {
	if no.err != nil && a.answerOutage(w, r, lane, no.err) {
		return
	}
	if no.sentence == unreadSessionUserMsg {
		a.log.Warn("session judgment: the user record could not be read, refused (fail closed)",
			"lane", lane, "user", no.rec.UserID, "session", no.rec.Session, "err", no.err)
	}
	a.emitAuthnLogin(r, "failure", no.rec)
	apiError(w, no.code, no.sentence)
}

// sessionDoor is what the gates after a check-in's credential judge: the
// credential lane via, the harness label the records carry, the harness
// name the request declared, the harness name the session is minted for,
// whether an ID token came with a proof, the user the credential named,
// and the session, the device and the key thumbprint the session holds,
// each empty when it holds none.
type sessionDoor struct {
	via, label        string
	declared, harness string
	proof             bool
	u                 store.User
	sessionID         string
	deviceID, cnf     string
}

// doorRefusal runs the gates every check-in lane passes once its credential
// named the user, in the order a check-in runs them, and answers the first
// refusal, a zero one when all pass. It reads the device row when the
// session holds a device.
func (a *App) doorRefusal(ctx context.Context, d sessionDoor) gateRefusal {
	rec := authnFields{Via: d.via, User: d.u.Username, UserID: d.u.ID, Harness: d.label}
	withSession := rec
	withSession.Session = d.sessionID
	// strazactl runs on an admin API token, so a check-in under its name is
	// refused on every lane once the credential named the user.
	if d.declared == strazactlHarness {
		return gateRefused(http.StatusForbidden, strazactlSignInMsg, withSession, strazactlSignInReason)
	}
	// The human clients' harness names open the admin plane and the decide
	// routes, so they are for people only, whatever credential is presented.
	if adminHarnesses[d.harness] && !personUser(d.u) {
		return gateRefused(http.StatusForbidden, fmt.Sprintf(
			"the user %s is %s, and only a person can open a %s session. Sign in as yourself in your own browser",
			d.u.Username, userTypeWord(d.u), d.harness), rec, "only a person can open a human client session")
	}
	if d.via == "id-token" {
		if sentence, reason := a.idTokenDoorRefusal(d.u, d.harness, d.proof); sentence != "" {
			return gateRefused(http.StatusForbidden, sentence, rec, reason)
		}
	}
	if d.deviceID == "" {
		return gateRefusal{}
	}
	// A device read that fails as an outage is answered as one: a 403 here
	// is terminal for the daemon, an outage is not.
	dev, err := a.store.Devices().GetByID(ctx, d.deviceID)
	if err != nil || dev.UserID != d.u.ID || dev.Status != "active" {
		no := gateRefused(http.StatusForbidden, "device not enrolled for this user", rec, "device not enrolled for this user")
		no.err = err
		return no
	}
	if code, sentence, reason := a.keyDeviceRefusal(dev, d.via, d.cnf, time.Now()); code != 0 {
		return gateRefused(code, sentence, withSession, reason)
	}
	// Judged before the attestation exemption, which a human client's name
	// would otherwise grant to a kit credential.
	if sentence, reason := deviceClientRefusal(dev, d.harness); sentence != "" {
		return gateRefused(http.StatusForbidden, sentence, withSession, reason)
	}
	return gateRefusal{}
}

// attestationRefusal is the attestation gate: below the profile's minimum
// attestation level a session gets no token (the enterprise default
// minimum is "managed"). The human clients are exempt so operators can
// always sign in to bootstrap the registry. Their surface is role-gated,
// and an unattested token is still barred from the data plane, because the
// gateway and /v1/decide enforce the same minimum from token claims.
func (a *App) attestationRefusal(d sessionDoor, level string) gateRefusal {
	minAtt := a.cfg.Governance.MinAttestation
	if minAtt == "" || adminHarnesses[d.harness] || config.AttestationRank(level) >= config.AttestationRank(minAtt) {
		return gateRefusal{}
	}
	return gateRefused(http.StatusForbidden,
		fmt.Sprintf("attestation level %q is below the required level %q. "+managedInstallStep, level, minAtt),
		authnFields{Via: d.via, User: d.u.Username, UserID: d.u.ID, Harness: d.label},
		fmt.Sprintf("attestation level %q is below the required level %q", level, minAtt))
}
