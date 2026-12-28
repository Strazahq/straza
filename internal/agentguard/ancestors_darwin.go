//go:build darwin

package agentguard

import (
	"strconv"

	"golang.org/x/sys/unix"
)

// processReader returns what the kernel's process table says about a process.
func processReader() func(pid int) (processInfo, bool) {
	return func(pid int) (processInfo, bool) {
		k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			return processInfo{}, false
		}
		return kinfoProcess(k, pid)
	}
}

// kinfoProcess reads k, the kernel's answer for the process pid. macOS keeps
// the start as the time of day it was then, to the microsecond, and never
// moves it.
func kinfoProcess(k *unix.KinfoProc, pid int) (processInfo, bool) {
	if int(k.Proc.P_pid) != pid {
		return processInfo{}, false
	}
	return processInfo{parent: int(k.Eproc.Ppid), start: strconv.FormatInt(k.Proc.P_starttime.Nano(), 10),
		program: unix.ByteSliceToString(k.Proc.P_comm[:])}, true
}
