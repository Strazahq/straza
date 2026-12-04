//go:build unix

package store

import (
	"os"

	"golang.org/x/sys/unix"
)

// sqliteTempDirs lists the folders sqlite's unix VFS tries for a temp file,
// in its order. An unset variable is an empty entry, which no folder is.
func sqliteTempDirs() []string {
	return []string{os.Getenv("SQLITE_TMPDIR"), os.Getenv("TMPDIR"), "/var/tmp", "/usr/tmp", "/tmp", "."}
}

// hostTempUsable reports whether one of dirs is a folder the process may
// write and search, the test sqlite makes before it puts a temp file there.
func hostTempUsable(dirs []string) bool {
	for _, d := range dirs {
		var st unix.Stat_t
		if unix.Stat(d, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR && unix.Access(d, unix.W_OK|unix.X_OK) == nil {
			return true
		}
	}
	return false
}
