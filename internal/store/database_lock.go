package store

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrDatabaseLocked is the answer of LockDatabase when another process, or
// another lock of this one, holds the database.
var ErrDatabaseLocked = errors.New("store: another process holds the database")

// DatabaseLockSuffix is what LockDatabase adds to a database's real path to
// name its lock file. It is not .lock alone, because SQLite takes that name
// beside a database for a lock of its own on a file system without byte
// range locks.
const DatabaseLockSuffix = ".strazad.lock"

// maxLinks bounds the symbolic links realDatabasePath follows, as the
// kernel bounds them, so a loop of links ends.
const maxLinks = 40

// LockDatabase takes an exclusive operating system lock without waiting on
// the lock file of the SQLite database at path, and answers the database's
// real path and the function that releases the lock. The lock file is the
// real path with DatabaseLockSuffix added, so every spelling of one
// database meets at one lock and two databases in one folder take two. It
// makes a missing lock file, and with makeFolder a missing folder 0750
// first. A database another holder has answers ErrDatabaseLocked, and any
// other failure the operating system's error. The lock lasts while the file
// stays open, so the caller keeps the release function until it is done,
// and the kernel frees the lock when the process ends.
func LockDatabase(path string, makeFolder bool) (string, func(), error) {
	resolved := realDatabasePath(path)
	if makeFolder {
		if err := os.MkdirAll(filepath.Dir(resolved), 0o750); err != nil { // #nosec G703 -- the operator's own database folder
			return resolved, nil, err
		}
		// A folder made just now had no links to resolve before.
		resolved = realDatabasePath(resolved)
	}
	f, err := openLockFile(resolved + DatabaseLockSuffix)
	if err != nil {
		return resolved, nil, err
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		return resolved, nil, err
	}
	return resolved, func() { _ = f.Close() }, nil
}

// openLockFile opens the lock file at name for the lock and makes it when it
// is missing. A new file gets 0644 whatever the umask: it holds nothing, and
// one that root made for strazad migrate must stay readable for the service
// user. A file this user may not write is opened for reading, on which flock
// and LockFileEx take the same exclusive lock. When that is refused too,
// the first refusal is answered.
func openLockFile(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644) // #nosec G302 G304 G703 -- an empty lock file in the operator's own database folder
	if err == nil {
		// Best effort: a file system that keeps its own modes still locks.
		// The mode lets the service user lock a file that root made. What
		// keeps other accounts from the file is the mode of its folder.
		_ = f.Chmod(0o644) // #nosec G302 -- the lock file holds nothing
		return f, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	f, err = os.OpenFile(name, os.O_RDWR, 0) // #nosec G304 G703 -- the operator's own database folder
	if !errors.Is(err, os.ErrPermission) {
		return f, err
	}
	if ro, roErr := os.Open(name); roErr == nil { // #nosec G304 G703 -- the operator's own database folder
		return ro, nil
	}
	return nil, err
}

// realDatabasePath answers path, made absolute, with its symbolic links
// resolved: the path where the store opens or creates the file. A link to
// a file not made yet, as on a first start, is followed to its target,
// which open would create, so filepath.EvalSymlinks, which needs the file,
// is not enough. A folder not made yet is left as it is written.
func realDatabasePath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	for range maxLinks {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return path
		}
		path = filepath.Join(dir, filepath.Base(path))
		target, err := os.Readlink(path)
		if err != nil {
			return path
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		path = target
	}
	return path
}
