package server

import (
	"fmt"
	"io"
	"strings"
)

// firstStart holds the passwords this boot created, from their creation
// until Run shows them, and the terminal they are shown on. Only a first
// start creates admin, so without its password there is nothing to show.
type firstStart struct {
	terminal          io.Writer
	admin, breakGlass string
}

// ShowFirstStart makes Run show the passwords of a first start as a short
// block on terminal, right after the log line "strazad serving". Call it
// before Run, and only for a terminal a person watches. A container, a
// service manager and a pipe read the passwords from their log lines, which
// stay as they are either way.
func (a *App) ShowFirstStart(terminal io.Writer) { a.firstStart.terminal = terminal }

// showFirstStart writes the block that ShowFirstStart asked for and forgets
// the passwords, also when no block was asked for. One write keeps the log
// lines of other goroutines out of the block. A failed write loses nothing,
// because the log lines carry the same passwords.
func (a *App) showFirstStart() {
	f := a.firstStart
	a.firstStart = firstStart{}
	if f.terminal == nil || f.admin == "" {
		return
	}
	var b strings.Builder
	b.WriteString("First start. Straza shows these passwords only now, so save them:\n")
	fmt.Fprintf(&b, "  %-14s%s\n", "admin", f.admin)
	// Another replica on the same database may have created this one.
	if f.breakGlass != "" {
		fmt.Fprintf(&b, "  %-14s%s\n", BreakGlassUsername, f.breakGlass)
	}
	fmt.Fprintf(&b, "Sign in at %s/console/ as admin.\n", a.cfg.Server.PublicURL)
	_, _ = io.WriteString(f.terminal, b.String())
}
