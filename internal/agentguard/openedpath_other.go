//go:build !linux && !darwin && !windows

package agentguard

import "os"

const openFlags = 0

// openedPath fails, because the background service that judges a read runs on
// Linux, macOS and Windows alone.
func openedPath(*os.File) (string, error) { return "", errNoPath }
