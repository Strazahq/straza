package agentguard

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/filesend"
)

// `straza mcp` sends files out of the folder its harness started it in, and
// out of no other place. The agent names a path, and the agent can also move
// files and links while the bridge works. So a path is opened once, below the
// open folder, and what the bridge then checks is the open file itself: where
// the system says it lies, what kind it is, and what it holds. Nothing opens
// it by a name again. The rule stops mistakes. It is no wall against a program
// that can copy a file into the folder.

// The reasons why no file is sent from a folder at all.
var (
	errFolderUnknown = errors.New("the folder is not known")
	errFolderRoot    = errors.New("the folder is the root of a drive")
	errFolderHome    = errors.New("the folder holds the person's home folder")
)

// The reasons why a path of a call names no file that can be sent, beside
// unreadableError.
var (
	errOutside     = errors.New("the file lies outside the folder")
	errNoFile      = errors.New("the path names no file")
	errNotPlain    = errors.New("the path names no plain file")
	errName        = errors.New("the name of the file cannot be sent")
	errChanged     = errors.New("the file changed after it was checked")
	errUndecidable = errors.New("the system does not say where the file lies")
)

// unreadableError is the system's refusal to open or to read a file that is
// there.
type unreadableError struct{ why syscall.Errno }

func (e unreadableError) Error() string { return "the file cannot be read: " + e.why.Error() }

// openError returns the reason for err, which the system gave for a path in
// the folder, and other for one that is not the system's word.
func openError(err, other error) error {
	var why syscall.Errno
	switch {
	case !errors.As(err, &why):
		return other
	case errors.Is(err, fs.ErrNotExist), why == syscall.ENOTDIR, why == syscall.ENAMETOOLONG:
		return errNoFile
	}
	return unreadableError{why}
}

// sendFolder is the folder a harness started `straza mcp` in. root stays open
// while the bridge runs, so a folder or a link that takes the folder's name
// later is not taken for it. It is nil when the folder is not known.
type sendFolder struct {
	named string // the folder as the harness named it
	root  *os.Root
}

// openSendFolder opens dir, which the harness named named.
func openSendFolder(dir, named string) *sendFolder {
	f := &sendFolder{named: named}
	if !filepath.IsAbs(named) {
		return f
	}
	if root, err := os.OpenRoot(dir); err == nil {
		f.root = root
	}
	return f
}

// place is the open folder at one call: its true path and its identity.
type place struct {
	real string
	info fs.FileInfo
}

// here returns the folder's place now, or why no file is sent from it: it is
// not known, a root, the person's home folder or a folder above it. Where the
// home folder is not known the folder counts as not known either, because it
// could be that one.
func (f *sendFolder) here() (place, error) {
	if f == nil || f.root == nil {
		return place{}, errFolderUnknown
	}
	dir, err := f.root.Open(".")
	if err != nil {
		return place{}, errFolderUnknown
	}
	defer func() { _ = dir.Close() }()
	real, perr := openedPath(dir)
	info, err := dir.Stat()
	homes := homeFolders()
	switch {
	case perr != nil || err != nil:
		return place{}, errFolderUnknown
	case filepath.Dir(real) == real:
		return place{}, errFolderRoot
	case len(homes) == 0:
		return place{}, errFolderUnknown
	}
	for _, home := range homes {
		if _, above := below(home, info); above {
			return place{}, errFolderHome
		}
	}
	return place{real: real, info: info}, nil
}

// homeFolders returns the person's home folder as the environment names it
// and as the system's user list does, because the harness's environment is
// the caller's own, each also with its links resolved. On Linux that list is
// /etc/passwd, and for an account that is not in it, such as one from a
// directory like LDAP, os/user answers $HOME a second time. Such an account
// that starts the harness in its true home folder with another $HOME is not
// refused.
func homeFolders() []string {
	var out []string
	add := func(home string) {
		if !filepath.IsAbs(home) {
			return
		}
		out = append(out, home)
		if real, err := filepath.EvalSymlinks(home); err == nil && real != home {
			out = append(out, real)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(home)
	}
	if u, err := user.Current(); err == nil {
		add(u.HomeDir)
	}
	return out
}

// below looks for the folder dir among path and the folders above it, by
// identity and not by name, so no other spelling of a name counts as another
// folder. It returns the rest of path below dir, which is empty for dir
// itself.
func below(path string, dir fs.FileInfo) (rest string, ok bool) {
	for at := filepath.Clean(path); ; at = filepath.Dir(at) {
		if info, err := os.Stat(at); err == nil && os.SameFile(info, dir) {
			return strings.TrimPrefix(filepath.Clean(path)[len(at):], string(filepath.Separator)), true
		}
		if at == filepath.Dir(at) {
			return "", false
		}
	}
}

// openFile is a file of the folder that was opened for one call.
type openFile struct {
	f    *os.File
	name string // the last part of its true path
	size int64
	// paths are the names under which a rule can speak of the file: its true
	// path, the same place under the folder as the harness named it, and the
	// path the agent gave, without repeats.
	paths []string
}

// open opens the file that path names for the agent, relative to the folder
// or absolute. The file has to lie in the folder at, after every link, and to
// be a plain file whose name fits a file object. It reads nothing of the file.
func (f *sendFolder) open(path string, at place) (*openFile, error) {
	if !utf8.ValidString(path) || strings.ContainsRune(path, 0) {
		return nil, errNoFile // a system takes no such path, or not the one that was meant
	}
	given := path
	if !filepath.IsAbs(given) {
		given = filepath.Join(f.named, given)
	}
	given = filepath.Clean(given)
	if runtime.GOOS == "windows" {
		switch {
		case windowsOutside(given, f.named, at.real):
			return nil, errOutside
		case windowsStream(given):
			return nil, errNotPlain
		}
	}
	real, err := filepath.EvalSymlinks(given)
	if err != nil {
		// Only for a path in the folder does the agent learn that it names
		// nothing.
		if _, in := below(filepath.Dir(given), at.info); in {
			return nil, openError(err, errNoFile)
		}
		return nil, errOutside
	}
	rel, in := below(real, at.info)
	if !in {
		return nil, errOutside
	}
	return f.take(rel, given, at)
}

// take opens the file at rel below the folder and holds the open file against
// the rules. os.Root follows no link out of the folder, so nothing outside is
// even opened when a link took the place of a checked name.
func (f *sendFolder) take(rel, given string, at place) (*openFile, error) {
	if rel == "" {
		return nil, errNotPlain // the folder itself
	}
	// A device or a pipe is not opened to find out that it is one.
	info, err := f.root.Stat(rel)
	if err == nil && !info.Mode().IsRegular() {
		return nil, errNotPlain
	}
	var h *os.File
	if err == nil {
		h, err = f.root.OpenFile(rel, os.O_RDONLY|openFlags, 0)
	}
	if err != nil {
		// Without a word of the system the refusal is that of os.Root for a
		// link out of the folder, which was none when the path was resolved.
		return nil, openError(err, errChanged)
	}
	file, err := f.hold(h, given, at)
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	return file, nil
}

// hold is take for the open file h.
func (f *sendFolder) hold(h *os.File, given string, at place) (*openFile, error) {
	info, err := h.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errNotPlain
	}
	real, err := openedPath(h)
	if err != nil {
		return nil, errUndecidable
	}
	rel, in := strings.CutPrefix(real, at.real+string(filepath.Separator))
	if !in {
		return nil, errOutside
	}
	// A file that was removed or renamed since keeps a path that is not its
	// own, or no path at all.
	if now, err := os.Lstat(real); err != nil || !os.SameFile(now, info) {
		return nil, errChanged
	}
	name := filepath.Base(real)
	if !utf8.ValidString(real) || !filesend.ValidName(name) {
		return nil, errName
	}
	file := &openFile{f: h, name: name, size: info.Size()}
	for _, p := range []string{real, filepath.Join(f.named, rel), given} {
		if !slices.Contains(file.paths, p) {
			file.paths = append(file.paths, p)
		}
	}
	return file, nil
}
