package agentguard

import (
	"errors"
	"strings"
)

// openedPath, in the file of each system, returns the absolute path of the
// open file f as the system knows it: without a link, and with every name
// spelled as it lies on the disk, whatever spelling opened it. So a rule
// about the path holds for the file that is read, and not for a name that
// pointed to it a moment ago. It fails where the system does not say.

// errNoPath is the failure of openedPath on a system that answered nothing
// that is a path.
var errNoPath = errors.New("the system does not name the path of the open file")

// dosPath returns final, a path as GetFinalPathNameByHandle of Windows
// answers it, without the prefix that Windows puts before it. A path on a
// file share keeps its two backslashes. Any other form, such as a volume
// without a drive letter, is no path that a rule can name.
func dosPath(final string) (string, bool) {
	if share, ok := strings.CutPrefix(final, `\\?\UNC\`); ok {
		return `\\` + share, true
	}
	p, ok := strings.CutPrefix(final, `\\?\`)
	return p, ok && len(p) > 2 && p[1] == ':' && p[2] == '\\'
}

// windowsVolume returns the volume that the Windows path p names, in upper
// case: a drive such as C:, or the server and the share of a path that begins
// with two backslashes, and empty when it names none. A slash counts as a
// backslash.
func windowsVolume(p string) string {
	p = strings.ToUpper(strings.ReplaceAll(p, "/", `\`))
	if len(p) >= 2 && p[1] == ':' {
		return p[:2]
	}
	rest, ok := strings.CutPrefix(p, `\\`)
	if !ok {
		return ""
	}
	server, rest, _ := strings.Cut(rest, `\`)
	share, _, _ := strings.Cut(rest, `\`)
	return `\\` + server + `\` + share
}

// windowsOutside reports whether the absolute Windows path p is on another
// volume than each of folders. Such a path is refused by its name alone,
// because a look at a file share would sign this person in to its server.
func windowsOutside(p string, folders ...string) bool {
	for _, f := range folders {
		if windowsVolume(p) == windowsVolume(f) {
			return false
		}
	}
	return true
}

// windowsStream reports whether the Windows path p names a stream of a file
// with a colon behind its volume, such as notes.txt:hidden. No rule would
// know such a name for the file it belongs to.
func windowsStream(p string) bool {
	return strings.Contains(p[min(len(p), len(windowsVolume(p))):], ":")
}
