//go:build windows

package agentguard

import (
	"os"

	"golang.org/x/sys/windows"
)

// openFlags is empty, because no open of a file waits on Windows.
const openFlags = 0

// openedPath asks Windows for the path of f with its drive letter, its long
// names and their spelling on the disk.
func openedPath(f *os.File) (string, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return "", err
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	var n uint32
	var ferr error
	err = conn.Control(func(fd uintptr) {
		// The flags are FILE_NAME_NORMALIZED and VOLUME_NAME_DOS, both 0.
		n, ferr = windows.GetFinalPathNameByHandle(windows.Handle(fd), &buf[0], windows.MAX_LONG_PATH, 0)
	})
	if err != nil {
		return "", err
	}
	if ferr != nil {
		return "", ferr
	}
	if n > windows.MAX_LONG_PATH {
		return "", errNoPath
	}
	path, ok := dosPath(windows.UTF16ToString(buf[:n]))
	if !ok {
		return "", errNoPath
	}
	return path, nil
}
