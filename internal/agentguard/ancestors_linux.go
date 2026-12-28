//go:build linux

package agentguard

import (
	"os"
	"strconv"
)

// processReader returns what /proc says about a process.
func processReader() func(pid int) (processInfo, bool) {
	// Without the id of the boot the names still tell processes of one boot
	// apart, so a kernel that hides it costs nothing else.
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return func(pid int) (processInfo, bool) {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") // #nosec G304 -- the kernel's own file of a process
		if err != nil {
			return processInfo{}, false
		}
		return parseProcStat(string(raw), string(boot))
	}
}
