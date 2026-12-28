package server

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// policyBlockers answers, in the order validate runs them, the sentence
// with which each of roleGates, obligationsGate, keysGate, byNameGate and
// compileGate refuses doc, the document of text, and none when doc passes
// them all. It writes no answer, so PUT can save a set that is still being
// written and say what turn-on would refuse in it. The error is a failed
// read of the role table or of the active snapshot, which is no blocker.
func (a *App) policyBlockers(r *http.Request, doc policy.Document, text string) ([]string, error) {
	roles, err := a.roleRefusal(r.Context(), doc)
	if err != nil {
		return nil, err
	}
	byName, err := a.byNameRefusal(r.Context(), doc)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, refusal := range []string{roles, obligationsRefusal(doc), keysRefusal(text), byName, compileRefusal(doc)} {
		if refusal != "" {
			out = append(out, refusal)
		}
	}
	return out, nil
}

// unappliedEditReason is the close reason of a saved edit that a turn-off
// of the set %s closed without applying it.
const unappliedEditReason = "%s was turned off with its published text, because this edit does not pass the checks"

// policyActivation is the 200 answer of the activate route: the status
// asked for, the snapshot running after the call, and whether the call
// changed the live state. Changed is false when the set was already in
// the asked state and nothing was written. UnappliedEdit and Blockers name
// the saved edit a turn-off closed without applying it, and what the
// checks refused in it.
type policyActivation struct {
	Status        string   `json:"status"`
	Snapshot      string   `json:"snapshot"`
	Changed       bool     `json:"changed"`
	UnappliedEdit string   `json:"unappliedEdit,omitempty"`
	Blockers      []string `json:"blockers,omitempty"`
}

// turnOff is the change of a turn-off of the set of row, which live and
// the open saved edit held, when found, describe. The set goes off with
// the saved edit's text, or with its published text when there is no
// saved edit, and the saved edit is closed. A saved edit that fails the
// checks of turn-on, or no longer parses, is closed without being applied:
// the set goes off with its published text, which for a set the snapshot
// does not carry is its stored text, and the answer it returns names the
// edit and what the checks refused in it. The error is a failed lookup of
// the checks.
func (a *App) turnOff(r *http.Request, live drafts.World, row store.PolicySet, saved store.DraftRow, held []store.DraftItemRow, found bool) (directChange, policyActivation, error) {
	name := row.Name
	published, on := live.Policies[name]
	text, reason := published.Text, name+" was turned off, and it keeps this edit's text while it is off"
	if !on {
		text = row.YAMLSource
	}
	var off policyActivation
	if found {
		var blockers []string
		doc, err := policy.Parse([]byte(held[0].Doc))
		if err != nil {
			blockers = []string{err.Error()}
		} else if blockers, err = a.policyBlockers(r, doc, held[0].Doc); err != nil {
			return directChange{}, policyActivation{}, err
		}
		if len(blockers) == 0 {
			text = held[0].Doc
		} else {
			reason = fmt.Sprintf(unappliedEditReason, name)
			off = policyActivation{UnappliedEdit: strconv.FormatInt(saved.ID, 10), Blockers: blockers}
		}
	}
	return directChange{Item: drafts.Item{Kind: drafts.KindPolicySet, Name: name, Op: drafts.OpOff, Doc: text},
		Close: []store.SlotClose{{Slot: "policy:" + name, Reason: reason}}}, off, nil
}
