package console

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// module is a text that only the module that reloads the page holds.
const module = "straza.reload"

// treeOf is a small build with both entry pages, the worker, a script and a
// stylesheet, for the rows that need a tree of their own.
func treeOf(script string) fstest.MapFS {
	page := `<html><head><script type="module" crossorigin src="/console/assets/console.js"></script>` +
		`<link rel="stylesheet" href="/console/assets/index.css"></head><body><div id="root"></div></body></html>`
	return fstest.MapFS{
		"index.html":          {Data: []byte(page)},
		"self-service.html":   {Data: []byte(page)},
		"sw.js":               {Data: []byte("worker")},
		"assets/console.js":   {Data: []byte(script)},
		"assets/index.css":    {Data: []byte("style")},
		"assets/font/LICENSE": {Data: []byte("license")},
	}
}

// TestHandler pins what each address behind /console/ and /self-service/
// answers: an app route and the mount get the entry page, a file gets the
// file, and a script address of another version, or of none, gets the module
// that reloads the page.
func TestHandler(t *testing.T) {
	const page, script, style, worker = "<html", "the console's script", "style", "worker"
	dist := treeOf(script)
	mark := markOf(dist)
	other := markOf(treeOf("another version"))
	if mark == other {
		t.Fatalf("two builds share the mark %s", mark)
	}
	cases := []struct {
		name     string
		path     string // under both mounts
		status   int
		ctype    string // Content-Type must start with this
		contains string // the body must contain this
	}{
		{"the mount", "", http.StatusOK, "text/html", page},
		{"an app route", "servers", http.StatusOK, "text/html", page},
		{"a nested app route", "servers/abc", http.StatusOK, "text/html", page},
		{"an entry page by its name", "index.html", http.StatusOK, "text/html", page},
		{"the other entry page by its name", "self-service.html", http.StatusOK, "text/html", page},
		{"the right mark", "assets/" + mark + "/console.js", http.StatusOK, "text/javascript", script},
		{"the right mark on a stylesheet", "assets/" + mark + "/index.css", http.StatusOK, "text/css", style},
		{"the right mark on the first script", "assets/" + mark + "/first.js", http.StatusOK, "text/javascript", "addEventListener"},
		{"no mark", "assets/console.js", http.StatusOK, "text/javascript", module},
		{"no mark on a name this version lacks", "assets/gone.js", http.StatusOK, "text/javascript", module},
		{"another mark", "assets/" + other + "/console.js", http.StatusOK, "text/javascript", module},
		{"another mark on a name this version lacks", "assets/" + other + "/gone.js", http.StatusOK, "text/javascript", module},
		{"another mark on the first script", "assets/" + other + "/first.js", http.StatusOK, "text/javascript", module},
		{"a mark that is cut short", "assets/" + mark[:11] + "/console.js", http.StatusOK, "text/javascript", module},
		{"a mark in capitals", "assets/" + strings.ToUpper(mark) + "x/console.js", http.StatusOK, "text/javascript", module},
		{"a stylesheet without a mark", "assets/index.css", http.StatusOK, "text/css", style},
		{"a stylesheet with another mark", "assets/" + other + "/index.css", http.StatusNotFound, "", ""},
		{"a stylesheet this version lacks", "assets/gone.css", http.StatusNotFound, "", ""},
		{"a script this version lacks under its own mark", "assets/" + mark + "/gone.js", http.StatusNotFound, "", ""},
		{"a stylesheet this version lacks under its own mark", "assets/" + mark + "/gone.css", http.StatusNotFound, "", ""},
		{"the mark twice", "assets/" + mark + "/" + mark + "/console.js", http.StatusNotFound, "", ""},
		{"dot segments out of the mark", "assets/" + mark + "/../console.js", http.StatusOK, "text/javascript", module},
		{"dot segments back into the mark", "assets/" + other + "/../" + mark + "/console.js", http.StatusOK, "text/javascript", script},
		{"dot segments out of the assets", "assets/" + mark + "/../../sw.js", http.StatusOK, "text/javascript", worker},
		{"escaped dot segments", "assets/" + mark + "/%2e%2e/console.js", http.StatusOK, "text/javascript", module},
		{"an escaped slash after the dots", "assets/" + mark + "/..%2fconsole.js", http.StatusOK, "text/javascript", module},
		{"dot segments out of the tree", "assets/" + mark + "/../../../../console.go", http.StatusNotFound, "", ""},
		{"the worker", "sw.js", http.StatusOK, "text/javascript", worker},
		{"a script outside the assets", "gone.js", http.StatusNotFound, "", ""},
		{"the folder of the mark", "assets/" + mark + "/", http.StatusOK, "text/html", page},
	}
	for _, mount := range []struct{ base, page string }{{"/console/", "index.html"}, {"/self-service/", "self-service.html"}} {
		// The mux folds dot segments by a redirect before the handler runs,
		// and strazad marks every answer no-cache, where the module may not
		// be kept at all.
		inner := http.StripPrefix(mount.base, handlerFor(dist, mark, mount.page))
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+mount.base, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			inner.ServeHTTP(w, r)
		})
		for _, tc := range cases {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run(method+" "+mount.base+" "+tc.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, httptest.NewRequest(method, mount.base+tc.path, nil))
					if to := rec.Header().Get("Location"); to != "" {
						rec = httptest.NewRecorder()
						mux.ServeHTTP(rec, httptest.NewRequest(method, to, nil))
					}
					if rec.Code != tc.status {
						t.Fatalf("%s: status %d, want %d", tc.path, rec.Code, tc.status)
					}
					if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.ctype) {
						t.Errorf("%s: Content-Type %q, want %q", tc.path, ct, tc.ctype)
					}
					cache := "no-cache"
					if tc.contains == module {
						cache = "no-store"
					}
					if cc := rec.Header().Get("Cache-Control"); tc.status == http.StatusOK && cc != cache {
						t.Errorf("%s: Cache-Control %q, want %q", tc.path, cc, cache)
					}
					body, _ := io.ReadAll(rec.Body)
					if method == http.MethodHead {
						if tc.status == http.StatusOK && len(body) != 0 {
							t.Errorf("%s: a HEAD answered %d bytes", tc.path, len(body))
						}
						return
					}
					if !strings.Contains(string(body), tc.contains) {
						t.Errorf("%s: body lacks %q: %.120s", tc.path, tc.contains, body)
					}
					if tc.contains != module && strings.Contains(string(body), module) {
						t.Errorf("%s: answered the module that reloads the page", tc.path)
					}
					if tc.status == http.StatusNotFound && strings.Contains(string(body), "<html") {
						t.Errorf("%s: a 404 answered HTML", tc.path)
					}
				})
			}
		}
	}
}

// TestPagesNameTheMark reads both entry pages of the embedded build as
// strazad serves them: every file they load carries the mark of this build
// and is there, and the first script comes before all others.
func TestPagesNameTheMark(t *testing.T) {
	mark := markOf(Dist())
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(mark) {
		t.Fatalf("mark %q is not 12 hex characters", mark)
	}
	ref := regexp.MustCompile(`(?:src|href)="(/console/[^"]*)"`)
	for _, tc := range []struct {
		base, entry string
		h           http.Handler
	}{
		{"/console/", "console.js", Handler()},
		{"/self-service/", "self.js", SelfServiceHandler()},
	} {
		t.Run(tc.base, func(t *testing.T) {
			page := get(tc.h, "")
			refs := ref.FindAllStringSubmatch(page.Body.String(), -1)
			if len(refs) < 3 {
				t.Fatalf("the page loads %d files: is dist the compiled build?", len(refs))
			}
			var scripts []string
			for _, m := range refs {
				name, ok := strings.CutPrefix(m[1], "/console/assets/"+mark+"/")
				if !ok {
					t.Errorf("the page names %s without the mark %s", m[1], mark)
					continue
				}
				if strings.Contains(page.Body.String(), `<script type="module" src="`+m[1]) || strings.Contains(page.Body.String(), `<script type="module" crossorigin src="`+m[1]) {
					scripts = append(scripts, name)
				}
				got := get(Handler(), strings.TrimPrefix(m[1], "/console/"))
				if got.Code != http.StatusOK || strings.Contains(got.Body.String(), module) {
					t.Errorf("%s: status %d, or the module that reloads the page", m[1], got.Code)
				}
			}
			if len(scripts) != 2 || scripts[0] != "first.js" || scripts[1] != tc.entry {
				t.Errorf("the page runs %q, want first.js and then %s", scripts, tc.entry)
			}
			if strings.Contains(page.Body.String(), "<script>") {
				t.Error("the page carries an inline script")
			}
		})
	}
	if _, err := fs.Stat(Dist(), "assets/first.js"); err == nil {
		t.Error("the build has a file of its own named first.js, which strazad would hide")
	}
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.URL.Path = path
	h.ServeHTTP(rec, r)
	return rec
}

// TestMark holds the mark to the content of the build: the same tree gives
// the same mark, and one changed byte or name gives another.
func TestMark(t *testing.T) {
	base := func() fstest.MapFS { return treeOf("a script") }
	want := markOf(base())
	if got := markOf(base()); got != want {
		t.Fatalf("one tree gave two marks, %s and %s", want, got)
	}
	for _, tc := range []struct {
		name   string
		change func(fstest.MapFS)
	}{
		{"a changed byte in a script", func(m fstest.MapFS) { m["assets/console.js"].Data = []byte("a Script") }},
		{"a changed byte in the worker", func(m fstest.MapFS) { m["sw.js"].Data = []byte("Worker") }},
		{"a changed byte in an entry page", func(m fstest.MapFS) { m["index.html"].Data = append(m["index.html"].Data, '\n') }},
		{"a renamed file", func(m fstest.MapFS) {
			m["assets/index2.css"] = m["assets/index.css"]
			delete(m, "assets/index.css")
		}},
		{"a new empty file", func(m fstest.MapFS) { m["assets/empty.js"] = &fstest.MapFile{} }},
		{"a byte that moves from one file to the next", func(m fstest.MapFS) {
			m["assets/console.js"].Data = []byte("a scrip")
			m["assets/font/LICENSE"].Data = []byte("tlicense")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := base()
			tc.change(tree)
			if got := markOf(tree); got == want {
				t.Errorf("the mark stayed %s", got)
			}
		})
	}
}
