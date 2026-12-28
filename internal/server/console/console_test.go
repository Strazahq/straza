package console

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/server/console/distbudget"
)

// TestUIDist guards the embedded app build: index.html is present, it
// loads at least one script under the /console/ base, and nothing on the
// page points off-origin. Deployments are air-gapped and the page must be
// served entirely from the strazad binary.
func TestUIDist(t *testing.T) {
	dist := Dist()

	html, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		t.Fatalf("index.html: %v", err)
	}
	page := string(html)

	scripts := regexp.MustCompile(`<script[^>]+src="([^"]+)"`).FindAllStringSubmatch(page, -1)
	if len(scripts) == 0 {
		t.Fatal("index.html loads no script: is this the compiled app build?")
	}
	for _, m := range scripts {
		src := m[1]
		if !strings.HasPrefix(src, "/console/") {
			t.Errorf("script %q is not under the /console/ base", src)
			continue
		}
		body, err := fs.ReadFile(dist, strings.TrimPrefix(src, "/console/"))
		if err != nil {
			t.Errorf("script %q is referenced but not in dist: %v", src, err)
			continue
		}
		if len(body) < 10<<10 {
			t.Errorf("script %q is %d bytes: looks like a stub, not the compiled page", src, len(body))
		}
	}

	attr := regexp.MustCompile(`(?i)(src|href)\s*=\s*"([^"]*)"`)
	for _, m := range attr.FindAllStringSubmatch(page, -1) {
		val := m[2]
		if strings.HasPrefix(val, "data:") {
			continue
		}
		if strings.Contains(val, "://") || strings.HasPrefix(val, "//") {
			t.Errorf("index.html references an external origin: %s=%q", m[1], val)
		}
	}
	if strings.Contains(page, "<script>") {
		t.Error("index.html carries an inline script: every script must be a file under dist")
	}
}

// TestUIBudget holds every entry page of the embedded build under its
// gzipped budget through the same check tools/uibuild runs, so the dist in
// the binary and the dist a box just built are measured alike.
func TestUIBudget(t *testing.T) {
	entries, err := distbudget.Check(Dist())
	if err != nil {
		t.Fatalf("ui asset contract:\n%v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no entry page measured: is dist the compiled app build?")
	}
	for _, e := range entries {
		t.Logf("%s: %d B gzipped of %d B over %d assets", e.Page, e.Gzipped, e.Budget, len(e.Assets))
	}
}

// TestUIScriptsNameNoAddress holds every script of the build to naming
// another file by its place beside it. strazad serves the files under an
// address that names the version and puts it into the entry pages alone, so a
// script that builds an address under /console/assets/ itself would load each
// file twice, or load the module that reloads the page.
func TestUIScriptsNameNoAddress(t *testing.T) {
	scripts, err := fs.Glob(Dist(), "assets/*.js")
	if err != nil || len(scripts) == 0 {
		t.Fatalf("no script under dist/assets: %v", err)
	}
	address := regexp.MustCompile(`/console/assets|assets/[\w.-]+\.(?:js|css)`)
	for _, name := range scripts {
		body, err := fs.ReadFile(Dist(), name)
		if err != nil {
			t.Fatal(err)
		}
		if at := address.FindIndex(body); at != nil {
			t.Errorf("%s names the address of a file: %q. Keep renderBuiltUrl in web/ui/vite.config.ts", name, body[max(0, at[0]-60):min(len(body), at[1]+20)])
		}
	}
}
