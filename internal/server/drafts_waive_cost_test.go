package server

import (
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
)

// deepArgsManifest is the live server github's manifest with depth nested
// printable keys of 64 bytes in its free-form server block, over an args
// list of flagged pairs of --password and x, then plain pairs of --verbose
// and x, which the scan does not refuse.
func deepArgsManifest(depth, flagged, plain int) string {
	var b strings.Builder
	for i := range depth {
		b.WriteString(strings.Repeat(" ", 2*(i+1)) + fmt.Sprintf("k%063d", i) + ":\n")
	}
	b.WriteString(strings.Repeat(" ", 2*(depth+1)) + "args: [" + strings.Repeat("--password, x, ", flagged) + strings.Repeat("--verbose, x, ", plain) + "end]\n")
	doc := draftApp("github", "https://api.github.example/mcp?region=eu", "The GitHub server.")
	return strings.Replace(doc, "  version: \"1.0.0\"\n", "  version: \"1.0.0\"\n"+b.String(), 1)
}

// allocated answers the bytes fn allocates.
func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestDraftDoorsWaiveADeepArgumentListInStepWithTheDraft pins what the
// waiver costs a door for an App put of the live server github that every
// limit lets through, 120 keys of 64 bytes over a long args list.
// Creating a draft as root of 20 flagged and 20,000 plain arguments, whose
// refusals the waiver reads before it answers 422, costs under 1,000 bytes
// for each byte of the draft. The check route as root, of 20,000 flagged
// arguments, costs under 4,000: most of that is the masked document it
// answers, which writes every argument on a line indented 242 spaces. It
// runs serially, so no other test's allocations count.
func TestDraftDoorsWaiveADeepArgumentListInStepWithTheDraft(t *testing.T) {
	if raceEnabled {
		// The race detector keeps no pooled regexp machine, so the secret
		// rules' own reading of 20,000 values outweighs what this pins.
		t.Skip("allocation bounds are measured without the race detector")
	}
	r := newDoorRig(t)
	created := deepArgsManifest(120, 20, 20_000)
	var answer wireAnswer
	var code int
	if perByte := allocated(func() {
		code, answer = r.call(t, http.MethodPost, "/v1/admin/drafts", r.root, map[string]any{"documents": []string{created}})
	}) / uint64(len(created)); perByte > 1000 {
		t.Errorf("creating the draft allocated %d bytes for each of %d", perByte, len(created))
	}
	if code != http.StatusUnprocessableEntity || !strings.HasPrefix(answer.Error, "In the server github, server.") {
		t.Errorf("creating the draft = %d %.160q, want 422 for a value the stored manifest does not hold", code, answer.Error)
	}
	checked := deepArgsManifest(120, 20_000, 0)
	if perByte := allocated(func() {
		code, _ = r.call(t, http.MethodPost, "/v1/admin/drafts/check", r.root, map[string]any{"documents": []string{checked}})
	}) / uint64(len(checked)); perByte > 4000 {
		t.Errorf("the check route allocated %d bytes for each of %d", perByte, len(checked))
	}
	if code != http.StatusOK {
		t.Errorf("the check route answered %d, want 200", code)
	}
}
