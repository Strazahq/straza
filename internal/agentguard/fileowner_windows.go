//go:build windows

package agentguard

import "os"

// ownerUID has no answer on Windows, which keeps no user ID on a file. Only
// the macOS log folder check asks it, and that check never runs here.
func ownerUID(os.FileInfo) (string, bool) { return "", false }
