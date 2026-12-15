package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
)

// adminDraftDoors are the drafts routes that take a bundle, each fired with
// documents, or with one Role item whose document is item when item is
// not empty, as root on the fixture f. The update route revises a draft
// stored first.
func adminDraftDoors(f *draftsFixture, documents []string, item string) []struct {
	name string
	fire func(t *testing.T) (int, wireAnswer)
} {
	body := func(extra map[string]any) map[string]any {
		b := map[string]any{"documents": documents}
		if item != "" {
			b = map[string]any{"items": []map[string]string{{"kind": "Role", "name": "x", "op": "put", "doc": item}}}
		}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	return []struct {
		name string
		fire func(t *testing.T) (int, wireAnswer)
	}{
		{"create", func(t *testing.T) (int, wireAnswer) {
			return f.call(t, http.MethodPost, "/v1/admin/drafts", f.root, body(nil))
		}},
		{"working", func(t *testing.T) (int, wireAnswer) {
			return f.call(t, http.MethodPost, "/v1/admin/drafts", f.root, body(map[string]any{"working": true}))
		}},
		{"check", func(t *testing.T) (int, wireAnswer) {
			return f.call(t, http.MethodPost, "/v1/admin/drafts/check", f.root, body(nil))
		}},
		{"update", func(t *testing.T) (int, wireAnswer) {
			a := f.create(t, f.root, draftSet("kept"))
			return f.call(t, http.MethodPut, "/v1/admin/drafts/"+a.Draft.ID, f.root, body(map[string]any{"revision": 1}))
		}},
	}
}

// findingCodes lists the code of each finding.
func findingCodes(fs []wireFinding) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return out
}

// TestDraftDoorsRefuseADraftTooLargeBeforeAnyParse pins that
// straza__draft_submit and the drafts routes that take a bundle measure a
// draft from the text they hold and refuse one over 1 MiB with draft.size
// alone, before any parse: a text that is not YAML draws no other refusal.
// The check route answers the refusal as its verdict, the others as their
// refusal, and none stores a draft.
func TestDraftDoorsRefuseADraftTooLargeBeforeAnyParse(t *testing.T) {
	t.Parallel()
	r := newDoorRig(t, func(c *config.Config) { c.Server.MaxBodyBytes = 4 << 20 })
	big := "kind: [App\n#" + strings.Repeat("a", 1<<20) + "\n"
	words := func(n string) string {
		return "The draft holds " + n + " bytes of documents and note, and a draft holds at most 1 MiB. Split it into smaller drafts."
	}
	_, tok := r.agent(t, "big")
	text, isErr, _ := submit(t, r.base, tok, map[string]any{"documents": []string{big}})
	if want := wantNotSaved + words("1,048,589"); !isErr || text != want {
		t.Errorf("draft_submit = %q\nwant %q", text, want)
	}
	for _, form := range []struct {
		name, item, size string
	}{{"documents", "", "1,048,589"}, {"items", big, "1,048,597"}} {
		for _, door := range adminDraftDoors(r.draftsFixture, []string{big}, form.item) {
			before := r.drafts(t)
			if door.name == "update" {
				before++
			}
			code, a := door.fire(t)
			got, codes := a.Error, findingCodes(a.Findings)
			want := http.StatusUnprocessableEntity
			if door.name == "check" {
				got, codes, want = "", findingCodes(a.Verdict.Refused), http.StatusOK
				if len(a.Verdict.Refused) > 0 {
					got = a.Verdict.Refused[0].Sentence + " " + a.Verdict.Refused[0].Fix
				}
			}
			if code != want || got != words(form.size) || strings.Join(codes, ",") != "draft.size" {
				t.Errorf("%s with %s = %d %q %v, want %d with draft.size alone", door.name, form.name, code, got, codes, want)
			}
			if after := r.drafts(t); after != before {
				t.Errorf("%s with %s stored %d drafts", door.name, form.name, after-before)
			}
		}
	}
}

// TestDraftSubmitRefusesAliasesThatRepeatTooMuchText pins that a PolicySet
// of 79 KB whose aliases repeat one rule's key of 64 KiB 1,500 times is
// refused before the policy parser names that key once for each alias:
// the agent reads the refusal of more than 2 MiB of text, and the record
// keeps its code alone.
func TestDraftSubmitRefusesAliasesThatRepeatTooMuchText(t *testing.T) {
	t.Parallel()
	r := newDoorRig(t)
	draft := "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata:\n  name: p\nspec:\n  rules:\n    - &a\n      ? " +
		strings.Repeat("k", 64<<10) + "\n      : 1\n" + strings.Repeat("    - *a\n", 1500)
	u, tok := r.agent(t, "aliaser")
	text, isErr, _ := submit(t, r.base, tok, map[string]any{"documents": []string{draft}})
	if want := wantNotSaved + "The draft holds more than 2 MiB of text, counting what its aliases repeat. Split it into smaller drafts."; !isErr || text != want {
		t.Errorf("draft_submit of %d bytes = %d bytes %.200q\nwant %q", len(draft), len(text), text, want)
	}
	sel := func(d map[string]any) bool { return d["user"] == u.ID && d["toolName"] == nativeToolDraftSubmit }
	rec := awaitMCPRecords(t, r.app, 1, sel)[0]
	if reason, _ := rec["reason"].(string); rec["effect"] != "deny" || reason != wantNotSaved+"Refused: draft.yaml." {
		t.Errorf("the record = %v %.200q, want a deny that keeps the code alone", rec["effect"], reason)
	}
}

// TestPolicyRoutesRefuseABodyOverOneMiB pins that the routes that save and
// validate a policy set read a body of at most 1 MiB whole and refuse a
// longer one with 413, so that no route reads a cut text, in which a set
// whose second rule starts past the first MiB would validate as one rule.
func TestPolicyRoutesRefuseABodyOverOneMiB(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	padded := func(size int) string {
		head := guardrailsYAML + "# "
		return head + strings.Repeat("a", size-len(head)-1) + "\n"
	}
	second := padded(1<<20) + "    - id: second\n      tools: [shell.exec]\n      effect: deny\n      reason: \"Straza: second\"\n"
	const tooLarge = "The policy set is larger than 1 MiB, the most this route reads. Split it into smaller policy sets."
	for _, tc := range []struct {
		name, method, path, body string
		code                     int
	}{
		{"a set of 1 MiB validated", http.MethodPost, "/v1/admin/policies/validate", padded(1 << 20), http.StatusOK},
		{"a set of a byte more validated", http.MethodPost, "/v1/admin/policies/validate", padded(1<<20 + 1), http.StatusRequestEntityTooLarge},
		{"a second rule past the first MiB validated", http.MethodPost, "/v1/admin/policies/validate", second, http.StatusRequestEntityTooLarge},
		{"a set of a byte more saved", http.MethodPut, "/v1/admin/policies", padded(1<<20 + 1), http.StatusRequestEntityTooLarge},
		{"a second rule past the first MiB saved", http.MethodPut, "/v1/admin/policies", second, http.StatusRequestEntityTooLarge},
	} {
		code, out, _ := adminBytes(t, tc.method, base+tc.path, adminTok, "application/yaml", []byte(tc.body))
		var answer struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(out, &answer)
		if code != tc.code || (code == http.StatusRequestEntityTooLarge && answer.Error != tooLarge) {
			t.Errorf("%s, %d bytes = %d %q, want %d", tc.name, len(tc.body), code, answer.Error, tc.code)
		}
	}
	code, _, _ := adminBytes(t, http.MethodPut, base+"/v1/admin/policies", adminTok, "application/yaml", []byte(padded(1<<20)))
	if code == http.StatusRequestEntityTooLarge {
		t.Errorf("a set of 1 MiB saved = 413, want the route to read it")
	}
	// Under server.maxBodyBytes the read itself fails: at 1 MiB the set is
	// over the route's limit too, and under it the set may not be.
	for _, tc := range []struct {
		limit int64
		size  int
		code  int
		words string
	}{
		{1 << 20, 1<<20 + 1, http.StatusRequestEntityTooLarge, tooLarge},
		{4096, 8192, http.StatusBadRequest, "could not read body"},
	} {
		app, base := testApp(t, func(c *config.Config) { c.Server.MaxBodyBytes = tc.limit })
		user := seedIdentity(t, app)
		grantAdmin(t, app, user.ID)
		adminTok, _ := checkinToken(t, app, base)
		code, out, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/policies/validate", adminTok, "application/yaml", []byte(padded(tc.size)))
		var answer struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(out, &answer)
		if code != tc.code || answer.Error != tc.words {
			t.Errorf("a set of %d bytes under server.maxBodyBytes %d = %d %q, want %d %q", tc.size, tc.limit, code, answer.Error, tc.code, tc.words)
		}
	}
}

// TestDoorsRefuseYAMLPastItsLimits pins that every door that takes policy,
// role or app YAML reads it once into a tree and refuses it, before
// anything decodes it, when it passes a limit of a draft's YAML, in the
// words of drafts.ReadYAML: straza__draft_submit as its tool error with a
// record that keeps the code alone, the drafts routes that take a bundle
// for a document and for an item, the policy routes with 400, and the
// install of an app with 422. No door stores a draft.
func TestDoorsRefuseYAMLPastItsLimits(t *testing.T) {
	t.Parallel()
	r := newDoorRig(t)
	token := "ghp_" + strings.Repeat("Q7x", 12)
	role := "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n  name: x\n" + strings.Repeat(token+": 0\n", 2000)
	repeat := fmt.Sprintf("Line 6 repeats the key %q that line 5 already set. Keep one of the two.", token)
	set := "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: {name: dup}\nspec: {}\nspec: {}\n"
	setWords := `Line 5 repeats the key "spec" that line 4 already set. Keep one of the two.`
	app := "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata:\n  name: deep\nserver:\n  pad: " +
		strings.Repeat("[", 129) + strings.Repeat("]", 129) + "\n"
	appWords := "The draft nests deeper than 128 levels at line 6. Flatten that part of the document."

	u, tok := r.agent(t, "dupper")
	text, isErr, _ := submit(t, r.base, tok, map[string]any{"documents": []string{role}})
	if want := wantNotSaved + repeat; !isErr || text != want {
		t.Errorf("draft_submit = %q\nwant %q", text, want)
	}
	sel := func(d map[string]any) bool { return d["user"] == u.ID && d["toolName"] == nativeToolDraftSubmit }
	rec := awaitMCPRecords(t, r.app, 1, sel)[0]
	if reason, _ := rec["reason"].(string); rec["effect"] != "deny" || reason != wantNotSaved+"Refused: draft.yaml." {
		t.Errorf("the record = %v %q, want a deny that keeps the code alone", rec["effect"], reason)
	}

	for _, form := range []struct{ name, item string }{{"documents", ""}, {"items", role}} {
		for _, door := range adminDraftDoors(r.draftsFixture, []string{role}, form.item) {
			before := r.drafts(t)
			if door.name == "update" {
				before++
			}
			code, a := door.fire(t)
			got, codes := a.Error, findingCodes(a.Findings)
			want := http.StatusUnprocessableEntity
			if door.name == "check" {
				got, codes, want = "", findingCodes(a.Verdict.Refused), http.StatusOK
				if len(a.Verdict.Refused) > 0 {
					got = a.Verdict.Refused[0].Sentence + " " + a.Verdict.Refused[0].Fix
				}
			}
			if code != want || got != repeat || strings.Join(codes, ",") != "draft.yaml" {
				t.Errorf("%s with %s = %d %q %v, want %d with draft.yaml alone", door.name, form.name, code, got, codes, want)
			}
			if after := r.drafts(t); after != before {
				t.Errorf("%s with %s stored %d drafts", door.name, form.name, after-before)
			}
		}
	}

	simulate, _ := json.Marshal(map[string]any{"event": map[string]any{"kind": "tool.pre", "tool": "shell.exec", "command": "ls"},
		"subject": map[string]any{"roles": []string{"dev"}}, "draft": set})
	for _, tc := range []struct {
		name, method, path, ctype string
		body                      []byte
		code                      int
		words                     string
	}{
		{"a policy set put", http.MethodPut, "/v1/admin/policies", "application/yaml", []byte(set), http.StatusBadRequest, setWords},
		{"a policy set validated", http.MethodPost, "/v1/admin/policies/validate", "application/yaml", []byte(set), http.StatusBadRequest, setWords},
		{"a policy set simulated", http.MethodPost, "/v1/admin/policies/simulate", "application/json", simulate, http.StatusBadRequest, setWords},
		{"an app installed", http.MethodPost, "/v1/admin/apps", "application/yaml", []byte(app), http.StatusUnprocessableEntity, appWords},
		{"an app checked in a dry run", http.MethodPost, "/v1/admin/apps?dryRun=1", "application/yaml", []byte(app), http.StatusUnprocessableEntity, appWords},
	} {
		before := r.drafts(t)
		code, out, _ := adminBytes(t, tc.method, r.base+tc.path, r.root, tc.ctype, tc.body)
		var answer struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(out, &answer)
		if code != tc.code || answer.Error != tc.words {
			t.Errorf("%s = %d %q, want %d %q", tc.name, code, answer.Error, tc.code, tc.words)
		}
		if after := r.drafts(t); after != before {
			t.Errorf("%s stored %d drafts", tc.name, after-before)
		}
	}
}
