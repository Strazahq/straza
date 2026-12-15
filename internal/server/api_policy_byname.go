package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/policy"
)

// harnessTools is the table of harness tools the built-in mappings classify,
// which the by-name gate of spec/policyset revision 26 reads. The mappings
// are embedded, so the table never changes within a process.
var harnessTools = sync.OnceValues(agentguard.ClassifiedTools)

// byNameGate answers the request with a 400 in byNameRefusal's words, or a
// 500 when the active snapshot cannot be read, and reports whether the
// caller may proceed. It is the draft check's gate
// (drafts.ByNameViolations) at validate, so the two surfaces never disagree.
// Admin plane: a control-plane read, never a request path.
func (a *App) byNameGate(w http.ResponseWriter, r *http.Request, doc policy.Document) bool {
	refusal, err := a.byNameRefusal(r.Context(), doc)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "the active policy sets could not be read", err)
		return false
	}
	if refusal != "" {
		apiError(w, http.StatusBadRequest, refusal)
		return false
	}
	return true
}

// byNameRefusal lists every by-name violation of doc against the set of the
// same name the active snapshot carries, as the one sentence byNameGate and
// policyBlockers answer, and "" when there is none. It reads the snapshot
// only when a rule of doc names harness tools, and the error is a failed
// read of it.
func (a *App) byNameRefusal(ctx context.Context, doc policy.Document) (string, error) {
	if !slices.ContainsFunc(doc.Spec.Rules, policy.Rule.NamesHarnessTools) {
		return "", nil
	}
	var world drafts.World
	if err := a.readPolicies(ctx, &world); err != nil {
		return "", err
	}
	var live policy.Document
	if p, ok := world.Policies[doc.Metadata.Name]; ok {
		live, _ = policy.Parse([]byte(p.Text))
	}
	return strings.Join(drafts.ByNameViolations(doc, live, harnessTools), "; "), nil
}
