//go:build !windows

package agentguard

import (
	"os"
	"strconv"
	"syscall"
)

// ownerUID returns the user ID of the owner of the file fi describes, in
// the form os/user gives it.
func ownerUID(fi os.FileInfo) (string, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return strconv.FormatUint(uint64(st.Uid), 10), true
}
