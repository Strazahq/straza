package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/dpop"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// Client identifiers accepted as ID-token audiences (the client_id used in
// the device flow). "console" is the embedded web console.
var allowedAudiences = []string{"straza", "strazactl", "console"} // "straza" (the enforcement kit / headless NHI audience), "strazactl", and the embedded console.

// handleIdPDiscovery is the login-discovery document: it tells
// clients (straza enroll, the console) which OIDC
// issuer to sign in at, the lowest sign-in a person's key enrollment needs
// in min_sign_in, and in loopback_port the fixed port of a browser
// sign-in's redirect when oidc.loopbackPort sets one. Enterprise: the external
// IdP (interactive login happens at the IdP, strazad only verifies the
// resulting ID token). Standalone: the built-in issuer, even when
// an external issuer is additionally configured for server-side federation;
// deterministic beats clever (the bootstrap admin has no IdP
// account). An empty client_id means "use your own client id" (the
// built-in issuer accepts per-client audiences). Public by design: issuer
// URL and client id are discovery metadata, not secrets.
func (a *App) handleIdPDiscovery(w http.ResponseWriter, r *http.Request) {
	// nhi_issuer names where NHIs authenticate (the narrow built-in mount
	// on enterprise): humans go to the issuer, agents come here. Additive:
	// old kits ignore the unknown fields.
	doc := map[string]any{
		"issuer": a.cfg.Server.PublicURL, "client_id": "",
		"nhi_issuer": a.cfg.Server.PublicURL, "min_sign_in": a.cfg.Governance.MinSignIn,
	}
	if a.cfg.Profile == config.ProfileEnterprise {
		if a.cfg.OIDC.Issuer == "" {
			a.fail(w, r, http.StatusServiceUnavailable,
				"no login issuer configured. Set oidc.issuer (the enterprise profile has no built-in issuer)", nil)
			return
		}
		doc["issuer"], doc["client_id"] = a.cfg.OIDC.Issuer, a.cfg.OIDC.ClientID
	}
	if port := a.cfg.OIDC.LoopbackPort; port != 0 {
		doc["loopback_port"] = port
	}
	writeJSON(w, http.StatusOK, doc)
}

// managedInstallStep is the next step of a refusal of an attestation level
// below governance.minAttestation, at /v1/decide, at the gateway and at a
// check-in that attestationStep has no closer step for. It takes the name of
// the session's harness. The managed install refuses to run without --server,
// and it uses the system binary that the Straza package puts in place.
const managedInstallStep = "An administrator installs the Straza package for this system, then runs " +
	"`straza install --managed --server <server-url> %s` with sudo, or as an administrator on Windows."

type attestationPayload struct {
	Managed bool `json:"managed"`
	// Platform is the client's GOOS/GOARCH; it selects platform-scoped rows
	// in the expected-hash registry (spec/attestation v1beta1).
	Platform string            `json:"platform,omitempty"`
	Hashes   map[string]string `json:"hashes"`
}

type harnessInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type checkinRequest struct {
	// Exactly one of IDToken (fresh login), DeviceToken (enrolled device
	// starting a session), or SessionToken (refresh), or none of them on the
	// key lane, whose credential is the DPoP proof (identity_key.go). An NHI's
	// IDToken may come with a DPoP proof, which binds its session to the
	// proof key.
	IDToken      string `json:"id_token,omitempty"`
	DeviceToken  string `json:"device_token,omitempty"`
	SessionToken string `json:"session_token,omitempty"`
	DeviceID     string `json:"device_id,omitempty"`
	// Counter is the key lane's check-in counter, above the last one the
	// device sent.
	Counter     int64              `json:"counter,omitempty"`
	Harness     harnessInfo        `json:"harness"`
	Attestation attestationPayload `json:"attestation"`
	// Client is the straza build making the check-in (spec/attestation
	// v1beta1): recorded on the session, never verified.
	Client clientInfo `json:"client"`
	// Host is the name of the machine the client's service runs on, and
	// Folder the folder the session starts in, with the home directory
	// written as ~. Both are kept on the session a check-in starts, never
	// verified, never read by a decision, and ignored on a refresh.
	Host   string `json:"host,omitempty"`
	Folder string `json:"folder,omitempty"`
	// Conversation is the coding tool's own id of the conversation the
	// session belongs to, kept as host and folder are. It is raw, because a
	// value outside the rules counts as absent (keptConversation), also one
	// that is not a string.
	Conversation json.RawMessage `json:"conversation,omitempty"`
}

type clientInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

type checkinResponse struct {
	SessionID    string   `json:"session_id"`
	SessionToken string   `json:"session_token"`
	ExpiresIn    int      `json:"expires_in"`
	Attestation  string   `json:"attestation"`
	User         string   `json:"user"`
	Roles        []string `json:"roles"`
	SnapshotID   string   `json:"snapshot_id"`
	// Packs is retired and always an empty list, never null. Knowledge
	// packs were removed, and the property stays on the wire until the next
	// major version.
	Packs []struct{} `json:"knowledge_packs"`
	// Identity typology (spec/policyset revision 9): the client mirrors these
	// onto its cached session so the LOCAL hook-lane subject matches
	// identity-scoped sets exactly like the server does (one engine, no
	// drift). Additive; older clients ignore them.
	UserType   string `json:"user_type,omitempty"`
	AgencyMode string `json:"agency_mode,omitempty"`
	SwarmID    string `json:"swarm_id,omitempty"`
	// AdminGrants is the session's admin-plane standing ("full" or the
	// canonical "area:verb,…" union from admin.roleAreas); the console
	// hides inaccessible areas from it. Omitted for sessions with no admin
	// standing, so an agent checkin never carries an admin-shaped field.
	// Display only; requireAdmin re-derives authority per request.
	AdminGrants string `json:"admin_grants,omitempty"`
	// AdminServers counts the servers whose admin role the session holds,
	// so the console opens the MCP servers area for a server admin who has
	// no area grant. Omitted when zero. Display only, like AdminGrants.
	AdminServers int `json:"admin_servers,omitempty"`
	// GitUpstreams lists the git hosts servers serve git for (gitUpstreams).
	// straza service writes its git host file from it. Additive.
	GitUpstreams []string `json:"git_upstreams,omitempty"`
	// StartText is the sentence the agent reads at session
	// start, which the client injects in place of its own copy. Additive.
	StartText *string `json:"start_text,omitempty"`
}

// checkinMaxValues is the most values, and checkinMaxDepth the deepest
// nesting, of a check-in body. A Straza client sends fewer than twenty
// values, nested three deep, and the route is open before sign-in.
const (
	checkinMaxValues = 1000
	checkinMaxDepth  = 16
)

// checkinSizeMsg refuses a check-in over server.maxBodyBytes, and takes the
// cap. checkinValuesMsg and checkinDepthMsg refuse one over checkinMaxValues
// or checkinMaxDepth.
const checkinSizeMsg = "This check-in was not read, because it is larger than %d bytes, the most strazad reads at check-in (server.maxBodyBytes). " +
	"A Straza client sends far less, so find out what sent this request."

var (
	checkinValuesMsg = "This check-in was not read, because it holds more than " + thousands(checkinMaxValues) +
		" values, the most strazad takes at check-in. A Straza client sends fewer than twenty, so find out what sent this request."
	checkinDepthMsg = fmt.Sprintf("This check-in was not read, because it is nested more than %d levels deep, the most strazad takes at check-in. "+
		"A Straza client never nests this deep, so find out what sent this request.", checkinMaxDepth)
)

// handleCheckin starts or refreshes a session after enrollment:
// verifies identity, computes the attestation level, resolves roles, and
// mints a session token. Before anything else, on every lane, a body over
// server.maxBodyBytes, checkinMaxValues or checkinMaxDepth answers 413. The
// route is open before sign-in, so such a refusal logs nothing, as a
// malformed body logs nothing.
func (a *App) handleCheckin(w http.ResponseWriter, r *http.Request) {
	body, over, capBytes, _ := readWithin(r.Body, checkinMaxValues, checkinMaxDepth)
	switch over {
	case "bytes":
		apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(checkinSizeMsg, capBytes))
		return
	case "values":
		apiError(w, http.StatusRequestEntityTooLarge, checkinValuesMsg)
		return
	case "depth":
		apiError(w, http.StatusRequestEntityTooLarge, checkinDepthMsg)
		return
	}
	var req checkinRequest
	if err := json.Unmarshal(body, &req); err != nil {
		apiError(w, http.StatusBadRequest, "malformed JSON body")
		return
	}
	if msg := checkinTextRefusal(req); msg != "" {
		apiError(w, http.StatusBadRequest, msg)
		return
	}

	var (
		u         store.User
		sessionID string
		cnf       string       // the key thumbprint the minted token is bound to, "" for a bearer token
		keyStamp  string       // the agent key an id-token check-in's ID token names, "" when none
		held      authn.Claims // the token a refresh renews, zero on any other lane
	)
	// Device binding and attestation are session-scoped: fixed at
	// session start, never re-derived from a refresh payload. A refresh
	// carries no device_id, and trusting its attestation would let every
	// 30 s daemon tick silently downgrade (or upgrade) the minted claims.
	deviceID := req.DeviceID
	attLevel := ""
	// gateHarness and gateVersion name the harness the admin-CLI exemption
	// judges and the session is minted for. On refresh the session row is authoritative,
	// so a refresh payload cannot re-label the session, its cached subject
	// or its token.
	gateHarness, gateVersion := req.Harness.Name, req.Harness.Version
	// via names the credential lane for the authn events (rev 21); 401/403
	// refusals emit, 400s and outages do not (not authentication outcomes).
	via := ""
	proof := r.Header.Get(dpop.HeaderProof) != ""
	switch {
	case req.Counter != 0 && (req.IDToken != "" || req.DeviceToken != "" || req.SessionToken != ""):
		apiError(w, http.StatusBadRequest, counterWithTokenMsg)
		return
	case req.SessionToken != "":
		via = "session-token"
		var ses store.Session
		var ok bool
		if u, ses, held, ok = a.refreshSession(w, r, req); !ok {
			return
		}
		cnf = held.CNF
		sessionID = ses.ID
		deviceID = ses.DeviceID
		attLevel = ses.AttestationLevel
		gateHarness, gateVersion = ses.HarnessName, ses.HarnessVersion
	case proof && req.DeviceToken != "":
		apiError(w, http.StatusBadRequest, oneCredentialMsg)
		return
	case (proof && req.IDToken == "") || req.Counter != 0:
		// A counter marks a key check-in as the schema's fourth lane does,
		// so one sent without its proof is refused as a proof failure.
		via = "device-key"
		var d store.Device
		var ok bool
		if u, d, ok = a.checkinKey(w, r, req); !ok {
			return
		}
		deviceID, cnf = d.ID, d.KeyThumbprint
	case req.DeviceToken != "":
		via = "device-token"
		// strazad issues no device credential any more, so this lane only
		// answers the clients that still hold one. Local verify first, then
		// the in-memory denylist (the push-fed kill switch bites before any
		// store read), then user and (below, via deviceID) device status from
		// the store (control plane), whose client binding refuses every row.
		dc, err := a.tokens.VerifyDeviceToken(req.DeviceToken)
		if err != nil {
			a.emitAuthnLogin(r, "failure", authnFields{Via: via,
				Harness: harnessLabel(req.Harness), Reason: "device credential rejected"})
			apiError(w, http.StatusUnauthorized, "device credential rejected. Run `straza enroll` again")
			return
		}
		if a.denylist.userBlocked(dc.Subject) || a.denylist.deviceBlocked(dc.Device) {
			a.emitAuthnLogin(r, "failure", authnFields{Via: via,
				UserID: dc.Subject, Harness: harnessLabel(req.Harness),
				Reason: "device or user revoked"})
			apiError(w, http.StatusForbidden, revokedIdentityMsg)
			return
		}
		u, err = a.store.Users().GetByID(r.Context(), dc.Subject)
		if err != nil {
			if a.answerOutage(w, r, "device checkin", err) {
				return // a store blip must not read as "re-enroll"
			}
			a.emitAuthnLogin(r, "failure", authnFields{Via: via,
				UserID: dc.Subject, Harness: harnessLabel(req.Harness),
				Reason: "device credential rejected"})
			apiError(w, http.StatusUnauthorized, "device credential rejected. Run `straza enroll` again")
			return
		}
		if u.Status != store.UserActive {
			a.emitAuthnLogin(r, "failure", authnFields{Via: via,
				User: u.Username, UserID: u.ID, Harness: harnessLabel(req.Harness),
				Reason: "user is disabled"})
			apiError(w, http.StatusForbidden, disabledUserMsg)
			return
		}
		// The token's device binding is authoritative; a client-supplied
		// device_id cannot re-point it.
		deviceID = dc.Device
	case req.IDToken != "":
		via = "id-token"
		var err error
		var facts signInFacts
		u, facts, err = a.verifyLoginFacts(r, req.IDToken)
		keyStamp = facts.KeyThumbprint
		var refused *loginRefusal
		if errors.As(err, &refused) {
			a.refuseLogin(w, r, refused, harnessLabel(req.Harness))
			return
		}
		if err != nil {
			if a.answerOutage(w, r, "session exchange", err) {
				return // Postgres down must not read as "login not accepted"
			}
			a.log.Warn("session exchange: login not accepted", "err", err)
			a.bootstrapAdminHint(r.Context(), err)
			a.emitAuthnLogin(r, "failure", authnFields{Via: via,
				Harness: harnessLabel(req.Harness), Reason: "login not accepted"})
			apiError(w, http.StatusUnauthorized, "login not accepted")
			return
		}
		// A proof binds an NHI's session to the proof key, the way RFC 9449
		// binds a key at a token endpoint. A person's machine checks in through
		// the key lane, so a person's ID token beside a proof stays malformed.
		if proof {
			if personUser(u) {
				apiError(w, http.StatusBadRequest, oneCredentialMsg)
				return
			}
			var ok bool
			if cnf, ok = a.checkinNHIProof(w, r, u, req.Harness, keyStamp); !ok {
				return
			}
		}
	default:
		apiError(w, http.StatusBadRequest, "id_token, device_token, or session_token is required")
		return
	}

	// The gates after the credential are shared with the rebuild of a cached
	// subject (subject_rebuild.go), so a rebuild never serves a session that
	// a refresh of it would refuse.
	door := sessionDoor{via: via, label: harnessLabel(req.Harness), declared: req.Harness.Name, harness: gateHarness,
		proof: proof, u: u, sessionID: sessionID, deviceID: deviceID, cnf: cnf}
	if no := a.doorRefusal(r.Context(), door); no.code != 0 {
		a.answerGate(w, r, "device checkin", no)
		return
	}

	if attLevel == "" {
		// Managed claims are verified against the expected-hash registry.
		// Registry unavailable = unknown state = fail closed,
		// never a silent downgrade to an issued-anyway token.
		var expected []store.AttestationHash
		if req.Attestation.Managed && len(req.Attestation.Hashes) > 0 {
			var err error
			expected, err = a.store.AttestationHashes().List(r.Context())
			if err != nil {
				a.fail(w, r, http.StatusInternalServerError, "attestation registry unavailable. Retry or contact your administrator", err)
				return
			}
		}
		attLevel = verifyAttestation(req.Attestation, req.Harness.Name, expected)
	}

	// Only a session start judges the claim. On a refresh the level comes
	// from the session row, and the request's claim says nothing about it.
	started := sessionID == ""
	claimed := started && req.Attestation.Managed && len(req.Attestation.Hashes) > 0
	if no := a.attestationRefusal(door, attLevel, claimed); no.code != 0 {
		a.answerGate(w, r, "device checkin", no)
		return
	}
	hashesJSON, _ := json.Marshal(req.Attestation.Hashes)

	if started {
		ses, err := a.store.Sessions().Create(r.Context(), store.Session{
			UserID: u.ID, DeviceID: deviceID,
			HarnessName: req.Harness.Name, HarnessVersion: req.Harness.Version,
			ClientVersion:    req.Client.Version,
			ClientCommit:     req.Client.Commit,
			Host:             req.Host,
			Folder:           req.Folder,
			Conversation:     keptConversation(req.Conversation),
			AttestationLevel: attLevel, AttestationHashes: string(hashesJSON),
		})
		if err != nil {
			a.fail(w, r, http.StatusInternalServerError, "could not create session", err)
			return
		}
		sessionID = ses.ID
		// A key change that listed the agent's sessions before this row was
		// written did not end it, so the stamp is read again now.
		if keyStamp != "" && !a.keepStampedSession(w, r, u, sessionID, keyStamp, req.Harness) {
			return
		}
		a.emitEvent(r, "straza.identity.updated", map[string]any{
			"action": "session.start", "user": u.ID, "session": sessionID,
			"harness": req.Harness.Name, "attestation": attLevel,
		})
		// Interactive login success (rev 21): the id-token lane only. A
		// device-token session start is a daemon resuming its standing (the
		// session.start above witnesses it), and refresh successes are
		// deliberately unlogged (spec: a 30 s tick per session is noise, not
		// authn information).
		if via == "id-token" {
			a.emitAuthnLogin(r, "success", authnFields{Via: via,
				User: u.Username, UserID: u.ID, Session: sessionID,
				Harness: harnessLabel(req.Harness)})
		}
	} else {
		_ = a.store.Sessions().Touch(r.Context(), sessionID, time.Now())
	}

	settled, refusal, err := a.settleSession(r.Context(), sessionID, u, attLevel, gateHarness, gateVersion)
	if refusal != "" {
		w.Header().Set("Retry-After", loginOutageRetryAfter)
		a.fail(w, r, http.StatusServiceUnavailable, refusal, err)
		return
	}
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "role resolution failed", err)
		return
	}
	roles, newSubject := settled.roles, settled.subject
	roleIDs := make([]string, len(roles))
	for i, role := range roles {
		roleIDs[i] = role.ID
	}
	rolesHash := authn.RolesHash(roleIDs)
	roleNames := newSubject.Roles
	a.relistOnChange(u.ID, sessionID, settled, started, held.RolesHash != "" && held.RolesHash != rolesHash)

	snapshotID := a.snapshots.Current().ID

	token, claims, err := a.tokens.Mint(authn.Claims{
		Subject: u.ID, Session: sessionID, Device: deviceID,
		Harness:     joinHarness(gateHarness, gateVersion),
		Attestation: attLevel, RolesHash: rolesHash, Snapshot: snapshotID, CNF: cnf,
		EntraAgentID: u.EntraAgentID,
	})
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "could not mint session token", err)
		return
	}

	administered, err := a.store.Apps().ListByAdminRoles(r.Context(), roleIDs)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "server lookup failed", err)
		return
	}

	startText := agentguard.StartText
	writeJSON(w, http.StatusOK, checkinResponse{
		SessionID:    sessionID,
		SessionToken: token,
		ExpiresIn:    int(time.Until(claims.Expiry).Seconds()),
		Attestation:  attLevel,
		User:         u.Username,
		Roles:        roleNames,
		SnapshotID:   snapshotID,
		Packs:        []struct{}{},
		UserType:     u.UserType,
		AgencyMode:   u.AgencyMode,
		SwarmID:      u.SwarmID,
		AdminGrants:  a.adminGrantsForRoles(roles),
		AdminServers: len(administered),
		GitUpstreams: a.gitUpstreams(),
		StartText:    &startText,
	})
}

// settleSession caches the subject a check-in builds for the session
// sessionID of u, through settleRoles, with the attestation level and the
// harness name and version the session is minted for, and answers what
// settleRoles answers. The rebuild of a cached subject caches through it
// too, so both cache the same subject for the same session. The cached
// subject ends at the next window edge of its roles, so a role that starts
// or ends mid-session sends the next request back to the store, and
// settleRoles caches it only for roles whose config this replica applied
// (drafts_apply.go).
func (a *App) settleSession(ctx context.Context, sessionID string, u store.User, attLevel, harness, version string) (settledRoles, string, error) {
	facts := sessionFacts{person: personUser(u), harness: harness, entraAgentID: u.EntraAgentID}
	return a.settleRoles(ctx, sessionID, u.ID, facts, func(roles []store.Role) policy.Subject {
		names := make([]string, len(roles))
		for i, role := range roles {
			names[i] = role.Name
		}
		sub := policy.Subject{
			User:        u.Username,
			Roles:       names,
			Attestation: attLevel,
			// DeviceCert is false until a device-certificate factor exists,
			// because a device ID proves enrollment and not that the device
			// holds a certificate. agentguard's subject is false too, so
			// `require: {deviceCert}` denies on both enforcement points.
			DeviceCert: false,
			Harness:    joinHarness(harness, version),
			UserType:   u.UserType,
			AgencyMode: u.AgencyMode,
			SwarmID:    u.SwarmID,
		}
		sub.Sponsor, sub.SponsorID = a.resolveSponsor(ctx, u)
		return sub
	})
}

// relistOnChange tells the clients of the session's user to list their tools
// again (relist) when the subject settled differs from the one it replaced.
// The prior subject was captured before the new one replaced it: a refresh
// that re-resolves different roles (an IdM change reached the PDP mid
// session) must tell the client, because the gateway's per-session catalog
// overlay is keyed on the subject digest. moved says that the token a refresh
// renews was minted for other roles, which tells whatever this server knew of
// the session: with several servers the prior subject here can be missing, or
// older than the token, and even equal to the new one. started says that the
// session starts here. A role given while the user had no session is seen
// first there, and the client may still hold the stream and the tool list of
// the session before it. A sponsor change tells the client too, so a
// re-sponsored agent stops riding the old sponsor's connection at its next
// refresh.
func (a *App) relistOnChange(userID, sessionID string, s settledRoles, started, moved bool) {
	prev, next := s.prev, s.subject
	if a.gateway != nil && (started || moved || s.hadPrev && toolView(prev) != toolView(next)) {
		a.relist(relistMsg{Session: sessionID, User: userID, View: toolView(next), Started: started})
	}
}

func apiError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
