// Package eventstest holds fixtures for tests that run an embedded NATS
// server.
package eventstest

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// removeBound is how long Dir tries to remove its folder. A write that was
// under way when the server stopped ends in milliseconds, so a folder that
// is still there after the bound has another cause, and the test fails.
const removeBound = 10 * time.Second

// Dir makes a folder for the store of an embedded NATS server, or for the
// data folder of a strazad that runs one, and removes it when the test
// ends. Call it before the cleanup that stops the server is registered, so
// the stop comes first. tb.TempDir does not serve such a server:
// nats-server writes a consumer's state from a goroutine its Shutdown does
// not wait for, so a file can land in the folder while it is removed, and
// TempDir then fails the test with "directory not empty".
func Dir(tb testing.TB) string {
	tb.Helper()
	dir, err := os.MkdirTemp("", "straza-nats-")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := remove(dir, removeBound); err != nil {
			tb.Error(err)
		}
	})
	return dir
}

// remove removes dir and everything in it, and tries again until the
// folder is gone or bound has passed. The late write makes no folder, so it
// fails once dir is gone and nothing lands there again.
func remove(dir string, bound time.Duration) error {
	end := time.Now().Add(bound)
	for {
		err := os.RemoveAll(dir)
		if err == nil {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("eventstest: %s could not be removed within %s: %w", dir, bound, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
