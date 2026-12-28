package events

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
)

const serverFillsMemoryMsg = "The NATS server runs version %s, which can run out of memory while strazad deletes old copies of recorded text, and may then not start again. " +
	"Upgrade it to 2.14.4 or newer, and stop it the normal way for that, not with a hard kill."

// warnServerVersion writes one Warn line when the server that nc is
// connected to runs a version that fillsMemory names.
func warnServerVersion(nc *nats.Conn, log *slog.Logger) {
	if v := nc.ConnectedServerVersion(); fillsMemory(v) {
		log.Warn(fmt.Sprintf(serverFillsMemoryMsg, v))
	}
}

// fillsMemory reports whether a NATS server of that version keeps every
// block of a stream in memory in which a message was deleted, as those older
// than 2.12.14 and 2.14.0 to 2.14.3 do. There is no version 2.13. A
// prerelease counts as its release, and a text that does not read as three
// numbers is no such version.
func fillsMemory(version string) bool {
	version, _, _ = strings.Cut(version, "-")
	parts := strings.Split(version, ".")
	numbers := make([]int, len(parts))
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return false
		}
		numbers[i] = n
	}
	if len(numbers) != 3 {
		return false
	}
	first214, fixed214 := []int{2, 14, 0}, []int{2, 14, 4}
	return slices.Compare(numbers, []int{2, 12, 14}) < 0 ||
		slices.Compare(numbers, first214) >= 0 && slices.Compare(numbers, fixed214) < 0
}
