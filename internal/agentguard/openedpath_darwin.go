//go:build darwin

package agentguard

import (
	"bytes"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openFlags keeps the open of a pipe from waiting for its other end.
const openFlags = unix.O_NONBLOCK

// openedPath asks the kernel for the path of f.
func openedPath(f *os.File) (string, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return "", err
	}
	buf := new([1024]byte) // MAXPATHLEN, which F_GETPATH fills at most
	// The kernel gets the address as a number, which keeps no buffer in its
	// place, so buf is pinned.
	var pin runtime.Pinner
	pin.Pin(buf)
	defer pin.Unpin()
	var ferr error
	err = conn.Control(func(fd uintptr) {
		_, ferr = unix.FcntlInt(fd, unix.F_GETPATH, int(uintptr(unsafe.Pointer(buf)))) // #nosec G103 -- the kernel writes the path into buf
	})
	if err != nil {
		return "", err
	}
	if ferr != nil {
		return "", ferr
	}
	path, _, _ := bytes.Cut(buf[:], []byte{0})
	if len(path) == 0 || path[0] != '/' {
		return "", errNoPath
	}
	return string(path), nil
}
