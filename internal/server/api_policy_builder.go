package server

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/policy"
)

// Policy Builder server half: validate answers with
// the REAL parser (never a UI-side reimplementation); simulate evaluates an
// event + subject against the ACTIVE snapshot and, optionally, a draft
// PolicySet overlaid in place of its same-named stored set: the
// "active says ALLOW, draft says DENY" delta shown before activation.
// Admin plane: store reads are allowed; nothing here mutates state.

// handlePolicyValidate parses PolicySet YAML and answers ok + a structural
// summary, or 400 with the parser's message verbatim.
func (a *App) handlePolicyValidate(w http.ResponseWriter, r *http.Request) {
	raw, ok := readPolicyBody(w, r)
	if !ok {
		return
	}
	if yamlRefused(w, http.StatusBadRequest, string(raw)) {
		return
	}
	doc, err := policy.Parse(raw)
	if err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Revision 15: approve.roles must name approver-kind roles (or
	// straza-admin). Revision 16: match.roles must name application-kind
	// roles (the roles that carry tools; unknown names stay legal
	// selectors). Same gate as activation, same words, so the Builder and a
	// git-imported set hear the refusal at the same moment.
	if !a.roleGates(w, r, doc) {
		return
	}
	// Revision 18: the retired obligations list is refused with the fix
	// named. Same gate as activation, same words.
	if !a.obligationsGate(w, doc) {
		return
	}
	// A key that is there and names nothing reads as no key at all, which the
	// parsed document no longer shows, so this gate reads the text.
	if !a.keysGate(w, string(raw)) {
		return
	}
	// Revision 26: a rule that names harness tools is refused in the draft
	// check's words, against the set the active snapshot carries.
	if !a.byNameGate(w, r, doc) {
		return
	}
	if !compileGate(w, doc) {
		return
	}
	// One computation for validate AND the list summary (api_policy.go):
	// the two surfaces must never disagree about what a set contains.
	s := summarizePolicy(doc)
	out := map[string]any{
		"ok":       true,
		"name":     s.Name,
		"rules":    s.Rules,
		"priority": s.Priority,
	}
	if len(s.MatchRoles) > 0 {
		out["matchRoles"] = s.MatchRoles
	}
	if s.Capture != "" {
		out["capture"] = s.Capture
	}
	// Non-fatal author warnings (spec/policyset rev 10): a valid set can
	// still contain a predicate no subject can satisfy today; say so at
	// validate time, where the Builder shows it, not after activation.
	// warnings keeps the original []string wire shape; advisories is the
	// typed twin (0.84.0): code + severity + rule so the console keys
	// tone and placement without guessing from prose. Since 0.85.0 the
	// list also carries the server-known events coverage, via the same
	// helper the activate-time log speaks.
	if adv := a.policyAdvisories(doc); len(adv) > 0 {
		texts := make([]string, len(adv))
		for i, a := range adv {
			texts[i] = a.Text
		}
		out["warnings"] = texts
		out["advisories"] = adv
	}
	writeJSON(w, http.StatusOK, out)
}

// compileGate reports whether doc compiles on its own, as validate and
// activate both check, and refuses it otherwise with 400 in compileRefusal's
// words.
func compileGate(w http.ResponseWriter, doc policy.Document) bool {
	if refusal := compileRefusal(doc); refusal != "" {
		apiError(w, http.StatusBadRequest, refusal)
		return false
	}
	return true
}

// compileRefusal is the compiler's sentence for doc, such as a Rego module
// that calls a refused built-in, which compileGate and policyBlockers
// answer, and "" when doc compiles on its own.
func compileRefusal(doc policy.Document) string {
	if _, err := policy.NewEngine([]policy.Document{doc}, policy.EffectAllow); err != nil {
		return err.Error()
	}
	return ""
}

// hasAccess reports whether any of the roles holds a binding on app whose
// matchers admit tool, read from the gateway's in-memory binding table. On
// the native straza app it answers what the gateway's tier one and grantedOf
// answer: true for a drafting tool and a role set holding
// straza-draft-config, and false otherwise.
func (a *App) hasAccess(roles []string, app, tool string) bool {
	if app == nativeAppName {
		return nativeListed(tool, roles) && grantedOf(gwTarget{app: app, tool: tool})
	}
	held := make(map[string]bool, len(roles))
	for _, r := range roles {
		held[r] = true
	}
	bindings, _ := a.gateway.bindings.Load().([]gwBinding)
	for _, b := range bindings {
		if b.App == app && held[b.Role] && manager.MatchAnyGlob(b.Matchers, tool) {
			return true
		}
	}
	return false
}

// simulateRequest is the builder's what-if: one event, one subject (explicit
// roles or a user to resolve), optionally a draft PolicySet YAML.
type simulateRequest struct {
	Event   policy.Event `json:"event"`
	Subject struct {
		User        string   `json:"user,omitempty"` // id or username; resolved server-side
		Roles       []string `json:"roles,omitempty"`
		Attestation string   `json:"attestation,omitempty"`
	} `json:"subject"`
	Draft string `json:"draft,omitempty"`
}

func (a *App) handlePolicySimulate(w http.ResponseWriter, r *http.Request) {
	var req simulateRequest
	err := decodeAdmin(io.LimitReader(r.Body, maxPolicyBody), &req)
	if refusedUnknownField(w, err) {
		return
	}
	if err != nil {
		apiError(w, http.StatusBadRequest, "malformed request")
		return
	}
	if req.Draft != "" && yamlRefused(w, http.StatusBadRequest, req.Draft) {
		return
	}
	if req.Event.Kind == "" {
		apiError(w, http.StatusBadRequest, "event.kind is required (e.g. tool.pre)")
		return
	}

	sub := policy.Subject{
		User: req.Subject.User, Roles: req.Subject.Roles,
		Attestation: req.Subject.Attestation,
	}
	var refusedUser string
	if req.Subject.User != "" && len(req.Subject.Roles) == 0 {
		u, err := a.store.Users().GetByID(r.Context(), req.Subject.User)
		if err != nil {
			if u, err = a.store.Users().GetByUsername(r.Context(), req.Subject.User); err != nil {
				apiError(w, http.StatusNotFound, "no such user (pass roles explicitly to simulate a hypothetical)")
				return
			}
		}
		roles, err := a.resolver.ResolveRoles(r.Context(), u.ID, time.Now())
		if err != nil {
			a.fail(w, r, http.StatusInternalServerError, "role resolution failed", err)
			return
		}
		sub.User = u.Username
		for _, role := range roles {
			sub.Roles = append(sub.Roles, role.Name)
		}
		// Typology rides the user lane too (revision 9): a simulation must
		// hit identity-scoped sets exactly like the live checkin subject.
		sub.UserType, sub.AgencyMode, sub.SwarmID = u.UserType, u.AgencyMode, u.SwarmID
		_, refusedUser = a.userRefusal(u)
	}
	if len(sub.Roles) == 0 && sub.User == "" {
		apiError(w, http.StatusBadRequest, "subject.user or subject.roles is required")
		return
	}
	// The granted fact is never trusted from the body (spec/policyset
	// revision 17): for an mcp.call it is recomputed from the in-memory
	// binding table, so Test a call never says allow for a tool the
	// subject has no access to.
	req.Event.Granted = req.Event.Tool == policy.ToolMCPCall && a.hasAccess(sub.Roles, req.Event.App, req.Event.ToolName)
	// The decision point tags a shell command's interpreter before it
	// evaluates, so simulate does too, or an interpreters rule never fires.
	tagInterpreter(&req.Event)

	// On a server that pins an object type the object gate runs first, as
	// at the gateway: its refusal is the answer, and no engine runs.
	var refused *policy.Decision
	out := map[string]any{"subject": sub, "snapshot": a.snapshots.Current().ID}
	if refusedUser != "" {
		// The gateway refuses a disabled or revoked user's calls before
		// the object gate and the engine, so neither runs here either.
		refused = &policy.Decision{Effect: policy.EffectDeny, Reason: refusedUser}
	} else if req.Event.Tool == policy.ToolMCPCall {
		if oc, ok := a.checkObject(sub.Roles, req.Event.App, req.Event.ToolName, req.Event.Args); ok {
			sim := oc.sim()
			if sim.Refusal != "" {
				refused = &policy.Decision{Effect: policy.EffectDeny, Reason: sim.Refusal}
			}
			if sim.Refusal != "" || sim.Reach != manager.ReachNone {
				out["object"] = sim
			}
		}
	}
	if refused != nil {
		out["active"] = *refused
	} else {
		out["active"] = a.classified(r.Context(), req.Event, a.snapshots.Current().Engine.Evaluate(req.Event, sub))
	}

	if req.Draft != "" {
		draftDoc, err := policy.Parse([]byte(req.Draft))
		if err != nil {
			apiError(w, http.StatusBadRequest, "draft: "+err.Error())
			return
		}
		// The draft replaces its same-named stored set among the ACTIVE ones
		// (or joins them when new): exactly what activation would produce.
		sets, err := a.store.Policies().List(r.Context())
		if err != nil {
			a.fail(w, r, http.StatusInternalServerError, "list policies failed", err)
			return
		}
		docs := []policy.Document{draftDoc}
		for _, ps := range sets {
			if ps.Status != "active" || ps.Name == draftDoc.Metadata.Name {
				continue
			}
			doc, err := policy.Parse([]byte(ps.YAMLSource))
			if err != nil {
				continue // a stored set that no longer parses can't affect the draft run
			}
			docs = append(docs, doc)
		}
		eng, err := policy.NewEngine(docs, a.cfg.Governance.LocalToolDefault)
		if err != nil {
			apiError(w, http.StatusBadRequest, "draft: "+err.Error())
			return
		}
		if refused != nil {
			out["draft"] = *refused
		} else {
			out["draft"] = a.classified(r.Context(), req.Event, eng.Evaluate(req.Event, sub))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// classified answers d as the hook and gateway lanes act on it: an allow
// that carries Classify goes through resolveClassify, the function both
// lanes call, and loses the flag, because the answer then holds the
// classifier's verdict. Every other decision comes back unchanged.
func (a *App) classified(ctx context.Context, ev policy.Event, d policy.Decision) policy.Decision {
	if d.Effect != policy.EffectAllow || !d.Classify {
		return d
	}
	d = a.resolveClassify(ctx, "simulate", ev, d)
	d.Classify = false
	return d
}
