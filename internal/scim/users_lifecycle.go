package scim

// The write half of the /Users surface: PUT, PATCH, DELETE, the activation
// cascade they share, and the create-conflict revive. users.go keeps
// list/get/create and resource rendering.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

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
// because Deps.Deprovision left something the deactivated user held.
// reasonRevive is the reason on the record of each removal a revive runs,
// and reasonDeactivate the one on every record of a deactivation.
const (
	reviveRefusedMsg = "Straza did not revive the deactivated user with this userName, because it could not remove " +
		"every stored sign-in, approver device, machine key and agent key that the user still held. The user stays deactivated. " +
		"Send the create again, and if it fails again, the strazad log names the cause."
	reasonRevive     = "revived via SCIM"
	reasonDeactivate = "deactivated via SCIM"
)

// The 500 details of a replace or a patch whose attribute write failed, each
// formatted with the user's id. deactivatedOnlyMsg is the one of a request
// whose deactivation went through all the same, and deactivatedNotRenamedMsg
// the one of a request that also asked for a userName another user has.
const (
	deactivatedNotRenamedMsg = "userName already exists. The user is deactivated, and no other change of this request is stored"
	userNotStoredMsg         = "The write to Straza's database failed, so the changes to this user may not be stored. " +
		"Send the request again. If it fails again, the strazad log names the cause under user id %s."
	deactivatedOnlyMsg = "The user is deactivated, but the write of the other changes in this request to Straza's database failed, so they may not be stored. " +
		"Send the request again. If it fails again, the strazad log names the cause under user id %s."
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
	existing, err := s.deps.Store.Users().GetByUsernameAnyCase(ctx, u.Username)
	if err != nil || existing.Status != store.UserDisabled || existing.Origin != store.OriginSCIM {
		return store.User{}, false, nil
	}
	// A deactivated person or agent that Entra owns is not revived, whatever
	// the create asks for, so the create keeps its 409.
	if s.entraOwnsDetail(existing) != "" {
		return store.User{}, false, nil
	}
	// A deactivation by a release before 2.4.0, one whose removal failed and
	// an admin's disable each left what the leaver held, so it is removed
	// before the row is handed on.
	if _, err := s.deps.Deprovision(ctx, existing, reasonRevive); err != nil {
		return store.User{}, false, err
	}
	u.ID, u.Username = existing.ID, existing.Username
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

	u.Username = keepSpelling(before.Username, doc.UserName)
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
		s.writeUserConflict(w, r, before, u, !active, err)
		return
	}
	if err != nil {
		s.writeUserFailed(w, r, before, !active, err)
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
	u.Username = keepSpelling(before.Username, u.Username)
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
		s.writeUserConflict(w, r, before, u, patch.activeSet && !activeTarget, err)
		return
	}
	if err != nil {
		s.writeUserFailed(w, r, before, patch.activeSet && !activeTarget, err)
		return
	}
	if patch.activeSet {
		updated, err = s.applyActive(r.Context(), updated, activeTarget)
	}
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

// keepSpelling answers the username a write that sent the userName sent
// stores for the user named have. userName ignores case, so one that differs
// from have in nothing else is the same name and renames nobody. A policy
// names a user as stored, and would stop matching at another spelling.
func keepSpelling(have, sent string) string {
	if strings.EqualFold(have, sent) {
		return have
	}
	return sent
}

// writeUser stores u, the row a replace or a patch writes, and answers the
// row read back and the ids of the agents whose sponsor moved. It goes
// through Users().UpdateRenaming, which points every agent the stored name
// sponsors at the name written, in the transaction of the write and under
// its lock. So no agent passes to whoever gets the old name later, a write
// that fails moves none, and a write that races a rename leaves no agent
// on a name nobody holds.
//
// A write that ended with an error may be stored all the same, and the
// request sent again would then find nothing to change and report nothing.
// So the row is read again, and one that holds this write is answered as if
// the write had answered. UpdatedAt tells this write from another one of the
// same values, which reports itself.
func (s *Server) writeUser(ctx context.Context, u store.User) (store.User, []string, error) {
	written, moved, err := s.deps.Store.Users().UpdateRenaming(ctx, u)
	if err == nil || written.ID == "" {
		return written, moved, err
	}
	rctx, cancel := afterCommit(ctx)
	defer cancel()
	stored, readErr := s.deps.Store.Users().GetByID(rctx, u.ID)
	if readErr != nil || !stored.UpdatedAt.Equal(written.UpdatedAt) {
		return store.User{}, nil, err
	}
	return stored, moved, nil
}

// readBackTimeout bounds one read that follows a stored change.
const readBackTimeout = 5 * time.Second

// afterCommit answers the context of one read that follows a stored change:
// ctx's values without its cancel or its deadline, so a client that left
// cannot cut it, and at most readBackTimeout for the store.
func afterCommit(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), readBackTimeout)
}

// writeUserFailed answers a replace or a patch whose attribute write failed
// with err. before is the row the handler read. A request that deactivates
// the user still does so, because the identity manager counts on an
// immediate refusal and the status write can land where this one did not.
// One Error record names the user and err: this one, or the one of
// Deps.DeactivationFailed when the deactivation failed too. A request whose
// context has ended writes none, as Deps.DeactivationFailed does.
func (s *Server) writeUserFailed(w http.ResponseWriter, r *http.Request, before store.User, deactivate bool, err error) {
	ctx, detail := r.Context(), userNotStoredMsg
	if deactivate {
		if !s.deactivateAlone(w, r, before, err) {
			return
		}
		detail = deactivatedOnlyMsg
	}
	if ctx.Err() == nil {
		s.deps.Log.Error("scim: the attributes of a user could not be written", "user", before.ID, "deactivated", deactivate, "err", err)
	}
	writeError(w, http.StatusInternalServerError, "", fmt.Sprintf(detail, before.ID))
}

// writeUserConflict answers a replace or a patch that would give the user u,
// read as before, a name or an id another user holds. A request that
// deactivates the user still does so, as in writeUserFailed, because a leaver
// whose rename is refused is a leaver all the same.
func (s *Server) writeUserConflict(w http.ResponseWriter, r *http.Request, before, u store.User, deactivate bool, err error) {
	detail := "userName already exists"
	if deactivate {
		if !s.deactivateAlone(w, r, before, err) {
			return
		}
		detail = deactivatedNotRenamedMsg
	}
	if u.EntraAgentID != "" && s.refuseEntraAgentID(w, r, before, u) {
		return
	}
	writeError(w, http.StatusConflict, "uniqueness", detail)
}

// deactivateAlone deactivates the user before, of whom a request could write
// nothing else because of err, and reports it. It answers the error itself
// and false when that fails too.
func (s *Server) deactivateAlone(w http.ResponseWriter, r *http.Request, before store.User, err error) bool {
	ctx := r.Context()
	if _, derr := s.applyActive(ctx, before, false); derr != nil {
		// %v keeps err out of the chain that says whether the
		// deactivation may have been stored.
		s.writeActiveError(w, r, false, fmt.Errorf("user %s: %w (the write of the attributes before it failed too: %v)", before.ID, derr, err))
		return false
	}
	written := before
	written.Status = activeStatus(before.Status, false)
	s.deps.IdentityChanged(ctx, "straza.identity.updated", before.ID)
	s.userUpdated(ctx, before, written)
	return true
}

// sponsorsMoved reports each of the agents ids whose sponsor a rename
// pointed at the new name, with the identity event and an update of the
// sponsor through Deps.UserWritten. An agent that cannot be read back is
// reported by its id alone, so its record is never lost.
func (s *Server) sponsorsMoved(ctx context.Context, ids []string) {
	for _, id := range ids {
		rctx, cancel := afterCommit(ctx)
		agent, err := s.deps.Store.Users().GetByID(rctx, id)
		cancel()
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
// reconciliation. A deactivation of a user who is already not active is
// Deps.Deprovision, because whatever made the user inactive may have kept what
// a deactivation removes. A store failure is returned, never swallowed: reporting
// success on a failed deactivation would make the IdP mark the user
// deprovisioned and stop retrying (fail open).
func (s *Server) applyActive(ctx context.Context, u store.User, active bool) (store.User, error) {
	status := activeStatus(u.Status, active)
	switch {
	case !active && status == u.Status:
		// What could not be removed is logged, and the next deactivation and
		// a revive remove it, as after a deactivation that wrote the status.
		u, _ = s.deps.Deprovision(ctx, u, reasonDeactivate)
		return u, nil
	case !active:
		return s.deps.Deactivate(ctx, u.ID, reasonDeactivate)
	case status == u.Status:
		return u, nil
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
