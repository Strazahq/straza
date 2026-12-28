package service

import (
	"maps"
	"slices"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
)

// Bounds of one tool list. A longer name is no name a harness can call.
const (
	maxListedTools = 10_000
	maxToolName    = 256
)

// toolsKey names one tool list of an account: the harness of the `straza mcp`
// that got it and the harness process that bridge named, empty for a bridge
// older than that name.
type toolsKey struct{ harness, process string }

// toolList is what strazad listed to the bridges of one process. used is when
// a bridge last listed or the list last proved a call. The account's mu guards
// both.
type toolList struct {
	names agentguard.GatewayTools
	used  time.Time
}

// NoteTools adds names, the tools of one answer of strazad to a tools/list, to
// the list of c's process in harness. A name is never taken off while the
// process lives, because the gateway refuses a tool that left the role with
// the better reason. The sessions are saved only when something changed.
func (s *credStore) NoteTools(c Caller, harness string, names []string) {
	a := s.account(c.UID)
	a.mu.Lock()
	defer a.mu.Unlock()
	k := toolsKey{harness, c.Process}
	l := a.tools[k]
	changed := l == nil
	if changed {
		l = &toolList{names: agentguard.GatewayTools{}}
		a.tools[k] = l
	}
	l.used = a.stamp(s.now())
	for _, name := range names {
		if len(name) <= maxToolName && len(l.names) < maxListedTools && l.names.Add(name) {
			changed = true
		}
	}
	for w, hs := range a.sessions {
		// The list of a bridge that names no process can be that of any window.
		if hs.byName && w.name == harness && (c.Process == hs.process || c.Process == "") {
			hs.byName, changed = false, true
		}
	}
	a.trimTools()
	if changed {
		s.saveSessions(a)
	}
}

// ToolListed reports whether strazad listed the tool of an event with app and
// toolName to the window of ses. A window whose process has a list goes by
// that list alone. Any other window goes by the lists of its harness that
// belong to no window: those of a bridge that named no process, or one that
// runs no window, as behind a wrapper script. The list of another window's
// process never counts.
//
// The check is there so that the server's name alone proves nothing any more.
// It does not prove which program gets the call. A program that opens a real
// connection through this service and copies a real tool's name still passes,
// and so does one in a window with no bridge of its own beside a `straza mcp`
// that a person or an agent started in a shell. In both cases the tool must
// have the name of one that strazad listed.
func (s *credStore) ToolListed(ses Session, app, toolName string) bool {
	a := s.account(ses.UID)
	a.mu.Lock()
	defer a.mu.Unlock()
	hs := a.sessions[sessKey{ses.Harness.Name, ses.Harness.Session}]
	if hs == nil {
		return false
	}
	if hs.process != "" {
		if own := a.tools[toolsKey{ses.Harness.Name, hs.process}]; own != nil {
			return own.names.Has(app, toolName)
		}
	}
	for k, l := range a.tools {
		if k.harness == ses.Harness.Name && l.names.Has(app, toolName) && !a.runs(k.process) {
			l.used = a.stamp(s.now())
			return true
		}
	}
	return hs.byName
}

// runs reports whether process, when it is one, runs a window that a holds.
// The caller holds a.mu.
func (a *account) runs(process string) bool {
	if process == "" {
		return false
	}
	for _, hs := range a.sessions {
		if hs.process == process {
			return true
		}
	}
	return false
}

// goesByName reports whether process runs a window of harness that goes by
// the name of the gateway's server (heldSession.byName). The caller holds a.mu.
func (a *account) goesByName(harness, process string) bool {
	if process == "" {
		return false
	}
	for k, hs := range a.sessions {
		if k.name == harness && hs.process == process && hs.byName {
			return true
		}
	}
	return false
}

// dropTools drops the lists of process, which ran a window that a no longer
// holds or that another process took up, when it runs no other one. The caller
// holds a.mu.
func (a *account) dropTools(process string) {
	if process == "" || a.runs(process) {
		return
	}
	maps.DeleteFunc(a.tools, func(k toolsKey, _ *toolList) bool { return k.process == process })
}

// trimTools drops the lists that were used longest ago while more than
// maxWindows belong to no window, because no window's end drops those. The
// caller holds a.mu.
func (a *account) trimTools() {
	if len(a.tools) <= maxWindows {
		return
	}
	loose := slices.DeleteFunc(slices.Collect(maps.Keys(a.tools)), func(k toolsKey) bool { return a.runs(k.process) })
	slices.SortFunc(loose, func(x, y toolsKey) int { return a.tools[x].used.Compare(a.tools[y].used) })
	for _, k := range loose[:max(0, len(loose)-maxWindows)] {
		delete(a.tools, k)
	}
}

// forgetTools drops the lists that belong to no window and that nothing used
// for forgetAfter, and reports whether there was one. The caller holds a.mu or
// owns a alone.
func (a *account) forgetTools(now time.Time) bool {
	held := len(a.tools)
	maps.DeleteFunc(a.tools, func(k toolsKey, l *toolList) bool { return now.Sub(l.used) > forgetAfter && !a.runs(k.process) })
	return len(a.tools) < held
}

// savedTools is one tool list as the sessions file keeps it.
type savedTools struct {
	Harness string    `json:"harness"`
	Process string    `json:"process,omitempty"`
	Names   []string  `json:"names"`
	Used    time.Time `json:"used"`
}

// savedToolLists returns a's tool lists for the sessions file, never nil. The
// caller holds a.mu or owns a alone.
func (a *account) savedToolLists() []savedTools {
	out := make([]savedTools, 0, len(a.tools))
	for k, l := range a.tools {
		out = append(out, savedTools{Harness: k.harness, Process: k.process, Names: slices.Collect(maps.Keys(l.names)), Used: l.used})
	}
	return out
}

// loadToolLists holds the tool lists of a sessions file. The caller owns a
// alone.
func (a *account) loadToolLists(saved []savedTools) {
	for _, v := range saved {
		l := &toolList{names: agentguard.GatewayTools{}, used: v.Used}
		for _, name := range v.Names {
			l.names[name] = true
		}
		a.tools[toolsKey{v.Harness, v.Process}] = l
		if v.Used.After(a.stamped) {
			a.stamped = v.Used
		}
	}
}
