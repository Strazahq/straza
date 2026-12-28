package agentguard

import (
	"os"
	"slices"
	"strconv"
	"strings"
)

// The hooks of a harness window and its `straza mcp` share one thing: the
// harness process that started them. The harness's own session id is no such
// thing, because `straza mcp` lives on when the person clears the window and
// the harness goes on under a new id. So the session start hook tells the
// service which process runs the window, `straza mcp` names its parent, and
// the service gives the bridge the window of that process.

// processInfo is what the system says about one running process. start names
// when it started, in the finest unit the system gives, so a process id that
// is used again reads as another process. began is that time on a system that
// keeps the id of a parent that has ended, which another process may use by
// then, and 0 on every other system. program is the name of its program.
type processInfo struct {
	parent  int
	start   string
	began   int64
	program string
}

// shells are the programs a harness runs a hook through. The hook's harness is
// the first ancestor that is none of them.
var shells = []string{"sh", "bash", "dash", "ash", "zsh", "fish", "ksh", "mksh", "csh", "tcsh", "rbash", "yash", "nu", "elvish", "xonsh",
	"busybox", "cmd", "powershell", "pwsh"}

// shellsMax is how many shells harnessProcess looks past. A harness uses one
// or two, and the bound ends the walk on a process table that goes round.
const shellsMax = 8

// isShell reports whether program names a shell. A login shell can carry a
// dash before its name, and Windows adds .exe.
func isShell(program string) bool {
	return slices.Contains(shells, strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(program), "-"), ".exe"))
}

// harnessProcess names the harness of a hook, the nearest ancestor of this
// process that is no shell, as <pid>@<start>. It is empty when the system says
// nothing about a process on the way there.
func harnessProcess() string { return harnessAbove(os.Getpid(), processReader()) }

// harnessAbove is harnessProcess for the process pid, with read as what the
// system says about a process.
func harnessAbove(pid int, read func(pid int) (processInfo, bool)) string {
	for range shellsMax + 1 {
		parent, p, ok := parentOf(pid, read)
		if !ok {
			return ""
		}
		if !isShell(p.program) {
			return processName(parent, p)
		}
		pid = parent
	}
	return ""
}

// parentProcess names the parent of this process as harnessProcess does, and
// is empty when the system says nothing about it. `straza mcp` goes by its
// parent alone, a shell included: a harness starts it directly, and one that a
// person typed in a shell belongs to no window.
func parentProcess() string {
	parent, p, ok := parentOf(os.Getpid(), processReader())
	if !ok {
		return ""
	}
	return processName(parent, p)
}

// parentOf returns the parent of the process pid, and false when it is gone or
// its id names a process that started after its child.
func parentOf(pid int, read func(pid int) (processInfo, bool)) (int, processInfo, bool) {
	child, ok := read(pid)
	if !ok || child.parent <= 0 {
		return 0, processInfo{}, false
	}
	p, ok := read(child.parent)
	return child.parent, p, ok && p.began <= child.began
}

// processName names the process pid that the system describes as p.
func processName(pid int, p processInfo) string {
	return strconv.Itoa(pid) + "@" + p.start
}

// parseProcStat reads the parent, the start time and the program of a process
// from raw, the text of its /proc/<pid>/stat, on the boot of Linux that boot
// names. The start counts clock ticks since that boot. It is not turned into a
// time of day, because Linux moves the boot time it reports whenever the clock
// is set, and the same process would then get another name.
func parseProcStat(raw, boot string) (processInfo, bool) {
	// The second field is the program's name in parentheses, which can hold
	// spaces and parentheses, so the fields are counted from its end.
	begin, end := strings.IndexByte(raw, '('), strings.LastIndexByte(raw, ')')
	if begin < 0 || end < begin {
		return processInfo{}, false
	}
	const state, ppid, started = 3, 4, 22 // field numbers of proc(5)
	fields := strings.Fields(raw[end+1:])
	if len(fields) <= started-state {
		return processInfo{}, false
	}
	parent, err := strconv.Atoi(fields[ppid-state])
	ticks, terr := strconv.ParseUint(fields[started-state], 10, 64)
	if err != nil || terr != nil {
		return processInfo{}, false
	}
	return processInfo{parent: parent, start: strconv.FormatUint(ticks, 10) + "/" + strings.TrimSpace(boot), program: raw[begin+1 : end]}, true
}
