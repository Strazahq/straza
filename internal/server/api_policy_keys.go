package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/strazahq/straza/internal/drafts"
)

// The keys the policy parser reads as something else than the text says:
// drafts.KeyViolations holds the rule and its reasons. This gate refuses a
// text that holds one at validate and at activation. A set that is live with
// one keeps deciding as it did and is named once at boot. Admin plane: a
// control-plane read, never a request path.

// keysGate answers the request with a 400 in keysRefusal's words and
// reports whether the caller may proceed. Validate and activate share it, so
// the two surfaces never disagree.
func (a *App) keysGate(w http.ResponseWriter, text string) bool {
	if refusal := keysRefusal(text); refusal != "" {
		apiError(w, http.StatusBadRequest, refusal)
		return false
	}
	return true
}

// keysRefusal lists every key violation of text as the one answer keysGate
// and policyBlockers give, and "" when there is none.
func keysRefusal(text string) string {
	return strings.Join(drafts.KeyViolations(text), " ")
}

// warnLegacyKeys writes one WARN for each live set whose text holds a key
// that keysGate refuses today. Such a set went live before the gate, or was
// stored around the API. It is never fatal, because the set keeps deciding
// exactly as it did.
func (a *App) warnLegacyKeys(ctx context.Context) {
	sets, err := a.store.Policies().List(ctx)
	if err != nil {
		a.log.Warn("policy keys: could not audit active sets at boot", "err", err)
		return
	}
	for _, ps := range sets {
		if ps.Status != "active" {
			continue
		}
		if refusal := keysRefusal(ps.YAMLSource); refusal != "" {
			a.log.Warn("a live policy set has a key that covers more than it names or loses a fraction; it keeps deciding as it did, but the next activation of it will be refused until the key is fixed",
				"set", ps.Name, "violations", refusal)
		}
	}
}
