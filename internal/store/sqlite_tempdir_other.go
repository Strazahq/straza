//go:build !unix

package store

// sqliteTempDirs is empty off unix.
func sqliteTempDirs() []string { return nil }

// hostTempUsable leaves the folder to the host: the Windows VFS takes GetTempPath's answer unchecked.
func hostTempUsable([]string) bool { return true }
