package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/store"
)

// --- enrolment ---

type approverEnrollRequest struct {
	EnrollToken string `json:"enroll_token"`
	Device      struct {
		Name             string `json:"name"`
		Platform         string `json:"platform"`
		KeyAlg           string `json:"key_alg"`
		PublicKey        string `json:"public_key"`
		KeySecurityLevel string `json:"key_security_level"`
		Attestation      struct {
			Kind string `json:"kind"`
			Blob string `json:"blob"`
		} `json:"attestation"`
	} `json:"device"`
}

// approverNULMsg is the refusal of an approver enrollment whose text holds a
// NUL character, with the name of the field that holds it and the next
// step, approverNULStepName or approverNULStepApp.
const approverNULMsg = "The %s field of this approver enrollment holds a NUL character (a zero byte), and strazad does not accept one. " +
	"The approver device row keeps the field exactly as it was sent, and a Postgres store cannot hold that character. " +
	"Nothing was enrolled, and this request did not use the enroll code. %s"

// The next steps of an approver NUL refusal. A person may type the device
// name, and the Straza approver app or the self-service page sets the rest.
const (
	approverNULStepName = "Remove the character from the device name, and enroll again."
	approverNULStepApp  = "The Straza approver app and the self-service page never put one there, so another program likely made this enrollment. " +
		"Find out what made it, or enroll from the app or the self-service page."
)

// approverEnrollTextRefusal answers the refusal of req when a text field the
// approver device row keeps as sent holds a NUL character, and "" when none
// does. It answers "" for a request without an enroll token, which keeps the
// 401 that approval.Enroll answers. It leaves out the platform, because the
// token's channel refuses any platform other than android, ios or browser,
// and the public key, because a key with the character does not decode.
func approverEnrollTextRefusal(req approverEnrollRequest) string {
	if req.EnrollToken == "" {
		return ""
	}
	d := req.Device
	for _, f := range []struct{ name, value, step string }{
		{"device.name", d.Name, approverNULStepName},
		{"device.key_alg", d.KeyAlg, approverNULStepApp},
		{"device.key_security_level", d.KeySecurityLevel, approverNULStepApp},
		{"device.attestation.kind", d.Attestation.Kind, approverNULStepApp},
		{"device.attestation.blob", d.Attestation.Blob, approverNULStepApp},
	} {
		if strings.Contains(f.value, "\x00") {
			return fmt.Sprintf(approverNULMsg, f.name, f.step)
		}
	}
	return ""
}

// codeEnrollTokenUsed is the 401 code of an enroll code that was used
// already, and approverEnrollUsedMsg its sentence. The app deletes the key
// it made for this enrollment and keeps the pairing it had.
const (
	codeEnrollTokenUsed   = "enroll_token_used"
	approverEnrollUsedMsg = "This code was already used. If that was not you, remove any device you do not know on the self-service page and tell your admin. " +
		"Make a new code to pair this device."
)

// handleApproverEnroll serves POST /v1/approver/enroll (no auth): it consumes
// the one-time enroll token, registers the P-256 device with the app version
// and build its headers report, and mints the 7-day use=approver device
// token. The minimum app build does not apply here. A request with an
// enroll token whose text field holds a NUL character is refused with 400
// before the token is read, so the request does not spend it.
func (a *App) handleApproverEnroll(w http.ResponseWriter, r *http.Request) {
	var req approverEnrollRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "malformed JSON body")
		return
	}
	if msg := approverEnrollTextRefusal(req); msg != "" {
		apiError(w, http.StatusBadRequest, msg)
		return
	}
	version, build := approverAppPair(approverAppHeaders(r))
	res, err := a.approval.Enroll(r.Context(), approval.EnrollInput{
		EnrollToken: req.EnrollToken, Name: req.Device.Name, Platform: req.Device.Platform,
		KeyAlg: req.Device.KeyAlg, PublicKeyB64: req.Device.PublicKey,
		KeySecurityLevel: req.Device.KeySecurityLevel,
		AttestationKind:  req.Device.Attestation.Kind, AttestationBlob: req.Device.Attestation.Blob,
		AppVersion: version, AppBuild: build,
	})
	if err != nil {
		switch {
		case errors.Is(err, approval.ErrBadKey):
			apiError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, approval.ErrEnrollTokenUsed):
			apiErrorCode(w, http.StatusUnauthorized, codeEnrollTokenUsed, approverEnrollUsedMsg)
		case errors.Is(err, approval.ErrEnrollTokenInvalid):
			apiError(w, http.StatusUnauthorized, err.Error())
		default:
			// The device insert failed, after the code was spent.
			a.answerApproverStoreFailure(w, r, "approver enroll", err)
		}
		return
	}
	// The device row exists from here, so its record is written before the
	// credential mint that can still fail.
	a.auditApproverEnroll(r.Context(), res, req.Device.Platform, req.Device.Name)
	token, ttl, err := a.issueApproverToken(r.Context(), res.UserID, res.DeviceID, "")
	if err != nil && token == "" {
		a.fail(w, r, http.StatusInternalServerError, "could not mint approver credential", err)
		return
	}
	if err != nil {
		// The token still goes out: the enroll code is spent, the new row
		// names no token, and a row that names none accepts any token of
		// its device until the first refresh records one.
		a.log.Error("approver enroll: the id of the new approver token could not be recorded, so the device accepts any of its tokens until its first refresh",
			"user", res.UserID, "device", res.DeviceID, "err", err)
	}
	a.emitEvent(r, "straza.identity.updated", map[string]any{
		"action": "approver-enroll", "user": res.UserID, "device": res.DeviceID,
	})
	resp := map[string]any{
		"approver_device_id": res.DeviceID,
		"device_token":       token,
		"expires_in":         int(ttl.Seconds()),
		"project":            a.projectRef(),
	}
	// BYO-Firebase: the enroll response is the
	// server→app copy of the deployment's public Firebase app config, the same
	// object the QR carries, minted fresh here so the app persists enroll-time
	// truth. Unconfigured ⇒ the key is absent entirely (the app's signal that
	// UnifiedPush/ntfy stays the lane), never null or an empty object.
	if fcm := a.enrollFCM(); fcm != nil {
		resp["fcm"] = fcm
	}
	// WebPush lane (openapi 0.40.0): the deployment's VAPID public key, what
	// the app hands its UnifiedPush distributor at REGISTER (spec 3) or a
	// browser passes as applicationServerKey. Same absent-key contract as fcm:
	// unconfigured ⇒ no webpush key at all (the app's signal that only the
	// legacy keyless lane exists), never null or an empty object. Shares
	// enrollWebpush with the QR payload (0.42.0) so the two surfaces cannot
	// disagree.
	if wp := a.enrollWebpush(); wp != nil {
		resp["webpush"] = wp
	}
	writeJSON(w, http.StatusCreated, resp)
}

// --- device-key-signed token refresh ---
//
// Both routes carry NO bearer: an EXPIRED token must not block its own
// refresh. The device re-authenticates by signing a fresh server challenge with
// the same hardware key it enrolled (no new trust anchor; the server already
// holds the SPKI). The refresh mints the SAME 7-day use=approver token (no
// scope change), so a natural day-7 expiry costs a signature, not a QR re-scan.

type approverRefreshChallengeRequest struct {
	DeviceID string `json:"approver_device_id"`
}

// handleApproverRefreshChallenge serves POST /v1/approver/refresh/challenge (no
// auth): it mints a fresh single-use challenge for a device-key-signed refresh.
// An unknown/revoked device is 404: there is nothing to retire, and the inert
// challenge is useless without the private key. Any other failure is a store
// failure and never a 404, because the browser wipes its key on a 404.
func (a *App) handleApproverRefreshChallenge(w http.ResponseWriter, r *http.Request) {
	var req approverRefreshChallengeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "malformed JSON body")
		return
	}
	challenge, err := a.approval.RefreshChallenge(r.Context(), req.DeviceID)
	if errors.Is(err, approval.ErrDeviceRevoked) {
		apiError(w, http.StatusNotFound, "no such approver device")
		return
	}
	if err != nil {
		a.answerApproverStoreFailure(w, r, "approver refresh challenge", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"challenge":  challenge,
		"expires_in": int(approval.ChallengeTTL.Seconds()),
	})
}

type approverRefreshRequest struct {
	DeviceID  string `json:"approver_device_id"`
	Challenge string `json:"challenge"`
	Signature string `json:"signature"`
}

// handleApproverRefresh serves POST /v1/approver/refresh (no auth): it verifies
// the device-key signature over the refresh challenge and, on success, mints a
// fresh 7-day use=approver token. The mint stays here (a.tokens), mirroring the
// enroll/decide split. Failures map to a machine-readable 401 code so the app
// branches correctly: device_revoked ⇒ destroy the key; token_invalid /
// user_inactive ⇒ do not (a refresh cannot fix them, but the key is untouched).
func (a *App) handleApproverRefresh(w http.ResponseWriter, r *http.Request) {
	var req approverRefreshRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "malformed JSON body")
		return
	}
	userID, deviceID, err := a.approval.RefreshSigned(r.Context(), approval.RefreshInput{
		DeviceID: req.DeviceID, Challenge: req.Challenge, SignatureB64: req.Signature,
	})
	if err != nil {
		if status, code, mapped := approverRefreshError(err); mapped {
			apiErrorCode(w, status, code, err.Error())
			return
		}
		a.answerApproverStoreFailure(w, r, "approver refresh", err)
		return
	}
	token, ttl, err := a.issueApproverToken(r.Context(), userID, deviceID, "")
	if err != nil && token == "" {
		a.fail(w, r, http.StatusInternalServerError, "could not mint approver credential", err)
		return
	}
	if err != nil {
		// The row still names the previous token, which keeps working, so
		// the new one is held back.
		switch {
		case a.answerOutageCode(w, r, "approver refresh", err):
		case errors.Is(err, store.ErrNotFound):
			apiErrorCode(w, http.StatusUnauthorized, codeDeviceRevoked, approval.ErrDeviceRevoked.Error())
		default:
			a.failCode(w, r, http.StatusInternalServerError, codeServiceUnavailable, approverTokenUnrecordedMsg, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_token": token,
		"expires_in":   int(ttl.Seconds()),
		"project":      a.projectRef(),
	})
}

// approverRefreshError maps a RefreshSigned failure to its 401 status and
// machine-readable code. A device row gone ⇒ device_revoked (the app deletes its
// key); an inactive/missing bound user ⇒ user_inactive; anything unverifiable
// (bad signature, stale/consumed/missing challenge, unparseable stored key) ⇒
// token_invalid. mapped=false means a store failure, which
// answerApproverStoreFailure answers.
func approverRefreshError(err error) (status int, code string, mapped bool) {
	switch {
	case errors.Is(err, approval.ErrDeviceRevoked):
		return http.StatusUnauthorized, codeDeviceRevoked, true
	case errors.Is(err, approval.ErrUserInactive):
		return http.StatusUnauthorized, codeUserInactive, true
	case errors.Is(err, approval.ErrBadSignature),
		errors.Is(err, approval.ErrChallengeInvalid),
		errors.Is(err, approval.ErrBadKey):
		return http.StatusUnauthorized, codeTokenInvalid, true
	default:
		return 0, "", false
	}
}

// --- admin: enroll-token mint (device revocation: approver_devices.go) ---

type approverEnrollTokenRequest struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

// phoneEnrollGuardMessage reports why a phone-destined enroll-token mint
// must be refused, or "" when the QR stands a chance. Three refusal cases,
// all on facts known at mint time:
//  1. automint DERIVED a loopback advertise URL as its no-LAN last resort
//     (an operator-CONFIGURED loopback is the deliberate tunnel lane, ssh
//     tunnel plus adb reverse, where the phone really does dial 127.0.0.1)
//     while the listener accepts non-loopback traffic: the QR scans fine
//     and dials nothing on a phone.
//  2. automint DERIVED any other address while strazad runs in a
//     container: the address is on the container's own network.
//  3. an auto-minted pair does not name the advertised host: the app pins
//     the SPKI but still validates hostname against the pinned leaf
//     (anchored trust, fail closed), so the scan would end in a TLS
//     refusal. Bring-your-own pairs are the operator's choice.
func (a *App) phoneEnrollGuardMessage() string {
	at := a.cfg.Server.ApproverTLS
	if at.Listen == "" {
		return ""
	}
	servers, tier := a.enrollServersTier()
	// Only tier 1 is judged: the ingress and publicUrl tiers name hosts the
	// operator chose for reachability already.
	if tier != enrollTierApproverTLS || len(servers) == 0 {
		return ""
	}
	u, err := url.Parse(servers[0])
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if a.approverURLDerived && isLoopbackHost(host) {
		if bindHost, _, err := net.SplitHostPort(at.Listen); err == nil && !isLoopbackHost(bindHost) {
			return fmt.Sprintf("strazad found no network address to advertise, so this QR would name %s, a loopback address a phone cannot dial. Set server.approverTLS.publicUrl (env STRAZA_APPROVER_TLS_PUBLIC_URL) to the https URL the phone should dial, restart strazad, and mint again", servers[0])
		}
	}
	if a.approverURLDerived && !isLoopbackHost(host) && runsInContainer() {
		return fmt.Sprintf("strazad runs in a container and guessed the address %s, which a phone outside the container cannot dial. Set server.approverTLS.publicUrl (env STRAZA_APPROVER_TLS_PUBLIC_URL) to an https URL the phone reaches, publish that port, restart strazad, and mint again", host)
	}
	if c := a.approverCert; host != "" && c != nil && c.AutoMinted && c.Leaf != nil && c.Leaf.VerifyHostname(host) != nil {
		return fmt.Sprintf("the auto-minted approver TLS certificate does not name %s, the address this QR advertises, so the phone app would refuse the TLS handshake right after scanning. Delete the approver-tls directory under the server data dir and restart strazad to mint a certificate that names it; enrolled approver devices must then re-enroll", host)
	}
	return ""
}

// runsInContainer is the probe phoneEnrollGuardMessage asks whether strazad
// runs in a container. A test swaps it for a fixed answer.
var runsInContainer = inContainer

// inContainer reports whether strazad runs in a container: Docker lays down
// /.dockerenv, Podman /run/.containerenv, and the kubelet sets
// KUBERNETES_SERVICE_HOST in every pod.
func inContainer() bool {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// isLoopbackHost reports whether host can only ever reach this machine.
// The empty host ("" from a ":8443" bind) means every interface, not
// loopback.
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// adminEnrollRefusal is the sentence every caller of the admin enroll-token
// route reads, formatted with the self-service page's address.
const adminEnrollRefusal = "Straza enrolls an approver phone or browser only for the person who is signed in and mints the code, so this admin route creates no enroll code for anyone. " +
	"The person signs in to the self-service page at %s and chooses Add a phone, which needs the role " + EnrollMobileRole +
	", or Set up this browser, which needs the role " + EnrollBrowserRole + ". Assign those roles in your IGA tool, or under Roles in the console when no IGA tool feeds Straza."

// handleApproverEnrollToken serves POST /v1/admin/approvers/enroll-token
// (requireAdmin) as a refusal. An enrolled approver device is how a person
// decides, so its enroll token is minted only on the self route
// POST /v1/approvals/self/enroll-token, for the account signed in there.
// This route answers 403 to every caller that reaches it, whoever the body
// names, the caller included, and mints and stores nothing. It chains one
// enroll-token.refused record. The body is read best effort, only to name
// an existing user in that record.
func (a *App) handleApproverEnrollToken(w http.ResponseWriter, r *http.Request) {
	var req approverEnrollTokenRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	var named store.User
	var err error
	switch {
	case req.UserID != "":
		named, err = a.store.Users().GetByID(r.Context(), req.UserID)
	case req.Username != "":
		named, err = a.store.Users().GetByUsername(r.Context(), req.Username)
	}
	if err != nil {
		named = store.User{}
	}
	a.auditEnrollTokenRefused(r.Context(), named)
	apiError(w, http.StatusForbidden, fmt.Sprintf(adminEnrollRefusal, a.selfServicePage()))
}

// enrollTokenEnvelope mints a one-time enroll token for u and assembles the
// response envelope the self route serves. The QR the console/page encodes
// verbatim (the approver app's enroll payload): v/servers/token, plus the SPKI pin ONLY
// when the tier that produced the servers list is the endpoint that minted
// that pin (enrollPin); an unconditional pin here is a time bomb behind an
// ingress. Plus the BYO-Firebase public app config when the deployment
// carries one (enrollFCM) and the WebPush VAPID advert when that lane is
// configured (enrollWebpush). `qr` is the structured twin of `qr_payload`
// (same bytes, parsed). channel, the caller's authorized channel, scopes
// what the token may enroll. Every mint chains one enroll-token.create
// record with the actor ctx holds.
func (a *App) enrollTokenEnvelope(ctx context.Context, u store.User, channel string) (map[string]any, error) {
	grant, err := a.approval.MintEnrollToken(ctx, u.ID, channel)
	if err != nil {
		return nil, err
	}
	a.auditEnrollTokenCreate(ctx, u, channel)
	servers, tier := a.enrollServersTier()
	pin := a.enrollPin(tier)
	payload := qrPayload{V: 1, Servers: servers, Token: grant.Token, Pin: pin, Project: a.projectRef(), FCM: a.enrollFCM(), Webpush: a.enrollWebpush()}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	resp := map[string]any{
		"enroll_token": grant.Token,
		"expires_in":   int(approval.EnrollTokenTTL.Seconds()),
		"user":         map[string]string{"id": u.ID, "username": u.Username},
		"servers":      servers,
		"project":      payload.Project,
		"qr":           payload,
		"qr_payload":   string(payloadJSON),
	}
	// Same value, same rule: the console renders this as the enrolment's pin
	// status, so it must never advertise a pin the QR (correctly) withholds;
	// an operator who hand-copies it would brick the phone just as thoroughly.
	if pin != "" {
		resp["tls_spki_pin"] = pin
	}
	return resp, nil
}

// --- self-service: a logged-in user enrolls their own browser/phone ---

// selfEnrollCooldown rate-limits the self mint per user. Enroll tokens are
// one-time and short-lived, so rapid minting buys an attacker only churn;
// the cooldown bounds that churn without a config knob. var, not const:
// tests shorten it.
var selfEnrollCooldown = 10 * time.Second

// selfEnrollCheck reports whether userID is still inside the cooldown window
// and, when limited, how many whole seconds remain (>=1, for Retry-After).
// Check only, no side effect: a refused mint (bad channel, NHI, missing role)
// must not burn the caller's window. Expired entries are pruned lazily under
// the same lock; the map is bounded by users actively minting inside one
// window.
func (a *App) selfEnrollCheck(userID string) (retryAfter int, limited bool) {
	a.selfEnrollMu.Lock()
	defer a.selfEnrollMu.Unlock()
	now := time.Now()
	for id, at := range a.selfEnrollLast {
		if now.Sub(at) >= selfEnrollCooldown {
			delete(a.selfEnrollLast, id)
		}
	}
	if at, ok := a.selfEnrollLast[userID]; ok {
		remain := selfEnrollCooldown - now.Sub(at)
		secs := int(remain.Seconds()) + 1
		return secs, true
	}
	return 0, false
}

// selfEnrollRecord starts userID's cooldown window; called only when a mint
// is actually happening. Check and record are separate calls, so two
// concurrent gate-passers can both mint once: benign, the cooldown is
// anti-churn, not a security boundary (the token itself is one-time).
func (a *App) selfEnrollRecord(userID string) {
	a.selfEnrollMu.Lock()
	defer a.selfEnrollMu.Unlock()
	if a.selfEnrollLast == nil {
		a.selfEnrollLast = make(map[string]time.Time)
	}
	a.selfEnrollLast[userID] = time.Now()
}

// channelsForRoles answers which channels u may self-enroll given the
// already-resolved roles: empty for NHIs and role-less users, both for
// straza-admin, sorted (browser before mobile). ONE source of truth: the
// mint gate (via selfEnrollEligibility) and GET /v1/self both derive from
// it, so the page's offers and the mint's verdicts can never disagree, and
// a caller that already holds the roles slice resolves exactly once.
func channelsForRoles(u store.User, roles []store.Role) []string {
	channels := make([]string, 0, 2)
	if userKind(u) == "nhi" {
		return channels
	}
	mobile, browser := false, false
	for _, role := range roles {
		switch role.Name {
		case AdminRole:
			mobile, browser = true, true
		case EnrollMobileRole:
			mobile = true
		case EnrollBrowserRole:
			browser = true
		}
	}
	if browser {
		channels = append(channels, approval.EnrollChannelBrowser)
	}
	if mobile {
		channels = append(channels, approval.EnrollChannelMobile)
	}
	return channels
}

// selfEnrollEligibility is the resolve-then-derive wrapper the mint gate
// uses. The NHI early return skips a pointless role resolution.
func (a *App) selfEnrollEligibility(ctx context.Context, u store.User) ([]string, error) {
	if userKind(u) == "nhi" {
		return make([]string, 0, 2), nil
	}
	roles, err := a.resolver.ResolveRoles(ctx, u.ID, time.Now())
	if err != nil {
		return nil, err
	}
	return channelsForRoles(u, roles), nil
}

// handleSelfEnrollToken serves POST /v1/approvals/self/enroll-token
// (requirePersonClient: a person's session or login token, a coding-harness
// session and wat_ refused, user verified active). The logged-in user mints a one-time approver enroll
// token for THEMSELF; the body carries ONLY the channel, identity fields in
// it are ignored, self-scoping is by construction, and no route mints for
// anyone else. The gate: humans only,
// holding the channel's straza-enroll-* role or straza-admin; the minted
// token is channel-stamped and consume enforces the scope. Lives on the main
// listener only: the dedicated approver listener keeps serving device-authed
// /v1/approver/* exclusively.
func (a *App) handleSelfEnrollToken(w http.ResponseWriter, r *http.Request, userID string) {
	var req struct {
		Channel string `json:"channel"`
	}
	// Plain decode: unknown fields (a user_id, a username) stay ignored.
	_ = json.NewDecoder(r.Body).Decode(&req)
	var need string
	switch req.Channel {
	case approval.EnrollChannelMobile:
		need = EnrollMobileRole
		// Phone-destined: a dud QR is refused here (phoneEnrollGuardMessage).
		// The browser channel stays open, because a browser on this machine
		// dials loopback just fine.
		if msg := a.phoneEnrollGuardMessage(); msg != "" {
			apiError(w, http.StatusConflict, msg)
			return
		}
	case approval.EnrollChannelBrowser:
		need = EnrollBrowserRole
	default:
		apiError(w, http.StatusBadRequest, "channel must be mobile or browser")
		return
	}
	if retry, limited := a.selfEnrollCheck(userID); limited {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		apiError(w, http.StatusTooManyRequests, "enroll-token cooldown active; retry shortly")
		return
	}
	u, err := a.store.Users().GetByID(r.Context(), userID)
	if err != nil {
		apiError(w, http.StatusUnauthorized, "user no longer exists")
		return
	}
	if userKind(u) == "nhi" {
		apiError(w, http.StatusForbidden, "self enrollment is for a person; agent and service identities cannot enroll an approver phone or browser")
		return
	}
	channels, err := a.selfEnrollEligibility(r.Context(), u)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "role resolution failed", err)
		return
	}
	allowed := false
	for _, ch := range channels {
		if ch == req.Channel {
			allowed = true
			break
		}
	}
	if !allowed {
		apiError(w, http.StatusForbidden, "Enrolling needs the role "+need+" or "+AdminRole+". Those roles are assigned in your IGA tool, or under Roles in the console when no IGA tool feeds Straza.")
		return
	}
	a.selfEnrollRecord(userID)
	resp, err := a.enrollTokenEnvelope(r.Context(), u, req.Channel)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "could not mint enroll token", err)
		return
	}
	a.emitEvent(r, "straza.identity.updated", map[string]any{
		"action": "approver-self-enroll-token", "user": u.ID,
	})
	writeJSON(w, http.StatusOK, resp)
}
