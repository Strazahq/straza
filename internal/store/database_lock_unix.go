//go:build unix

package store

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// lockFile takes flock's exclusive lock on f without waiting. A lock that
// another open of the file holds answers ErrDatabaseLocked.
func lockFile(f *os.File) error {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) // #nosec G115 -- a file descriptor fits in an int
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ErrDatabaseLocked
	}
	return err
}
