//go:build !linux && !darwin && !windows

package agentguard

// processReader says nothing about any process, because the background
// service runs on Linux, macOS and Windows alone.
func processReader() func(pid int) (processInfo, bool) {
	return func(int) (processInfo, bool) { return processInfo{}, false }
}
