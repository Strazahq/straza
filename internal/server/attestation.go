package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// verifyAttestation maps a check-in payload to an attestation level. No
// measurements give none. An unmanaged install is advisory at best, because
// its hashes are recorded and never verified, and so is a check-in under a
// human client's name, which runs no install. A managed claim is judged by
// the expected-hash registry: every artifact registered for the session's
// harness and platform must be reported with a hash from that artifact's
// allowed set, and a mismatch or a missing measurement is tamper evidence
// and gives none. A harness whose managed configuration strazad publishes is
// managed only when a row of its hook configuration applies, and advisory
// without one. For any other harness nothing contradicts the claim, so it is
// managed (spec/attestation). The client names its own harness, so the level
// describes the install and not the program that checks in.
func verifyAttestation(p attestationPayload, harness string, expected []store.AttestationHash) string {
	if len(p.Hashes) == 0 {
		return store.AttestationNone
	}
	// The human clients pass the check-in below the minimum, so the level in
	// their token is all that keeps them off the data plane. A browser that
	// claims a managed install must not raise it, whatever rows exist.
	if !p.Managed || adminHarnesses[harness] {
		return store.AttestationAdvisory
	}
	allowed := map[string]map[string]bool{}
	for _, h := range expected {
		if h.Harness != "" && h.Harness != harness {
			continue
		}
		if h.Platform != "" && h.Platform != p.Platform {
			continue
		}
		if allowed[h.Artifact] == nil {
			allowed[h.Artifact] = map[string]bool{}
		}
		allowed[h.Artifact][h.Hash] = true
	}
	for artifact, set := range allowed {
		if !set[p.Hashes[artifact]] {
			return store.AttestationNone
		}
	}
	// strazad registers the hooks of these harnesses at every boot, so no such
	// row means that it is missing or was retired. A row for the binary or the
	// configuration does not stand in for it, because retiring the last hooks
	// row must not let a client in.
	if slices.Contains(harnessCfgHarnesses, harness) && len(allowed["hooks."+harness]) == 0 {
		return store.AttestationAdvisory
	}
	return store.AttestationManaged
}

// adminHarnesses are the harness names the human web clients check in with
// (embedded web console, the self-service page). A session of one of them is
// the only session that codingHarnessSession lets onto the admin plane and
// the routes that decide, so only a person checks in under these names, and
// a kit's device credential opens no such session. On enterprise they are a
// person's only id-token lane. They are exempt from the check-in
// minAttestation gate (bootstrap: admins must be able to log in before any
// hash is registered; the gateway still refuses these tokens on the data
// plane under the same minimum), and their wiring status in the sessions
// list stays blank. "self-service" is the self-service page, which checks in
// under its own name so the sessions list tells it from a console sign-in.
var adminHarnesses = map[string]bool{"console": true, "self-service": true}

// --- /v1/admin/attestation-hashes: the expected-hash registry ---

// hashRe mirrors the checkin-request schema's hash pattern.
var hashRe = regexp.MustCompile(`^sha256:[0-9a-f]{6,64}$`)

type attestationHashPayload struct {
	ID        string    `json:"id,omitempty"`
	Artifact  string    `json:"artifact"`
	Harness   string    `json:"harness,omitempty"`
	Platform  string    `json:"platform,omitempty"`
	Hash      string    `json:"hash"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	// Current says the row's hash is the wiring this server renders right
	// now for that artifact and harness. False covers every other row,
	// including an upgrade-window survivor and a harness this server does
	// not render at all, so an operator can tell what is retirable.
	Current bool `json:"current"`
}

// toAttestationHashPayload renders one registry row. Current reads the same
// boot-rendered index harnessWiringStatus classifies sessions against, so a
// row and a session never disagree about what is current.
func (a *App) toAttestationHashPayload(h store.AttestationHash) attestationHashPayload {
	return attestationHashPayload{ID: h.ID, Artifact: h.Artifact, Harness: h.Harness,
		Platform: h.Platform, Hash: h.Hash, Note: h.Note, CreatedAt: h.CreatedAt,
		Current: h.Artifact == "hooks."+h.Harness && a.harnessCfgHooks[h.Harness][h.Hash]}
}

func (a *App) handleAttestationHashesList(w http.ResponseWriter, r *http.Request) {
	rows, err := a.store.AttestationHashes().List(r.Context())
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "list attestation hashes failed", err)
		return
	}
	out := make([]attestationHashPayload, len(rows))
	for i, h := range rows {
		out[i] = a.toAttestationHashPayload(h)
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *App) handleAttestationHashCreate(w http.ResponseWriter, r *http.Request) {
	var req attestationHashPayload
	err := decodeAdmin(r.Body, &req)
	if refusedUnknownField(w, err) {
		return
	}
	if err != nil || req.Artifact == "" {
		apiError(w, http.StatusBadRequest, "artifact is required")
		return
	}
	if !hashRe.MatchString(req.Hash) {
		apiError(w, http.StatusBadRequest, "hash must match sha256:<hex> (spec/attestation)")
		return
	}
	row := store.AttestationHash{Artifact: req.Artifact, Harness: req.Harness, Platform: req.Platform,
		Hash: req.Hash, Note: req.Note}
	// Before the row and also when the row is there already, or the next
	// start would remove what this person registered.
	ctx := context.WithoutCancel(r.Context()) // both writes, also when the client leaves
	lifted, err := a.liftRetirement(ctx, row)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "create failed", err)
		return
	}
	created, err := a.store.AttestationHashes().Create(ctx, row)
	held := errors.Is(err, store.ErrConflict)
	if err != nil && !held {
		a.fail(w, r, http.StatusInternalServerError, "create failed", err)
		return
	}
	// A row that is there already stays because of this person when they
	// lifted its retirement, so that is a registration too.
	if !held || lifted {
		a.emitEvent(r, "straza.identity.updated", map[string]any{
			"action": "attestation-hash.registered", "artifact": row.Artifact,
			"harness": row.Harness, "platform": row.Platform,
		})
	}
	if held {
		apiError(w, http.StatusConflict, "this measurement is already registered")
		return
	}
	writeJSON(w, http.StatusCreated, a.toAttestationHashPayload(created))
}

func (a *App) handleAttestationHashDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// Before the row goes, so that no start finds neither and registers the
	// hash again.
	ctx := context.WithoutCancel(r.Context()) // both writes, also when the client leaves
	if err := a.rememberRetirement(ctx, id); err != nil {
		a.fail(w, r, http.StatusInternalServerError, "delete failed", err)
		return
	}
	if err := a.store.AttestationHashes().Delete(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			apiError(w, http.StatusNotFound, "no such attestation hash")
			return
		}
		a.fail(w, r, http.StatusInternalServerError, "delete failed", err)
		return
	}
	a.emitEvent(r, "straza.identity.updated", map[string]any{
		"action": "attestation-hash.removed", "id": id,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
