// Package console embeds the Straza console, the app built on shadcn/ui
// components. The source lives in web/ui and is compiled by Vite into dist/,
// which is checked in so building strazad needs no Node. The app is served
// same-origin at /console/ on the main listener and talks to /v1 same-origin.
package console

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

//go:embed dist
var embedded embed.FS

// reloadScript is the module a page gets for a script of another version.
//
//go:embed reload.js
var reloadScript []byte

// firstScript runs before the scripts of the build on both entry pages.
//
//go:embed first.js
var firstScript []byte

// assets is where Vite writes the address of every file into the entry
// pages, and firstName is the name of firstScript under the mark.
const (
	assets    = "/console/assets/"
	firstName = "first.js"
)

// Dist returns the app's asset tree rooted at its dist directory.
func Dist() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		// The embed directive guarantees dist exists at compile time.
		panic(err)
	}
	return sub
}

// distMark is the mark of the embedded build.
var distMark = sync.OnceValue(func() string { return markOf(Dist()) })

// markOf names a build by its content: the first 12 hex characters of the
// SHA-256 over the sorted names and the bytes of its files.
func markOf(dist fs.FS) string {
	h := sha256.New()
	err := fs.WalkDir(dist, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(dist, name)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", name, len(body))
		_, _ = h.Write(body)
		return nil
	})
	if err != nil {
		// The tree is embedded, so every file in it can be read.
		panic(err)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// Handler serves the console from its dist for request paths relative to
// the mount, the way http.StripPrefix hands them over. A path that names a
// file in the dist gets that file. A path whose last segment has no
// extension is an app route and gets index.html, so a reload on
// /console/servers lands in the app. A missing path with an extension
// answers 404, so it never receives HTML.
//
// The entry page names its files under assets/ with the mark of the build
// before the name. A script under assets/ with another mark, or with none,
// gets the module that reloads the page, so a page that was open during an
// upgrade never runs a file of the new version.
func Handler() http.Handler {
	return handlerFor(Dist(), distMark(), "index.html")
}

// SelfServiceHandler serves the self-service page from the same dist: its
// own entry page for the tab routes, and the worker at sw.js in the
// directory the page is served from, which is the worker's scope. The
// worker's address carries no mark, because a browser keeps a worker under
// the address it was registered at.
func SelfServiceHandler() http.Handler {
	return handlerFor(Dist(), distMark(), "self-service.html")
}

func handlerFor(dist fs.FS, mark, page string) http.Handler {
	pages := map[string][]byte{}
	for _, name := range []string{"index.html", "self-service.html"} {
		pages[name] = markedPage(dist, name, mark)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Clean folds every dot segment away and ValidPath refuses what is
		// left of one, so name can only address a file inside the embedded
		// tree; the embed FS refuses anything else on its own as well.
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if file, ok := strings.CutPrefix(name, "assets/"); ok {
			own, marked := strings.CutPrefix(file, mark+"/")
			switch {
			case marked && own == firstName:
				serveScript(w, r, firstScript)
				return
			case marked:
				name = "assets/" + own
			case path.Ext(file) == ".js":
				w.Header().Set("Cache-Control", "no-store")
				serveScript(w, r, reloadScript)
				return
			}
		}
		if pages[name] == nil && name != "" && fs.ValidPath(name) {
			if info, err := fs.Stat(dist, name); err == nil && !info.IsDir() {
				http.ServeFileFS(w, r, dist, name) // #nosec G703 -- cleaned and validated above, embedded tree only
				return
			}
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
		}
		body := pages[name]
		if body == nil {
			body = pages[page]
		}
		http.ServeContent(w, r, page, time.Time{}, bytes.NewReader(body))
	})
}

// markedPage is an entry page of dist with the mark in the address of every
// file it loads, and with firstScript before its first script.
func markedPage(dist fs.FS, name, mark string) []byte {
	html, err := fs.ReadFile(dist, name)
	if err != nil {
		// The build writes both pages, and TestUIDist reads them.
		panic(err)
	}
	first := `<script type="module" src="` + assets + firstName + `"></script>` + "\n    <script "
	page := strings.Replace(string(html), "<script ", first, 1)
	return []byte(strings.ReplaceAll(page, assets, assets+mark+"/"))
}

func serveScript(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}
