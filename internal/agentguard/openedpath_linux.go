//go:build linux

package agentguard

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// openFlags keeps the open of a pipe from waiting for its other end.
const openFlags = unix.O_NONBLOCK

// openedPath reads the path of f from /proc.
func openedPath(f *os.File) (string, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return "", err
	}
	var path string
	var rerr error
	err = conn.Control(func(fd uintptr) {
		path, rerr = os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(fd), 10))
	})
	if err != nil {
		return "", err
	}
	if rerr != nil {
		return "", rerr
	}
	if path == "" || path[0] != '/' {
		return "", errNoPath
	}
	return path, nil
}
