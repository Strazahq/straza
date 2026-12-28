package server

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/redact"
	"github.com/strazahq/straza/internal/store"
)

// movedObjectRefusal is the 409 sentence of a request whose item was made
// from an object that changed or went away since the caller read it.
const movedObjectRefusal = "%s changed after you read it, so saving this would undo that change. Open it again and make your change on what is live now."

// expectedBase is one object of a request and the fingerprint that the live
// object had when the caller read it to write the item's document.
type expectedBase struct {
	Kind drafts.Kind
	Name string
	Base drafts.Fingerprint
}

// expectedBases answers the items of b that name the fingerprint they were
// made from, in b's order, without the objects skip names. An item that
// names none, or an empty one, expects nothing.
func expectedBases(b draftBody, skip map[string]bool) []expectedBase {
	var out []expectedBase
	for _, it := range b.Items {
		if it.ExpectedBase != "" && !skip[string(it.Kind)+"/"+it.Name] {
			out = append(out, expectedBase{Kind: it.Kind, Name: it.Name, Base: drafts.Fingerprint(it.ExpectedBase)})
		}
	}
	return out
}

// madeFromLive clears the stamp of each row that expected names, once
// refuseMoved found the live object to be the one the row's document was
// made from. A draft can hold the row from before someone else's publish,
// and the old stamp would refuse a save that keeps that publish. The other
// rows keep their stamps, which the revision then stores as they are.
func madeFromLive(rows []store.DraftItemRow, expected []expectedBase) {
	for i, row := range rows {
		if slices.ContainsFunc(expected, func(e expectedBase) bool { return string(e.Kind) == row.Kind && e.Name == row.Name }) {
			rows[i].Base, rows[i].BaseOp, rows[i].BaseDoc = "", "", ""
		}
	}
}

// readsPrint reports whether c, who may read the object, may read its
// fingerprint too. A server's is made of its manifest unmasked, so it would
// tell a reader of the masked one whether a guess at a value was right, and
// goes only to a caller who may change that server.
func (c draftCaller) readsPrint(kind drafts.Kind, name string) bool {
	return kind != drafts.KindApp || c.administers(name)
}

// readsBase reports whether c may read the fingerprint of the object that
// row names, over live state w: c reads the object, and readsPrint allows
// its fingerprint.
func (c draftCaller) readsBase(w drafts.World, row store.DraftItemRow) bool {
	kind := drafts.Kind(row.Kind)
	return c.readsPrint(kind, row.Name) && c.readsObject(w, drafts.Item{Kind: kind, Name: row.Name, Op: drafts.Op(row.Op), Doc: row.Doc})
}

// revisionsFor answers revs, the revisions of the draft row, as c may read
// them over live state w. A digest is made of the revision's documents
// unmasked, so that of the current revision, whose items are rows, goes only
// to a caller who reads the base of every item. The store keeps no items of
// an earlier revision, which may have named another object, so the digest of
// one goes only to a caller who reads the base of every object there is.
func (c draftCaller) revisionsFor(w drafts.World, row store.DraftRow, rows []store.DraftItemRow, revs []store.DraftRevisionRow) []revisionPayload {
	g := c.p.scope.Grants
	every := c.p.root || (g["apps:read"] && g["apps:write"] && g["identity:read"] && g["policy:read"])
	current := !slices.ContainsFunc(rows, func(it store.DraftItemRow) bool { return !c.readsBase(w, it) })
	out := make([]revisionPayload, len(revs))
	for i, rev := range revs {
		out[i] = revisionPayload{Revision: rev.Revision, Author: principalOf(rev.Author), Door: rev.Door,
			Mechanical: rev.Mechanical, CreatedAt: rfc3339(rev.CreatedAt)}
		if every || (current && rev.Revision == row.Revision) {
			out[i].Digest = rev.Digest
		}
	}
	return out
}

// withoutPrint is the finding f without the fingerprint that the removal of
// a server names as its before, and so without it in the key made over f.
// It reports whether f held one.
func withoutPrint(f drafts.Finding) (drafts.Finding, bool) {
	if f.Code != "server.removal" {
		return f, false
	}
	f.Before = ""
	return f, true
}

// cutPrints is v as c may read the fingerprints in its risks. A verdict cut
// so carries no risk digest, which is made over the keys of every risk. No
// publish needs it, because c lacks the standing to publish the removal.
func (c draftCaller) cutPrints(v drafts.Verdict) drafts.Verdict {
	v.Risks = slices.Clone(v.Risks)
	for i, f := range v.Risks {
		kind, name, _ := strings.Cut(f.Object, "/")
		if c.readsPrint(drafts.Kind(kind), name) {
			continue
		}
		if cut, held := withoutPrint(f); held {
			v.Risks[i], v.RiskDigest = cut, ""
		}
	}
	return v
}

// baseRefusal answers the 403 sentence that refuses c a request with an
// expected base of a live server whose fingerprint c may not read, or "",
// because a comparison would answer a guess at it. A server that is gone
// answers every value alike, and so may be compared.
func (c draftCaller) baseRefusal(w drafts.World, expected []expectedBase) string {
	for _, e := range expected {
		app, live := w.Apps[e.Name]
		switch {
		case !live || c.readsPrint(e.Kind, e.Name):
		case c.adminAPI():
			return c.areaRefusal("apps")
		default:
			return drafts.ServerAdminRefusal(app.AdminRole)
		}
	}
	return ""
}

// refuseMoved answers baseRefusal's 403, and then 409 when the live object
// of one of expected has another fingerprint in w, naming the first, and
// reports whether it answered. w is the World that the items are stamped
// from, so a draft stored after this comparison is stamped with the object
// that was compared. An object that is gone has no fingerprint in w and
// counts as changed. A caller asks after the read refusal, so the answer
// tells nobody about an object they may not read.
func (c draftCaller) refuseMoved(rw http.ResponseWriter, w drafts.World, expected []expectedBase) bool {
	if msg := c.baseRefusal(w, expected); msg != "" {
		apiError(rw, http.StatusForbidden, msg)
		return true
	}
	nouns := map[drafts.Kind]string{drafts.KindApp: "server", drafts.KindRole: "role", drafts.KindPolicySet: "policy"}
	for _, e := range expected {
		if w.Fingerprints[string(e.Kind)+"/"+e.Name] != e.Base {
			apiError(rw, http.StatusConflict, fmt.Sprintf(movedObjectRefusal, "The "+nouns[e.Kind]+" "+redact.NeutralizeLine(e.Name)))
			return true
		}
	}
	return false
}
