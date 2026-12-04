package scim

// The write half of the /Users surface: PUT, PATCH, DELETE, the activation
// cascade they share, and the create-conflict revive. users.go keeps
// list/get/create and resource rendering.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/strazahq/straza/internal/store"
)

// The 403 details of a write of a user Microsoft Entra owns:
// entraOwnsPersonMsg for a person and entraOwnsAgentMsg for an agent.
const (
	entraOwnsPersonMsg = "Straza did not accept this person, because it takes people from Microsoft Entra ID: identity.entra.read lists people. " +
		"Stop provisioning people to Straza in your identity manager, or take people out of identity.entra.read."
	entraOwnsAgentMsg = "Straza did not accept this agent, because it takes agents that are in Microsoft Entra ID from Entra: identity.entra.read lists agentUsers or agentIdentities. " +
		"Stop provisioning this agent to Straza in your identity manager, or take both kinds out of identity.entra.read."
)

// reviveRefusedMsg is the 500 detail of a create whose revive stopped,
// because Deps.Deprovision left something the deactivated user held, and
// reasonRevive is the reason on the record of each removal a revive runs.
const (
	reviveRefusedMsg = "Straza did not revive the deactivated user with this userName, because it could not remove " +
		"every approver device, machine key and agent key that the user still held. The user stays deactivated. " +
		"Send the create again, and if it fails again, the strazad log names the cause."
	reasonRevive = "revived via SCIM"
)

// entraOwned writes the refusal and answers true when Microsoft Entra owns
// any of users, so the write must not go on. A replace or a patch passes
// the stored row and the row it would write, so a write that turns an agent
// into a person, or that gives an agent an Entra agent id, is refused too.
func (s *Server) entraOwned(w http.ResponseWriter, users ...store.User) bool {
	for _, u := range users {
		if detail := s.entraOwnsDetail(u); detail != "" {
			writeError(w, http.StatusForbidden, "", detail)
			return true
		}
	}
	return false
}

// entraOwnsDetail answers the 403 detail of a write of u when Microsoft
// Entra owns u, or "" when SCIM may write u. Entra owns every person while
// Deps.EntraOwns owns people. While it owns agents, Entra owns only an agent
// of origin entra or one that holds an Entra agent id, so an identity
// manager still provisions the agents that are not in Entra.
func (s *Server) entraOwnsDetail(u store.User) string {
	kind := u.Kind()
	switch {
	case s.deps.EntraOwns == nil || !s.deps.EntraOwns(kind):
		return ""
	case kind == store.UserKindPerson:
		return entraOwnsPersonMsg
	case kind == store.UserKindAgent && (u.Origin == store.OriginEntra || u.EntraAgentID != ""):
		return entraOwnsAgentMsg
	}
	return ""
}

// reviveDeactivated turns a create that conflicts with a DEACTIVATED
// SCIM-origin row of the same userName into an in-place revive. SCIM DELETE
// is deliberately a deactivate (handleUserDelete: the kill-switch keeps
// the row), so without this an IdM's delete-then-reprovision cycle (a rehire,
// or a provisioning retry after an interrupted run, as midPoint does) would
// answer 409 on the userName forever. The row keeps its ID so audit history
// stays attached to one identity, the incoming document overwrites every
// mapped attribute, and the local password hash is wiped: deprovisioning must
// not resurrect stale credentials. Fail-closed edges: an ACTIVE row keeps the
// 409 (a live username is never stolen), a non-SCIM origin keeps the 409 (a
// local account cannot be captured through the provisioning lane), and an
// externalId held by another row still surfaces ErrConflict from Update. An
// error from Deps.Deprovision stops the revive and is answered.
func (s *Server) reviveDeactivated(ctx context.Context, u store.User) (store.User, bool, error) {
	existing, err := s.deps.Store.Users().GetByUsername(ctx, u.Username)
	if err != nil || existing.Status != store.UserDisabled || existing.Origin != store.OriginSCIM {
		return store.User{}, false, nil
	}
	// A deactivated person or agent that Entra owns is not revived, whatever
	// the create asks for, so the create keeps its 409.
	if s.entraOwnsDetail(existing) != "" {
		return store.User{}, false, nil
	}
	// A deactivation by a release before 2.4.0, or one whose removal failed,
	// left what the leaver held, so it is removed before the row is handed
	// on.
	if err := s.deps.Deprovision(ctx, existing, reasonRevive); err != nil {
		return store.User{}, false, err
	}
	u.ID = existing.ID
	if u.Attrs == "" {
		u.Attrs = "{}"
	}
	revived, err := s.deps.Store.Users().Update(ctx, u)
	if err != nil {
		return store.User{}, false, nil
	}
	if revived.Status == store.UserActive {
		s.deps.Reactivate(ctx, revived.ID)
	}
	return revived, true, nil
}

// handleUserReplace is PUT: full replace of the mapped attributes.
func (s *Server) handleUserReplace(w http.ResponseWriter, r *http.Request) {
	u, ok := s.userByID(w, r)
	if !ok {
		return
	}
	before := u
	var doc userDocument
	if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
		detail := wrongTypeDetail(err)
		if detail == "" {
			detail = "malformed JSON body"
		}
		writeError(w, http.StatusBadRequest, "invalidValue", detail)
		return
	}
	if doc.UserName == "" {
		writeError(w, http.StatusBadRequest, "invalidValue", "userName is required")
		return
	}
	active, err := parseActive(doc.Active)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}

	u.Username = doc.UserName
	u.ExternalID = doc.ExternalID
	u.Display = doc.displayName()
	u.Title = doc.Title
	u.Email = doc.email()
	// Typology on PUT: present values set, absent values stay (§3.2: an IdM
	// that does not map the extension must not clobber classification on
	// every recon; clearing goes through PATCH remove).
	if err := applyTypologyDoc(&u, doc); err != nil {
		writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	if s.entraOwned(w, before, u) {
		return
	}
	if !s.applyManager(w, r, &u, doc.managerWrite()) || s.refuseEntraAgentID(w, r, before, u) {
		return
	}
	clearNonPersonPassword(&u)
	updated, moved, err := s.writeUser(r.Context(), u)
	if errors.Is(err, store.ErrConflict) {
		if u.EntraAgentID != "" && s.refuseEntraAgentID(w, r, before, u) {
			return
		}
		writeError(w, http.StatusConflict, "uniqueness", "userName already exists")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "", "update failed")
		return
	}
	updated, err = s.applyActive(r.Context(), updated, active)
	if err != nil {
		s.userUpdated(r.Context(), before, u)
		s.sponsorsMoved(r.Context(), moved)
		s.writeActiveError(w, r, active, err)
		return
	}
	u.Status = activeStatus(u.Status, active)
	s.deps.IdentityChanged(r.Context(), "straza.identity.updated", updated.ID)
	s.userUpdated(r.Context(), before, u)
	s.sponsorsMoved(r.Context(), moved)
	writeSCIM(w, http.StatusOK, s.userResourceCtx(r.Context(), updated))
}

func (s *Server) handleUserPatch(w http.ResponseWriter, r *http.Request) {
	u, ok := s.userByID(w, r)
	if !ok {
		return
	}
	before := u
	ops, err := decodePatch(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}

	patch := userPatch{active: u.Status == store.UserActive}
	for _, op := range ops {
		if err := applyUserOp(&u, &patch, op); err != nil {
			var me mutabilityError
			if errors.As(err, &me) {
				writeError(w, http.StatusBadRequest, "mutability", err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
	}
	activeTarget := patch.active
	if s.entraOwned(w, before, u) {
		return
	}
	if !s.applyManager(w, r, &u, patch.manager) || s.refuseEntraAgentID(w, r, before, u) {
		return
	}

	clearNonPersonPassword(&u)
	updated, moved, err := s.writeUser(r.Context(), u)
	if errors.Is(err, store.ErrConflict) {
		if u.EntraAgentID != "" && s.refuseEntraAgentID(w, r, before, u) {
			return
		}
		writeError(w, http.StatusConflict, "uniqueness", "userName already exists")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "", "update failed")
		return
	}
	updated, err = s.applyActive(r.Context(), updated, activeTarget)
	if err != nil {
		s.userUpdated(r.Context(), before, u)
		s.sponsorsMoved(r.Context(), moved)
		s.writeActiveError(w, r, activeTarget, err)
		return
	}
	u.Status = activeStatus(u.Status, activeTarget)
	s.deps.IdentityChanged(r.Context(), "straza.identity.updated", updated.ID)
	s.userUpdated(r.Context(), before, u)
	s.sponsorsMoved(r.Context(), moved)
	writeSCIM(w, http.StatusOK, s.userResourceCtx(r.Context(), updated))
}

// writeUser stores u, the row a replace or a patch writes, and answers the
// row read back and the ids of the agents whose sponsor moved. It goes
// through Users().UpdateRenaming, which points every agent the stored name
// sponsors at the name written, in the transaction of the write and under
// its lock. So no agent passes to whoever gets the old name later, a write
// that fails moves none, and a write that races a rename leaves no agent
// on a name nobody holds.
func (s *Server) writeUser(ctx context.Context, u store.User) (store.User, []string, error) {
	return s.deps.Store.Users().UpdateRenaming(ctx, u)
}

// sponsorsMoved reports each of the agents ids whose sponsor a rename
// pointed at the new name, with the identity event and an update of the
// sponsor through Deps.UserWritten. An agent that cannot be read back is
// reported by its id alone, so its record is never lost.
func (s *Server) sponsorsMoved(ctx context.Context, ids []string) {
	for _, id := range ids {
		agent, err := s.deps.Store.Users().GetByID(ctx, id)
		if err != nil {
			s.deps.Log.Error("scim: an agent whose sponsor a rename moved was not read back", "user", id, "err", err)
			agent = store.User{ID: id}
		}
		s.deps.IdentityChanged(ctx, "straza.identity.updated", id)
		if s.deps.UserWritten != nil {
			s.deps.UserWritten(ctx, UserUpdated, agent, []string{"sponsor"})
		}
	}
}

// handleUserDelete deactivates (spec/scim-profile §1: SCIM never hard-deletes
// Straza identities).
func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	u, ok := s.userByID(w, r)
	if !ok || s.entraOwned(w, u) {
		return
	}
	if _, err := s.applyActive(r.Context(), u, false); err != nil {
		// A 5xx makes the IdP retry the deprovision; a 204 here would leave
		// an active user the IdP believes is gone.
		s.writeActiveError(w, r, false, err)
		return
	}
	s.deps.IdentityChanged(r.Context(), "straza.identity.deactivated", u.ID)
	written := u
	written.Status = activeStatus(u.Status, false)
	s.userUpdated(r.Context(), u, written)
	w.WriteHeader(http.StatusNoContent)
}

// userCreated reports a create, or the revive of a deactivated row, through
// Deps.UserWritten.
func (s *Server) userCreated(ctx context.Context, u store.User) {
	if s.deps.UserWritten != nil {
		s.deps.UserWritten(ctx, UserCreated, u, nil)
	}
}

// userUpdated reports a write through Deps.UserWritten with the fields that
// differ between before, the row the handler read, and written, the row it
// wrote, never the row read back, so a concurrent write to the same user
// never enters this report. A write that changed nothing reports nothing.
// A handler whose status write failed after its field write passes the
// stored status, so the fields it stored are still reported.
func (s *Server) userUpdated(ctx context.Context, before, written store.User) {
	changed := changedFields(before, written)
	if len(changed) == 0 || s.deps.UserWritten == nil {
		return
	}
	s.deps.UserWritten(ctx, UserUpdated, written, changed)
}

// clearNonPersonPassword drops the password hash of u when u is an AI agent
// or a service account, as the store's Update does, so the row a handler
// reports is the row the store wrote and a retype's record names password.
func clearNonPersonPassword(u *store.User) {
	if u.IsNHI() {
		u.PasswordHash = ""
	}
}

// changedFields answers the names of the fields that differ between before
// and after, in one fixed order. The names are the admin API's user fields,
// the names the admin PATCH records, so one reader reads both lanes. It
// never answers a value.
func changedFields(before, after store.User) []string {
	var changed []string
	for _, f := range []struct {
		name    string
		differs bool
	}{
		{"username", before.Username != after.Username},
		{"external_id", before.ExternalID != after.ExternalID},
		{"email", before.Email != after.Email},
		{"display", before.Display != after.Display},
		{"title", before.Title != after.Title},
		{"status", before.Status != after.Status},
		{"password", before.PasswordHash != after.PasswordHash},
		{"user_type", before.UserType != after.UserType},
		{"agency_mode", before.AgencyMode != after.AgencyMode},
		{"sponsor", before.Sponsor != after.Sponsor},
		{"swarm_id", before.SwarmID != after.SwarmID},
		{"ephemeral", before.Ephemeral != after.Ephemeral},
		{"entra_agent_id", before.EntraAgentID != after.EntraAgentID},
	} {
		if f.differs {
			changed = append(changed, f.name)
		}
	}
	return changed
}

// activeStatus answers the status applyActive writes for the requested
// active state: the current status when it already matches, else active or
// disabled.
func activeStatus(status string, active bool) string {
	if (status == store.UserActive) == active {
		return status
	}
	if active {
		return store.UserActive
	}
	return store.UserDisabled
}

// applyActive reconciles the stored status with the requested active state.
// A deactivation is Deps.Deactivate, which writes the status with the
// user's revocation, so a refused write leaves the user active for the next
// reconciliation. A store failure is returned, never swallowed: reporting
// success on a failed deactivation would make the IdP mark the user
// deprovisioned and stop retrying (fail open).
func (s *Server) applyActive(ctx context.Context, u store.User, active bool) (store.User, error) {
	status := activeStatus(u.Status, active)
	if status == u.Status {
		return u, nil
	}
	if !active {
		return s.deps.Deactivate(ctx, u.ID, "deactivated via SCIM")
	}
	u.Status = status
	updated, err := s.deps.Store.Users().Update(ctx, u)
	if err != nil {
		s.deps.Log.Error("scim: status update failed", "user", u.ID, "err", err)
		return u, err
	}
	s.deps.Reactivate(ctx, u.ID)
	return updated, nil
}

// writeActiveError answers an applyActive that failed. A failed
// deactivation answers the status and the detail Deps.DeactivationFailed
// words, which also records it, or 404 when the user's row went meanwhile.
// A failed reactivation answers 500.
func (s *Server) writeActiveError(w http.ResponseWriter, r *http.Request, active bool, err error) {
	switch {
	case active:
		writeError(w, http.StatusInternalServerError, "", "status update failed")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "", "no such user")
	default:
		status, detail := s.deps.DeactivationFailed(r, err)
		writeError(w, status, "", detail)
	}
}
