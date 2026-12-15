package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// regoEscape is a Rego module that calls glob.match, which the compiler
// refuses, as the spec of a set: appended to a set's text, the set parses
// and does not compile.
const regoEscape = "  escape:\n    rego: |\n      package straza.ext\n\n      deny contains msg if { glob.match(\"a*\", [], \"abc\"); msg := \"no\" }\n"

// byNameBash is a set whose rule allows by name a harness tool Straza
// already classifies, which the by-name gate refuses.
const byNameBash = "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: { name: by-name-gate }\nspec:\n  rules:\n" +
	"    - id: allow-it\n      tools: [other]\n      toolNames: { allow: [Bash] }\n"

// unappliedReason is the close reason of a saved edit that a turn-off
// closed without applying it.
const unappliedReason = "drift-probe was turned off with its published text, because this edit does not pass the checks"

// validated answers the sentence validate refuses text with, "" when it
// passes.
func (p *policyRig) validated(t *testing.T, text string) string {
	t.Helper()
	code, body, _ := adminBytes(t, "POST", p.base+"/v1/admin/policies/validate", p.tok, "application/yaml", []byte(text))
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil || (code == http.StatusOK) != (out.Error == "") {
		t.Fatalf("validate answered %d %s", code, body)
	}
	return out.Error
}

// blockersOf answers the blockers of an answer, nil when the key is
// absent, and fails the test when the key is there and empty.
func blockersOf(t *testing.T, out map[string]any) []string {
	t.Helper()
	raw, ok := out["blockers"]
	if !ok {
		return nil
	}
	list, _ := raw.([]any)
	if len(list) == 0 {
		t.Fatalf("the answer %v carries an empty blockers key", out)
	}
	got := make([]string, len(list))
	for i, v := range list {
		got[i], _ = v.(string)
	}
	return got
}

// lookupFaults wraps a store so that, once armed, the first read of the
// role table after the next read of a set's row fails, standing in for a
// database that fails the lookup of the checks and nothing before it.
type lookupFaults struct {
	store.Store
	armed    atomic.Bool
	failNext atomic.Bool
}

func (s *lookupFaults) Policies() store.PolicyRepo {
	return lookupFaultsPolicies{s.Store.Policies(), s}
}
func (s *lookupFaults) Roles() store.RoleRepo { return lookupFaultsRoles{s.Store.Roles(), s} }

type lookupFaultsPolicies struct {
	store.PolicyRepo
	s *lookupFaults
}

func (r lookupFaultsPolicies) GetByName(ctx context.Context, name string) (store.PolicySet, error) {
	if r.s.armed.CompareAndSwap(true, false) {
		r.s.failNext.Store(true)
	}
	return r.PolicyRepo.GetByName(ctx, name)
}

type lookupFaultsRoles struct {
	store.RoleRepo
	s *lookupFaults
}

func (r lookupFaultsRoles) List(ctx context.Context) ([]store.Role, error) {
	if r.s.failNext.CompareAndSwap(true, false) {
		return nil, errors.New("injected: the database refused the statement")
	}
	return r.RoleRepo.List(ctx)
}

// TestPolicyApplyAnswersWhatTurnOnRefuses pins the blockers of PUT: a set
// that parses is stored and keeps its status whichever check it fails, and
// the answer carries, in validate's order, the sentence each failing check
// refuses it with, which is what validate answers for the same text. A set
// that passes answers no blockers key. An edit to a live set is saved and
// the published text keeps deciding. A failed lookup of the checks answers
// 500 and stores nothing.
func TestPolicyApplyAnswersWhatTurnOnRefuses(t *testing.T) {
	t.Parallel()
	appRole := func(t *testing.T, p *policyRig) {
		if _, err := p.app.store.Roles().Create(context.Background(), store.Role{Name: "blk-deciders", Kind: store.RoleKindApplication, Plane: store.RolePlaneAccess}); err != nil {
			t.Fatal(err)
		}
	}
	live := func(t *testing.T, p *policyRig) { p.live(t, "drift-probe", driftProbeV1) }
	obligations := withObligations("obligations: [notify]")
	tests := []struct {
		name  string
		setup func(*testing.T, *policyRig)
		set   string // the name of the set in text
		text  string
		// alone are the texts whose validate refusals, in order, are the
		// blockers, each failing one check only.
		alone  []string
		phrase []string // a phrase of each blocker, naming its check
		status int
		live   bool // the text is an edit to the live set, published with driftProbeV1
		fault  bool // the lookup of the checks fails
	}{
		{name: "an approve pool that names an application role", setup: appRole, set: "drift-probe",
			text:  strings.Replace(driftProbeRefused, "no-such-approvers", "blk-deciders", 1),
			alone: []string{strings.Replace(driftProbeRefused, "no-such-approvers", "blk-deciders", 1)}, phrase: []string{"approve.roles names"},
			status: http.StatusCreated},
		{name: "the retired obligations list", set: "obligations-gate", text: obligations, alone: []string{obligations},
			phrase: []string{"obligations are not supported and never ran"}, status: http.StatusCreated},
		{name: "a by-name rule its gate refuses", set: "by-name-gate", text: byNameBash, alone: []string{byNameBash},
			phrase: []string{"toolNames.allow names Bash"}, status: http.StatusCreated},
		{name: "a Rego module that does not compile", set: "sim-guardrails", text: guardrailsYAML + regoEscape, alone: []string{guardrailsYAML + regoEscape},
			phrase: []string{"its Rego module calls glob.match"}, status: http.StatusCreated},
		{name: "two checks at once, in validate's order", set: "obligations-gate", text: obligations + regoEscape,
			alone:  []string{obligations, withObligations("") + regoEscape},
			phrase: []string{"obligations are not supported and never ran", "its Rego module calls glob.match"}, status: http.StatusCreated},
		{name: "a set that passes", set: "sim-guardrails", text: guardrailsYAML, status: http.StatusCreated},
		{name: "an edit to a live set that does not compile", setup: live, set: "drift-probe", text: driftProbeV1 + regoEscape,
			alone: []string{driftProbeV1 + regoEscape}, phrase: []string{"its Rego module calls glob.match"}, status: http.StatusOK, live: true},
		{name: "an edit to a live set that passes", setup: live, set: "drift-probe", text: driftProbeV2, status: http.StatusOK, live: true},
		{name: "a failed lookup of the checks", set: "drift-probe", text: driftProbeV1, status: http.StatusInternalServerError, fault: true},
		{name: "a failed lookup of the checks on an edit to a live set", setup: live, set: "drift-probe", text: driftProbeV2,
			status: http.StatusInternalServerError, live: true, fault: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &lookupFaults{}
			p := newPolicyRig(t, func(a *App) { f.Store, a.store = a.store, f })
			if tc.setup != nil {
				tc.setup(t, p)
			}
			var want []string
			for i, text := range tc.alone {
				sentence := p.validated(t, text)
				if !strings.Contains(sentence, tc.phrase[i]) {
					t.Fatalf("validate refuses %q, which is not the check that says %q", sentence, tc.phrase[i])
				}
				want = append(want, sentence)
			}
			gen, dump := p.generation(t), storeDump(t, p.app)
			f.armed.Store(tc.fault)
			code, out := p.put(t, tc.text)
			f.armed.Store(false)
			if code != tc.status {
				t.Fatalf("PUT = %d %v; want %d", code, out, tc.status)
			}
			if tc.fault {
				if out["error"] != policyLookupFailed || out["correlation_id"] == nil {
					t.Errorf("the failed lookup answered %v; want %q with a correlation id", out, policyLookupFailed)
				}
				if p.generation(t) != gen || storeDump(t, p.app) != dump {
					t.Error("a PUT whose lookup failed stored something")
				}
				return
			}
			if got := blockersOf(t, out); !reflect.DeepEqual(got, want) {
				t.Errorf("blockers = %q; want %q", got, want)
			}
			if tc.live {
				if _, items := savedEditOf(t, p.app, tc.set); len(items) != 1 || items[0].Doc != tc.text {
					t.Errorf("the saved edit holds %+v; want the text sent", items)
				}
				if publishedText(t, p.app, tc.set) != driftProbeV1 || probeReason(t, p.app) != "Straza: v1" {
					t.Error("the edit to a live set was published")
				}
				return
			}
			if row := rowOf(t, p.app, tc.set); row.YAMLSource != tc.text || row.Status != "draft" {
				t.Errorf("the row is %s with %q; want off with the text sent", row.Status, row.YAMLSource)
			}
		})
	}
}

// TestPolicyTurnOffKeepsThePublishedTextOfAFailingEdit pins turning a set off
// while it holds a saved edit. An edit that passes the checks of turn-on
// becomes the set's stored text. An edit that does not, because it does not
// compile or no longer parses, leaves the set off with its published text, is
// closed with its own reason and stays readable through the drafts route, and
// the answer names it with what the checks refused. With no saved edit, and
// on a second turn-off, the answer names no edit. A failed lookup of the
// checks answers 500 and changes nothing.
func TestPolicyTurnOffKeepsThePublishedTextOfAFailingEdit(t *testing.T) {
	t.Parallel()
	const turnedOffReason = "drift-probe was turned off, and it keeps this edit's text while it is off"
	unparsable := strings.Replace(driftProbeV1, "effect: deny", "effect: maybe", 1)
	if _, err := policy.Parse([]byte(unparsable)); err == nil {
		t.Fatal("the unparsable edit parses")
	}
	tests := []struct {
		name string
		// edit is the saved edit's text, "" for none. raw stores it straight
		// into the store, as only a text that no longer parses can be.
		edit string
		raw  bool
		// off leaves the set off with the edit left open on it, as only a
		// replica of the release before drafts leaves it.
		off     bool
		again   bool // turn the set off twice
		fault   bool
		status  int
		text    string // the set's stored text after the turn-off
		reason  string // the saved edit's close reason, "" when there is none
		refused bool   // the answer names the saved edit and its blockers
		changed bool
	}{
		{name: "a saved edit that passes", edit: driftProbeV2, status: http.StatusOK, text: driftProbeV2, reason: turnedOffReason, changed: true},
		{name: "a saved edit that does not compile", edit: driftProbeV1 + regoEscape, status: http.StatusOK, text: driftProbeV1,
			reason: unappliedReason, refused: true, changed: true},
		{name: "a saved edit that no longer parses", edit: unparsable, raw: true, status: http.StatusOK, text: driftProbeV1,
			reason: unappliedReason, refused: true, changed: true},
		{name: "a set that is off with a saved edit that does not compile", edit: driftProbeV1 + regoEscape, raw: true, off: true,
			status: http.StatusOK, text: driftProbeV1, reason: unappliedReason, refused: true, changed: true},
		{name: "no saved edit", status: http.StatusOK, text: driftProbeV1, changed: true},
		{name: "a second turn-off", again: true, status: http.StatusOK, text: driftProbeV1},
		{name: "a failed lookup of the checks", edit: driftProbeV1 + regoEscape, fault: true, status: http.StatusInternalServerError, text: driftProbeV1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := &lookupFaults{}
			p := newPolicyRig(t, func(a *App) { f.Store, a.store = a.store, f })
			if tc.off {
				p.mustPut(t, driftProbeV1, http.StatusCreated)
			} else {
				p.live(t, "drift-probe", driftProbeV1)
			}
			var want []string
			if tc.refused {
				want = []string{p.validated(t, tc.edit)}
			}
			switch {
			case tc.raw:
				item := store.DraftItemRow{Kind: "PolicySet", Name: "drift-probe", Op: "put", Doc: tc.edit}
				if !tc.off {
					item.Base, item.BaseOp, item.BaseDoc = publishedFingerprint("drift-probe", driftProbeV1), "put", driftProbeV1
				}
				if _, err := p.app.store.Drafts().Create(ctx, store.DraftRow{Door: "api", Slot: "policy:drift-probe"}, []store.DraftItemRow{item},
					store.DraftRevisionRow{Author: store.DraftActor{ID: p.user.ID, Name: "kim", Via: laneLogin, Client: clientLogin}, Door: "api", Digest: "d"}); err != nil {
					t.Fatal(err)
				}
			case tc.edit != "":
				p.mustPut(t, tc.edit, http.StatusOK)
			}
			var edit store.DraftRow
			if tc.edit != "" {
				edit, _ = savedEditOf(t, p.app, "drift-probe")
			}
			if tc.again {
				p.mustActivate(t, "drift-probe", "draft")
			}
			gen, dump := p.generation(t), storeDump(t, p.app)

			f.armed.Store(tc.fault)
			code, out := p.activate(t, "drift-probe", "draft")
			f.armed.Store(false)

			if code != tc.status {
				t.Fatalf("the turn-off = %d %v; want %d", code, out, tc.status)
			}
			if tc.fault {
				if out["error"] != policyLookupFailed || out["correlation_id"] == nil {
					t.Errorf("the failed lookup answered %v; want %q with a correlation id", out, policyLookupFailed)
				}
				if p.generation(t) != gen || storeDump(t, p.app) != dump || publishedText(t, p.app, "drift-probe") != driftProbeV1 {
					t.Error("a turn-off whose lookup failed changed something")
				}
				return
			}
			if out["changed"] != tc.changed || out["snapshot"] != p.app.snapshots.Current().ID {
				t.Errorf("the turn-off answered %v; want changed %v and the running snapshot", out, tc.changed)
			}
			wantEdit := any(nil)
			if tc.refused {
				wantEdit = strconv.FormatInt(edit.ID, 10)
			}
			if out["unappliedEdit"] != wantEdit {
				t.Errorf("unappliedEdit = %v; want %v", out["unappliedEdit"], wantEdit)
			}
			if got := blockersOf(t, out); !reflect.DeepEqual(got, want) {
				t.Errorf("blockers = %q; want %q", got, want)
			}
			if row := rowOf(t, p.app, "drift-probe"); row.Status != "draft" || row.YAMLSource != tc.text {
				t.Errorf("the row is %s with %q; want off with %q", row.Status, row.YAMLSource, tc.text)
			}
			if publishedText(t, p.app, "drift-probe") != "" {
				t.Error("the snapshot still carries drift-probe")
			}
			noSavedEdit(t, p.app, "drift-probe")
			if tc.reason == "" {
				return
			}
			closed, _, err := p.app.store.Drafts().Get(ctx, edit.ID)
			if err != nil || closed.State != "discarded" || closed.DecidedReason != tc.reason {
				t.Errorf("the saved edit is %+v (%v); want discarded with %q", closed, err, tc.reason)
			}
			var read struct {
				Draft wireDraft `json:"draft"`
			}
			if code := adminReq(t, "GET", p.base+"/v1/admin/drafts/"+strconv.FormatInt(edit.ID, 10), p.tok, nil, &read); code != http.StatusOK ||
				read.Draft.State != "discarded" || read.Draft.DecidedReason != tc.reason || len(read.Draft.Items) != 1 || read.Draft.Items[0].Doc != tc.edit {
				t.Errorf("the drafts route answers %d %+v; want the closed edit with its text and reason", code, read.Draft)
			}
		})
	}
}

// TestPolicyTurnOffOfAFailingEditRecords pins the records of a turn-off
// that keeps the published text: policy.deactivate and one draft.discard
// with the new reason naming the publish that closed it.
func TestPolicyTurnOffOfAFailingEditRecords(t *testing.T) {
	t.Parallel()
	p := newPolicyRig(t)
	p.live(t, "drift-probe", driftProbeV1)
	p.mustPut(t, driftProbeV1+regoEscape, http.StatusOK)
	d, _ := savedEditOf(t, p.app, "drift-probe")
	n := len(adminAuditEvents(t, p.app))
	p.mustActivate(t, "drift-probe", "draft")
	recs := p.events(t, n)
	if !sameActions(recs, "policy.deactivate", "draft.discard") {
		t.Fatalf("the turn-off recorded %v", actions(recs))
	}
	if disc := recs[1]; disc["draft"] != fmt.Sprint(d.ID) || disc["reason"] != unappliedReason || disc["closedBy"] != recs[0]["draft"] {
		t.Errorf("draft.discard is %v; want the saved edit, the reason and the publish that closed it", disc)
	}
}
